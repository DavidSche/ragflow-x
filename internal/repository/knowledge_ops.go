package repository

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// KnowledgeOpsRepo reads and dispositions the durable knowledge quality ledger.
type KnowledgeOpsRepo interface {
	UpsertKnowledgeOpsEvent(ctx context.Context, event *model.KnowledgeOpsEvent) error
	KnowledgeOpsSummary(ctx context.Context, tenantID string, scopeAll bool, dateFrom, dateTo string, scopes ...KnowledgeOpsDataScope) (*model.KnowledgeOpsSummary, error)
	KnowledgeOpsFeedbackSummary(ctx context.Context, tenantID string, scopeAll bool, dateFrom, dateTo string, scopes ...KnowledgeOpsDataScope) (positive, negative int64, attribution map[string]int64, err error)
	TopKnowledgeQueries(ctx context.Context, tenantID string, scopeAll bool, dateFrom, dateTo string, limit int, scopes ...KnowledgeOpsDataScope) ([]model.KnowledgeOpsQueryRow, error)
	ListKnowledgeOpsEvents(ctx context.Context, tenantID string, scopeAll bool, page, pageSize int, filter KnowledgeOpsFilter, scopes ...KnowledgeOpsDataScope) ([]model.KnowledgeOpsEvent, int64, error)
	GetKnowledgeOpsEvent(ctx context.Context, tenantID, eventID string, scopeAll bool, scopes ...KnowledgeOpsDataScope) (*model.KnowledgeOpsEvent, error)
	GetKnowledgeOpsEventByRequestID(ctx context.Context, tenantID, requestID string) (*model.KnowledgeOpsEvent, error)
	AttachMessageFeedbackToKnowledgeOpsEvent(ctx context.Context, tenantID, requestID string, feedback *model.MessageFeedback) (bool, error)
	ReviewKnowledgeOpsEvent(ctx context.Context, tenantID, eventID string, scopeAll bool, review KnowledgeOpsReview, scopes ...KnowledgeOpsDataScope) (bool, error)
	CountCitedChatAnswers(ctx context.Context, tenantID, assistantID string) (int64, error)
	// AnswerabilityByRequestIDs returns the per-turn honesty claim for each request
	// id, as the raw `answerability_json` the ledger stored (doc/301 T12). Returning
	// the stored text rather than a decoded struct keeps the ledger the single
	// source of truth: a caller that decoded here would own a second parser.
	AnswerabilityByRequestIDs(ctx context.Context, tenantID string, requestIDs []string) (map[string]string, error)
	// AnswerQualityCounts and AnswerQualitySimilarityQuantiles are the raw material of
	// the Q&A proxy board (doc/301 T20). They take an explicit half-open window instead
	// of date strings because the caller — the service — owns the week calendar, and a
	// repository that parsed dates would be a second calendar.
	AnswerQualityCounts(ctx context.Context, tenantID string, scopeAll bool, from, to time.Time, scopes ...KnowledgeOpsDataScope) (*model.AnswerQualityCounts, error)
	AnswerQualitySimilarityQuantiles(ctx context.Context, tenantID string, scopeAll bool, from, to time.Time, quantiles []float64, scopes ...KnowledgeOpsDataScope) (int64, []float64, error)
}

// KnowledgeOpsDataScope restricts knowledge-ops aggregates and events to the
// app types and assets the acting business user may see under DataScope.
// A nil *KnowledgeOpsDataScope means no extra restriction (governance path or
// DataScope compatibility mode); an empty non-nil scope matches no rows.
type KnowledgeOpsDataScope struct {
	Apps         map[string][]string
	DatasetIDs   []string
	AssistantIDs []string
}

func knowledgeOpsScopeOf(scopes []KnowledgeOpsDataScope) *KnowledgeOpsDataScope {
	if len(scopes) == 0 {
		return nil
	}
	return &scopes[0]
}

