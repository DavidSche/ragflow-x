package service

// doc/develop/419 row 21: a name that was right and then changed behind the ledger's
// back. The row is settled, stamped, and invisible to every converge signal, so the only
// thing that used to notice was the fifteen-minute full sweep. Four claims, one per test:
//
//  1. a served document renamed in the engine is restored by the next audit, and the
//     engine's own rename count is what proves it — a plan that was computed and skipped
//     and a plan that never ran look identical from inside the service;
//  2. an audit that finds the names correct writes nothing to the engine (the whole point
//     of a periodic re-read is that it is read-only until something is wrong);
//  3. the window belongs to the tenant, so one tenant's audit does not starve another's;
//  4. every dataset is read in every window — the bound is the window, not a budget;
//  5. a source whose canonical name is held by a document the ledger has no row for is
//     reported as *refused*, not as restored: the audit's own numbers must not claim a
//     rename it did not make;
//  6. two sources in one dataset that want one name are given one name each — the later
//     claimant wears a qualifier — so the refusal above is the residue of history, not the
//     rule's normal answer (doc/develop/419 row 25).
//
// The observation is the mock engine: its listing calls say how many datasets were read,
// and its rename calls say whether anything was written.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// forceNameAudit makes the next pass re-read the tenant's names. The fixture's settling
// pass was a full sweep, which claims the audit window (it already looked at every name),
// so a test that wants the audit to run says so instead of waiting five minutes.
func forceNameAudit(svc *Service) {
	svc.convergeNameAuditMu.Lock()
	svc.convergeNameAuditedAt = nil
	svc.convergeNameAuditMu.Unlock()
}

// mustDatasetLinks is the all-tenant link list a pass hands the audit.
func mustDatasetLinks(t *testing.T, svc *Service, ctx context.Context, tenantID string) []model.DatasetLink {
	t.Helper()
	links, err := svc.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenantID})
	if err != nil {
		t.Fatalf("list dataset links: %v", err)
	}
	return links
}

// servingRow reads the ledger row a dataset serves for one source — the row the naming
// rule gives the canonical name to.
func servingRow(t *testing.T, svc *Service, ctx context.Context, tenantID, datasetID, sourceKey string) model.IncrementalLedger {
	t.Helper()
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("read ledger for %s: %v", datasetID, err)
	}
	for _, row := range rows {
		if row.SourceKey == sourceKey && row.State == model.IncrementalStateActive {
			return row
		}
	}
	t.Fatalf("no served row for source %q in dataset %s (rows: %d)", sourceKey, datasetID, len(rows))
	return model.IncrementalLedger{}
}

func engineDocumentName(t *testing.T, client ragflow.Client, ctx context.Context, engineDatasetID, documentID string) string {
	t.Helper()
	documents, err := client.ListDocuments(ctx, engineDatasetID)
	if err != nil {
		t.Fatalf("list documents for %s: %v", engineDatasetID, err)
	}
	for _, document := range documents {
		if document.ID == documentID {
			return document.Name
		}
	}
	t.Fatalf("document %s is not in dataset %s", documentID, engineDatasetID)
	return ""
}

