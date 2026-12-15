package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func newConnectorSyncTestService(t *testing.T) *Service {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "connector-sync.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.NewStore(gdb), nil, nil, "connector-sync-test-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	return svc
}

// TestSyncConnectorOnceS3TenThousandUnchangedObjects exercises the exact
// doc/227 C2.2 acceptance boundary: 10k S3 objects, 100-object pages, and a
// previously checkpointed cursor. The run must consume every page, classify
// every object as unchanged, and leave a complete cursor without downloading
// a single object.
func TestSyncConnectorOnceS3TenThousandUnchangedObjects(t *testing.T) {
	const total = 10000
	const pageSize = model.ConnectorMaxBatch

	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/bucket" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Query().Get("list-type") != "2" || r.URL.Query().Get("prefix") != "docs" {
			t.Fatalf("unexpected list query: %s", r.URL.RawQuery)
		}
		offset, err := strconv.Atoi(r.URL.Query().Get("continuation-token"))
		if err != nil && r.URL.Query().Get("continuation-token") != "" {
			t.Fatalf("invalid continuation token: %v", err)
		}
		requests++
		end := offset + pageSize
		if end > total {
			end = total
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult>`)
		if end < total {
			_, _ = fmt.Fprintf(w, "<IsTruncated>true</IsTruncated><NextContinuationToken>%d</NextContinuationToken>", end)
		} else {
			_, _ = fmt.Fprint(w, "<IsTruncated>false</IsTruncated>")
		}
		for i := offset; i < end; i++ {
			_, _ = fmt.Fprintf(w,
				"<Contents><Key>docs/f%05d.txt</Key><LastModified>2026-10-25T01:02:03.000Z</LastModified><ETag>\"etag-%d\"</ETag><Size>10</Size></Contents>",
				i, i)
		}
		_, _ = fmt.Fprint(w, `</ListBucketResult>`)
	}))
	defer srv.Close()

	svc := newConnectorSyncTestService(t)
	cursor := make(map[string]string, total)
	for i := 0; i < total; i++ {
		cursor[fmt.Sprintf("docs/f%05d.txt", i)] = fmt.Sprintf("etag-%d", i)
	}
	credential, hasCred, _, err := svc.sealConnectorCredential(`{"access_key_id":"ak","access_secret":"sk"}`)
	if err != nil {
		t.Fatalf("seal credential: %v", err)
	}
	c := &model.Connector{
		ID:                 "conn-10k-s3",
		TenantID:           "tenant-10k",
		Name:               "s3-10k",
		Provider:           model.ConnectorProviderS3,
		AdapterKind:        model.ConnectorAdapterNative,
		TargetDatasetID:    "ds-10k",
		SourceOwnershipKey: "tenk:s3:tenant-10k",
		SpecJSON:           fmt.Sprintf(`{"endpoint":%q,"region":"us-east-1","bucket":"bucket","prefix":"docs"}`, srv.URL),
		CredentialCrypted:  credential,
		HasCredential:      hasCred,
		CredentialVersion:  1,
		CursorJSON:         mustCursorJSON(cursor),
		ScheduleKind:       model.ConnectorScheduleManual,
		Enabled:            true,
		Status:             model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}

	start := time.Now()
	stats, err := svc.syncConnectorOnce(context.Background(), c)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("sync 10k: %v", err)
	}
	if stats.Skipped != total || stats.Unchanged != total {
		t.Fatalf("stats = skipped:%d unchanged:%d, want %d", stats.Skipped, stats.Unchanged, total)
	}
	if stats.Added != 0 || stats.Changed != 0 || stats.Deleted != 0 || stats.Failed != 0 || len(stats.SkippedItems) != 0 {
		t.Fatalf("10k unchanged run must not mutate anything: %+v", stats)
	}
	if requests != total/pageSize {
		t.Fatalf("list requests = %d, want %d", requests, total/pageSize)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	if got := len(parseConnectorCursor(persisted.CursorJSON)); got != total {
		t.Fatalf("persisted cursor entries = %d, want %d", got, total)
	}
	t.Logf("10k S3 unchanged sync: %s, %d list pages, cursor preserved", elapsed, requests)
}

// TestSyncConnectorOnceTombstonesOnlyAfterCompleteScan protects doc/225 F5:
// a cancellation mid-scan must never treat the unscanned tail as deleted.
func TestSyncConnectorOnceTombstonesOnlyAfterCompleteScan(t *testing.T) {
	secondPageStarted := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("continuation-token") == "" {
			_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken><Contents><Key>docs/only.txt</Key><LastModified>2026-10-25T01:02:03.000Z</LastModified><ETag>"e1"</ETag><Size>10</Size></Contents></ListBucketResult>`)
			return
		}
		once.Do(func() { close(secondPageStarted) })
		<-r.Context().Done()
	}))
	defer srv.Close()

	svc := newConnectorSyncTestService(t)
	credential, hasCred, _, err := svc.sealConnectorCredential(`{"access_key_id":"ak","access_secret":"sk"}`)
	if err != nil {
		t.Fatal(err)
	}
	c := &model.Connector{
		ID: "conn-cancel", TenantID: "tenant-cancel", Name: "s3-cancel",
		Provider: model.ConnectorProviderS3, AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-cancel", SourceOwnershipKey: "cancel:s3",
		SpecJSON:          fmt.Sprintf(`{"endpoint":%q,"bucket":"bucket","prefix":"docs"}`, srv.URL),
		CredentialCrypted: credential, HasCredential: hasCred, CredentialVersion: 1,
		CursorJSON: `{"docs/old.txt":"old","docs/only.txt":"e1"}`, ScheduleKind: model.ConnectorScheduleManual,
		Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-secondPageStarted
		cancel()
	}()
	stats, err := svc.syncConnectorOnce(ctx, c)
	if err == nil {
		t.Fatal("cancelled scan must return an error")
	}
	if stats.Deleted != 0 {
		t.Fatalf("cancelled scan must not tombstone the unscanned tail: %+v", stats)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(persisted.CursorJSON, `docs/old.txt`) || !strings.Contains(persisted.CursorJSON, `docs/only.txt`) {
		t.Fatalf("partial checkpoint must preserve the scanned front of the cursor, got %s", persisted.CursorJSON)
	}
}

