package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// publishEngineRecorder is an engine that remembers its `status` flag.
//
// The shared mock answers `enabled` for everything and forgets what it was told to
// disable, which is exactly the behaviour this slice is about: a publish that never
// wrote the flag looked identical to one that did. This recorder is the smallest
// engine that can tell the two apart — a per-document flag, the calls in order, and
// switches for the two failures a real fleet produces (a refused enable, a refused
// disable).
type publishEngineRecorder struct {
	ragflow.Client
	status      map[string]string
	calls       []string
	failEnable  map[string]bool
	failDisable map[string]bool
	onStatus    func(documentID string, enabled bool)
}

func newPublishEngineRecorder(client ragflow.Client) *publishEngineRecorder {
	return &publishEngineRecorder{
		Client: client, status: map[string]string{},
		failEnable: map[string]bool{}, failDisable: map[string]bool{},
	}
}

func (r *publishEngineRecorder) Name() string { return "http" }

func (r *publishEngineRecorder) ListDocuments(ctx context.Context, datasetID string) ([]ragflow.Document, error) {
	documents, err := r.Client.ListDocuments(ctx, datasetID)
	if err != nil {
		return nil, err
	}
	for index := range documents {
		status, ok := r.status[documents[index].ID]
		if !ok {
			status = "1"
		}
		// `Enabled` is an unexported string type, so only untyped constants are
		// assignable from this package; two constants is all this flag needs.
		if status == "1" {
			documents[index].Enabled = "1"
		} else {
			documents[index].Enabled = "0"
		}
	}
	return documents, nil
}

func (r *publishEngineRecorder) SetDocumentsStatus(ctx context.Context, datasetID string, documentIDs []string, enabled bool) error {
	for _, documentID := range documentIDs {
		if enabled && r.failEnable[documentID] {
			return errors.New("engine refused to enable the document")
		}
		if !enabled && r.failDisable[documentID] {
			return errors.New("engine refused to disable the document")
		}
		if enabled {
			r.calls = append(r.calls, "enable:"+documentID)
			r.status[documentID] = "1"
		} else {
			r.calls = append(r.calls, "disable:"+documentID)
			r.status[documentID] = "0"
		}
		if r.onStatus != nil {
			r.onStatus(documentID, enabled)
		}
	}
	return nil
}

type publishEngineFixture struct {
	svc     *Service
	ctx     context.Context
	tenant  *model.Tenant
	dataset *DatasetSummary
	logical *model.LogicalDocument
	old     *model.DocumentVersion
	next    *model.DocumentVersion
	engine  *publishEngineRecorder
}