// TestNameAuditRestoresANameChangedOutsideTheLedger is the acceptance criterion of 419
// row 21: rename an in-service document the way a user does in the engine's own UI — no
// ledger row is told — and the next audit puts the canonical name back.
func TestNameAuditRestoresANameChangedOutsideTheLedger(t *testing.T) {
	f := newConvergeFixture(t)
	sourceKey := "connector:converge:" + f.datasetA
	row := servingRow(t, f.svc, f.ctx, f.tenantID, f.datasetA, sourceKey)
	if row.Name == "" {
		t.Fatal("the fixture's served row has no canonical name to restore")
	}
	// The rename happens through the engine, exactly as an operator's would: the name
	// leaves the canonical one and nothing in the ledger learns about it.
	if err := f.svc.RAGFlow.RenameDocument(f.ctx, f.engineA, row.RAGFlowDocumentID, "renamed-outside-the-ledger.md"); err != nil {
		t.Fatalf("rename outside the ledger: %v", err)
	}
	renamesBefore := f.svc.RAGFlow.(*convergeListingClient).Client.(*ragflow.Mock).RenameDocumentCalls()
	if got := engineDocumentName(t, f.svc.RAGFlow, f.ctx, f.engineA, row.RAGFlowDocumentID); got != "renamed-outside-the-ledger.md" {
		t.Fatalf("the engine kept %q, so the drift this test is about did not happen", got)
	}
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("pass after the outside rename: %v", err)
	}
	if got := engineDocumentName(t, f.svc.RAGFlow, f.ctx, f.engineA, row.RAGFlowDocumentID); got != "renamed-outside-the-ledger.md" {
		t.Fatalf("a narrowed pass restored the name without an audit: the audit window was not honoured (%q)", got)
	}

	forceNameAudit(f.svc)
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	if got := engineDocumentName(t, f.svc.RAGFlow, f.ctx, f.engineA, row.RAGFlowDocumentID); got != row.Name {
		t.Fatalf("the audit left the engine name at %q, want the ledger's %q", got, row.Name)
	}
	if after := f.svc.RAGFlow.(*convergeListingClient).Client.(*ragflow.Mock).RenameDocumentCalls(); after != renamesBefore+1 {
		t.Fatalf("the audit performed %d engine renames, want exactly the one drifted document", after-renamesBefore)
	}
}

// TestNameAuditWritesNothingWhenTheNamesAgree keeps the periodic re-read honest: it is a
// read until there is something to fix, so an idle system pays one listing per dataset per
// window and no engine writes at all.
func TestNameAuditWritesNothingWhenTheNamesAgree(t *testing.T) {
	f := newConvergeFixture(t)
	mock := f.svc.RAGFlow.(*convergeListingClient).Client.(*ragflow.Mock)
	before := mock.RenameDocumentCalls()
	forceNameAudit(f.svc)
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	if listed := f.engine.takeListed(); len(listed) != 2 {
		t.Fatalf("the audit read %v, want both settled datasets", listed)
	}
	if after := mock.RenameDocumentCalls(); after != before {
		t.Fatalf("an audit over agreeing names wrote %d renames", after-before)
	}
	// One window, one read: the next pass inside the window must not list anything.
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("pass inside the audit window: %v", err)
	}
	if listed := f.engine.takeListed(); len(listed) != 0 {
		t.Fatalf("a pass inside the audit window listed %v, want nothing", listed)
	}
}

// TestNameAuditWindowIsPerTenant pins the same promise the full sweep makes: a window is
// a cadence for a tenant, not a prize one tenant wins while the others wait. On the test
// bench the shared-stamp version of the *sweep* starved a tenant for twelve hours; the
// audit is the same shape of window and gets the same rule from the start.
func TestNameAuditWindowIsPerTenant(t *testing.T) {
	f := newConvergeFixture(t)
	now := time.Now().UTC()
	forceNameAudit(f.svc)
	if !f.svc.convergeNameAuditDue(now, "tenant-a") {
		t.Fatal("a tenant's first audit must be due")
	}
	if f.svc.convergeNameAuditDue(now.Add(time.Minute), "tenant-a") {
		t.Fatal("a second audit inside the window must not be due")
	}
	if !f.svc.convergeNameAuditDue(now.Add(time.Minute), "tenant-b") {
		t.Fatal("tenant-b was starved by tenant-a's window: the window is not per tenant")
	}
	if !f.svc.convergeNameAuditDue(now.Add(convergeNameAuditDefaultWindow+time.Minute), "tenant-a") {
		t.Fatal("the audit window never elapsed for tenant-a")
	}
}

