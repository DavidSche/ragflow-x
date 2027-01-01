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
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// E3 three-layer quality contract (doc/develop/431 §3, §5).
//
// Deliberately absent: any composite 0-100 score. Each metric is a count pair
// with an explicit denominator; a zero denominator yields value=null and a
// reason, never 0%. `average_quality_score` is a legacy hand-filled column and
// is never read here.

type QualityLayerMetric struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Numerator   int64    `json:"numerator"`
	Denominator int64    `json:"denominator"`
	Value       *float64 `json:"value"`
	Reason      string   `json:"reason,omitempty"`
	Hint        string   `json:"hint,omitempty"`
}

type QualityLayerCard struct {
	Key          string               `json:"key"`
	Title        string               `json:"title"`
	AsOf         time.Time            `json:"as_of"`
	Summary      string               `json:"summary"`
	Metrics      []QualityLayerMetric `json:"metrics"`
	HowToImprove string               `json:"how_to_improve"`
}

type QualityBindingCoverage struct {
	Bound   int64 `json:"bound"`
	Partial int64 `json:"partial"`
	Unbound int64 `json:"unbound"`
	Total   int64 `json:"total"`
}

type QualityLayersView struct {
	AsOf            time.Time              `json:"as_of"`
	Layers          []QualityLayerCard     `json:"layers"`
	BindingCoverage QualityBindingCoverage `json:"binding_coverage"`
	ScoringPolicy   string                 `json:"scoring_policy"`
	ScoringNote     string                 `json:"scoring_note"`
	LegacyExcluded  []string               `json:"legacy_excluded"`
}

func qualityRatio(key, label, hint string, numerator, denominator int64, emptyReason string) QualityLayerMetric {
	metric := QualityLayerMetric{
		Key: key, Label: label, Numerator: numerator, Denominator: denominator, Hint: hint,
	}
	if denominator <= 0 {
		metric.Reason = emptyReason
		return metric
	}
	value := float64(numerator) / float64(denominator)
	metric.Value = &value
	return metric
}

