package service

import (
	"context"
	"strings"
	"testing"
	"time"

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
	if _, err := svc.reconcileIncrementalRevisionNames(ctx, link, group, current, docByID); err != nil {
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
	// The attempt is stamped even though the engine refused it. That is the difference
	// between "the pass never looked" (name debt, one narrowed pass is owed) and "the
	// pass looked and the engine said no" (the periodic full sweep retries it): a stamp
	// left unset on failure would list this dataset on every pass forever, which is the
	// full sweep under another name (doc/develop/419 row 20).
	for _, row := range rows {
		if row.RAGFlowDocumentID != second.ID {
			continue
		}
		if row.NameCheckedAt == nil {
			t.Fatalf("a refused rename must still stamp the attempt: %+v", row)
		}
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
	if _, err := svc.reconcileIncrementalRevisionNames(ctx, link, []*model.IncrementalLedger{current}, current, docByID); err != nil {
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

// TestReportCanonicalNameHeldSpeaksOncePerHolder pins the volume rule: the diagnosis is
// a fact about a source, not an event of a scan. On 151 the un-deduplicated version wrote
// 255 INFO lines per pass — the same storm as the warning it replaced, only quieter.
func TestReportCanonicalNameHeldSpeaksOncePerHolder(t *testing.T) {
	const dataset, source, canonical = "ds-1", "connector:legacy:1", "policy.md"
	if !reportCanonicalNameHeld(dataset, source, canonical, "doc-a") {
		t.Fatal("the first sighting must be reported")
	}
	if reportCanonicalNameHeld(dataset, source, canonical, "doc-a") {
		t.Fatal("the same holder must not be reported twice")
	}
	if !reportCanonicalNameHeld(dataset, source, canonical, "doc-b") {
		t.Fatal("a different holder is a new fact and must be reported")
	}
	if !reportCanonicalNameHeld(dataset, "connector:legacy:2", canonical, "doc-a") {
		t.Fatal("another source is a new fact and must be reported")
	}
}

// TestTheAuditAndTheReconcileReadOneRule pins the reason the naming rule became a plan
// (doc/develop/419 row 21): the reconcile executes it and the audit compares the engine
// against it, so a dataset the reconcile has just finished must read as "no drift" to the
// audit. Two implementations of the rule would fail this only when the two disagree about
// some shape of history — which is exactly the bug this test exists to make impossible.
func TestTheAuditAndTheReconcileReadOneRule(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link: %v", err)
	}
	engineDatasetID := link.RAGFlowDatasetID

	documents := make([]string, 0, 3)
	for _, body := range []string{"v1", "v2", "v3"} {
		uploaded, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte(body))
		if err != nil {
			t.Fatalf("upload %s: %v", body, err)
		}
		documents = append(documents, uploaded.ID)
		if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
			t.Fatalf("sync after %s: %v", body, err)
		}
	}
	// Every document wears an engine-chosen name before the reconcile: the uploader's
	// duplicate answers, and one hand-renamed archived revision.
	for index, documentID := range documents {
		if index == 0 {
			continue
		}
		renameEmulatingEngine(t, svc, engineDatasetID, documentID, "policy("+string(rune('0'+index))+").md")
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil || len(rows) == 0 {
		t.Fatalf("read ledger: %v (%d rows)", err, len(rows))
	}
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
	docByID := engineDocumentsByID(t, svc, engineDatasetID)
	// Before the reconcile the audit must see the drift — otherwise the comparison is not
	// reading the engine at all.
	if served := incrementalServedRevisions(rows, docByID); len(served) != 1 || !served[0].drifted {
		t.Fatalf("the audit did not see the drifted names: %+v", served)
	}
	if _, err := svc.reconcileIncrementalRevisionNames(ctx, link, group, current, docByID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// And after it, the same comparison — re-read from the engine, not from the map the
	// reconcile mutated — must find nothing to fix.
	fresh := engineDocumentsByID(t, svc, engineDatasetID)
	if served := incrementalServedRevisions(rows, fresh); len(served) != 1 || served[0].drifted {
		t.Fatalf("the audit still sees drift after the reconcile: %+v", served)
	}
}

// TestDatasetNameSpaceGivesEveryClaimantAName is doc/develop/419 row 25 as a rule rather
// than a patch. The ledger's uniqueness key carries the source (a connector instance), the
// engine's name space is one flat list per dataset, so two sources may legitimately want
// `mysql:rgx_src:id=1.md` and the engine will refuse the second one forever (measured on
// 151: 65 sources in 9 datasets, every window). The rule under test: the claimant with the
// oldest (created_at, source_key) keeps the ledger's name verbatim, every other claimant
// wears `<stem> (src <discriminator>)<ext>`, and the answer does not depend on which row
// was read first, on how many claimants there are, or on a retired revision's opinion.
func TestDatasetNameSpaceGivesEveryClaimantAName(t *testing.T) {
	base := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	const name = "mysql:rgx_src:id=1.md"
	row := func(sourceKey string, createdAt time.Time, state string) *model.IncrementalLedger {
		return &model.IncrementalLedger{SourceKey: sourceKey, Name: name, State: state, CreatedAt: createdAt}
	}
	older := row("connector:123332fd000000000000000000000000:rgx_src", base, model.IncrementalStateActive)
	newer := row("connector:6203c79c000000000000000000000000:rgx_src", base.Add(time.Minute), model.IncrementalStateActive)
	third := row("connector:574f2d73000000000000000000000000:rgx_src", base.Add(2*time.Minute), model.IncrementalStateActive)
	retired := row("connector:aaaa0000000000000000000000000000:rgx_src", base.Add(-time.Hour), model.IncrementalStateReplaced)

	want := map[*model.IncrementalLedger]string{
		older: name,
		newer: "mysql:rgx_src:id=1 (src 6203c79c-fcbb60ed).md",
		third: "mysql:rgx_src:id=1 (src 574f2d73-d006e00d).md",
	}
	// Every read order must answer the same: a rule that depended on the first row read
	// would rename documents back and forth as the ledger's order changed.
	claimants := []*model.IncrementalLedger{older, newer, third}
	for offset := range claimants {
		ordered := append(append([]*model.IncrementalLedger{}, claimants[offset:]...), claimants[:offset]...)
		space := newDatasetNameSpace(ordered)
		for _, claim := range claimants {
			if got := space.canonicalName(claim.SourceKey, claim.Name); got != want[claim] {
				t.Fatalf("read order %d: source %s wears %q, want %q", offset, claim.SourceKey, got, want[claim])
			}
		}
	}
	// Admitting a fourth claimant does not disturb the names already handed out.
	space := newDatasetNameSpace([]*model.IncrementalLedger{third, newer, older})
	if got := space.canonicalName(newer.SourceKey, newer.Name); got != want[newer] {
		t.Fatalf("a third claimant renamed an existing one: %q", got)
	}
	// A retired revision does not claim a name: it is archived as `name (rev N).ext`.
	if got := newDatasetNameSpace([]*model.IncrementalLedger{retired, newer}).canonicalName(newer.SourceKey, newer.Name); got != name {
		t.Fatalf("a retired revision took the bare name: %q", got)
	}
	// A revision in flight or awaiting review already has an engine document and will be
	// served, so it contends for the name before it becomes active. Otherwise the winner
	// would depend on which row a scan happened to settle first.
	parsingOlder := row("connector:11111111000000000000000000000000:rgx_src", base.Add(-2*time.Minute), model.IncrementalStateParsing)
	space = newDatasetNameSpace([]*model.IncrementalLedger{parsingOlder, newer})
	if got := space.canonicalName(parsingOlder.SourceKey, parsingOlder.Name); got != name {
		t.Fatalf("the parsing claimant did not keep its name: %q", got)
	}
	if got := space.canonicalName(newer.SourceKey, newer.Name); got != want[newer] {
		t.Fatalf("a parsing claimant did not qualify the active one: %q", got)
	}
	reviewOlder := row("connector:22222222000000000000000000000000:rgx_src", base.Add(-2*time.Minute), model.IncrementalStateNeedsReview)
	space = newDatasetNameSpace([]*model.IncrementalLedger{reviewOlder, newer})
	if got := space.canonicalName(newer.SourceKey, newer.Name); got != want[newer] {
		t.Fatalf("a needs_review claimant did not qualify the active one: %q", got)
	}
	// Failed and removed revisions claim nothing: their engine document is not served.
	failedOlder := row("connector:33333333000000000000000000000000:rgx_src", base.Add(-2*time.Minute), model.IncrementalStateFailed)
	tombstoneOlder := row("connector:44444444000000000000000000000000:rgx_src", base.Add(-2*time.Minute), model.IncrementalStateTombstone)
	space = newDatasetNameSpace([]*model.IncrementalLedger{failedOlder, tombstoneOlder, newer})
	if got := space.canonicalName(newer.SourceKey, newer.Name); got != name {
		t.Fatalf("an unserved revision claimed the bare name: %q", got)
	}
	// The same instant is broken by source key, so the answer is still total.
	sameInstant := row("connector:00000000000000000000000000000001:rgx_src", base.Add(time.Minute), model.IncrementalStateActive)
	space = newDatasetNameSpace([]*model.IncrementalLedger{newer, sameInstant})
	if got := space.canonicalName(newer.SourceKey, newer.Name); got != want[newer] {
		t.Fatalf("an equal created_at was not broken by source key: %q", got)
	}
	if got := space.canonicalName(sameInstant.SourceKey, sameInstant.Name); got != name {
		t.Fatalf("the smaller source key did not win the tie: %q", got)
	}
	// Losing the bare-name holder promotes the next claimant, which is one rename and the
	// only way this rule ever moves a document that was already named.
	space = newDatasetNameSpace([]*model.IncrementalLedger{newer, third})
	if got := space.canonicalName(newer.SourceKey, newer.Name); got != name {
		t.Fatalf("the next claimant did not inherit the bare name: %q", got)
	}
	if got := space.canonicalName(third.SourceKey, third.Name); got != want[third] {
		t.Fatalf("the third claimant's name moved: %q", got)
	}
}

// TestReconcileWithOlderSourceStillParsingQualifiesSecond reproduces the 2026-12-28
// SM-07 regression: two sources upload the same name in one dataset, the older one is
// still parsing when the newer one settles, and the newer one must take the qualifier
// instead of treating the older source's engine document as an outside holder.
func TestReconcileWithOlderSourceStillParsingQualifiesSecond(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link: %v", err)
	}
	rootKey := "connector:947e5b38d1144c60a0c0e64f86bb67c8:01-travel-policy.md"
	archiveKey := "connector:947e5b38d1144c60a0c0e64f86bb67c8:archive/01-travel-policy.md"
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "01-travel-policy.md", rootKey, []byte("root")); err != nil {
		t.Fatalf("upload root: %v", err)
	}
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "01-travel-policy.md", archiveKey, []byte("archive")); err != nil {
		t.Fatalf("upload archive: %v", err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("read ledger: %v (%d rows)", err, len(rows))
	}
	base := time.Date(2026, 12, 28, 13, 32, 25, 0, time.UTC)
	pointers := make([]*model.IncrementalLedger, 0, len(rows))
	var current *model.IncrementalLedger
	for index := range rows {
		row := &rows[index]
		// The upload path leaves both rows parsing; pin the order the namespace must use
		// regardless of which owner the store happens to return first.
		row.State = model.IncrementalStateParsing
		if row.SourceKey == archiveKey {
			row.CreatedAt = base.Add(time.Millisecond)
			current = row
		} else {
			row.CreatedAt = base
		}
		pointers = append(pointers, row)
	}
	if current == nil {
		t.Fatal("archive ledger row not found")
	}
	renameEmulatingEngine(t, svc, link.RAGFlowDatasetID, current.RAGFlowDocumentID, "01-travel-policy(1).md")
	docByID := engineDocumentsByID(t, svc, link.RAGFlowDatasetID)

	outcome, err := svc.reconcileIncrementalRevisionNames(ctx, link, pointers, current, docByID)
	if err != nil {
		t.Fatalf("reconcile archive while root is parsing: %v", err)
	}
	if outcome.refused || outcome.renamed != 1 {
		t.Fatalf("outcome = %+v, want one rename and no refusal", outcome)
	}
	names := engineDocumentsByID(t, svc, link.RAGFlowDatasetID)
	if got := names[current.RAGFlowDocumentID].Name; got != "01-travel-policy (src 947e5b38-92ae34b9).md" {
		t.Fatalf("archive document name = %q, want the qualified name", got)
	}
}

// TestSyncTaskProgressFreesBareNameBeforeRestoringWinner pins the database-wide pass:
// the older source's document wears `(1)` while the newer source holds the bare name.
// Both are served in one scan, so the loser must be renamed (and the holder map updated)
// before the winner asks for the freed bare name.
func TestSyncTaskProgressFreesBareNameBeforeRestoringWinner(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link: %v", err)
	}
	rootKey := "connector:947e5b38d1144c60a0c0e64f86bb67c8:01-travel-policy.md"
	archiveKey := "connector:947e5b38d1144c60a0c0e64f86bb67c8:archive/01-travel-policy.md"
	root, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "01-travel-policy.md", rootKey, []byte("root"))
	if err != nil {
		t.Fatalf("upload root: %v", err)
	}
	archive, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "01-travel-policy.md", archiveKey, []byte("archive"))
	if err != nil {
		t.Fatalf("upload archive: %v", err)
	}
	// The oldest claimant's upload landed second in the engine, so it wears `(1)` while
	// the newer claimant holds the bare name.
	renameEmulatingEngine(t, svc, link.RAGFlowDatasetID, root.ID, "01-travel-policy(1).md")
	renameEmulatingEngine(t, svc, link.RAGFlowDatasetID, archive.ID, "01-travel-policy.md")

	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	names := engineDocumentsByID(t, svc, link.RAGFlowDatasetID)
	if got := names[root.ID].Name; got != "01-travel-policy.md" {
		t.Fatalf("older source document name = %q, want the bare name", got)
	}
	if got := names[archive.ID].Name; got != "01-travel-policy (src 947e5b38-92ae34b9).md" {
		t.Fatalf("newer source document name = %q, want the qualified name", got)
	}
}

