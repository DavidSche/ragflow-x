package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/pkg/strutil"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

var sha256Pattern = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)

type LogicalDocumentInput struct {
	DatasetID   string `json:"dataset_id" binding:"required"`
	Name        string `json:"name" binding:"required"`
	SourceURI   string `json:"source_uri"`
	Description string `json:"description"`
}

type LogicalDocumentPatchInput struct {
	Name        *string `json:"name"`
	SourceURI   *string `json:"source_uri"`
	Description *string `json:"description"`
}

type DocumentVersionInput struct {
	RAGFlowDocumentID string     `json:"ragflow_document_id" binding:"required"`
	ContentHash       string     `json:"content_hash" binding:"required"`
	EffectiveFrom     time.Time  `json:"effective_from" binding:"required"`
	EffectiveTo       *time.Time `json:"effective_to"`
	ChangeSummary     string     `json:"change_summary"`
	SupersedesVersion *int64     `json:"supersedes_version"`
	// ObservedAt/StagedAt are provenance the caller can only know when it *saw* the
	// bytes, so they are not request fields — an HTTP client cannot claim when a
	// revision was observed (doc/306 §11.4: a backfilled timestamp is a lie the
	// pipeline can never retract).
	ObservedAt *time.Time `json:"-"`
	StagedAt   *time.Time `json:"-"`
	// The three facts below are the same kind of provenance (doc/419 row 8): the engine
	// configuration the revision was *rendered and embedded under*, which only the
	// ingestion tail can state because it is the only code that reads the dataset
	// configuration at the same moment it hands over the bytes. They are not request
	// fields for the same reason as the timestamps: a client that never parsed anything
	// must not be able to claim which model did.
	EmbeddingModelVersion   string `json:"-"`
	ModelConfigSnapshotJSON string `json:"-"`
	// MappingVersion/RendererVersion are taken from the mapping tag the upload carried
	// (`map=<n>;…;rnd=<v>`, see model.SourceMapping.RevisionTag), parsed rather than passed
	// as second numbers: the tag is what decides whether two revisions are the same one,
	// and separately threaded values could disagree with it.
	MappingVersion  int    `json:"-"`
	RendererVersion string `json:"-"`
	// ParserPolicyHash is the hash the "is this the same revision" comparison used. The
	// ledger carries it too — for the source — and the revision carries it for the bytes
	// that were written under it, which is the only place it survives a policy change.
	ParserPolicyHash string `json:"-"`
	// KnowledgeModelVersion is the tag's `model=<n>`: which knowledge model these bytes
	// were rendered for.
	KnowledgeModelVersion int `json:"-"`
}

type SupersedeDocumentVersionInput struct {
	VersionID string `json:"version_id" binding:"required"`
	Reason    string `json:"reason" binding:"required"`
}

// RollbackDocumentVersionInput is a rollback request: which revision to bring back,
// why, and the citation reading the requester confirmed (M1 / N-02).
//
// The citation pair is part of the *request*, not the revision: it is what the operator
// was shown in the dialog. `Citations` is the number that dialog printed and
// `CitationsAcknowledged` is whether they accepted it — the gate compares the count it
// re-reads against the number they saw, so a confirmation cannot be silently reused for
// a count that grew afterwards.
type RollbackDocumentVersionInput struct {
	VersionID             string `json:"version_id" binding:"required"`
	Reason                string `json:"reason" binding:"required"`
	Citations             int64  `json:"citations"`
	CitationsAcknowledged bool   `json:"citations_acknowledged"`
}

type VersionPublishResult struct {
	LogicalDocumentID         string    `json:"logical_document_id"`
	PreviousVersion           *int64    `json:"previous_version"`
	PublishedVersion          int64     `json:"published_version"`
	PreviousRAGFlowDocumentID string    `json:"previous_ragflow_document_id"`
	NewRAGFlowDocumentID      string    `json:"new_ragflow_document_id"`
	EffectiveFrom             time.Time `json:"effective_from"`
	ContentHash               string    `json:"content_hash"`
	PublishAttemptID          string    `json:"publish_attempt_id"`
	PublishedAt               time.Time `json:"published_at"`
	// OldCleanupPending is true when the publish is final but the previous engine
	// document could not be disabled yet (doc/306 §8.5 step 5). It is part of the
	// success payload on purpose: the revision *is* online, and a client that read
	// this as a failure would retry a publish that already happened. The debt lives
	// on the attempt (`engine_phase=old_cleanup_pending`) and is retried by the
	// reconciler sweep.
	OldCleanupPending bool `json:"old_cleanup_pending"`
}

type DocumentVersionPublishedPayload struct {
	LogicalDocumentID string  `json:"logical_document_id"`
	NewVersionID      string  `json:"new_version_id"`
	PreviousVersionID *string `json:"previous_version_id"`
	NewVersion        int64   `json:"new_version"`
	PreviousVersion   *int64  `json:"previous_version"`
	PublishAttemptID  string  `json:"publish_attempt_id"`
	ContentHash       string  `json:"content_hash"`
}

// DocumentVersionActivatedPayload is emitted by the ingestion plane when a scan
// activates the draft revision registered at upload. It has no publish attempt by
// design: the evidence it cites is the incremental ledger row and revision that
// caused the activation, so the downstream consumer can stay honest about who
// put the revision online.
type DocumentVersionActivatedPayload struct {
	LogicalDocumentID string  `json:"logical_document_id"`
	NewVersionID      string  `json:"new_version_id"`
	PreviousVersionID *string `json:"previous_version_id"`
	NewVersion        int64   `json:"new_version"`
	PreviousVersion   *int64  `json:"previous_version"`
	LedgerID          string  `json:"ledger_id"`
	LedgerRevision    int64   `json:"ledger_revision"`
	SourceKey         string  `json:"source_key"`
	ContentHash       string  `json:"content_hash"`
}

