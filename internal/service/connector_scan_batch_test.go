package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// These are doc/340 S4's service-side guards. The transaction itself is guarded in
// internal/repository/incremental_scan_txn_test.go; what is left here is what the
// scan tells the operator, and whether a run's failures can move the checkpoint.

// scanBatchS3Server serves a fixed object set from /bucket and the objects' bodies
// from /bucket/<key>, which is what the native S3 provider actually requests.
func scanBatchS3Server(t *testing.T, objects map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/bucket" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>false</IsTruncated>`)
			for key := range objects {
				_, _ = fmt.Fprintf(w,
					"<Contents><Key>%s</Key><LastModified>2026-10-25T01:02:03.000Z</LastModified><ETag>\"etag-%s\"</ETag><Size>%d</Size></Contents>",
					key, key, len(objects[key]))
			}
			_, _ = fmt.Fprint(w, `</ListBucketResult>`)
			return
		}
		if r.Method == http.MethodGet {
			for key, value := range objects {
				if r.URL.Path == "/bucket/"+key {
					_, _ = w.Write([]byte(value))
					return
				}
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newScanBatchTestService(t *testing.T) *Service {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "connector-scan-batch.db")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), nil, "connector-scan-batch-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	return svc
}

// seedScanBatchDataset binds a workspace dataset to a real engine dataset in the
// mock client, so uploads go through the same identity/ledger path they do in
// production. It returns the engine dataset id.
func seedScanBatchDataset(t *testing.T, svc *Service, tenantID, datasetID string) string {
	t.Helper()
	ctx := context.Background()
	engine, err := svc.RAGFlow.CreateDataset(ctx, ragflow.CreateDatasetRequest{Name: datasetID})
	if err != nil {
		t.Fatalf("create engine dataset: %v", err)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: datasetID, TenantID: tenantID, RAGFlowDatasetID: engine.ID, Name: datasetID,
	}); err != nil {
		t.Fatalf("seed dataset link: %v", err)
	}
	return engine.ID
}

func seedScanBatchConnector(t *testing.T, svc *Service, tenantID, connectorID, datasetID, endpoint, cursorJSON string) *model.Connector {
	t.Helper()
	credential, hasCred, _, err := svc.sealConnectorCredential(`{"access_key_id":"ak","access_secret":"sk"}`)
	if err != nil {
		t.Fatalf("seal credential: %v", err)
	}
	c := &model.Connector{
		ID: connectorID, TenantID: tenantID, Name: connectorID,
		Provider: model.ConnectorProviderS3, AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: datasetID, SourceOwnershipKey: "scan-batch:" + connectorID,
		SpecJSON:          fmt.Sprintf(`{"endpoint":%q,"region":"us-east-1","bucket":"bucket"}`, endpoint),
		CredentialCrypted: credential, HasCredential: hasCred, CredentialVersion: 1,
		CursorJSON: cursorJSON, ScheduleKind: model.ConnectorScheduleManual,
		Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}
	return c
}

