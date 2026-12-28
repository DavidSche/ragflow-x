// Command ragflow-x-server is the RAGFlow-X API server (gateway + control plane).
package main

// @title RAGFlow-X API
// @version 1.0.0
// @description RAGFlow-X backend HTTP API, gateway and control-plane endpoints.
// @host localhost:8080
// @BasePath /
// @schemes http https
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description `Authorization: Bearer <credential>` — the JWT from /api/v1/auth/login for the control plane, or a tenant API key for the gateway (`/v1/...`, same header; internal/handler/gateway.go strips the prefix).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/ragflow-x/ragflow-x/internal/docs"
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/service"
	"github.com/ragflow-x/ragflow-x/internal/setup"
)

// version is stamped at build time via -ldflags "-X main.version=v0.1.0".
// Release builds (release.yml / Dockerfile) inject the tag; local builds fall
// back to the dev placeholder.
var version = "dev"

func main() {
	maybeRunSubcommand(os.Args)
	cfgPath := flagConfigPath()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		os.Exit(1)
	}
	if err := service.ValidateFactGuardConfig(cfg.App.Environment, cfg.FactGuard.Mode); err != nil {
		fmt.Fprintf(os.Stderr, "invalid fact guard config: %v\n", err)
		os.Exit(1)
	}

	setupLogger(cfg)
	defer logger.Close()

	// Say out loud which config the process actually read. A release archive
	// dropped next to an ignored config file used to start on the built-in
	// defaults without a word, which is indistinguishable from "config broken".
	// Say where the records actually go. The default writes to the console *and* a
	// rotating file, so "no file appeared" and "the terminal is quiet" both need a
	// one-line answer; an unopenable file degrades to console instead of refusing
	// to start, and the operator has to hear about that too.
	dest := logger.Destination()
	logger.Info("logging configured", "console", dest.Console, "file", dest.File)
	if dest.FileError != "" {
		logger.Warn("log file disabled",
			"err", dest.FileError,
			"hint", "point RGX_LOG_FILE at a writable path, or set RGX_LOG_OUTPUT=stdout to log to the console only")
	}

	if cfgPath == "" {
		logger.Info("no config file found, using built-in defaults",
			"hint", "pass -config <path> or create config/config.yaml next to the binary")
	} else {
		logger.Info("config loaded", "path", cfgPath)
	}
	// Hand the provenance to the setup manager: it must not probe the built-in
	// placeholder database on an unpack-and-run archive, but must honour the very
	// same values when an operator wrote them into a file.
	cfg.Setup.ConfigFile = cfgPath

	var server *http.Server
	mgr, err := setup.New(cfg, func(h http.Handler) error {
		// In-place reconnect: after the setup wizard applies config, swap the
		// running server's handler to the fully initialized router.
		if server != nil {
			server.Handler = h
		}
		return nil
	})
	if err != nil {
		logger.Error("setup init failed", "err", err)
		os.Exit(1)
	}
	defer func() { _ = mgr.Close() }()

	engine, err := mgr.Startup()
	if err != nil {
		logger.Error("startup failed", "err", err)
		os.Exit(1)
	}

	// Optional operator-driven admin bootstrap for the env/config path.
	if pass := bootstrapPass(); pass != "" {
		if err := mgr.BootstrapEnvAdmin(context.Background(), bootstrapUser(), pass); err != nil {
			logger.Error("bootstrap admin failed", "err", err)
			os.Exit(1)
		}
	}

	server = &http.Server{
		Addr:    fmt.Sprintf(":%d", cfg.Server.Port),
		Handler: engine,
		// ReadHeaderTimeout is what keeps slowloris expensive for the client
		// rather than for us: ReadTimeout below is an absolute deadline covering
		// the body too, so it must be generous enough for a 100 MiB upload
		// (doc/350 §3). The header phase does not need that generosity.
		ReadHeaderTimeout: 20 * time.Second,
		ReadTimeout:       time.Duration(cfg.Server.ReadTimeout) * time.Second,
		WriteTimeout:      time.Duration(cfg.Server.WriteTimeout) * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		logger.Info("ragflow-x server listening",
			"addr", server.Addr,
			"version", version,
			"mode", cfg.Server.Mode,
			"configured", mgr.Configured(),
		)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", "err", err)
			os.Exit(1)
		}
	}()

	// Task polling only runs once the full engine (with a service) is live:
	// it schedules document-sync jobs on the async worker (A2), which executes
	// them with retry/backoff; enqueue is a no-op while one is already active.
	workStop := make(chan struct{})
	defer close(workStop)
	go startTaskWorker(workStop, mgr.Service, cfg.RAGFlow.TaskPollSeconds)
	runningService := mgr.Service()
	if runningService == nil {
		logger.Info("setup wizard enabled", "mode", cfg.Server.Mode)
		// The wizard is a page, not an API, so a console operator needs the URL
		// spelled out on stdout (the structured log goes to a rotating file).
		fmt.Printf("\n  RAGFlow-X first-run setup\n  open http://localhost:%d/ in a browser to finish configuration\n\n", cfg.Server.Port)
	} else {
		effectiveCfg, err := runningService.EffectiveSystemSettingsConfig(context.Background(), *cfg)
		if err != nil {
			logger.Error("resolve effective system settings", "err", err)
			os.Exit(1)
		}
		go startApprovalMaintenance(workStop, mgr.Service, effectiveCfg.Approval.ExpireScanIntervalSec)
		go startKnowledgeLifecycleWorker(workStop, mgr.Service)
		go startAttachmentMaintenanceWorker(workStop, mgr.Service)
		go startChangeEventWorker(workStop, mgr.Service, effectiveCfg.Connector)
		go startRuntimeHeartbeat(workStop, mgr.Service, effectiveCfg.Runtime.HeartbeatTimeoutSec)
		go startMetricsRefresh(workStop, mgr.Service, effectiveCfg.Observability)
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
	_ = obs.Get().Shutdown(ctx)
	_ = mgr.Close()
	logger.Info("server stopped")
}