// TestNameAuditReadsEveryDatasetEveryWindow is the counter-claim to a per-window budget:
// the audit's bound must be "one window", the same for every dataset, and not a rotation
// whose length depends on how many datasets a tenant owns. Two datasets, one window each:
// both are listed, in both windows.
func TestNameAuditReadsEveryDatasetEveryWindow(t *testing.T) {
	f := newConvergeFixture(t)
	for window := 1; window <= 2; window++ {
		forceNameAudit(f.svc)
		if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
			t.Fatalf("window %d: %v", window, err)
		}
		listed := f.engine.takeListed()
		if len(listed) != 2 {
			t.Fatalf("window %d audited %v, want both datasets", window, listed)
		}
	}
}

// TestNameAuditSkipsTheDatasetsThisPassWalked keeps the audit from paying for a listing
// the scan already made: a dataset with unsettled work is walked (and its names
// reconciled) by the pass itself, so the audit only has to look at the quiet ones.
func TestNameAuditSkipsTheDatasetsThisPassWalked(t *testing.T) {
	f := newConvergeFixture(t)
	if _, err := f.svc.UploadDocumentWithSourceKey(f.ctx, f.tenantID, f.datasetB, "admin", "doc.md",
		"connector:converge:"+f.datasetB, []byte("changed body")); err != nil {
		t.Fatalf("second upload: %v", err)
	}
	forceNameAudit(f.svc)
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("pass with one walked dataset: %v", err)
	}
	listed := f.engine.takeListed()
	if len(listed) != 2 {
		t.Fatalf("the pass listed %d datasets, want dataset B (walked) and dataset A (audited)", len(listed))
	}
	counts := map[string]int{}
	for _, id := range listed {
		counts[id]++
	}
	if counts[f.engineB] != 1 {
		t.Fatalf("the walked dataset was listed %d times, want once (the scan)", counts[f.engineB])
	}
	if counts[f.engineA] != 1 {
		t.Fatalf("the quiet dataset was listed %d times, want once (the audit)", counts[f.engineA])
	}
}

// TestNameAuditStampsWhatItLookedAt pins the column's meaning where its two readers
// meet: `name_checked_at` answers "when was this last looked at", and the audit looked.
// A dataset the audit re-read must therefore leave the window carrying the audit's stamp,
// not the settling pass's — otherwise the column measures "the scan looked" while the
// converge scope reads it as "has anybody looked lately".
func TestNameAuditStampsWhatItLookedAt(t *testing.T) {
	f := newConvergeFixture(t)
	sourceKey := "connector:converge:" + f.datasetA
	before := servingRow(t, f.svc, f.ctx, f.tenantID, f.datasetA, sourceKey)
	if before.NameCheckedAt == nil {
		t.Fatal("the settling pass did not stamp the row, so this test cannot tell a new stamp from an absent one")
	}
	// Rewound rather than compared against the settling pass's stamp: two stamps a
	// millisecond apart are the same second in a coarser column, and a test that fails on
	// the clock's resolution teaches nothing about the audit. A day-old stamp is
	// unmistakably old.
	old := time.Now().UTC().Add(-24 * time.Hour)
	if err := f.svc.Store.TouchIncrementalLedgerNameChecked(f.ctx, before.ID, old); err != nil {
		t.Fatalf("rewind the stamp: %v", err)
	}
	forceNameAudit(f.svc)
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	after := servingRow(t, f.svc, f.ctx, f.tenantID, f.datasetA, sourceKey)
	if after.NameCheckedAt == nil || !after.NameCheckedAt.After(old) {
		t.Fatalf("the audit read this dataset's names and left the stamp at %v (rewound to %v)", after.NameCheckedAt, old)
	}
}

