package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Weekly human quality sampling — TASK-e3-phase2 (doc/develop/432 §4.3).
//
// Each tenant's previous completed UTC ISO week is sampled from real turns in
// rgx_knowledge_ops_event in a fixed priority order: negative feedback, abnormal
// turn (no_answer/failed/no citations/abstain reason), a citation touching a
// restricted-or-higher dataset, then a deterministic seeded random fill. A turn
// (tenant + request_id) is never sampled twice. The batch row is idempotent per
// (tenant, period_start), so a rerun tops the same batch up to its quota.
const qualitySamplingDefaultQuota = 20

type QualitySamplingSettings struct {
	Enabled            bool
	SamplePerWeek      int
	SweepIntervalHours int
}

func qualitySamplingSettingsFromSnapshot(snapshot map[string]interface{}) QualitySamplingSettings {
	snapshot = withDefaultSettingGroups(snapshot)
	settings := QualitySamplingSettings{
		SamplePerWeek:      settingNumber(snapshot, "knowledge_sampling", "sample_per_week", qualitySamplingDefaultQuota),
		SweepIntervalHours: settingNumber(snapshot, "knowledge_sampling", "sweep_interval_hours", 6),
	}
	if group := settingGroup(snapshot, "knowledge_sampling"); group != nil {
		if v, ok := group["enabled"].(bool); ok {
			settings.Enabled = v
		}
	}
	return settings
}

func (s *Service) qualitySamplingSettingsOf(ctx context.Context) (QualitySamplingSettings, error) {
	revision, err := s.Store.GetCurrentSettingRevision(ctx)
	if err != nil {
		return QualitySamplingSettings{}, err
	}
	var snapshot map[string]interface{}
	if revision == nil {
		snapshot = defaultSystemSettingsSnapshot()
	} else if err := json.Unmarshal([]byte(revision.SnapshotJSON), &snapshot); err != nil {
		return QualitySamplingSettings{}, httperr.Internal("invalid system settings snapshot")
	}
	return qualitySamplingSettingsFromSnapshot(snapshot), nil
}

func qualitySensitivityRank(raw string) int {
	normalized, _ := normalizeSensitivity(raw)
	if rank, ok := model.CanonicalSensitivityRank(normalized); ok {
		return rank
	}
	return 4 // fail-closed: unknown sensitivity behaves as top_secret
}

// RunQualitySampling samples or tops up one tenant's batch for the previous
// completed ISO week. manual = true bypasses the `enabled` switch but still uses
// the configured quota; the scheduler passes manual = false.
func (s *Service) RunQualitySampling(ctx context.Context, tenantID, actorID string, manual bool) (*model.QualitySampleBatch, *QualitySamplingRunResult, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, nil, httperr.BadRequest(40000, "tenant is required for quality sampling")
	}
	settings, err := s.qualitySamplingSettingsOf(ctx)
	if err != nil {
		return nil, nil, err
	}
	if !manual && !settings.Enabled {
		return nil, nil, httperr.BadRequest(40000, "quality sampling is not enabled for this tenant")
	}
	periodStart, from, to := chatCitationAuditWindow(time.Now().UTC())
	now := time.Now().UTC()
	triggeredBy := "scheduler"
	if manual {
		triggeredBy = "manual"
	}
	batch := &model.QualitySampleBatch{
		ID: id.New(), TenantID: tenantID, PeriodStart: periodStart,
		PeriodEnd: to.Format("2006-01-02"), Quota: settings.SamplePerWeek,
		TriggeredBy: triggeredBy, CreatedBy: actorID, CreatedAt: now, UpdatedAt: now,
	}
	_, batch, err = s.Store.CreateQualitySampleBatchIfAbsent(ctx, batch)
	if err != nil {
		return nil, nil, err
	}
	if batch == nil {
		return nil, nil, httperr.Internal("quality sample batch not found after creation")
	}
	if batch.Quota < 1 {
		batch.Quota = settings.SamplePerWeek
	}
	result := &QualitySamplingRunResult{BatchID: batch.ID, PeriodStart: periodStart, Quota: batch.Quota}

	already, err := s.Store.ListSampledRequestIDs(ctx, tenantID, periodStart)
	if err != nil {
		return nil, nil, err
	}
	existingInBatch := make(map[string]bool, len(already))
	for requestID := range already {
		existingInBatch[requestID] = true
	}
	need := batch.Quota - len(existingInBatch)
	if need > 0 {
		candidates, err := s.Store.ListQualitySamplingCandidates(ctx, tenantID, from, to, 5000)
		if err != nil {
			return nil, nil, err
		}
		selected, err := s.pickQualitySampleCandidates(ctx, tenantID, periodStart, candidates, already, need)
		if err != nil {
			return nil, nil, err
		}
		for _, pick := range selected {
			item := &model.QualitySampleItem{
				ID: id.New(), TenantID: tenantID, BatchID: batch.ID, PeriodStart: periodStart,
				RequestID: pick.event.RequestID, EventID: pick.event.ID, UserID: pick.event.UserID,
				AppType: pick.event.AppType, AppID: pick.event.AppID, SessionID: pick.event.SessionID,
				Question: pick.event.Question, AnswerExcerpt: pick.event.AnswerExcerpt,
				TurnStatus: pick.event.Status, CitationsCount: pick.event.CitationsCount,
				Tier: pick.tier, MaxSensitivity: pick.maxSensitivity, SnapshotID: pick.snapshotID,
				ReviewStatus: model.QualitySampleStatusPending, CreatedAt: now, UpdatedAt: now,
			}
			created, err := s.Store.CreateQualitySampleItemIfAbsent(ctx, item)
			if err != nil {
				return nil, nil, err
			}
			if created {
				result.Added++
				existingInBatch[item.RequestID] = true
			}
		}
	}
	if err := s.Store.UpdateQualitySampleBatchCounts(ctx, tenantID, batch.ID, len(existingInBatch)); err != nil {
		return nil, nil, err
	}
	batch.SampledCount = len(existingInBatch)
	batch.UpdatedAt = now
	if manual {
		_ = s.RecordAudit(ctx, &model.AuditLog{
			TenantID: tenantID, UserID: actorID, Action: "quality_sample.run",
			Resource: "knowledge-ops", ResourceID: batch.ID, Result: "SUCCESS",
			DetailJSON: lifecycleAuditDetail(map[string]interface{}{
				"period_start": periodStart, "quota": batch.Quota,
				"sampled_count": batch.SampledCount, "added": result.Added,
			}),
		})
	}
	return batch, result, nil
}

