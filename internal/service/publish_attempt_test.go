package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// D2: the evidence and the exit (doc/366).
//
// Three things are being pinned here, and each one is a way the surface could lie:
//
//   - `can_resolve` and the endpoint's guard are one derivation, so the panel can never
//     offer a button the service refuses (TestPublishAttemptRefusalNamesTheOneExit);
//   - the buckets are disjoint and cover every open row, and totals are computed before
//     the filter, so a filtered page cannot pass for the whole dataset
//     (TestPublishAttemptBucketsPartitionTheDatasetBeforeFiltering);
//   - a release writes through the reconciler's commit/compensation, which means the
//     same revision/engine ordering and the same audit trail — with the operator as the
//     author instead of `system` (TestReleasedAppliedAttemptFinishesThePublish,
//     TestReleasedNotAppliedAttemptGivesTheSlotBack).

func TestPublishAttemptRefusalNamesTheOneExitEachRowHas(t *testing.T) {
	enginePhase := func(phase string) *model.VersionPublishAttempt {
		return &model.VersionPublishAttempt{State: model.VersionPublishRAGFlowUpdate, EnginePhase: phase}
	}
	cases := []struct {
		name       string
		attempt    *model.VersionPublishAttempt
		resolvable bool
		mentions   string
	}{
		{
			name: "a nil row is not a row", attempt: nil,
			resolvable: false, mentions: "not found",
		},
		{
			// The worker gave up; nothing else can move this record.
			name: "manual review waits for a human", attempt: &model.VersionPublishAttempt{State: model.VersionPublishManualReview},
			resolvable: true,
		},
		{
			// In flight inside its budget: the reconciler still owns the claim.
			name: "an in-flight publish is not the operator's", attempt: &model.VersionPublishAttempt{State: model.VersionPublishPreparing, Attempts: 1},
			resolvable: false, mentions: "reconciler still owns",
		},
		{
			// 50331's dead end: the engine was written and could not be proven rolled
			// back, so the row is deliberately open and no worker will claim it.
			name:       "a proven compensation debt is releasable",
			attempt:    enginePhase(model.VersionPublishStepCompensationRequired),
			resolvable: true,
		},
		{
			// Budget spent means the claim query stops picking it up; the engine is not
			// provably untouched (that case becomes manual_review).
			name:       "a spent budget with an unprovable engine is releasable",
			attempt:    &model.VersionPublishAttempt{State: model.VersionPublishRAGFlowUpdate, Attempts: versionPublishMaxAttempts + 1},
			resolvable: true,
		},
		{
			// Boundary: the row is releasable only *after* the budget is exceeded, because
			// the reconciler still claims it while Attempts <= max.
			name:       "the last in-budget attempt is still the reconciler's",
			attempt:    &model.VersionPublishAttempt{State: model.VersionPublishRAGFlowUpdate, Attempts: versionPublishMaxAttempts},
			resolvable: false, mentions: "reconciler still owns",
		},
		{
			// Releasing this row frees the slot while the intent still says the revision
			// may not go online: the door is the decision endpoint.
			name: "a blocked intent is decided, not released", attempt: &model.VersionPublishAttempt{State: model.VersionPublishBlocked, BlockedReason: model.PublishBlockedNeedsReview},
			resolvable: false, mentions: "publish intent",
		},
		{
			name: "a closed row has nothing to release", attempt: &model.VersionPublishAttempt{State: model.VersionPublishCommitted},
			resolvable: false, mentions: "already closed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refusal := PublishAttemptResolveRefusal(tc.attempt)
			if got := refusal == ""; got != tc.resolvable {
				t.Fatalf("resolvable = %t, want %t (refusal %q)", got, tc.resolvable, refusal)
			}
			if PublishAttemptResolvable(tc.attempt) != tc.resolvable {
				t.Fatalf("PublishAttemptResolvable disagrees with PublishAttemptResolveRefusal: %q", refusal)
			}
			if tc.mentions != "" && !strings.Contains(refusal, tc.mentions) {
				t.Fatalf("refusal %q does not name the way out (%q)", refusal, tc.mentions)
			}
		})
	}
}

