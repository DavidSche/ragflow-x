package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"gorm.io/gorm"
)

type AnswerDeliveryInput struct {
	TenantID           string
	ProjectID          string
	SessionID          string
	AssistantID        string
	AssistantReleaseID string
	PrincipalID        string
	// AttributionSource is actor | owner_legacy for PrincipalID (DS-21). An
	// empty value fails closed to owner_legacy in the projection.
	AttributionSource string
	Question          string
	Model             string
	RequestID         string
	TraceID           string
	Channel           string
	AnswerStatus      string
	CompletionReason  string
	LifecycleState    string
	ReasonCode        string
	UserMessage       string
	AdminReason       string
	Summary           string
	Content           string
	Citations         []model.AnswerCitation
	Artifacts         []model.AnswerArtifact
	Execution         []map[string]interface{}
	Limitations       []string
	Actions           []map[string]interface{}
	// Pushdown carries the retrieval-layer metadata_condition evidence
	// (doc/123 §7); nil means the scenario has no pushdown channel.
	Pushdown *pushdownEvidence
	// Routing carries the grading-driven routing evidence (doc/develop/419 row
	// 11); nil means the scenario has no routing channel.
	Routing *SensitivityRoutingEvidence
	// E3 answer binding (doc/develop/431 D-E3-1): frozen on AnswerSnapshot at
	// delivery time. Missing fields are recorded honestly as partial/unbound,
	// never filled from whichever configuration is current later.
	KnowledgeVersion       string
	RetrievalConfigVersion string
	KnowledgeBinding       map[string]interface{}
	// preparedRun lets orchestration start an AnswerRun before tool execution
	// so lookup tools can read facts scoped to the same request.
	preparedRun *model.AnswerRun
}

type AnswerDeliveryResult struct {
	Run              *model.AnswerRun
	Snapshot         *model.AnswerSnapshot
	Projection       *model.AuthorizationProjection
	AnswerRunID      string
	AnswerSnapshotID string
}

const (
	ExportScopeAnswer       = "answer"
	ExportScopeConversation = "conversation"
)

type ExportRequest struct {
	AnswerSnapshotID string
	Format           string
	Scope            string
	IdempotencyKey   string
	TraceID          string
}

type ExportDownload struct {
	Artifact *model.ExportArtifact
	Path     string
}

func validAnswerStatus(status string) bool {
	switch status {
	case model.AnswerStatusAnswered, model.AnswerStatusPartial, model.AnswerStatusNoAnswer,
		model.AnswerStatusInsufficientEvidence, model.AnswerStatusPermissionLimited,
		model.AnswerStatusToolFailed, model.AnswerStatusSystemFailed:
		return true
	default:
		return false
	}
}

func validCompletionReason(reason string) bool {
	switch reason {
	case model.CompletionReasonNormal, model.CompletionReasonUserCancelled,
		model.CompletionReasonTimeout, model.CompletionReasonToolFailed,
		model.CompletionReasonSystemFailed:
		return true
	default:
		return false
	}
}

func validAnswerLifecycle(lifecycle string) bool {
	switch lifecycle {
	case model.AnswerLifecycleCompleted, model.AnswerLifecycleCancelled, model.AnswerLifecycleFailed:
		return true
	default:
		return false
	}
}

func normalizedAnswerCitations(input []model.AnswerCitation) []model.AnswerCitation {
	result := make([]model.AnswerCitation, 0, len(input))
	for index, citation := range input {
		normalized := model.AnswerCitation{
			ID:                  strings.TrimSpace(citation.ID),
			Title:               strings.TrimSpace(citation.Title),
			DatasetID:           strings.TrimSpace(citation.DatasetID),
			DocumentID:          strings.TrimSpace(citation.DocumentID),
			DocumentVersion:     strings.TrimSpace(citation.DocumentVersion),
			ChunkID:             strings.TrimSpace(citation.ChunkID),
			CitedContentExcerpt: truncateKnowledgeText(citation.CitedContentExcerpt, 1024),
			CitationLocator:     strings.TrimSpace(citation.CitationLocator),
			CitationContentHash: strings.TrimSpace(citation.CitationContentHash),
		}
		if normalized.ID == "" {
			normalized.ID = fmt.Sprintf("citation-%d", index+1)
		}
		if normalized.CitationContentHash == "" && normalized.CitedContentExcerpt != "" {
			normalized.CitationContentHash = sha256Hex(normalized.CitedContentExcerpt)
		}
		result = append(result, normalized)
	}
	return result
}

