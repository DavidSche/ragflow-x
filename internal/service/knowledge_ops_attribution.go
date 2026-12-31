package service

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// normalizeKnowledgeDatasetIDs trims, de-duplicates and sorts dataset link ids
// so the stored snapshot is stable regardless of engine response ordering.
func normalizeKnowledgeDatasetIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func knowledgeDatasetIDsJSON(ids []string) string {
	normalized := normalizeKnowledgeDatasetIDs(ids)
	if len(normalized) == 0 {
		return ""
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func normalizeAttributionCompleteness(value string) string {
	switch strings.TrimSpace(value) {
	case model.AttributionCompletenessComplete:
		return model.AttributionCompletenessComplete
	case model.AttributionCompletenessPartial:
		return model.AttributionCompletenessPartial
	default:
		return model.AttributionCompletenessUnknown
	}
}

func combineAttributionCompleteness(retrieved, cited string) string {
	retrieved = normalizeAttributionCompleteness(retrieved)
	cited = normalizeAttributionCompleteness(cited)
	if retrieved == model.AttributionCompletenessUnknown || cited == model.AttributionCompletenessUnknown {
		return model.AttributionCompletenessUnknown
	}
	if retrieved == model.AttributionCompletenessPartial || cited == model.AttributionCompletenessPartial {
		return model.AttributionCompletenessPartial
	}
	return model.AttributionCompletenessComplete
}

// applyKnowledgeEventDatasetAttribution records DS-25 / G4-01 attribution on a
// knowledge-ops event. Completeness is never defaulted to complete: callers
// that cannot prove the set pass unknown.
func applyKnowledgeEventDatasetAttribution(
	event *model.KnowledgeOpsEvent,
	configured, requested, retrieved, cited []string,
	retrievedCompleteness, citedCompleteness string,
) {
	if event == nil {
		return
	}
	retrievedCompleteness = normalizeAttributionCompleteness(retrievedCompleteness)
	citedCompleteness = normalizeAttributionCompleteness(citedCompleteness)
	event.ConfiguredDatasetIDsJSON = knowledgeDatasetIDsJSON(configured)
	event.RequestedDatasetIDsJSON = knowledgeDatasetIDsJSON(requested)
	event.RetrievedDatasetIDsJSON = knowledgeDatasetIDsJSON(retrieved)
	event.CitedDatasetIDsJSON = knowledgeDatasetIDsJSON(cited)
	event.RetrievedAttributionCompleteness = retrievedCompleteness
	event.CitedAttributionCompleteness = citedCompleteness
	event.AttributionCompleteness = combineAttributionCompleteness(retrievedCompleteness, citedCompleteness)
}

// citedDatasetAttribution maps engine references onto the authorized dataset
// link set without persisting citation rows (used by search app, which keeps
// its own delivery path). Unresolved references never count as complete.
func (s *Service) citedDatasetAttribution(
	ctx context.Context, tenantID string, datasetIDs []string,
	references []map[string]interface{},
) ([]string, string) {
	if len(references) == 0 {
		return nil, model.AttributionCompletenessComplete
	}
	byRef := make(map[string]*model.DatasetLink, len(datasetIDs)*2)
	links := make([]*model.DatasetLink, 0, len(datasetIDs))
	for _, datasetID := range normalizeKnowledgeDatasetIDs(datasetIDs) {
		link, err := s.Store.GetRAGFlowDatasetLinkForScope(ctx, false, []string{tenantID}, datasetID)
		if err != nil {
			logger.Warn("citation dataset lookup failed", "dataset_id", datasetID, "error", err)
			continue
		}
		if link == nil {
			link, err = s.Store.GetDatasetLink(ctx, tenantID, datasetID)
			if err != nil {
				logger.Warn("citation dataset lookup failed", "dataset_id", datasetID, "error", err)
				continue
			}
		}
		if link == nil {
			continue
		}
		byRef[link.RAGFlowDatasetID] = link
		byRef[link.ID] = link
		links = append(links, link)
	}
	attempted, unresolved := 0, 0
	cited := make([]string, 0, 4)
	for _, citation := range references {
		if citation == nil {
			continue
		}
		documentID := stringFromAny(citation["document_id"])
		if documentID == "" {
			documentID = stringFromAny(citation["doc_id"])
		}
		chunkID := stringFromAny(citation["chunk_id"])
		if chunkID == "" {
			chunkID = stringFromAny(citation["id"])
		}
		if documentID == "" || chunkID == "" {
			continue
		}
		attempted++
		datasetID := stringFromAny(citation["dataset_id"])
		if datasetID == "" {
			datasetID = stringFromAny(citation["dataset"])
		}
		var dataset *model.DatasetLink
		if datasetID != "" {
			dataset = byRef[datasetID]
		} else if len(links) == 1 {
			dataset = links[0]
		}
		if dataset == nil {
			unresolved++
			continue
		}
		cited = append(cited, dataset.ID)
	}
	cited = normalizeKnowledgeDatasetIDs(cited)
	if unresolved == 0 && attempted > 0 {
		return cited, model.AttributionCompletenessComplete
	}
	if len(cited) > 0 {
		return cited, model.AttributionCompletenessPartial
	}
	return cited, model.AttributionCompletenessUnknown
}