// seedOpenAttempt writes an open attempt for a fresh logical document in the fixture's
// dataset. Several documents are needed because the partial unique index permits one
// *blocking* attempt per document, not one per dataset.
func seedOpenAttempt(t *testing.T, svc *Service, ctx context.Context, tenant *model.Tenant, datasetID, name, state string, attempts int, enginePhase string) (*model.LogicalDocument, *model.DocumentVersion) {
	t.Helper()
	logical, err := svc.CreateLogicalDocument(ctx, tenant.ID, "admin", LogicalDocumentInput{
		DatasetID: datasetID, Name: name, SourceURI: "connector:" + name,
	})
	if err != nil {
		t.Fatalf("create logical document %s: %v", name, err)
	}
	digest := sha256.Sum256([]byte("held-attempt:" + name))
	version, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
		hex.EncodeToString(digest[:]), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), nil,
	))
	if err != nil {
		t.Fatalf("create version %s: %v", name, err)
	}
	if err := svc.Store.CreateVersionPublishAttempt(ctx, &model.VersionPublishAttempt{
		ID: id.New(), TenantID: tenant.ID, LogicalDocumentID: logical.ID,
		NewVersionID: version.ID, State: state, Attempts: attempts, EnginePhase: enginePhase,
		SourceStatus: model.DocumentVersionDraft, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed %s attempt: %v", state, err)
	}
	return logical, version
}