// GetQualityLayers composes the three quality layers from existing stores.
//
// An HTTP caller passes the actor so every layer reads through the same
// DataScope projection as the knowledge-ops board: a business user sees only
// datasets, assistants, eval sets and snapshots attributable to the resources
// they may access, while governance/internal callers omit the actor and keep
// the tenant-wide contract.
func (s *Service) GetQualityLayers(ctx context.Context, tenantID string, actorIDs ...string) (*QualityLayersView, error) {
	now := time.Now().UTC()
	actorID := knowledgeOpsActorID(actorIDs)
	scopeAll := actorID != "" && s.KnowledgeOpsScopeAll(ctx, actorID)
	scope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, err
	}
	health, err := s.KnowledgeHealth(ctx, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	proxy, err := s.AnswerQualityProxy(ctx, tenantID, scopeAll, answerQualityDefaultWeeks, "", "", now, actorID)
	if err != nil {
		return nil, err
	}
	bindings, err := s.Store.CountAnswerBindingStatuses(ctx, tenantID, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	sets, err := s.qualityLayerEvalSets(ctx, tenantID, scope)
	if err != nil {
		return nil, err
	}
	var totalCases, confirmedCases int64
	for _, set := range sets {
		cases, listErr := s.Store.ListEvalCases(ctx, tenantID, set.ID)
		if listErr != nil {
			return nil, listErr
		}
		for _, item := range cases {
			totalCases++
			if item.ConfirmedAt != nil {
				confirmedCases++
			}
		}
	}
	coverage := QualityBindingCoverage{
		Bound: bindings[model.BindingStatusBound], Partial: bindings[model.BindingStatusPartial],
		Unbound: bindings[model.BindingStatusUnbound],
	}
	coverage.Total = coverage.Bound + coverage.Partial + coverage.Unbound

	l1 := QualityLayerCard{
		Key: "L1", Title: "知识质量", AsOf: now,
		Summary:      "资产治理完整度、解析健康与引用缺失；不求综合分。",
		HowToImprove: "补全归属/分级/复核，修复失败文档，再运行检索回归。",
		Metrics: []QualityLayerMetric{
			qualityRatio("governance_completeness", "治理完整度", "完整治理的数据集 / 全部数据集",
				governanceComplete(health), health.DatasetCount, "暂无数据集，无法判定"),
			qualityRatio("parse_done", "解析完成率", "已完成解析任务 / 全部解析任务",
				health.ParseHealth.Done, health.ParseHealth.TaskCount, "暂无解析任务，无法判定"),
		},
	}

	totals := proxy.Totals
	l2 := QualityLayerCard{
		Key: "L2", Title: "检索与回答代理", AsOf: now,
		Summary:      "线上代理指标（非离线评测口径），每项均带分母与偏差说明。",
		HowToImprove: "把差评/无引用回答转为评估用例并确认期望引用，建立评估集。",
		Metrics: []QualityLayerMetric{
			qualityRatio("abstain_rate", "拒答率", "拒答轮次 / 全部轮次",
				totals.Abstained, totals.Turns, "暂无回答样本，无法判定"),
			qualityRatio("citation_missing_rate", "引用缺失率", "无引用回答 / 已回答轮次",
				totals.CitationsMissing, totals.Answered, "暂无已回答轮次，无法判定"),
			qualityRatio("false_answer_proxy", "差评代理率", "有差评回答 / 有反馈回答",
				totals.NegativeAnswered, totals.FeedbackAnswered, "暂无反馈，无法判定"),
			qualityRatio("feedback_coverage", "反馈覆盖率", "有反馈回答 / 已回答轮次",
				totals.FeedbackAnswered, totals.Answered, "暂无已回答轮次，无法判定"),
		},
	}

	l3 := QualityLayerCard{
		Key: "L3", Title: "评估与证据闭环", AsOf: now,
		Summary:      "回答绑定版本覆盖率与差评转用例确认率；未校准评估不计入。",
		HowToImprove: "在回答交付时写入知识/助手/检索配置版本，并确认转出的评估用例。",
		Metrics: []QualityLayerMetric{
			qualityRatio("answer_binding_bound_rate", "回答绑定完整率", "三维绑定齐全快照 / 全部回答快照",
				coverage.Bound, coverage.Total, "暂无回答快照，无法判定"),
			qualityRatio("eval_case_confirmed_rate", "评估用例确认率", "人工已确认用例 / 全部评估用例",
				confirmedCases, totalCases, "暂无评估用例，无法判定"),
		},
	}

	return &QualityLayersView{
		AsOf: now, Layers: []QualityLayerCard{l1, l2, l3}, BindingCoverage: coverage,
		ScoringPolicy:  "no_composite_score",
		ScoringNote:    "第一版不提供 0-100 综合分；每个比率必须携带分子/分母，分母为 0 时 value=null。legacy average_quality_score 不参与任何质量指标。",
		LegacyExcluded: []string{"average_quality_score", "low_quality_count", "quality_score"},
	}, nil
}

// qualityLayerEvalSets reads the eval sets the quality layer aggregates. In
// an active DataScope tenant the sets are filtered before their cases are
// counted; unmatched sets never contribute to the denominator. A set is
// attributable only when every referenced dataset is visible, or when it is
// bound to a visible app and declares no datasets.
func (s *Service) qualityLayerEvalSets(
	ctx context.Context, tenantID string, scope *repository.KnowledgeOpsDataScope,
) ([]model.EvalSet, error) {
	const pageSize = 200
	const maxRows = 5000
	if scope == nil {
		var sets []model.EvalSet
		for page := 1; (page-1)*pageSize < 500; page++ {
			rows, total, err := s.ListEvalSets(ctx, tenantID, false, page, pageSize, repository.GovernanceFilter{})
			if err != nil {
				return nil, err
			}
			sets = append(sets, rows...)
			if len(rows) < pageSize || int64(len(sets)) >= total || len(sets) >= 500 {
				break
			}
		}
		return sets, nil
	}
	allowedDatasets := make(map[string]bool, len(scope.DatasetIDs))
	for _, datasetID := range scope.DatasetIDs {
		allowedDatasets[datasetID] = true
	}
	allowedApps := make(map[string]map[string]bool, len(scope.Apps))
	for kind, ids := range scope.Apps {
		if allowedApps[kind] == nil {
			allowedApps[kind] = map[string]bool{}
		}
		for _, appID := range ids {
			allowedApps[kind][appID] = true
		}
	}
	visible := make([]model.EvalSet, 0)
	for page := 1; (page-1)*pageSize < maxRows; page++ {
		rows, total, err := s.ListEvalSets(ctx, tenantID, false, page, pageSize, repository.GovernanceFilter{})
		if err != nil {
			return nil, err
		}
		for i := range rows {
			if evalSetVisibleToScope(&rows[i], allowedDatasets, allowedApps) {
				visible = append(visible, rows[i])
			}
		}
		if len(rows) < pageSize || int64(page*pageSize) >= total {
			break
		}
	}
	return visible, nil
}

func evalSetVisibleToScope(set *model.EvalSet, datasets map[string]bool, apps map[string]map[string]bool) bool {
	if set == nil {
		return false
	}
	datasetIDs := make([]string, 0)
	for _, raw := range strings.Split(set.DatasetIDs, ",") {
		if value := strings.TrimSpace(raw); value != "" {
			datasetIDs = append(datasetIDs, value)
		}
	}
	if len(datasetIDs) > 0 {
		for _, datasetID := range datasetIDs {
			if !datasets[datasetID] {
				return false
			}
		}
		return true
	}
	if strings.TrimSpace(set.AppType) != "" && strings.TrimSpace(set.AppID) != "" {
		return apps[set.AppType][set.AppID]
	}
	return false
}

func governanceComplete(health *KnowledgeHealthSummary) int64 {
	if health == nil || health.Governance == nil {
		return 0
	}
	return health.Governance.CompleteCount
}

// QualityGateCheck is one gate row shared between the document gate, E2 case
// detail and the quality page (doc/develop/431 §4.4): one computation, one wording.
type QualityGateCheck struct {
	Status string `json:"status"`
	Detail string `json:"detail"`
	WaitOn string `json:"wait_on,omitempty"`
	Source string `json:"source"`
}

type QualityGateView struct {
	DatasetID              string           `json:"dataset_id"`
	RetrievalRegression    QualityGateCheck `json:"retrieval_regression"`
	AnswerRegression       QualityGateCheck `json:"answer_regression"`
	RetrievalMode          string           `json:"retrieval_regression_mode"`
	AdvisoryAcceptRequired bool             `json:"advisory_accept_required"`
	AnswerJudgeRunID       string           `json:"answer_judge_run_id,omitempty"`
	AnswerJudgeAccuracy    *float64         `json:"answer_judge_accuracy,omitempty"`
	AnswerJudgeThreshold   *float64         `json:"answer_judge_threshold,omitempty"`
}

// GetTenantEvalJudgePolicy returns the stored policy or safe defaults.
// An explicit actor must hold read:eval-judge for the target tenant; the
// actor-less form is reserved for internal gates and the weekly report.
func (s *Service) GetTenantEvalJudgePolicy(ctx context.Context, tenantID string, actorIDs ...string) (*model.TenantEvalJudgePolicy, error) {
	if actorID := knowledgeOpsActorID(actorIDs); actorID != "" {
		if err := s.AuthorizeObject(ctx, actorID, "read", "eval-judge", tenantID, ""); err != nil {
			return nil, err
		}
	}
	policy, err := s.Store.GetTenantEvalJudgePolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if policy == nil {
		return &model.TenantEvalJudgePolicy{
			TenantID: tenantID, RetrievalRegressionMode: model.RetrievalRegressionAdvisory,
			AdvisoryAcceptRequired: true,
		}, nil
	}
	return policy, nil
}

// EvaluateQualityGates computes the gate view for one dataset revision. Results
// are deterministic and cached nowhere: the three surfaces read this method.
func (s *Service) EvaluateQualityGates(ctx context.Context, tenantID, datasetID string, revisionCreatedAt *time.Time, impactLevel string, actorIDs ...string) (*QualityGateView, error) {
	actorID := knowledgeOpsActorID(actorIDs)
	if actorID != "" {
		if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, actorID, datasetID); err != nil {
			return nil, err
		}
	}
	policy, err := s.GetTenantEvalJudgePolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	evidence, err := s.gateRetrievalEvidence(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if evidence != nil && revisionCreatedAt != nil {
		evidence.RevisionCreatedAt = *revisionCreatedAt
	}
	report := model.DocumentGateFromEvidence(model.DocumentGateEvidence{Retrieval: evidence})
	view := &QualityGateView{
		DatasetID: datasetID, RetrievalMode: policy.RetrievalRegressionMode,
		AdvisoryAcceptRequired: policy.AdvisoryAcceptRequired,
	}
	retrieval := model.DocumentGateCheck{Status: model.DocumentGateSkipped, WaitOn: "evidence", Detail: "检索回归暂无运行证据"}
	for _, check := range report.Checks {
		if check.Key == "retrieval_regression" {
			retrieval = check
			break
		}
	}
	view.RetrievalRegression = QualityGateCheck{Status: retrieval.Status, Detail: retrieval.Detail, WaitOn: retrieval.WaitOn, Source: "document_gate"}
	if policy.RetrievalRegressionMode == model.RetrievalRegressionEnforce && retrieval.Status == model.DocumentGateAdvisory {
		view.RetrievalRegression.Status = model.QualityCheckBlocking
		view.RetrievalRegression.Detail = "租户策略为 enforce：" + retrieval.Detail
	}
	// Answer regression stays honest: no calibrated judge execution yields
	// passed. A configured but stale/expired calibration degrades to advisory.
	answer := QualityGateCheck{Status: model.QualityCheckSkipped, Source: "document_gate",
		Detail: "未执行经过校准的回答判分器；本项保持 skipped，不计为通过。"}
	now := time.Now().UTC()
	if strings.TrimSpace(policy.AnswerJudgeCalibrationID) != "" {
		calibration, calErr := s.Store.GetAnswerJudgeCalibration(ctx, tenantID, policy.AnswerJudgeCalibrationID)
		if calErr != nil {
			return nil, calErr
		}
		if calibration == nil || calibration.Status != model.JudgeCalibrationValid || calibrationExpired(calibration, now) {
			answer = QualityGateCheck{Status: model.QualityCheckAdvisory, Source: "answer_judge",
				Detail: "回答判分校准缺失或已过期，自动降级为 advisory，不阻断也不视为通过。"}
		} else {
			protocol, protoErr := s.Store.GetAnswerJudgeProtocol(ctx, tenantID, calibration.ProtocolID)
			if protoErr != nil {
				return nil, protoErr
			}
			if protocol == nil || protocol.Status != model.JudgeProtocolActive || protocolExpired(protocol, now) {
				answer = QualityGateCheck{Status: model.QualityCheckAdvisory, Source: "answer_judge",
					Detail: "回答判分协议已失效或过期，自动降级为 advisory，不阻断也不视为通过。"}
			} else {
				run, runErr := s.latestAnswerJudgeRunForDataset(ctx, tenantID, datasetID, calibration.ID)
				if runErr != nil {
					return nil, runErr
				}
				if run == nil {
					answer = QualityGateCheck{Status: model.QualityCheckSkipped, Source: "answer_judge",
						Detail: "已配置有效校准协议，但本次门禁没有判分运行证据；保持 skipped，不视为通过。"}
				} else {
					view.AnswerJudgeRunID = run.ID
					view.AnswerJudgeAccuracy = run.Accuracy
					view.AnswerJudgeThreshold = policy.AnswerJudgeThreshold
					blockingStatus := model.QualityCheckAdvisory
					prefix := ""
					if policy.AnswerJudgeBlocking {
						blockingStatus = model.QualityCheckBlocking
						prefix = "租户显式启用阻断："
					}
					if run.Degraded {
						detail := fmt.Sprintf("%s回答判分运行降级（unverifiable=%d/%d），不视为通过。", prefix, run.Unverifiable, run.Total)
						if strings.TrimSpace(run.Reason) != "" {
							detail += "原因：" + run.Reason
						}
						answer = QualityGateCheck{Status: blockingStatus, Source: "answer_judge", Detail: detail}
					} else if policy.AnswerJudgeThreshold == nil {
						answer = QualityGateCheck{Status: model.QualityCheckAdvisory, Source: "answer_judge",
							Detail: "回答判分已完成，但租户未配置回答正确率阈值；保持 advisory，不视为通过。"}
					} else {
						accuracy := 0.0
						if run.Accuracy != nil {
							accuracy = *run.Accuracy
						}
						if accuracy >= *policy.AnswerJudgeThreshold {
							answer = QualityGateCheck{Status: model.QualityCheckPassed, Source: "answer_judge",
								Detail: fmt.Sprintf("回答正确率 %.4f 达到阈值 %.4f（运行 %s）。", accuracy, *policy.AnswerJudgeThreshold, run.ID)}
						} else {
							answer = QualityGateCheck{Status: blockingStatus, Source: "answer_judge",
								Detail: fmt.Sprintf("%s回答正确率 %.4f 低于阈值 %.4f（运行 %s）。", prefix, accuracy, *policy.AnswerJudgeThreshold, run.ID)}
						}
					}
				}
			}
		}
	}
	view.AnswerRegression = answer
	_ = impactLevel
	return view, nil
}

// latestAnswerJudgeRunForDataset returns the newest completed/degraded judge run
// produced under the enabled calibration whose evaluation set covers datasetID.
func (s *Service) latestAnswerJudgeRunForDataset(ctx context.Context, tenantID, datasetID, calibrationID string) (*model.AnswerJudgeRun, error) {
	runs, _, err := s.Store.ListAnswerJudgeRuns(ctx, tenantID, "", 1, 200)
	if err != nil {
		return nil, err
	}
	for index := range runs {
		run := runs[index]
		if run.CalibrationID != calibrationID || run.Total <= 0 {
			continue
		}
		if run.Status != model.JudgeRunCompleted && run.Status != model.JudgeRunDegraded {
			continue
		}
		evalRun, err := s.Store.GetEvaluationRun(ctx, tenantID, run.EvaluationRunID)
		if err != nil {
			return nil, err
		}
		if evalRun == nil {
			continue
		}
		covered, err := s.evalSetIncludesDataset(ctx, tenantID, evalRun.EvalSetID, datasetID)
		if err != nil {
			return nil, err
		}
		if covered {
			return &run, nil
		}
	}
	return nil, nil
}

func (s *Service) evalSetIncludesDataset(ctx context.Context, tenantID, evalSetID, datasetID string) (bool, error) {
	set, err := s.Store.GetEvalSet(ctx, tenantID, evalSetID)
	if err != nil {
		return false, err
	}
	if set == nil {
		return false, nil
	}
	for _, raw := range strings.Split(set.DatasetIDs, ",") {
		if strings.TrimSpace(raw) == datasetID {
			return true, nil
		}
	}
	return false, nil
}

func calibrationExpired(cal *model.AnswerJudgeCalibration, now time.Time) bool {
	if cal == nil {
		return true
	}
	if cal.ReviewDueAt != nil && !now.Before(*cal.ReviewDueAt) {
		return true
	}
	return false
}

// Eval-judge registry administration (doc/develop/431 §5: permissions `eval-judge`).
// Every service entry taking an actor repeats the RBAC + same-tenant check so
// direct service callers cannot bypass the route middleware.
func (s *Service) ListAnswerJudgeProtocols(ctx context.Context, tenantID, actorID string) ([]model.AnswerJudgeProtocol, error) {
	if err := s.AuthorizeObject(ctx, actorID, "read", "eval-judge", tenantID, ""); err != nil {
		return nil, err
	}
	return s.Store.ListAnswerJudgeProtocols(ctx, tenantID)
}

func (s *Service) CreateAnswerJudgeProtocol(ctx context.Context, tenantID, actorID string, input model.AnswerJudgeProtocol) (*model.AnswerJudgeProtocol, error) {
	if err := s.AuthorizeObject(ctx, actorID, "manage", "eval-judge", tenantID, ""); err != nil {
		return nil, err
	}
	for _, required := range []string{input.ProtocolVersion, input.JudgeMethod, input.OutputSchemaJSON, input.PromptHash} {
		if strings.TrimSpace(required) == "" {
			return nil, httperr.BadRequest(40090, "protocol version, method, prompt hash and output schema are required")
		}
	}
	existing, err := s.Store.ListAnswerJudgeProtocols(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, row := range existing {
		if row.ProtocolVersion == input.ProtocolVersion {
			return nil, httperr.New(409, 40984, "answer judge protocol version already exists")
		}
		// A model or prompt change is a new protocol version; it invalidates the
		// calibration of the superseded version instead of silently reusing it.
		if row.Status == model.JudgeProtocolActive && row.JudgeMethod == input.JudgeMethod &&
			(row.ModelRoute != input.ModelRoute || row.ModelVersion != input.ModelVersion ||
				row.PromptVersion != input.PromptVersion || row.PromptHash != input.PromptHash) {
			if err := s.Store.RetireAnswerJudgeProtocol(ctx, tenantID, row.ID); err != nil {
				return nil, err
			}
			if err := s.Store.MarkProtocolCalibrationsStale(ctx, tenantID, row.ID); err != nil {
				return nil, err
			}
			_ = s.RecordAudit(ctx, &model.AuditLog{
				TenantID: tenantID, UserID: actorID, Action: "answer_judge_protocol.retire",
				Resource: "eval-judge", ResourceID: row.ID, Result: "SUCCESS",
				DetailJSON: lifecycleAuditDetail(map[string]interface{}{
					"protocol_version": row.ProtocolVersion, "superseded_by": input.ProtocolVersion,
					"reason": "model_or_prompt_changed",
				}),
			})
		}
	}
	now := time.Now().UTC()
	if input.ID == "" {
		input.ID = id.New()
	}
	input.TenantID = tenantID
	input.CreatedBy = actorID
	input.CreatedAt = now
	if input.Status == "" {
		input.Status = model.JudgeProtocolActive
	}
	if input.EffectiveAt.IsZero() {
		input.EffectiveAt = now
	}
	if err := s.Store.CreateAnswerJudgeProtocol(ctx, &input); err != nil {
		return nil, err
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "answer_judge_protocol.create",
		Resource: "eval-judge", ResourceID: input.ID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"protocol_version": input.ProtocolVersion, "judge_method": input.JudgeMethod,
			"model_route": input.ModelRoute, "model_version": input.ModelVersion,
			"prompt_version": input.PromptVersion, "prompt_hash": input.PromptHash,
		}),
	})
	return &input, nil
}

