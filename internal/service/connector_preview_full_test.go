package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// previewScriptProvider serves canned pages, so a test can describe a walk that a
// real source would produce (several pages, a withheld page, a key that comes
// twice, a token that loops) without building that source on disk or over HTTP.
type previewScriptProvider struct {
	pages map[string]previewScriptPage
	calls []string
}

type previewScriptPage struct {
	entries []connectorpkg.Entry
	next    string
}

func (p *previewScriptProvider) Type() string                      { return "preview-script" }
func (p *previewScriptProvider) ValidateSpec(map[string]any) error { return nil }
func (p *previewScriptProvider) Test(context.Context, map[string]any, map[string]string) error {
	return nil
}

func (p *previewScriptProvider) List(_ context.Context, _ map[string]any, _ map[string]string, token string) ([]connectorpkg.Entry, string, error) {
	p.calls = append(p.calls, token)
	page, ok := p.pages[token]
	if !ok {
		return nil, "", fmt.Errorf("unexpected token %q", token)
	}
	return page.entries, page.next, nil
}

func (p *previewScriptProvider) Download(_ context.Context, _ map[string]any, _ map[string]string, key string) ([]byte, error) {
	return []byte("row " + key), nil
}

// previewTestService is the receiver previewConnectorTable needs. The fold touches no
// service state: these tests are about how far the walk reads, not about the service.
func previewTestService() *Service { return &Service{} }

func previewEntry(key, revision string) connectorpkg.Entry {
	return connectorpkg.Entry{Key: key, Revision: revision, Kind: "record", Size: 10}
}

func previewRunFixture(prefix string) (connectorTableRun, *ConnectorPreview, *connectorRunStats, *connectorTableRunStats) {
	return connectorTableRun{Table: "t", Spec: map[string]any{}, Prefix: prefix},
		&ConnectorPreview{}, &connectorRunStats{}, &connectorTableRunStats{}
}

// TestPreviewConnectorTableFullWalksEveryPage is T10's core claim: a shallow
// preview cannot count a deletion, a full one can — and it counts over the whole
// table rather than over the entries it printed.
func TestPreviewConnectorTableFullWalksEveryPage(t *testing.T) {
	provider := &previewScriptProvider{pages: map[string]previewScriptPage{
		"":   {entries: []connectorpkg.Entry{previewEntry("a", "r1"), previewEntry("b", "r2")}, next: "p2"},
		"p2": {entries: []connectorpkg.Entry{previewEntry("c", "r3")}, next: ""},
	}}
	// A v1 binding's cursor keys are the source keys themselves; the prefix only
	// exists for a table of a multi-table binding (which cursorSliceOf slices by).
	cursor := map[string]string{
		"a": "r1",  // unchanged
		"b": "old", // changed
		"c": "r3",  // unchanged
		"z": "r9",  // gone from the source
	}
	run, out, running, row := previewRunFixture("")

	partial, err := previewTestService().previewConnectorTable(context.Background(), provider, run, nil, cursor,
		connectorPreviewRead{limit: 2, full: true}, out, running, row)
	if err != nil {
		t.Fatalf("full preview: %v", err)
	}
	if partial {
		t.Fatal("a walk that reached the end must not be reported as partial")
	}
	// The fold lands in `running`; PreviewConnector copies it into the response once
	// every table has been read.
	if running.Added != 0 || running.Changed != 1 || running.Deleted != 1 || running.Skipped != 2 {
		t.Fatalf("full counts = added:%d changed:%d deleted:%d skipped:%d, want 0/1/1/2",
			running.Added, running.Changed, running.Deleted, running.Skipped)
	}
	if len(out.Entries) != 2 {
		t.Fatalf("entries = %d, want the 2 the limit allowed even though 3 rows were counted", len(out.Entries))
	}
	// The deletion is a fact about the table, so it is counted even when the list has
	// no room to show it.
	if row.Deleted != 1 {
		t.Fatalf("per-table deleted = %d, want 1", row.Deleted)
	}

	// The same walk without `full` stops after one page and therefore claims nothing
	// about deletions: this is the bug the switch exists for.
	shallow := &previewScriptProvider{pages: provider.pages}
	run, out, running, row = previewRunFixture("")
	partial, err = previewTestService().previewConnectorTable(context.Background(), shallow, run, nil, cursor,
		connectorPreviewRead{limit: 20}, out, running, row)
	if err != nil {
		t.Fatalf("shallow preview: %v", err)
	}
	if !partial {
		t.Fatal("a one-page preview of a table with more pages has not reached the end; that is what partial says")
	}
	if running.Deleted != 0 {
		t.Fatalf("shallow deleted = %d, want 0 (the unscanned tail is not evidence of deletion)", running.Deleted)
	}
	if running.Added != 0 || running.Changed != 1 || running.Skipped != 1 {
		t.Fatalf("shallow counts = added:%d changed:%d skipped:%d, want the first page only (0/1/1)",
			running.Added, running.Changed, running.Skipped)
	}
	if len(shallow.calls) != 1 {
		t.Fatalf("shallow preview made %d calls, want exactly 1", len(shallow.calls))
	}
}