func TestPublishAttemptBucketsPartitionTheDatasetBeforeFiltering(t *testing.T) {
	svc, ctx, tenant, dataset, _, _ := publishGateFixture(t)
	resolvableLogical, _ := seedOpenAttempt(t, svc, ctx, tenant, dataset.ID, "held", model.VersionPublishManualReview, 1, model.VersionPublishStepNewEnabled)
	flyingLogical, flyingVersion := seedOpenAttempt(t, svc, ctx, tenant, dataset.ID, "flying", model.VersionPublishPreparing, 1, "")
	blockedLogical, _ := seedOpenAttempt(t, svc, ctx, tenant, dataset.ID, "refused", model.VersionPublishBlocked, 0, "")

	list, err := svc.ListDatasetPublishAttempts(ctx, tenant.ID, dataset.ID, PublishAttemptFilter{}, 1, 50)
	if err != nil {
		t.Fatalf("list publish attempts: %v", err)
	}
	if got := list.Totals; got != (PublishAttemptTotals{Open: 3, Resolvable: 1, Blocked: 1, Reconciling: 1}) {
		t.Fatalf("totals = %+v, want one row in each disjoint bucket", got)
	}
	if got := list.Totals.Resolvable + list.Totals.Blocked + list.Totals.Reconciling; got != list.Totals.Open {
		t.Fatalf("buckets sum to %d but open is %d: the reader's own check must hold", got, list.Totals.Open)
	}
	if len(list.Items) != 3 {
		t.Fatalf("items = %d, want every open row", len(list.Items))
	}
	byDocument := map[string]PublishAttemptItem{}
	for _, item := range list.Items {
		byDocument[item.LogicalDocumentID] = item
	}
	held := byDocument[resolvableLogical.ID]
	if !held.CanResolve || held.ResolveRefusal != "" {
		t.Fatalf("held row = %+v, want can_resolve with no refusal", held)
	}
	if held.DocumentName != "held" {
		t.Fatalf("document_name = %q, want the label the panel draws", held.DocumentName)
	}
	// The list is a pessimistic read: it reports what the *row* proves
	// (`VersionPublishEnginePhase` over the state), not the `engine_phase` a writer
	// claimed. A `preparing` row proves `unknown`, so a panel cannot present it as if
	// the engine had been written.
	flying := byDocument[flyingLogical.ID]
	if flying.ProvablePhase != model.VersionPublishEngineUnknown {
		t.Fatalf("provable phase of a preparing row = %q, want %q", flying.ProvablePhase, model.VersionPublishEngineUnknown)
	}
	if flying.CanResolve || !strings.Contains(flying.ResolveRefusal, "reconciler still owns") {
		t.Fatalf("in-flight row = %+v, want can_resolve=false naming the reconciler", flying)
	}
	if flying.Version != flyingVersion.Version {
		t.Fatalf("row version number = %d, want %d", flying.Version, flyingVersion.Version)
	}
	refused := byDocument[blockedLogical.ID]
	if refused.CanResolve {
		t.Fatalf("blocked row = %+v, want can_resolve=false", refused)
	}
	if !strings.Contains(refused.ResolveRefusal, "publish intent") {
		t.Fatalf("blocked refusal = %q, want the intent decision named", refused.ResolveRefusal)
	}

	// A filter narrows the page, never the totals: the panel shows "one of three is
	// waiting for you" while displaying only that one.
	only := true
	filtered, err := svc.ListDatasetPublishAttempts(ctx, tenant.ID, dataset.ID, PublishAttemptFilter{Resolvable: &only}, 1, 50)
	if err != nil {
		t.Fatalf("filter resolvable: %v", err)
	}
	if len(filtered.Items) != 1 || filtered.Items[0].LogicalDocumentID != resolvableLogical.ID {
		t.Fatalf("filtered items = %+v, want only the held row", filtered.Items)
	}
	if filtered.Totals != list.Totals {
		t.Fatalf("filtered totals = %+v, want the dataset's %+v", filtered.Totals, list.Totals)
	}

	blockedOnly, err := svc.ListDatasetPublishAttempts(ctx, tenant.ID, dataset.ID, PublishAttemptFilter{State: model.VersionPublishBlocked}, 1, 50)
	if err != nil {
		t.Fatalf("filter state: %v", err)
	}
	if len(blockedOnly.Items) != 1 || blockedOnly.Items[0].LogicalDocumentID != blockedLogical.ID {
		t.Fatalf("state filter = %+v, want the blocked row", blockedOnly.Items)
	}

	// An unknown state is a 400, not an empty page: an empty page would tell the caller
	// the dataset is clear when the filter is what is wrong.
	if _, err := svc.ListDatasetPublishAttempts(ctx, tenant.ID, dataset.ID, PublishAttemptFilter{State: "flying"}, 1, 50); err == nil {
		t.Fatal("an unknown state filter must be refused")
	} else if httpErr, ok := err.(*httperr.Error); !ok || httpErr.Code != 40090 {
		t.Fatalf("unknown state filter error = %v, want 40090", err)
	}

	// Paging past the end is an empty page with honest totals, never a shorter report.
	past, err := svc.ListDatasetPublishAttempts(ctx, tenant.ID, dataset.ID, PublishAttemptFilter{}, 9, 50)
	if err != nil {
		t.Fatalf("page past the end: %v", err)
	}
	if len(past.Items) != 0 || past.Totals.Open != 3 || past.Page != 9 {
		t.Fatalf("past-the-end page = %+v, want empty items with the dataset totals", past)
	}
}

// releasedFixture seeds the reconciler fixture with a held attempt and makes the engine
// show whichever snapshot the test needs.
func releasedFixture(t *testing.T, name string, state string) *versionPublishReconcilerFixture {
	t.Helper()
	fixture := createVersionPublishReconcilerFixture(t, name)
	_ = fixture.seedAttempt(t, state, time.Now().UTC().Add(-2*time.Minute))
	return fixture
}

func (f *versionPublishReconcilerFixture) pointEngineAt(t *testing.T, snapshot map[string]map[string]interface{}) {
	t.Helper()
	for documentID, metadata := range snapshot {
		if err := f.svc.RAGFlow.ReplaceDatasetDocumentMetadata(f.ctx, f.dataset.RAGFlowDatasetID, documentID, metadata); err != nil {
			t.Fatalf("point engine at snapshot: %v", err)
		}
	}
}

func (f *versionPublishReconcilerFixture) desiredSnapshot(t *testing.T) map[string]map[string]interface{} {
	t.Helper()
	return map[string]map[string]interface{}{
		f.previous.RAGFlowDocumentID: documentVersionMetadata(mustMetadata(t, f, f.previousDoc), f.logical, f.previous, f.new.EffectiveFrom),
		f.new.RAGFlowDocumentID:      documentVersionMetadata(mustMetadata(t, f, f.newDoc), f.logical, f.new, time.Time{}),
	}
}