func persistedCursor(t *testing.T, svc *Service, tenantID, connectorID string) map[string]string {
	t.Helper()
	c, err := svc.Store.GetConnector(context.Background(), tenantID, connectorID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	return parseConnectorCursor(c.CursorJSON)
}

// TestConnectorRunDetailSeparatesUploadedParsingVerifiedFailed is doc/340 S4 /
// doc/306 §75: a run reports how far each object got, not a single success number.
// The one object per bucket is the point — a detail that merges any two of them
// reads 1 where it should read 2 and this test calls that out.
func TestConnectorRunDetailSeparatesUploadedParsingVerifiedFailed(t *testing.T) {
	stats := &connectorRunStats{
		Added: 1, Changed: 1, Deleted: 1, Failed: 2, Unchanged: 4,
		Pipeline: connectorPipelineStats{Uploaded: 1, Parsing: 1, Verified: 1, Failed: 1},
	}
	var detail struct {
		Pipeline  map[string]int `json:"pipeline"`
		Unchanged int            `json:"skipped_unchanged"`
	}
	if err := json.Unmarshal([]byte(connectorRunDetail(stats)), &detail); err != nil {
		t.Fatalf("detail is not JSON: %v", err)
	}
	for _, stage := range []string{"uploaded", "parsing", "verified", "failed"} {
		if got := detail.Pipeline[stage]; got != 1 {
			t.Fatalf("pipeline.%s = %d, want 1 (detail = %s)", stage, got, connectorRunDetail(stats))
		}
	}
	if len(detail.Pipeline) != 4 {
		t.Fatalf("pipeline reports %d stages, want exactly the four of doc/306 §75: %v", len(detail.Pipeline), detail.Pipeline)
	}
	if detail.Unchanged != 4 {
		t.Fatalf("skipped_unchanged = %d, want 4", detail.Unchanged)
	}
}

// TestConnectorDeliveryKeyIsScopedToTheScan pins the identity decision S4 has to
// make before S5 can refine it: a retried delivery inside one scan is one event,
// while the same revision observed by a later scan is a new delivery. Keying by
// (source, revision) alone would make the A→B→A return look like a replay of the
// already-published A and silently drop it (doc/306 §④).
func TestConnectorDeliveryKeyIsScopedToTheScan(t *testing.T) {
	first := connectorDeliveryKey("scan-1", model.ChangeOpUpsert, "connector:c1:/docs/a.txt", "etag-1")
	if retry := connectorDeliveryKey("scan-1", model.ChangeOpUpsert, "connector:c1:/docs/a.txt", "etag-1"); retry != first {
		t.Fatalf("a retried delivery inside one scan changed identity: %s != %s", retry, first)
	}
	if later := connectorDeliveryKey("scan-2", model.ChangeOpUpsert, "connector:c1:/docs/a.txt", "etag-1"); later == first {
		t.Fatal("the same revision observed by a later scan reused the earlier delivery key: A→B→A would be dropped")
	}
	if del := connectorDeliveryKey("scan-1", model.ChangeOpDelete, "connector:c1:/docs/a.txt", "etag-1"); del == first {
		t.Fatal("a delete and an upsert of the same revision shared one delivery key")
	}
	if next := connectorDeliveryKey("scan-1", model.ChangeOpUpsert, "connector:c1:/docs/a.txt", "etag-2"); next == first {
		t.Fatal("two revisions of one source shared one delivery key")
	}
	if other := connectorDeliveryKey("scan-1", model.ChangeOpUpsert, "connector:c1:/docs/b.txt", "etag-1"); other == first {
		t.Fatal("two sources shared one delivery key")
	}
	if got := connectorSourceKeyHash("connector:c1:/docs/a.txt"); got == connectorSourceKeyHash("connector:c1:/docs/b.txt") {
		t.Fatal("two sources shared one head hash")
	}
}

// TestSyncConnectorOnceDoesNotCheckpointFailedUploads is the service half of S29:
// a run whose uploads all fail must leave the checkpoint exactly where it was, so
// the next run tries again instead of skipping the source forever. The dataset
// link is deliberately missing, which is how the upload fails for every object.
func TestSyncConnectorOnceDoesNotCheckpointFailedUploads(t *testing.T) {
	srv := scanBatchS3Server(t, map[string]string{"docs/a.txt": "alpha", "docs/b.txt": "beta"})
	svc := newScanBatchTestService(t)
	// The listed key carries a stale revision, so the scan must try it, fail the
	// upload, and leave the stale value in place rather than advancing to the
	// revision it could not apply.
	c := seedScanBatchConnector(t, svc, "tenant-s4", "conn-s4", "ds-missing", srv.URL, `{"docs/a.txt":"etag-stale"}`)

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	// A run-level error is not how per-item failures surface: the scan finished,
	// and runConnectorSync maps stats.Failed>0 to a failed run. What matters here is
	// that the checkpoint did not move.
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stats.Failed != 2 || stats.Pipeline.Failed != 2 {
		t.Fatalf("stats = %+v, want two failures in both the run and the pipeline", stats)
	}
	cursor := persistedCursor(t, svc, c.TenantID, c.ID)
	if cursor["docs/a.txt"] != "etag-stale" {
		t.Fatalf("checkpoint advanced past a failed upload: %+v", cursor)
	}
	if _, ok := cursor["docs/b.txt"]; ok {
		t.Fatalf("a failed upload was checkpointed: %+v", cursor)
	}
	for key := range cursor {
		sourceKey := connectorSourceKey(c, key)
		open, err := svc.Store.ListOpenChangeEvents(context.Background(), c.TenantID, c.TargetDatasetID, connectorSourceKeyHash(sourceKey))
		if err != nil {
			t.Fatalf("list events for %s: %v", key, err)
		}
		if len(open) != 0 {
			t.Fatalf("%s has %d events although its upload failed", key, len(open))
		}
	}
}

// TestSyncConnectorOnceQueuesOneEventPerAdvancedKey is the positive half: an
// accepted upload advances the checkpoint *and* leaves exactly one event naming
// the revision the checkpoint now stores. Both writes come from one commit, so a
// cursor entry without an event (a change nobody will publish) is impossible.
func TestSyncConnectorOnceQueuesOneEventPerAdvancedKey(t *testing.T) {
	srv := scanBatchS3Server(t, map[string]string{"docs/a.txt": "alpha", "docs/b.txt": "beta"})
	svc := newScanBatchTestService(t)
	seedScanBatchDataset(t, svc, "tenant-s4", "ds-s4")
	c := seedScanBatchConnector(t, svc, "tenant-s4", "conn-s4", "ds-s4", srv.URL, `{}`)

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stats.Added != 2 || stats.Pipeline.Uploaded != 2 || stats.Failed != 0 {
		t.Fatalf("stats = %+v, want two uploads and no failures", stats)
	}
	cursor := persistedCursor(t, svc, c.TenantID, c.ID)
	if len(cursor) != 2 {
		t.Fatalf("checkpoint = %+v, want both keys", cursor)
	}
	for key, revision := range cursor {
		sourceKey := connectorSourceKey(c, key)
		open, err := svc.Store.ListOpenChangeEvents(context.Background(), c.TenantID, c.TargetDatasetID, connectorSourceKeyHash(sourceKey))
		if err != nil {
			t.Fatalf("list events for %s: %v", key, err)
		}
		if len(open) != 1 {
			t.Fatalf("%s advanced to %s with %d events, want exactly 1", key, revision, len(open))
		}
		if open[0].SourceChangeID != revision {
			t.Fatalf("%s event records revision %s but the checkpoint stores %s", key, open[0].SourceChangeID, revision)
		}
		if open[0].Op != model.ChangeOpUpsert {
			t.Fatalf("%s event op = %s, want upsert", key, open[0].Op)
		}
	}
}

// TestSyncConnectorOnceCountsInFlightRevisionsAsParsing asserts the bucket that
// exists because the ledger is the only place that knows a revision is already
// being parsed: the run must not re-upload it (the engine refuses that with
// 409/40298), must not call it a failure, and must still advance the checkpoint.
func TestSyncConnectorOnceCountsInFlightRevisionsAsParsing(t *testing.T) {
	srv := scanBatchS3Server(t, map[string]string{"docs/a.txt": "alpha"})
	svc := newScanBatchTestService(t)
	seedScanBatchDataset(t, svc, "tenant-s4", "ds-s4")
	c := seedScanBatchConnector(t, svc, "tenant-s4", "conn-s4", "ds-s4", srv.URL, `{}`)
	// An earlier attempt already handed this exact revision to the engine, and the
	// parse has not come back yet.
	if err := svc.Store.CreateIncrementalLedger(context.Background(), &model.IncrementalLedger{
		ID: "ledger-in-flight", TenantID: c.TenantID, DatasetID: c.TargetDatasetID,
		SourceKey: connectorSourceKey(c, "docs/a.txt"), Revision: 1, Name: "a.txt",
		ContentSHA256: "sha", ParserPolicyHash: "policy", State: model.IncrementalStateParsing,
		RAGFlowDocumentID: "doc-in-flight",
	}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stats.Pipeline.Parsing != 1 || stats.Pipeline.Uploaded != 0 || stats.Failed != 0 {
		t.Fatalf("stats = %+v, want one parsing and no failure", stats)
	}
	if cursor := persistedCursor(t, svc, c.TenantID, c.ID); cursor["docs/a.txt"] != "etag-docs/a.txt" {
		t.Fatalf("checkpoint = %+v, want the in-flight revision recorded", cursor)
	}
	open, err := svc.Store.ListOpenChangeEvents(context.Background(), c.TenantID, c.TargetDatasetID,
		connectorSourceKeyHash(connectorSourceKey(c, "docs/a.txt")))
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(open) != 0 {
		t.Fatalf("a revision already in flight got %d new events, want 0: the earlier delivery owns it", len(open))
	}
}

// TestSyncConnectorOnceCountsAVerifiedRevision proves the `verified` bucket is not
// a decorative zero: an accepted revision whose parse already finished lands there
// instead of in `uploaded`.
func TestSyncConnectorOnceCountsAVerifiedRevision(t *testing.T) {
	content := "alpha"
	srv := scanBatchS3Server(t, map[string]string{"docs/a.txt": content})
	svc := newScanBatchTestService(t)
	engineDatasetID := seedScanBatchDataset(t, svc, "tenant-s4", "ds-s4")
	c := seedScanBatchConnector(t, svc, "tenant-s4", "conn-s4", "ds-s4", srv.URL, `{}`)
	verifiedAt := time.Now().UTC()
	ctx := context.Background()
	config, err := svc.RAGFlow.GetDatasetConfig(ctx, engineDatasetID)
	if err != nil {
		t.Fatalf("dataset config: %v", err)
	}
	// The unchanged path re-reads the engine document before it believes the ledger,
	// so the seeded revision has to exist on both sides.
	parsed, err := svc.RAGFlow.CreateDocument(ctx, engineDatasetID, &ragflow.DocumentUpload{Name: "a.txt", Content: []byte(content)})
	if err != nil {
		t.Fatalf("seed engine document: %v", err)
	}
	if err := svc.Store.CreateIncrementalLedger(context.Background(), &model.IncrementalLedger{
		ID: "ledger-verified", TenantID: c.TenantID, DatasetID: c.TargetDatasetID,
		SourceKey: connectorSourceKey(c, "docs/a.txt"), Revision: 1, Name: "a.txt",
		ContentSHA256:     incrementalSHA256Hex([]byte(content)),
		ParserPolicyHash:  parsePolicyHash(config),
		EmbeddingRef:      config.EmbeddingModel,
		State:             model.IncrementalStateActive,
		VerifiedAt:        &verifiedAt,
		RAGFlowDocumentID: parsed.ID,
	}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stats.Pipeline.Verified != 1 || stats.Pipeline.Uploaded != 0 || stats.Pipeline.Parsing != 0 {
		t.Fatalf("stats = %+v, want one verified", stats)
	}
	if stats.Failed != 0 {
		t.Fatalf("stats = %+v, want no failures", stats)
	}
}
