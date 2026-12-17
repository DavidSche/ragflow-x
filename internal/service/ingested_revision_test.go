package service

// doc/419 row 26: ingestion is the producer `rgx_document_version` never had.
//
// These pin the two halves and the one guard that keeps them apart from a decision:
// an upload leaves a draft behind (so the timeline has something to show and a delete
// can still be refused), the scan that puts the engine document online moves that
// draft to `active` and retires the revision it replaced, and a revision a person
// published is not overridden by the scan.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// registeredRevision reads the revision behind one engine document, failing if the
// upload did not leave one: that absence is the whole defect this row closes.
func registeredRevision(t *testing.T, svc *Service, ctx context.Context, tenantID, engineDocumentID string) *model.DocumentVersion {
	t.Helper()
	version, err := svc.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, engineDocumentID)
	if err != nil {
		t.Fatalf("read the registered revision: %v", err)
	}
	if version == nil {
		t.Fatalf("no revision was registered for engine document %s", engineDocumentID)
	}
	return version
}

// logicalDocumentForSource is the document the source key resolves to, through the
// identity map — the same read the status page makes.
func logicalDocumentForSource(t *testing.T, svc *Service, ctx context.Context, tenantID, datasetID, sourceKey string) string {
	t.Helper()
	identity, err := svc.Store.GetSourceIdentityMapByKey(ctx, tenantID, datasetID, SourceKeyHash(sourceKey))
	if err != nil {
		t.Fatalf("read the source identity: %v", err)
	}
	if identity == nil {
		t.Fatalf("the upload did not register a source identity for %q", sourceKey)
	}
	return identity.LogicalDocumentID
}

// allVersionStatuses is every state a revision row can hold, so a count with it is
// "how many rows exist" without reaching for the draft-excluding governance listing.
func allVersionStatuses() []string {
	return []string{
		model.DocumentVersionDraft, model.DocumentVersionPublishing, model.DocumentVersionActive,
		model.DocumentVersionSuperseded, model.DocumentVersionArchived, model.DocumentVersionFailed,
	}
}

func countVersions(t *testing.T, svc *Service, ctx context.Context, tenantID, logicalDocumentID string) int64 {
	t.Helper()
	total, err := svc.Store.CountDocumentVersionsByStatus(ctx, tenantID, logicalDocumentID, allVersionStatuses())
	if err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	return total
}

// TestAnUploadRegistersTheRevisionItCreated pins the facts the registration is allowed
// to state, and the ones it deliberately does not.
func TestAnUploadRegistersTheRevisionItCreated(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:register"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("first bytes"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	version := registeredRevision(t, svc, ctx, tenant.ID, document.ID)
	if version.Version != 1 || version.Status != model.DocumentVersionDraft {
		t.Fatalf("an ingested revision starts as the first draft: %+v", version)
	}
	if version.ContentHash != sha256HexOf("first bytes") {
		t.Fatalf("the revision must carry the hash of the bytes that were uploaded: %q", version.ContentHash)
	}
	if version.RAGFlowDocumentID != document.ID {
		t.Fatalf("the revision must name the engine document the upload created: %q", version.RAGFlowDocumentID)
	}
	if version.ObservedAt == nil || version.StagedAt == nil {
		t.Fatalf("the two timestamps this path can prove must be stamped: %+v", version)
	}
	// The three facts the upload cannot know stay empty: no worker advances a stage, no
	// publish decision has replaced anything, and when the source last changed is not
	// when we received its bytes.
	if version.ProcessingStage != "" || version.SupersedesVersion != nil || version.SourceUpdatedAt != nil {
		t.Fatalf("registration must not claim what the upload cannot know: %+v", version)
	}
	if version.LogicalDocumentID != logicalDocumentForSource(t, svc, ctx, tenant.ID, dataset.ID, sourceKey) {
		t.Fatalf("the revision must hang under the source key's logical document: %+v", version)
	}
}

// TestTheScanBringsTheIngestedRevisionOnline is the second half: without it every
// connector change event dead-letters, because the release table would say `draft`.
func TestTheScanBringsTheIngestedRevisionOnline(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:activate"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("goes live"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("scan: %v", err)
	}

	version := registeredRevision(t, svc, ctx, tenant.ID, document.ID)
	if version.Status != model.DocumentVersionActive {
		t.Fatalf("the scan put the engine document online, so its revision is active: %+v", version)
	}
	if version.PublishedAt == nil {
		t.Fatalf("activation must date itself: %+v", version)
	}
	// The audit verb is its own, so a reader can tell "the ingestion plane confirmed what
	// the engine serves" from "a person published this".
	audits, err := svc.Store.ListAuditsAll(ctx, tenant.ID)
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	var sawActivation bool
	for _, audit := range audits {
		if audit.Action == "document_version.ingested_activate" {
			sawActivation = true
		}
	}
	if !sawActivation {
		t.Fatalf("activation must be audited under its own verb: %+v", audits)
	}
}

