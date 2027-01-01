package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

const knowledgeTaskRetrievalMaxPageSize = 30

// KnowledgeTaskRetrievalTestInput is the optional override surface for a
// knowledge-task regression quick check. An empty body derives the query,
// dataset and target documents from the task's source snapshot.
type KnowledgeTaskRetrievalTestInput struct {
	Query       string   `json:"query"`
	DatasetID   string   `json:"dataset_id"`
	DocumentIDs []string `json:"document_ids"`
	PageSize    int      `json:"page_size"`
}

// KnowledgeTaskRetrievalTestResult is both the HTTP response payload and the
// persisted regression evidence. It deliberately carries no chunk content:
// manage:knowledge-ops is not a content-read permission.
type KnowledgeTaskRetrievalTestResult struct {
	Status            string   `json:"status"`
	Query             string   `json:"query"`
	DatasetID         string   `json:"dataset_id"`
	TargetDocumentIDs []string `json:"target_document_ids"`
	HitDocumentIDs    []string `json:"hit_document_ids"`
	PageSize          int      `json:"page_size"`
	DurationMs        int64    `json:"duration_ms"`
	RanAt             string   `json:"ran_at"`
}

type KnowledgeTaskRetrievalTestResponse struct {
	Task   *model.KnowledgeTask             `json:"task"`
	Result KnowledgeTaskRetrievalTestResult `json:"result"`
}

