package repository

import (
	"context"
	"database/sql/driver"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// ConversationOpsRepo serves the G4 conversation operations board from the
// durable knowledge-ops ledger and citation references. Every query is
// metadata-only: question, answer_excerpt and answerability_json are never
// selected or returned.
type ConversationOpsRepo interface {
	ConversationOpsSummary(ctx context.Context, tenantID string, scopeAll bool, filter model.ConversationOpsFilter, scopes ...KnowledgeOpsDataScope) (*model.ConversationOpsSummary, error)
	ConversationOpsTrend(ctx context.Context, tenantID string, scopeAll bool, filter model.ConversationOpsFilter, scopes ...KnowledgeOpsDataScope) ([]model.ConversationOpsTrendPoint, error)
	ConversationOpsTopDatasets(ctx context.Context, tenantID string, scopeAll bool, filter model.ConversationOpsFilter, limit int, scopes ...KnowledgeOpsDataScope) ([]model.ConversationOpsTopDataset, error)
	ConversationOpsUsers(ctx context.Context, tenantID string, scopeAll bool, filter model.ConversationOpsFilter, limit int, scopes ...KnowledgeOpsDataScope) ([]model.ConversationOpsUser, error)
	ListConversationOpsSessions(ctx context.Context, tenantID string, scopeAll bool, filter model.ConversationOpsFilter, page, pageSize int, scopes ...KnowledgeOpsDataScope) ([]model.ConversationOpsSession, int64, error)
	ListConversationOpsSessionTurns(ctx context.Context, tenantID string, scopeAll bool, sessionID string, filter model.ConversationOpsFilter, scopes ...KnowledgeOpsDataScope) ([]model.ConversationOpsTurn, error)
}

// conversationOpsTime scans aggregate timestamp columns. SQLite returns
// MIN/MAX aggregates as text while Postgres returns timestamptz, so a plain
// time.Time field fails the row scan on SQLite.
type conversationOpsTime struct {
	time.Time
}

func (t *conversationOpsTime) Scan(value interface{}) error {
	if value == nil {
		t.Time = time.Time{}
		return nil
	}
	switch typed := value.(type) {
	case time.Time:
		t.Time = typed
		return nil
	case []byte:
		return t.parse(string(typed))
	case string:
		return t.parse(typed)
	default:
		return fmt.Errorf("unsupported timestamp %T", value)
	}
}

func (t *conversationOpsTime) parse(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		t.Time = time.Time{}
		return nil
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, raw); err == nil {
			t.Time = parsed
			return nil
		}
	}
	return fmt.Errorf("unsupported timestamp %q", raw)
}

// Value lets conversationOpsTime round-trip if it is ever passed back as a SQL parameter.
func (t conversationOpsTime) Value() (driver.Value, error) {
	if t.IsZero() {
		return nil, nil
	}
	return t.Time, nil
}

func applyConversationOpsEventFilters(
	q *gorm.DB, alias, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, scopes []KnowledgeOpsDataScope,
) *gorm.DB {
	col := func(name string) string {
		if alias == "" {
			return name
		}
		return alias + "." + name
	}
	scope := knowledgeOpsScopeOf(scopes)
	if !scopeAll {
		q = q.Where(col("tenant_id")+" = ?", tenantID)
	}
	q = knowledgeOpsEventScopeQuery(q, scope, alias)
	if filter.AppType != "" {
		q = q.Where(col("app_type")+" = ?", filter.AppType)
	}
	if filter.AppID != "" {
		q = q.Where(col("app_id")+" = ?", filter.AppID)
	}
	if filter.UserID != "" {
		// DS-21: a user filter only matches actor-attributed rows; legacy owner
		// rows stay disclosed in totals but are never attributed to a user.
		q = q.Where(col("user_id")+" = ? AND "+col("attribution_source")+" = ?", filter.UserID, model.AttributionSourceActor)
	}
	if filter.Status != "" {
		q = q.Where(col("status")+" = ?", filter.Status)
	}
	if filter.DatasetID != "" {
		q = q.Where(col("request_id")+" IN (?)",
			q.Session(&gorm.Session{NewDB: true}).Model(&model.CitationReference{}).
				Select("request_id").
				Where("tenant_id = ? AND dataset_id = ?", tenantID, filter.DatasetID))
	}
	if filter.Session != "" {
		pattern := likePattern(filter.Session)
		q = q.Where(col("session_id")+" LIKE ? ESCAPE '\\'", pattern)
	}
	if from, to, ok := knowledgeOpsDateRange(filter.DateFrom, filter.DateTo); ok {
		q = q.Where(col("created_at")+" >= ? AND "+col("created_at")+" < ?", from, to)
	}
	return q
}

