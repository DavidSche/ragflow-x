package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const conversationOpsLegacyNotice = "legacy_owner_turns are rows written before actor attribution (DS-21); they stay in totals but are excluded from active_users and per-user metrics."

// ConversationOpsDashboard is the metadata-only response of GET
// /conversation-ops/summary. It carries KPIs, the daily trend and cited
// datasets — never conversation text.
type ConversationOpsDashboard struct {
	DateFrom              string                            `json:"date_from"`
	DateTo                string                            `json:"date_to"`
	MetadataOnly          bool                              `json:"metadata_only"`
	Summary               model.ConversationOpsSummary      `json:"summary"`
	Trend                 []model.ConversationOpsTrendPoint `json:"trend"`
	TopDatasets           []model.ConversationOpsTopDataset `json:"top_datasets"`
	ByUser                []model.ConversationOpsUser       `json:"by_user"`
	LegacyAttributionNote string                            `json:"legacy_attribution_note"`
}

// ConversationOpsSessionDetail is the metadata-only session drill-down.
type ConversationOpsSessionDetail struct {
	MetadataOnly bool                         `json:"metadata_only"`
	Session      model.ConversationOpsSession `json:"session"`
	Turns        []model.ConversationOpsTurn  `json:"turns"`
}

func conversationOpsRange(filter model.ConversationOpsFilter, now time.Time) (model.ConversationOpsFilter, time.Time, time.Time, error) {
	now = now.UTC()
	toDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	fromDay := toDay.AddDate(0, 0, -13)
	rawFrom := strings.TrimSpace(filter.DateFrom)
	rawTo := strings.TrimSpace(filter.DateTo)
	if rawFrom == "" {
		rawFrom = fromDay.Format("2006-01-02")
	}
	if rawTo == "" {
		rawTo = toDay.Format("2006-01-02")
	}
	from, okFrom := parseConversationOpsDate(rawFrom)
	to, okTo := parseConversationOpsDate(rawTo)
	if !okFrom || !okTo {
		return filter, time.Time{}, time.Time{}, httperr.BadRequest(40000, "date_from and date_to must be YYYY-MM-DD or RFC3339")
	}
	if to.Before(from) {
		return filter, time.Time{}, time.Time{}, httperr.BadRequest(40000, "date_from must not be after date_to")
	}
	if !strings.Contains(rawTo, "T") {
		to = to.AddDate(0, 0, 1)
	}
	if to.Sub(from) > 367*24*time.Hour {
		return filter, time.Time{}, time.Time{}, httperr.BadRequest(40000, "date range must be at most 366 days")
	}
	filter.DateFrom = rawFrom
	filter.DateTo = rawTo
	return filter, from, to, nil
}