// setupLogger configures the process-wide structured logger from the
// runtime config, translating MB-based size settings to bytes.
func setupLogger(cfg *config.Config) {
	var sizeMB int64
	if cfg.Logging.RotationSizeMB > 0 {
		sizeMB = cfg.Logging.RotationSizeMB * 1024 * 1024
	}
	logCfg := &logger.Config{
		Level:         cfg.Logging.Level,
		Format:        cfg.Logging.Format,
		OutputPath:    cfg.Logging.OutputPath,
		FilePath:      cfg.Logging.FilePath,
		RotateDaily:   cfg.Logging.RotateDaily,
		RotationSize:  sizeMB,
		RotationCount: cfg.Logging.RotationCount,
		RetentionDays: cfg.Logging.RetentionDays,
		Service:       cfg.App.Name,
	}
	if err := logger.Init(logCfg); err != nil {
		fmt.Fprintf(os.Stderr, "failed to init logger: %v\n", err)
		os.Exit(1)
	}
}

func startTaskWorker(stop <-chan struct{}, getSvc func() *service.Service, seconds int) {
	interval := time.Duration(seconds) * time.Second
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if s := getSvc(); s != nil {
				if err := enqueueDocumentSyncs(context.Background(), s); err != nil {
					logger.Warn("enqueue document sync jobs failed", "err", err)
				}
			}
		}
	}
}

// startKnowledgeLifecycleWorker reclaims blocked retirement cleanups after a
// restart and keeps retrying pending engine cleanup. The first sweep runs
// immediately rather than after one interval so a restart does not extend the
// window in which a blocked control has no verified cleanup.
func startKnowledgeLifecycleWorker(stop <-chan struct{}, getSvc func() *service.Service) {
	const interval = 15 * time.Second
	sweep := func() {
		if s := getSvc(); s != nil {
			if _, err := s.ReconcileAllPendingKnowledgeRetirements(context.Background()); err != nil {
				logger.Warn("knowledge lifecycle cleanup sweep failed", "err", err)
			}
		}
	}
	sweep()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			sweep()
		}
	}
}

