package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// KnowledgeOpsScopeAll permits explicitly authorized governance readers to
// inspect tenant metrics.
func (s *Service) KnowledgeOpsScopeAll(ctx context.Context, actorID string) bool {
	return s.Authorize(ctx, actorID, "governance.read", "tenant") == nil
}

// KnowledgeOpsSummary returns the aggregate knowledge quality KPIs.
func (s *Service) KnowledgeOpsSummary(
	ctx context.Context, tenantID string, scopeAll bool,
	dateFrom, dateTo, datasetID string, actorIDs ...string,
) (*model.KnowledgeOpsSummary, error) {
	actorID := knowledgeOpsActorID(actorIDs)
	datasetID, err := s.normalizeKnowledgeOpsDatasetFilter(ctx, tenantID, actorID, scopeAll, datasetID)
	if err != nil {
		return nil, err
	}
	scope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, err
	}
	summary, err := s.Store.KnowledgeOpsSummary(ctx, tenantID, scopeAll, dateFrom, dateTo, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	rows, err := s.Store.SummarizeCostAttribution(ctx, tenantID, scopeAll, dateFrom, dateTo, datasetID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	for index := range rows {
		used := rows[index].TokensIn + rows[index].TokensOut
		rows[index].UsedTokens = used
		switch {
		case rows[index].DatasetID != "":
			dataset, datasetErr := s.Store.GetDatasetLink(ctx, tenantID, rows[index].DatasetID)
			if datasetErr != nil {
				return nil, datasetErr
			}
			if dataset != nil {
				rows[index].BudgetTokenLimit = dataset.CompilationTokenBudget
			}
		case rows[index].ProfileID == "" && rows[index].RunID == "":
			tenant, tenantErr := s.Store.GetTenant(ctx, rows[index].TenantID)
			if tenantErr != nil {
				return nil, tenantErr
			}
			if tenant != nil {
				rows[index].BudgetTokenLimit = tenant.CompilationTokenBudget
			}
		}
		switch {
		case rows[index].BudgetTokenLimit <= 0:
			rows[index].Status = "unlimited"
		case used > rows[index].BudgetTokenLimit:
			rows[index].Status = "exceeded"
		case used*5 >= rows[index].BudgetTokenLimit*4:
			rows[index].Status = "warning"
		default:
			rows[index].Status = "ok"
		}
	}
	summary.CostAttribution = rows
	// P2 operations levers: echo the operator-tunable thresholds verbatim (so
	// the board renders its own bar) and flag when the observed value crosses
	// the bar. A 0 threshold disables its flag (defaults annotated in
	// config.Defaults). Only completed turns with measurable similarity count
	// toward the similarity floor.
	s.knowledgeOpsMu.RLock()
	cfg := s.knowledgeOpsConfig
	s.knowledgeOpsMu.RUnlock()
	summary.AbstainRateWarn = cfg.AbstainRateWarn
	summary.CitationRateBaseline = cfg.CitationRateBaseline
	summary.TopSimilarityFloor = cfg.TopSimilarityFloor
	summary.AbstainAboveWarn = cfg.AbstainRateWarn > 0 && summary.NoAnswerRate > cfg.AbstainRateWarn
	summary.CitationBelowBaseline = cfg.CitationRateBaseline > 0 && summary.TotalTurns > 0 && summary.CitationRate < cfg.CitationRateBaseline
	summary.AvgTopSimBelowFloor = cfg.TopSimilarityFloor > 0 && summary.Completed > 0 && summary.AvgTopSimilarity > 0 && summary.AvgTopSimilarity < cfg.TopSimilarityFloor
	if scopeAll {
		s.auditKnowledgeOpsContentRead(ctx, tenantID, actorID, "knowledge_ops.summary.read", "", map[string]interface{}{
			"scope_all": scopeAll, "x_dataset_id": datasetID, "date_from": dateFrom, "date_to": dateTo,
		})
	}
	return summary, nil
}

// TopKnowledgeQueries returns the most frequently asked normalized questions.
func (s *Service) TopKnowledgeQueries(ctx context.Context, tenantID string, scopeAll bool, dateFrom, dateTo string, limit int, actorIDs ...string) ([]model.KnowledgeOpsQueryRow, error) {
	actorID := knowledgeOpsActorID(actorIDs)
	scope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, err
	}
	rows, err := s.Store.TopKnowledgeQueries(ctx, tenantID, scopeAll, dateFrom, dateTo, limit, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	if actorID != "" {
		if s.KnowledgeOpsContentAccess(ctx, actorID) {
			s.auditKnowledgeOpsContentRead(ctx, tenantID, actorID, "knowledge_ops.top_queries.read", "", map[string]interface{}{
				"limit": limit, "date_from": dateFrom, "date_to": dateTo, "scope_all": scopeAll,
			})
		} else {
			for index := range rows {
				redactKnowledgeOpsQueryRow(&rows[index])
			}
		}
	}
	return rows, nil
}

// ListKnowledgeOpsEvents returns a page of badcase candidates and outcomes.
func (s *Service) ListKnowledgeOpsEvents(ctx context.Context, tenantID string, scopeAll bool, page, pageSize int, filter repository.KnowledgeOpsFilter, actorIDs ...string) ([]model.KnowledgeOpsEvent, int64, error) {
	// Validated here rather than in the handler so every caller is covered: an
	// unknown reason would otherwise match no rows and answer an empty page, which
	// a reader cannot tell apart from "the filter is right and nothing matched".
	if filter.AbstainReason != "" && !IsAnswerabilityReason(filter.AbstainReason) {
		return nil, 0, httperr.BadRequest(40096, "abstain_reason must be one of "+strings.Join(AnswerabilityReasons(), ", "))
	}
	actorID := knowledgeOpsActorID(actorIDs)
	scope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, 0, err
	}
	rows, total, err := s.Store.ListKnowledgeOpsEvents(ctx, tenantID, scopeAll, page, pageSize, filter, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, 0, err
	}
	if actorID != "" {
		if s.KnowledgeOpsContentAccess(ctx, actorID) {
			s.auditKnowledgeOpsContentRead(ctx, tenantID, actorID, "knowledge_ops.events.read", "", map[string]interface{}{
				"page": page, "page_size": pageSize, "scope_all": scopeAll,
			})
		} else {
			for index := range rows {
				redactKnowledgeOpsEventForSummary(&rows[index])
			}
		}
	}
	return rows, total, nil
}