func (s *Service) CreateLogicalDocument(ctx context.Context, tenantID, userID string, input LogicalDocumentInput) (*model.LogicalDocument, error) {
	dataset, err := s.resolveDataset(ctx, tenantID, strings.TrimSpace(input.DatasetID))
	if err != nil {
		return nil, err
	}
	name, err := normalizeDisplayName(input.Name, "logical document name is required", 40090)
	if err != nil {
		return nil, err
	}
	sourceURI, err := normalizeDocumentSourceURI(input.SourceURI)
	if err != nil {
		return nil, err
	}
	if len(input.Description) > 1024 {
		return nil, httperr.BadRequest(40090, "description must be at most 1024 characters")
	}
	now := time.Now().UTC()
	document := &model.LogicalDocument{
		ID: id.New(), TenantID: tenantID, DatasetID: dataset.ID, Name: name,
		SourceURI: sourceURI, Description: strings.TrimSpace(input.Description),
		CreatedBy: userID, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.CreateLogicalDocument(ctx, document); err != nil {
		return nil, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "logical_document.create", "logical-document", document.ID, map[string]interface{}{
		"dataset_id": dataset.ID, "name": document.Name, "source_uri": document.SourceURI,
	}); err != nil {
		return nil, err
	}
	return document, nil
}

func (s *Service) GetLogicalDocument(ctx context.Context, tenantID, documentID string, actorIDs ...string) (*model.LogicalDocument, error) {
	document, err := s.Store.GetLogicalDocument(ctx, tenantID, documentID)
	if err != nil {
		return nil, err
	}
	if document == nil {
		return nil, httperr.NotFound("logical document not found")
	}
	if err := s.enforceLogicalDocumentDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), document); err != nil {
		return nil, err
	}
	return document, nil
}

// ListLogicalDocuments lists the documents the caller can actually open.
//
// The detail routes resolve a document's dataset project through
// resolveLogicalDocumentScope; a tenant-wide list answered with rows whose detail
// read is 403, so a name and a dataset id leaked out of every project the caller
// cannot enter (review: the list half of the F3 shape). The list now answers the
// same question its detail routes do — the datasets in reachable projects, plus
// the unbound ones that carry no project to enter — while platform and tenant
// admins keep the tenant-wide view they administer.
//
// Closest look: a document whose dataset link row has disappeared drops out of
// the list although a by-id read still resolves it (a nil link resolves to "no
// project", which the gate allows). The list stays fail-closed on purpose.
func (s *Service) ListLogicalDocuments(ctx context.Context, tenantID, userID string, filter repository.DocumentVersionFilter, page, pageSize int) ([]model.LogicalDocument, int64, error) {
	ac, err := s.authz(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	if !ac.platform && ac.user.Role != model.RoleTenantAdmin {
		projectIDs, err := s.projectScopeIDs(ctx, tenantID, userID)
		if err != nil {
			return nil, 0, err
		}
		datasetIDs, err := s.Store.ListDatasetIDsInProjectsOrUnbound(ctx, tenantID, projectIDs)
		if err != nil {
			return nil, 0, err
		}
		filter.DatasetIDs = datasetIDs
		filter.RestrictToDatasets = true
	}
	if visible, active, err := s.visibleBusinessDatasetIDs(ctx, tenantID, userID); err != nil {
		return nil, 0, err
	} else if active {
		if filter.RestrictToDatasets {
			filter.DatasetIDs = intersectDatasetIDs(filter.DatasetIDs, visible)
		} else {
			filter.DatasetIDs = visible
			filter.RestrictToDatasets = true
		}
	}
	return s.Store.ListLogicalDocuments(ctx, tenantID, filter, page, pageSize)
}

func (s *Service) UpdateLogicalDocument(ctx context.Context, tenantID, userID, documentID string, input LogicalDocumentPatchInput) (*model.LogicalDocument, error) {
	document, err := s.GetLogicalDocument(ctx, tenantID, documentID)
	if err != nil {
		return nil, err
	}
	if input.Name != nil {
		name, nameErr := normalizeDisplayName(*input.Name, "logical document name is required", 40090)
		if nameErr != nil {
			return nil, nameErr
		}
		document.Name = name
	}
	if input.SourceURI != nil {
		sourceURI, sourceErr := normalizeDocumentSourceURI(*input.SourceURI)
		if sourceErr != nil {
			return nil, sourceErr
		}
		document.SourceURI = sourceURI
	}
	if input.Description != nil {
		if len(*input.Description) > 1024 {
			return nil, httperr.BadRequest(40090, "description must be at most 1024 characters")
		}
		document.Description = strings.TrimSpace(*input.Description)
	}
	document.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpdateLogicalDocument(ctx, document); err != nil {
		return nil, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "logical_document.update", "logical-document", document.ID, map[string]interface{}{
		"name": document.Name, "source_uri": document.SourceURI,
	}); err != nil {
		return nil, err
	}
	return document, nil
}

func (s *Service) DeleteLogicalDocument(ctx context.Context, tenantID, userID, documentID string) error {
	document, err := s.GetLogicalDocument(ctx, tenantID, documentID)
	if err != nil {
		return err
	}
	// The refusal is about what is **online**, not about how much history exists.
	//
	// The guard used to count revisions and refuse at the first one, which was a
	// workable rule only while revisions were hand-seeded. Ingestion now registers
	// one per ingested revision (doc/419 row 26), so counting would refuse to delete
	// any document that was ever uploaded — including the ordinary case of a draft
	// nobody published. What must not be deleted is a document whose revision is
	// serving answers: removing its identity would leave the engine document with no
	// governance row to point at (and the citations it produced with no document to
	// name). Drafts, superseded and archived revisions are history of a document that
	// is being removed, and they go with it in one transaction.
	online, err := s.Store.CountDocumentVersionsByStatus(ctx, tenantID, document.ID,
		[]string{model.DocumentVersionActive, model.DocumentVersionPublishing})
	if err != nil {
		return err
	}
	if online > 0 {
		return httperr.New(409, 40996, "logical document still has an online revision")
	}
	previousVersions, err := s.Store.CountDocumentVersions(ctx, tenantID, document.ID)
	if err != nil {
		return err
	}
	deleted, err := s.Store.DeleteLogicalDocumentWithVersions(ctx, tenantID, document.ID)
	if err != nil {
		return err
	}
	if deleted.Documents == 0 {
		// A concurrent delete won the race. The caller asked for absence and gets it;
		// the audit line below still records the counts this call read, so the two
		// writes cannot look like one document deleted twice.
		return nil
	}
	return s.recordDocumentVersionAudit(ctx, tenantID, userID, "logical_document.delete", "logical-document", document.ID, map[string]interface{}{
		"name": document.Name, "dataset_id": document.DatasetID,
		"versions_deleted": deleted.Versions, "versions_before": previousVersions,
		"publish_attempts_deleted": deleted.Attempts,
		// The source identities that pointed at this document went with it, and the
		// number is the only place anyone can learn that (row 17's second lesson).
		"source_identities_deleted": deleted.Identities,
	})
}

func (s *Service) CreateDocumentVersion(ctx context.Context, tenantID, logicalDocumentID, userID string, input DocumentVersionInput) (*model.DocumentVersion, bool, error) {
	logical, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, false, err
	}
	contentHash, err := normalizeDocumentContentHash(input.ContentHash)
	if err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(input.RAGFlowDocumentID) == "" {
		return nil, false, httperr.BadRequest(40090, "ragflow_document_id is required")
	}
	if err := validateDocumentEffectiveRange(input.EffectiveFrom, input.EffectiveTo); err != nil {
		return nil, false, err
	}
	existing, err := s.Store.FindDocumentVersionByContentHash(ctx, tenantID, logical.ID, contentHash)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		return existing, false, nil
	}
	versionNo, err := s.nextDocumentVersionNo(ctx, tenantID, logical.ID)
	if err != nil {
		return nil, false, err
	}
	now := time.Now().UTC()
	version := &model.DocumentVersion{
		ID: id.New(), TenantID: tenantID, LogicalDocumentID: logical.ID,
		RAGFlowDocumentID: strings.TrimSpace(input.RAGFlowDocumentID), Version: versionNo,
		Status: model.DocumentVersionDraft, EffectiveFrom: input.EffectiveFrom.UTC(),
		EffectiveTo: toUTCTime(input.EffectiveTo), ContentHash: contentHash,
		ChangeSummary:     strings.TrimSpace(input.ChangeSummary),
		SupersedesVersion: input.SupersedesVersion, CreatedBy: userID,
		CreatedAt: now, UpdatedAt: now,
		ObservedAt: toUTCTime(input.ObservedAt),
		StagedAt:   toUTCTime(input.StagedAt),
		// doc/419 row 8: the engine configuration this revision was rendered under. Empty
		// for a revision registered by an API client (nobody read a configuration), which
		// reads as "not recorded" rather than as a claim.
		EmbeddingModelVersion:   strings.TrimSpace(input.EmbeddingModelVersion),
		ModelConfigSnapshotJSON: strings.TrimSpace(input.ModelConfigSnapshotJSON),
		MappingVersion:          input.MappingVersion,
		RendererVersion:         strings.TrimSpace(input.RendererVersion),
		ParserPolicyHash:        strings.TrimSpace(input.ParserPolicyHash),
		KnowledgeModelVersion:   input.KnowledgeModelVersion,
		// doc/376: the location is recorded only when the file is actually there. The
		// bytes were written by the upload that produced this hash, so this is a stat, not
		// a copy — and a revision registered by an API client that never uploaded through
		// this platform gets an empty path, which reads as `not_recorded` rather than as a
		// broken promise.
		ContentSnapshotPath: s.lookupDocumentSnapshotPath(tenantID, contentHash),
	}
	if err := s.Store.CreateDocumentVersion(ctx, version); err != nil {
		return nil, false, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "document_version.create", "document-version", version.ID, map[string]interface{}{
		"logical_document_id": logical.ID, "version": version.Version,
		"content_hash": version.ContentHash, "status": version.Status,
		"content_snapshot": version.ContentSnapshotPath != "",
	}); err != nil {
		return nil, false, err
	}
	version.ContentSnapshotStatus = s.documentSnapshotStatus(version)
	return version, true, nil
}