type QualitySamplingRunResult struct {
	BatchID     string `json:"batch_id"`
	PeriodStart string `json:"period_start"`
	Quota       int    `json:"quota"`
	Added       int    `json:"added"`
}

type qualitySamplePick struct {
	event          model.KnowledgeOpsEvent
	tier           string
	maxSensitivity string
	snapshotID     string
	sortKey        string
}

func qualitySampleSeed(tenantID, periodStart, requestID string) string {
	sum := sha256.Sum256([]byte("quality_sampling|" + tenantID + "|" + periodStart + "|" + requestID))
	return hex.EncodeToString(sum[:])
}

func (s *Service) pickQualitySampleCandidates(
	ctx context.Context, tenantID, periodStart string,
	candidates []model.KnowledgeOpsEvent, already map[string]bool, need int,
) ([]qualitySamplePick, error) {
	if need <= 0 {
		return nil, nil
	}
	filtered := make([]model.KnowledgeOpsEvent, 0, len(candidates))
	requestIDs := make([]string, 0, len(candidates))
	for _, ev := range candidates {
		if ev.RequestID == "" || already[ev.RequestID] {
			continue
		}
		filtered = append(filtered, ev)
		requestIDs = append(requestIDs, ev.RequestID)
	}
	if len(filtered) == 0 {
		return nil, nil
	}
	snapshots, err := s.Store.AnswerSnapshotsForRequests(ctx, tenantID, requestIDs)
	if err != nil {
		return nil, err
	}
	datasetIDSet := map[string]bool{}
	citationsByRequest := map[string][]model.AnswerCitation{}
	for requestID, snapshot := range snapshots {
		if snapshot == nil || strings.TrimSpace(snapshot.CitationsJSON) == "" {
			continue
		}
		var citations []model.AnswerCitation
		if err := json.Unmarshal([]byte(snapshot.CitationsJSON), &citations); err != nil {
			continue
		}
		citationsByRequest[requestID] = citations
		for _, c := range citations {
			if c.DatasetID != "" {
				datasetIDSet[c.DatasetID] = true
			}
		}
	}
	datasetIDs := make([]string, 0, len(datasetIDSet))
	for ds := range datasetIDSet {
		datasetIDs = append(datasetIDs, ds)
	}
	sensitivities, err := s.Store.DatasetSensitivities(ctx, tenantID, datasetIDs)
	if err != nil {
		return nil, err
	}
	picks := make([]qualitySamplePick, 0, len(filtered))
	for _, ev := range filtered {
		pick := qualitySamplePick{event: ev, sortKey: qualitySampleSeed(tenantID, periodStart, ev.RequestID)}
		highest := ""
		highestRank := -1
		for _, c := range citationsByRequest[ev.RequestID] {
			if c.DatasetID == "" {
				continue
			}
			raw, ok := sensitivities[c.DatasetID]
			if !ok || strings.TrimSpace(raw) == "" {
				raw = model.SensitivityTopSecret // fail-closed unknown dataset
			}
			rank := qualitySensitivityRank(raw)
			if rank > highestRank {
				highestRank = rank
				highest, _ = normalizeSensitivity(raw)
			}
		}
		if snap, ok := snapshots[ev.RequestID]; ok && snap != nil {
			pick.snapshotID = snap.ID
		}
		pick.maxSensitivity = highest
		switch {
		case ev.FeedbackRating == model.FeedbackNegative:
			pick.tier = model.QualitySampleTierNegative
		case ev.Status == model.KnowledgeOpsNoAnswer || ev.Status == model.KnowledgeOpsFailed ||
			ev.CitationsCount == 0 || strings.TrimSpace(ev.AbstainReason) != "":
			pick.tier = model.QualitySampleTierAbnormal
		case highestRank >= 2:
			pick.tier = model.QualitySampleTierSensitive
		default:
			pick.tier = model.QualitySampleTierRandom
		}
		picks = append(picks, pick)
	}
	tierRank := map[string]int{
		model.QualitySampleTierNegative: 1, model.QualitySampleTierAbnormal: 2,
		model.QualitySampleTierSensitive: 3, model.QualitySampleTierRandom: 4,
	}
	sort.SliceStable(picks, func(i, j int) bool {
		ri, rj := tierRank[picks[i].tier], tierRank[picks[j].tier]
		if ri != rj {
			return ri < rj
		}
		if picks[i].tier == model.QualitySampleTierRandom {
			return picks[i].sortKey < picks[j].sortKey
		}
		if !picks[i].event.CreatedAt.Equal(picks[j].event.CreatedAt) {
			return picks[i].event.CreatedAt.Before(picks[j].event.CreatedAt)
		}
		return picks[i].event.RequestID < picks[j].event.RequestID
	})
	if len(picks) > need {
		picks = picks[:need]
	}
	return picks, nil
}