func (f *versionPublishReconcilerFixture) rollbackSnapshot(t *testing.T) map[string]map[string]interface{} {
	t.Helper()
	return map[string]map[string]interface{}{
		f.previous.RAGFlowDocumentID: copyDocumentMetadata(mustMetadata(t, f, f.previousDoc)),
		f.new.RAGFlowDocumentID:      copyDocumentMetadata(mustMetadata(t, f, f.newDoc)),
	}
}

// TestEngineVerdictNeverRescuesAnUnprovableMetadataState pins the two pure functions
// both writers share. The release must not be able to accept a declaration the
// reconciler would have refused, so the fold is tested where it is decided.
func TestEngineVerdictNeverRescuesAnUnprovableMetadataState(t *testing.T) {
	applied := publishMetadataVerdict(model.VersionPublishEngineApplied)
	notApplied := publishMetadataVerdict(model.VersionPublishEngineNotApplied)
	unknown := publishMetadataVerdict(model.VersionPublishEngineUnknown)

	if applied.Phase != model.VersionPublishEngineApplied || applied.Detail == "" {
		t.Fatalf("metadata matching the desired snapshot = %+v", applied)
	}
	if notApplied.Phase != model.VersionPublishEngineNotApplied {
		t.Fatalf("metadata matching the rollback snapshot = %+v", notApplied)
	}
	if unknown.Phase != model.VersionPublishEngineUnknown {
		t.Fatalf("metadata matching neither snapshot = %+v", unknown)
	}

	cases := []struct {
		name        string
		base        publishEngineVerdict
		enabled     bool
		found       bool
		wantPhase   string
		wantMissing bool
	}{
		{name: "held and served", base: applied, enabled: true, found: true, wantPhase: model.VersionPublishEngineApplied},
		{name: "held but disabled", base: applied, enabled: false, found: true, wantPhase: model.VersionPublishEngineNotApplied},
		{name: "held by a document that is gone", base: applied, found: false, wantPhase: model.VersionPublishEngineUnknown, wantMissing: true},
		// The flag may not upgrade a state the metadata could not prove: "unknown with
		// the document enabled" is still unknown.
		{name: "the flag cannot rescue unknown", base: unknown, enabled: true, found: true, wantPhase: model.VersionPublishEngineUnknown},
		{name: "the flag cannot rescue a rollback snapshot", base: notApplied, enabled: true, found: true, wantPhase: model.VersionPublishEngineNotApplied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdict := publishEnabledVerdict(tc.base, tc.enabled, tc.found)
			if verdict.Phase != tc.wantPhase || verdict.Missing != tc.wantMissing {
				t.Fatalf("verdict = %+v, want phase %q missing=%t", verdict, tc.wantPhase, tc.wantMissing)
			}
			if verdict.Detail == "" {
				t.Fatalf("verdict %+v has no sentence to show an operator", verdict)
			}
		})
	}
}

// disabledDocumentRecorder answers the enable flag from its own map. The shared test
// recorder forces `enabled` for everything because most suites are about ordering; a
// test about the *proof* needs a document the engine can report as off.
type disabledDocumentRecorder struct {
	ragflow.Client
	off map[string]bool
}

func (r *disabledDocumentRecorder) ListDocuments(ctx context.Context, datasetID string) ([]ragflow.Document, error) {
	documents, err := r.Client.ListDocuments(ctx, datasetID)
	if err != nil {
		return nil, err
	}
	for index := range documents {
		if r.off[documents[index].ID] {
			documents[index].Enabled = "0"
		} else {
			documents[index].Enabled = "1"
		}
	}
	return documents, nil
}

