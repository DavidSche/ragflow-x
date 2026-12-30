package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Weekly quality brief (TASK-e3-phase2, doc/develop/432). One report per tenant
// per completed UTC ISO week. It only restates measured counts and honest
// "not measured" reasons — never a composite score and never 0% for an empty
// denominator. Refresh bumps the version in place and does not re-notify.

type WeeklyQualityDatasetStatus struct {
	DatasetID           string           `json:"dataset_id"`
	Name                string           `json:"name"`
	RetrievalRegression QualityGateCheck `json:"retrieval_regression"`
	AnswerRegression    QualityGateCheck `json:"answer_regression"`
}

type WeeklyQualitySamplingSummary struct {
	BatchID      string         `json:"batch_id,omitempty"`
	Quota        int            `json:"quota"`
	SampledCount int            `json:"sampled_count"`
	Pending      int            `json:"pending"`
	Passed       int            `json:"passed"`
	Issue        int            `json:"issue"`
	Attribution  map[string]int `json:"attribution"`
}

type WeeklyQualityJudgeSummary struct {
	CalibrationID           string   `json:"calibration_id,omitempty"`
	CalibrationState        string   `json:"calibration_state"`
	Threshold               *float64 `json:"threshold,omitempty"`
	Blocking                bool     `json:"blocking"`
	ActiveProtocols         int      `json:"active_protocols"`
	ValidCalibrations       int      `json:"valid_calibrations"`
	CompletedJudgeRuns      int64    `json:"completed_judge_runs"`
	DegradedJudgeRuns       int64    `json:"degraded_judge_runs"`
	JudgeRunsWindowDays     int      `json:"judge_runs_window_days"`
	LatestJudgeRunID        string   `json:"latest_judge_run_id,omitempty"`
	LatestJudgeRunStatus    string   `json:"latest_judge_run_status,omitempty"`
	LatestJudgeAccuracy     *float64 `json:"latest_judge_accuracy,omitempty"`
	LatestJudgeDegradedNote string   `json:"latest_judge_degraded_reason,omitempty"`
	Note                    string   `json:"note,omitempty"`
}

type WeeklyQualityReportContent struct {
	WeekStart      string                        `json:"week_start"`
	WeekEnd        string                        `json:"week_end"`
	AsOf           time.Time                     `json:"as_of"`
	EmptyTenant    bool                          `json:"empty_tenant"`
	AnswerQuality  *AnswerQualityBucket          `json:"answer_quality,omitempty"`
	AnswerNote     string                        `json:"answer_note,omitempty"`
	Datasets       []WeeklyQualityDatasetStatus  `json:"datasets"`
	Sampling       *WeeklyQualitySamplingSummary `json:"sampling,omitempty"`
	SamplingNote   string                        `json:"sampling_note,omitempty"`
	CitationAudits []model.ChatCitationAuditRun  `json:"citation_audits"`
	CitationNote   string                        `json:"citation_note,omitempty"`
	AnswerJudge    WeeklyQualityJudgeSummary     `json:"answer_judge"`
	JudgeNote      string                        `json:"judge_note,omitempty"`
}