// TestANewRevisionRetiresTheOneItReplaced is the chain's ordinary life: the second
// upload is a second revision, and the scan moves the pair, not just the newcomer.
func TestANewRevisionRetiresTheOneItReplaced(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:second"
	first, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("version one"))
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	logicalID := logicalDocumentForSource(t, svc, ctx, tenant.ID, dataset.ID, sourceKey)
	second, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("version two"))
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	if got := countVersions(t, svc, ctx, tenant.ID, logicalID); got != 2 {
		t.Fatalf("two ingested revisions must be two rows, got %d", got)
	}
	newer := registeredRevision(t, svc, ctx, tenant.ID, second.ID)
	if newer.Version != 2 || newer.Status != model.DocumentVersionDraft {
		t.Fatalf("the second upload is revision 2, still a draft: %+v", newer)
	}

	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	newer = registeredRevision(t, svc, ctx, tenant.ID, second.ID)
	older := registeredRevision(t, svc, ctx, tenant.ID, first.ID)
	if newer.Status != model.DocumentVersionActive {
		t.Fatalf("the newest revision is the one that goes online: %+v", newer)
	}
	if older.Status != model.DocumentVersionSuperseded || older.SupersededAt == nil {
		t.Fatalf("the revision it replaced must be retired and dated: %+v", older)
	}
	if older.EffectiveTo == nil || !older.EffectiveTo.Equal(newer.EffectiveFrom) {
		t.Fatalf("one interval has to end where the next begins: to=%v from=%v", older.EffectiveTo, newer.EffectiveFrom)
	}
}

// TestReuploadingTheSameBytesIsNotASecondRevision keeps the ledger's idempotence: the
// unchanged re-upload is not a new revision, so it must not become a second row.
func TestReuploadingTheSameBytesIsNotASecondRevision(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:idempotent"
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("unchanged")); err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("scan: %v", err)
	}
	logicalID := logicalDocumentForSource(t, svc, ctx, tenant.ID, dataset.ID, sourceKey)
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("unchanged")); err != nil {
		t.Fatalf("re-upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	if got := countVersions(t, svc, ctx, tenant.ID, logicalID); got != 1 {
		t.Fatalf("the same bytes are the same revision, got %d rows", got)
	}
}

// TestARevisionSomebodyPublishedIsNotReplacedByTheScan is the red line between the two
// planes. The publish path is the only writer that reaches `active` and it always
// records an attempt, so an attempt is the structural form of "a person decided this" —
// and the scan may not undo a restore or a rollback behind their back.
func TestARevisionSomebodyPublishedIsNotReplacedByTheScan(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:governed"
	first, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("decided by a person"))
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	published := claimRowAsPublished(t, svc, ctx, tenant.ID, first.ID)

	second, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("nobody decided this"))
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("second scan: %v", err)
	}

	if got := registeredRevision(t, svc, ctx, tenant.ID, first.ID); got.Status != model.DocumentVersionActive {
		t.Fatalf("the revision a person put online must stay online: %+v", got)
	}
	if got := registeredRevision(t, svc, ctx, tenant.ID, second.ID); got.Status != model.DocumentVersionDraft {
		t.Fatalf("an ingested revision that would replace a published one stays a draft for a decision: %+v", got)
	}
	// It is a real row, not a silent skip: the operator has something to publish.
	if published.LogicalDocumentID == "" {
		t.Fatalf("the published revision must name its logical document")
	}
}

// claimRowAsPublished writes the state the publish path leaves behind — an active
// revision plus the committed attempt that records who decided it. Written directly
// because a real publish also switches the engine, and what is under test here is what
// the scan reads, not how the row got there.
func claimRowAsPublished(t *testing.T, svc *Service, ctx context.Context, tenantID, engineDocumentID string) *model.DocumentVersion {
	t.Helper()
	version := registeredRevision(t, svc, ctx, tenantID, engineDocumentID)
	if version.Status != model.DocumentVersionActive {
		changed, err := svc.Store.UpdateDocumentVersionStatus(ctx, tenantID, version.ID, version.Status, model.DocumentVersionActive)
		if err != nil || !changed {
			t.Fatalf("make the revision active: changed=%t err=%v", changed, err)
		}
		version.Status = model.DocumentVersionActive
	}
	if err := svc.Store.CreateVersionPublishAttempt(ctx, &model.VersionPublishAttempt{
		ID: id.New(), TenantID: tenantID, LogicalDocumentID: version.LogicalDocumentID,
		NewVersionID: version.ID, State: model.VersionPublishCommitted,
		SourceStatus: model.DocumentVersionDraft, Attempts: 1, Kind: "publish",
	}); err != nil {
		t.Fatalf("record the publish attempt: %v", err)
	}
	return version
}

