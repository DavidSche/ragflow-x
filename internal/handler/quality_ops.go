package handler

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// Quality operations phase-two HTTP surface (TASK-e3-phase2): weekly sampling,
// weekly quality report, and the calibrated semantic answer judge. Sampling and
// weekly reports ride the `knowledge-ops` resource; converting a sampled issue to
// an eval case additionally requires `eval-set:manage`; judge execution rides
// `eval-judge:manage` (admin only).

type runQualitySamplesResponse struct {
	Batch  *model.QualitySampleBatch         `json:"batch"`
	Result *service.QualitySamplingRunResult `json:"result"`
}

func (h *Handler) RunQualitySamples(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	actorID := c.GetString(middleware.ContextUserID)
	batch, result, err := h.Service.RunQualitySampling(c.Request.Context(), tenantID, actorID, true)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, runQualitySamplesResponse{Batch: batch, Result: result})
}

func (h *Handler) ListQualitySampleBatches(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	page, pageSize := pageParams(c)
	rows, total, err := h.Service.ListQualitySampleBatches(c.Request.Context(), tenantID, page, pageSize, c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, rows, total, page, pageSize)
}

func (h *Handler) ListQualitySampleItems(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	actorID := c.GetString(middleware.ContextUserID)
	page, pageSize := pageParams(c)
	items, total, err := h.Service.ListQualitySampleItems(c.Request.Context(), tenantID, c.Param("batchId"), c.Query("review_status"), page, pageSize, actorID)
	if err != nil {
		response.Err(c, err)
		return
	}
	if h.Service.KnowledgeOpsScopeAll(c.Request.Context(), actorID) {
		detail, _ := json.Marshal(map[string]interface{}{
			"batch_id": c.Param("batchId"), "total": total,
		})
		if err := h.RequireAudit(c.Request.Context(), &model.AuditLog{
			TenantID: tenantID, UserID: actorID, Action: "quality_sample.items.list",
			Resource: "knowledge-ops", ResourceID: c.Param("batchId"), Result: "SUCCESS",
			DetailJSON: string(detail), IP: c.ClientIP(), TraceID: c.GetString("request_id"),
		}); err != nil {
			response.Err(c, err)
			return
		}
	}
	response.OKPage(c, items, total, page, pageSize)
}

type reviewQualitySamplePayload struct {
	Status      string `json:"status"`
	Attribution string `json:"attribution"`
	Note        string `json:"note"`
}

func (h *Handler) ReviewQualitySampleItem(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	if err := h.Service.RequireKnowledgeOpsContentAccess(c.Request.Context(), c.GetString(middleware.ContextUserID)); err != nil {
		response.Err(c, err)
		return
	}
	var req reviewQualitySamplePayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40090, "invalid quality sample review payload")
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	item, err := h.Service.ReviewQualitySampleItem(c.Request.Context(), tenantID, c.GetString(middleware.ContextUserID), c.Param("itemId"),
		service.QualitySampleReviewInput{Status: req.Status, Attribution: req.Attribution, Note: req.Note})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

type assignQualitySamplePayload struct {
	AssigneeID string `json:"assignee_id"`
}