func (s *Service) buildWeeklyQualityReportContent(ctx context.Context, tenantID string, from, to time.Time) (*WeeklyQualityReportContent, error) {
	now := time.Now().UTC()
	periodStart := from.Format("2006-01-02")
	content := &WeeklyQualityReportContent{
		WeekStart: periodStart, WeekEnd: to.Format("2006-01-02"), AsOf: now,
		Datasets:       []WeeklyQualityDatasetStatus{},
		CitationAudits: []model.ChatCitationAuditRun{},
	}

	// Answer quality proxy for exactly the reporting week.
	proxy, err := s.AnswerQualityProxy(ctx, tenantID, false, 1, periodStart, to.AddDate(0, 0, -1).Format("2006-01-02"), now)
	if err != nil {
		return nil, err
	}
	bucket := proxy.Totals
	content.AnswerQuality = &bucket
	if bucket.Turns == 0 {
		content.AnswerNote = "本周暂无回答样本，回答质量指标未测量。"
	}

	// Per-dataset gate status (no composite score).
	datasets, err := s.ListDatasets(ctx, tenantID, repository.DatasetFilter{TenantID: tenantID})
	if err != nil {
		return nil, err
	}
	for _, ds := range datasets {
		gates, gateErr := s.EvaluateQualityGates(ctx, tenantID, ds.ID, nil, "")
		if gateErr != nil {
			return nil, gateErr
		}
		content.Datasets = append(content.Datasets, WeeklyQualityDatasetStatus{
			DatasetID: ds.ID, Name: ds.Name,
			RetrievalRegression: gates.RetrievalRegression,
			AnswerRegression:    gates.AnswerRegression,
		})
	}
	if len(content.Datasets) == 0 {
		content.EmptyTenant = true
	}

	// Sampling batch for the same week.
	batch, err := s.Store.GetQualitySampleBatchByPeriod(ctx, tenantID, periodStart)
	if err != nil {
		return nil, err
	}
	if batch == nil {
		content.SamplingNote = "本周尚未执行人工抽检。"
	} else {
		items, _, err := s.Store.ListQualitySampleItems(ctx, tenantID, batch.ID, repository.QualitySampleItemFilter{Page: 1, PageSize: 500})
		if err != nil {
			return nil, err
		}
		summary := &WeeklyQualitySamplingSummary{
			BatchID: batch.ID, Quota: batch.Quota, SampledCount: len(items),
			Attribution: map[string]int{},
		}
		for _, item := range items {
			switch item.ReviewStatus {
			case model.QualitySampleStatusPending:
				summary.Pending++
			case model.QualitySampleStatusPassed:
				summary.Passed++
			case model.QualitySampleStatusIssue:
				summary.Issue++
				if item.Attribution != "" {
					summary.Attribution[item.Attribution]++
				}
			}
		}
		content.Sampling = summary
		if len(items) == 0 {
			content.SamplingNote = "本周抽检未采到任何问答轮次（无可用样本）。"
		}
	}

	// Recent citation audits (last 5 runs, no week filter stored on run).
	runs, err := s.ChatCitationAuditRuns(ctx, tenantID, 5)
	if err != nil {
		return nil, err
	}
	content.CitationAudits = runs
	if len(runs) == 0 {
		content.CitationNote = "暂无引用审计运行记录。"
	}

	// Judge / calibration status.
	policy, err := s.GetTenantEvalJudgePolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	protocols, err := s.Store.ListAnswerJudgeProtocols(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	activeProtocols := 0
	for _, p := range protocols {
		if p.Status == model.JudgeProtocolActive {
			activeProtocols++
		}
	}
	calibrations, err := s.Store.ListAnswerJudgeCalibrations(ctx, tenantID, "")
	if err != nil {
		return nil, err
	}
	validCalibrations := 0
	for i := range calibrations {
		if calibrations[i].Status == model.JudgeCalibrationValid && !calibrationExpired(&calibrations[i], now) {
			validCalibrations++
		}
	}
	judgeSummary := WeeklyQualityJudgeSummary{
		CalibrationID: policy.AnswerJudgeCalibrationID, CalibrationState: answerJudgeCalibrationState(ctx, s, tenantID, policy.AnswerJudgeCalibrationID, now),
		Threshold: policy.AnswerJudgeThreshold,
		Blocking:  policy.AnswerJudgeBlocking, ActiveProtocols: activeProtocols,
		ValidCalibrations: validCalibrations, JudgeRunsWindowDays: 30,
	}
	runsList, _, err := s.Store.ListAnswerJudgeRuns(ctx, tenantID, "", 1, 500)
	if err != nil {
		return nil, err
	}
	cutoff := now.AddDate(0, 0, -30)
	for _, run := range runsList {
		if run.CreatedAt.Before(cutoff) {
			continue
		}
		switch run.Status {
		case model.JudgeRunCompleted:
			judgeSummary.CompletedJudgeRuns++
		case model.JudgeRunDegraded, model.JudgeRunFailed:
			judgeSummary.DegradedJudgeRuns++
		}
		if judgeSummary.LatestJudgeRunID == "" &&
			(run.Status == model.JudgeRunCompleted || run.Status == model.JudgeRunDegraded || run.Status == model.JudgeRunFailed) {
			judgeSummary.LatestJudgeRunID = run.ID
			judgeSummary.LatestJudgeRunStatus = run.Status
			judgeSummary.LatestJudgeAccuracy = run.Accuracy
			if run.Status != model.JudgeRunCompleted {
				judgeSummary.LatestJudgeDegradedNote = run.Reason
			}
		}
	}
	switch judgeSummary.CalibrationState {
	case "unconfigured":
		judgeSummary.Note = "尚未配置回答判分校准，回答回归门禁保持 skipped/advisory。"
	case "missing", "stale", "expired":
		judgeSummary.Note = "当前启用的校准制品已失效或过期，回答回归门禁保持 advisory。"
	default:
		if validCalibrations == 0 {
			judgeSummary.Note = "没有有效的校准协议，回答回归门禁保持 skipped/advisory。"
		}
	}
	if judgeSummary.LatestJudgeRunID == "" {
		judgeSummary.LatestJudgeDegradedNote = ""
	}
	content.AnswerJudge = judgeSummary

	// Empty tenant honesty: no answers, no dataset, no sampling, no audits.
	if bucket.Turns == 0 && len(content.Datasets) == 0 && content.Sampling == nil && len(runs) == 0 {
		content.EmptyTenant = true
	}
	return content, nil
}

// GenerateWeeklyQualityReport creates or refreshes one tenant's report for the
// previous completed UTC ISO week. Scheduler calls generate with manual=false and
// stops at an existing report (never regenerates or re-notifies); the admin
// endpoint passes manual=true to refresh in place (version+1, no re-notify).
func (s *Service) GenerateWeeklyQualityReport(ctx context.Context, tenantID, actorID string, manual bool) (*model.WeeklyQualityReport, bool, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, false, httperr.BadRequest(40000, "tenant is required for weekly quality report")
	}
	periodStart, from, to := chatCitationAuditWindow(time.Now().UTC())
	existing, err := s.Store.GetWeeklyQualityReportByWeek(ctx, tenantID, periodStart)
	if err != nil {
		return nil, false, err
	}
	if existing != nil && !manual {
		return existing, false, nil
	}
	content, err := s.buildWeeklyQualityReportContent(ctx, tenantID, from, to)
	if err != nil {
		return nil, false, err
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return nil, false, httperr.Internal("unable to marshal weekly quality report")
	}
	now := time.Now().UTC()
	trigger := "scheduled"
	if manual {
		trigger = "manual"
	}
	row := &model.WeeklyQualityReport{
		ID: id.New(), TenantID: tenantID, WeekStart: periodStart,
		WeekEnd:     to.Format("2006-01-02"),
		ContentJSON: string(raw), GeneratedBy: actorID, Trigger: trigger,
		GeneratedAt: now, UpdatedAt: now,
	}
	created, err := s.Store.UpsertWeeklyQualityReport(ctx, row)
	if err != nil {
		return nil, false, err
	}
	saved, err := s.Store.GetWeeklyQualityReportByWeek(ctx, tenantID, periodStart)
	if err != nil {
		return nil, false, err
	}
	if saved == nil {
		return nil, false, httperr.Internal("weekly quality report not found after upsert")
	}
	if manual {
		if err := s.RecordAudit(ctx, &model.AuditLog{
			TenantID: tenantID, UserID: actorID, Action: "weekly_quality_report.generate",
			Resource: "knowledge-ops", ResourceID: saved.ID, Result: "SUCCESS",
			DetailJSON: lifecycleAuditDetail(map[string]interface{}{
				"week_start": periodStart, "version": saved.Version, "created": created,
			}),
		}); err != nil {
			return nil, false, err
		}
	}
	if created {
		title := fmt.Sprintf("质量周报（%s 至 %s）已生成", from.Format("01-02"), to.AddDate(0, 0, -1).Format("01-02"))
		detail := "本周暂无回答样本，各项指标未测量；详见周报。"
		if content.AnswerQuality != nil && content.AnswerQuality.Turns > 0 {
			detail = fmt.Sprintf("本周共 %d 个回答轮次；抽检 %d 条；详见周报。",
				content.AnswerQuality.Turns, samplingCount(content.Sampling))
		}
		s.NotificationFanout(ctx, notificationEvent{
			Type: "quality.weekly_report_ready", TenantID: tenantID,
			Title: title, Detail: detail,
			Resource: "weekly_quality_report", ResourceID: saved.ID,
			ActionURL: "/asset-governance/quality/weekly-reports/" + saved.ID,
		})
	}
	return saved, created, nil
}