func knowledgeOpsEventScopeQuery(q *gorm.DB, sc *KnowledgeOpsDataScope, alias string) *gorm.DB {
	if sc == nil || q == nil {
		return q
	}
	col := func(name string) string {
		if alias == "" {
			return name
		}
		return alias + "." + name
	}
	kinds := make([]string, 0, len(sc.Apps))
	for kind := range sc.Apps {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	parts := make([]string, 0, len(kinds))
	args := make([]any, 0, len(kinds)*2)
	for _, kind := range kinds {
		ids := sc.Apps[kind]
		if len(ids) == 0 {
			continue
		}
		parts = append(parts, "("+col("app_type")+" = ? AND "+col("app_id")+" IN ?)")
		args = append(args, kind, ids)
	}
	if len(parts) == 0 {
		return q.Where("1 = 0")
	}
	return q.Where("("+strings.Join(parts, " OR ")+")", args...)
}

func (s *store) knowledgeOpsFeedbackScopeQuery(ctx context.Context, q *gorm.DB, sc *KnowledgeOpsDataScope) *gorm.DB {
	if sc == nil || q == nil {
		return q
	}
	sub := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).Select("request_id")
	sub = knowledgeOpsEventScopeQuery(sub, sc, "")
	return q.Where("request_id IN (?)", sub)
}

func knowledgeOpsContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// KnowledgeOpsFilter controls the badcase list query.
type KnowledgeOpsFilter struct {
	AppType      string
	AppID        string
	UserID       string
	Status       string
	ReviewStatus string
	Search       string
	DateFrom     string
	DateTo       string
	Attribution  string
	// AbstainReason filters on why a turn was not answerable (doc/301 T12). The
	// value is projected into `abstain_reason` at write time; "" means no filter,
	// and there is no way to ask for "no claim recorded" — that is a data-quality
	// observation, not a badcase category.
	AbstainReason string
}

// KnowledgeOpsReview carries a badcase disposition.
type KnowledgeOpsReview struct {
	Status string
	Note   string
	Actor  string
}

func (s *store) UpsertKnowledgeOpsEvent(ctx context.Context, event *model.KnowledgeOpsEvent) error {
	if event.RequestID == "" {
		return errors.New("request_id is required for knowledge ops")
	}
	if event.ID == "" {
		event.ID = id.New()
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	if event.ReviewStatus == "" {
		event.ReviewStatus = model.KnowledgeOpsReviewOpen
	}
	// DS-21: an unmarked write is treated as legacy owner attribution rather
	// than silently promoted to the acting caller.
	event.AttributionSource = model.NormalizeAttributionSource(event.AttributionSource)
	event.RetrievedAttributionCompleteness = normalizeKnowledgeOpsAttributionCompleteness(event.RetrievedAttributionCompleteness)
	event.CitedAttributionCompleteness = normalizeKnowledgeOpsAttributionCompleteness(event.CitedAttributionCompleteness)
	event.AttributionCompleteness = normalizeKnowledgeOpsAttributionCompleteness(event.AttributionCompleteness)
	// Honour a caller-supplied timestamp: the ops event carries when the turn
	// happened, and stamping it with wall clock on write silently rewrites that
	// ordering input (it made every event seeded in one tick look simultaneous).
	if event.UpdatedAt.IsZero() {
		event.UpdatedAt = time.Now().UTC()
	}
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "request_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"answer_excerpt":                     event.AnswerExcerpt,
			"status":                             event.Status,
			"citations_count":                    event.CitationsCount,
			"duration_ms":                        event.DurationMs,
			"tokens_in":                          event.TokensIn,
			"tokens_out":                         event.TokensOut,
			"configured_dataset_ids_json":        event.ConfiguredDatasetIDsJSON,
			"requested_dataset_ids_json":         event.RequestedDatasetIDsJSON,
			"retrieved_dataset_ids_json":         event.RetrievedDatasetIDsJSON,
			"cited_dataset_ids_json":             event.CitedDatasetIDsJSON,
			"retrieved_attribution_completeness": event.RetrievedAttributionCompleteness,
			"cited_attribution_completeness":     event.CitedAttributionCompleteness,
			"attribution_completeness":           event.AttributionCompleteness,
			"updated_at":                         event.UpdatedAt,
		}),
	}).Create(event).Error
}