func (s *store) ConversationOpsSummary(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, scopes ...KnowledgeOpsDataScope,
) (*model.ConversationOpsSummary, error) {
	var row struct {
		Total             int64   `gorm:"column:total_turns"`
		Users             int64   `gorm:"column:active_users"`
		Sessions          int64   `gorm:"column:active_sessions"`
		LegacyOwners      int64   `gorm:"column:legacy_owner_turns"`
		Unassigned        int64   `gorm:"column:unassigned_turns"`
		Completed         int64   `gorm:"column:completed"`
		NoAnswer          int64   `gorm:"column:no_answer"`
		Failed            int64   `gorm:"column:failed"`
		Citations         int64   `gorm:"column:with_citations"`
		TokensIn          int64   `gorm:"column:tokens_in"`
		TokensOut         int64   `gorm:"column:tokens_out"`
		Latency           float64 `gorm:"column:avg_duration_ms"`
		RetrievedComplete int64   `gorm:"column:retrieved_complete"`
		RetrievedPartial  int64   `gorm:"column:retrieved_partial"`
		RetrievedUnknown  int64   `gorm:"column:retrieved_unknown"`
		CitedComplete     int64   `gorm:"column:cited_complete"`
		CitedPartial      int64   `gorm:"column:cited_partial"`
		CitedUnknown      int64   `gorm:"column:cited_unknown"`
		MissingDataset    int64   `gorm:"column:missing_dataset_events"`
	}
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).Select(`
		COUNT(*) AS total_turns,
		COUNT(DISTINCT CASE WHEN attribution_source = ? THEN user_id END) AS active_users,
		COUNT(DISTINCT CASE WHEN session_id <> '' THEN session_id END) AS active_sessions,
		SUM(CASE WHEN attribution_source = ? THEN 0 ELSE 1 END) AS legacy_owner_turns,
		SUM(CASE WHEN session_id = '' OR session_id IS NULL THEN 1 ELSE 0 END) AS unassigned_turns,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS completed,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS no_answer,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS failed,
		SUM(CASE WHEN citations_count > 0 THEN 1 ELSE 0 END) AS with_citations,
		COALESCE(SUM(tokens_in), 0) AS tokens_in,
		COALESCE(SUM(tokens_out), 0) AS tokens_out,
		COALESCE(AVG(duration_ms), 0) AS avg_duration_ms,
		SUM(CASE WHEN COALESCE(retrieved_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS retrieved_complete,
		SUM(CASE WHEN COALESCE(retrieved_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS retrieved_partial,
		SUM(CASE WHEN COALESCE(retrieved_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS retrieved_unknown,
		SUM(CASE WHEN COALESCE(cited_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS cited_complete,
		SUM(CASE WHEN COALESCE(cited_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS cited_partial,
		SUM(CASE WHEN COALESCE(cited_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS cited_unknown,
		SUM(CASE WHEN COALESCE(retrieved_attribution_completeness, 'unknown') <> ? OR COALESCE(retrieved_dataset_ids_json, '') = '' THEN 1 ELSE 0 END) AS missing_dataset_events
	`, model.AttributionSourceActor, model.AttributionSourceActor,
		model.KnowledgeOpsCompleted, model.KnowledgeOpsNoAnswer, model.KnowledgeOpsFailed,
		model.AttributionCompletenessComplete, model.AttributionCompletenessPartial, model.AttributionCompletenessUnknown,
		model.AttributionCompletenessComplete, model.AttributionCompletenessPartial, model.AttributionCompletenessUnknown,
		model.AttributionCompletenessComplete)
	q = applyConversationOpsEventFilters(q, "", tenantID, scopeAll, filter, scopes)
	if err := q.Scan(&row).Error; err != nil {
		return nil, err
	}
	summary := &model.ConversationOpsSummary{
		TotalTurns: row.Total, ActiveUsers: row.Users, ActiveSessions: row.Sessions,
		LegacyOwnerTurns: row.LegacyOwners, UnassignedTurns: row.Unassigned,
		Completed: row.Completed, NoAnswer: row.NoAnswer, Failed: row.Failed,
		WithCitations: row.Citations, TokensIn: row.TokensIn, TokensOut: row.TokensOut,
		AvgDurationMs: row.Latency,
		AttributionGaps: model.ConversationOpsAttributionGaps{
			RetrievedComplete: row.RetrievedComplete, RetrievedPartial: row.RetrievedPartial,
			RetrievedUnknown: row.RetrievedUnknown, CitedComplete: row.CitedComplete,
			CitedPartial: row.CitedPartial, CitedUnknown: row.CitedUnknown,
			MissingDatasetEvents: row.MissingDataset,
		},
	}
	if row.Total > 0 {
		summary.AttributionCoverage = float64(row.Total-row.LegacyOwners) / float64(row.Total)
		summary.CitationRate = float64(row.Citations) / float64(row.Total)
		summary.NoAnswerRate = float64(row.NoAnswer) / float64(row.Total)
		summary.FailureRate = float64(row.Failed) / float64(row.Total)
	}
	return summary, nil
}

