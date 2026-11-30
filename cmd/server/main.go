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
		Addr:         fmt.Sprintf(":%d", cfg.Server.Port),
		Handler:      engine,
		ReadTimeout:  time.Duration(cfg.Server.ReadTimeout) * time.Second,
		WriteTimeout: time.Duration(cfg.Server.WriteTimeout) * time.Second,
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
		go startRuntimeHeartbeat(workStop, mgr.Service, effectiveCfg.Runtime.HeartbeatTimeoutSec)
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