func parseConversationOpsDate(raw string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func normalizeConversationOpsFilter(filter model.ConversationOpsFilter) model.ConversationOpsFilter {
	filter.AppType = strings.TrimSpace(filter.AppType)
	filter.AppID = strings.TrimSpace(filter.AppID)
	filter.UserID = strings.TrimSpace(filter.UserID)
	filter.Status = strings.TrimSpace(filter.Status)
	filter.DatasetID = strings.TrimSpace(filter.DatasetID)
	filter.Session = strings.TrimSpace(filter.Session)
	return filter
}

func (s *Service) conversationOpsScopedFilter(
	ctx context.Context, tenantID, actorID string, scopeAll bool, filter model.ConversationOpsFilter,
) (model.ConversationOpsFilter, error) {
	filter = normalizeConversationOpsFilter(filter)
	datasetID, err := s.normalizeKnowledgeOpsDatasetFilter(ctx, tenantID, actorID, scopeAll, filter.DatasetID)
	if err != nil {
		return filter, err
	}
	filter.DatasetID = datasetID
	return filter, nil
}

func intersectConversationOpsDatasetScope(scope *repository.KnowledgeOpsDataScope, datasetID string) {
	if scope == nil || datasetID == "" {
		return
	}
	for _, visible := range scope.DatasetIDs {
		if visible == datasetID {
			return
		}
	}
	scope.DatasetIDs = []string{}
}

// ConversationOpsSummary builds the metadata-only dashboard.
func (s *Service) ConversationOpsSummary(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, actorID string,
) (*ConversationOpsDashboard, error) {
	scoped, err := s.conversationOpsScopedFilter(ctx, tenantID, actorID, scopeAll, filter)
	if err != nil {
		return nil, err
	}
	filter, from, to, err := conversationOpsRange(scoped, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	dataScope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, err
	}
	intersectConversationOpsDatasetScope(dataScope, filter.DatasetID)
	scopes := knowledgeOpsScopes(dataScope)
	summary, err := s.Store.ConversationOpsSummary(ctx, tenantID, scopeAll, filter, scopes...)
	if err != nil {
		return nil, httperr.Internal("load conversation summary failed")
	}
	if summary == nil {
		summary = &model.ConversationOpsSummary{}
	}
	points, err := s.Store.ConversationOpsTrend(ctx, tenantID, scopeAll, filter, scopes...)
	if err != nil {
		return nil, httperr.Internal("load conversation trend failed")
	}
	top, err := s.Store.ConversationOpsTopDatasets(ctx, tenantID, scopeAll, filter, 10, scopes...)
	if err != nil {
		return nil, httperr.Internal("load conversation top datasets failed")
	}
	if top == nil {
		top = []model.ConversationOpsTopDataset{}
	}
	for index := range top {
		linkTenant := top[index].TenantID
		if linkTenant == "" {
			linkTenant = tenantID
		}
		link, linkErr := s.Store.GetDatasetLink(ctx, linkTenant, top[index].DatasetID)
		if linkErr == nil && link != nil {
			top[index].DatasetName = link.Name
			top[index].DatasetExists = true
		}
	}
	users, err := s.Store.ConversationOpsUsers(ctx, tenantID, scopeAll, filter, 20, scopes...)
	if err != nil {
		return nil, httperr.Internal("load conversation users failed")
	}
	if users == nil {
		users = []model.ConversationOpsUser{}
	}
	trend := fillConversationOpsTrend(points, from, to)
	return &ConversationOpsDashboard{
		DateFrom: filter.DateFrom, DateTo: filter.DateTo,
		MetadataOnly:          true,
		Summary:               *summary,
		Trend:                 trend,
		TopDatasets:           top,
		ByUser:                users,
		LegacyAttributionNote: conversationOpsLegacyNotice,
	}, nil
}

func fillConversationOpsTrend(points []model.ConversationOpsTrendPoint, from, to time.Time) []model.ConversationOpsTrendPoint {
	byDate := make(map[string]model.ConversationOpsTrendPoint, len(points))
	for _, point := range points {
		byDate[point.Date] = point
	}
	out := make([]model.ConversationOpsTrendPoint, 0)
	for day := from.UTC(); day.Before(to.UTC()); day = day.AddDate(0, 0, 1) {
		key := day.Format("2006-01-02")
		point, ok := byDate[key]
		if !ok {
			point = model.ConversationOpsTrendPoint{Date: key}
		}
		out = append(out, point)
	}
	return out
}

// ConversationOpsSessions lists metadata-only session rows with pagination.
func (s *Service) ConversationOpsSessions(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, page, pageSize int, actorID string,
) ([]model.ConversationOpsSession, int64, int, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	scoped, err := s.conversationOpsScopedFilter(ctx, tenantID, actorID, scopeAll, filter)
	if err != nil {
		return nil, 0, page, pageSize, err
	}
	filter, _, _, err = conversationOpsRange(scoped, time.Now().UTC())
	if err != nil {
		return nil, 0, page, pageSize, err
	}
	dataScope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, 0, page, pageSize, err
	}
	intersectConversationOpsDatasetScope(dataScope, filter.DatasetID)
	rows, total, err := s.Store.ListConversationOpsSessions(ctx, tenantID, scopeAll, filter, page, pageSize, knowledgeOpsScopes(dataScope)...)
	if err != nil {
		return nil, 0, page, pageSize, httperr.Internal("list conversation sessions failed")
	}
	if rows == nil {
		rows = []model.ConversationOpsSession{}
	}
	return rows, total, page, pageSize, nil
}