// TestNameAuditCallsARefusalWhatItIs is the counter-claim to its own summary line. A
// document the ledger has no row for can wear the canonical name — that is pre-ledger
// history, and 151 still has it (`易用性验收-PostgreSQL`: six documents for one source, one
// ledger row). The reconcile cannot move that holder, so it reports and leaves the source
// alone (incremental_names.go#canonicalNameHolder). The refusal returns no error, so a
// report that counted "reconcile did not fail" as a restore would claim a fix for a
// document it never touched: measured on 151 that is 66 claimed restores against one
// rename.
func TestNameAuditCallsARefusalWhatItIs(t *testing.T) {
	f := newConvergeFixture(t)
	sourceKey := "connector:converge:" + f.datasetA
	row := servingRow(t, f.svc, f.ctx, f.tenantID, f.datasetA, sourceKey)
	if row.Name == "" {
		t.Fatal("the fixture's served row has no canonical name")
	}
	// A document that no ledger row points at, wearing the name this source wants: the
	// shape of every pre-ledger dataset, and the one holder no rename here can free.
	raw := f.svc.RAGFlow.(*convergeListingClient).Client.(*ragflow.Mock)
	holder, err := raw.CreateDocument(f.ctx, f.engineA, &ragflow.DocumentUpload{
		Name: row.Name, Content: []byte("a document the ledger has no row for"),
	})
	if err != nil {
		t.Fatalf("create the outside-ledger holder: %v", err)
	}
	// The served document now wears what the engine invented instead, which is what the
	// drift looks like from the service's side.
	if err := f.svc.RAGFlow.RenameDocument(f.ctx, f.engineA, row.RAGFlowDocumentID, "doc(1).md"); err != nil {
		t.Fatalf("model the engine's duplicate-name suffix: %v", err)
	}
	renamesBefore := raw.RenameDocumentCalls()
	// The settling pass already stamped this row; the audit must move it again, because
	// "looked at" is what the column says. Rewound rather than compared against the
	// settling pass's stamp: two live stamps milliseconds apart are indistinguishable to a
	// test that compares clock readings, and one that fails on the clock's resolution says
	// nothing about the audit. A day-old stamp cannot be mistaken for a fresh one.
	rewound := time.Now().UTC().Add(-24 * time.Hour)
	if err := f.svc.Store.TouchIncrementalLedgerNameChecked(f.ctx, row.ID, rewound); err != nil {
		t.Fatalf("rewind the stamp: %v", err)
	}

	forceNameAudit(f.svc)
	report, err := f.svc.auditIncrementalRevisionNames(f.ctx, f.tenantID,
		mustDatasetLinks(t, f.svc, f.ctx, f.tenantID), map[string]struct{}{})
	if err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	if got := engineDocumentName(t, f.svc.RAGFlow, f.ctx, f.engineA, row.RAGFlowDocumentID); got != "doc(1).md" {
		t.Fatalf("the audit renamed a document whose name an outside-ledger document holds: %q", got)
	}
	if got := engineDocumentName(t, f.svc.RAGFlow, f.ctx, f.engineA, holder.ID); got != row.Name {
		t.Fatalf("the holder lost its name to the source: %q, want %q", got, row.Name)
	}
	if after := raw.RenameDocumentCalls(); after != renamesBefore {
		t.Fatalf("a refused source cost %d engine renames, want none", after-renamesBefore)
	}
	if report.driftedSources != 1 || report.refusedSources != 1 {
		t.Fatalf("report saw %d drifted / %d refused sources, want 1 / 1", report.driftedSources, report.refusedSources)
	}
	if report.restoredRenames != 0 {
		t.Fatalf("the report claims %d restored renames for a refusal", report.restoredRenames)
	}
	if report.restoreFailures != 0 {
		t.Fatalf("a refusal is not a failure: %d reported", report.restoreFailures)
	}
	// The attempt ran, so the row is stamped: the refusal is a fact about the ledger's
	// naming rule, not an unfinished check that the scope should keep walking.
	stamped := servingRow(t, f.svc, f.ctx, f.tenantID, f.datasetA, sourceKey)
	if stamped.NameCheckedAt == nil {
		t.Fatal("the audit looked at a refused source and left no stamp")
	}
	if !stamped.NameCheckedAt.After(rewound) {
		t.Fatalf("the audit looked at a refused source and left the stamp at %v (rewound to %v)", stamped.NameCheckedAt, rewound)
	}
}