// RunKnowledgeTaskRetrievalTest executes a lightweight retrieval regression
// check for a knowledge task. A top-K chunk whose document_id matches any
// target document passes the task; the provider is never given a document
// filter so target membership is judged on the same top-K the product sees.
func (s *Service) RunKnowledgeTaskRetrievalTest(
	ctx context.Context, actorID, tenantID, taskID string, input KnowledgeTaskRetrievalTestInput,
) (*KnowledgeTaskRetrievalTestResponse, error) {
	if err := s.Authorize(ctx, actorID, "manage", "knowledge-ops"); err != nil {
		return nil, err
	}
	scopeAll := s.KnowledgeOpsScopeAll(ctx, actorID)
	task, err := s.Store.GetKnowledgeTask(ctx, tenantID, taskID, scopeAll)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, httperr.NotFound("knowledge task not found")
		}
		return nil, err
	}
	if task.ID == "" {
		return nil, httperr.NotFound("knowledge task not found")
	}
	if task.Category != model.FeedbackAttributionKnowledge {
		return nil, httperr.BadRequest(40097, "retrieval testing is only available for knowledge tasks; use Eval for other categories")
	}
	switch task.Status {
	case model.KnowledgeTaskOpen, model.KnowledgeTaskInProgress, model.KnowledgeTaskBlocked:
	default:
		return nil, httperr.New(409, httperr.CodeKnowledgeTaskTransition, "retrieval testing is not allowed for a closed or pending-approval task")
	}
	pageSize := input.PageSize
	if pageSize <= 0 {
		pageSize = datasetRetrievalTestDefaultPageSize
	}
	if pageSize > knowledgeTaskRetrievalMaxPageSize {
		return nil, httperr.BadRequest(40097, "page_size must not exceed 30")
	}

	query, err := s.resolveKnowledgeTaskRetrievalQuery(ctx, task, input.Query)
	if err != nil {
		return nil, err
	}
	if query == "" {
		return nil, httperr.BadRequest(40097, "query is required")
	}
	datasetID := strings.TrimSpace(input.DatasetID)
	found, err := s.resolveKnowledgeTaskRetrievalDataset(ctx, task, datasetID)
	if err != nil {
		return nil, err
	}
	if found == nil || strings.TrimSpace(found.RAGFlowDatasetID) == "" {
		return nil, httperr.BadRequest(40097, "dataset_id is required and must resolve to a RAGFlow dataset")
	}
	targetDocuments, err := s.resolveKnowledgeTaskRetrievalTargets(ctx, task, input.DocumentIDs)
	if err != nil {
		return nil, err
	}
	if len(targetDocuments) == 0 {
		return nil, httperr.BadRequest(40097, "target document is required; pass document_ids or use Eval")
	}

	taskTenantID := task.TenantID
	if taskTenantID == "" {
		taskTenantID = tenantID
	}
	if err := s.enforceBusinessDatasetDataScope(ctx, found.TenantID, actorID, []string{found.ID}); err != nil {
		return nil, err
	}
	if err := s.EnforceRetrievalControls(ctx, found.TenantID, []string{found.ID, found.RAGFlowDatasetID}); err != nil {
		return nil, err
	}

	event := &model.KnowledgeOpsEvent{
		RequestID: id.New(), TenantID: found.TenantID, UserID: actorID,
		AttributionSource: model.AttributionSourceActor,
		AppType:           KnowledgeOpsAppTypeRetrievalTest, AppID: found.ID,
		Question:     truncateKnowledgeText(query, 2048),
		QuestionHash: normalizeKnowledgeQuestion(query),
	}
	applyKnowledgeEventDatasetAttribution(event, []string{found.ID}, []string{found.ID}, nil, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)

	activeScope, scopeErr := s.loadKnowledgeActiveVersionScope(ctx, taskTenantID, found.ID, actorID)
	if scopeErr != nil {
		activeScope = nil
	}
	threshold := datasetRetrievalTestDefaultThreshold
	weight := datasetRetrievalTestDefaultWeight
	buildRequest := func(size int) ragflow.RetrievalTestingRequest {
		return ragflow.RetrievalTestingRequest{
			DatasetIDs:             []string{found.RAGFlowDatasetID},
			Question:               query,
			Page:                   1,
			PageSize:               size,
			SimilarityThreshold:    &threshold,
			VectorSimilarityWeight: &weight,
		}
	}
	startedAt := time.Now()
	result, activeFilter, retrievalErr := s.retrieveTestingWithActiveVersions(ctx, activeScope, pageSize, buildRequest)
	durationMs := time.Since(startedAt).Milliseconds()
	event.DurationMs = durationMs
	if retrievalErr != nil {
		event.Status = "failed"
		s.recordKnowledgeEvent(ctx, event)
		return nil, retrievalErr
	}
	if result == nil {
		result = &ragflow.RetrievalTestingResult{}
	}
	hits := knowledgeTaskHitDocumentIDs(result)
	status := model.KnowledgeTaskRegressionFailed
	if intersectsStrings(targetDocuments, hits) {
		status = model.KnowledgeTaskRegressionPassed
	}
	ranAt := time.Now().UTC()
	response := KnowledgeTaskRetrievalTestResult{
		Status:            status,
		Query:             query,
		DatasetID:         found.ID,
		TargetDocumentIDs: targetDocuments,
		HitDocumentIDs:    hits,
		PageSize:          pageSize,
		DurationMs:        durationMs,
		RanAt:             ranAt.Format(time.RFC3339Nano),
	}
	evidenceJSON, marshalErr := json.Marshal(response)
	if marshalErr != nil {
		return nil, httperr.New(500, 50000, "failed to encode retrieval test evidence")
	}
	updates := map[string]interface{}{
		"regression_mode":          model.KnowledgeTaskRegressionModeRetrievalTest,
		"regression_evidence_json": string(evidenceJSON),
		"regression_status":        status,
		"regression_verified_at":   ranAt,
	}
	updated, err := s.Store.UpdateKnowledgeTask(ctx, tenantID, task.ID, scopeAll, updates)
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, httperr.NotFound("knowledge task not found")
	}

	event.Status = "completed"
	event.CitationsCount = len(result.Chunks)
	evidence := s.buildNativeRetrievalEvidence(ctx, found.TenantID, actorID, found.ID, found.RAGFlowDatasetID, result.Chunks)
	if activeFilter != nil && activeFilter.ACLDropped > 0 {
		evidence.ACLDropped += activeFilter.ACLDropped
		evidence.Completeness = TurnEvidencePartial
		evidence.Degraded = true
	}
	var retrievedDatasetIDs []string
	if len(evidence.Sources) > 0 {
		retrievedDatasetIDs = []string{found.ID}
	}
	applyKnowledgeEventDatasetAttribution(event, []string{found.ID}, []string{found.ID}, retrievedDatasetIDs, nil, evidence.Completeness, model.AttributionCompletenessComplete)
	s.recordKnowledgeEvent(ctx, event)

	updatedTask, err := s.Store.GetKnowledgeTask(ctx, tenantID, task.ID, scopeAll)
	if err != nil {
		return nil, err
	}
	return &KnowledgeTaskRetrievalTestResponse{Task: updatedTask, Result: response}, nil
}

func (s *Service) resolveKnowledgeTaskRetrievalQuery(ctx context.Context, task *model.KnowledgeTask, explicit string) (string, error) {
	if query := strings.TrimSpace(explicit); query != "" {
		return query, nil
	}
	if strings.TrimSpace(task.SourceEventID) != "" {
		event, err := s.Store.GetKnowledgeOpsEvent(ctx, task.TenantID, task.SourceEventID, false)
		if err != nil {
			return "", err
		}
		if event != nil {
			if question := strings.TrimSpace(event.Question); question != "" {
				return question, nil
			}
		}
	}
	if strings.TrimSpace(task.SourceRequestID) != "" {
		event, err := s.Store.GetKnowledgeOpsEventByRequestID(ctx, task.TenantID, task.SourceRequestID)
		if err != nil {
			return "", err
		}
		if event != nil {
			if question := strings.TrimSpace(event.Question); question != "" {
				return question, nil
			}
		}
	}
	return strings.TrimSpace(task.Title), nil
}

