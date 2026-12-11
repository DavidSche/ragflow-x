package service

// A file source is not a document store: a folder or a bucket is expected to hold
// logos, archives and exports next to its documents. Two behaviours follow from
// that, and this file pins both:
//
//   - the run skips an entry the parser cannot turn into a document, instead of
//     uploading it, failing the run, and re-downloading the same bytes every time;
//   - the preview marks that entry `unsupported` rather than counting it as `added`,
//     so the dry-run's numbers are the numbers the run will produce.
//
// The same extension list answers both questions (`supportedDocumentExtension`), and
// the same list is what the upload gate refuses — one rule, asked before a byte is
// downloaded and again if the object ever reaches the uploader.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestConnectorPreviewTableNameLabelsOnlyTables keeps the preview's table list
// honest at both spec versions: a v1 database connector names its one table from
// the flat spec, a v2 binding names each entry, and an object source (folder,
// bucket, DAV collection, REST) has no table list at all instead of a row with an
// empty label.
func TestConnectorPreviewTableNameLabelsOnlyTables(t *testing.T) {
	v2 := connSpec{Version: 2, Tables: []ConnectorValidateMapping{{Table: "kb_sop_forms"}}}
	if got := connectorPreviewTableName("postgresql", v2, connectorTableRun{Table: "kb_sop_forms"}); got != "kb_sop_forms" {
		t.Fatalf("v2 table label = %q, want kb_sop_forms", got)
	}
	v1db := connSpec{Version: 1, Conn: map[string]any{"host": "db", "table": "kb_articles"}}
	if got := connectorPreviewTableName("mysql", v1db, connectorTableRun{}); got != "kb_articles" {
		t.Fatalf("v1 database label = %q, want kb_articles", got)
	}
	for _, provider := range []string{
		model.ConnectorProviderLocalFolder, model.ConnectorProviderS3,
		model.ConnectorProviderWebDAV, model.ConnectorProviderREST,
	} {
		if got := connectorPreviewTableName(provider, connSpec{Version: 1, Conn: map[string]any{}}, connectorTableRun{}); got != "" {
			t.Fatalf("%s table label = %q, want no label", provider, got)
		}
	}
}

// TestConnectorPublishableEntryFollowsTheUploadGate: the run asks about a file's
// format with the same list the upload gate uses, and never about a row's key —
// a database key is a business id with no extension at all.
func TestConnectorPublishableEntryFollowsTheUploadGate(t *testing.T) {
	files := map[string]bool{
		"docs/sop-01.md":             true,
		"docs/report.PDF":            true,
		"docs/ledger.xlsx":           true,
		"docs/logo.png":              false,
		"docs/archive.zip":           false,
		"docs/README":                false,
		"policy/notice-2026-01.docx": true,
	}
	for key, want := range files {
		for _, provider := range []string{
			model.ConnectorProviderLocalFolder, model.ConnectorProviderS3, model.ConnectorProviderWebDAV,
		} {
			if got := connectorPublishableEntry(provider, key); got != want {
				t.Fatalf("%s %q publishable = %v, want %v", provider, key, got, want)
			}
		}
	}
	// A row key must never be read as a filename: `postgresql:rgx_src:public.kb_articles:SOP-0002`
	// has no extension and its value is a document by construction.
	for _, provider := range []string{
		model.ConnectorProviderPostgreSQL, model.ConnectorProviderMySQL, model.ConnectorProviderREST,
	} {
		if !connectorPublishableEntry(provider, "postgresql:rgx_src:public.kb_articles:SOP-0002") {
			t.Fatalf("%s row key was treated as a filename", provider)
		}
	}
}

// TestSyncConnectorSkipsUnsupportedFileFormat is the run half: one PNG next to a
// document must not fail the run, must not be downloaded, and must be recorded as
// skipped(unsupported) so the operator can see why the source has four files and
// three documents. The cursor moves past it, so the next run does not look again.
func TestSyncConnectorSkipsUnsupportedFileFormat(t *testing.T) {
	var gets int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("list-type") != "2" {
			gets++
			http.Error(w, "download must not happen for an unsupported entry", http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult>`+
			`<IsTruncated>false</IsTruncated>`+
			`<Contents><Key>docs/sop-01.md</Key><LastModified>2026-10-25T01:02:03.000Z</LastModified><ETag>"e1"</ETag><Size>10</Size></Contents>`+
			`<Contents><Key>docs/logo.png</Key><LastModified>2026-10-25T01:02:03.000Z</LastModified><ETag>"e2"</ETag><Size>74</Size></Contents>`+
			`</ListBucketResult>`)
	}))
	defer srv.Close()

	svc := newConnectorSyncTestService(t)
	credential, hasCred, _, err := svc.sealConnectorCredential(`{"access_key_id":"ak","access_secret":"sk"}`)
	if err != nil {
		t.Fatalf("seal credential: %v", err)
	}
	c := &model.Connector{
		ID: "conn-skip-format", TenantID: "tenant-skip", Name: "folder-with-a-logo",
		Provider: model.ConnectorProviderS3, AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-skip", SourceOwnershipKey: "skip:s3",
		SpecJSON:          fmt.Sprintf(`{"endpoint":%q,"bucket":"bucket","prefix":"docs"}`, srv.URL),
		CredentialCrypted: credential, HasCredential: hasCred, CredentialVersion: 1,
		// The document is already published; the PNG is new. Only the PNG reaches
		// the gate, and the document short-circuits as unchanged before it.
		CursorJSON:   `{"docs/sop-01.md":"e1"}`,
		ScheduleKind: model.ConnectorScheduleManual, Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if gets != 0 {
		t.Fatalf("unsupported entry was downloaded %d times", gets)
	}
	if stats.Added != 0 || stats.Changed != 0 || stats.Failed != 0 {
		t.Fatalf("run must publish nothing and fail nothing: %+v", stats)
	}
	if stats.Skipped != 2 || stats.Unchanged != 1 {
		t.Fatalf("stats = skipped:%d unchanged:%d, want 2 and 1", stats.Skipped, stats.Unchanged)
	}
	if len(stats.SkippedItems) != 1 || stats.SkippedItems[0].Reason != "unsupported" ||
		stats.SkippedItems[0].Key != "docs/logo.png" {
		t.Fatalf("skip reasons = %+v, want one unsupported docs/logo.png", stats.SkippedItems)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	if !strings.Contains(persisted.CursorJSON, `"docs/logo.png":"e2"`) {
		t.Fatalf("cursor must move past the skipped entry, got %s", persisted.CursorJSON)
	}
}
