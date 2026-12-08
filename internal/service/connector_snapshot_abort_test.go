package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// scriptedProvider replays a fixed list of pages and then an error, so a scan can be
// stopped at an exact page. The evidence rules in doc/306 §8.6 are about what
// happens *between* pages — an empty page that still has a next token, a run that
// dies on page two — and those states cannot be produced by a provider that always
// behaves.
type scriptedProvider struct {
	pages []scriptedPage
	err   error
	calls int
	keys  []string
}

type scriptedPage struct {
	entries []connectorpkg.Entry
	next    string
}

func (p *scriptedProvider) Type() string                      { return "scripted" }
func (p *scriptedProvider) ValidateSpec(map[string]any) error { return nil }
func (p *scriptedProvider) Test(context.Context, map[string]any, map[string]string) error {
	return nil
}

func (p *scriptedProvider) List(_ context.Context, _ map[string]any, _ map[string]string, token string) ([]connectorpkg.Entry, string, error) {
	p.calls++
	if p.calls > len(p.pages) {
		if p.err != nil {
			return nil, "", p.err
		}
		return nil, "", nil
	}
	page := p.pages[p.calls-1]
	// Reporting the primary key of every row it publishes is what makes the run's
	// proof a key-set proof (`complete/key_set`) instead of the weaker
	// `pages_only` one; a provider that stays silent would silently drop the
	// strongest assertion out of the test.
	for _, entry := range page.entries {
		p.keys = append(p.keys, connectorpkg.EncodeKeyTuple([]connectorpkg.KeyValue{
			{Type: "text", Value: strings.TrimSuffix(strings.TrimPrefix(entry.Key, "id="), ".md")},
		}))
	}
	return page.entries, page.next, nil
}

// ScannedPrimaryKeys implements connectorpkg.PrimaryKeySetReporter.
func (p *scriptedProvider) ScannedPrimaryKeys() []string { return p.keys }

func (p *scriptedProvider) Download(_ context.Context, _ map[string]any, _ map[string]string, key string) ([]byte, error) {
	return []byte("row " + key), nil
}

func scriptedConnector(t *testing.T, svc *Service, id, cursor string, p *scriptedProvider) *model.Connector {
	t.Helper()
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.connectorRegistry.Register(func() connectorpkg.Provider { return p }, connectorpkg.Meta{
		Type: "scripted", Label: "scripted",
	})
	seedScanBatchDataset(t, svc, "tenant-"+id, "ds-"+id)
	c := &model.Connector{
		ID: id, TenantID: "tenant-" + id, Name: id, Provider: "scripted",
		AdapterKind: model.ConnectorAdapterNative, TargetDatasetID: "ds-" + id,
		SourceOwnershipKey: "scripted:tenant:" + id, SpecJSON: `{"table":"kb_articles"}`,
		CursorJSON: cursor, ScheduleKind: model.ConnectorScheduleManual,
		Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}
	return c
}

// TestSyncConnectorAbortsWhenTheScanStopsBeforeEOF is doc/409 T08's fifth abort
// reason (`scan_did_not_reach_eof`). A run that dies on page two proves nothing
// about the pages after it, so the snapshot must say `aborted` with that name and
// the deletion gate must stay shut — including for a key the scan never reached,
// which the cursor diff would otherwise retire.
func TestSyncConnectorAbortsWhenTheScanStopsBeforeEOF(t *testing.T) {
	svc := newScanBatchTestService(t)
	p := &scriptedProvider{
		pages: []scriptedPage{{
			entries: []connectorpkg.Entry{{Key: "id=1.md", Size: 3, Revision: "r1", Kind: "record"}},
			next:    "p2",
		}},
		err: errors.New("connection reset by peer"),
	}
	// id=9.md is live and was never reached: the exact row an unproven scan must not
	// retire.
	c := scriptedConnector(t, svc, "conn-noeof", `{"id=9.md":"r9"}`, p)

	_, err := svc.syncConnectorOnce(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("a scan that stops on page two must fail with the provider's error, got %v", err)
	}

	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	if !strings.Contains(persisted.CursorJSON, "id=9.md") {
		t.Fatalf("the unproven scan retired a key it never reached: %s", persisted.CursorJSON)
	}

	snap, err := svc.Store.LatestSourceSnapshot(context.Background(), c.TenantID, c.ID)
	if err != nil || snap == nil {
		t.Fatalf("snapshot: %v %v", snap, err)
	}
	if snap.Status != model.SnapshotStatusAborted {
		t.Fatalf("snapshot status = %q, want aborted (a run that errored is not `running` forever)", snap.Status)
	}
	if snap.CompleteReason != model.SnapshotAbortNotAtEOF {
		t.Fatalf("abort reason = %q, want %q", snap.CompleteReason, model.SnapshotAbortNotAtEOF)
	}
	if snap.EOF {
		t.Fatal("a scan that stopped on page two claimed EOF")
	}
	if model.SnapshotAllowsDeletion(snap.Status) {
		t.Fatal("an aborted snapshot allowed a deletion")
	}
}