// answerJudgeCalibrationState reports the tenant's answer-judge calibration
// state honestly: no policy selection, a missing row, a stale/expired row, or
// a valid one. The weekly report must never call an unusable calibration valid.
func answerJudgeCalibrationState(ctx context.Context, s *Service, tenantID, calibrationID string, now time.Time) string {
	if strings.TrimSpace(calibrationID) == "" {
		return "unconfigured"
	}
	calibration, err := s.Store.GetAnswerJudgeCalibration(ctx, tenantID, calibrationID)
	if err != nil || calibration == nil {
		return "missing"
	}
	if calibration.Status != model.JudgeCalibrationValid {
		return "stale"
	}
	if calibrationExpired(calibration, now) {
		return "expired"
	}
	return "valid"
}

func samplingCount(summary *WeeklyQualitySamplingSummary) int {
	if summary == nil {
		return 0
	}
	return summary.SampledCount
}

// RequireWeeklyQualityReportGovernance grants the tenant-wide weekly aggregate
// only to an explicit governance reader. The report has no app/dataset
// dimension to filter, so a business DataScope caller must fail closed.
func (s *Service) RequireWeeklyQualityReportGovernance(ctx context.Context, actorID string) error {
	if s.KnowledgeOpsScopeAll(ctx, actorID) {
		return nil
	}
	return httperr.Forbidden("weekly quality report requires governance.read on tenant")
}