// TestDeletingALogicalDocumentStopsAtAnOnlineRevision pins both sides of the delete
// guard: a draft nobody published is history of the document being removed, while an
// online revision is the thing retrieval is answering from.
func TestDeletingALogicalDocumentStopsAtAnOnlineRevision(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:deletable"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("draft only"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	logicalID := logicalDocumentForSource(t, svc, ctx, tenant.ID, dataset.ID, sourceKey)
	if got := registeredRevision(t, svc, ctx, tenant.ID, document.ID); got.Status != model.DocumentVersionDraft {
		t.Fatalf("the upload registers a draft, before any scan: %+v", got)
	}
	// A draft is deletable: refusing here is what made "every uploaded document is
	// undeletable" true once ingestion started writing rows.
	if err := svc.DeleteLogicalDocument(ctx, tenant.ID, "admin", logicalID); err != nil {
		t.Fatalf("a document whose only revision is a draft must be deletable: %v", err)
	}
	if got := countVersions(t, svc, ctx, tenant.ID, logicalID); got != 0 {
		t.Fatalf("the delete must take the history with it in one transaction, %d rows left", got)
	}

	// The same document, after a scan put its revision online, is refused.
	sourceKey = "connector:policy:online"
	online, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "online.md", sourceKey, []byte("online"))
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("scan: %v", err)
	}
	onlineLogical := logicalDocumentForSource(t, svc, ctx, tenant.ID, dataset.ID, sourceKey)
	err = svc.DeleteLogicalDocument(ctx, tenant.ID, "admin", onlineLogical)
	typed, ok := err.(*httperr.Error)
	if !ok || typed.Code != 40996 {
		t.Fatalf("deleting a document whose revision is online = %v, want 40996", err)
	}
	if got := registeredRevision(t, svc, ctx, tenant.ID, online.ID); got.Status != model.DocumentVersionActive {
		t.Fatalf("a refused delete must not touch the revision: %+v", got)
	}
}

// TestTheChainWillNotActivateAnOlderRevisionWhileANewerOneIsPending holds the ordering
// guard. A source key keeps one ledger row per revision, and until the settle marks the
// old row `replaced` both rows still look live; activating the older one because its own
// row happens to be `done` would publish out of order, behind the revision the source is
// actually on.
//
// The newer row is stated, not ingested: reaching this state through the product would
// need the source's second upload to be pending while the first one is scanned, and the
// upload path refuses a second parse on a source that still has one in flight. What is
// under test is the predicate, and the predicate reads the sibling rows.
func TestTheChainWillNotActivateAnOlderRevisionWhileANewerOneIsPending(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:ordered"
	first, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("older"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("one upload is one ledger row: %+v err=%v", rows, err)
	}
	siblings := []*model.IncrementalLedger{&rows[0], {
		ID: "ledger-row-of-the-next-revision", DatasetID: dataset.ID, SourceKey: sourceKey,
		RAGFlowDocumentID: "engine-document-of-the-next-revision",
		Revision:          rows[0].Revision + 1, State: model.IncrementalStateActive,
	}}
	if err := svc.activateIngestedRevision(ctx, tenant.ID, siblings, &rows[0], time.Now().UTC(), nil); err != nil {
		t.Fatalf("activation of an older revision must decline quietly: %v", err)
	}
	if got := registeredRevision(t, svc, ctx, tenant.ID, first.ID); got.Status != model.DocumentVersionDraft {
		t.Fatalf("an older revision must stay a draft while the newer one is pending: %+v", got)
	}
	// The same call without the newer row does activate it, so the assertion above is
	// about the sibling, not about the fixture being inert.
	if err := svc.activateIngestedRevision(ctx, tenant.ID, siblings[:1], &rows[0], time.Now().UTC(), nil); err != nil {
		t.Fatalf("activation of the current revision: %v", err)
	}
	if got := registeredRevision(t, svc, ctx, tenant.ID, first.ID); got.Status != model.DocumentVersionActive {
		t.Fatalf("the source's current revision is what the chain may publish: %+v", got)
	}
}