func citationsFromProviderReferences(values []map[string]interface{}) []model.AnswerCitation {
	citations := make([]model.AnswerCitation, 0, len(values))
	for index, value := range values {
		if value == nil {
			continue
		}
		content, _ := value["content"].(string)
		if content == "" {
			content, _ = value["text"].(string)
		}
		title := stringFromAny(value["document_name"])
		if title == "" {
			title = stringFromAny(value["doc_name"])
		}
		if title == "" {
			title = stringFromAny(value["title"])
		}
		citation := model.AnswerCitation{
			ID:                  stringFromAny(value["id"]),
			Title:               title,
			DatasetID:           stringFromAny(value["dataset_id"]),
			DocumentID:          stringFromAny(value["document_id"]),
			DocumentVersion:     stringFromAny(value["document_version"]),
			ChunkID:             stringFromAny(value["chunk_id"]),
			CitedContentExcerpt: content,
			CitationLocator:     stringFromAny(value["location"]),
		}
		if citation.ID == "" {
			citation.ID = fmt.Sprintf("citation-%d", index+1)
		}
		if citation.DatasetID == "" {
			citation.DatasetID = stringFromAny(value["datasetId"])
		}
		citations = append(citations, citation)
	}
	return citations
}

func mustJSON(value interface{}) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func answerLifecycleFromStatus(status string) string {
	switch status {
	case model.AnswerStatusSystemFailed:
		return model.AnswerLifecycleFailed
	case model.AnswerStatusToolFailed:
		return model.AnswerLifecycleFailed
	default:
		return model.AnswerLifecycleCompleted
	}
}

func (s *Service) FinalizeAnswerDelivery(ctx context.Context, input AnswerDeliveryInput) (*AnswerDeliveryResult, error) {
	if input.TenantID == "" || input.SessionID == "" || input.AssistantID == "" || input.RequestID == "" {
		return nil, httperr.BadRequest(40120, "tenant, session, assistant and request are required")
	}
	if !validAnswerStatus(input.AnswerStatus) {
		return nil, httperr.BadRequest(40121, "invalid answer status")
	}
	if !validCompletionReason(input.CompletionReason) {
		return nil, httperr.BadRequest(40122, "invalid completion reason")
	}
	if input.LifecycleState == "" {
		input.LifecycleState = answerLifecycleFromStatus(input.AnswerStatus)
	}
	if !validAnswerLifecycle(input.LifecycleState) {
		return nil, httperr.BadRequest(40123, "invalid answer lifecycle")
	}
	if input.ReasonCode == "" {
		input.ReasonCode = input.CompletionReason
	}
	citations := normalizedAnswerCitations(input.Citations)
	now := time.Now().UTC()
	run := input.preparedRun
	if run == nil {
		run = &model.AnswerRun{
			TenantID: input.TenantID, ProjectID: input.ProjectID, SessionID: input.SessionID,
			AssistantID: input.AssistantID, AssistantReleaseID: input.AssistantReleaseID,
			QuestionRef: sha256Hex(strings.Join(strings.Fields(strings.ToLower(input.Question)), " ")),
			Model:       input.Model, TraceID: input.TraceID, RequestID: input.RequestID,
			LifecycleState: input.LifecycleState, AnswerStatus: input.AnswerStatus,
			CompletionReason: input.CompletionReason, CreatedAt: now, CompletedAt: &now,
		}
	}
	if run.TenantID != input.TenantID || run.SessionID != input.SessionID ||
		run.AssistantID != input.AssistantID || run.RequestID != input.RequestID {
		return nil, httperr.New(409, 40997, "prepared answer run does not match the delivery request")
	}
	if run.ID != "" {
	} else {
		if err := s.Store.CreateAnswerRun(ctx, run); err != nil {
			return nil, err
		}
	}
	run.LifecycleState = input.LifecycleState
	run.AnswerStatus = input.AnswerStatus
	run.CompletionReason = input.CompletionReason
	run.CompletedAt = &now
	if input.preparedRun != nil && input.ProjectID != "" {
		run.ProjectID = input.ProjectID
	}
	citationsJSON, artifactsJSON, executionJSON, limitationsJSON, actionsJSON, err := answerJSONFields(input, citations)
	if err != nil {
		return nil, err
	}
	canonicalPayload := map[string]interface{}{
		"answer_schema_version": model.AnswerSchemaVersion,
		"answer_status":         input.AnswerStatus,
		"completion_reason":     input.CompletionReason,
		"reason_code":           input.ReasonCode,
		"summary":               input.Summary,
		"content":               input.Content,
		"citations":             citations,
		"artifacts":             input.Artifacts,
		"execution":             input.Execution,
		"limitations":           input.Limitations,
		"actions":               input.Actions,
	}
	canonicalData, err := json.Marshal(canonicalPayload)
	if err != nil {
		return nil, err
	}
	assistantReleaseID := input.AssistantReleaseID
	if assistantReleaseID == "" {
		assistantReleaseID = run.AssistantReleaseID
	}
	bindingStatus, bindingJSON, err := answerSnapshotBinding(input.KnowledgeVersion, assistantReleaseID, input.RetrievalConfigVersion, input.KnowledgeBinding)
	if err != nil {
		return nil, err
	}
	snapshot := &model.AnswerSnapshot{
		TenantID: input.TenantID, ProjectID: input.ProjectID, AnswerRunID: run.ID,
		AnswerSchemaVersion: model.AnswerSchemaVersion, LifecycleState: input.LifecycleState,
		AnswerStatus: input.AnswerStatus, CompletionReason: input.CompletionReason,
		ReasonCode: input.ReasonCode, UserMessage: input.UserMessage,
		AdminReason: input.AdminReason, Summary: input.Summary, Content: input.Content,
		CitationsJSON: citationsJSON, ArtifactsJSON: artifactsJSON,
		ExecutionJSON: executionJSON, LimitationsJSON: limitationsJSON,
		ActionsJSON: actionsJSON, CanonicalHash: sha256Hex(string(canonicalData)),
		HashAlgorithm:    model.AnswerHashAlgorithm,
		KnowledgeVersion: input.KnowledgeVersion, AssistantReleaseID: assistantReleaseID,
		RetrievalConfigVersion: input.RetrievalConfigVersion,
		KnowledgeBindingJSON:   bindingJSON, BindingStatus: bindingStatus,
		CreatedAt: now, CompletedAt: &now,
	}
	if err := s.Store.CreateAnswerSnapshot(ctx, snapshot); err != nil {
		return nil, err
	}
	eventPayload, err := mustJSON(map[string]interface{}{
		"answer_status":      input.AnswerStatus,
		"completion_reason":  input.CompletionReason,
		"reason_code":        input.ReasonCode,
		"answer_snapshot_id": snapshot.ID,
		"canonical_hash":     snapshot.CanonicalHash,
	})
	if err != nil {
		return nil, err
	}
	event := &model.AnswerEvent{
		TenantID: input.TenantID, ProjectID: input.ProjectID, AnswerRunID: run.ID,
		EventID: "status-" + input.RequestID, EventSeq: 1, ResourceType: "answer",
		ResourceSeq: snapshot.ID, EventType: model.AnswerEventTypeStatus, Status: input.AnswerStatus,
		PayloadJSON: eventPayload, OccurredAt: now,
	}
	if err := s.Store.CreateAnswerEvent(ctx, event); err != nil {
		return nil, err
	}
	projection, err := s.createDefaultAuthorizationProjection(
		ctx, input.TenantID, input.ProjectID, snapshot.ID, input.PrincipalID, input.AssistantID, input.Channel, snapshot.CitationsJSON, input.Pushdown, input.Routing, input.AttributionSource,
	)
	if err != nil {
		return nil, err
	}
	if input.preparedRun != nil {
		if err := s.Store.UpdateAnswerRunTerminal(ctx, input.TenantID, run.ID,
			input.LifecycleState, input.AnswerStatus, input.CompletionReason,
		); err != nil {
			return nil, err
		}
	}
	return &AnswerDeliveryResult{
		Run: run, Snapshot: snapshot, Projection: projection,
		AnswerRunID: run.ID, AnswerSnapshotID: snapshot.ID,
	}, nil
}

