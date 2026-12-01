package main

// The wiring test for startChangeEventWorker — the one thing internal/service cannot test.
//
// The regression it exists for was not in the worker: `RunChangeEventWorker` has its own
// tests. It was in how main *handed it a context*. From doc/340 S5 until 2026-12-01 the
// spawner ended with `defer cancel()`, which runs the moment the spawner returns — i.e.
// immediately after `go func(){ … RunChangeEventWorker(ctx) }()`. Both loops therefore
// started with a cancelled context:
//
//   - the first pass failed with `claim change events: context canceled`, so it published no
//     liveness timestamp (`change_event_worker_last_success_timestamp_seconds` stayed 0);
//   - the reconcile ticker returned before its first tick, so the hourly orphan sweep never
//     ran on any deployment.
//
// Nothing failed. main does not return an error for a loop that exits in 2ms, the queue was
// simply never settled, and no reading said so until doc/347 added the liveness gauge — which
// is why the proof below is that gauge and not "the goroutine was spawned". Found live on 151
// the first time a build carrying doc/347 was deployed.
//
// The assertion is deliberately about the *deployed* shape: startChangeEventWorker, the real
// service type, a real migrated database, and the metric the alert reads. A fake store would
// have proved only that the fake was wired.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func TestStartChangeEventWorkerSettlesWithALiveContext(t *testing.T) {
	gin.SetMode(gin.TestMode)

	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "cmdserver_change_event.db")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	store := repository.NewStore(gdb)
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	previous := obs.Get()
	o := obs.New(config.Observability{MetricsEnabled: true, MetricsNamespace: "cmdserver"})
	obs.Set(o)
	t.Cleanup(func() { obs.Set(previous) })

	stop := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		startChangeEventWorker(stop, func() *service.Service {
			return &service.Service{Store: store}
		}, config.Connector{ChangeEventIntervalSec: 1, ChangeEventLeaseSec: 90})
	}()

	// Two passes, not one: a cancelled context also produces exactly one failed pass, so
	// "a pass happened" alone would not tell a dead context from a live one. A second tick
	// only happens if the loop survived the first.
	passes := waitForOKPasses(t, o, 2, 15*time.Second)
	if passes != 2 {
		t.Fatalf("expected two successful passes, scraped %d", passes)
	}

	body := scrape(t, o)
	if strings.Contains(body, `cmdserver_change_event_worker_passes_total{result="error"}`) {
		t.Fatalf("a live pass was counted as an error:\n%s", body)
	}
	last := gaugeValue(t, body, "cmdserver_change_event_worker_last_success_timestamp_seconds")
	if last <= 0 {
		t.Fatalf("liveness was not refreshed by a successful pass (got %v) — "+
			"the worker's context is cancelled before it can settle anything", last)
	}

	close(stop)
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatalf("startChangeEventWorker did not return after stop closed")
	}
	// The loops stop because the context is cancelled, not because they panicked: a third
	// pass would mean stop did not reach them.
	settled := currentOKPasses(t, o)
	time.Sleep(1500 * time.Millisecond)
	if after := currentOKPasses(t, o); after != settled {
		t.Fatalf("passes kept running after stop closed: %d -> %d", settled, after)
	}
}

// waitForOKPasses polls the exposition until the worker has completed n passes.
func waitForOKPasses(t *testing.T, o *obs.Observability, n int, limit time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(limit)
	got := 0
	for time.Now().Before(deadline) {
		got = currentOKPasses(t, o)
		if got >= n {
			return got
		}
		time.Sleep(100 * time.Millisecond)
	}
	return got
}

func currentOKPasses(t *testing.T, o *obs.Observability) int {
	t.Helper()
	body := scrape(t, o)
	line := findLine(body, `cmdserver_change_event_worker_passes_total{result="ok"}`)
	if line == "" {
		return 0
	}
	fields := strings.Fields(line)
	value, err := strconv.ParseFloat(fields[len(fields)-1], 64)
	if err != nil {
		t.Fatalf("parse passes_total %q: %v", line, err)
	}
	return int(value)
}

func scrape(t *testing.T, o *obs.Observability) string {
	t.Helper()
	r := gin.New()
	r.GET("/metrics", o.MetricsHandler())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape /metrics: status %d", rec.Code)
	}
	return rec.Body.String()
}

func findLine(body, prefix string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, prefix+" ") {
			return line
		}
	}
	return ""
}

func gaugeValue(t *testing.T, body, name string) float64 {
	t.Helper()
	line := findLine(body, name)
	if line == "" {
		return 0
	}
	fields := strings.Fields(line)
	value, err := strconv.ParseFloat(fields[len(fields)-1], 64)
	if err != nil {
		t.Fatalf("parse %s %q: %v", name, line, err)
	}
	return value
}
