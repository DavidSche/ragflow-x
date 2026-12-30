package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Source identity mapping (doc/306 §11.7, P1a).
//
// The service exists to keep three rules out of the handlers:
//
//  1. A source key maps to at most one logical document, and the mapping is
//     keyed by hash — the raw key is display text.
//  2. A *new* mapping may not silently take over an existing one. Re-pointing a
//     key is a conflict that a human confirms, because the alternative is that
//     the next scan quietly routes one file's revisions onto another file's
//     logical document.
//  3. A filename is never identity. Nothing in this file reads `Name`.

// SourceIdentityInput registers a mapping. `SourceKey` is the namespaced key the
// connector (or the upload path) produces, e.g. `drive:hr/制度.docx`.
type SourceIdentityInput struct {
	SourceKey         string `json:"source_key" binding:"required"`
	LogicalDocumentID string `json:"logical_document_id" binding:"required"`
	BindingID         string `json:"binding_id"`
	Confidence        string `json:"confidence"`
	Reason            string `json:"reason"`
}

// SourceIdentityConfirmInput settles a pending/conflict row. The logical
// document is required: a confirmation that does not name a destination is not
// a decision, and letting it default to the existing (suspect) target is how a
// conflict gets "confirmed" by a click that changed nothing.
type SourceIdentityConfirmInput struct {
	LogicalDocumentID string `json:"logical_document_id" binding:"required"`
	Reason            string `json:"reason" binding:"required"`
}

type SourceIdentityDisableInput struct {
	Reason string `json:"reason" binding:"required"`
}

// SourceKeyHash is the only thing the unique index and every lookup use.
func SourceKeyHash(sourceKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(sourceKey)))
	return hex.EncodeToString(sum[:])
}

func normalizeSourceIdentityConfidence(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return model.SourceIdentityConfidenceManual
	}
	return value
}

func isSourceIdentityConfidence(value string) bool {
	for _, candidate := range model.SourceIdentityConfidences() {
		if candidate == value {
			return true
		}
	}
	return false
}

// RegisterSourceIdentity creates the mapping, or answers the existing one. It
// deliberately does *not* update an existing row: "register again" is the shape
// a retrying scanner has, and a retry must not be able to re-point a key.
func (s *Service) RegisterSourceIdentity(
	ctx context.Context, tenantID, userID, datasetID string, input SourceIdentityInput,
) (*model.SourceIdentityMap, bool, error) {
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, false, err
	}
	sourceKey := strings.TrimSpace(input.SourceKey)
	if sourceKey == "" {
		return nil, false, httperr.BadRequest(40090, "source_key is required")
	}
	if len(sourceKey) > 255 {
		return nil, false, httperr.BadRequest(40090, "source_key must be at most 255 characters")
	}
	// The logical document must belong to *this* dataset. Cross-dataset identity
	// would let one dataset's scan publish into another's retrieval scope, which is
	// a permission bug wearing an identity bug's clothes.
	logical, err := s.GetLogicalDocument(ctx, tenantID, strings.TrimSpace(input.LogicalDocumentID))
	if err != nil {
		return nil, false, err
	}
	if logical.DatasetID != dataset.ID {
		return nil, false, httperr.BadRequest(40090, "logical_document_id must belong to the same dataset")
	}
	confidence := normalizeSourceIdentityConfidence(input.Confidence)
	if !isSourceIdentityConfidence(confidence) {
		return nil, false, httperr.BadRequest(40090, "confidence must be exact, derived or manual")
	}
	keyHash := SourceKeyHash(sourceKey)
	existing, err := s.Store.GetSourceIdentityMapByKey(ctx, tenantID, dataset.ID, keyHash)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		return existing, false, nil
	}
	now := time.Now().UTC()
	row := &model.SourceIdentityMap{
		ID: id.New(), TenantID: tenantID, DatasetID: dataset.ID,
		SourceKey: sourceKey, SourceKeyHash: keyHash,
		BindingID: strings.TrimSpace(input.BindingID), LogicalDocumentID: logical.ID,
		MappingOrigin: model.SourceIdentityOriginManual, Confidence: confidence,
		// A `derived` mapping is not allowed to route on its own. Storing it as
		// pending is what makes that rule survive a process restart: a Worker that
		// only reads `status=active` cannot resurrect it by forgetting the check.
		Status:    model.SourceIdentityActive,
		Reason:    strings.TrimSpace(input.Reason),
		CreatedBy: userID, CreatedAt: now, UpdatedAt: now,
	}
	if confidence == model.SourceIdentityConfidenceDerived {
		row.Status = model.SourceIdentityPending
	}
	if err := s.Store.CreateSourceIdentityMap(ctx, row); err != nil {
		// A concurrent registration of the same key wins the unique index; re-read
		// rather than reporting a 500 for the expected race.
		if again, readErr := s.Store.GetSourceIdentityMapByKey(ctx, tenantID, dataset.ID, keyHash); readErr == nil && again != nil {
			return again, false, nil
		}
		return nil, false, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "source_identity.create", "source-identity", row.ID, map[string]interface{}{
		"dataset_id": dataset.ID, "source_key": row.SourceKey,
		"logical_document_id": row.LogicalDocumentID, "confidence": row.Confidence,
		"status": row.Status,
	}); err != nil {
		return nil, false, err
	}
	return row, true, nil
}