// emptyS3Bucket serves a complete, empty listing. Nothing about it is broken: an
// empty page is what a bucket looks like after someone re-points the prefix at the
// wrong directory, which is exactly the case the guard exists for.
func emptyS3Bucket(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func seedConnectorLedgerRows(t *testing.T, svc *Service, c *model.Connector, providerKeys ...string) {
	t.Helper()
	for _, key := range providerKeys {
		if err := svc.Store.CreateIncrementalLedger(context.Background(), &model.IncrementalLedger{
			ID: id.New(), TenantID: c.TenantID, DatasetID: c.TargetDatasetID,
			SourceKey: connectorSourceKey(c, key), Revision: 1, Name: key,
			ContentSHA256: "sha", ParserPolicyHash: "policy", EmbeddingRef: "embedding",
			RAGFlowDocumentID: id.New(), State: model.IncrementalStateActive,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func newEmptyScanConnector(t *testing.T, svc *Service, endpoint string, providerKeys ...string) *model.Connector {
	t.Helper()
	credential, hasCred, _, err := svc.sealConnectorCredential(`{"access_key_id":"ak","access_secret":"sk"}`)
	if err != nil {
		t.Fatal(err)
	}
	cursor := make(map[string]string, len(providerKeys))
	for _, key := range providerKeys {
		cursor[key] = "etag-" + key
	}
	c := &model.Connector{
		ID: id.New(), TenantID: "tenant-scan", Name: "s3-mass",
		Provider: model.ConnectorProviderS3, AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-scan", SourceOwnershipKey: "scan:s3",
		SpecJSON:          fmt.Sprintf(`{"endpoint":%q,"bucket":"bucket","prefix":"docs"}`, endpoint),
		CredentialCrypted: credential, HasCredential: hasCred, CredentialVersion: 1,
		CursorJSON: mustCursorJSON(cursor), ScheduleKind: model.ConnectorScheduleManual,
		Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSyncConnectorOnceRefusesMassRemoval is the automatic half of §8.6's guard. A
// scheduled run has nobody to confirm a snapshot that retires most of the library,
// so it refuses and fails loudly — and crucially it does so *before* any tombstone,
// so the operator sees the same cursor next time instead of a half-applied batch.
func TestSyncConnectorOnceRefusesMassRemoval(t *testing.T) {
	svc := newConnectorSyncTestService(t)
	// The tombstone disables the engine document, and the in-memory engine is the only
	// one whose status flag is a no-op; a nil client would panic instead of testing.
	svc.RAGFlow = ragflow.NewMock()
	srv := emptyS3Bucket(t)
	keys := []string{"docs/a.txt", "docs/b.txt", "docs/c.txt", "docs/d.txt", "docs/e.txt"}
	c := newEmptyScanConnector(t, svc, srv.URL, keys...)
	seedConnectorLedgerRows(t, svc, c, keys...)

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "removals refused") {
		t.Fatalf("an automatic mass removal must fail the run, got stats=%+v err=%v", stats, err)
	}
	if stats.Deleted != 0 {
		t.Fatalf("a refused run must not tombstone anything: %+v", stats)
	}
	rows, err := svc.Store.ListIncrementalLedger(context.Background(), c.TenantID, c.TargetDatasetID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.State != model.IncrementalStateActive {
			t.Fatalf("a refused run wrote a state change: %+v", row)
		}
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if !strings.Contains(persisted.CursorJSON, key) {
			t.Fatalf("a refused run must keep the cursor it could not act on, got %s", persisted.CursorJSON)
		}
	}
}

// TestSyncConnectorOnceAllowsASmallRemoval is the positive control: the guard is a
// confirmation threshold, not a prohibition. One deleted file out of one live source
// is the everyday case and must still tombstone, or the guard has made the product
// unable to notice deletions at all.
func TestSyncConnectorOnceAllowsASmallRemoval(t *testing.T) {
	svc := newConnectorSyncTestService(t)
	svc.RAGFlow = ragflow.NewMock()
	srv := emptyS3Bucket(t)
	c := newEmptyScanConnector(t, svc, srv.URL, "docs/a.txt")
	seedConnectorLedgerRows(t, svc, c, "docs/a.txt")

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("a small removal must pass: %v", err)
	}
	if stats.Deleted != 1 {
		t.Fatalf("expected one tombstone, got %+v", stats)
	}
}

// withholdProvider is a provider whose first page is entirely withheld (every
// row is "soft deleted") but which still knows where the scan continues. The
// database provider behaves exactly like this when a page happens to contain
// only deleted rows, and the runtime must page past it instead of concluding
// that the source ended there.
type withholdProvider struct{ pages int }

func (w *withholdProvider) Type() string                      { return "withhold" }
func (w *withholdProvider) ValidateSpec(map[string]any) error { return nil }
func (w *withholdProvider) Test(context.Context, map[string]any, map[string]string) error {
	return nil
}

func (w *withholdProvider) List(_ context.Context, _ map[string]any, _ map[string]string, token string) ([]connectorpkg.Entry, string, error) {
	w.pages++
	switch token {
	case "":
		return nil, "p2", nil // a whole page withheld, but the scan is not over
	case "p2":
		return []connectorpkg.Entry{{Key: "id=2.md", Size: 3, Revision: "r2", Kind: "record"}}, "", nil
	}
	return nil, "", fmt.Errorf("unexpected token %q", token)
}

func (w *withholdProvider) Download(_ context.Context, _ map[string]any, _ map[string]string, key string) ([]byte, error) {
	return []byte("row " + key), nil
}

func (w *withholdProvider) ScanStats() connectorpkg.ScanStats {
	return connectorpkg.ScanStats{Pages: w.pages, Rows: 2, SoftDeleted: 1}
}

// TestSyncConnectorOncePagesPastAWithheldPage pins the difference between "no
// rows came back" and "the source is finished". Only the empty next-token ends a
// scan; an empty page with a token is a page of deletions waiting to be diffed,
// and ending there would tombstone everything the scan never reached.
func TestSyncConnectorOncePagesPastAWithheldPage(t *testing.T) {
	svc := newScanBatchTestService(t)
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.connectorRegistry.Register(func() connectorpkg.Provider { return &withholdProvider{} }, connectorpkg.Meta{
		Type: "withhold", Label: "withhold",
	})
	seedScanBatchDataset(t, svc, "tenant-withhold", "ds-withhold")
	c := &model.Connector{
		ID: "conn-withhold", TenantID: "tenant-withhold", Name: "withhold",
		Provider: "withhold", AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-withhold", SourceOwnershipKey: "withhold:tenant",
		SpecJSON:     "{}",
		CursorJSON:   `{"id=1.md":"r1"}`,
		ScheduleKind: model.ConnectorScheduleManual, Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	// id=1 was in the cursor and never came back, so it is a deletion; id=2 is
	// the row behind the withheld page and must be seen as an addition.
	if stats.Deleted != 1 {
		t.Fatalf("deleted = %d, want 1 (the row behind the withheld page was scanned)", stats.Deleted)
	}
	if stats.Added != 1 {
		t.Fatalf("added = %d, want 1 (id=2 came after the withheld page)", stats.Added)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	if !strings.Contains(persisted.CursorJSON, "id=2.md") || strings.Contains(persisted.CursorJSON, "id=1.md") {
		t.Fatalf("cursor = %s, want id=2 kept and id=1 retired", persisted.CursorJSON)
	}
	if stats.Scan.Pages != 2 || stats.Scan.SoftDeleted != 1 {
		t.Fatalf("scan accounting = %+v, want 2 pages and 1 withheld row", stats.Scan)
	}
	detail := connectorRunDetail(stats)
	for _, key := range []string{`"scan"`, `"pages"`, `"rows"`, `"requests"`, `"query_ms"`, `"throttle_ms"`, `"soft_deleted"`} {
		if !strings.Contains(detail, key) {
			t.Fatalf("run detail is missing %s: %s", key, detail)
		}
	}
}

// schemaDriftProvider answers with one row and a fingerprint the test can move,
// which is the whole shape of a `content_columns: "*"` table that grew a column.
type schemaDriftProvider struct {
	fingerprint string
	pages       int
}

func (s *schemaDriftProvider) Type() string                      { return "schema-drift" }
func (s *schemaDriftProvider) ValidateSpec(map[string]any) error { return nil }
func (s *schemaDriftProvider) Test(context.Context, map[string]any, map[string]string) error {
	return nil
}

func (s *schemaDriftProvider) List(_ context.Context, _ map[string]any, _ map[string]string, token string) ([]connectorpkg.Entry, string, error) {
	s.pages++
	if token != "" {
		return nil, "", nil
	}
	return []connectorpkg.Entry{{Key: "id=1.md", Size: 3, Revision: "r1", Kind: "record"}}, "", nil
}

func (s *schemaDriftProvider) Download(_ context.Context, _ map[string]any, _ map[string]string, key string) ([]byte, error) {
	return []byte("row " + key), nil
}

func (s *schemaDriftProvider) SchemaFingerprint(context.Context, map[string]any, map[string]string) (string, error) {
	return s.fingerprint, nil
}

// TestSyncConnectorRefusesSchemaDriftUntilPreviewed pins doc/409 T07: the first
// run records the shape, an unchanged shape keeps running, a changed shape
// refuses *before* anything is uploaded, and a preview is the one act that
// adopts the new shape.
func TestSyncConnectorRefusesSchemaDriftUntilPreviewed(t *testing.T) {
	svc := newScanBatchTestService(t)
	provider := &schemaDriftProvider{fingerprint: "schema/v1:aaaa"}
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.connectorRegistry.Register(func() connectorpkg.Provider { return provider }, connectorpkg.Meta{
		Type: "schema-drift", Label: "schema drift",
	})
	seedScanBatchDataset(t, svc, "tenant-drift", "ds-drift")
	c := &model.Connector{
		ID: "conn-drift", TenantID: "tenant-drift", Name: "drift",
		Provider: "schema-drift", AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-drift", SourceOwnershipKey: "drift:tenant",
		SpecJSON:     "{}",
		CursorJSON:   "{}",
		ScheduleKind: model.ConnectorScheduleManual, Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}

	// 1. The first run records the shape it published through.
	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if stats.Added != 1 {
		t.Fatalf("first sync added = %d, want 1", stats.Added)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if persisted.SchemaFingerprint != "schema/v1:aaaa" {
		t.Fatalf("schema fingerprint = %q, want the shape the run used", persisted.SchemaFingerprint)
	}

	// 2. The same shape runs again without a word.
	provider.fingerprint = "schema/v1:aaaa"
	if _, err := svc.syncConnectorOnce(context.Background(), persisted); err != nil {
		t.Fatalf("unchanged schema must run: %v", err)
	}

	// 3. A changed shape refuses, and the refusal names both shapes so the
	// operator can see what changed instead of guessing.
	provider.fingerprint = "schema/v1:bbbb"
	persisted, _ = svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	before := persisted.CursorJSON
	_, err = svc.syncConnectorOnce(context.Background(), persisted)
	if err == nil || !strings.Contains(err.Error(), "schema/v1:aaaa") || !strings.Contains(err.Error(), "schema/v1:bbbb") {
		t.Fatalf("changed schema must be refused with both fingerprints, got %v", err)
	}
	after, _ := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if after.CursorJSON != before {
		t.Fatalf("a refused run moved the cursor: %s -> %s", before, after.CursorJSON)
	}

	// 4. A preview is the acceptance: it reports the change and records the shape
	// as seen, and the next run adopts it.
	preview, err := svc.PreviewConnector(context.Background(), true, nil, c.ID, 10, false)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !preview.SchemaChanged || preview.SchemaFingerprint != "schema/v1:bbbb" {
		t.Fatalf("preview = %+v, want schema_changed with the observed fingerprint", preview)
	}
	persisted, _ = svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if persisted.SchemaPreviewFingerprint != "schema/v1:bbbb" {
		t.Fatalf("preview fingerprint = %q, want the accepted shape", persisted.SchemaPreviewFingerprint)
	}
	if persisted.SchemaFingerprint != "schema/v1:aaaa" {
		t.Fatal("preview must not silently promote the shape; the run is what adopts it")
	}
	stats, err = svc.syncConnectorOnce(context.Background(), persisted)
	if err != nil {
		t.Fatalf("sync after preview must adopt the shape: %v", err)
	}
	if stats.Skipped != 1 {
		t.Fatalf("sync after preview skipped = %d, want 1 (the row did not change)", stats.Skipped)
	}
	persisted, _ = svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if persisted.SchemaFingerprint != "schema/v1:bbbb" || persisted.SchemaPreviewFingerprint != "" {
		t.Fatalf("adopted pair = (%q, %q), want (bbbb, empty)", persisted.SchemaFingerprint, persisted.SchemaPreviewFingerprint)
	}
}

// repeatPageProvider hands out the same page and the same next token forever, which
// is what a broken keyset provider looks like from the outside: every call answers
// politely, nothing errors, and the scan would end "successfully" after counting the
// same row many times.
type repeatPageProvider struct{ calls int }

func (r *repeatPageProvider) Type() string                      { return "repeat-page" }
func (r *repeatPageProvider) ValidateSpec(map[string]any) error { return nil }
func (r *repeatPageProvider) Test(context.Context, map[string]any, map[string]string) error {
	return nil
}

func (r *repeatPageProvider) List(_ context.Context, _ map[string]any, _ map[string]string, _ string) ([]connectorpkg.Entry, string, error) {
	r.calls++
	if r.calls > 8 {
		return nil, "", nil
	}
	return []connectorpkg.Entry{{Key: "id=1.md", Size: 3, Revision: "r1", Kind: "record"}}, "p2", nil
}

func (r *repeatPageProvider) Download(_ context.Context, _ map[string]any, _ map[string]string, key string) ([]byte, error) {
	return []byte("row " + key), nil
}

// TestSyncConnectorAbortsWhenAPageRepeatsWithZeroDeletions pins doc/306 §8.6's
// "incomplete means zero deletions" as code rather than as a property of control
// flow: the run must refuse before the deletion pass, the snapshot must say
// `aborted` with a named reason, and a key that the scan never reached must still
// be live afterwards.
func TestSyncConnectorAbortsWhenAPageRepeatsWithZeroDeletions(t *testing.T) {
	svc := newScanBatchTestService(t)
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.connectorRegistry.Register(func() connectorpkg.Provider { return &repeatPageProvider{} }, connectorpkg.Meta{
		Type: "repeat-page", Label: "repeat page",
	})
	seedScanBatchDataset(t, svc, "tenant-repeat", "ds-repeat")
	c := &model.Connector{
		ID: "conn-repeat", TenantID: "tenant-repeat", Name: "repeat",
		Provider: "repeat-page", AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-repeat", SourceOwnershipKey: "repeat:tenant",
		SpecJSON: "{}",
		// A key the repeated page never mentions: without a proof it would be
		// tombstoned by the cursor diff, which is exactly the accident this test
		// refuses.
		CursorJSON:   `{"id=9.md":"r9"}`,
		ScheduleKind: model.ConnectorScheduleManual, Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}

	_, err := svc.syncConnectorOnce(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "not verifiable") {
		t.Fatalf("a repeated page must fail the run by name, got %v", err)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !strings.Contains(persisted.CursorJSON, "id=9.md") {
		t.Fatalf("the unproven scan retired a key it never reached: %s", persisted.CursorJSON)
	}
	snap, err := svc.Store.LatestSourceSnapshot(context.Background(), c.TenantID, c.ID)
	if err != nil || snap == nil {
		t.Fatalf("snapshot: %v %v", snap, err)
	}
	if snap.Status != model.SnapshotStatusAborted {
		t.Fatalf("snapshot status = %q, want aborted", snap.Status)
	}
	if snap.CompleteReason != model.SnapshotAbortDuplicateKey && snap.CompleteReason != model.SnapshotAbortTokenCycle {
		t.Fatalf("abort reason = %q, want duplicate_key or pagination_token_cycled", snap.CompleteReason)
	}
	if snap.EOF {
		t.Fatal("an aborted snapshot claimed EOF")
	}
	if model.SnapshotAllowsDeletion(snap.Status) {
		t.Fatal("an aborted snapshot allowed a deletion")
	}
}