func (s *store) conversationOpsDateBucket() string {
	if s.Dialector != nil && s.Dialector.Name() == "postgres" {
		return "to_char(created_at, 'YYYY-MM-DD')"
	}
	return "strftime('%Y-%m-%d', created_at)"
}

func (s *store) ConversationOpsTrend(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, scopes ...KnowledgeOpsDataScope,
) ([]model.ConversationOpsTrendPoint, error) {
	var rows []model.ConversationOpsTrendPoint
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).Select(`
		`+s.conversationOpsDateBucket()+` AS date,
		COUNT(*) AS turns,
		COUNT(DISTINCT CASE WHEN attribution_source = ? THEN user_id END) AS active_users,
		COUNT(DISTINCT CASE WHEN session_id <> '' THEN session_id END) AS active_sessions,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS completed,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS no_answer,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS failed,
		COALESCE(SUM(tokens_in), 0) AS tokens_in,
		COALESCE(SUM(tokens_out), 0) AS tokens_out
	`, model.AttributionSourceActor, model.KnowledgeOpsCompleted,
		model.KnowledgeOpsNoAnswer, model.KnowledgeOpsFailed)
	q = applyConversationOpsEventFilters(q, "", tenantID, scopeAll, filter, scopes)
	if err := q.Group("date").Order("date ASC").Scan(&rows).Error; err != nil {
		return nil, err
	}
	for index := range rows {
		rows[index].Date = strings.TrimSpace(rows[index].Date)
	}
	return rows, nil
}

func (s *store) ConversationOpsTopDatasets(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, limit int, scopes ...KnowledgeOpsDataScope,
) ([]model.ConversationOpsTopDataset, error) {
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	scope := knowledgeOpsScopeOf(scopes)
	// Attribute turns to datasets through citation references only.
	q := s.WithContext(ctx).
		Table("rgx_citation_reference AS c").
		Joins("JOIN rgx_knowledge_ops_event AS e ON e.request_id = c.request_id AND e.tenant_id = c.tenant_id")
	// DS-25 / G4-01: requested/configured filters are not usage. Only events
	// whose retrieved dataset set is provably complete enter per-dataset usage.
	q = q.Where("COALESCE(e.retrieved_attribution_completeness, 'unknown') = ?", model.AttributionCompletenessComplete)
	if filter.DatasetID != "" {
		q = q.Where("c.dataset_id = ?", filter.DatasetID)
	}
	if scope != nil {
		// A non-nil scope must also constrain cited datasets to those visible
		// under DataScope; an empty allow-list matches no dataset.
		if len(scope.DatasetIDs) == 0 {
			q = q.Where("1 = 0")
		} else {
			q = q.Where("c.dataset_id IN ?", scope.DatasetIDs)
		}
	}
	// The event-side filters (tenant, app scope, date, user, status) apply to
	// the joined ledger row via the e alias.
	q = applyConversationOpsEventFilters(q, "e", tenantID, scopeAll, filter, scopes)
	var scanned []struct {
		TenantID    string              `gorm:"column:tenant_id"`
		DatasetID   string              `gorm:"column:dataset_id"`
		Turns       int64               `gorm:"column:turns"`
		Citations   int64               `gorm:"column:citations"`
		Documents   int64               `gorm:"column:documents"`
		LastCitedAt conversationOpsTime `gorm:"column:last_cited_at"`
	}
	err := q.Select(`
		c.tenant_id AS tenant_id,
		c.dataset_id AS dataset_id,
		COUNT(DISTINCT c.request_id) AS turns,
		COUNT(*) AS citations,
		COUNT(DISTINCT c.document_id) AS documents,
		MAX(c.retrieved_at) AS last_cited_at
	`).Group("c.tenant_id, c.dataset_id").Order("citations DESC, dataset_id ASC").Limit(limit).Scan(&scanned).Error
	if err != nil {
		return nil, err
	}
	rows := make([]model.ConversationOpsTopDataset, 0, len(scanned))
	for _, item := range scanned {
		rows = append(rows, model.ConversationOpsTopDataset{
			TenantID: item.TenantID, DatasetID: item.DatasetID, Turns: item.Turns,
			Citations: item.Citations, Documents: item.Documents, LastCitedAt: item.LastCitedAt.Time,
		})
	}
	return rows, nil
}