// startAttachmentMaintenanceWorker drives the G2 attachment ticket state
// machine: lease expiry, ticket expiry, orphan spool import and provider
// cleanup. It runs once immediately so a restart converges state without
// waiting a full interval.
func startAttachmentMaintenanceWorker(stop <-chan struct{}, getSvc func() *service.Service) {
	const interval = 30 * time.Second
	sweep := func() {
		if s := getSvc(); s != nil {
			if err := s.MaintainAttachmentState(context.Background()); err != nil {
				logger.Warn("attachment maintenance failed", "err", err)
			}
		}
	}
	sweep()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			sweep()
		}
	}
}

func startApprovalMaintenance(stop <-chan struct{}, getSvc func() *service.Service, seconds int) {
	interval := time.Duration(seconds) * time.Second
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if s := getSvc(); s != nil {
				if err := s.RunApprovalMaintenance(context.Background()); err != nil {
					logger.Warn("approval maintenance failed", "err", err)
				}
			}
		}
	}
}

// startRuntimeHeartbeat keeps this process's own runtime instance row fresh.
//
// The deployment reading (`deployment_state` on GET /system/settings) compares every
// instance's `last_seen_at` against `heartbeat_timeout_sec`; before this loop the only writer
// was the settings-change path, so a healthy server went "stale" 60 s after boot and
// `applied_fresh` could never be observed. The interval is a third of the timeout (never
// below 5 s) so two missed ticks still leave the row inside the window.
func startRuntimeHeartbeat(stop <-chan struct{}, getSvc func() *service.Service, timeoutSec int) {
	interval := time.Duration(timeoutSec) * time.Second / 3
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if s := getSvc(); s != nil {
				if err := s.RefreshRuntimeHeartbeat(context.Background()); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					logger.Warn("runtime heartbeat refresh failed", "err", err)
				}
			}
		}
	}
}

// startChangeEventWorker settles the change-event queue (doc/306 P0b, doc/340 S6), and
// runs the read-only orphan sweep on a slower clock.
//
// Two goroutines rather than two cadences in one select: the worker's pass is bounded by
// its claim lease, and the sweep's cost is unrelated to it (it pages every tenant's queue).
// Braiding them would let one slow sweep delay settling — the queue's whole job is that
// the interval means something.
//
// The interval and the lease are configuration (RGX_CONNECTOR_CHANGE_EVENT_*): a lease
// shorter than the interval is refused down to equality by the worker's own defaults, and
// the sweep's cadence defaults to an hour because drift is not an emergency.
func startChangeEventWorker(stop <-chan struct{}, getSvc func() *service.Service, cfg config.Connector) {
	interval := time.Duration(cfg.ChangeEventIntervalSec) * time.Second
	if interval <= 0 {
		interval = service.ChangeEventWorkerDefaultIntervalSec * time.Second
	}
	lease := time.Duration(cfg.ChangeEventLeaseSec) * time.Second
	if lease <= 0 {
		lease = service.ChangeEventWorkerDefaultLeaseSec * time.Second
	}
	reconcileEvery := time.Duration(cfg.ChangeEventReconcileSec) * time.Second
	if reconcileEvery <= 0 {
		reconcileEvery = time.Hour
	}

	ctx, cancel := context.WithCancel(context.Background())
	// The cancel is owned by the stop watcher, NOT deferred by this function. A defer here
	// would run the moment this function returned — which is right after the two loops below
	// are spawned — and both loops would inherit an already-cancelled context: the settle pass
	// would fail with "claim change events: context canceled", publish no liveness timestamp,
	// and the reconcile ticker would return without ever running. That was the live state of
	// this function from doc/340 S5 until 2026-12-01: on 151 the queue worker had never settled
	// a single event, and nothing said so until doc/347's
	// change_event_worker_last_success_timestamp_seconds read 0. A spawner must never own the
	// lifetime of the context it hands to a loop.
	go func() {
		<-stop
		cancel()
	}()

	s := getSvc()
	if s == nil {
		// Setup-wizard mode: the database is not initialised, so a worker would only
		// produce log lines nobody can act on.
		return
	}
	go func() {
		// RunChangeEventWorker settles once before its first tick, so a restart is also
		// the first chance to take over what the previous process left leased.
		if err := s.RunChangeEventWorker(ctx, service.ChangeEventWorkerOptions{
			Interval: interval,
			Lease:    lease,
		}); err != nil {
			logger.Warn("change event worker stopped with an error", "err", err)
		}
	}()
	go func() {
		ticker := time.NewTicker(reconcileEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				logChangeEventReconcile(ctx, s)
			}
		}
	}()
}