func (s *Service) ListDocumentVersions(ctx context.Context, tenantID, logicalDocumentID string, page, pageSize int, actorIDs ...string) ([]model.DocumentVersion, int64, error) {
	if _, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID, actorIDs...); err != nil {
		return nil, 0, err
	}
	items, total, err := s.Store.ListDocumentVersions(ctx, tenantID, logicalDocumentID, page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	// `product_status` is computed per read (doc/306 §5.3), never stored: a persisted
	// projection would be a second answer that goes stale the moment the pipeline
	// moves. The `blocked` bit is now the gate's recorded answer (P1b): only an
	// intent row with `state=blocked` can set it, so the timeline cannot invent a
	// refusal nobody made.
	//
	// It belongs to **one** revision — the one the intent names — not to every draft of
	// the document. The previous form asked `blocked && status == draft`, which put the
	// word on a second, unrelated draft revision and hid a refusal recorded against a
	// `superseded` one (a restore the gate refused): both are the same mistake, which is
	// deriving the word from the *document* instead of from the revision the intent
	// points at.
	blockedVersionID, blockedReason, err := s.openPublishBlock(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, 0, err
	}
	for index := range items {
		here := publishBlockAppliesTo(blockedVersionID, items[index].ID)
		items[index].ProductStatus = items[index].ProjectProductStatus(here)
		if here {
			items[index].ProductBlockedReason = blockedReason
		}
		// doc/376: the third computed-on-read fact on this row. One stat per revision is
		// the price of not printing a path as if it were a file; the page is bounded at
		// `maxPageSize` and a stat is the cheapest proof there is.
		items[index].ContentSnapshotStatus = s.documentSnapshotStatus(&items[index])
	}
	return items, total, nil
}

// publishBlockVersion is the single derivation of "this attempt is a gate refusal,
// and it is about this revision". Both readers ask it: the timeline asks whether the
// revision it is printing is the one the intent names, and the status page asks
// whether the document has a refusal at all. Neither re-reads `state` on its own,
// which is what kept the two from agreeing before (doc/364 §8).
func publishBlockVersion(attempt *model.VersionPublishAttempt) (string, string) {
	if attempt == nil || attempt.State != model.VersionPublishBlocked {
		return "", ""
	}
	return attempt.NewVersionID, attempt.BlockedReason
}

// publishBlockAppliesTo is the one predicate that decides whether a projected word
// applies to a revision. An empty `blockedVersionID` means "no refusal" and matches
// nothing — not even an empty version id, which is what a draft created without a
// version number would carry.
func publishBlockAppliesTo(blockedVersionID, versionID string) bool {
	return blockedVersionID != "" && blockedVersionID == versionID
}

// openPublishBlock reports the revision a gate-blocked intent is about, and the
// gate's reason. It is a separate read (not a join) because the list endpoint must
// keep working for a release whose attempt table has no `blocked` rows at all — an
// empty answer is the ordinary case and must not cost a second query shape.
func (s *Service) openPublishBlock(ctx context.Context, tenantID, logicalDocumentID string) (string, string, error) {
	open, err := s.Store.GetOpenVersionPublishAttempt(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return "", "", err
	}
	versionID, reason := publishBlockVersion(open)
	return versionID, reason, nil
}

func (s *Service) TransitionDocumentVersion(ctx context.Context, tenantID, userID, versionID, status, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return httperr.BadRequest(40090, "transition reason is required")
	}
	version, err := s.Store.GetDocumentVersion(ctx, tenantID, versionID)
	if err != nil {
		return err
	}
	if version == nil {
		return httperr.NotFound("document version not found")
	}
	if !documentVersionTransitionAllowed(version.Status, status) {
		return httperr.New(409, 40995, "document version transition is not allowed")
	}
	if status == model.DocumentVersionPublishing {
		if err := s.ensureNoDocumentVersionOverlap(ctx, tenantID, version.LogicalDocumentID, version.ID, version.EffectiveFrom, version.EffectiveTo); err != nil {
			return err
		}
	}
	sourceStatus := version.Status
	version.Status = status
	version.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpdateDocumentVersion(ctx, version); err != nil {
		return err
	}
	return s.recordDocumentVersionAudit(ctx, tenantID, userID, "document_version.transition", "document-version", version.ID, map[string]interface{}{
		"logical_document_id": version.LogicalDocumentID, "version": version.Version,
		"from": sourceStatus, "to": status, "reason": reason,
	})
}