// TestSyncConnectorWalksPastAWithheldEmptyPage pins the other side of the same rule:
// an empty page that arrives *with* a next token is a page the provider withheld
// (soft-deleted rows are read and then kept out), not the end of the source. Ending
// the scan there would mark the run complete with half the rows and let the
// deletion pass retire everything the scan never reached.
func TestSyncConnectorWalksPastAWithheldEmptyPage(t *testing.T) {
	svc := newScanBatchTestService(t)
	p := &scriptedProvider{
		pages: []scriptedPage{
			{entries: []connectorpkg.Entry{{Key: "id=1.md", Size: 3, Revision: "r1", Kind: "record"}}, next: "p2"},
			{entries: nil, next: "p3"}, // the whole page was withheld
			// The last row comes with an empty token, which is a normal keyset ending;
			// the point of the test is that the *withheld* page before it did not end
			// the scan early.
			{entries: []connectorpkg.Entry{{Key: "id=2.md", Size: 3, Revision: "r2", Kind: "record"}}, next: ""},
		},
	}
	c := scriptedConnector(t, svc, "conn-withheld", "", p)

	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if p.calls != 3 {
		t.Fatalf("provider calls = %d, want 3: an empty page with a token must be walked past, not treated as EOF", p.calls)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	if !strings.Contains(persisted.CursorJSON, "id=1.md") || !strings.Contains(persisted.CursorJSON, "id=2.md") {
		t.Fatalf("the run lost a row on the far side of the withheld page: %s", persisted.CursorJSON)
	}
	snap, err := svc.Store.LatestSourceSnapshot(context.Background(), c.TenantID, c.ID)
	if err != nil || snap == nil {
		t.Fatalf("snapshot: %v %v", snap, err)
	}
	if snap.Status != model.SnapshotStatusComplete || snap.CompleteReason != model.SnapshotCompleteKeySet {
		t.Fatalf("snapshot = %q/%q, want complete/key_set", snap.Status, snap.CompleteReason)
	}
	if snap.DistinctPKCount != 2 {
		t.Fatalf("distinct key count = %d, want 2 (the withheld page is not a row)", snap.DistinctPKCount)
	}
	if !snap.EOF {
		t.Fatal("a scan that reached the empty page with no token did not record EOF")
	}
}

// TestEverySnapshotAbortReasonHasAProducer keeps the closed set honest. A reason
// with no producer is a sentence in the enum that no run can ever record, and the
// deletion gate's refusal then reads `aborted` with no explanation. It is the same
// guard httperr's code table carries, for the same reason: a declared value that
// nothing emits is documentation pretending to be behaviour.
func TestEverySnapshotAbortReasonHasAProducer(t *testing.T) {
	source, err := os.ReadFile("connector.go")
	if err != nil {
		t.Fatalf("read connector.go: %v", err)
	}
	reasons := map[string]string{
		"SnapshotAbortDuplicateKey": model.SnapshotAbortDuplicateKey,
		"SnapshotAbortKeyCount":     model.SnapshotAbortKeyCount,
		"SnapshotAbortNotAtEOF":     model.SnapshotAbortNotAtEOF,
		"SnapshotAbortTokenCycle":   model.SnapshotAbortTokenCycle,
	}
	for constant := range reasons {
		if !strings.Contains(string(source), "model."+constant) {
			t.Fatalf("%s is declared with no producer in the scan: either emit it or delete it", constant)
		}
	}
}