func (s *store) ConversationOpsUsers(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, limit int, scopes ...KnowledgeOpsDataScope,
) ([]model.ConversationOpsUser, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).
		Where("user_id <> '' AND attribution_source = ?", model.AttributionSourceActor)
	q = applyConversationOpsEventFilters(q, "", tenantID, scopeAll, filter, scopes)
	var scanned []struct {
		UserID         string              `gorm:"column:user_id"`
		Turns          int64               `gorm:"column:turns"`
		ActiveSessions int64               `gorm:"column:active_sessions"`
		Completed      int64               `gorm:"column:completed"`
		NoAnswer       int64               `gorm:"column:no_answer"`
		Failed         int64               `gorm:"column:failed"`
		Citations      int64               `gorm:"column:citations"`
		TokensIn       int64               `gorm:"column:tokens_in"`
		TokensOut      int64               `gorm:"column:tokens_out"`
		AvgDurationMs  float64             `gorm:"column:avg_duration_ms"`
		LastAt         conversationOpsTime `gorm:"column:last_at"`
	}
	err := q.Select(`
		user_id AS user_id,
		COUNT(*) AS turns,
		COUNT(DISTINCT CASE WHEN session_id <> '' THEN session_id END) AS active_sessions,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS completed,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS no_answer,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS failed,
		COALESCE(SUM(citations_count), 0) AS citations,
		COALESCE(SUM(tokens_in), 0) AS tokens_in,
		COALESCE(SUM(tokens_out), 0) AS tokens_out,
		COALESCE(AVG(duration_ms), 0) AS avg_duration_ms,
		MAX(created_at) AS last_at
	`, model.KnowledgeOpsCompleted, model.KnowledgeOpsNoAnswer, model.KnowledgeOpsFailed).
		Group("user_id").Order("turns DESC, user_id ASC").Limit(limit).Scan(&scanned).Error
	if err != nil {
		return nil, err
	}
	rows := make([]model.ConversationOpsUser, 0, len(scanned))
	for _, item := range scanned {
		rows = append(rows, model.ConversationOpsUser{
			UserID: item.UserID, Turns: item.Turns, ActiveSessions: item.ActiveSessions,
			Completed: item.Completed, NoAnswer: item.NoAnswer, Failed: item.Failed,
			Citations: item.Citations, TokensIn: item.TokensIn, TokensOut: item.TokensOut,
			AvgDurationMs: item.AvgDurationMs, LastAt: item.LastAt.Time,
		})
	}
	return rows, nil
}

func (s *store) conversationOpsSessionQuery(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, scopes ...KnowledgeOpsDataScope,
) *gorm.DB {
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).
		Where("session_id <> '' AND session_id IS NOT NULL")
	return applyConversationOpsEventFilters(q, "", tenantID, scopeAll, filter, scopes)
}