func (s *Service) resolveKnowledgeTaskRetrievalDataset(ctx context.Context, task *model.KnowledgeTask, explicit string) (*model.DatasetLink, error) {
	if explicit != "" {
		scope := currentTenantScope(task.TenantID)
		link, err := s.Store.GetDatasetLinkForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), explicit)
		if err != nil {
			return nil, err
		}
		if link == nil {
			return nil, nil
		}
		return link, nil
	}
	sourceDatasetID := strings.TrimSpace(task.SourceDatasetID)
	if sourceDatasetID == "" {
		return nil, nil
	}
	link, err := s.Store.GetDatasetLink(ctx, task.TenantID, sourceDatasetID)
	if err != nil {
		return nil, err
	}
	if link != nil {
		return link, nil
	}
	return s.Store.GetDatasetLinkByEngineID(ctx, task.TenantID, sourceDatasetID)
}

func (s *Service) resolveKnowledgeTaskRetrievalTargets(ctx context.Context, task *model.KnowledgeTask, explicit []string) ([]string, error) {
	if len(explicit) > 0 {
		out := make([]string, 0, len(explicit))
		seen := map[string]bool{}
		for _, raw := range explicit {
			documentID := strings.TrimSpace(raw)
			if documentID == "" {
				return nil, httperr.BadRequest(40097, "document_ids must not contain an empty id")
			}
			if !seen[documentID] {
				seen[documentID] = true
				out = append(out, documentID)
			}
		}
		return out, nil
	}
	snapshotID := strings.TrimSpace(task.SourceAnswerSnapshotID)
	if snapshotID == "" {
		return nil, nil
	}
	snapshot, err := s.Store.GetAnswerSnapshot(ctx, task.TenantID, snapshotID)
	if err != nil {
		return nil, err
	}
	if snapshot == nil || strings.TrimSpace(snapshot.CitationsJSON) == "" {
		return nil, nil
	}
	var citations []model.AnswerCitation
	if err := json.Unmarshal([]byte(snapshot.CitationsJSON), &citations); err != nil {
		return nil, nil
	}
	if len(citations) == 0 {
		return nil, nil
	}
	target := strings.TrimSpace(citations[0].DocumentID)
	for _, citation := range citations {
		if citation.ID == task.SourceCitationID {
			if documentID := strings.TrimSpace(citation.DocumentID); documentID != "" {
				return []string{documentID}, nil
			}
			break
		}
	}
	if target == "" {
		return nil, nil
	}
	return []string{target}, nil
}

func knowledgeTaskHitDocumentIDs(result *ragflow.RetrievalTestingResult) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, hit := range result.Hits {
		documentID := strings.TrimSpace(hit.DocumentID)
		if documentID != "" && !seen[documentID] {
			seen[documentID] = true
			out = append(out, documentID)
		}
	}
	for _, chunk := range result.Chunks {
		if chunk == nil {
			continue
		}
		documentID := strings.TrimSpace(valueString(chunk["document_id"]))
		if documentID != "" && !seen[documentID] {
			seen[documentID] = true
			out = append(out, documentID)
		}
	}
	return out
}

func validateKnowledgeTaskRetrievalEvidenceJSON(raw string, verifiedAt *time.Time) error {
	if verifiedAt == nil {
		return httperr.BadRequest(40097, "retrieval test evidence is required to resolve this task")
	}
	var evidence KnowledgeTaskRetrievalTestResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &evidence); err != nil {
		return httperr.BadRequest(40097, "retrieval test evidence is invalid")
	}
	if evidence.Status != model.KnowledgeTaskRegressionPassed ||
		len(evidence.TargetDocumentIDs) == 0 || len(evidence.HitDocumentIDs) == 0 ||
		!intersectsStrings(evidence.TargetDocumentIDs, evidence.HitDocumentIDs) {
		return httperr.BadRequest(40097, "retrieval test evidence does not prove a passed target hit")
	}
	return nil
}

func validateKnowledgeTaskRetrievalEvidence(task *model.KnowledgeTask) error {
	return validateKnowledgeTaskRetrievalEvidenceJSON(task.RegressionEvidenceJSON, task.RegressionVerifiedAt)
}

func intersectsStrings(left, right []string) bool {
	set := make(map[string]bool, len(right))
	for _, value := range right {
		set[value] = true
	}
	for _, value := range left {
		if set[value] {
			return true
		}
	}
	return false
}