// createPublishEngineFixture builds "one document with an active revision and a
// second revision waiting to replace it" — the state every §8.5 test starts from.
// The active revision is created through the control plane directly (no publish
// request), so the recorder only sees the writes of the publish under test.
func createPublishEngineFixture(t *testing.T) *publishEngineFixture {
	t.Helper()
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	mock, ok := svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("fixture does not use the in-memory RAGFlow mock")
	}
	logical, err := svc.CreateLogicalDocument(ctx, tenant.ID, "admin", LogicalDocumentInput{
		DatasetID: dataset.ID, Name: "Publish Engine Policy", SourceURI: "connector:publish-engine",
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	oldDoc, err := svc.RAGFlow.CreateDocument(ctx, dataset.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: "engine-v1"})
	if err != nil {
		t.Fatalf("create old engine document: %v", err)
	}
	nextDoc, err := svc.RAGFlow.CreateDocument(ctx, dataset.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: "engine-v2"})
	if err != nil {
		t.Fatalf("create next engine document: %v", err)
	}
	_ = mock
	seedDiffChunks(t, svc, dataset.RAGFlowDatasetID, oldDoc.ID, "Retention is thirty days.")
	seedDiffChunks(t, svc, dataset.RAGFlowDatasetID, nextDoc.ID, "Retention is ninety days.")
	oldVersion, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
		"1111111111111111111111111111111111111111111111111111111111111111",
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil,
	))
	if err != nil {
		t.Fatalf("create old version: %v", err)
	}
	oldVersion.RAGFlowDocumentID = oldDoc.ID
	if err := svc.Store.UpdateDocumentVersion(ctx, oldVersion); err != nil {
		t.Fatalf("bind old version: %v", err)
	}
	nextVersion, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
		"2222222222222222222222222222222222222222222222222222222222222222",
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), nil,
	))
	if err != nil {
		t.Fatalf("create next version: %v", err)
	}
	nextVersion.RAGFlowDocumentID = nextDoc.ID
	if err := svc.Store.UpdateDocumentVersion(ctx, nextVersion); err != nil {
		t.Fatalf("bind next version: %v", err)
	}
	if err := svc.TransitionDocumentVersion(ctx, tenant.ID, "admin", oldVersion.ID, model.DocumentVersionPublishing, "initial publish"); err != nil {
		t.Fatalf("prepare old version: %v", err)
	}
	if changed, err := svc.Store.UpdateDocumentVersionStatus(ctx, tenant.ID, oldVersion.ID, model.DocumentVersionPublishing, model.DocumentVersionActive); err != nil || !changed {
		t.Fatalf("activate old version: changed=%t err=%v", changed, err)
	}
	engine := newPublishEngineRecorder(svc.RAGFlow)
	svc.RAGFlow = engine
	return &publishEngineFixture{
		svc: svc, ctx: ctx, tenant: tenant, dataset: dataset, logical: logical,
		old: oldVersion, next: nextVersion, engine: engine,
	}
}

func (f *publishEngineFixture) publish(t *testing.T) *VersionPublishResult {
	t.Helper()
	result, err := f.svc.SupersedeDocumentVersion(f.ctx, f.tenant.ID, "admin", f.logical.ID, SupersedeDocumentVersionInput{
		VersionID: f.next.ID, Reason: "publish the refreshed revision",
	})
	if err != nil {
		t.Fatalf("publish next revision: %v", err)
	}
	if result.Intent != nil || result.Published == nil {
		t.Fatalf("publish was blocked instead of running: %+v", result.Intent)
	}
	return result.Published
}

func (f *publishEngineFixture) openAttempt(t *testing.T) *model.VersionPublishAttempt {
	t.Helper()
	attempt, err := f.svc.Store.GetOpenVersionPublishAttempt(f.ctx, f.tenant.ID, f.logical.ID)
	if err != nil {
		t.Fatalf("read open publish attempt: %v", err)
	}
	if attempt == nil {
		t.Fatal("expected an open publish attempt")
	}
	return attempt
}

func (f *publishEngineFixture) lastAttempt(t *testing.T) *model.VersionPublishAttempt {
	t.Helper()
	attempts, _, err := f.svc.ListVersionPublishAttempts(f.ctx, f.tenant.ID, f.logical.ID, 1, 10)
	if err != nil || len(attempts) == 0 {
		t.Fatalf("list publish attempts: %v", err)
	}
	return &attempts[0]
}

func (f *publishEngineFixture) attemptForPrevious(t *testing.T, previousID string) *model.VersionPublishAttempt {
	t.Helper()
	attempts, _, err := f.svc.ListVersionPublishAttempts(f.ctx, f.tenant.ID, f.logical.ID, 1, 20)
	if err != nil {
		t.Fatalf("list publish attempts: %v", err)
	}
	for index := range attempts {
		if attempts[index].PreviousVersionID != nil && *attempts[index].PreviousVersionID == previousID {
			return &attempts[index]
		}
	}
	t.Fatalf("no publish attempt names %s as its previous revision", previousID)
	return nil
}

func (f *publishEngineFixture) versionStatus(t *testing.T, id string) string {
	t.Helper()
	version, err := f.svc.Store.GetDocumentVersion(f.ctx, f.tenant.ID, id)
	if err != nil || version == nil {
		t.Fatalf("read version %s: %v", id, err)
	}
	return version.Status
}