func (s *Service) ListAnswerJudgeCalibrations(ctx context.Context, tenantID, protocolID, actorID string) ([]model.AnswerJudgeCalibration, error) {
	if err := s.AuthorizeObject(ctx, actorID, "read", "eval-judge", tenantID, ""); err != nil {
		return nil, err
	}
	return s.Store.ListAnswerJudgeCalibrations(ctx, tenantID, protocolID)
}

func (s *Service) CreateAnswerJudgeCalibration(ctx context.Context, tenantID, actorID string, input model.AnswerJudgeCalibration) (*model.AnswerJudgeCalibration, error) {
	if err := s.AuthorizeObject(ctx, actorID, "manage", "eval-judge", tenantID, ""); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.ProtocolID) == "" || strings.TrimSpace(input.CalibrationSetVersion) == "" || strings.TrimSpace(input.CalibrationSetHash) == "" {
		return nil, httperr.BadRequest(40090, "protocol, calibration set version and hash are required")
	}
	if input.SampleCount <= 0 || strings.TrimSpace(input.Annotators) == "" || strings.TrimSpace(input.ConfusionJSON) == "" {
		return nil, httperr.BadRequest(40090, "sample count, annotators and confusion data are required")
	}
	protocol, err := s.Store.GetAnswerJudgeProtocol(ctx, tenantID, input.ProtocolID)
	if err != nil {
		return nil, err
	}
	if protocol == nil {
		return nil, httperr.NotFound("answer judge protocol not found")
	}
	if protocol.Status != model.JudgeProtocolActive || protocolExpired(protocol, time.Now().UTC()) {
		return nil, httperr.New(409, 41195, "inactive or expired protocol cannot accept new calibration")
	}
	now := time.Now().UTC()
	if input.ID == "" {
		input.ID = id.New()
	}
	input.TenantID = tenantID
	input.ProtocolID = protocol.ID
	input.CreatedBy = actorID
	input.CreatedAt = now
	if input.CalibratedAt.IsZero() {
		input.CalibratedAt = now
	}
	if input.Status == "" {
		input.Status = model.JudgeCalibrationValid
	}
	if err := s.Store.CreateAnswerJudgeCalibration(ctx, &input); err != nil {
		return nil, err
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "answer_judge_calibration.create",
		Resource: "eval-judge", ResourceID: input.ID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"protocol_id": protocol.ID, "calibration_set_version": input.CalibrationSetVersion,
			"sample_count": input.SampleCount, "agreement_rate": input.AgreementRate,
		}),
	})
	return &input, nil
}