func knowledgeOpsDateRange(dateFrom, dateTo string) (time.Time, time.Time, bool) {
	from, ok := parseFilterDate(dateFrom)
	if !ok {
		return time.Time{}, time.Time{}, false
	}
	to := from.AddDate(0, 0, 1)
	if parsedTo, ok := parseFilterDate(dateTo); ok {
		if _, parseErr := time.Parse(time.RFC3339, dateTo); parseErr == nil {
			to = parsedTo
		} else {
			to = parsedTo.AddDate(0, 0, 1)
		}
	}
	return from, to, true
}

func (s *store) KnowledgeOpsSummary(ctx context.Context, tenantID string, scopeAll bool, dateFrom, dateTo string, scopes ...KnowledgeOpsDataScope) (*model.KnowledgeOpsSummary, error) {
	scope := knowledgeOpsScopeOf(scopes)
	var row struct {
		Total        int64   `gorm:"column:total_turns"`
		Users        int64   `gorm:"column:active_users"`
		Sessions     int64   `gorm:"column:active_sessions"`
		LegacyOwners int64   `gorm:"column:legacy_owner_turns"`
		Completed    int64   `gorm:"column:completed"`
		NoAnswer     int64   `gorm:"column:no_answer"`
		Failed       int64   `gorm:"column:failed"`
		Citations    int64   `gorm:"column:with_citations"`
		TokensIn     int64   `gorm:"column:tokens_in"`
		TokensOut    int64   `gorm:"column:tokens_out"`
		Latency      float64 `gorm:"column:avg_latency_ms"`
		Resolution   float64 `gorm:"column:avg_resolution_duration_ms"`
		AvgTopSim    float64 `gorm:"column:avg_top_similarity"`
	}
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).Select(`
		COUNT(*) AS total_turns,
		COUNT(DISTINCT CASE WHEN attribution_source = ? THEN user_id END) AS active_users,
		COUNT(DISTINCT CASE WHEN session_id <> '' THEN session_id END) AS active_sessions,
		SUM(CASE WHEN attribution_source = ? THEN 0 ELSE 1 END) AS legacy_owner_turns,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS completed,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS no_answer,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS failed,
		SUM(CASE WHEN citations_count > 0 THEN 1 ELSE 0 END) AS with_citations,
		COALESCE(SUM(tokens_in), 0) AS tokens_in,
		COALESCE(SUM(tokens_out), 0) AS tokens_out
		,COALESCE(AVG(duration_ms), 0) AS avg_latency_ms
		,COALESCE(AVG(resolution_duration_ms), 0) AS avg_resolution_duration_ms
		,COALESCE(AVG(CASE WHEN top_similarity > 0 THEN top_similarity END), 0) AS avg_top_similarity
	`, model.AttributionSourceActor, model.AttributionSourceActor,
		model.KnowledgeOpsCompleted, model.KnowledgeOpsNoAnswer, model.KnowledgeOpsFailed)
	if !scopeAll {
		q = q.Where("tenant_id = ?", tenantID)
	}
	q = knowledgeOpsEventScopeQuery(q, scope, "")
	if from, to, ok := knowledgeOpsDateRange(dateFrom, dateTo); ok {
		q = q.Where("created_at >= ? AND created_at < ?", from, to)
	}
	if err := q.Scan(&row).Error; err != nil {
		return nil, err
	}

	positive, negative, attribution, err := s.KnowledgeOpsFeedbackSummary(ctx, tenantID, scopeAll, dateFrom, dateTo, scopes...)
	if err != nil {
		return nil, err
	}
	summary := &model.KnowledgeOpsSummary{
		TotalTurns: row.Total, ActiveUsers: row.Users, ActiveSessions: row.Sessions,
		LegacyOwnerTurns: row.LegacyOwners,
		Completed:        row.Completed, NoAnswer: row.NoAnswer, Failed: row.Failed,
		WithCitations: row.Citations, TokensIn: row.TokensIn, TokensOut: row.TokensOut,
		AvgLatencyMs:       row.Latency,
		AvgResolutionHours: row.Resolution / 3600000,
		AvgTopSimilarity:   row.AvgTopSim,
		Positive:           positive, Negative: negative, AttributionSummary: attribution,
	}
	if row.Total > 0 {
		summary.CitationRate = float64(row.Citations) / float64(row.Total)
		summary.NoAnswerRate = float64(row.NoAnswer) / float64(row.Total)
		summary.FailureRate = float64(row.Failed) / float64(row.Total)
	}
	if rated := positive + negative; rated > 0 {
		summary.SatisfactionRate = float64(positive) / float64(rated)
	}
	return summary, nil
}

