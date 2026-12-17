package service

// doc/develop/419 row 19: the documents a dataset held before the ledger existed.
//
// The failure is a name that cannot converge. A dataset that predates the ledger can hold
// six engine documents for one source name and a single ledger row on the newest of them;
// the name rule can only name documents the ledger has a row for, so the served revision's
// canonical name stays held by a document nothing in the product can move, and every pass
// refuses with the same sentence. On 151 (2026-12-17) that was 13 sources, every one of
// them byte-identical to the revision the ledger already recorded.
//
// Four claims, one per test:
//
//  1. an older document whose bytes reproduce a recorded revision is adopted (a `legacy`
//     row at a negative revision), and the same audit pass that adopts it frees the
//     canonical name — the whole point of adopting rather than reporting;
//  2. adoption is evidence, not resemblance: a document of the right name, the right size
//     and the wrong bytes is refused, and nothing is written or renamed;
//  3. a document whose name the ledger does not know is left alone — adoption has to know
//     which source a document belongs to, and only the source's name says that;
//  4. a second adoption of the same source does not collide with the first: the revisions
//     count down (-1, -2), which is what keeps `(tenant, dataset, source_key, revision)`
//     unique for a source with several pre-ledger duplicates.
//
// The observation is the ledger and the mock engine: the ledger says what was recorded, the
// engine's names say what the product did to the dataset, and its rename count says whether
// a second pass wrote anything at all.

import (
	"context"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// legacyFixture is the 151 shape: one source, one ledger row on the newest document, and
// older documents of the same source the ledger never recorded.
type legacyFixture struct {
	svc      *Service
	ctx      context.Context
	tenantID string
	dataset  string
	engine   string
	mock     *ragflow.Mock
	source   string
	row      model.IncrementalLedger
	served   string
	content  []byte
}

func newLegacyFixture(t *testing.T) *legacyFixture {
	t.Helper()
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	f := &legacyFixture{
		svc: svc, ctx: ctx, tenantID: tenant.ID, dataset: dataset.ID,
		source:  "connector:legacy:" + dataset.ID,
		content: []byte("kb_sop_notices id=1, exported 2026-12-17\n"),
	}
	summary, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin",
		"kb_sop_notices__id=1.md", f.source, f.content)
	if err != nil {
		t.Fatalf("upload the served revision: %v", err)
	}
	f.served = summary.ID
	links, err := svc.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenant.ID})
	if err != nil {
		t.Fatalf("list dataset links: %v", err)
	}
	for _, link := range links {
		if link.ID == dataset.ID {
			f.engine = link.RAGFlowDatasetID
		}
	}
	if f.engine == "" {
		t.Fatal("the dataset link has no engine dataset id")
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("settle the served revision: %v", err)
	}
	for _, row := range f.rows(t) {
		if row.Revision >= 1 {
			f.row = row
		}
	}
	if f.row.ID == "" {
		t.Fatal("the fixture's upload wrote no ledger row")
	}
	f.mock = svc.RAGFlow.(*ragflow.Mock)
	// The engine's own duplicate handling, reproduced: a second document asking for a name
	// the dataset already has keeps the suffix RAGFlow invents, which is how the served
	// revision ends up wearing `name(2).md` while the source's name stays on a document
	// nobody recorded.
	if err := svc.RAGFlow.RenameDocument(ctx, f.engine, f.served, "kb_sop_notices__id=1(2).md"); err != nil {
		t.Fatalf("give the served revision the engine's duplicate suffix: %v", err)
	}
	return f
}

func (f *legacyFixture) rows(t *testing.T) []model.IncrementalLedger {
	t.Helper()
	rows, err := f.svc.Store.ListIncrementalLedger(f.ctx, f.tenantID, f.dataset)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	return rows
}

func (f *legacyFixture) seed(t *testing.T, name string, content []byte) string {
	t.Helper()
	document, err := f.mock.SeedDocument(f.engine, name, content)
	if err != nil {
		t.Fatalf("seed %q: %v", name, err)
	}
	return document.ID
}