func answerJSONFields(input AnswerDeliveryInput, citations []model.AnswerCitation) (citationsJSON, artifactsJSON, executionJSON, limitationsJSON, actionsJSON string, err error) {
	if citationsJSON, err = mustJSON(citations); err != nil {
		return
	}
	if artifactsJSON, err = mustJSON(input.Artifacts); err != nil {
		return
	}
	if executionJSON, err = mustJSON(input.Execution); err != nil {
		return
	}
	if limitationsJSON, err = mustJSON(input.Limitations); err != nil {
		return
	}
	if actionsJSON, err = mustJSON(input.Actions); err != nil {
		return
	}
	return
}

func normalizeAnswerChannel(channel string) string {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "api", "wecom", "web", "agent", "search", "chat":
		return strings.ToLower(strings.TrimSpace(channel))
	default:
		return "web"
	}
}

// citationRedactionReasons derives the minimal policy decision (doc/118 F-06):
// when any cited dataset carries a restricted/confidential sensitivity level,
// citations are redacted and the offending sensitivity levels are recorded as
// decision reasons. Unknown sensitivity levels fail closed (REDACTED). It
// returns the citation visibility and the redaction reasons.
func citationRedactionReasons(citationsJSON string, datasetSensitivity func(datasetID string) (string, error)) (string, []string) {
	var citations []model.AnswerCitation
	if err := json.Unmarshal([]byte(citationsJSON), &citations); err != nil || len(citations) == 0 {
		// Unparseable citation payloads fail closed as well.
		if err != nil {
			return model.AuthorizationVisibilityRedacted, []string{"sensitivity:citations_unparseable"}
		}
		return model.AuthorizationVisibilityVisible, nil
	}
	reasons := make([]string, 0, 2)
	seen := map[string]bool{}
	for _, citation := range citations {
		if citation.DatasetID == "" {
			continue
		}
		level, err := datasetSensitivity(citation.DatasetID)
		if err != nil {
			if !seen["sensitivity:lookup_failed"] {
				reasons = append(reasons, "sensitivity:lookup_failed")
				seen["sensitivity:lookup_failed"] = true
			}
			continue
		}
		// Consume the single canonical vocabulary through normalizeSensitivity:
		// public/internal stay visible; restricted and above — plus empty or
		// unknown values, which fail closed at top_secret — are redacted.
		normalized, sensitive := normalizeSensitivity(level)
		if !sensitive {
			continue
		}
		reason := "sensitivity:" + normalized
		if !seen[reason] {
			reasons = append(reasons, reason)
			seen[reason] = true
		}
	}
	if len(reasons) > 0 {
		return model.AuthorizationVisibilityRedacted, reasons
	}
	return model.AuthorizationVisibilityVisible, nil
}