func (s *Service) SupersedeDocumentVersion(ctx context.Context, tenantID, userID, logicalDocumentID string, input SupersedeDocumentVersionInput) (*PublishOutcome, error) {
	return s.RequestDocumentVersionPublish(ctx, tenantID, userID, logicalDocumentID, input)
}

func (s *Service) RestoreDocumentVersion(ctx context.Context, tenantID, userID, logicalDocumentID string, input SupersedeDocumentVersionInput) (*VersionPublishResult, error) {
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	logical, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, err
	}
	target, err := s.Store.GetDocumentVersion(ctx, tenantID, strings.TrimSpace(input.VersionID))
	if err != nil {
		return nil, err
	}
	if target == nil || target.LogicalDocumentID != logical.ID {
		return nil, httperr.NotFound("document version not found")
	}
	if target.Status != model.DocumentVersionSuperseded {
		return nil, httperr.New(409, 40995, "only superseded document versions can be restored")
	}
	active, err := s.Store.GetActiveDocumentVersion(ctx, tenantID, logical.ID)
	if err != nil {
		return nil, err
	}
	if active != nil && active.ID == target.ID {
		return nil, httperr.New(409, 40995, "document version is already active")
	}
	// `active == nil` is the ordinary post-deletion case, not a conflict (doc/306 §8.6):
	// a source removed from a scan retires its revision to `superseded` and leaves no
	// active revision at all, so refusing here made restoring a deleted source
	// impossible — the only version that could be restored was the one the deletion
	// had just taken offline. `publishDocumentVersion` already handles a nil previous
	// version (it is the first-publication path).
	// A restore is an explicit human action with its own reason, so it refuses a
	// blocked revision instead of recording a second intent: the partial unique
	// index allows one open intent per document, and the queue already owns the
	// decision surface for it (doc/360 §4).
	verdict, err := s.publicationVerdict(ctx, tenantID, logical.DatasetID, target)
	if err != nil {
		return nil, err
	}
	if verdict.Blocked {
		return nil, httperr.New(409, 41194, "document version is blocked: "+verdict.Reason+"; drop the blocking intent or finish the work first")
	}
	published, err := s.publishDocumentVersion(ctx, tenantID, userID, logicalDocumentID, input, model.VersionPublishKindRestore, "")
	if err != nil {
		return nil, err
	}
	// The revision is live again, but "live" has two halves: the governance row that
	// says which revision readers get, and the engine flag that decides whether its
	// chunks can be retrieved at all. Publishing a newer revision disables the older
	// engine document, so a restore that stops at the database leaves a `superseded →
	// active` revision whose knowledge retrieval still refuses to return. Enabling it
	// here is what makes the restore visible to a reader (doc/306 §8.6).
	if err := s.reEnableEngineDocument(ctx, tenantID, logical.DatasetID, target.RAGFlowDocumentID); err != nil {
		return nil, err
	}
	return published, nil
}

// RollbackDocumentVersion puts a revision readers used to get back online because the one
// after it was wrong (doc/306 §8.6; doc/411 N-02).
//
// It is deliberately *not* `RestoreDocumentVersion` with a nicer name. The two share a
// mechanism — the publish path rebinds `effective_from` and clears `superseded_at` for
// both — but they have different doors, and N-02 recorded that mixing them costs either
// the observation window or the citation reading:
//
//   - A revision whose source a scan removed is refused here (41202). Its door is the
//     removed-sources panel, where `planIncrementalRestore` re-applies the window; a
//     timeline button that reactivated tombstones would be a second door onto the same
//     mechanism with none of the window's checks.
//   - A revision that is still being quoted is refused unless the operator confirmed the
//     count they were shown (41201), and refused again at approval time if that count grew
//     while the request waited.
//   - Everything a rollback cannot settle by itself goes through the *same* gate as a
//     first publication, so a blocked rollback lands in the publish queue carrying its
//     kind, its reason and its citation reading instead of becoming a second publish path.
func (s *Service) RollbackDocumentVersion(ctx context.Context, tenantID, userID, logicalDocumentID string, input RollbackDocumentVersionInput) (*PublishOutcome, error) {
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	logical, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, err
	}
	target, err := s.Store.GetDocumentVersion(ctx, tenantID, strings.TrimSpace(input.VersionID))
	if err != nil {
		return nil, err
	}
	if target == nil || target.LogicalDocumentID != logical.ID {
		return nil, httperr.NotFound("document version not found")
	}
	active, err := s.Store.GetActiveDocumentVersion(ctx, tenantID, logical.ID)
	if err != nil {
		return nil, err
	}
	if active != nil && active.ID == target.ID {
		return nil, httperr.New(409, 40995, "document version is already active")
	}
	// The source gate first: it is the more specific refusal, and it names the screen that
	// can actually resolve it. An archived revision is refused after it, because a
	// tombstoned-and-then-purged revision is both, and "your source was removed" tells the
	// operator what happened, while "archived" only says what state the row is in.
	ledger, err := s.Store.GetIncrementalLedgerByDocument(ctx, tenantID, target.RAGFlowDocumentID)
	if err != nil {
		return nil, err
	}
	if ledger != nil && ledger.State == model.IncrementalStateTombstone {
		return nil, httperr.New(409, httperr.CodeDocumentRollbackSourceRemoved,
			"this revision's source was removed by a scan: restore it from the removed-sources panel while its observation window is open")
	}
	switch target.Status {
	case model.DocumentVersionSuperseded:
		// The ordinary rollback target: it was online once and the revision after it is the
		// one being reported as wrong.
	case model.DocumentVersionArchived:
		return nil, httperr.New(409, 40995, "an archived revision's engine document is gone: it can only come back through a re-upload or a source restore")
	default:
		return nil, httperr.New(409, 40995, "only a superseded document version can be rolled back to")
	}
	// The revision going offline is the *active* one — the answer to "what stops being
	// served" is not the target but the revision the rollback retires. Counting its
	// citations is the N-02 reading, and it is the same count the dialog printed.
	if active != nil {
		if err := s.rollbackCitationRefusal(ctx, tenantID, active, input.Citations, input.CitationsAcknowledged); err != nil {
			return nil, err
		}
	}
	return s.requestDocumentVersionPublish(ctx, tenantID, userID, logicalDocumentID, SupersedeDocumentVersionInput{
		VersionID: target.ID, Reason: reason,
	}, publishRequest{
		kind:                  model.VersionPublishKindRollback,
		citations:             input.Citations,
		citationsAcknowledged: input.CitationsAcknowledged,
	})
}