// TestPublishEnablesTheTargetBeforeTheControlPlaneCommits pins the order of §8.5
// steps 3 and 4. If the CAS ran first, a reader between the two writes would see
// `active` on a document the engine still answers from the *old* revision — and if
// the enable then failed, nothing would roll the pointer back.
func TestPublishEnablesTheTargetBeforeTheControlPlaneCommits(t *testing.T) {
	fixture := createPublishEngineFixture(t)
	// Start with the target *disabled* so the publish has to write the flag; a
	// document the engine already serves would be enabled by a read, not a write.
	fixture.engine.status[fixture.next.RAGFlowDocumentID] = "0"
	var seen []string
	fixture.engine.onStatus = func(documentID string, enabled bool) {
		if !enabled {
			return
		}
		// Read the control plane while the engine call is happening.
		nxt := fixture.versionStatus(t, fixture.next.ID)
		old := fixture.versionStatus(t, fixture.old.ID)
		seen = append(seen, documentID+"|next="+nxt+"|old="+old)
	}
	result := fixture.publish(t)
	if len(seen) != 1 || !strings.Contains(seen[0], "next="+model.DocumentVersionPublishing) ||
		!strings.Contains(seen[0], "old="+model.DocumentVersionActive) {
		t.Fatalf("the target must be enabled while it is still publishing and the old revision is still active: %v", seen)
	}
	if result.OldCleanupPending {
		t.Fatal("the old document was disabled, so the publish must not report pending cleanup")
	}
	if got := strings.Join(fixture.engine.calls, ","); got != "enable:"+fixture.next.RAGFlowDocumentID+",disable:"+fixture.old.RAGFlowDocumentID {
		t.Fatalf("engine calls = %q, want enable-then-disable", got)
	}
	if status := fixture.versionStatus(t, fixture.next.ID); status != model.DocumentVersionActive {
		t.Fatalf("published revision status = %q", status)
	}
	attempt := fixture.lastAttempt(t)
	if attempt.State != model.VersionPublishCommitted || attempt.EnginePhase != model.VersionPublishStepOldDisabled {
		t.Fatalf("attempt = state %q phase %q", attempt.State, attempt.EnginePhase)
	}
}

// TestPublishKeepsTheNewRevisionOnlineWhenTheOldDisableFails pins §8.5 step 5: the
// publish is final, the failure is a debt. The row must stay `committed` (a
// `manual_review` here would both claim the publish failed and keep the open-attempt
// index occupied, blocking every later publish for the document).
func TestPublishKeepsTheNewRevisionOnlineWhenTheOldDisableFails(t *testing.T) {
	fixture := createPublishEngineFixture(t)
	fixture.engine.failDisable[fixture.old.RAGFlowDocumentID] = true
	result := fixture.publish(t)
	if !result.OldCleanupPending {
		t.Fatal("a failed disable must be reported as pending cleanup, not as success")
	}
	if status := fixture.versionStatus(t, fixture.next.ID); status != model.DocumentVersionActive {
		t.Fatalf("new revision must stay active after a cleanup failure, got %q", status)
	}
	if status := fixture.versionStatus(t, fixture.old.ID); status != model.DocumentVersionSuperseded {
		t.Fatalf("old revision must stay superseded, got %q", status)
	}
	attempt := fixture.lastAttempt(t)
	if attempt.State != model.VersionPublishCommitted || attempt.EnginePhase != model.VersionPublishStepOldCleanupPending {
		t.Fatalf("attempt = state %q phase %q, want committed/old_cleanup_pending", attempt.State, attempt.EnginePhase)
	}
	if attempt.LastError == "" {
		t.Fatal("the pending cleanup must carry the engine's refusal")
	}
	// The debt is what the next sweep works from; the publish slot is free, so a
	// later publish is not blocked by this failure.
	open, err := fixture.svc.Store.GetOpenVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("read open attempt: %v", err)
	}
	if open != nil {
		t.Fatalf("a committed publish must not keep the coordination slot: %+v", open)
	}

	fixture.engine.failDisable[fixture.old.RAGFlowDocumentID] = false
	fixture.engine.calls = nil
	if err := fixture.svc.ProcessVersionPublishCleanup(fixture.ctx, 10); err != nil {
		t.Fatalf("cleanup sweep: %v", err)
	}
	if got := strings.Join(fixture.engine.calls, ","); got != "disable:"+fixture.old.RAGFlowDocumentID {
		t.Fatalf("cleanup calls = %q", got)
	}
	if status := fixture.engine.status[fixture.old.RAGFlowDocumentID]; status != "0" {
		t.Fatalf("old engine document status = %q, want disabled", status)
	}
	settled := fixture.lastAttempt(t)
	if settled.EnginePhase != model.VersionPublishStepOldDisabled || settled.LastError != "" {
		t.Fatalf("settled attempt = phase %q error %q", settled.EnginePhase, settled.LastError)
	}
}