func (f *legacyFixture) engineName(t *testing.T, documentID string) string {
	t.Helper()
	return engineDocumentName(t, f.svc.RAGFlow, f.ctx, f.engine, documentID)
}

// TestAdoptsPreLedgerRevisionsAndFreesTheCanonicalName is row 19's acceptance criterion.
func TestAdoptsPreLedgerRevisionsAndFreesTheCanonicalName(t *testing.T) {
	f := newLegacyFixture(t)
	older := f.seed(t, "kb_sop_notices__id=1.md", f.content)
	olderCopy := f.seed(t, "kb_sop_notices__id=1(1).md", f.content)

	// The report proves the evidence before anything is written: two documents whose bytes
	// reproduce the recorded revision, and no row yet.
	reported, err := f.svc.AdoptLegacyRevisions(f.ctx, f.tenantID, []string{f.dataset}, false)
	if err != nil {
		t.Fatalf("report adoption: %v", err)
	}
	if len(reported) != 2 {
		t.Fatalf("the report named %d candidates, want the 2 pre-ledger documents: %+v", len(reported), reported)
	}
	for _, adoption := range reported {
		if adoption.Verdict != legacyVerdictWouldAct {
			t.Fatalf("a report wrote or refused: verdict %q (%s)", adoption.Verdict, adoption.Reason)
		}
		if adoption.ContentSHA256 != f.row.ContentSHA256 {
			t.Fatalf("reported hash %s, the recorded revision has %s", adoption.ContentSHA256, f.row.ContentSHA256)
		}
	}
	if rows := f.rows(t); len(rows) != 1 {
		t.Fatalf("a report-only pass wrote %d ledger rows, want the 1 it started with", len(rows))
	}
	if got := f.engineName(t, f.served); got != "kb_sop_notices__id=1(2).md" {
		t.Fatalf("a report-only pass renamed the served document to %q", got)
	}

	// The audit pass adopts *and* renames: the name it was about to report as held is the
	// name adoption just freed.
	forceNameAudit(f.svc)
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("audit pass: %v", err)
	}

	rows := f.rows(t)
	if len(rows) != 3 {
		t.Fatalf("the ledger holds %d rows for this source, want 1 served + 2 adopted: %+v", len(rows), rows)
	}
	adopted := 0
	revisions := map[int64]bool{}
	for _, row := range rows {
		if !row.Legacy {
			continue
		}
		adopted++
		revisions[row.Revision] = true
		if row.State != model.IncrementalStateReplaced {
			t.Fatalf("an adopted row is in state %q, want %q: it is retired history, not a revision in flight",
				row.State, model.IncrementalStateReplaced)
		}
		if row.ContentSHA256 != f.row.ContentSHA256 {
			t.Fatalf("adopted row records hash %s, the evidence was %s", row.ContentSHA256, f.row.ContentSHA256)
		}
		if row.Name != f.row.Name {
			t.Fatalf("adopted row carries the engine's name %q, want the source's %q", row.Name, f.row.Name)
		}
	}
	if adopted != 2 || !revisions[-1] || !revisions[-2] {
		t.Fatalf("adopted %d rows at revisions %v, want two at -1 and -2", adopted, revisions)
	}
	if got := f.engineName(t, f.served); got != "kb_sop_notices__id=1.md" {
		t.Fatalf("the served document wears %q, want the canonical name — the name rule never converged", got)
	}
	archived := map[string]bool{f.engineName(t, older): true, f.engineName(t, olderCopy): true}
	for _, name := range []string{"kb_sop_notices__id=1 (legacy).md", "kb_sop_notices__id=1 (legacy 2).md"} {
		if !archived[name] {
			t.Fatalf("the adopted documents wear %v, want both archive names including %q", archived, name)
		}
	}

	// A second pass re-reads the same dataset and writes nothing: the rows are recorded, the
	// names agree with the rule, and the engine sees no call at all.
	renamesBefore := f.mock.RenameDocumentCalls()
	forceNameAudit(f.svc)
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if after := f.mock.RenameDocumentCalls(); after != renamesBefore {
		t.Fatalf("an already-adopted dataset cost %d engine renames on the next pass", after-renamesBefore)
	}
	if rows := f.rows(t); len(rows) != 3 {
		t.Fatalf("the second pass wrote %d ledger rows, want the 3 already there", len(rows))
	}
}