// publishKindReactivatesRevision reports whether a publish of this kind puts a revision
// back online (a restore or a rollback) rather than for the first time. Both rebind
// `effective_from` and clear `superseded_at`; a first publication has no `superseded_at`
// to clear. Kept as one predicate because the two paths must not drift: the timeline and
// the removed-sources panel would otherwise disagree about what "online again" writes.
func publishKindReactivatesRevision(kind string) bool {
	return kind == model.VersionPublishKindRestore || kind == model.VersionPublishKindRollback
}

func (s *Service) publishDocumentVersion(
	ctx context.Context,
	tenantID, userID, logicalDocumentID string,
	input SupersedeDocumentVersionInput,
	kind string,
	approvalID string,
) (*VersionPublishResult, error) {
	// The audit verb is derived from the kind, not passed alongside it: two parameters
	// that must agree are one parameter waiting to disagree, and the disagreement would
	// only be visible in the audit trail.
	publishAction := publishKindAuditAction(kind)
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	logical, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, err
	}
	datasetLink, err := s.Store.GetDatasetLink(ctx, tenantID, logical.DatasetID)
	if err != nil {
		return nil, err
	}
	if datasetLink == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	open, err := s.Store.GetOpenVersionPublishAttempt(ctx, tenantID, logical.ID)
	if err != nil {
		return nil, err
	}
	if open != nil {
		return nil, httperr.New(409, 40997, "document version publish already in progress")
	}
	newVersion, err := s.Store.GetDocumentVersion(ctx, tenantID, input.VersionID)
	if err != nil {
		return nil, err
	}
	if newVersion == nil || newVersion.LogicalDocumentID != logical.ID {
		return nil, httperr.NotFound("document version not found")
	}
	if newVersion.Status != model.DocumentVersionDraft && newVersion.Status != model.DocumentVersionSuperseded {
		return nil, httperr.New(409, 40995, "document version transition is not allowed")
	}
	existingByHash, err := s.Store.FindDocumentVersionByContentHash(ctx, tenantID, logical.ID, newVersion.ContentHash)
	if err != nil {
		return nil, err
	}
	if existingByHash != nil && existingByHash.ID != newVersion.ID {
		return nil, httperr.New(409, 40995, "document version content hash already exists")
	}
	previous, err := s.Store.GetActiveDocumentVersion(ctx, tenantID, logical.ID)
	if err != nil {
		return nil, err
	}
	if previous != nil && previous.ID == newVersion.ID {
		return nil, httperr.New(409, 40995, "document version is already active")
	}
	if publishKindReactivatesRevision(kind) {
		newVersion.EffectiveFrom = time.Now().UTC().Truncate(time.Second)
		newVersion.EffectiveTo = nil
		// A revision that comes back online — by restore or by rollback — makes "the
		// moment it went offline" no longer a fact about it. Leaving the stamp behind made
		// a reader see `status=active, superseded_at=<a week ago>`: two answers to "is
		// this online", which is the pair the tombstone/restore loop exists to collapse
		// into one (doc/306 §8.6). A rollback is the same reactivation with a different
		// door, so it must not leave the timeline saying the old revision is retired while
		// readers get it.
		newVersion.SupersededAt = nil
		// Coming back online is a new publish, so the commit below stamps a new
		// `published_at`; the old one is cleared here so a failed publish cannot leave
		// the row claiming it is online since the previous tenure.
		newVersion.PublishedAt = nil
	}
	if approvalID != "" {
		// The evidence that released this publish is written on the revision in the
		// same `UpdateDocumentVersion` the commit already performs, so "why is this
		// online" and "which decision released it" cannot disagree after a crash.
		newVersion.ApprovalID = approvalID
	}
	if err := s.ensureSupersedeVersionOverlap(ctx, tenantID, logical.ID, newVersion, previous); err != nil {
		return nil, err
	}
	if previous != nil && previous.RAGFlowDocumentID == newVersion.RAGFlowDocumentID {
		return nil, httperr.New(409, 40995, "active and target versions must reference different RAGFlow documents")
	}

	newMetadata, err := s.RAGFlow.GetDatasetDocumentMetadata(ctx, datasetLink.RAGFlowDatasetID, newVersion.RAGFlowDocumentID)
	if err != nil {
		return nil, fmt.Errorf("read target document metadata: %w", err)
	}
	rollbackMetadata := map[string]map[string]interface{}{}
	desiredMetadata := map[string]map[string]interface{}{}
	updatedDocuments := make([]string, 0, 2)
	if previous != nil {
		previousMetadata, metadataErr := s.RAGFlow.GetDatasetDocumentMetadata(ctx, datasetLink.RAGFlowDatasetID, previous.RAGFlowDocumentID)
		if metadataErr != nil {
			return nil, fmt.Errorf("read active document metadata: %w", metadataErr)
		}
		rollbackMetadata[previous.RAGFlowDocumentID] = copyDocumentMetadata(previousMetadata)
		desiredMetadata[previous.RAGFlowDocumentID] = documentVersionMetadata(previousMetadata, logical, previous, newVersion.EffectiveFrom)
	}
	rollbackMetadata[newVersion.RAGFlowDocumentID] = copyDocumentMetadata(newMetadata)
	desiredMetadata[newVersion.RAGFlowDocumentID] = documentVersionMetadata(newMetadata, logical, newVersion, time.Time{})

	targetSourceStatus := newVersion.Status
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		changed, updateErr := tx.UpdateDocumentVersionStatus(ctx, tenantID, newVersion.ID, targetSourceStatus, model.DocumentVersionPublishing)
		if updateErr != nil {
			return updateErr
		}
		if !changed {
			return httperr.New(409, 40995, "document version transition is not allowed")
		}
		now := time.Now().UTC()
		attempt := &model.VersionPublishAttempt{
			ID: id.New(), TenantID: tenantID, LogicalDocumentID: logical.ID,
			NewVersionID: newVersion.ID, State: model.VersionPublishPreparing,
			SourceStatus: targetSourceStatus, Attempts: 1, CreatedAt: now, UpdatedAt: now,
			Kind: kind,
		}
		if previous != nil {
			previousID := previous.ID
			attempt.PreviousVersionID = &previousID
		}
		if attempt.DesiredMetadata, err = documentVersionMetadataJSON(desiredMetadata); err != nil {
			return err
		}
		if attempt.RollbackMetadata, err = documentVersionMetadataJSON(rollbackMetadata); err != nil {
			return err
		}
		return tx.CreateVersionPublishAttempt(ctx, attempt)
	})
	if err != nil {
		return nil, err
	}
	createdAttempt, err := s.Store.GetOpenVersionPublishAttempt(ctx, tenantID, logical.ID)
	if err != nil || createdAttempt == nil {
		if err == nil {
			err = fmt.Errorf("version publish attempt is missing after transaction")
		}
		_, _ = s.Store.UpdateDocumentVersionStatus(ctx, tenantID, newVersion.ID, model.DocumentVersionPublishing, targetSourceStatus)
		return nil, err
	}

	replaced := false
	for _, ragflowDocumentID := range []string{previousRAGFlowDocumentID(previous), newVersion.RAGFlowDocumentID} {
		if ragflowDocumentID == "" {
			continue
		}
		if err = s.RAGFlow.ReplaceDatasetDocumentMetadata(ctx, datasetLink.RAGFlowDatasetID, ragflowDocumentID, desiredMetadata[ragflowDocumentID]); err != nil {
			err = fmt.Errorf("update RAGFlow document metadata: %w", err)
			break
		}
		replaced = true
		updatedDocuments = append(updatedDocuments, ragflowDocumentID)
	}
	if replaced {
		createdAttempt.State = model.VersionPublishRAGFlowUpdate
		createdAttempt.UpdatedAt = time.Now().UTC()
		if attemptErr := s.Store.UpdateVersionPublishAttempt(ctx, createdAttempt); attemptErr != nil {
			updatedDocuments = rollbackDocumentMetadataOrder(updatedDocuments)
			if rollbackErr := s.rollbackPublishMetadata(ctx, datasetLink.RAGFlowDatasetID, rollbackMetadata, updatedDocuments); rollbackErr != nil {
				err = errors.Join(err, rollbackErr)
			}
			_, _ = s.Store.UpdateDocumentVersionStatus(ctx, tenantID, newVersion.ID, model.DocumentVersionPublishing, targetSourceStatus)
			createdAttempt.State = model.VersionPublishCompensated
			createdAttempt.LastError = truncatePublishError(err)
			createdAttempt.UpdatedAt = time.Now().UTC()
			_ = s.Store.UpdateVersionPublishAttempt(ctx, createdAttempt)
			return nil, err
		}
	}
	if err != nil {
		rollbackOrder := rollbackDocumentMetadataOrder(updatedDocuments)
		rollbackErr := s.rollbackPublishMetadata(ctx, datasetLink.RAGFlowDatasetID, rollbackMetadata, rollbackOrder)
		_, _ = s.Store.UpdateDocumentVersionStatus(ctx, tenantID, newVersion.ID, model.DocumentVersionPublishing, targetSourceStatus)
		createdAttempt.State = model.VersionPublishCompensated
		createdAttempt.LastError = truncatePublishError(errors.Join(err, rollbackErr))
		createdAttempt.UpdatedAt = time.Now().UTC()
		_ = s.Store.UpdateVersionPublishAttempt(ctx, createdAttempt)
		return nil, errors.Join(err, rollbackErr)
	}
	// Step 3 of doc/306 §8.5: the engine has to serve the revision *before* the
	// database points at it. The metadata above only labels the document; the flag
	// this writes is what retrieval actually respects. Doing it in the other order
	// would publish a revision the engine refuses to return.
	if enableErr := s.ensurePublishTargetEnabled(ctx, datasetLink.RAGFlowDatasetID, newVersion); enableErr != nil {
		// The flag may or may not have flipped (a timeout is not a refusal), so this
		// is the "result uncertain" row of §8.5's compensation table: keep the attempt
		// open with `compensation_required`, leave the revision `publishing`, and let
		// the reconciler decide with evidence instead of rolling back on a guess. The
		// retry budget is not spent, because no retry of *this* request can help —
		// what is missing is a fact about the engine.
		createdAttempt.State = model.VersionPublishPreparing
		createdAttempt.EnginePhase = model.VersionPublishStepCompensationRequired
		createdAttempt.LastError = truncatePublishError(enableErr)
		createdAttempt.ClaimedAt = nil
		createdAttempt.ClaimExpiresAt = nil
		createdAttempt.UpdatedAt = time.Now().UTC()
		if updateErr := s.Store.UpdateVersionPublishAttempt(ctx, createdAttempt); updateErr != nil {
			return nil, errors.Join(enableErr, updateErr)
		}
		if alertErr := s.RecordAlert(ctx, notify.Event{
			ID: id.New(), Title: "Version publish could not enable the target document", Severity: "warn",
			Type: "document_version.publish.engine_enable_failed", TenantID: tenantID,
			Resource: "document-version", ResourceID: newVersion.ID,
			Detail: "The engine flag on the revision that was about to go active could not be set, so the publish is held. " +
				"Nothing was rolled back: whether the engine already serves this document is unknown, and the reconciler will decide from evidence.",
			OccurredAt: time.Now().UTC(),
			Fields: map[string]string{
				"logical_document_id": logical.ID,
				"publish_attempt_id":  createdAttempt.ID,
				"new_version_id":      newVersion.ID,
			},
		}); alertErr != nil {
			logger.Warn("failed to record version publish enable alert", "attempt_id", createdAttempt.ID, "error", alertErr)
		}
		return nil, enableErr
	}
	createdAttempt.EnginePhase = model.VersionPublishStepNewEnabled
	createdAttempt.UpdatedAt = time.Now().UTC()
	if updateErr := s.Store.UpdateVersionPublishAttempt(ctx, createdAttempt); updateErr != nil {
		// A step nobody recorded is a step the reconciler has to guess about; treat it
		// as the same uncertain state rather than continuing to a commit.
		createdAttempt.EnginePhase = model.VersionPublishStepCompensationRequired
		createdAttempt.LastError = truncatePublishError(updateErr)
		_ = s.Store.UpdateVersionPublishAttempt(ctx, createdAttempt)
		return nil, updateErr
	}
	if err == nil {
		committedAt := time.Now().UTC()
		newVersion.Status = model.DocumentVersionActive
		newVersion.UpdatedAt = committedAt
		// The instant this revision went online is written, not re-derived: readers
		// used to answer "published when" from `updated_at`, which moves on every
		// later touch (doc/306 §11.4).
		newVersion.PublishedAt = &committedAt
		if previous != nil {
			previous.Status = model.DocumentVersionSuperseded
			previous.EffectiveTo = &newVersion.EffectiveFrom
			previous.SupersededAt = &committedAt
			previous.UpdatedAt = committedAt
		}
		createdAttempt.State = model.VersionPublishCommitted
		createdAttempt.EnginePhase = model.VersionPublishStepActiveCommitted
		createdAttempt.UpdatedAt = committedAt
		err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
			if previous != nil {
				changed, updateErr := tx.UpdateDocumentVersionStatus(ctx, tenantID, previous.ID, model.DocumentVersionActive, model.DocumentVersionSuperseded)
				if updateErr != nil {
					return updateErr
				}
				if !changed {
					return httperr.New(409, 40995, "active document version changed during publish")
				}
				if err := tx.UpdateDocumentVersion(ctx, previous); err != nil {
					return err
				}
			}
			changed, updateErr := tx.UpdateDocumentVersionStatus(ctx, tenantID, newVersion.ID, model.DocumentVersionPublishing, model.DocumentVersionActive)
			if updateErr != nil {
				return updateErr
			}
			if !changed {
				return httperr.New(409, 40995, "target document version changed during publish")
			}
			if err := tx.UpdateDocumentVersion(ctx, newVersion); err != nil {
				return err
			}
			if err := tx.UpdateVersionPublishAttempt(ctx, createdAttempt); err != nil {
				return err
			}
			previousVersionID := ""
			if previous != nil {
				previousVersionID = previous.ID
			}
			eventPayload, eventErr := json.Marshal(DocumentVersionPublishedPayload{
				LogicalDocumentID: logical.ID, NewVersionID: newVersion.ID,
				PreviousVersionID: &previousVersionID, NewVersion: newVersion.Version,
				PreviousVersion: previousVersionNo(previous), PublishAttemptID: createdAttempt.ID,
				ContentHash: newVersion.ContentHash,
			})
			if eventErr != nil {
				return eventErr
			}
			if err := tx.CreateOutboxEvent(ctx, &model.OutboxEvent{
				ID: id.New(), TenantID: tenantID, EventType: model.EventTypeDocumentVersionPublished,
				AggregateType: model.AggregateTypeDocumentVersion, AggregateID: newVersion.ID,
				Payload: string(eventPayload), OccurredAt: committedAt,
				CreatedAt: committedAt, UpdatedAt: committedAt,
			}); err != nil {
				return err
			}
			detailJSON := ""
			if encoded, encodeErr := json.Marshal(map[string]interface{}{
				"logical_document_id": logical.ID, "published_version": newVersion.Version,
				"previous_version": previousVersionNo(previous), "reason": reason,
				"publish_attempt_id": createdAttempt.ID,
			}); encodeErr == nil {
				detailJSON = string(encoded)
			}
			return tx.CreateAudit(ctx, &model.AuditLog{
				ID: id.New(), TenantID: tenantID, ActorTenantID: tenantID, TargetTenantID: tenantID,
				UserID: userID, Action: publishAction, Resource: "document-version",
				ResourceID: newVersion.ID, DetailJSON: detailJSON, At: committedAt,
				Result: "SUCCESS", AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
			})
		})
		if err != nil {
			rollbackOrder := rollbackDocumentMetadataOrder(updatedDocuments)
			rollbackErr := s.rollbackPublishMetadata(ctx, datasetLink.RAGFlowDatasetID, rollbackMetadata, rollbackOrder)
			_, _ = s.Store.UpdateDocumentVersionStatus(ctx, tenantID, newVersion.ID, model.DocumentVersionPublishing, targetSourceStatus)
			createdAttempt.State = model.VersionPublishCompensated
			createdAttempt.LastError = truncatePublishError(errors.Join(err, rollbackErr))
			createdAttempt.UpdatedAt = time.Now().UTC()
			_ = s.Store.UpdateVersionPublishAttempt(ctx, createdAttempt)
			return nil, errors.Join(err, rollbackErr)
		}
	}
	// Step 5 of doc/306 §8.5: disabling the previous engine document is cleanup that
	// runs *after* the commit (see settlePreviousDocumentAfterPublish for the two
	// properties this path must preserve).
	oldCleanupPending := s.settlePreviousDocumentAfterPublish(ctx, tenantID, createdAttempt, datasetLink.RAGFlowDatasetID, previous)
	return &VersionPublishResult{
		LogicalDocumentID: logical.ID, PreviousVersion: previousVersionNo(previous), PublishedVersion: newVersion.Version,
		PreviousRAGFlowDocumentID: previousRAGFlowDocumentID(previous), NewRAGFlowDocumentID: newVersion.RAGFlowDocumentID,
		EffectiveFrom: newVersion.EffectiveFrom, ContentHash: newVersion.ContentHash,
		PublishAttemptID: createdAttempt.ID, PublishedAt: newVersion.UpdatedAt,
		OldCleanupPending: oldCleanupPending,
	}, nil
}

