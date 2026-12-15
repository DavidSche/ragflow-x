package service

import (
	"context"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

func TestArchivedIncrementalRevisionName(t *testing.T) {
	cases := []struct {
		name      string
		canonical string
		revision  int64
		want      string
	}{
		{
			// The shape a DB connector produces (doc/306): the extension is the
			// parser's, and it has to survive the rename because the engine refuses
			// a rename that changes it.
			name:      "db source with extension",
			canonical: "postgresql:rgx_src:kb_demo.kb_sop_notices:kb_sop_notices__id=3.md",
			revision:  2,
			want:      "postgresql:rgx_src:kb_demo.kb_sop_notices:kb_sop_notices__id=3 (rev 2).md",
		},
		{
			name:      "dotted directory but no extension",
			canonical: "docs/policy",
			revision:  7,
			want:      "docs/policy (rev 7)",
		},
		{
			// CJK names: the suffix is ASCII but the base must not be re-encoded.
			name:      "chinese name",
			canonical: "制度/报销管理办法.pdf",
			revision:  12,
			want:      "制度/报销管理办法 (rev 12).pdf",
		},
		{
			name:      "already archived stays stable",
			canonical: "policy.md",
			revision:  1,
			want:      "policy (rev 1).md",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := archivedIncrementalRevisionName(tc.canonical, tc.revision)
			if got != tc.want {
				t.Fatalf("archived name = %q, want %q", got, tc.want)
			}
			// Idempotence: feeding the archived name back cannot grow a second suffix,
			// because the number is taken from the ledger, not from the name.
			if again := archivedIncrementalRevisionName(tc.canonical, tc.revision); again != got {
				t.Fatalf("archived name is not stable: %q then %q", got, again)
			}
		})
	}
}

// renameEmulatingEngine puts the suffix on a document the way RAGFlow's uploader
// does: a second document with the same name in one dataset becomes `name(1).ext`.
// The mock does not dedupe, so the test states the engine's behaviour explicitly
// instead of relying on a mock detail.
func renameEmulatingEngine(t *testing.T, svc *Service, datasetID, documentID, name string) {
	t.Helper()
	if err := svc.RAGFlow.RenameDocument(context.Background(), datasetID, documentID, name); err != nil {
		t.Fatalf("seed engine document name %q: %v", name, err)
	}
}

func TestReconcileIncrementalRevisionNamesRestoresCanonicalName(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link: %v", err)
	}
	engineDatasetID := link.RAGFlowDatasetID

	first, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("v1"))
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync first revision: %v", err)
	}
	second, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("v2"))
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	if second.ID == first.ID {
		t.Fatal("changed content must create a new engine document")
	}
	// The engine's duplicate-name answer, before anybody reconciles.
	renameEmulatingEngine(t, svc, engineDatasetID, second.ID, "policy(1).md")

	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync second revision: %v", err)
	}

	names := engineDocumentNames(t, svc, tenant.ID, dataset.ID)
	if got := names[second.ID]; got != "policy.md" {
		t.Fatalf("active revision name = %q, want the source's own name", got)
	}
	if got := names[first.ID]; got != "policy (rev 1).md" {
		t.Fatalf("replaced revision name = %q, want an archived name", got)
	}

	// The second pass is the one that proves this is a convergence rule and not a
	// one-shot: a scan with nothing to change must not rename anything again, and
	// must not fail because the canonical name is now held by the active revision.
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	docByID := engineDocumentsByID(t, svc, engineDatasetID)
	group := make([]*model.IncrementalLedger, 0, len(rows))
	var current *model.IncrementalLedger
	for index := range rows {
		group = append(group, &rows[index])
		if rows[index].State == model.IncrementalStateActive {
			current = &rows[index]
		}
	}
	if current == nil {
		t.Fatalf("no active ledger row: %+v", rows)
	}
	if err := svc.reconcileIncrementalRevisionNames(ctx, link, group, current, docByID); err != nil {
		t.Fatalf("second reconcile must be a no-op: %v", err)
	}
	if after := engineDocumentNames(t, svc, tenant.ID, dataset.ID); !sameDocumentNames(after, names) {
		t.Fatalf("second reconcile changed names: before %+v after %+v", names, after)
	}
}

func sameDocumentNames(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for id, name := range a {
		if b[id] != name {
			return false
		}
	}
	return true
}

// TestReconcileIncrementalRevisionNamesSurvivesEngineRefusal pins the visibility
// rule: a rename the engine refuses is logged, never fatal. The scan's job is the
// content; the name is a debt that the next scan retries (doc/411 T13).
func TestReconcileIncrementalRevisionNamesSurvivesEngineRefusal(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	first, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("v1"))
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync first revision: %v", err)
	}
	second, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("v2"))
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link: %v", err)
	}
	renameEmulatingEngine(t, svc, link.RAGFlowDatasetID, second.ID, "policy(1).md")

	refusing := &refusingRenameClient{Client: svc.RAGFlow}
	svc.RAGFlow = refusing
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("a refused rename must not fail the scan: %v", err)
	}

	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	for _, row := range rows {
		if row.RAGFlowDocumentID == second.ID && row.State != model.IncrementalStateActive {
			t.Fatalf("the new revision must still be published: %+v", row)
		}
		if row.RAGFlowDocumentID == first.ID && row.State != model.IncrementalStateReplaced {
			t.Fatalf("the old revision must still be retired: %+v", row)
		}
	}
	if len(refusing.attempts) != 2 {
		t.Fatalf("expected one archive rename and one canonical rename, got %q", refusing.attempts)
	}
	if !strings.HasPrefix(refusing.attempts[0], "policy (rev 1)") {
		t.Fatalf("the retired revision must be archived first, got %q", refusing.attempts[0])
	}
	if refusing.attempts[1] != "policy.md" {
		t.Fatalf("the active revision must be renamed back to the source name, got %q", refusing.attempts[1])
	}
}