// TestRefusesAPreLedgerDocumentWhoseBytesDoNotMatch pins the evidence: same name, same
// size, different bytes is not a legacy revision — and the size filter alone must not be
// allowed to stand in for the hash.
func TestRefusesAPreLedgerDocumentWhoseBytesDoNotMatch(t *testing.T) {
	f := newLegacyFixture(t)
	impostor := make([]byte, len(f.content))
	copy(impostor, f.content)
	impostor[len(impostor)-2] = 'X'
	if string(impostor) == string(f.content) {
		t.Fatal("the impostor has the same bytes, so this test would prove nothing")
	}
	documentID := f.seed(t, "kb_sop_notices__id=1.md", impostor)

	reported, err := f.svc.AdoptLegacyRevisions(f.ctx, f.tenantID, []string{f.dataset}, true)
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if len(reported) != 1 || reported[0].Verdict != legacyVerdictRefused {
		t.Fatalf("got %+v, want one refused candidate", reported)
	}
	if rows := f.rows(t); len(rows) != 1 {
		t.Fatalf("the ledger holds %d rows, want the 1 served revision only", len(rows))
	}
	if got := f.engineName(t, documentID); got != "kb_sop_notices__id=1.md" {
		t.Fatalf("a refused document was renamed to %q", got)
	}
}

// TestLeavesDocumentsOfUnknownNamesAlone keeps adoption from becoming a sweep: a document
// the ledger has no name for may be anything, and guessing its source would let the ledger
// claim content it never recorded.
func TestLeavesDocumentsOfUnknownNamesAlone(t *testing.T) {
	f := newLegacyFixture(t)
	known := f.seed(t, "kb_sop_notices__id=1.md", f.content)
	stranger := f.seed(t, "unrelated-notes.md", f.content)

	reported, err := f.svc.AdoptLegacyRevisions(f.ctx, f.tenantID, []string{f.dataset}, true)
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if len(reported) != 1 || reported[0].EngineDocumentID != known {
		t.Fatalf("got %+v, want only the document that carries a ledger name", reported)
	}
	if got := f.engineName(t, stranger); got != "unrelated-notes.md" {
		t.Fatalf("a document of an unknown name was renamed to %q", got)
	}
	var legacy int
	for _, row := range f.rows(t) {
		if row.Legacy {
			legacy++
		}
	}
	if legacy != 1 {
		t.Fatalf("adopted %d documents, want exactly the one whose name the ledger knows", legacy)
	}
}

// TestAnUploadAfterAnAdoptionStartsAtRevisionOne is the guard the negative revisions need:
// the ledger's newest row for a source can be a legacy one, and counting up from it would
// write revision 0 — the number the ledger uses for nothing.
func TestAnUploadAfterAnAdoptionStartsAtRevisionOne(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:legacy-only:" + dataset.ID
	if err := svc.Store.CreateIncrementalLedger(ctx, &model.IncrementalLedger{
		TenantID: tenant.ID, DatasetID: dataset.ID, SourceKey: sourceKey, Revision: -1,
		Name: "carried-over.md", ContentSHA256: "deadbeef", ParserPolicyHash: "policy",
		EmbeddingRef: "embed", State: model.IncrementalStateReplaced, Legacy: true,
	}); err != nil {
		t.Fatalf("seed the adopted row: %v", err)
	}
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin",
		"carried-over.md", sourceKey, []byte("new bytes")); err != nil {
		t.Fatalf("upload after an adoption: %v", err)
	}
	newest := int64(-9)
	for _, row := range mustLedgerRows(t, svc, tenant.ID, dataset.ID) {
		if !row.Legacy && row.Revision > newest {
			newest = row.Revision
		}
	}
	if newest != 1 {
		t.Fatalf("the upload after a legacy row was written at revision %d, want 1", newest)
	}
}
