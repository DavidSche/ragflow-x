package service

import (
	"context"
	"fmt"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// Attachment lifecycle gate (doc/develop/448 §3.1).
//
// Until the temporary-attachment lifecycle gate is closed, attachments are only
// admitted in low-sensitivity contexts. The check uses the strictest
// canonical sensitivity of the target application's bound datasets, the same
// fail-closed scale as sensitivity routing: an unclassified or unresolvable
// dataset is treated as top_secret and refused. The ceiling is deliberately
// enforced at both upload authorization and consume authorization, so changing
// a dataset's sensitivity after upload cannot be bypassed by the stored ticket.
const attachmentMaxContextSensitivity = model.SensitivityInternal

func (s *Service) enforceAttachmentSensitivityCeiling(ctx context.Context, tenantID, purpose, appID string) error {
	var datasetIDs []string
	switch purpose {
	case model.AttachmentPurposeAgent:
		live, err := s.RAGFlow.GetAgent(ctx, appID)
		if err != nil || live == nil {
			return attachmentSensitivityDenied("attachment context sensitivity cannot be verified")
		}
		collectionEgressDatasetIDs(map[string]any(live.Dsl), &datasetIDs)
	case model.AttachmentPurposeChat:
		shadow, err := s.Store.GetChatShadow(ctx, tenantID, appID, false)
		if err != nil || shadow == nil {
			return attachmentSensitivityDenied("attachment context sensitivity cannot be verified")
		}
		datasetIDs = egressGateDatasetIDs(shadow.DatasetIDs)
	default:
		return attachmentSensitivityDenied("attachment context is not verifiable")
	}
	return s.enforceAttachmentSensitivityForDatasets(ctx, tenantID, datasetIDs)
}

// enforceAttachmentSensitivityForDatasets applies the pre-upload/consume
// sensitivity ceiling to an already-resolved dataset set. Callers that fetch a
// live canvas on the request path can surface the route's upstream 404/502
// before this gate instead of collapsing that failure into a 403.
func (s *Service) enforceAttachmentSensitivityForDatasets(ctx context.Context, tenantID string, datasetIDs []string) error {
	datasetIDs = trimmedUniqueStrings(datasetIDs)
	level, rank := model.SensitivityInternal, 1
	for _, datasetID := range datasetIDs {
		asset := s.resolveEgressGateAsset(ctx, tenantID, datasetID)
		if asset.Rank > rank {
			rank, level = asset.Rank, asset.EffectiveSensitivity
		}
	}
	maxRank, _ := model.CanonicalSensitivityRank(attachmentMaxContextSensitivity)
	if rank > maxRank {
		return attachmentSensitivityDenied(fmt.Sprintf(
			"attachments are not allowed while the target context sensitivity is %s (max %s)",
			level, attachmentMaxContextSensitivity))
	}
	return nil
}

func attachmentSensitivityDenied(message string) error {
	return httperr.New(403, httperr.CodeAttachmentSensitivityDenied, message)
}
