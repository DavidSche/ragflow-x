package handler

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func qualityLayers(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-ops", "read"); err != nil {
		if err2 := authorizeResource(c, "knowledge-lifecycle", "read"); err2 != nil {
			response.Err(c, err)
			return
		}
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	view, err := handlerFrom(c).Service.GetQualityLayers(c.Request.Context(), tenantID, c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, view)
}

func qualityGates(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	view, err := handlerFrom(c).Service.EvaluateQualityGates(c.Request.Context(), tenantID, c.Param("id"), nil, "", c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, view)
}

type answerJudgeProtocolRequest struct {
	ProtocolVersion  string `json:"protocol_version"`
	JudgeMethod      string `json:"judge_method"`
	ModelRoute       string `json:"model_route"`
	ModelVersion     string `json:"model_version"`
	PromptVersion    string `json:"prompt_version"`
	PromptHash       string `json:"prompt_hash"`
	OutputSchemaJSON string `json:"output_schema_json"`
	AllowedTenantIDs string `json:"allowed_tenant_ids"`
	ReviewDueAt      string `json:"review_due_at"`
	ExpiresAt        string `json:"expires_at"`
}

func listAnswerJudgeProtocols(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "read"); err != nil {
		response.Err(c, err)
		return
	}
	rows, err := handlerFrom(c).Service.ListAnswerJudgeProtocols(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, rows)
}

func createAnswerJudgeProtocol(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var req answerJudgeProtocolRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40090, "invalid answer judge protocol payload")
		return
	}
	input := model.AnswerJudgeProtocol{
		ProtocolVersion: req.ProtocolVersion, JudgeMethod: req.JudgeMethod,
		ModelRoute: req.ModelRoute, ModelVersion: req.ModelVersion,
		PromptVersion: req.PromptVersion, PromptHash: req.PromptHash,
		OutputSchemaJSON: req.OutputSchemaJSON, AllowedTenantIDs: req.AllowedTenantIDs,
	}
	if parsed, ok := parseOptionalTime(req.ReviewDueAt); ok {
		input.ReviewDueAt = parsed
	}
	if parsed, ok := parseOptionalTime(req.ExpiresAt); ok {
		input.ExpiresAt = parsed
	}
	row, err := handlerFrom(c).Service.CreateAnswerJudgeProtocol(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID), input)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

type answerJudgeCalibrationRequest struct {
	ProtocolID            string  `json:"protocol_id"`
	CalibrationSetVersion string  `json:"calibration_set_version"`
	CalibrationSetHash    string  `json:"calibration_set_hash"`
	SampleCount           int     `json:"sample_count"`
	Annotators            string  `json:"annotators"`
	AgreementRate         float64 `json:"agreement_rate"`
	ConfusionJSON         string  `json:"confusion_json"`
	DisagreementsJSON     string  `json:"disagreements_json"`
	ReviewDueAt           string  `json:"review_due_at"`
}

func listAnswerJudgeCalibrations(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "read"); err != nil {
		response.Err(c, err)
		return
	}
	rows, err := handlerFrom(c).Service.ListAnswerJudgeCalibrations(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.Query("protocol_id"), c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, rows)
}

func createAnswerJudgeCalibration(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var req answerJudgeCalibrationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40090, "invalid answer judge calibration payload")
		return
	}
	input := model.AnswerJudgeCalibration{
		ProtocolID: req.ProtocolID, CalibrationSetVersion: req.CalibrationSetVersion,
		CalibrationSetHash: req.CalibrationSetHash, SampleCount: req.SampleCount,
		Annotators: req.Annotators, AgreementRate: req.AgreementRate,
		ConfusionJSON: req.ConfusionJSON, DisagreementsJSON: req.DisagreementsJSON,
	}
	if parsed, ok := parseOptionalTime(req.ReviewDueAt); ok {
		input.ReviewDueAt = parsed
	}
	row, err := handlerFrom(c).Service.CreateAnswerJudgeCalibration(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID), input)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

type tenantEvalJudgePolicyRequest struct {
	RetrievalRegressionMode  string   `json:"retrieval_regression_mode"`
	AdvisoryAcceptRequired   bool     `json:"advisory_accept_required"`
	AnswerJudgeCalibrationID string   `json:"answer_judge_calibration_id"`
	AnswerJudgeThreshold     *float64 `json:"answer_judge_threshold"`
	AnswerJudgeBlocking      bool     `json:"answer_judge_blocking"`
}

func getEvalJudgePolicy(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "read"); err != nil {
		response.Err(c, err)
		return
	}
	row, err := handlerFrom(c).Service.GetTenantEvalJudgePolicy(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

func updateEvalJudgePolicy(c *gin.Context) {
	if err := authorizeResource(c, "eval-judge", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var req tenantEvalJudgePolicyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40090, "invalid eval judge policy payload")
		return
	}
	row, err := handlerFrom(c).Service.UpdateTenantEvalJudgePolicy(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID),
		model.TenantEvalJudgePolicy{
			RetrievalRegressionMode:  req.RetrievalRegressionMode,
			AdvisoryAcceptRequired:   req.AdvisoryAcceptRequired,
			AnswerJudgeCalibrationID: req.AnswerJudgeCalibrationID,
			AnswerJudgeThreshold:     req.AnswerJudgeThreshold,
			AnswerJudgeBlocking:      req.AnswerJudgeBlocking,
		})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

func confirmEvalCase(c *gin.Context) {
	if err := authorizeResource(c, "eval-set", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var req service.ConfirmEvalCaseInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40090, "invalid eval case confirmation payload")
		return
	}
	item, err := handlerFrom(c).Service.ConfirmEvalCase(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID), c.Param("id"), req)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func RegisterKnowledgeQualityRoutes(group *gin.RouterGroup) {
	group.GET("/quality/layers", qualityLayers)
	group.GET("/datasets/:id/quality-gates", qualityGates)
	group.GET("/eval-judge/protocols", listAnswerJudgeProtocols)
	group.POST("/eval-judge/protocols", createAnswerJudgeProtocol)
	group.GET("/eval-judge/calibrations", listAnswerJudgeCalibrations)
	group.POST("/eval-judge/calibrations", createAnswerJudgeCalibration)
	group.GET("/eval-judge/policy", getEvalJudgePolicy)
	group.PUT("/eval-judge/policy", updateEvalJudgePolicy)
	group.POST("/eval-judge/runs", requestAnswerJudge)
	group.GET("/eval-judge/runs", listAnswerJudgeRuns)
	group.GET("/eval-judge/runs/:runId", getAnswerJudgeRun)
	group.POST("/eval-cases/:id/confirm", confirmEvalCase)
}

func parseOptionalTime(value string) (*time.Time, bool) {
	if value == "" {
		return nil, false
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, false
	}
	utc := parsed.UTC()
	return &utc, true
}