func (s *store) ListConversationOpsSessions(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, page, pageSize int, scopes ...KnowledgeOpsDataScope,
) ([]model.ConversationOpsSession, int64, error) {
	base := s.conversationOpsSessionQuery(ctx, tenantID, scopeAll, filter, scopes...)
	var total int64
	if err := base.Distinct("session_id").Count(&total).Error; err != nil {
		return nil, 0, err
	}
	q := s.conversationOpsSessionQuery(ctx, tenantID, scopeAll, filter, scopes...)
	offset, _ := paginate(page, pageSize)
	limit := pageSize
	if limit <= 0 {
		limit = 20
	}
	if limit > 10000 {
		limit = 10000
	}
	var scanned []struct {
		SessionID            string              `gorm:"column:session_id"`
		UserID               string              `gorm:"column:user_id"`
		AppType              string              `gorm:"column:app_type"`
		AppID                string              `gorm:"column:app_id"`
		FirstAt              conversationOpsTime `gorm:"column:first_at"`
		LastAt               conversationOpsTime `gorm:"column:last_at"`
		Turns                int64               `gorm:"column:turns"`
		Completed            int64               `gorm:"column:completed"`
		NoAnswer             int64               `gorm:"column:no_answer"`
		Failed               int64               `gorm:"column:failed"`
		LegacyOwnerTurns     int64               `gorm:"column:legacy_owner_turns"`
		Citations            int64               `gorm:"column:citations"`
		TokensIn             int64               `gorm:"column:tokens_in"`
		TokensOut            int64               `gorm:"column:tokens_out"`
		AvgDurationMs        float64             `gorm:"column:avg_duration_ms"`
		RetrievedComplete    int64               `gorm:"column:retrieved_complete"`
		RetrievedPartial     int64               `gorm:"column:retrieved_partial"`
		RetrievedUnknown     int64               `gorm:"column:retrieved_unknown"`
		CitedComplete        int64               `gorm:"column:cited_complete"`
		CitedPartial         int64               `gorm:"column:cited_partial"`
		CitedUnknown         int64               `gorm:"column:cited_unknown"`
		MissingDatasetEvents int64               `gorm:"column:missing_dataset_events"`
	}
	err := q.Select(`
		session_id AS session_id,
		COALESCE(MAX(CASE WHEN attribution_source = ? THEN user_id ELSE '' END), '') AS user_id,
		MAX(app_type) AS app_type,
		MAX(app_id) AS app_id,
		MIN(created_at) AS first_at,
		MAX(created_at) AS last_at,
		COUNT(*) AS turns,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS completed,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS no_answer,
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS failed,
		SUM(CASE WHEN attribution_source = ? THEN 0 ELSE 1 END) AS legacy_owner_turns,
		COALESCE(SUM(citations_count), 0) AS citations,
		COALESCE(SUM(tokens_in), 0) AS tokens_in,
		COALESCE(SUM(tokens_out), 0) AS tokens_out,
		COALESCE(AVG(duration_ms), 0) AS avg_duration_ms,
		SUM(CASE WHEN COALESCE(retrieved_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS retrieved_complete,
		SUM(CASE WHEN COALESCE(retrieved_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS retrieved_partial,
		SUM(CASE WHEN COALESCE(retrieved_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS retrieved_unknown,
		SUM(CASE WHEN COALESCE(cited_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS cited_complete,
		SUM(CASE WHEN COALESCE(cited_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS cited_partial,
		SUM(CASE WHEN COALESCE(cited_attribution_completeness, 'unknown') = ? THEN 1 ELSE 0 END) AS cited_unknown,
		SUM(CASE WHEN COALESCE(retrieved_attribution_completeness, 'unknown') <> ? OR COALESCE(retrieved_dataset_ids_json, '') = '' THEN 1 ELSE 0 END) AS missing_dataset_events
	`, model.AttributionSourceActor,
		model.KnowledgeOpsCompleted, model.KnowledgeOpsNoAnswer, model.KnowledgeOpsFailed,
		model.AttributionSourceActor,
		model.AttributionCompletenessComplete, model.AttributionCompletenessPartial, model.AttributionCompletenessUnknown,
		model.AttributionCompletenessComplete, model.AttributionCompletenessPartial, model.AttributionCompletenessUnknown,
		model.AttributionCompletenessComplete).
		Group("session_id").Order("last_at DESC, session_id DESC").
		Offset(offset).Limit(limit).Scan(&scanned).Error
	if err != nil {
		return nil, 0, err
	}
	rows := make([]model.ConversationOpsSession, 0, len(scanned))
	for _, item := range scanned {
		rows = append(rows, model.ConversationOpsSession{
			SessionID: item.SessionID, UserID: item.UserID, AppType: item.AppType, AppID: item.AppID,
			FirstAt: item.FirstAt.Time, LastAt: item.LastAt.Time, Turns: item.Turns,
			Completed: item.Completed, NoAnswer: item.NoAnswer, Failed: item.Failed,
			LegacyOwnerTurns: item.LegacyOwnerTurns, Citations: item.Citations,
			TokensIn: item.TokensIn, TokensOut: item.TokensOut, AvgDurationMs: item.AvgDurationMs,
			RetrievedComplete: item.RetrievedComplete, RetrievedPartial: item.RetrievedPartial,
			RetrievedUnknown: item.RetrievedUnknown, CitedComplete: item.CitedComplete,
			CitedPartial: item.CitedPartial, CitedUnknown: item.CitedUnknown,
			MissingDatasetEvents: item.MissingDatasetEvents,
		})
	}
	return rows, total, nil
}