// startMetricsRefresh republishes the DB-derived gauges on a timer (doc/develop/347).
//
// A third goroutine, not a line inside the worker's pass: these gauges describe state the
// worker does not own (freshness is derived from the ledger, queue depth from rows other
// writers append), and coupling the two would mean a stalled worker stops publishing a
// reading that would have said so. It also means an instance with metrics off, or a refresh
// interval of 0, simply does not run it.
//
// The first pass runs immediately: waiting one interval would leave every alert written
// against these series in a pending state for five minutes after each deploy, which is a
// false signal at the least useful moment.
func startMetricsRefresh(stop <-chan struct{}, getSvc func() *service.Service, cfg config.Observability) {
	if !cfg.MetricsEnabled || cfg.MetricsRefreshSec <= 0 {
		return
	}
	interval := time.Duration(cfg.MetricsRefreshSec) * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-stop
		cancel()
	}()
	s := getSvc()
	if s == nil {
		// Setup-wizard mode: no database to read, so nothing to publish.
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		refreshOperationalMetrics(ctx, s, cfg.MetricsRefreshSec)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// refreshOperationalMetrics runs one refresh and logs only when something changed shape.
//
// "Nothing to report" is not the same as "nothing happened": a refresh that fails is a
// warning (the gauges keep their previous values, and their age is what the liveness alert
// watches), while a successful refresh over an unchanged picture is debug-level noise. The
// truncation flag is called out because it is the one reading that changes what the others
// mean.
func refreshOperationalMetrics(ctx context.Context, s *service.Service, intervalSec int) {
	report, err := s.RefreshOperationalMetrics(ctx, time.Now().UTC())
	if err != nil {
		logger.Warn("metrics refresh failed", "err", err, "interval_sec", intervalSec)
		return
	}
	logger.Debug("metrics refresh", "tenants", report.Tenants, "queue_series", report.QueueSeries,
		"freshness_series", report.FreshnessSeries, "snapshot_series", report.SnapshotSeries,
		"truncated", report.Truncated)
	if report.Truncated {
		logger.Warn("freshness metrics are a lower bound: the dataset cap was hit",
			"tenants", report.Tenants)
	}
}

// logChangeEventReconcile runs one sweep and logs the reading.
//
// It logs even when nothing was found: a sweep that only speaks when it finds a problem is
// indistinguishable from one that never ran, and "0 orphans, 0 dead letters" is exactly the
// reading an operator needs before saying the queue is healthy. The sweep is read-only by
// construction (change_event_reconcile.go), so this function has no repair to get wrong.
func logChangeEventReconcile(ctx context.Context, s *service.Service) {
	report, err := s.ReconcileChangeEvents(ctx, 0)
	if err != nil {
		logger.Warn("change event reconcile failed", "err", err)
		return
	}
	logger.Info("change event reconcile",
		"tenants", report.Tenants,
		"scanned_published", report.ScannedPublished,
		"scanned_open", report.ScannedOpen,
		"orphans", len(report.Orphans),
		"dead_letters", report.DeadLetters,
		"truncated", report.Truncated,
	)
	for _, orphan := range report.Orphans {
		logger.Warn("change event orphan",
			"kind", orphan.Kind, "event_id", orphan.EventID, "source_key", orphan.SourceKey,
			"status", orphan.Status, "op", orphan.Op, "detail", orphan.Detail)
	}
}

// enqueueDocumentSyncs schedules one document-sync job per tenant, so each
// tenant's parse progress is synced and observable in its own job queue.
func enqueueDocumentSyncs(ctx context.Context, s *service.Service) error {
	tenants, err := s.Store.ListAllTenants(ctx)
	if err != nil {
		return err
	}
	for _, t := range tenants {
		if _, err := s.EnqueueDocumentSync(ctx, t.ID); err != nil {
			return err
		}
		if _, err := s.EnqueueResourceReconciliation(ctx, t.ID); err != nil {
			return err
		}
	}
	return nil
}
