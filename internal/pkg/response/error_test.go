package response

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// captureLogs points the process logger at a file for one test and returns a
// reader over everything written to it. The handler is built per Init call, so
// the function has to run after Init — that is why it returns a closure.
func captureLogs(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.log")
	if err := logger.Init(&logger.Config{
		Level:      "info",
		Format:     "json",
		OutputPath: "file",
		FilePath:   path,
	}); err != nil {
		t.Fatalf("init logger: %v", err)
	}
	// The rotating writer names the file after the day (`test-20060102.log`), so
	// the reader globs rather than opening `path` itself.
	pattern := filepath.Join(dir, "test-*.log")
	return func() string {
		t.Helper()
		logger.Sync()
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob log: %v", err)
		}
		var out strings.Builder
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatalf("read %s: %v", f, err)
			}
			out.Write(b)
		}
		return out.String()
	}
}

func testContext(t *testing.T, ctx context.Context) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/knowledge-freshness/overview", nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	c.Request = req
	c.Set("request_id", "test-request")
	return c, rec
}

// The release gate counts new ERROR lines in the live log (l04.no-new-errors).
// A browser that closes a tab mid-request makes the handler's query return
// `context canceled`, and that arrived in /api/v1/knowledge-freshness/overview
// as `internal handler error` — an ERROR nobody could act on, which is exactly
// what the check is meant to surface.
func TestErrLogsCallerCancelAsWarning(t *testing.T) {
	log := captureLogs(t)
	defer logger.Close()

	c, rec := testContext(t, nil)
	Err(c, fmt.Errorf("list freshness: %w", context.Canceled))

	entry := log()
	if strings.Contains(entry, `"level":"ERROR"`) {
		t.Fatalf("a canceled caller must not be logged as ERROR, got: %s", entry)
	}
	if !strings.Contains(entry, `"level":"WARN"`) || !strings.Contains(entry, "caller went away") {
		t.Fatalf("want the cancellation recorded as a warning, got: %s", entry)
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (the envelope still answers, no 499 is contracted)", rec.Code)
	}
}

// A request whose own context is already canceled is the same event even when
// the error the handler saw is a driver error rather than `context.Canceled`.
func TestErrLogsCanceledRequestAsWarning(t *testing.T) {
	log := captureLogs(t)
	defer logger.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, _ := testContext(t, ctx)
	Err(c, errors.New("driver: bad connection"))

	if entry := log(); strings.Contains(entry, `"level":"ERROR"`) {
		t.Fatalf("a request already canceled by its caller must not be logged as ERROR: %s", entry)
	}
}

// Everything else keeps its ERROR line: suppressing a fault would move the
// failure out of the log and out of the gate's sight.
func TestErrLogsRealFailureAsError(t *testing.T) {
	log := captureLogs(t)
	defer logger.Close()

	c, rec := testContext(t, nil)
	Err(c, errors.New("unexpected"))

	entry := log()
	if !strings.Contains(entry, `"level":"ERROR"`) {
		t.Fatalf("a genuine failure must stay an ERROR, got: %s", entry)
	}
	if !strings.Contains(entry, "internal handler error") {
		t.Fatalf("want the generic message, got: %s", entry)
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

// A server-side deadline is a slow handler, not a caller that walked away.
func TestErrKeepsDeadlineAsError(t *testing.T) {
	log := captureLogs(t)
	defer logger.Close()

	c, _ := testContext(t, nil)
	Err(c, fmt.Errorf("query: %w", context.DeadlineExceeded))

	if entry := log(); !strings.Contains(entry, `"level":"ERROR"`) {
		t.Fatalf("a deadline must stay an ERROR, got: %s", entry)
	}
}