func (s *store) KnowledgeOpsFeedbackSummary(ctx context.Context, tenantID string, scopeAll bool, dateFrom, dateTo string, scopes ...KnowledgeOpsDataScope) (int64, int64, map[string]int64, error) {
	scope := knowledgeOpsScopeOf(scopes)
	type feedbackCounts struct {
		Positive     int64 `gorm:"column:positive"`
		Negative     int64 `gorm:"column:negative"`
		Unclassified int64 `gorm:"column:unclassified"`
		Knowledge    int64 `gorm:"column:knowledge"`
		Retrieval    int64 `gorm:"column:retrieval"`
		Template     int64 `gorm:"column:template"`
		Model        int64 `gorm:"column:model"`
		Routing      int64 `gorm:"column:routing"`
		Tool         int64 `gorm:"column:tool"`
	}
	var row feedbackCounts
	q := s.WithContext(ctx).Model(&model.MessageFeedback{}).Select(`
		SUM(CASE WHEN rating = ? THEN 1 ELSE 0 END) AS positive,
		SUM(CASE WHEN rating = ? THEN 1 ELSE 0 END) AS negative,
		SUM(CASE WHEN rating = ? AND (attribution = '' OR attribution IS NULL) THEN 1 ELSE 0 END) AS unclassified,
		SUM(CASE WHEN rating = ? AND attribution = ? THEN 1 ELSE 0 END) AS knowledge,
		SUM(CASE WHEN rating = ? AND attribution = ? THEN 1 ELSE 0 END) AS retrieval,
		SUM(CASE WHEN rating = ? AND attribution = ? THEN 1 ELSE 0 END) AS template,
		SUM(CASE WHEN rating = ? AND attribution = ? THEN 1 ELSE 0 END) AS model,
		SUM(CASE WHEN rating = ? AND attribution = ? THEN 1 ELSE 0 END) AS routing,
		SUM(CASE WHEN rating = ? AND attribution = ? THEN 1 ELSE 0 END) AS tool
	`, model.FeedbackPositive, model.FeedbackNegative, model.FeedbackNegative,
		model.FeedbackNegative, model.FeedbackAttributionKnowledge,
		model.FeedbackNegative, model.FeedbackAttributionRetrieval,
		model.FeedbackNegative, model.FeedbackAttributionTemplate,
		model.FeedbackNegative, model.FeedbackAttributionModel,
		model.FeedbackNegative, model.FeedbackAttributionRouting,
		model.FeedbackNegative, model.FeedbackAttributionTool,
	)
	if !scopeAll {
		q = q.Where("tenant_id = ?", tenantID)
	}
	q = s.knowledgeOpsFeedbackScopeQuery(ctx, q, scope)
	if from, to, ok := knowledgeOpsDateRange(dateFrom, dateTo); ok {
		q = q.Where("created_at >= ? AND created_at < ?", from, to)
	}
	if err := q.Scan(&row).Error; err != nil {
		return 0, 0, nil, err
	}
	return row.Positive, row.Negative, map[string]int64{
		"unclassified":                     row.Unclassified,
		model.FeedbackAttributionKnowledge: row.Knowledge,
		model.FeedbackAttributionRetrieval: row.Retrieval,
		model.FeedbackAttributionTemplate:  row.Template,
		model.FeedbackAttributionModel:     row.Model,
		model.FeedbackAttributionRouting:   row.Routing,
		model.FeedbackAttributionTool:      row.Tool,
	}, nil
}