// dataScopeProjectionPolicyInputs binds the authorization projection to the
// DataScope policy generation and the per-dataset decisions the projection
// depended on (C-13). The summary is part of the policy input hash, so an audit
// recomputation can distinguish "same visibility under a newer data-scope
// policy" from "same inputs". It uses previewDecision so hashing never adds a
// second immutable decision row for a request that was already evaluated.
func (s *Service) dataScopeProjectionPolicyInputs(
	ctx context.Context, tenantID, principalID, citationsJSON string, policyInput map[string]string,
) (*model.DataScopeState, []DataScopeSubjectRef, []string, error) {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil {
		return nil, nil, nil, err
	}
	if state == nil {
		policyInput["data_scope_policy_version"] = "inactive"
		policyInput["data_scope_policy_schema_version"] = ""
		policyInput["data_scope_decision_summary"] = "compatibility"
		return nil, nil, nil, nil
	}
	policyInput["data_scope_policy_version"] = strconv.FormatInt(state.PolicyVersion, 10)
	policyInput["data_scope_policy_schema_version"] = state.PolicySchemaVersion
	if strings.TrimSpace(citationsJSON) == "" {
		policyInput["data_scope_decision_summary"] = "no_citations"
		return state, nil, []string{}, nil
	}
	var citations []model.AnswerCitation
	if err := json.Unmarshal([]byte(citationsJSON), &citations); err != nil {
		policyInput["data_scope_decision_summary"] = "citations_unparseable"
		return state, nil, []string{}, nil
	}
	seen := map[string]bool{}
	datasetIDs := make([]string, 0, len(citations))
	for _, citation := range citations {
		datasetID := strings.TrimSpace(citation.DatasetID)
		if datasetID == "" || seen[datasetID] {
			continue
		}
		seen[datasetID] = true
		datasetIDs = append(datasetIDs, datasetID)
	}
	sort.Strings(datasetIDs)
	subjects, err := s.dataScopeSubjects(ctx, tenantID, principalID)
	if err != nil {
		return nil, nil, nil, err
	}
	parts := make([]string, 0, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
		if err != nil {
			parts = append(parts, datasetID+":lookup_error")
			continue
		}
		if link == nil {
			parts = append(parts, datasetID+":unregistered")
			continue
		}
		selectors := map[string]string{model.DataScopeSelectorDataset: link.ID}
		if link.ProjectID != "" {
			selectors[model.DataScopeSelectorProject] = link.ProjectID
		}
		decision, err := s.DataScope().previewDecision(ctx, DataScopeEvaluateRequest{
			TenantID: tenantID, ActorID: principalID, Subjects: subjects,
			ResourceType: model.DataScopeResourceDataset, ResourceID: link.ID,
			Selectors: selectors, RequestID: id.New(),
		})
		if err != nil {
			parts = append(parts, link.ID+":evaluate_error")
			continue
		}
		if decision.Allowed {
			parts = append(parts, link.ID+":allow")
			continue
		}
		parts = append(parts, link.ID+":deny:"+decision.ReasonCode)
	}
	policyInput["data_scope_decision_summary"] = strings.Join(parts, ",")
	return state, subjects, datasetIDs, nil
}

func (s *Service) createDefaultAuthorizationProjection(
	ctx context.Context, tenantID, projectID, snapshotID, principalID, assistantID, channel, citationsJSON string, pushdown *pushdownEvidence, routing *SensitivityRoutingEvidence, attributionSource string,
) (*model.AuthorizationProjection, error) {
	return s.buildAuthorizationProjection(ctx, tenantID, projectID, snapshotID, principalID, assistantID, channel, citationsJSON, pushdown, routing, attributionSource)
}

func (s *Service) buildAuthorizationProjection(
	ctx context.Context, tenantID, projectID, snapshotID, principalID, assistantID, channel, citationsJSON string, pushdown *pushdownEvidence, routing *SensitivityRoutingEvidence, attributionSource string,
) (*model.AuthorizationProjection, error) {
	now := time.Now().UTC()
	projection, err := s.computeAuthorizationProjection(ctx, tenantID, projectID, snapshotID, principalID, assistantID, channel, citationsJSON, pushdown, routing, attributionSource, now)
	if err != nil {
		return nil, err
	}
	if err := s.Store.CreateAuthorizationProjection(ctx, projection); err != nil {
		return nil, err
	}
	return projection, nil
}

