package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// KnowledgeOpsAppTypeRetrievalTest marks knowledge-ops events produced by the
// interactive dataset retrieval test panel (221 §5.4 C2). It is distinct from
// chat | search | agent so panel debugging stays auditable without polluting
// app traffic statistics.
const KnowledgeOpsAppTypeRetrievalTest = "retrieval_test"

const (
	datasetRetrievalTestDefaultPageSize  = 5
	datasetRetrievalTestMaxPageSize      = 30
	datasetRetrievalTestDefaultThreshold = 0.2
	datasetRetrievalTestDefaultWeight    = 0.3
)

// DatasetRetrievalTestInput carries the interactive retrieval test form.
// Threshold/weight are optional pointers so an explicit 0 (vector-only or
// recall-max tuning) survives instead of collapsing into the defaults.
type DatasetRetrievalTestInput struct {
	Question               string   `json:"question"`
	PageSize               int      `json:"page_size"`
	SimilarityThreshold    *float64 `json:"similarity_threshold"`
	VectorSimilarityWeight *float64 `json:"vector_similarity_weight"`
	Keyword                bool     `json:"keyword"`
	RerankID               string   `json:"rerank_id"`
	DocumentIDs            []string `json:"document_ids"`
}

// DatasetRetrievalTestResult echoes the executed parameters together with the
// upstream chunks so the panel can display exactly what ran.
type DatasetRetrievalTestResult struct {
	Question               string                   `json:"question"`
	PageSize               int                      `json:"page_size"`
	SimilarityThreshold    float64                  `json:"similarity_threshold"`
	VectorSimilarityWeight float64                  `json:"vector_similarity_weight"`
	Keyword                bool                     `json:"keyword"`
	RerankID               string                   `json:"rerank_id"`
	Total                  int64                    `json:"total"`
	Chunks                 []map[string]interface{} `json:"chunks"`
	DurationMs             int64                    `json:"duration_ms"`
	// ActiveVersion says whether superseded revisions were removed before the panel
	// displayed the page, and how many rows that cost. Omitted on the history path.
	ActiveVersion *KnowledgeActiveFilter `json:"active_version,omitempty"`
	// EvidenceChain describes whether every chunk returned to the panel could be
	// attributed to a document-level source ACL (DS-24/DS-30). It is independent
	// from retrieval's fail-open degraded path and never defaults to complete.
	EvidenceChain *NativeRetrievalEvidence `json:"evidence_chain,omitempty"`
}

// NativeRetrievalEvidence is the document/chunk-level attribution proof for one
// native retrieval page.
type NativeRetrievalEvidence struct {
	Completeness string `json:"completeness"`
	// Degraded is true when the page carries any ACL degradation evidence:
	// unreadable ACL scope, unattributable chunks, or chunks dropped by the
	// document-level source ACL filter. The page keeps its existing fail-open
	// delivery semantics, but the degradation is explicit and never reported
	// as clean evidence (DS-25).
	Degraded    bool                          `json:"degraded"`
	ACLVerified bool                          `json:"acl_verified"`
	ACLDropped  int                           `json:"acl_dropped"`
	Sources     []DataScopeTurnEvidenceSource `json:"sources"`
}