func (s *store) TopKnowledgeQueries(ctx context.Context, tenantID string, scopeAll bool, dateFrom, dateTo string, limit int, scopes ...KnowledgeOpsDataScope) ([]model.KnowledgeOpsQueryRow, error) {
	scope := knowledgeOpsScopeOf(scopes)
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	var rows []model.KnowledgeOpsQueryRow
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).
		Select(`
			question,
			MAX(question_hash) AS question_hash,
			COUNT(*) AS requests,
			MAX(created_at) AS last_asked_at,
			SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS no_answer_count,
			SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS failed_count,
			SUM(CASE WHEN citations_count = 0 THEN 1 ELSE 0 END) AS citation_missing_count
			,COALESCE(AVG(duration_ms), 0) AS avg_latency_ms
		`, model.KnowledgeOpsNoAnswer, model.KnowledgeOpsFailed).
		Group("question").
		Order("requests DESC, last_asked_at DESC").
		Limit(limit)
	if !scopeAll {
		q = q.Where("tenant_id = ?", tenantID)
	}
	q = knowledgeOpsEventScopeQuery(q, scope, "")
	if from, to, ok := knowledgeOpsDateRange(dateFrom, dateTo); ok {
		q = q.Where("created_at >= ? AND created_at < ?", from, to)
	}
	err := q.Scan(&rows).Error
	return rows, err
}

func (s *store) ListKnowledgeOpsEvents(ctx context.Context, tenantID string, scopeAll bool, page, pageSize int, filter KnowledgeOpsFilter, scopes ...KnowledgeOpsDataScope) ([]model.KnowledgeOpsEvent, int64, error) {
	scope := knowledgeOpsScopeOf(scopes)
	var list []model.KnowledgeOpsEvent
	var total int64
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{})
	if !scopeAll {
		q = q.Where("tenant_id = ?", tenantID)
	}
	q = knowledgeOpsEventScopeQuery(q, scope, "")
	if filter.AppType != "" {
		q = q.Where("app_type = ?", filter.AppType)
	}
	if filter.AppID != "" {
		q = q.Where("app_id = ?", filter.AppID)
	}
	if filter.UserID != "" {
		// Per-user reads only count actor-attributed rows; legacy owner rows are
		// marked and excluded instead of being attributed to that user (DS-21).
		q = q.Where("user_id = ? AND attribution_source = ?", filter.UserID, model.AttributionSourceActor)
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if filter.ReviewStatus != "" {
		q = q.Where("review_status = ?", filter.ReviewStatus)
	}
	if filter.AbstainReason != "" {
		q = q.Where("abstain_reason = ?", filter.AbstainReason)
	}
	if filter.Attribution != "" {
		if filter.Attribution == "unclassified" {
			q = q.Where("feedback_rating = ? AND (feedback_attribution = '' OR feedback_attribution IS NULL)", model.FeedbackNegative)
		} else {
			q = q.Where("feedback_rating = ? AND feedback_attribution = ?", model.FeedbackNegative, filter.Attribution)
		}
	}
	if filter.Search != "" {
		pattern := likePattern(filter.Search)
		q = q.Where("question LIKE ? ESCAPE '\\'", pattern)
	}
	if from, to, ok := knowledgeOpsDateRange(filter.DateFrom, filter.DateTo); ok {
		q = q.Where("created_at >= ? AND created_at < ?", from, to)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.Order("created_at DESC").Offset(offset).Limit(limit).Find(&list).Error
	return list, total, err
}

// AnswerabilityByRequestIDs reads the stored claims for a page of turns. A request
// id with no ledger row is simply absent from the map — the caller renders that as
// "not recorded", which is different from an empty claim.
func (s *store) AnswerabilityByRequestIDs(ctx context.Context, tenantID string, requestIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(requestIDs))
	if len(requestIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		RequestID         string
		AnswerabilityJSON string
	}
	if err := s.WithContext(ctx).
		Model(&model.KnowledgeOpsEvent{}).
		Select("request_id", "answerability_json").
		Where("tenant_id = ? AND request_id IN ?", tenantID, requestIDs).
		Where("answerability_json IS NOT NULL AND answerability_json <> ''").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.RequestID] = row.AnswerabilityJSON
	}
	return out, nil
}