func TestReleaseRefusesADeclarationTheEnableFlagContradicts(t *testing.T) {
	fixture := releasedFixture(t, "Released Disabled Document", model.VersionPublishManualReview)
	desired := fixture.desiredSnapshot(t)
	rollback := fixture.rollbackSnapshot(t)
	fixture.pointEngineAt(t, desired)
	fixture.svc.RAGFlow = &disabledDocumentRecorder{Client: fixture.svc.RAGFlow, off: map[string]bool{fixture.newDoc: true}}
	attemptID := attemptIDFor(t, fixture)

	// The metadata holds the new revision, so the reconciler would not call this
	// untouched either — but the reason a human must not declare `applied` here is the
	// flag: retrieval filters on it, and nothing is being served.
	_, err := fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attemptID, PublishAttemptResolutionInput{
		Resolution: PublishResolutionApplied, Reason: "the metadata is written",
	})
	httpErr, ok := err.(*httperr.Error)
	if !ok || httpErr.Code != httperr.CodePublishAttemptEngineMismatch {
		t.Fatalf("applied against a disabled document = %v, want %d", err, httperr.CodePublishAttemptEngineMismatch)
	}
	if !strings.Contains(httpErr.Message, "disabled") {
		t.Fatalf("message = %q, want the flag named as the reason", httpErr.Message)
	}

	// And `not_applied` is refused too: written-then-disabled is not untouched, even
	// though nothing is served. The only honest answer is "look again".
	_, err = fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attemptID, PublishAttemptResolutionInput{
		Resolution: PublishResolutionNotApplied, Reason: "nothing is being served",
	})
	if httpErr, ok := err.(*httperr.Error); !ok || httpErr.Code != httperr.CodePublishAttemptEngineMismatch {
		t.Fatalf("not_applied against written metadata = %v, want %d", err, httperr.CodePublishAttemptEngineMismatch)
	}
	assertReleaseWroteNothing(t, fixture, attemptID)

	// Restore the engine to the rollback snapshot and enable the document: now the same
	// declaration is provable and accepted, so the refusals above were about the proof
	// and not about the row.
	fixture.svc.RAGFlow = &disabledDocumentRecorder{Client: fixture.svc.RAGFlow.(*disabledDocumentRecorder).Client, off: map[string]bool{}}
	fixture.pointEngineAt(t, rollback)
	if _, err := fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attemptID, PublishAttemptResolutionInput{
		Resolution: PublishResolutionNotApplied, Reason: "the engine is back on the old snapshot",
	}); err != nil {
		t.Fatalf("not_applied once the engine is provably untouched: %v", err)
	}
}