// TestDatasetRetrieval runs a one-shot interactive retrieval against a single
// dataset (RAGFlow /retrieval proxy) and records every execution as a
// knowledge-ops event so panel debugging stays inside the governance loop.
// Read-path: no approval flow; cross-tenant reads ride the resolved
// TenantScope like every other scoped read.
func (s *Service) TestDatasetRetrieval(
	ctx context.Context, actorID string, scope TenantScope, datasetID string, input DatasetRetrievalTestInput,
) (*DatasetRetrievalTestResult, error) {
	question := strings.TrimSpace(input.Question)
	if question == "" {
		return nil, httperr.BadRequest(40120, "question is required")
	}
	pageSize := input.PageSize
	if pageSize <= 0 {
		pageSize = datasetRetrievalTestDefaultPageSize
	}
	if pageSize > datasetRetrievalTestMaxPageSize {
		return nil, httperr.BadRequest(40120, "page_size must not exceed 30")
	}
	threshold := datasetRetrievalTestDefaultThreshold
	if input.SimilarityThreshold != nil {
		threshold = *input.SimilarityThreshold
	}
	if threshold < 0 || threshold > 1 {
		return nil, httperr.BadRequest(40120, "similarity_threshold must be between 0 and 1")
	}
	weight := datasetRetrievalTestDefaultWeight
	if input.VectorSimilarityWeight != nil {
		weight = *input.VectorSimilarityWeight
	}
	if weight < 0 || weight > 1 {
		return nil, httperr.BadRequest(40120, "vector_similarity_weight must be between 0 and 1")
	}
	rerankID := strings.TrimSpace(input.RerankID)
	documentIDs := make([]string, 0, len(input.DocumentIDs))
	for _, documentID := range input.DocumentIDs {
		documentID = strings.TrimSpace(documentID)
		if documentID == "" {
			return nil, httperr.BadRequest(40120, "document_ids must not contain an empty id")
		}
		documentIDs = append(documentIDs, documentID)
	}

	found, err := s.Store.GetDatasetLinkForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), datasetID)
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, httperr.NotFound("dataset not found")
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
		Question:     truncateKnowledgeText(question, 2048),
		QuestionHash: normalizeKnowledgeQuestion(question),
	}
	// Native retrieval can prove per-chunk sources, but only after the evidence
	// builder runs; until then the set stays unknown (never complete).
	applyKnowledgeEventDatasetAttribution(event, []string{found.ID}, []string{found.ID}, nil, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
	// doc/306 P1a: the retrieval-test panel answers out of the same default context as
	// the product, so it has to show the same page. A panel that quietly included
	// superseded revisions would let an operator "prove" a regression that a real query
	// cannot reproduce. A governance read failure fails open and says so in the payload.
	activeScope, scopeErr := s.loadKnowledgeActiveVersionScope(ctx, found.TenantID, found.ID, actorID)
	if scopeErr != nil {
		activeScope = nil
	}
	buildRequest := func(size int) ragflow.RetrievalTestingRequest {
		return ragflow.RetrievalTestingRequest{
			DatasetIDs:             []string{found.RAGFlowDatasetID},
			Question:               question,
			DocumentIDs:            documentIDs,
			Page:                   1,
			PageSize:               size,
			SimilarityThreshold:    &threshold,
			VectorSimilarityWeight: &weight,
			Keyword:                input.Keyword,
			RerankID:               rerankID,
		}
	}
	startedAt := time.Now()
	result, activeFilter, retrievalErr := s.retrieveTestingWithActiveVersions(ctx, activeScope, pageSize, buildRequest)
	event.DurationMs = time.Since(startedAt).Milliseconds()
	if scopeErr != nil {
		activeFilter.Degraded = true
	}
	if retrievalErr != nil {
		event.Status = "failed"
		s.recordKnowledgeEvent(ctx, event)
		return nil, retrievalErr
	}
	if result == nil {
		result = &ragflow.RetrievalTestingResult{}
	}
	if result.Chunks == nil {
		result.Chunks = []map[string]interface{}{}
	}
	event.Status = "completed"
	event.CitationsCount = len(result.Chunks)
	if len(result.Chunks) > 0 {
		if content, ok := result.Chunks[0]["content"].(string); ok {
			event.AnswerExcerpt = truncateKnowledgeText(content, 1024)
		}
	}
	evidence := s.buildNativeRetrievalEvidence(ctx, found.TenantID, actorID, found.ID, found.RAGFlowDatasetID, result.Chunks)
	if activeFilter != nil && activeFilter.ACLDropped > 0 {
		// retrieveWithActiveVersions removes denied chunks before the panel sees
		// them, so the post-filter chunk list no longer carries that degradation.
		// Fold the active filter's ACL drop count into the evidence chain: a page
		// shortened by the document-level ACL filter is partial/degraded, never
		// reported as complete.
		evidence.ACLDropped += activeFilter.ACLDropped
		evidence.Completeness = TurnEvidencePartial
		evidence.Degraded = true
	}
	retrievedDatasetIDs := []string(nil)
	if len(evidence.Sources) > 0 {
		retrievedDatasetIDs = []string{found.ID}
	}
	applyKnowledgeEventDatasetAttribution(event, []string{found.ID}, []string{found.ID}, retrievedDatasetIDs, nil, evidence.Completeness, model.AttributionCompletenessComplete)
	s.recordKnowledgeEvent(ctx, event)
	return &DatasetRetrievalTestResult{
		Question: question, PageSize: pageSize,
		SimilarityThreshold: threshold, VectorSimilarityWeight: weight,
		Keyword: input.Keyword, RerankID: rerankID,
		Total: result.Total, Chunks: result.Chunks, DurationMs: event.DurationMs,
		ActiveVersion: activeFilter,
		EvidenceChain: evidence,
	}, nil
}