func (s *Service) ListVersionPublishAttempts(ctx context.Context, tenantID, logicalDocumentID string, page, pageSize int, actorIDs ...string) ([]model.VersionPublishAttempt, int64, error) {
	if _, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID, actorIDs...); err != nil {
		return nil, 0, err
	}
	return s.Store.ListVersionPublishAttempts(ctx, tenantID, logicalDocumentID, page, pageSize)
}

func (s *Service) ensureSupersedeVersionOverlap(ctx context.Context, tenantID, logicalDocumentID string, newVersion, previous *model.DocumentVersion) error {
	versions, err := s.Store.ListGovernanceDocumentVersions(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return err
	}
	for index := range versions {
		other := &versions[index]
		if other.ID == newVersion.ID || (previous != nil && other.ID == previous.ID) {
			continue
		}
		if documentEffectiveRangesOverlap(newVersion.EffectiveFrom, newVersion.EffectiveTo, other.EffectiveFrom, other.EffectiveTo) {
			return httperr.New(409, 40995, "document version effective ranges overlap")
		}
	}
	return nil
}

func previousRAGFlowDocumentID(previous *model.DocumentVersion) string {
	if previous == nil {
		return ""
	}
	return previous.RAGFlowDocumentID
}

func previousVersionNo(previous *model.DocumentVersion) *int64 {
	if previous == nil {
		return nil
	}
	return &previous.Version
}