func (s *Service) qualitySampleActorScope(ctx context.Context, tenantID, actorID string) (*repository.KnowledgeOpsDataScope, error) {
	if strings.TrimSpace(actorID) == "" {
		return nil, nil
	}
	return s.knowledgeOpsDataScopeForActorWithFlag(ctx, tenantID, actorID,
		s.KnowledgeOpsScopeAll(ctx, actorID), true)
}

// ListQualitySampleBatches returns the tenant's batches newest first. A scoped
// business caller only sees batches that contain at least one in-scope item,
// and the filter is applied before count/pagination.
func (s *Service) ListQualitySampleBatches(ctx context.Context, tenantID string, page, pageSize int, actorIDs ...string) ([]model.QualitySampleBatch, int64, error) {
	scope, err := s.qualitySampleActorScope(ctx, tenantID, knowledgeOpsActorID(actorIDs))
	if err != nil {
		return nil, 0, err
	}
	return s.Store.ListQualitySampleBatches(ctx, tenantID, page, pageSize, knowledgeOpsScopes(scope)...)
}

// GetQualitySampleBatch returns one batch or NotFound.
func (s *Service) GetQualitySampleBatch(ctx context.Context, tenantID, batchID string, actorIDs ...string) (*model.QualitySampleBatch, error) {
	scope, err := s.qualitySampleActorScope(ctx, tenantID, knowledgeOpsActorID(actorIDs))
	if err != nil {
		return nil, err
	}
	batch, err := s.Store.GetQualitySampleBatch(ctx, tenantID, batchID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	if batch == nil {
		return nil, httperr.NotFound("quality sample batch not found")
	}
	return batch, nil
}

// ListQualitySampleItems returns the items of one batch, filtered by the
// caller's DataScope before pagination.
func (s *Service) ListQualitySampleItems(ctx context.Context, tenantID, batchID, reviewStatus string, page, pageSize int, actorIDs ...string) ([]model.QualitySampleItem, int64, error) {
	actorID := knowledgeOpsActorID(actorIDs)
	scope, err := s.qualitySampleActorScope(ctx, tenantID, actorID)
	if err != nil {
		return nil, 0, err
	}
	batch, err := s.Store.GetQualitySampleBatch(ctx, tenantID, batchID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, 0, err
	}
	if batch == nil {
		return nil, 0, httperr.NotFound("quality sample batch not found")
	}
	items, total, err := s.Store.ListQualitySampleItems(ctx, tenantID, batchID, repository.QualitySampleItemFilter{
		ReviewStatus: reviewStatus, Page: page, PageSize: pageSize,
	}, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, 0, err
	}
	if actorID != "" {
		if s.KnowledgeOpsContentAccess(ctx, actorID) {
			s.auditKnowledgeOpsContentRead(ctx, tenantID, actorID, "quality_sample.items.list", batchID, map[string]interface{}{
				"review_status": reviewStatus, "page": page, "page_size": pageSize,
				"scope_all": s.KnowledgeOpsScopeAll(ctx, actorID),
			})
		} else {
			for index := range items {
				redactQualitySampleItemForSummary(&items[index])
			}
		}
	}
	return items, total, nil
}

func (s *Service) finalizeQualitySampleItemForActor(ctx context.Context, actorID string, item *model.QualitySampleItem) *model.QualitySampleItem {
	if item != nil && strings.TrimSpace(actorID) != "" && !s.KnowledgeOpsContentAccess(ctx, actorID) {
		redactQualitySampleItemForSummary(item)
	}
	return item
}

// ReviewQualitySampleItem records pass/issue with attribution and note.
func (s *Service) ReviewQualitySampleItem(ctx context.Context, tenantID, actorID, itemID string, input QualitySampleReviewInput) (*model.QualitySampleItem, error) {
	scope, err := s.qualitySampleActorScope(ctx, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	item, err := s.Store.GetQualitySampleItem(ctx, tenantID, itemID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, httperr.NotFound("quality sample item not found")
	}
	status := strings.TrimSpace(input.Status)
	if status != model.QualitySampleStatusPassed && status != model.QualitySampleStatusIssue {
		return nil, httperr.BadRequest(40090, "review status must be passed or issue")
	}
	attribution := strings.TrimSpace(input.Attribution)
	if status == model.QualitySampleStatusIssue {
		switch attribution {
		case model.SampleAttributionKnowledge, model.SampleAttributionRetrieval, model.SampleAttributionGeneration:
		default:
			return nil, httperr.BadRequest(40090, "issue attribution must be knowledge, retrieval or generation")
		}
	} else {
		attribution = ""
	}
	note := truncateKnowledgeText(input.Note, 1024)
	now := time.Now().UTC()
	updated, err := s.Store.UpdateQualitySampleItemReview(ctx, tenantID, itemID, status, attribution, note, actorID, now)
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, httperr.NotFound("quality sample item not found")
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "quality_sample.review",
		Resource: "knowledge-ops", ResourceID: itemID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"status": status, "attribution": attribution,
		}),
	})
	result, err := s.Store.GetQualitySampleItem(ctx, tenantID, itemID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	return s.finalizeQualitySampleItemForActor(ctx, actorID, result), nil
}