// TestSameConnectorMultiplePathsGetDistinctNames closes the 491/492 residual: one connector
// may expose the same basename at several paths. The oldest claimant keeps the bare name
// and every other path gets its own stable `<conn8>-<hash8>` qualifier, even though all
// share the connector instance id. Legacy duplicate detection still strips the new suffix.
func TestSameConnectorMultiplePathsGetDistinctNames(t *testing.T) {
	base := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	const connector = "connector:947e5b38d1144c60a0c0e64f86bb67c8:"
	const name = "01-travel-policy.md"
	root := &model.IncrementalLedger{SourceKey: connector + "01-travel-policy.md", Name: name, State: model.IncrementalStateActive, CreatedAt: base}
	archive := &model.IncrementalLedger{SourceKey: connector + "archive/01-travel-policy.md", Name: name, State: model.IncrementalStateActive, CreatedAt: base.Add(time.Minute)}
	other := &model.IncrementalLedger{SourceKey: connector + "other/01-travel-policy.md", Name: name, State: model.IncrementalStateActive, CreatedAt: base.Add(2 * time.Minute)}

	space := newDatasetNameSpace([]*model.IncrementalLedger{other, archive, root})
	if got := space.canonicalName(root.SourceKey, name); got != name {
		t.Fatalf("oldest path wears %q, want the bare name", got)
	}
	archiveName := "01-travel-policy (src 947e5b38-92ae34b9).md"
	otherName := "01-travel-policy (src 947e5b38-ace2ec2d).md"
	if got := space.canonicalName(archive.SourceKey, name); got != archiveName {
		t.Fatalf("archive path wears %q, want %q", got, archiveName)
	}
	if got := space.canonicalName(other.SourceKey, name); got != otherName {
		t.Fatalf("other path wears %q, want %q", got, otherName)
	}
	if got := legacyNameStem("01-travel-policy (src 947e5b38-92ae34b9).md"); got != "01-travel-policy" {
		t.Fatalf("legacy stem of a path-aware qualified name = %q", got)
	}
}