func copyDocumentMetadata(metadata map[string]interface{}) map[string]interface{} {
	copied := map[string]interface{}{}
	for key, value := range metadata {
		copied[key] = value
	}
	return copied
}

func documentVersionMetadata(base map[string]interface{}, logical *model.LogicalDocument, version *model.DocumentVersion, effectiveTo time.Time) map[string]interface{} {
	metadata := copyDocumentMetadata(base)
	metadata["rgx_logical_doc_id"] = logical.ID
	metadata["rgx_version"] = version.Version
	metadata["rgx_status"] = "active"
	metadata["rgx_effective_from"] = version.EffectiveFrom.UTC().Format(time.RFC3339Nano)
	if !effectiveTo.IsZero() {
		metadata["rgx_effective_to"] = effectiveTo.UTC().Format(time.RFC3339Nano)
	} else {
		delete(metadata, "rgx_effective_to")
	}
	metadata["rgx_content_hash"] = version.ContentHash
	return metadata
}

func documentVersionMetadataJSON(metadata map[string]map[string]interface{}) (string, error) {
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return "", fmt.Errorf("encode version publish metadata: %w", err)
	}
	return string(encoded), nil
}

func rollbackDocumentMetadataOrder(updated []string) []string {
	rolledBack := make([]string, 0, len(updated))
	for index := len(updated) - 1; index >= 0; index-- {
		rolledBack = append(rolledBack, updated[index])
	}
	return rolledBack
}