// GetDatasetGraphForScope returns the read-only knowledge graph for one
// dataset (C6). The graph itself is produced by the engine's compilation
// pipeline; this panel only renders it, so no knowledge-ops event is recorded.
func (s *Service) GetDatasetGraphForScope(ctx context.Context, scope TenantScope, actorID, datasetID string) (*ragflow.DatasetKnowledgeGraph, error) {
	dataset, err := s.GetDatasetForScope(ctx, scope, actorID, datasetID)
	if err != nil {
		return nil, err
	}
	graph, err := s.RAGFlow.GetDatasetGraph(ctx, dataset.RAGFlowDatasetID)
	if err != nil {
		var re *ragflow.Error
		if errors.As(err, &re) && re.HTTPStatus == http.StatusNotFound {
			return &ragflow.DatasetKnowledgeGraph{Nodes: []ragflow.DatasetKnowledgeGraphNode{}, Edges: []ragflow.DatasetKnowledgeGraphEdge{}}, nil
		}
		return nil, httperr.New(502, 50295, "ragflow get dataset graph failed")
	}
	if graph.Nodes == nil {
		graph.Nodes = []ragflow.DatasetKnowledgeGraphNode{}
	}
	if graph.Edges == nil {
		graph.Edges = []ragflow.DatasetKnowledgeGraphEdge{}
	}
	return graph, nil
}

// buildNativeRetrievalEvidence maps each returned chunk back to a document and
// checks it against document-level source ACLs. Any unreadable ACL or missing
// attribution yields partial/unknown, never complete: the retrieval response may
// still use its existing fail-open degraded semantics, but a session continuation
// cannot rely on an unprovable source chain.
func (s *Service) buildNativeRetrievalEvidence(ctx context.Context, tenantID, actorID, linkID, engineDatasetID string, chunks []map[string]interface{}) *NativeRetrievalEvidence {
	out := &NativeRetrievalEvidence{Completeness: TurnEvidenceUnknown, Degraded: true, Sources: []DataScopeTurnEvidenceSource{}}
	scope, err := s.loadKnowledgeACLScope(ctx, tenantID, []string{linkID}, actorID)
	if err != nil || scope == nil {
		return out
	}
	out.ACLVerified = true
	missing := false
	for _, chunk := range chunks {
		if chunk == nil {
			continue
		}
		documentID := strings.TrimSpace(valueString(chunk["document_id"]))
		chunkID := strings.TrimSpace(valueString(chunk["chunk_id"]))
		if chunkID == "" {
			chunkID = strings.TrimSpace(valueString(chunk["id"]))
		}
		if documentID == "" || chunkID == "" {
			missing = true
			continue
		}
		if decision := scope.allows(documentID); !decision.Allow {
			out.ACLDropped++
			continue
		}
		out.Sources = append(out.Sources, DataScopeTurnEvidenceSource{
			Kind: TurnEvidenceSourceRetrieval, DatasetID: engineDatasetID,
			DocumentID: documentID, ChunkID: chunkID,
		})
	}
	if missing || out.ACLDropped > 0 {
		out.Completeness = TurnEvidencePartial
		out.Degraded = true
		return out
	}
	out.Completeness = TurnEvidenceComplete
	out.Degraded = false
	return out
}