func TestReleasedAppliedAttemptFinishesThePublishThroughTheCommitPath(t *testing.T) {
	fixture := releasedFixture(t, "Released Applied", model.VersionPublishManualReview)
	fixture.pointEngineAt(t, fixture.desiredSnapshot(t))

	result, err := fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attemptIDFor(t, fixture), PublishAttemptResolutionInput{
		Resolution: PublishResolutionApplied, Reason: "RAGFlow shows the new metadata and the document is enabled",
	})
	if err != nil {
		t.Fatalf("release applied: %v", err)
	}
	if result.ObservedEnginePhase != model.VersionPublishEngineApplied {
		t.Fatalf("observed phase = %q, want the proof the release checked", result.ObservedEnginePhase)
	}
	// The payload echoes the actor the audit was signed with. The console prints this name
	// instead of its own identity, so a proxy or an impersonating session cannot put a name
	// on the audit that the console invented.
	if result.ReleasedBy != "admin" {
		t.Fatalf("released_by = %q, want the actor the audit recorded", result.ReleasedBy)
	}
	if result.ResolvedAt.IsZero() || result.ResolvedAt.After(time.Now().UTC()) {
		t.Fatalf("resolved_at = %v, want the moment the release was written", result.ResolvedAt)
	}
	// The release runs the reconciler's commit, post-commit cleanup included: the old
	// engine document is disabled and the row ends where a direct publish ends. If the
	// release had its own write path, this step would be the one it skipped.
	if result.Attempt.State != model.VersionPublishCommitted {
		t.Fatalf("attempt after release = %+v, want committed", result.Attempt)
	}
	if result.Attempt.EnginePhase != model.VersionPublishStepOldDisabled {
		t.Fatalf("engine phase after release = %q, want %q (the shared post-commit debt)", result.Attempt.EnginePhase, model.VersionPublishStepOldDisabled)
	}
	if open, err := fixture.svc.Store.GetOpenVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, fixture.logical.ID); err != nil || open != nil {
		t.Fatalf("released row must not linger in the open index: %+v err=%v", open, err)
	}
	newVersion, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if err != nil || newVersion.Status != model.DocumentVersionActive {
		t.Fatalf("released new version = %+v err=%v", newVersion, err)
	}
	previous, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.previous.ID)
	if err != nil || previous.Status != model.DocumentVersionSuperseded {
		t.Fatalf("released previous version = %+v err=%v", previous, err)
	}
	// The slot is what the operator actually bought back.
	if open, err := fixture.svc.Store.GetOpenVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, fixture.logical.ID); err != nil || open != nil {
		t.Fatalf("open attempt after release = %+v err=%v, want none", open, err)
	}
	events, err := fixture.svc.Store.ClaimOutboxEvents(fixture.ctx, 10, time.Now().UTC(), time.Minute)
	if err != nil || len(events) != 1 || events[0].EventType != model.EventTypeDocumentVersionPublished {
		t.Fatalf("release outbox events = %+v err=%v, want one published event", events, err)
	}
	audits, err := fixture.svc.Store.ListAuditsAll(fixture.ctx, fixture.tenant.ID)
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	var released *model.AuditLog
	for index := range audits {
		if audits[index].Action == "document_version.publish.released" {
			released = &audits[index]
		}
	}
	if released == nil {
		t.Fatalf("no release audit among %d rows", len(audits))
		return
	}
	if released.UserID != "admin" {
		t.Fatalf("release audit author = %q, want the operator rather than system", released.UserID)
	}
	var detail map[string]interface{}
	if err := json.Unmarshal([]byte(released.DetailJSON), &detail); err != nil {
		t.Fatalf("decode release audit detail: %v", err)
	}
	if detail["released_by"] != "admin" || detail["resolution"] != PublishResolutionApplied {
		t.Fatalf("release audit detail = %v, want the operator and the declaration", detail)
	}
	if detail["reason"] == "" || detail["reason"] == nil {
		t.Fatalf("release audit detail = %v, want the reason the human gave", detail)
	}
}

func TestReleasedNotAppliedAttemptGivesTheSlotBack(t *testing.T) {
	fixture := releasedFixture(t, "Released Not Applied", model.VersionPublishManualReview)
	fixture.pointEngineAt(t, fixture.rollbackSnapshot(t))

	result, err := fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attemptIDFor(t, fixture), PublishAttemptResolutionInput{
		Resolution: PublishResolutionNotApplied, Reason: "RAGFlow still holds the old snapshot",
	})
	if err != nil {
		t.Fatalf("release not_applied: %v", err)
	}
	if result.ObservedEnginePhase != model.VersionPublishEngineNotApplied {
		t.Fatalf("observed phase = %q", result.ObservedEnginePhase)
	}
	if result.RevisionStatusRestored != model.DocumentVersionDraft || result.RevisionNote != "" {
		t.Fatalf("resolution = %+v, want the recorded source status restored", result)
	}
	newVersion, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if err != nil || newVersion.Status != model.DocumentVersionDraft {
		t.Fatalf("compensated new version = %+v err=%v", newVersion, err)
	}
	if result.Attempt.State != model.VersionPublishCompensated {
		t.Fatalf("attempt after release = %+v, want compensated", result.Attempt)
	}
	if open, err := fixture.svc.Store.GetOpenVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, fixture.logical.ID); err != nil || open != nil {
		t.Fatalf("open attempt after release = %+v err=%v, want none", open, err)
	}
	previous, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.previous.ID)
	if err != nil || previous.Status != model.DocumentVersionActive {
		t.Fatalf("previous version after compensation = %+v err=%v, want still active", previous, err)
	}
}