// CountCitedChatAnswers counts completed assistant answers that carried at
// least one citation. It backs onboarding milestone 4 (doc/228 §3.1 T7.1′).
func (s *store) CountCitedChatAnswers(ctx context.Context, tenantID, assistantID string) (int64, error) {
	var total int64
	err := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).
		Where("tenant_id = ? AND app_type = ? AND app_id = ? AND status = ? AND citations_count > 0",
			tenantID, "chat", assistantID, model.KnowledgeOpsCompleted).
		Count(&total).Error
	return total, err
}

func (s *store) GetKnowledgeOpsEvent(ctx context.Context, tenantID, eventID string, scopeAll bool, scopes ...KnowledgeOpsDataScope) (*model.KnowledgeOpsEvent, error) {
	scope := knowledgeOpsScopeOf(scopes)
	var event model.KnowledgeOpsEvent
	q := s.WithContext(ctx)
	if !scopeAll {
		q = q.Where("tenant_id = ?", tenantID)
	} else if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	q = knowledgeOpsEventScopeQuery(q, scope, "")
	err := q.Where("id = ?", eventID).First(&event).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &event, err
}

func (s *store) GetKnowledgeOpsEventByRequestID(ctx context.Context, tenantID, requestID string) (*model.KnowledgeOpsEvent, error) {
	var event model.KnowledgeOpsEvent
	q := s.WithContext(ctx).Where("request_id = ?", requestID)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	err := q.First(&event).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &event, nil
}

func (s *store) AttachMessageFeedbackToKnowledgeOpsEvent(ctx context.Context, tenantID, requestID string, feedback *model.MessageFeedback) (bool, error) {
	if requestID == "" || feedback == nil {
		return false, nil
	}
	feedbackAt := time.Now().UTC()
	res := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).
		Where("tenant_id = ? AND request_id = ? AND app_type = ? AND app_id = ? AND (session_id = ? OR session_id = '')",
			tenantID, requestID, "chat", feedback.ChatID, feedback.SessionID).
		Updates(map[string]interface{}{
			"feedback_id":          feedback.ID,
			"feedback_rating":      feedback.Rating,
			"feedback_attribution": feedback.Attribution,
			"feedback_comment":     feedback.Comment,
			"feedback_at":          feedbackAt,
			"updated_at":           feedbackAt,
		})
	return res.RowsAffected > 0, res.Error
}

func (s *store) ReviewKnowledgeOpsEvent(ctx context.Context, tenantID, eventID string, scopeAll bool, review KnowledgeOpsReview, scopes ...KnowledgeOpsDataScope) (bool, error) {
	scope := knowledgeOpsScopeOf(scopes)
	now := time.Now().UTC()
	lookupQ := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).Where("id = ?", eventID)
	if !scopeAll {
		lookupQ = lookupQ.Where("tenant_id = ?", tenantID)
	}
	lookupQ = knowledgeOpsEventScopeQuery(lookupQ, scope, "")
	var event model.KnowledgeOpsEvent
	if err := lookupQ.Select("created_at").First(&event).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).Where("id = ?", eventID)
	if !scopeAll {
		q = q.Where("tenant_id = ?", tenantID)
	}
	q = knowledgeOpsEventScopeQuery(q, scope, "")
	resolvedAt := now
	resolutionDurationMs := int64(0)
	if review.Status == model.KnowledgeOpsReviewResolved {
		resolutionDurationMs = now.Sub(event.CreatedAt).Milliseconds()
	}
	res := q.Updates(map[string]interface{}{
		"review_status":          review.Status,
		"review_note":            review.Note,
		"reviewed_by":            review.Actor,
		"reviewed_at":            now,
		"resolved_at":            resolvedAt,
		"resolution_duration_ms": resolutionDurationMs,
		"updated_at":             now,
	})
	return res.RowsAffected > 0, res.Error
}

// normalizeKnowledgeOpsAttributionCompleteness keeps the persisted closed set
// honest: an empty or unknown write is never promoted to complete.
func normalizeKnowledgeOpsAttributionCompleteness(value string) string {
	switch strings.TrimSpace(value) {
	case model.AttributionCompletenessComplete:
		return model.AttributionCompletenessComplete
	case model.AttributionCompletenessPartial:
		return model.AttributionCompletenessPartial
	default:
		return model.AttributionCompletenessUnknown
	}
}
