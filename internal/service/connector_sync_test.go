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