func TestReleaseLeavesTheRevisionAloneWhenItCannotRestoreAStatus(t *testing.T) {
	fixture := releasedFixture(t, "Released No Source Status", model.VersionPublishManualReview)
	attempt := attemptRow(t, fixture)
	attempt.SourceStatus = ""
	if err := fixture.svc.Store.UpdateVersionPublishAttempt(fixture.ctx, attempt); err != nil {
		t.Fatalf("clear source status: %v", err)
	}
	fixture.pointEngineAt(t, fixture.rollbackSnapshot(t))

	result, err := fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attempt.ID, PublishAttemptResolutionInput{
		Resolution: PublishResolutionNotApplied, Reason: "engine untouched, but the row never recorded where to put the revision",
	})
	if err != nil {
		t.Fatalf("release not_applied: %v", err)
	}
	// The human may leave the revision where it is and say so; the reconciler may not.
	if result.RevisionStatusRestored != "" || result.RevisionNote == "" {
		t.Fatalf("resolution = %+v, want an empty restore with the note that explains it", result)
	}
	newVersion, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if err != nil || newVersion.Status != model.DocumentVersionPublishing {
		t.Fatalf("revision after release = %+v err=%v, want untouched", newVersion, err)
	}
	if result.Attempt.State != model.VersionPublishCompensated {
		t.Fatalf("attempt = %+v, want the slot released anyway", result.Attempt)
	}
	audits, err := fixture.svc.Store.ListAuditsAll(fixture.ctx, fixture.tenant.ID)
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	var found bool
	for index := range audits {
		if audits[index].Action != "document_version.publish.released" {
			continue
		}
		var detail map[string]interface{}
		if err := json.Unmarshal([]byte(audits[index].DetailJSON), &detail); err != nil {
			t.Fatalf("decode release audit: %v", err)
		}
		if detail["revision_status_restored"] != false {
			t.Fatalf("audit detail = %v, want revision_status_restored=false", detail)
		}
		found = true
	}
	if !found {
		t.Fatal("no release audit recorded")
	}
}

func TestReleaseRefusesADeclarationTheEngineDoesNotSupport(t *testing.T) {
	fixture := releasedFixture(t, "Released Mismatch", model.VersionPublishManualReview)
	attemptID := attemptIDFor(t, fixture)
	// Both snapshots describe the engine *before* either is written to it; reading them
	// between the two moves would make the second one a copy of the first.
	rollback := fixture.rollbackSnapshot(t)
	desired := fixture.desiredSnapshot(t)

	// The engine holds the new revision, and the operator says it was never touched.
	fixture.pointEngineAt(t, desired)
	assertEngineMismatch(t, fixture, attemptID, PublishResolutionNotApplied, "not provably untouched")

	// And the other way round: the engine still shows the old specification, and the
	// operator declares the publish done.
	fixture.pointEngineAt(t, rollback)
	assertEngineMismatch(t, fixture, attemptID, PublishResolutionApplied, "does not hold this revision")

	// A read that fails is not a refusal: it must be retryable, not a verdict.
	fixture.svc.RAGFlow = failingMetadataReadClient{Client: fixture.svc.RAGFlow}
	_, err := fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attemptID, PublishAttemptResolutionInput{
		Resolution: PublishResolutionApplied, Reason: "the engine is fine, I promise",
	})
	if err == nil {
		t.Fatal("an unreadable engine must not produce a release")
	}
	httpErr, ok := err.(*httperr.Error)
	if !ok || httpErr.Status != 502 || httpErr.Code != 50200 {
		t.Fatalf("unreadable engine error = %v, want 502/50200 (retryable, not evidence)", err)
	}
	assertReleaseWroteNothing(t, fixture, attemptID)
}

func assertEngineMismatch(t *testing.T, fixture *versionPublishReconcilerFixture, attemptID, resolution, mentions string) {
	t.Helper()
	_, err := fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attemptID, PublishAttemptResolutionInput{
		Resolution: resolution, Reason: "operator declares " + resolution,
	})
	if err == nil {
		t.Fatalf("release %s against an engine that disagrees must fail", resolution)
	}
	httpErr, ok := err.(*httperr.Error)
	if !ok || httpErr.Code != httperr.CodePublishAttemptEngineMismatch {
		t.Fatalf("mismatch error = %v, want %d", err, httperr.CodePublishAttemptEngineMismatch)
	}
	if !strings.Contains(httpErr.Message, mentions) {
		t.Fatalf("mismatch message = %q, want it to name what disagrees (%q)", httpErr.Message, mentions)
	}
	assertReleaseWroteNothing(t, fixture, attemptID)
}