func (s *Service) ListWeeklyQualityReports(ctx context.Context, tenantID string, page, pageSize int, actorIDs ...string) ([]model.WeeklyQualityReport, int64, error) {
	if actorID := knowledgeOpsActorID(actorIDs); actorID != "" {
		if err := s.RequireWeeklyQualityReportGovernance(ctx, actorID); err != nil {
			return nil, 0, err
		}
	}
	return s.Store.ListWeeklyQualityReports(ctx, tenantID, page, pageSize)
}

func (s *Service) GetWeeklyQualityReport(ctx context.Context, tenantID, reportID string, actorIDs ...string) (*model.WeeklyQualityReport, error) {
	if actorID := knowledgeOpsActorID(actorIDs); actorID != "" {
		if err := s.RequireWeeklyQualityReportGovernance(ctx, actorID); err != nil {
			return nil, err
		}
	}
	report, err := s.Store.GetWeeklyQualityReport(ctx, tenantID, reportID)
	if err != nil {
		return nil, err
	}
	if report == nil {
		return nil, httperr.NotFound("weekly quality report not found")
	}
	return report, nil
}

// SweepWeeklyQualityReports generates the previous week's report for every
// tenant that does not have one yet.
func (s *Service) SweepWeeklyQualityReports(ctx context.Context) error {
	tenants, err := s.Store.ListAllTenants(ctx)
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		if _, _, err := s.GenerateWeeklyQualityReport(ctx, tenant.ID, "system", false); err != nil {
			logger.Warn("weekly quality report sweep: tenant failed", "tenant_id", tenant.ID, "error", err)
			continue
		}
	}
	return nil
}

const weeklyQualityReportSweepInterval = 6 * time.Hour

// ScheduleWeeklyQualityReports enqueues the next weekly-report sweep, at most
// one at a time. The sweep is idempotent per tenant/week, so a Monday run creates
// the previous week's report exactly once and later sweeps in the same week are
// no-ops.
func (s *Service) ScheduleWeeklyQualityReports(ctx context.Context, excludeID string) (bool, error) {
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	active, err := s.Store.CountActiveJobsExcept(ctx, model.JobKindWeeklyQualityReport, SystemTenantID, excludeID)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	return s.Runner.Enqueue(ctx, model.JobKindWeeklyQualityReport,
		"weekly_quality_report:"+time.Now().UTC().Format("20060102T150405Z"),
		SystemTenantID, "", time.Now().UTC().Add(weeklyQualityReportSweepInterval), 0)
}

type weeklyQualityReportWorker struct{ svc *Service }

func (w *weeklyQualityReportWorker) Kind() string { return model.JobKindWeeklyQualityReport }

func (w *weeklyQualityReportWorker) Run(ctx context.Context, job *model.Job) error {
	if err := w.svc.SweepWeeklyQualityReports(ctx); err != nil {
		logger.Warn("weekly quality report sweep failed", "job_id", job.ID, "error", err)
		return err
	}
	if _, err := w.svc.ScheduleWeeklyQualityReports(ctx, job.ID); err != nil {
		logger.Warn("weekly quality report reschedule failed", "job_id", job.ID, "error", err)
		return err
	}
	return nil
}