// UpdateTenantEvalJudgePolicy validates calibration, threshold and blocking
// together: blocking without a valid, non-expired calibration or without an
// explicit threshold is rejected, never silently downgraded.
func (s *Service) UpdateTenantEvalJudgePolicy(ctx context.Context, tenantID, actorID string, input model.TenantEvalJudgePolicy) (*model.TenantEvalJudgePolicy, error) {
	if err := s.AuthorizeObject(ctx, actorID, "manage", "eval-judge", tenantID, ""); err != nil {
		return nil, err
	}
	mode := input.RetrievalRegressionMode
	if mode == "" {
		mode = model.RetrievalRegressionAdvisory
	}
	if mode != model.RetrievalRegressionAdvisory && mode != model.RetrievalRegressionEnforce {
		return nil, httperr.BadRequest(40090, "retrieval regression mode must be advisory or enforce")
	}
	if strings.TrimSpace(input.AnswerJudgeCalibrationID) != "" {
		calibration, err := s.Store.GetAnswerJudgeCalibration(ctx, tenantID, input.AnswerJudgeCalibrationID)
		if err != nil {
			return nil, err
		}
		if calibration == nil {
			return nil, httperr.NotFound("answer judge calibration not found")
		}
		if calibration.Status != model.JudgeCalibrationValid || calibrationExpired(calibration, time.Now().UTC()) {
			return nil, httperr.New(409, 41195, "calibration is stale or expired and cannot be enabled")
		}
		protocol, err := s.Store.GetAnswerJudgeProtocol(ctx, tenantID, calibration.ProtocolID)
		if err != nil {
			return nil, err
		}
		if protocol == nil || protocol.Status != model.JudgeProtocolActive || protocolExpired(protocol, time.Now().UTC()) {
			return nil, httperr.New(409, 41195, "judge protocol is inactive or expired; recalibration is required")
		}
	} else if input.AnswerJudgeBlocking {
		return nil, httperr.BadRequest(40090, "blocking requires a calibrated judge protocol")
	}
	if input.AnswerJudgeBlocking && input.AnswerJudgeThreshold == nil {
		return nil, httperr.BadRequest(40090, "blocking requires an explicit acceptance threshold")
	}
	row := &model.TenantEvalJudgePolicy{
		TenantID: tenantID, RetrievalRegressionMode: mode,
		AdvisoryAcceptRequired:   input.AdvisoryAcceptRequired,
		AnswerJudgeCalibrationID: strings.TrimSpace(input.AnswerJudgeCalibrationID),
		AnswerJudgeThreshold:     input.AnswerJudgeThreshold, AnswerJudgeBlocking: input.AnswerJudgeBlocking,
		UpdatedBy: actorID, UpdatedAt: time.Now().UTC(),
	}
	if err := s.Store.SaveTenantEvalJudgePolicy(ctx, row); err != nil {
		return nil, err
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "tenant_eval_judge_policy.update",
		Resource: "eval-judge", ResourceID: tenantID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"retrieval_regression_mode":   mode,
			"advisory_accept_required":    row.AdvisoryAcceptRequired,
			"answer_judge_calibration_id": row.AnswerJudgeCalibrationID,
			"answer_judge_blocking":       row.AnswerJudgeBlocking,
		}),
	})
	return row, nil
}