// refusingRenameClient is an engine that answers every rename with the refusal a
// name collision produces, so the caller's "log, do not fail" rule is visible.
type refusingRenameClient struct {
	ragflow.Client
	attempts []string
}

func (c *refusingRenameClient) RenameDocument(ctx context.Context, datasetID, documentID, name string) error {
	c.attempts = append(c.attempts, name)
	return &renameRefusedError{name: name}
}

type renameRefusedError struct{ name string }

func (e *renameRefusedError) Error() string {
	return "duplicated document name in the same dataset: " + e.name
}

func engineDocumentsByID(t *testing.T, svc *Service, engineDatasetID string) map[string]ragflow.Document {
	t.Helper()
	docs, err := svc.RAGFlow.ListDocuments(context.Background(), engineDatasetID)
	if err != nil {
		t.Fatalf("list engine documents: %v", err)
	}
	out := make(map[string]ragflow.Document, len(docs))
	for _, doc := range docs {
		out[doc.ID] = doc
	}
	return out
}

func engineDocumentNames(t *testing.T, svc *Service, tenantID, datasetID string) map[string]string {
	t.Helper()
	docs, err := svc.ListDocuments(context.Background(), tenantID, datasetID)
	if err != nil {
		t.Fatalf("list documents: %v", err)
	}
	out := make(map[string]string, len(docs))
	for _, doc := range docs {
		out[doc.ID] = doc.Name
	}
	return out
}

// TestReconcileIncrementalRevisionNamesLeavesALegacyHolderAlone pins the 151 reading
// of 2026-12-16: on a dataset older than the ledger, the canonical name is held by a
// document no ledger row points at, so asking the engine for the name can only ever
// answer `102 duplicated document name` — once per scan, forever (19,975 warnings in
// four hours on `易用性验收-PostgreSQL`). Retrying cannot converge, so the pass reports
// the holder and leaves every name alone; the served revision keeps its `(n)` name
// until the legacy revisions are adopted into the ledger (doc/develop/419).
func TestReconcileIncrementalRevisionNamesLeavesALegacyHolderAlone(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link: %v", err)
	}

	// The ledger knows exactly one row, and it points at the newest document — the state
	// a pre-ledger source is in: `name.md`, `name(1).md` … exist in the engine, the ledger
	// recorded the last one only.
	current := &model.IncrementalLedger{
		TenantID: tenant.ID, DatasetID: dataset.ID, SourceKey: "connector:legacy:1",
		Revision: 1, Name: "policy.md", State: model.IncrementalStateActive,
		RAGFlowDocumentID: "doc-ledger",
	}
	docByID := map[string]ragflow.Document{
		"doc-legacy": {ID: "doc-legacy", Name: "policy.md"},
		"doc-ledger": {ID: "doc-ledger", Name: "policy(1).md"},
	}

	recording := &refusingRenameClient{Client: svc.RAGFlow}
	svc.RAGFlow = recording
	if err := svc.reconcileIncrementalRevisionNames(ctx, link, []*model.IncrementalLedger{current}, current, docByID); err != nil {
		t.Fatalf("a holder outside the ledger must not fail the scan: %v", err)
	}
	if len(recording.attempts) != 0 {
		t.Fatalf("no rename may be attempted while the name is held outside the ledger, got %q", recording.attempts)
	}

	// A ledger row holding the name is the other situation: retrying is right there,
	// because the phase order frees the name itself (covered by the two-attempt case in
	// TestReconcileIncrementalRevisionNamesSurvivesEngineRefusal).
	if holder, held := canonicalNameHolder(docByID, "policy.md", map[string]bool{"doc-ledger": true}); !held || holder != "doc-legacy" {
		t.Fatalf("the unledgered owner of the name must be reported, got %q %v", holder, held)
	}
	if _, held := canonicalNameHolder(docByID, "policy.md", map[string]bool{"doc-ledger": true, "doc-legacy": true}); held {
		t.Fatal("a ledger row holding the name must not be reported as an outside holder")
	}
}

// TestReportOutsideLedgerHolderSpeaksOncePerHolder pins the volume rule: the diagnosis is
// a fact about a source, not an event of a scan. On 151 the un-deduplicated version wrote
// 255 INFO lines per pass — the same storm as the warning it replaced, only quieter.
func TestReportOutsideLedgerHolderSpeaksOncePerHolder(t *testing.T) {
	const dataset, source, canonical = "ds-1", "connector:legacy:1", "policy.md"
	if !reportOutsideLedgerHolder(dataset, source, canonical, "doc-a") {
		t.Fatal("the first sighting must be reported")
	}
	if reportOutsideLedgerHolder(dataset, source, canonical, "doc-a") {
		t.Fatal("the same holder must not be reported twice")
	}
	if !reportOutsideLedgerHolder(dataset, source, canonical, "doc-b") {
		t.Fatal("a different holder is a new fact and must be reported")
	}
	if !reportOutsideLedgerHolder(dataset, "connector:legacy:2", canonical, "doc-a") {
		t.Fatal("another source is a new fact and must be reported")
	}
}