// TestPreviewConnectorTableFullReportsPartialWalks pins the honesty rule: when the
// walk cannot reach the end (a key twice, a token that loops), the preview says so
// and does not claim deletions it cannot prove.
func TestPreviewConnectorTableFullReportsPartialWalks(t *testing.T) {
	t.Run("duplicate key", func(t *testing.T) {
		provider := &previewScriptProvider{pages: map[string]previewScriptPage{
			"":   {entries: []connectorpkg.Entry{previewEntry("a", "r1")}, next: "p2"},
			"p2": {entries: []connectorpkg.Entry{previewEntry("a", "r1")}, next: ""},
		}}
		run, out, running, row := previewRunFixture("")
		partial, err := previewTestService().previewConnectorTable(context.Background(), provider, run, nil,
			map[string]string{"gone": "r1"}, connectorPreviewRead{limit: 10, full: true}, out, running, row)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		if !partial {
			t.Fatal("a key that came twice leaves the walk unproven; it must be partial")
		}
		if running.Deleted != 0 || running.Added != 1 {
			t.Fatalf("counts = added:%d deleted:%d, want 1 added (once) and 0 deleted", running.Added, running.Deleted)
		}
	})

	t.Run("looping token", func(t *testing.T) {
		provider := &previewScriptProvider{pages: map[string]previewScriptPage{
			"":   {entries: []connectorpkg.Entry{previewEntry("a", "r1")}, next: "p2"},
			"p2": {entries: []connectorpkg.Entry{previewEntry("b", "r2")}, next: "p2"},
		}}
		run, out, running, row := previewRunFixture("")
		partial, err := previewTestService().previewConnectorTable(context.Background(), provider, run, nil,
			map[string]string{"gone": "r1"}, connectorPreviewRead{limit: 10, full: true}, out, running, row)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		if !partial {
			t.Fatal("a token the walk already used must end it as partial")
		}
		if running.Deleted != 0 {
			t.Fatalf("deleted = %d, want 0: nothing was proven gone", running.Deleted)
		}
		if len(provider.calls) != 2 {
			t.Fatalf("calls = %v, want the loop stopped after the repeated token", provider.calls)
		}
	})

	t.Run("withheld page is not the end", func(t *testing.T) {
		// The engine may hand back an empty page and still know where the scan
		// continues; reading that as the end would report every row behind it gone.
		provider := &previewScriptProvider{pages: map[string]previewScriptPage{
			"":   {entries: nil, next: "p2"},
			"p2": {entries: []connectorpkg.Entry{previewEntry("a", "r1")}, next: ""},
		}}
		run, out, running, row := previewRunFixture("")
		partial, err := previewTestService().previewConnectorTable(context.Background(), provider, run, nil,
			map[string]string{"a": "r1"}, connectorPreviewRead{limit: 10, full: true}, out, running, row)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		if partial {
			t.Fatal("the page behind the withheld one was read, so the walk is complete")
		}
		if running.Deleted != 0 || running.Skipped != 1 {
			t.Fatalf("counts = deleted:%d skipped:%d, want 0 deleted and 1 unchanged", running.Deleted, running.Skipped)
		}
	})
}

// TestPreviewConnectorFullCountsDeletionsAcrossPages is the end-to-end shape of the
// reported bug on a real provider: a source with more than one page whose cursor
// still names a document that is gone. The shallow preview answers `deleted: 0`;
// the full one answers 1.
func TestPreviewConnectorFullCountsDeletionsAcrossPages(t *testing.T) {
	root := t.TempDir()
	// More than one page (the local provider pages at model.ConnectorMaxBatch).
	for i := 0; i < model.ConnectorMaxBatch+30; i++ {
		name := filepath.Join(root, fmt.Sprintf("doc%03d.md", i))
		if err := os.WriteFile(name, []byte("body"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	svc := newScanBatchTestService(t)
	const tenantID, connectorID = "tenant-preview-full", "conn-preview-full"
	seedScanBatchDataset(t, svc, tenantID, "ds-preview-full")
	// One live key with the revision the provider will report, so the page-2 walk
	// proves the cursor is being compared, and one key the folder no longer holds.
	cursorJSON := `{"doc000.md":"whatever","retired.md":"stale"}`
	c := &model.Connector{
		ID: connectorID, TenantID: tenantID, Name: "local-full",
		Provider: model.ConnectorProviderLocalFolder, AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-preview-full", SourceOwnershipKey: "preview:local:" + tenantID,
		SpecJSON:     fmt.Sprintf(`{"root":%q}`, root),
		CursorJSON:   cursorJSON,
		ScheduleKind: model.ConnectorScheduleManual, Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}

	shallow, err := svc.PreviewConnector(context.Background(), false, []string{tenantID}, connectorID, 5, false)
	if err != nil {
		t.Fatalf("shallow preview: %v", err)
	}
	if shallow.Deleted != 0 {
		t.Fatalf("shallow deleted = %d, want 0 (the walk never left page 1)", shallow.Deleted)
	}
	if len(shallow.Entries) != 5 {
		t.Fatalf("shallow entries = %d, want the limit 5", len(shallow.Entries))
	}

	full, err := svc.PreviewConnector(context.Background(), false, []string{tenantID}, connectorID, 5, true)
	if err != nil {
		t.Fatalf("full preview: %v", err)
	}
	if full.Deleted != 1 {
		t.Fatalf("full deleted = %d, want the one retired document", full.Deleted)
	}
	if full.Truncated {
		t.Fatalf("a walk that reached the end must not be truncated: %+v", full)
	}
	if len(full.Entries) != 5 {
		t.Fatalf("full entries = %d, want the limit 5: the counts are the answer, the list is a sample", len(full.Entries))
	}
	// Every document in the folder is unseen by the cursor except doc000, so the
	// added count describes the whole table and not the five entries printed.
	if full.Added != model.ConnectorMaxBatch+29 {
		t.Fatalf("full added = %d, want %d (whole table, not the listed sample)", full.Added, model.ConnectorMaxBatch+29)
	}
	// Still read-only.
	stored, err := svc.Store.GetConnector(context.Background(), tenantID, connectorID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	if stored.CursorJSON != cursorJSON {
		t.Fatalf("full preview mutated the cursor: %q", stored.CursorJSON)
	}
}