func protocolExpired(protocol *model.AnswerJudgeProtocol, now time.Time) bool {
	if protocol == nil {
		return true
	}
	if protocol.ExpiresAt != nil && !now.Before(*protocol.ExpiresAt) {
		return true
	}
	if protocol.ReviewDueAt != nil && !now.Before(*protocol.ReviewDueAt) {
		return true
	}
	return false
}

// KnowledgeValidationWait is returned as HTTP 202 when the bound eval set is
// not ready to run: no empty "pass" run is created (doc/develop/431 §4.3).
type KnowledgeValidationWait struct {
	Case       *model.KnowledgeChangeCase `json:"case"`
	WaitReason string                     `json:"wait_reason"`
	Accepted   bool                       `json:"accepted"`
	Run        *model.EvaluationRun       `json:"run,omitempty"`
	Gate       *QualityGateView           `json:"gate,omitempty"`
}

// EvalSetReadiness reports whether an eval set can be used by E2 validation.
func (s *Service) EvalSetReadiness(ctx context.Context, tenantID, evalSetID string) (ready bool, reason string, set *model.EvalSet, cases []model.EvalCase, err error) {
	if strings.TrimSpace(evalSetID) == "" {
		return false, "未绑定评估集，无法自动验证；请先建立评估集并确认用例。", nil, nil, nil
	}
	set, err = s.Store.GetEvalSet(ctx, tenantID, evalSetID)
	if err != nil {
		return false, "", nil, nil, err
	}
	if set == nil {
		return false, "评估集不存在或不可见。", nil, nil, nil
	}
	cases, err = s.Store.ListEvalCases(ctx, tenantID, set.ID)
	if err != nil {
		return false, "", nil, nil, err
	}
	confirmed := 0
	for _, item := range cases {
		if item.ConfirmedAt == nil {
			continue
		}
		if strings.TrimSpace(item.ExpectedAnswer) == "" && strings.TrimSpace(item.ExpectedKeywords) == "" && strings.TrimSpace(item.ExpectedCitationDocIDs) == "" {
			continue
		}
		confirmed++
	}
	if confirmed == 0 {
		return false, "评估集没有已确认且带期望答案/引用的用例，无法运行验证。", set, cases, nil
	}
	version, err := s.Store.GetEvaluationSetVersion(ctx, tenantID, set.ID, set.Version)
	if err != nil {
		return false, "", set, cases, err
	}
	if version == nil || version.Hash == "" || version.CasesSnapshotHash == "" {
		return false, "评估集版本/哈希未固定，无法运行验证。", set, cases, nil
	}
	caseVersions, err := s.Store.ListEvaluationCaseVersions(ctx, tenantID, set.ID, set.Version)
	if err != nil {
		return false, "", set, cases, err
	}
	if len(caseVersions) == 0 {
		return false, "评估集版本没有可执行的用例版本，无法运行验证。", set, cases, nil
	}
	return true, "", set, cases, nil
}