type QualitySampleReviewInput struct {
	Status      string `json:"status"`
	Attribution string `json:"attribution"`
	Note        string `json:"note"`
}

// AssignQualitySampleItem assigns an item to an active tenant user and emits a
// site notification (quality.sample_assigned) to that user.
func (s *Service) AssignQualitySampleItem(ctx context.Context, tenantID, actorID, itemID, assigneeID string) (*model.QualitySampleItem, error) {
	scope, err := s.qualitySampleActorScope(ctx, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	item, err := s.Store.GetQualitySampleItem(ctx, tenantID, itemID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, httperr.NotFound("quality sample item not found")
	}
	assigneeID = strings.TrimSpace(assigneeID)
	if assigneeID == "" {
		return nil, httperr.BadRequest(40090, "assignee_id is required")
	}
	user, err := s.Store.GetUser(ctx, assigneeID)
	if err != nil {
		return nil, err
	}
	if user == nil || user.TenantID != tenantID || user.Status != "active" {
		return nil, httperr.BadRequest(40090, "assignee must be an active user of the tenant")
	}
	now := time.Now().UTC()
	updated, err := s.Store.AssignQualitySampleItem(ctx, tenantID, itemID, assigneeID, actorID, now)
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, httperr.NotFound("quality sample item not found")
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "quality_sample.assign",
		Resource: "knowledge-ops", ResourceID: itemID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{"assigned_to": assigneeID}),
	})
	title := "有一条抽检样本已指派给你"
	redactedQuestion, _ := RedactFeedbackText(item.Question)
	detail := truncateKnowledgeText(redactedQuestion, 200)
	s.NotificationFanout(ctx, notificationEvent{
		Type: "quality.sample_assigned", TenantID: tenantID,
		Title: title, Detail: detail,
		Resource: "quality_sample_item", ResourceID: item.ID,
		ActionURL: "/knowledge-ops/sampling/" + item.ID,
		Fields:    map[string]string{"recipients": "user:" + assigneeID},
	})
	result, err := s.Store.GetQualitySampleItem(ctx, tenantID, itemID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	return s.finalizeQualitySampleItemForActor(ctx, actorID, result), nil
}