// KnowledgeOpsEventView is what the board receives: the ledger row plus the claim
// decoded once, server-side (doc/301 T12).
//
// The stored form is `answerability_json` — a text column — and shipping that text
// to the browser would make every consumer own a second parser for a payload the
// server already understands. `Answerability` is nil when no claim was recorded, and
// the UI renders that as "not recorded": a missing measurement is not a passing one.
type KnowledgeOpsEventView struct {
	model.KnowledgeOpsEvent
	Answerability *AnswerabilityClaim `json:"answerability,omitempty"`
}

// KnowledgeOpsEventViews decodes the claim for a page of ledger rows. A row whose
// claim does not parse keeps a nil `Answerability` (and still ships its raw JSON),
// so a malformed ledger entry degrades to "not recorded" instead of failing the page.
func KnowledgeOpsEventViews(events []model.KnowledgeOpsEvent) []KnowledgeOpsEventView {
	out := make([]KnowledgeOpsEventView, 0, len(events))
	for _, event := range events {
		view := KnowledgeOpsEventView{KnowledgeOpsEvent: event}
		if event.AnswerabilityJSON != "" {
			var claim AnswerabilityClaim
			if err := json.Unmarshal([]byte(event.AnswerabilityJSON), &claim); err == nil {
				view.Answerability = &claim
			}
		}
		out = append(out, view)
	}
	return out
}

// ReviewKnowledgeOpsEvent records a badcase disposition. This is the closure
// step that lets an operator distinguish fixed, accepted and still-open issues.
func (s *Service) ReviewKnowledgeOpsEvent(ctx context.Context, tenantID, eventID string, scopeAll bool, review repository.KnowledgeOpsReview, actorIDs ...string) error {
	switch review.Status {
	case model.KnowledgeOpsReviewOpen, model.KnowledgeOpsReviewResolved, model.KnowledgeOpsReviewIgnored:
	default:
		return httperr.BadRequest(40095, "review status must be open, resolved or ignored")
	}
	actorID := knowledgeOpsActorID(actorIDs)
	if actorID != "" {
		if err := s.RequireKnowledgeOpsContentAccess(ctx, actorID); err != nil {
			return err
		}
	}
	review.Note = truncateKnowledgeText(review.Note, 1024)
	scope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return err
	}
	updated, err := s.Store.ReviewKnowledgeOpsEvent(ctx, tenantID, eventID, scopeAll, review, knowledgeOpsScopes(scope)...)
	if err != nil {
		return err
	}
	if !updated {
		return httperr.NotFound("knowledge ops event not found")
	}
	s.auditKnowledgeOpsContentRead(ctx, tenantID, actorID, "knowledge_ops.event.review", eventID, map[string]interface{}{
		"status": review.Status, "scope_all": scopeAll,
	})
	return nil
}