// computeAuthorizationProjection builds an immutable projection value without
// persisting it. It seals the DS-29 time boundary and all participating policy
// facts into policy_input_hash; any unreadable or unknown fact refuses to seal.
func (s *Service) computeAuthorizationProjection(
	ctx context.Context, tenantID, projectID, snapshotID, principalID, assistantID, channel, citationsJSON string, pushdown *pushdownEvidence, routing *SensitivityRoutingEvidence, attributionSource string, now time.Time,
) (*model.AuthorizationProjection, error) {
	now = now.UTC()
	channel = normalizeAnswerChannel(channel)
	citationVisibility := model.AuthorizationVisibilityVisible
	redactionReasons := []string{}
	if citationsJSON != "" {
		visibility, reasons := citationRedactionReasons(citationsJSON, func(datasetID string) (string, error) {
			dataset, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return "internal", nil
				}
				return "", err
			}
			if dataset == nil {
				return "internal", nil
			}
			return dataset.Sensitivity, nil
		})
		citationVisibility = visibility
		redactionReasons = reasons
	}
	policyInput := map[string]string{
		"tenant_id": tenantID, "project_id": projectID,
		"principal_id": principalID, "channel": channel, "policy_version": model.AnswerPolicyVersion,
	}
	// Retrieval pushdown evidence enters the policy input hash so audit
	// recomputation covers the retrieval layer (doc/123 §7).
	pushdownPolicyInputHashInputs(policyInput, pushdown)
	routingPolicyInputHashInputs(policyInput, routing)
	state, subjects, datasetIDs, err := s.dataScopeProjectionPolicyInputs(ctx, tenantID, principalID, citationsJSON, policyInput)
	if err != nil {
		return nil, err
	}
	policyRevision := int64(0)
	if state != nil {
		policyRevision = state.PolicyVersion
	}
	validUntil, err := s.authorizationProjectionBoundary(ctx, tenantID, principalID, assistantID, datasetIDs, state, subjects, now, policyInput)
	if err != nil {
		return nil, err
	}
	policyData, err := json.Marshal(policyInput)
	if err != nil {
		return nil, err
	}
	decision := map[string]interface{}{
		"answer": model.AuthorizationVisibilityVisible, "content": model.AuthorizationVisibilityVisible,
		"citation": citationVisibility, "artifact": model.AuthorizationVisibilityVisible,
		"execution": model.AuthorizationVisibilityVisible, "metadata": model.AuthorizationVisibilityVisible,
		"actions": model.AuthorizationVisibilityVisible,
	}
	decisionData, err := json.Marshal(decision)
	if err != nil {
		return nil, err
	}
	redactionData, err := json.Marshal(redactionReasons)
	if err != nil {
		return nil, err
	}
	return &model.AuthorizationProjection{
		TenantID: tenantID, ProjectID: projectID, AnswerSnapshotID: snapshotID,
		PrincipalID: principalID, AttributionSource: model.NormalizeAttributionSource(attributionSource),
		Channel: channel, PolicyVersion: model.AnswerPolicyVersion,
		PolicyRevision: policyRevision, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
		PolicyEvaluatedAt: now, PolicyValidUntil: &validUntil,
		PolicyInputHash:  sha256Hex(string(policyData)),
		DecisionHash:     sha256Hex(string(decisionData)),
		AnswerVisibility: model.AuthorizationVisibilityVisible, ContentVisibility: model.AuthorizationVisibilityVisible,
		CitationVisibility: citationVisibility, ArtifactVisibility: model.AuthorizationVisibilityVisible,
		ExecutionVisibility: model.AuthorizationVisibilityVisible, MetadataVisibility: model.AuthorizationVisibilityVisible,
		ActionsVisibility:      model.AuthorizationVisibilityVisible,
		RedactionReasonsJSON:   string(redactionData),
		RetrievalPushdownJSON:  pushdownEvidenceJSON(pushdown),
		SensitivityRoutingJSON: routingEvidenceJSON(routing),
		CreatedAt:              now,
	}, nil
}

func (s *Service) GetAnswerSnapshot(ctx context.Context, actorID, tenantID, snapshotID, channel string) (*model.AnswerSnapshot, *model.AuthorizationProjection, error) {
	if err := s.AuthorizeObject(ctx, actorID, "read", "chat", tenantID, ""); err != nil {
		return nil, nil, err
	}
	snapshot, err := s.Store.GetAnswerSnapshot(ctx, tenantID, snapshotID)
	if err != nil {
		return nil, nil, err
	}
	if err := ensureAnswerSchemaSupported(snapshot.AnswerSchemaVersion); err != nil {
		return nil, nil, err
	}
	if err := s.enforceAnswerSnapshotDataScope(ctx, actorID, tenantID, snapshot); err != nil {
		return nil, nil, err
	}
	projection, err := s.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, channel)
	if err != nil {
		return nil, nil, err
	}
	return snapshot, projection, nil
}