func (s *Service) rollbackPublishMetadata(ctx context.Context, datasetID string, rollbackMetadata map[string]map[string]interface{}, documents []string) error {
	var rollbackErrs []error
	for _, documentID := range documents {
		metadata, ok := rollbackMetadata[documentID]
		if !ok {
			metadata = map[string]interface{}{}
		}
		if err := s.RAGFlow.ReplaceDatasetDocumentMetadata(ctx, datasetID, documentID, metadata); err != nil {
			rollbackErrs = append(rollbackErrs, fmt.Errorf("rollback RAGFlow document metadata %s: %w", documentID, err))
		}
	}
	return errors.Join(rollbackErrs...)
}

func truncatePublishError(err error) string {
	if err == nil {
		return ""
	}
	// Rune-safe: publish errors may carry CJK provider messages.
	return strutil.Truncate(err.Error(), 1024)
}

func (s *Service) nextDocumentVersionNo(ctx context.Context, tenantID, logicalDocumentID string) (int64, error) {
	return s.Store.NextDocumentVersionNo(ctx, tenantID, logicalDocumentID)
}

func (s *Service) ensureNoDocumentVersionOverlap(ctx context.Context, tenantID, logicalDocumentID, excludeVersionID string, from time.Time, to *time.Time) error {
	versions, err := s.Store.ListGovernanceDocumentVersions(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return err
	}
	for index := range versions {
		other := &versions[index]
		if other.ID == excludeVersionID {
			continue
		}
		if documentEffectiveRangesOverlap(from, to, other.EffectiveFrom, other.EffectiveTo) {
			return httperr.New(409, 40995, "document version effective ranges overlap")
		}
	}
	return nil
}

func (s *Service) recordDocumentVersionAudit(ctx context.Context, tenantID, userID, action, resource, resourceID string, detail map[string]interface{}) error {
	detailJSON := ""
	if detail != nil {
		encoded, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		detailJSON = string(encoded)
	}
	return s.Store.CreateAudit(ctx, &model.AuditLog{
		ID: id.New(), TenantID: tenantID, ActorTenantID: tenantID, TargetTenantID: tenantID,
		UserID: userID, Action: action, Resource: resource, ResourceID: resourceID,
		DetailJSON: detailJSON, At: time.Now().UTC(), Result: "SUCCESS",
		AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
	})
}

// documentVersionTransitionAllowed is the closed set of revision transitions.
//
// `failed` has out-edges and that is not an oversight: doc/306 §5.3 keeps
// `failed` as a *lifecycle* value rather than a terminal publish state, because a
// failed revision that can never leave `failed` can only be replaced by hand —
// which is how a document ends up with no revision at all. The only permitted
// exit is a fresh publish attempt onto the same revision; `active` is still
// reachable only from the publish transaction, so "retry" cannot fake a publish.
func documentVersionTransitionAllowed(from, to string) bool {
	switch from {
	case model.DocumentVersionDraft:
		return to == model.DocumentVersionPublishing || to == model.DocumentVersionArchived || to == model.DocumentVersionFailed
	case model.DocumentVersionPublishing:
		// `publishing → superseded` is not symmetry for its own sake: a failed publish
		// whose `SourceStatus` was `superseded` must recover to `superseded`, never to
		// `draft` (doc/306 §0.9 P1, §11.4). Recovery writes the source status back on
		// the failure path; the PATCH transition endpoint has to be able to express the
		// same edge, otherwise the allow-list and the recovery path disagree about what
		// is legal (doc/306 line 1160).
		return to == model.DocumentVersionDraft || to == model.DocumentVersionFailed || to == model.DocumentVersionSuperseded
	case model.DocumentVersionActive:
		return to == model.DocumentVersionSuperseded
	case model.DocumentVersionSuperseded:
		// `superseded → archived` is the retention edge (doc/306 §11.4): a revision
		// that has been offline long enough is archived rather than deleted, and this
		// edge is what lets a cleanup job reach that terminal state at all.
		return to == model.DocumentVersionPublishing || to == model.DocumentVersionArchived
	case model.DocumentVersionFailed:
		// `failed → draft` is the retry edge (doc/306 §5.3, line 583): a revision whose
		// publish or parse failed has to become publishable again, and the alternative
		// ("create another revision") leaves the failed one behind forever. Resetting to
		// `draft` is safe rather than a shortcut past the gate, because the gate re-runs
		// on every publish request: a revision whose `processing_stage` is still `failed`
		// is refused with `stage_failed`, which no approval can override.
		return to == model.DocumentVersionPublishing || to == model.DocumentVersionArchived || to == model.DocumentVersionDraft
	default:
		return false
	}
}

func normalizeDocumentSourceURI(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if len(value) > 512 {
		return "", httperr.BadRequest(40090, "source_uri must be at most 512 characters")
	}
	return value, nil
}

func normalizeDocumentContentHash(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if !sha256Pattern.MatchString(value) {
		return "", httperr.BadRequest(40090, "content_hash must be a SHA-256 hex digest")
	}
	return value, nil
}

func validateDocumentEffectiveRange(from time.Time, to *time.Time) error {
	if from.IsZero() {
		return httperr.BadRequest(40090, "effective_from is required")
	}
	if to != nil && !to.After(from) {
		return httperr.BadRequest(40090, "effective_to must be after effective_from")
	}
	return nil
}

func toUTCTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}

func documentEffectiveRangesOverlap(fromA time.Time, toA *time.Time, fromB time.Time, toB *time.Time) bool {
	endA := fromA
	if toA != nil {
		endA = *toA
	}
	endB := fromB
	if toB != nil {
		endB = *toB
	}
	return fromA.Before(endB) && fromB.Before(endA)
}