// TestCleanupDoesNotDisableAPreviousThatWentBackOnline pins the guard half of the
// retry rule: a cleanup that runs after a crash may be holding a stale debt, and the
// revision it names may meanwhile have been restored. Disabling it would take the
// online revision offline.
func TestCleanupDoesNotDisableAPreviousThatWentBackOnline(t *testing.T) {
	fixture := createPublishEngineFixture(t)
	fixture.engine.failDisable[fixture.old.RAGFlowDocumentID] = true
	if result := fixture.publish(t); !result.OldCleanupPending {
		t.Fatal("fixture must leave a pending cleanup")
	}
	// A restore puts the old revision back online between the publish and the sweep:
	// the next revision becomes superseded and the previous one active again. That is
	// the only way this state can be reached — the partial unique index forbids two
	// active revisions — and it is exactly the window a stale debt can be retried in.
	fixture.engine.failDisable[fixture.old.RAGFlowDocumentID] = false
	if _, err := fixture.svc.RestoreDocumentVersion(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, SupersedeDocumentVersionInput{
		VersionID: fixture.old.ID, Reason: "the old revision was restored while cleanup was pending",
	}); err != nil {
		t.Fatalf("restore the previous revision: %v", err)
	}
	if status := fixture.versionStatus(t, fixture.old.ID); status != model.DocumentVersionActive {
		t.Fatalf("fixture must restore the previous revision, got %q", status)
	}
	fixture.engine.calls = nil
	if err := fixture.svc.ProcessVersionPublishCleanup(fixture.ctx, 10); err != nil {
		t.Fatalf("cleanup sweep: %v", err)
	}
	if len(fixture.engine.calls) != 0 {
		t.Fatalf("a restored revision must not be disabled, calls = %v", fixture.engine.calls)
	}
	if status := fixture.engine.status[fixture.old.RAGFlowDocumentID]; status == "0" {
		t.Fatal("the restored engine document was disabled")
	}
	settled := fixture.attemptForPrevious(t, fixture.old.ID)
	if settled.EnginePhase != model.VersionPublishStepOldDisabled {
		t.Fatalf("the stale debt must be settled without acting, phase = %q", settled.EnginePhase)
	}
}