func (s *Service) GetAnswerSnapshotByRequest(ctx context.Context, actorID, tenantID, requestID, channel string) (*model.AnswerSnapshot, *model.AuthorizationProjection, error) {
	if err := s.AuthorizeObject(ctx, actorID, "read", "chat", tenantID, ""); err != nil {
		return nil, nil, err
	}
	snapshot, err := s.Store.GetAnswerSnapshotByRequest(ctx, tenantID, requestID)
	if err != nil {
		return nil, nil, err
	}
	if err := ensureAnswerSchemaSupported(snapshot.AnswerSchemaVersion); err != nil {
		return nil, nil, err
	}
	if err := s.enforceAnswerSnapshotDataScope(ctx, actorID, tenantID, snapshot); err != nil {
		return nil, nil, err
	}
	projection, err := s.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, channel)
	if err != nil {
		return nil, nil, err
	}
	return snapshot, projection, nil
}

func ensureAnswerSchemaSupported(version string) error {
	if version == model.AnswerSchemaVersion {
		return nil
	}
	return httperr.New(400, 40134, "unsupported answer schema version")
}

func (s *Service) ensureAuthorizationProjection(
	ctx context.Context, actorID, tenantID, snapshotID, principalID, channel string,
) (*model.AuthorizationProjection, error) {
	return s.ensureAuthorizationProjectionWithSource(ctx, actorID, tenantID, snapshotID, principalID, channel, "", nil, nil)
}

// ensureAuthorizationProjectionWithSource re-evaluates an authorization
// projection and appends a replacement when the persisted row is stale,
// expired, missing its boundary, or an old authorization.v1 row. An explicit
// attributionSource preserves the recorded identity class on a re-verification
// read; an empty value derives reader attribution the ordinary way.
func (s *Service) ensureAuthorizationProjectionWithSource(
	ctx context.Context, actorID, tenantID, snapshotID, principalID, channel, attributionSource string,
	pushdown *pushdownEvidence, routing *SensitivityRoutingEvidence,
) (*model.AuthorizationProjection, error) {
	snapshot, err := s.Store.GetAnswerSnapshot(ctx, tenantID, snapshotID)
	if err != nil {
		return nil, err
	}
	assistantID := ""
	if snapshot.AnswerRunID != "" {
		run, runErr := s.Store.GetAnswerRun(ctx, tenantID, snapshot.AnswerRunID)
		if runErr != nil {
			// An unreadable run means the assistant relation bound to the
			// snapshot cannot be verified; fail closed instead of dropping that
			// DS-29 boundary.
			return nil, runErr
		}
		if run != nil {
			assistantID = run.AssistantID
		}
	}
	now := time.Now().UTC()
	// A read paths projection belongs to the reader (the actor); a blank
	// principal cannot prove that and fails closed to owner_legacy (DS-21).
	projectionSource := strings.TrimSpace(attributionSource)
	if projectionSource == "" {
		projectionSource = model.AttributionSourceActor
		if strings.TrimSpace(principalID) == "" {
			projectionSource = model.AttributionSourceOwnerLegacy
		}
	}
	fresh, err := s.computeAuthorizationProjection(
		ctx, tenantID, s.effectiveSnapshotProjectID(ctx, tenantID, snapshot), snapshotID, principalID, assistantID, channel, snapshot.CitationsJSON, pushdown, routing, projectionSource, now,
	)
	if err != nil {
		return nil, err
	}
	existing, err := s.Store.GetAuthorizationProjection(ctx, tenantID, snapshotID, principalID, normalizeAnswerChannel(channel))
	if err == nil && authorizationProjectionReusable(existing, fresh, now) {
		return existing, nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	// Authorization projections are immutable: a stale, expired, missing
	// boundary or old authorization.v1 row is never overwritten. Append the
	// recomputed projection and let the newest row by (created_at, id) win.
	if err := s.Store.CreateAuthorizationProjection(ctx, fresh); err != nil {
		return nil, err
	}
	return fresh, nil
}

// reverifyRecordedAuthorizationProjection re-verifies the newest recorded
// authorization projection before a non-delivery read (audit export, feedback
// localization) exposes it as evidence (C-13/DS-29). An authorization.v1 row,
// a missing time boundary, or a summary that no longer matches the current
// policy input is never returned: the projection is recomputed under the
// recorded principal, channel and attribution source and appended as an
// immutable replacement. The legacy row stays as history while the caller
// receives a trusted authorization.v2 projection.
func (s *Service) reverifyRecordedAuthorizationProjection(
	ctx context.Context, actorID, tenantID string, snapshot *model.AnswerSnapshot,
) (*model.AuthorizationProjection, error) {
	if snapshot == nil || snapshot.ID == "" {
		return nil, nil
	}
	recorded, err := s.Store.GetAuthorizationProjectionAny(ctx, tenantID, snapshot.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if recorded == nil || recorded.ID == "" {
		return nil, nil
	}
	principalID := strings.TrimSpace(recorded.PrincipalID)
	if principalID == "" {
		principalID = strings.TrimSpace(actorID)
	}
	channel := normalizeAnswerChannel(recorded.Channel)
	if channel == "" {
		channel = "web"
	}
	pushdown, routing, evidenceErr := recordedAuthorizationProjectionEvidence(recorded)
	if evidenceErr != nil {
		return nil, evidenceErr
	}
	return s.ensureAuthorizationProjectionWithSource(ctx, actorID, tenantID, snapshot.ID, principalID, channel,
		model.NormalizeAttributionSource(recorded.AttributionSource), pushdown, routing)
}

// recordedAuthorizationProjectionEvidence decodes the recorded retrieval and
// routing evidence so a summary re-verification recomputes the exact policy
// input the delivery-time projection hashed. Malformed recorded evidence is
// refused (403/41314) instead of being silently normalised away.
func recordedAuthorizationProjectionEvidence(recorded *model.AuthorizationProjection) (*pushdownEvidence, *SensitivityRoutingEvidence, error) {
	var pushdown *pushdownEvidence
	if raw := strings.TrimSpace(recorded.RetrievalPushdownJSON); raw != "" && raw != "null" {
		var parsed pushdownEvidence
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			return nil, nil, projectionBoundaryError("authorization projection retrieval evidence is malformed")
		}
		pushdown = &parsed
	}
	var routing *SensitivityRoutingEvidence
	if raw := strings.TrimSpace(recorded.SensitivityRoutingJSON); raw != "" && raw != "null" {
		var parsed SensitivityRoutingEvidence
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			return nil, nil, projectionBoundaryError("authorization projection sensitivity routing evidence is malformed")
		}
		routing = &parsed
	}
	return pushdown, routing, nil
}