func assertReleaseWroteNothing(t *testing.T, fixture *versionPublishReconcilerFixture, attemptID string) {
	t.Helper()
	attempt, err := fixture.svc.Store.GetVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, attemptID)
	if err != nil || attempt.State != model.VersionPublishManualReview {
		t.Fatalf("attempt after a refused release = %+v err=%v, want it untouched", attempt, err)
	}
	newVersion, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if err != nil || newVersion.Status != model.DocumentVersionPublishing {
		t.Fatalf("revision after a refused release = %+v err=%v, want it untouched", newVersion, err)
	}
	previous, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.previous.ID)
	if err != nil || previous.Status != model.DocumentVersionActive {
		t.Fatalf("previous revision after a refused release = %+v err=%v, want it untouched", previous, err)
	}
	audits, err := fixture.svc.Store.ListAuditsAll(fixture.ctx, fixture.tenant.ID)
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	for index := range audits {
		if audits[index].Action == "document_version.publish.released" {
			t.Fatal("a refused release must not be audited as a release")
		}
	}
}

func TestReleaseRefusesABlockedIntentAndNamesTheDecision(t *testing.T) {
	svc, ctx, tenant, dataset, _, _ := publishGateFixture(t)
	logical, _ := seedOpenAttempt(t, svc, ctx, tenant, dataset.ID, "refused", model.VersionPublishBlocked, 0, "")
	attemptID := ""
	if attempts, _, err := svc.ListVersionPublishAttempts(ctx, tenant.ID, logical.ID, 1, 10); err == nil && len(attempts) == 1 {
		attemptID = attempts[0].ID
	}
	if attemptID == "" {
		t.Fatal("seeded blocked attempt not found")
	}
	_, err := svc.ResolveVersionPublishAttempt(ctx, tenant.ID, "admin", logical.ID, attemptID, PublishAttemptResolutionInput{
		Resolution: PublishResolutionNotApplied, Reason: "nothing was sent to the engine",
	})
	httpErr, ok := err.(*httperr.Error)
	if !ok || httpErr.Code != httperr.CodePublishAttemptNotResolvable {
		t.Fatalf("blocked release error = %v, want %d", err, httperr.CodePublishAttemptNotResolvable)
	}
	if !strings.Contains(httpErr.Message, "publish intent") {
		t.Fatalf("blocked release message = %q, want the door named", httpErr.Message)
	}
}

func TestReleaseValidatesTheDeclarationBeforeReadingTheEngine(t *testing.T) {
	fixture := releasedFixture(t, "Released Validation", model.VersionPublishManualReview)
	attemptID := attemptIDFor(t, fixture)
	fixture.svc.RAGFlow = failingMetadataReadClient{Client: fixture.svc.RAGFlow}
	cases := []struct {
		name  string
		input PublishAttemptResolutionInput
	}{
		{name: "unknown resolution", input: PublishAttemptResolutionInput{Resolution: "unknown", Reason: "x"}},
		{name: "no reason", input: PublishAttemptResolutionInput{Resolution: PublishResolutionApplied}},
		{name: "reason too long", input: PublishAttemptResolutionInput{Resolution: PublishResolutionApplied, Reason: strings.Repeat("x", 513)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := fixture.svc.ResolveVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, attemptID, tc.input)
			httpErr, ok := err.(*httperr.Error)
			if !ok || httpErr.Code != 40090 {
				t.Fatalf("error = %v, want 40090 before any engine read", err)
			}
		})
	}
}

func attemptIDFor(t *testing.T, fixture *versionPublishReconcilerFixture) string {
	t.Helper()
	return attemptRow(t, fixture).ID
}

func attemptRow(t *testing.T, fixture *versionPublishReconcilerFixture) *model.VersionPublishAttempt {
	t.Helper()
	attempt, err := fixture.svc.Store.GetOpenVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil || attempt == nil {
		t.Fatalf("open attempt = %+v err=%v", attempt, err)
	}
	return attempt
}