// ConvertQualitySampleToEvalCase turns a sampled issue into a draft eval case
// in the selected eval set through the shared badcase conversion (redaction,
// idempotency, provenance backlink), then records the link on the sample item.
func (s *Service) ConvertQualitySampleToEvalCase(ctx context.Context, tenantID, actorID, itemID, evalSetID string) (*model.EvalCase, error) {
	scope, err := s.qualitySampleActorScope(ctx, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	item, err := s.Store.GetQualitySampleItem(ctx, tenantID, itemID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, httperr.NotFound("quality sample item not found")
	}
	if item.ReviewStatus != model.QualitySampleStatusIssue {
		return nil, httperr.BadRequest(40090, "only an item reviewed as issue can be converted to an eval case")
	}
	if strings.TrimSpace(evalSetID) == "" {
		return nil, httperr.BadRequest(40090, "eval_set_id is required")
	}
	if item.EvalCaseID != "" {
		if existing, err := s.Store.GetEvalCase(ctx, tenantID, item.EvalCaseID); err == nil && existing != nil {
			return existing, nil
		}
	}
	event, err := s.Store.GetKnowledgeOpsEvent(ctx, tenantID, item.EventID, false)
	if err != nil {
		return nil, err
	}
	if event == nil {
		return nil, httperr.NotFound("knowledge ops event not found")
	}
	evalCase, err := s.ConvertBadcaseToEvalCase(ctx, tenantID, false, event.ID, evalSetID)
	if err != nil {
		return nil, err
	}
	if err := s.Store.LinkQualitySampleItemEvalCase(ctx, tenantID, itemID, evalSetID, evalCase.ID); err != nil {
		return nil, err
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "quality_sample.to_eval_case",
		Resource: "knowledge-ops", ResourceID: itemID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"eval_set_id": evalSetID, "eval_case_id": evalCase.ID,
		}),
	})
	return evalCase, nil
}

// SweepQualitySampling checks every tenant for a previous completed week whose
// batch is below quota and tops it up when the tenant opted in.
func (s *Service) SweepQualitySampling(ctx context.Context) error {
	settings, err := s.qualitySamplingSettingsOf(ctx)
	if err != nil {
		return err
	}
	if !settings.Enabled {
		return nil
	}
	tenants, err := s.Store.ListAllTenants(ctx)
	if err != nil {
		logger.Warn("quality sampling sweep: list tenants failed", "error", err)
		return err
	}
	for _, tenant := range tenants {
		tenantID := tenant.ID
		if _, _, err := s.RunQualitySampling(ctx, tenantID, "system", false); err != nil {
			logger.Warn("quality sampling sweep: tenant failed", "tenant_id", tenantID, "error", err)
			continue
		}
	}
	return nil
}

// ScheduleQualitySampling enqueues the next sampling sweep, at most one at a
// time. A disabled deployment never starts the loop; enabling the setting
// triggers a reschedule from UpdateSystemSettings.
func (s *Service) ScheduleQualitySampling(ctx context.Context, excludeID string) (bool, error) {
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	settings, err := s.qualitySamplingSettingsOf(ctx)
	if err != nil {
		return false, err
	}
	if !settings.Enabled {
		return false, nil
	}
	active, err := s.Store.CountActiveJobsExcept(ctx, model.JobKindQualitySampling, SystemTenantID, excludeID)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	interval := time.Duration(settings.SweepIntervalHours) * time.Hour
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	return s.Runner.Enqueue(ctx, model.JobKindQualitySampling,
		"quality_sampling:"+time.Now().UTC().Format("20060102T150405Z"),
		SystemTenantID, "", time.Now().UTC().Add(interval), 0)
}

type qualitySamplingWorker struct{ svc *Service }

func (w *qualitySamplingWorker) Kind() string { return model.JobKindQualitySampling }

func (w *qualitySamplingWorker) Run(ctx context.Context, job *model.Job) error {
	if err := w.svc.SweepQualitySampling(ctx); err != nil {
		logger.Warn("quality sampling sweep failed", "job_id", job.ID, "error", err)
		return err
	}
	if _, err := w.svc.ScheduleQualitySampling(ctx, job.ID); err != nil {
		logger.Warn("quality sampling reschedule failed", "job_id", job.ID, "error", err)
		return err
	}
	return nil
}