func (s *Service) recordAnswerDelivery(ctx context.Context, tenantID, principalID, appType, assistantID, sessionID, requestID, question, answer string, citations []model.AnswerCitation) {
	s.recordAnswerDeliveryWithPushdown(ctx, tenantID, principalID, appType, assistantID, sessionID, requestID, question, answer, citations, nil, nil, model.AttributionSourceActor)
}

// deliveryProjectID derives the project binding of a chat/search answer from
// its cited datasets. A single unambiguous project is recorded; mixed or
// unresolvable citations keep the snapshot project empty rather than guessing
// (C-20).
func (s *Service) deliveryProjectID(ctx context.Context, tenantID string, citations []model.AnswerCitation) string {
	projectID := ""
	for _, citation := range citations {
		if strings.TrimSpace(citation.DatasetID) == "" {
			continue
		}
		link, err := s.resolveDataScopeDatasetLink(ctx, tenantID, citation.DatasetID)
		if err != nil || link == nil || strings.TrimSpace(link.ProjectID) == "" {
			continue
		}
		if projectID == "" {
			projectID = link.ProjectID
			continue
		}
		if projectID != link.ProjectID {
			return ""
		}
	}
	return projectID
}

// effectiveSnapshotProjectID resolves the project attribution of an immutable
// answer snapshot at read/export/audit replay time. Stored snapshots cannot be
// backfilled in place, so a legacy empty ProjectID is derived from the cited
// datasets without guessing when citations span projects (C-20).
func (s *Service) effectiveSnapshotProjectID(ctx context.Context, tenantID string, snapshot *model.AnswerSnapshot) string {
	if snapshot == nil {
		return ""
	}
	if projectID := strings.TrimSpace(snapshot.ProjectID); projectID != "" {
		return projectID
	}
	if strings.TrimSpace(snapshot.CitationsJSON) == "" {
		return ""
	}
	var citations []model.AnswerCitation
	if err := json.Unmarshal([]byte(snapshot.CitationsJSON), &citations); err != nil {
		return ""
	}
	return s.deliveryProjectID(ctx, tenantID, citations)
}

// effectiveExportJobProjectID resolves the project attribution of an export job
// created before the write path stored it, without rewriting the historical
// job row. Conversation jobs have a synthetic snapshot id, so the captured
// export snapshot payload is the fallback source.
func (s *Service) effectiveExportJobProjectID(ctx context.Context, tenantID string, job *model.ExportJob) string {
	if job == nil {
		return ""
	}
	if projectID := strings.TrimSpace(job.ProjectID); projectID != "" {
		return projectID
	}
	if snapshot, err := s.Store.GetAnswerSnapshot(ctx, tenantID, job.AnswerSnapshotID); err == nil && snapshot != nil {
		return s.effectiveSnapshotProjectID(ctx, tenantID, snapshot)
	}
	exportSnapshot, err := s.Store.GetExportSnapshot(ctx, tenantID, job.ExportSnapshotID)
	if err != nil || exportSnapshot == nil {
		return ""
	}
	var payload struct {
		AnswerSnapshots []model.AnswerSnapshot `json:"answer_snapshots"`
		AnswerSnapshot  *model.AnswerSnapshot  `json:"answer_snapshot"`
	}
	if err := json.Unmarshal([]byte(exportSnapshot.PayloadJSON), &payload); err != nil {
		return ""
	}
	for index := range payload.AnswerSnapshots {
		if projectID := s.effectiveSnapshotProjectID(ctx, tenantID, &payload.AnswerSnapshots[index]); projectID != "" {
			return projectID
		}
	}
	if payload.AnswerSnapshot != nil {
		return s.effectiveSnapshotProjectID(ctx, tenantID, payload.AnswerSnapshot)
	}
	return ""
}