// TestSourceDiscriminatorIsReadableAndStable pins the shape of the qualifier: the first
// 8 of the connector instance plus the digest of the full source key (so two paths of one
// connector differ), and a digest alone for a source with no instance id (a document
// uploaded by hand, a REST page, an S3 object).
func TestSourceDiscriminatorIsReadableAndStable(t *testing.T) {
	if got := sourceDiscriminator("connector:6203c79c11aa22bb33cc44dd55ee66ff:rgx_src"); got != "6203c79c-a5bfbee2" {
		t.Fatalf("connector discriminator is %q, want instance[:8]-keydigest[:8]", got)
	}
	if got := sourceDiscriminator("connector:short:x"); got != "short-d32e30fd" {
		t.Fatalf("a short instance id was cut oddly: %q", got)
	}
	first := sourceDiscriminator("doc:42")
	second := sourceDiscriminator("doc:43")
	if len(first) != 8 || first == second {
		t.Fatalf("non-connector discriminators are not distinct 8-hex: %q / %q", first, second)
	}
	if again := sourceDiscriminator("doc:42"); again != first {
		t.Fatalf("the discriminator is not stable across calls: %q then %q", first, again)
	}
}

// TestQualifiedNamesArchiveTheirRevisions keeps the two rules composable: a source that has
// to qualify its name still archives its retired revisions by revision, so the qualified
// source is checkable by the same invariant as any other ("the names of a source are
// exactly these").
func TestQualifiedNamesArchiveTheirRevisions(t *testing.T) {
	canonical := "mysql:rgx_src:id=1 (src 6203c79c-a5bfbee2).md"
	current := &model.IncrementalLedger{ID: "row-2", Revision: 2, State: model.IncrementalStateActive, RAGFlowDocumentID: "doc-2"}
	retired := &model.IncrementalLedger{ID: "row-1", Revision: 1, State: model.IncrementalStateReplaced, RAGFlowDocumentID: "doc-1"}
	plan := incrementalRevisionNamePlan(canonical, current, []*model.IncrementalLedger{current, retired})
	if len(plan) != 2 {
		t.Fatalf("plan has %d assignments, want the retired revision and the served one", len(plan))
	}
	if plan[0].name != "mysql:rgx_src:id=1 (src 6203c79c-a5bfbee2) (rev 1).md" {
		t.Fatalf("archived name is %q, want the revision suffix after the qualifier", plan[0].name)
	}
	if plan[1].name != canonical || !plan[1].canonical {
		t.Fatalf("the served revision wears %q (canonical=%v), want %q", plan[1].name, plan[1].canonical, canonical)
	}
}