// ConversationOpsSessionDetail returns metadata-only turns for one session.
// A session invisible under DataScope is reported as not found so existence
// outside the caller's scope is not disclosed.
func (s *Service) ConversationOpsSessionDetail(
	ctx context.Context, tenantID string, scopeAll bool, sessionID string,
	filter model.ConversationOpsFilter, actorID string,
) (*ConversationOpsSessionDetail, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, httperr.BadRequest(40000, "session id is required")
	}
	scoped, err := s.conversationOpsScopedFilter(ctx, tenantID, actorID, scopeAll, filter)
	if err != nil {
		return nil, err
	}
	filter, _, _, err = conversationOpsRange(scoped, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	dataScope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, err
	}
	intersectConversationOpsDatasetScope(dataScope, filter.DatasetID)
	turns, err := s.Store.ListConversationOpsSessionTurns(ctx, tenantID, scopeAll, sessionID, filter, knowledgeOpsScopes(dataScope)...)
	if err != nil {
		return nil, httperr.Internal("load conversation session failed")
	}
	if len(turns) == 0 {
		return nil, httperr.NotFound("session not found")
	}
	session := model.ConversationOpsSession{
		SessionID: sessionID, AppType: turns[0].AppType, AppID: turns[0].AppID,
		FirstAt: turns[0].CreatedAt, LastAt: turns[len(turns)-1].CreatedAt,
	}
	durationTotal := int64(0)
	for _, turn := range turns {
		if session.UserID == "" && turn.AttributionSource == model.AttributionSourceActor {
			session.UserID = turn.UserID
		}
		if turn.AttributionSource != model.AttributionSourceActor {
			session.LegacyOwnerTurns++
		}
		switch turn.Status {
		case model.KnowledgeOpsCompleted:
			session.Completed++
		case model.KnowledgeOpsNoAnswer:
			session.NoAnswer++
		case model.KnowledgeOpsFailed:
			session.Failed++
		}
		session.Turns++
		session.Citations += int64(turn.CitationsCount)
		session.TokensIn += turn.TokensIn
		session.TokensOut += turn.TokensOut
		durationTotal += turn.DurationMs
		switch normalizeAttributionCompleteness(turn.RetrievedAttributionCompleteness) {
		case model.AttributionCompletenessComplete:
			session.RetrievedComplete++
		case model.AttributionCompletenessPartial:
			session.RetrievedPartial++
		default:
			session.RetrievedUnknown++
		}
		switch normalizeAttributionCompleteness(turn.CitedAttributionCompleteness) {
		case model.AttributionCompletenessComplete:
			session.CitedComplete++
		case model.AttributionCompletenessPartial:
			session.CitedPartial++
		default:
			session.CitedUnknown++
		}
		if normalizeAttributionCompleteness(turn.RetrievedAttributionCompleteness) != model.AttributionCompletenessComplete || !turn.HasRetrievedDatasetSet {
			session.MissingDatasetEvents++
		}
		if turn.CreatedAt.Before(session.FirstAt) {
			session.FirstAt = turn.CreatedAt
		}
		if turn.CreatedAt.After(session.LastAt) {
			session.LastAt = turn.CreatedAt
		}
	}
	if session.Turns > 0 {
		session.AvgDurationMs = float64(durationTotal) / float64(session.Turns)
	}
	return &ConversationOpsSessionDetail{MetadataOnly: true, Session: session, Turns: turns}, nil
}

// ExportConversationOpsSessions builds a UTF-8 CSV of metadata-only session
// rows. Cells are sanitized against spreadsheet formula injection.
func (s *Service) ExportConversationOpsSessions(
	ctx context.Context, tenantID string, scopeAll bool,
	filter model.ConversationOpsFilter, actorID string,
) (int, []byte, error) {
	scoped, err := s.conversationOpsScopedFilter(ctx, tenantID, actorID, scopeAll, filter)
	if err != nil {
		return 0, nil, err
	}
	filter, _, _, err = conversationOpsRange(scoped, time.Now().UTC())
	if err != nil {
		return 0, nil, err
	}
	dataScope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return 0, nil, err
	}
	intersectConversationOpsDatasetScope(dataScope, filter.DatasetID)
	rows, _, err := s.Store.ListConversationOpsSessions(ctx, tenantID, scopeAll, filter, 1, 10000, knowledgeOpsScopes(dataScope)...)
	if err != nil {
		return 0, nil, httperr.Internal("export conversation sessions failed")
	}
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	header := []string{
		"session_id", "user_id", "app_type", "app_id", "first_at", "last_at",
		"turns", "completed", "no_answer", "failed", "legacy_owner_turns",
		"citations", "tokens_in", "tokens_out", "avg_duration_ms",
		"retrieved_complete", "retrieved_partial", "retrieved_unknown",
		"cited_complete", "cited_partial", "cited_unknown", "missing_dataset_events",
	}
	if err := writer.Write(header); err != nil {
		return 0, nil, httperr.Internal("export conversation sessions failed")
	}
	for _, row := range rows {
		record := []string{
			sanitizeCSVCell(row.SessionID), sanitizeCSVCell(row.UserID),
			sanitizeCSVCell(row.AppType), sanitizeCSVCell(row.AppID),
			row.FirstAt.UTC().Format(time.RFC3339), row.LastAt.UTC().Format(time.RFC3339),
			strconv.FormatInt(row.Turns, 10), strconv.FormatInt(row.Completed, 10),
			strconv.FormatInt(row.NoAnswer, 10), strconv.FormatInt(row.Failed, 10),
			strconv.FormatInt(row.LegacyOwnerTurns, 10), strconv.FormatInt(row.Citations, 10),
			strconv.FormatInt(row.TokensIn, 10), strconv.FormatInt(row.TokensOut, 10),
			strconv.FormatFloat(row.AvgDurationMs, 'f', 2, 64),
			strconv.FormatInt(row.RetrievedComplete, 10), strconv.FormatInt(row.RetrievedPartial, 10),
			strconv.FormatInt(row.RetrievedUnknown, 10), strconv.FormatInt(row.CitedComplete, 10),
			strconv.FormatInt(row.CitedPartial, 10), strconv.FormatInt(row.CitedUnknown, 10),
			strconv.FormatInt(row.MissingDatasetEvents, 10),
		}
		if err := writer.Write(record); err != nil {
			return 0, nil, httperr.Internal("export conversation sessions failed")
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return 0, nil, httperr.Internal("export conversation sessions failed")
	}
	return len(rows), buf.Bytes(), nil
}