// recordAnswerDeliveryWithPushdown records answer delivery with the
// retrieval-layer pushdown evidence for the projection (doc/123 §8.4) and the
// grading-routing evidence beside it (doc/develop/419 row 11).
func (s *Service) recordAnswerDeliveryWithPushdown(ctx context.Context, tenantID, principalID, appType, assistantID, sessionID, requestID, question, answer string, citations []model.AnswerCitation, pushdown *pushdownEvidence, routing *SensitivityRoutingEvidence, attributionSource ...string) {
	answer = visibleRAGFlowAnswer(answer)
	if answer == "" {
		return
	}
	if sessionID == "" {
		sessionID = "request-" + requestID
	}
	status := model.AnswerStatusAnswered
	if len(citations) == 0 {
		status = model.AnswerStatusInsufficientEvidence
	}
	input := AnswerDeliveryInput{
		TenantID: tenantID, ProjectID: s.deliveryProjectID(ctx, tenantID, citations), SessionID: sessionID,
		AssistantID: assistantID, PrincipalID: principalID,
		AttributionSource: resolveAttributionSource(attributionSource), Question: question,
		Model: appType + "-" + assistantID, RequestID: requestID,
		AnswerStatus: status, CompletionReason: model.CompletionReasonNormal,
		ReasonCode: "ANSWER_DELIVERED", UserMessage: question, Summary: truncateKnowledgeText(answer, 256),
		Content: answer, Citations: citations,
		Limitations: []string{}, Actions: []map[string]interface{}{},
	}
	if status == model.AnswerStatusInsufficientEvidence {
		input.ReasonCode = "NO_CITATION_EVIDENCE"
		input.AdminReason = "RAGFlow returned content without citation references"
	}
	input.Pushdown = pushdown
	input.Routing = routing
	if _, err := s.FinalizeAnswerDelivery(ctx, input); err != nil {
		s.answerDeliveryFailed(requestID, err)
	}
}

func (s *Service) recordFailedAnswerDelivery(ctx context.Context, tenantID, principalID, appType, assistantID, sessionID, requestID, question, answer, reason string, attributionSource ...string) {
	answer = visibleRAGFlowAnswer(answer)
	if sessionID == "" {
		sessionID = "request-" + requestID
	}
	status := model.AnswerStatusSystemFailed
	completionReason := model.CompletionReasonSystemFailed
	reasonCode := "PROVIDER_FAILED"
	if ctx.Err() != nil {
		status = model.AnswerStatusPartial
		completionReason = model.CompletionReasonUserCancelled
		reasonCode = "USER_REQUEST_STOPPED"
	}
	_, err := s.FinalizeAnswerDelivery(ctx, AnswerDeliveryInput{
		TenantID: tenantID, SessionID: sessionID, AssistantID: assistantID,
		PrincipalID: principalID, AttributionSource: resolveAttributionSource(attributionSource),
		Question: question, Model: appType + "-" + assistantID,
		RequestID: requestID, AnswerStatus: status,
		CompletionReason: completionReason,
		ReasonCode:       reasonCode, AdminReason: reason, UserMessage: question, Content: answer,
		Limitations: []string{}, Actions: []map[string]interface{}{},
	})
	if err != nil {
		s.answerDeliveryFailed(requestID, err)
	}
}

func (s *Service) answerDeliveryFailed(requestID string, err error) {
	logger.Warn("answer delivery snapshot write failed", "request_id", requestID, "error", err)
}

// answerSnapshotBinding classifies a snapshot's provenance by presence of the
// three binding dimensions. Storing the classification (and JSON evidence) on
// the snapshot makes later reports unable to mistake an old answer for one
// produced under today's assistant/config.
func answerSnapshotBinding(knowledgeVersion, assistantReleaseID, retrievalConfigVersion string, extra map[string]interface{}) (string, string, error) {
	present := 0
	for _, value := range []string{knowledgeVersion, assistantReleaseID, retrievalConfigVersion} {
		if strings.TrimSpace(value) != "" {
			present++
		}
	}
	status := model.BindingStatusUnbound
	if present == 3 {
		status = model.BindingStatusBound
	} else if present > 0 {
		status = model.BindingStatusPartial
	}
	if len(extra) == 0 && present == 0 {
		return status, "", nil
	}
	payload := map[string]interface{}{
		"knowledge_version":        knowledgeVersion,
		"assistant_release_id":     assistantReleaseID,
		"retrieval_config_version": retrievalConfigVersion,
		"status":                   status,
	}
	for key, value := range extra {
		if _, reserved := payload[key]; !reserved {
			payload[key] = value
		}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	return status, string(encoded), nil
}