// TestTwoSourcesInOneDatasetDoNotFightOverOneName is doc/develop/419 row 25. The ledger's
// uniqueness key carries the source (a connector instance), the engine's name space is one
// flat list per dataset, and nothing stopped two sources from wanting `doc.md`. The rule:
// the claimant with the oldest (created_at, source_key) keeps the ledger's name verbatim,
// every other claimant wears `doc (src <instance>).md`. What this test observes is the
// engine, twice: once that both documents now wear a name of their own, once that a second
// audit writes nothing.
func TestTwoSourcesInOneDatasetDoNotFightOverOneName(t *testing.T) {
	f := newConvergeFixture(t)
	const secondSource = "connector:6203c79c11aa22bb33cc44dd55ee66ff:policy"
	if _, err := f.svc.UploadDocumentWithSourceKey(f.ctx, f.tenantID, f.datasetA, "admin", "doc.md",
		secondSource, []byte("a second source with the same basename")); err != nil {
		t.Fatalf("upload the second source: %v", err)
	}
	// The ledger row is the pass's output, not the upload's.
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("pass that settles the second source: %v", err)
	}
	first := servingRow(t, f.svc, f.ctx, f.tenantID, f.datasetA, "connector:converge:"+f.datasetA)
	second := servingRow(t, f.svc, f.ctx, f.tenantID, f.datasetA, secondSource)
	if first.Name != second.Name {
		t.Fatalf("the fixture did not build a collision: %q vs %q", first.Name, second.Name)
	}
	if first.RAGFlowDocumentID == second.RAGFlowDocumentID {
		t.Fatal("both sources point at one document, so this fixture cannot test a collision")
	}
	// The engine's own answer — the second document cannot keep the basename.
	if err := f.svc.RAGFlow.RenameDocument(f.ctx, f.engineA, second.RAGFlowDocumentID, "doc(1).md"); err != nil {
		t.Fatalf("model the engine's duplicate-name suffix: %v", err)
	}
	raw := f.svc.RAGFlow.(*convergeListingClient).Client.(*ragflow.Mock)
	renamesBefore := raw.RenameDocumentCalls()

	forceNameAudit(f.svc)
	report, err := f.svc.auditIncrementalRevisionNames(f.ctx, f.tenantID,
		mustDatasetLinks(t, f.svc, f.ctx, f.tenantID), map[string]struct{}{})
	if err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	wantQualified := "doc (src 6203c79c-43181d96).md"
	if got := engineDocumentName(t, f.svc.RAGFlow, f.ctx, f.engineA, second.RAGFlowDocumentID); got != wantQualified {
		t.Fatalf("the later claimant wears %q, want %q", got, wantQualified)
	}
	if got := engineDocumentName(t, f.svc.RAGFlow, f.ctx, f.engineA, first.RAGFlowDocumentID); got != "doc.md" {
		t.Fatalf("the older claimant lost the bare name: %q", got)
	}
	if report.refusedSources != 0 {
		t.Fatalf("%d sources are still refused a name the rule can hand out", report.refusedSources)
	}
	if report.restoredRenames != 1 {
		t.Fatalf("the audit renamed %d documents, want the one that had to be qualified", report.restoredRenames)
	}
	// Idempotent: the names the rule gives are the names the next window expects.
	if after := raw.RenameDocumentCalls(); after != renamesBefore+1 {
		t.Fatalf("the first audit wrote %d renames, want 1", after-renamesBefore)
	}
	forceNameAudit(f.svc)
	if _, err := f.svc.auditIncrementalRevisionNames(f.ctx, f.tenantID,
		mustDatasetLinks(t, f.svc, f.ctx, f.tenantID), map[string]struct{}{}); err != nil {
		t.Fatalf("second audit pass: %v", err)
	}
	if after := raw.RenameDocumentCalls(); after != renamesBefore+1 {
		t.Fatalf("the names did not converge: the second audit wrote %d more renames", after-renamesBefore-1)
	}
}