func (s *store) ListConversationOpsSessionTurns(
	ctx context.Context, tenantID string, scopeAll bool,
	sessionID string, filter model.ConversationOpsFilter, scopes ...KnowledgeOpsDataScope,
) ([]model.ConversationOpsTurn, error) {
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).
		Where("session_id = ?", sessionID)
	q = applyConversationOpsEventFilters(q, "", tenantID, scopeAll, filter, scopes)
	var scanned []struct {
		ID                               string    `gorm:"column:id"`
		RequestID                        string    `gorm:"column:request_id"`
		UserID                           string    `gorm:"column:user_id"`
		AttributionSource                string    `gorm:"column:attribution_source"`
		AppType                          string    `gorm:"column:app_type"`
		AppID                            string    `gorm:"column:app_id"`
		Status                           string    `gorm:"column:status"`
		CitationsCount                   int       `gorm:"column:citations_count"`
		DurationMs                       int64     `gorm:"column:duration_ms"`
		TokensIn                         int64     `gorm:"column:tokens_in"`
		TokensOut                        int64     `gorm:"column:tokens_out"`
		FeedbackRating                   string    `gorm:"column:feedback_rating"`
		CreatedAt                        time.Time `gorm:"column:created_at"`
		RetrievedAttributionCompleteness string    `gorm:"column:retrieved_attribution_completeness"`
		CitedAttributionCompleteness     string    `gorm:"column:cited_attribution_completeness"`
		HasRetrievedDatasetSet           int64     `gorm:"column:has_retrieved_dataset_set"`
	}
	err := q.Select(`
		id AS id,
		request_id AS request_id,
		CASE WHEN attribution_source = ? THEN user_id ELSE '' END AS user_id,
		attribution_source AS attribution_source,
		app_type AS app_type,
		app_id AS app_id,
		status AS status,
		citations_count AS citations_count,
		duration_ms AS duration_ms,
		tokens_in AS tokens_in,
		tokens_out AS tokens_out,
		feedback_rating AS feedback_rating,
		created_at AS created_at,
		COALESCE(retrieved_attribution_completeness, 'unknown') AS retrieved_attribution_completeness,
		COALESCE(cited_attribution_completeness, 'unknown') AS cited_attribution_completeness,
		CASE WHEN COALESCE(retrieved_dataset_ids_json, '') = '' THEN 0 ELSE 1 END AS has_retrieved_dataset_set
	`, model.AttributionSourceActor).Order("created_at ASC, id ASC").Limit(2000).Scan(&scanned).Error
	if err != nil {
		return nil, err
	}
	rows := make([]model.ConversationOpsTurn, 0, len(scanned))
	for _, item := range scanned {
		rows = append(rows, model.ConversationOpsTurn{
			ID: item.ID, RequestID: item.RequestID, UserID: item.UserID,
			AttributionSource: item.AttributionSource, AppType: item.AppType, AppID: item.AppID,
			Status: item.Status, CitationsCount: item.CitationsCount, DurationMs: item.DurationMs,
			TokensIn: item.TokensIn, TokensOut: item.TokensOut, FeedbackRating: item.FeedbackRating,
			CreatedAt:                        item.CreatedAt,
			RetrievedAttributionCompleteness: item.RetrievedAttributionCompleteness,
			CitedAttributionCompleteness:     item.CitedAttributionCompleteness,
			HasRetrievedDatasetSet:           item.HasRetrievedDatasetSet != 0,
		})
	}
	return rows, nil
}