// TestPublishHoldsWhenTheTargetCannotBeEnabled pins the "result uncertain" row of
// §8.5's compensation table. The engine refused the flag, so the database must not
// say `active`; but the refusal is not proof the engine ignored the request, so the
// revision must not go back to its source status either. The attempt stays open with
// `compensation_required`, which is the one state that says "do not publish again"
// without claiming anything about the outcome.
func TestPublishHoldsWhenTheTargetCannotBeEnabled(t *testing.T) {
	fixture := createPublishEngineFixture(t)
	// The target has to start *disabled*: `ensurePublishTargetEnabled` reads before it
	// writes, so a document the engine already serves costs no write.
	fixture.engine.status[fixture.next.RAGFlowDocumentID] = "0"
	fixture.engine.failEnable[fixture.next.RAGFlowDocumentID] = true
	_, err := fixture.svc.SupersedeDocumentVersion(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, SupersedeDocumentVersionInput{
		VersionID: fixture.next.ID, Reason: "publish the refreshed revision",
	})
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 502 || apiErr.Code != 50331 {
		t.Fatalf("expected a 502/50331 refusal, got %v", err)
	}
	if status := fixture.versionStatus(t, fixture.next.ID); status != model.DocumentVersionPublishing {
		t.Fatalf("the target must stay publishing (not active, not draft), got %q", status)
	}
	if status := fixture.versionStatus(t, fixture.old.ID); status != model.DocumentVersionActive {
		t.Fatalf("the old revision must stay active, got %q", status)
	}
	attempt := fixture.openAttempt(t)
	if attempt.State != model.VersionPublishPreparing || attempt.EnginePhase != model.VersionPublishStepCompensationRequired {
		t.Fatalf("attempt = state %q phase %q, want preparing/compensation_required", attempt.State, attempt.EnginePhase)
	}
	for _, call := range fixture.engine.calls {
		if strings.HasPrefix(call, "disable:") {
			t.Fatalf("nothing may be disabled before the target is online: %v", fixture.engine.calls)
		}
	}
}

// seedEngineAttempt builds the state a crash leaves behind: the engine metadata is
// already at the desired snapshot, the control plane still points at the old
// revision, and the attempt names the engine step it had recorded. The timestamps
// are old so the reconciler's claim (which skips rows touched in the last minute)
// picks it up on the first sweep.
func seedEngineAttempt(t *testing.T, f *versionPublishReconcilerFixture, phase string) *model.VersionPublishAttempt {
	t.Helper()
	previousMetadata, err := f.svc.RAGFlow.GetDatasetDocumentMetadata(f.ctx, f.dataset.RAGFlowDatasetID, f.previous.RAGFlowDocumentID)
	if err != nil {
		t.Fatalf("read previous metadata: %v", err)
	}
	newMetadata, err := f.svc.RAGFlow.GetDatasetDocumentMetadata(f.ctx, f.dataset.RAGFlowDatasetID, f.new.RAGFlowDocumentID)
	if err != nil {
		t.Fatalf("read new metadata: %v", err)
	}
	desired := map[string]map[string]interface{}{
		f.previous.RAGFlowDocumentID: documentVersionMetadata(previousMetadata, f.logical, f.previous, f.new.EffectiveFrom),
		f.new.RAGFlowDocumentID:      documentVersionMetadata(newMetadata, f.logical, f.new, time.Time{}),
	}
	rollback := map[string]map[string]interface{}{
		f.previous.RAGFlowDocumentID: copyDocumentMetadata(previousMetadata),
		f.new.RAGFlowDocumentID:      copyDocumentMetadata(newMetadata),
	}
	desiredJSON, err := documentVersionMetadataJSON(desired)
	if err != nil {
		t.Fatalf("encode desired metadata: %v", err)
	}
	rollbackJSON, err := documentVersionMetadataJSON(rollback)
	if err != nil {
		t.Fatalf("encode rollback metadata: %v", err)
	}
	for documentID, metadata := range desired {
		if err := f.svc.RAGFlow.ReplaceDatasetDocumentMetadata(f.ctx, f.dataset.RAGFlowDatasetID, documentID, metadata); err != nil {
			t.Fatalf("seed desired metadata: %v", err)
		}
	}
	now := time.Now().UTC().Add(-2 * time.Minute)
	previousID := f.previous.ID
	attempt := &model.VersionPublishAttempt{
		ID: id.New(), TenantID: f.tenant.ID, LogicalDocumentID: f.logical.ID,
		NewVersionID: f.new.ID, PreviousVersionID: &previousID, State: model.VersionPublishRAGFlowUpdate,
		SourceStatus: model.DocumentVersionDraft, DesiredMetadata: desiredJSON,
		RollbackMetadata: rollbackJSON, Attempts: 0, EnginePhase: phase,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := f.svc.Store.WithinTransaction(f.ctx, func(tx repository.Store) error {
		changed, updateErr := tx.UpdateDocumentVersionStatus(
			f.ctx, f.tenant.ID, f.new.ID, f.new.Status, model.DocumentVersionPublishing,
		)
		if updateErr != nil {
			return updateErr
		}
		if !changed {
			t.Fatal("target version transition failed while seeding")
		}
		return tx.CreateVersionPublishAttempt(f.ctx, attempt)
	}); err != nil {
		t.Fatalf("seed publish attempt: %v", err)
	}
	return attempt
}

// TestReconcilerWillNotCommitUntilTheTargetIsEnabled closes the hole this slice
// would otherwise leave open: metadata matching the desired snapshot is not evidence
// that the engine serves the revision. A reconciled commit behind a disabled document
// is the same lie as a direct one, so the attempt is retried instead.
func TestReconcilerWillNotCommitUntilTheTargetIsEnabled(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Engine Gate Retry")
	engine := newPublishEngineRecorder(fixture.svc.RAGFlow)
	fixture.svc.RAGFlow = engine
	engine.status[fixture.new.RAGFlowDocumentID] = "0"
	seedEngineAttempt(t, fixture, model.VersionPublishStepNewEnabled)
	if err := fixture.svc.ProcessVersionPublishReconciler(fixture.ctx, 10); err != nil {
		t.Fatalf("reconciler: %v", err)
	}
	newVersion, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if err != nil || newVersion.Status != model.DocumentVersionPublishing {
		t.Fatalf("reconciler committed a publish whose document is disabled: %+v err=%v", newVersion, err)
	}
	attempt, err := fixture.svc.Store.GetOpenVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("read attempt: %v", err)
	}
	if attempt == nil || attempt.Attempts == 0 {
		t.Fatalf("the attempt must stay open with a spent retry, got %+v", attempt)
	}
	// The sentence is the shared verdict's, not a local one: the reconciler and a human
	// release read the same `publishEnabledVerdict`, so the reason an operator sees after
	// a crash is the reason a worker wrote (doc/366 §4).
	if !strings.Contains(attempt.LastError, "nothing is being served") {
		t.Fatalf("retry reason = %q, want the verdict's sentence about the missing flag", attempt.LastError)
	}
}