// RequestKnowledgeValidationForCase wires E2 validation to the existing
// evaluation run lifecycle. The readiness check happens before any run is
// created; an unready eval set returns an honest 202 wait (doc/develop/431 §4.3)
// and never creates an empty passing run.
func (s *Service) RequestKnowledgeValidationForCase(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64, decision, runID, evalSetID string) (*KnowledgeValidationWait, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if err := s.enforceImpactRetrievalPrecheck(ctx, tenantID, actorID, item); err != nil {
		return nil, err
	}
	gate, err := s.EvaluateQualityGates(ctx, tenantID, item.AssetID, nil, item.ImpactLevel)
	if err != nil {
		return nil, err
	}
	ready, waitReason, set, _, err := s.EvalSetReadiness(ctx, tenantID, evalSetID)
	if err != nil {
		return nil, err
	}
	if !ready {
		if expectedVersion == item.RowVersion {
			item.State = model.CaseStateValidationPending
			item.ValidationCoverage = "insufficient_sample"
			item.ValidationWaitReason = truncateForAudit(waitReason, 500)
			item.ValidationEvalSetID = evalSetID
			item.UpdatedBy = actorID
			item.UpdatedAt = time.Now().UTC()
			if saveErr := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.validation_wait"); saveErr != nil {
				return nil, saveErr
			}
		}
		if item.ImpactLevel == model.ImpactLevelHigh || item.ImpactLevel == model.ImpactLevelCritical {
			if gate.RetrievalRegression.Status == model.QualityCheckAdvisory && item.RiskAcceptedBy == nil {
				waitReason = waitReason + "；检索回归为 advisory，需显式接受风险后才能继续。"
			}
		}
		return &KnowledgeValidationWait{Case: item, WaitReason: waitReason, Accepted: false, Gate: gate}, nil
	}
	now := time.Now().UTC()
	setVersion, err := s.Store.GetEvaluationSetVersion(ctx, tenantID, set.ID, set.Version)
	if err != nil {
		return nil, err
	}
	binding := map[string]interface{}{
		"case_id": item.ID, "asset_type": item.AssetType, "asset_id": item.AssetID,
		"target_version_id": item.TargetVersionID, "knowledge_version": item.TargetVersionID,
		"assistant_release_id": item.ValidationRunID, "retrieval_config_version": "",
		"eval_set_id": set.ID, "eval_set_version": set.Version,
	}
	evalSetHash := ""
	if setVersion != nil {
		evalSetHash = setVersion.Hash
		binding["eval_set_hash"] = evalSetHash
	}
	configJSON, _ := json.Marshal(map[string]interface{}{
		"contract_version": "v1", "answer_correctness_method": "expected_evidence_match",
		"require_citation_precision": true, "min_samples": 1, "binding": binding,
	})
	run := &model.EvaluationRun{
		ID: id.New(), TenantID: tenantID, EvalSetID: set.ID, EvalSetVersion: set.Version,
		EvalSetHash: evalSetHash, EvaluationScope: "knowledge_change",
		Capability: "knowledge_change_validation", ExecutionMode: "paired_ab",
		ExecutionConfig: string(configJSON), Status: model.EvaluationRunQueued,
		Actor: actorID, CreatedAt: now, UpdatedAt: now,
		EvaluationPolicyVersion: "knowledge_change_v1", EvaluationPolicyHash: evalSetHash,
		AggregationPolicyVersion: "knowledge_change_v1", AggregationPolicyHash: evalSetHash,
	}
	if runID != "" {
		run.ID = runID
	}
	if err := s.Store.CreateEvaluationRun(ctx, run); err != nil {
		return nil, err
	}
	if err := s.Store.StartEvaluationRun(ctx, run.ID); err != nil {
		return nil, err
	}
	item.ValidationRunID = run.ID
	item.ValidationEvalSetID = set.ID
	item.ValidationCoverage = "evaluation_pending"
	item.ValidationDecision = decision
	item.ValidationWaitReason = ""
	item.UpdatedBy = actorID
	item.UpdatedAt = now
	// The case never moves to approval_pending here: only the completed
	// evaluation run may turn validation into pass/fail (doc/develop/431 §4.3).
	item.State = model.CaseStateValidationPending
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.validation"); err != nil {
		return nil, err
	}
	if err := s.enqueueScopedEvaluationRun(ctx, run); err != nil {
		return nil, err
	}
	return &KnowledgeValidationWait{Case: item, Accepted: true, Run: run, Gate: gate}, nil
}