func (s *Service) ListSourceIdentities(
	ctx context.Context, tenantID, datasetID string, filter repository.SourceIdentityFilter, page, pageSize int, actorIDs ...string,
) ([]model.SourceIdentityMap, int64, error) {
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, 0, err
	}
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), dataset.ID); err != nil {
		return nil, 0, err
	}
	return s.Store.ListSourceIdentityMaps(ctx, tenantID, dataset.ID, filter, page, pageSize)
}

// ConfirmSourceIdentity settles a pending or conflicting mapping. Confirmation
// also upgrades `derived` to `exact`: the confidence a human has checked is not
// the confidence a machine guessed, and leaving the old value would make the UI
// keep warning about a row nobody needs to look at again.
func (s *Service) ConfirmSourceIdentity(
	ctx context.Context, tenantID, userID, identityID string, input SourceIdentityConfirmInput,
) (*model.SourceIdentityMap, error) {
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	row, err := s.Store.GetSourceIdentityMap(ctx, tenantID, identityID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, httperr.NotFound("source identity not found")
	}
	target, err := s.GetLogicalDocument(ctx, tenantID, strings.TrimSpace(input.LogicalDocumentID))
	if err != nil {
		return nil, err
	}
	if target.DatasetID != row.DatasetID {
		return nil, httperr.BadRequest(40090, "logical_document_id must belong to the same dataset")
	}
	now := time.Now().UTC()
	row.LogicalDocumentID = target.ID
	row.Status = model.SourceIdentityActive
	row.Confidence = model.SourceIdentityConfidenceExact
	row.MappingOrigin = model.SourceIdentityOriginConfirmed
	row.Reason = reason
	row.ConfirmedBy = userID
	row.ConfirmedAt = &now
	row.UpdatedAt = now
	if err := s.Store.UpdateSourceIdentityMap(ctx, row); err != nil {
		return nil, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "source_identity.confirm", "source-identity", row.ID, map[string]interface{}{
		"logical_document_id": row.LogicalDocumentID, "reason": reason,
	}); err != nil {
		return nil, err
	}
	return row, nil
}

// DisableSourceIdentity stops the mapping from routing. It does not delete the
// row: "this source used to belong to that document" is a fact an audit needs,
// and a deleted row would let the next scan re-register the key as brand new.
func (s *Service) DisableSourceIdentity(
	ctx context.Context, tenantID, userID, identityID string, input SourceIdentityDisableInput,
) (*model.SourceIdentityMap, error) {
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	row, err := s.Store.GetSourceIdentityMap(ctx, tenantID, identityID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, httperr.NotFound("source identity not found")
	}
	row.Status = model.SourceIdentityDisabled
	row.Reason = reason
	row.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpdateSourceIdentityMap(ctx, row); err != nil {
		return nil, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "source_identity.disable", "source-identity", row.ID, map[string]interface{}{
		"reason": reason,
	}); err != nil {
		return nil, err
	}
	return row, nil
}

// ResolveSourceIdentity is the read a scanner needs: the active logical document
// for a key, or nil when the key is unknown, pending, conflicted or disabled.
// Returning nil (not an error) for the un-settled states is deliberate — "this
// source needs a human" is an outcome, not a failure of the lookup.
func (s *Service) ResolveSourceIdentity(ctx context.Context, tenantID, datasetID, sourceKey string, actorIDs ...string) (*model.SourceIdentityMap, error) {
	if strings.TrimSpace(sourceKey) == "" {
		return nil, httperr.BadRequest(40090, "source_key is required")
	}
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), datasetID); err != nil {
		return nil, err
	}
	row, err := s.Store.GetSourceIdentityMapByKey(ctx, tenantID, datasetID, SourceKeyHash(sourceKey))
	if err != nil || row == nil {
		return nil, err
	}
	if row.Status != model.SourceIdentityActive {
		return nil, nil
	}
	return row, nil
}