func (h *Handler) AssignQualitySampleItem(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var req assignQualitySamplePayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40090, "invalid quality sample assignment payload")
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	item, err := h.Service.AssignQualitySampleItem(c.Request.Context(), tenantID, c.GetString(middleware.ContextUserID), c.Param("itemId"), req.AssigneeID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

type convertQualitySamplePayload struct {
	EvalSetID string `json:"eval_set_id"`
}

func (h *Handler) ConvertQualitySampleToEvalCase(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	if err := authorizeResource(c, "eval-set", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	if err := h.Service.RequireKnowledgeOpsContentAccess(c.Request.Context(), c.GetString(middleware.ContextUserID)); err != nil {
		response.Err(c, err)
		return
	}
	var req convertQualitySamplePayload
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.EvalSetID) == "" {
		response.Fail(c, 400, 40090, "eval_set_id is required")
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	evalCase, err := h.Service.ConvertQualitySampleToEvalCase(c.Request.Context(), tenantID, c.GetString(middleware.ContextUserID), c.Param("itemId"), req.EvalSetID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, evalCase)
}

type weeklyQualityReportView struct {
	ID          string          `json:"id"`
	TenantID    string          `json:"tenant_id"`
	WeekStart   string          `json:"week_start"`
	WeekEnd     string          `json:"week_end"`
	Version     int             `json:"version"`
	GeneratedBy string          `json:"generated_by"`
	Trigger     string          `json:"trigger_source"`
	GeneratedAt time.Time       `json:"generated_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	Content     json.RawMessage `json:"content"`
}

func weeklyQualityReportViewOf(report *model.WeeklyQualityReport) weeklyQualityReportView {
	content := json.RawMessage(report.ContentJSON)
	if !json.Valid(content) {
		content = json.RawMessage("{}")
	}
	return weeklyQualityReportView{
		ID: report.ID, TenantID: report.TenantID, WeekStart: report.WeekStart, WeekEnd: report.WeekEnd,
		Version: report.Version, GeneratedBy: report.GeneratedBy, Trigger: report.Trigger,
		GeneratedAt: report.GeneratedAt, UpdatedAt: report.UpdatedAt, Content: content,
	}
}

func (h *Handler) requireWeeklyQualityReportGovernance(c *gin.Context) (string, string, bool) {
	tenantID := c.GetString(middleware.ContextTenantID)
	actorID := c.GetString(middleware.ContextUserID)
	if err := h.Service.RequireWeeklyQualityReportGovernance(c.Request.Context(), actorID); err != nil {
		response.Err(c, err)
		return "", "", false
	}
	return tenantID, actorID, true
}

func (h *Handler) ListWeeklyQualityReports(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, actorID, ok := h.requireWeeklyQualityReportGovernance(c)
	if !ok {
		return
	}
	page, pageSize := pageParams(c)
	rows, total, err := h.Service.ListWeeklyQualityReports(c.Request.Context(), tenantID, page, pageSize, actorID)
	if err != nil {
		response.Err(c, err)
		return
	}
	detail, _ := json.Marshal(map[string]interface{}{"total": total})
	if err := h.RequireAudit(c.Request.Context(), &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "weekly_quality_report.list",
		Resource: "knowledge-ops", Result: "SUCCESS", DetailJSON: string(detail),
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	}); err != nil {
		response.Err(c, err)
		return
	}
	views := make([]weeklyQualityReportView, 0, len(rows))
	for i := range rows {
		views = append(views, weeklyQualityReportViewOf(&rows[i]))
	}
	response.OKPage(c, views, total, page, pageSize)
}

func (h *Handler) GetWeeklyQualityReport(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, actorID, ok := h.requireWeeklyQualityReportGovernance(c)
	if !ok {
		return
	}
	report, err := h.Service.GetWeeklyQualityReport(c.Request.Context(), tenantID, c.Param("reportId"), actorID)
	if err != nil {
		response.Err(c, err)
		return
	}
	if err := h.RequireAudit(c.Request.Context(), &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "weekly_quality_report.read",
		Resource: "knowledge-ops", ResourceID: report.ID, Result: "SUCCESS",
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	}); err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, weeklyQualityReportViewOf(report))
}

type generateWeeklyQualityReportResponse struct {
	Report  weeklyQualityReportView `json:"report"`
	Created bool                    `json:"created"`
}

func (h *Handler) GenerateWeeklyQualityReport(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, actorID, ok := h.requireWeeklyQualityReportGovernance(c)
	if !ok {
		return
	}
	report, created, err := h.Service.GenerateWeeklyQualityReport(c.Request.Context(), tenantID, actorID, true)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, generateWeeklyQualityReportResponse{Report: weeklyQualityReportViewOf(report), Created: created})
}

type requestAnswerJudgePayload struct {
	EvaluationRunID string `json:"evaluation_run_id"`
}

func requestAnswerJudge(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var req requestAnswerJudgePayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40090, "invalid answer judge request payload")
		return
	}
	run, err := handlerFrom(c).Service.RequestAnswerJudge(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID), req.EvaluationRunID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, run)
}

func listAnswerJudgeRuns(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "read"); err != nil {
		response.Err(c, err)
		return
	}
	page, pageSize := pageParams(c)
	rows, total, err := handlerFrom(c).Service.ListAnswerJudgeRuns(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.Query("evaluation_run_id"), page, pageSize,
		c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, rows, total, page, pageSize)
}

func getAnswerJudgeRun(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "read"); err != nil {
		response.Err(c, err)
		return
	}
	run, err := handlerFrom(c).Service.GetAnswerJudgeRun(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.Param("runId"), c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, run)
}