// SyncChangeCaseValidationRun writes an evaluation run's terminal verdict back
// onto the E2 change case that spawned it. Infrastructure failures stay
// retryable (failed run, decision unchanged); a completed run with a scored
// fail moves to validation_failed; wait/insufficient keeps validation_pending.
func (s *Service) SyncChangeCaseValidationRun(ctx context.Context, tenantID, runID string) error {
	run, err := s.Store.GetEvaluationRun(ctx, tenantID, runID)
	if err != nil || run == nil {
		return err
	}
	if run.EvaluationScope != "knowledge_change" {
		return nil
	}
	item, err := s.Store.GetChangeCaseByValidationRun(ctx, tenantID, runID)
	if err != nil || item == nil {
		return err
	}
	if isTerminalCaseState(item.State) || item.State == model.CaseStatePublished {
		return nil
	}
	expected := item.RowVersion
	now := time.Now().UTC()
	item.ValidationRunID = run.ID
	item.UpdatedBy = "system"
	item.UpdatedAt = now
	switch run.Status {
	case model.EvaluationRunFailed:
		item.State = model.CaseStateValidationPending
		item.ValidationCoverage = "evaluation_infra_failed"
		item.ValidationDecision = ""
		item.ValidationWaitReason = truncateForAudit(run.GateReason, 500)
		if item.ValidationWaitReason == "" {
			item.ValidationWaitReason = "评估运行基础设施失败，可重试。"
		}
	case model.EvaluationRunCompleted:
		switch run.GateStatus {
		case model.EvaluationGatePass:
			item.ValidationCoverage = "evaluation_reference"
			item.ValidationDecision = "pass"
			item.ValidationWaitReason = ""
			gate, gateErr := s.EvaluateQualityGates(ctx, tenantID, item.AssetID, nil, item.ImpactLevel)
			if gateErr != nil {
				return gateErr
			}
			switch gate.RetrievalRegression.Status {
			case model.QualityCheckPassed:
				item.State = model.CaseStateApprovalPending
			case model.QualityCheckAdvisory:
				if item.RiskAcceptedBy == nil {
					item.State = model.CaseStateValidationPending
					item.ValidationCoverage = "advisory_acceptance_required"
					item.ValidationWaitReason = "检索回归为 advisory，需显式接受风险后才能进入审批。"
				} else {
					item.State = model.CaseStateApprovalPending
				}
			case model.QualityCheckBlocking:
				item.State = model.CaseStateValidationFailed
				item.ValidationDecision = "fail"
				item.ValidationWaitReason = "租户策略 enforce：检索回归阻断。"
			default:
				item.State = model.CaseStateValidationPending
				item.ValidationCoverage = "insufficient_evidence"
				item.ValidationWaitReason = gate.RetrievalRegression.Detail
			}
		case model.EvaluationGateWait:
			item.State = model.CaseStateValidationPending
			item.ValidationCoverage = "insufficient_sample"
			item.ValidationDecision = ""
			item.ValidationWaitReason = truncateForAudit(run.GateReason, 500)
			if item.ValidationWaitReason == "" {
				item.ValidationWaitReason = "评估样本不足，无法给出通过/不通过结论。"
			}
		default:
			item.State = model.CaseStateValidationFailed
			item.ValidationCoverage = "evaluation_reference"
			item.ValidationDecision = "fail"
			item.ValidationWaitReason = truncateForAudit(run.GateReason, 500)
		}
	default:
		return nil
	}
	if err := s.saveCaseCAS(ctx, item, expected, "knowledge_change_case.validation_result"); err != nil {
		return err
	}
	return nil
}