// TestReconcilerCommitsOnceTheTargetIsEnabled is the other half: the same attempt,
// with the flag in place, commits — and then finishes the superseded document's
// disable. The reconciler used to stop at the control-plane commit, which left the
// replaced engine document enabled forever whenever recovery, not the request,
// finished the publish.
func TestReconcilerCommitsOnceTheTargetIsEnabled(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Engine Gate Commit")
	engine := newPublishEngineRecorder(fixture.svc.RAGFlow)
	fixture.svc.RAGFlow = engine
	engine.status[fixture.new.RAGFlowDocumentID] = "1"
	seedEngineAttempt(t, fixture, model.VersionPublishStepNewEnabled)
	if err := fixture.svc.ProcessVersionPublishReconciler(fixture.ctx, 10); err != nil {
		t.Fatalf("reconciler: %v", err)
	}
	newVersion, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if err != nil || newVersion.Status != model.DocumentVersionActive {
		t.Fatalf("recovered version = %+v err=%v", newVersion, err)
	}
	if got := strings.Join(engine.calls, ","); got != "disable:"+fixture.previous.RAGFlowDocumentID {
		t.Fatalf("a reconciled publish must disable the replaced document, calls = %q", got)
	}
	attempts, _, err := fixture.svc.ListVersionPublishAttempts(fixture.ctx, fixture.tenant.ID, fixture.logical.ID, 1, 10)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("attempts = %d err=%v", len(attempts), err)
	}
	if attempts[0].State != model.VersionPublishCommitted || attempts[0].EnginePhase != model.VersionPublishStepOldDisabled {
		t.Fatalf("recovered attempt = state %q phase %q", attempts[0].State, attempts[0].EnginePhase)
	}
}