func normalizeKnowledgeQuestion(question string) string {
	normalized := strings.Join(strings.Fields(strings.ToLower(question)), " ")
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

func truncateKnowledgeText(value string, limit int) string {
	trimmed := strings.TrimSpace(value)
	runes := []rune(trimmed)
	if len(runes) <= limit {
		return trimmed
	}
	if limit <= len("...") {
		return string(runes[:limit])
	}
	return strings.TrimSpace(string(runes[:limit-len("...")])) + "..."
}

func lastUserQuestion(messages []ragflow.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if strings.EqualFold(messages[i].Role, "user") && strings.TrimSpace(messages[i].Content) != "" {
			return messages[i].Content
		}
	}
	return ""
}

func knowledgeStatus(answer string) string {
	if strings.TrimSpace(answer) == "" {
		return model.KnowledgeOpsNoAnswer
	}
	return model.KnowledgeOpsCompleted
}

func knowledgeEvent(
	tenantID, userID, appType, appID, sessionID, requestID, question, answer string,
	citations, tokensIn, tokensOut int64,
	durationMs ...int64,
) *model.KnowledgeOpsEvent {
	answer = visibleRAGFlowAnswer(answer)
	if requestID == "" {
		requestID = id.New()
	}
	event := &model.KnowledgeOpsEvent{
		RequestID: requestID, TenantID: tenantID, UserID: userID,
		AttributionSource: model.AttributionSourceActor,
		AppType:           appType, AppID: appID, SessionID: sessionID,
		Question:       truncateKnowledgeText(question, 2048),
		QuestionHash:   normalizeKnowledgeQuestion(question),
		AnswerExcerpt:  truncateKnowledgeText(answer, 1024),
		Status:         knowledgeStatus(answer),
		CitationsCount: int(citations), TokensIn: tokensIn, TokensOut: tokensOut,
		RetrievedAttributionCompleteness: model.AttributionCompletenessUnknown,
		CitedAttributionCompleteness:     model.AttributionCompletenessUnknown,
		AttributionCompleteness:          model.AttributionCompletenessUnknown,
	}
	if len(durationMs) > 0 && durationMs[0] > 0 {
		event.DurationMs = durationMs[0]
	}
	return event
}

// withAttributionSource overrides the event provenance for paths that cannot
// prove the user id is the acting caller (the search app's actor-less owner
// fallback, DS-21). It fails closed through NormalizeAttributionSource.
func withAttributionSource(event *model.KnowledgeOpsEvent, source string) *model.KnowledgeOpsEvent {
	if event == nil {
		return nil
	}
	event.AttributionSource = model.NormalizeAttributionSource(source)
	return event
}

// resolveAttributionSource reads an optional provenance argument for internal
// delivery helpers. An omitted argument fails closed to owner_legacy so an
// un-updated write path can never be mistaken for actor attribution (DS-21).
func resolveAttributionSource(values []string) string {
	if len(values) == 0 {
		return model.AttributionSourceOwnerLegacy
	}
	return model.NormalizeAttributionSource(values[0])
}

// maxReferenceSimilarity returns the highest retrieval similarity observed in
// the turn's engine references. Archived to bestReferenceSimilarity so the
// operations observability and the honesty claim share one canonical extraction.
func maxReferenceSimilarity(reference []map[string]interface{}) float64 {
	return bestReferenceSimilarity(reference)
}

// applyReferenceMetrics annotates a knowledge ops event with retrieval quality
// signals extracted from the engine reference envelope (P2 operations
// observability). It is additive: a nil/empty reference leaves the event
// untouched and never rewrites existing fields.
func applyReferenceMetrics(event *model.KnowledgeOpsEvent, reference []map[string]interface{}) {
	if event == nil {
		return
	}
	if top := maxReferenceSimilarity(reference); top > 0 {
		event.TopSimilarity = top
	}
}

func (s *Service) recordKnowledgeEvent(ctx context.Context, event *model.KnowledgeOpsEvent) {
	if event == nil {
		return
	}
	event.AttributionSource = model.NormalizeAttributionSource(event.AttributionSource)
	if err := s.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
		// Observation must never break a completion. Failures are visible in logs.
		logger.Warn("knowledge ops event write failed", "request_id", event.RequestID, "error", err)
	} else if err := s.Store.UpsertTraceRun(ctx, knowledgeOpsTraceRun(ctx, event)); err != nil {
		logger.Warn("trace run projection failed", "request_id", event.RequestID, "error", err)
	}
}

func citationCountFromMaps(values []map[string]interface{}) int64 {
	if len(values) == 0 {
		return 0
	}
	return int64(len(values))
}
