package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// Built-in LLM semantic answer judge (TASK-e3-phase2, doc/develop/431 §4.4).
//
// The judge scores only the ActualAnswer already captured on an evaluation run
// (`manual_result`); it never fabricates answers and never rewrites the immutable
// evaluation result rows. Every execution is appended to rgx_answer_judge_run keyed
// by (evaluation_run, protocol, calibration) so a retried manual/automatic trigger
// returns the same run. The judge model must be observable: the protocol's
// model_route/model_version must resolve to a registered provider instance, the
// call goes directly to that provider, and the response must echo the model name.

type AnswerJudgeCaseResult struct {
	CaseResultID string   `json:"case_result_id"`
	CaseID       string   `json:"case_id"`
	Question     string   `json:"question"`
	Verdict      string   `json:"verdict"`
	Reason       string   `json:"reason,omitempty"`
	Evidence     []string `json:"evidence,omitempty"`
	Error        string   `json:"error,omitempty"`
}

// RequestAnswerJudge queues (or returns the existing) judge run for a completed
// manual_result evaluation run using the tenant's currently enabled calibrated
// protocol.
func (s *Service) RequestAnswerJudge(ctx context.Context, tenantID, actorID, evaluationRunID string) (*model.AnswerJudgeRun, error) {
	if strings.TrimSpace(evaluationRunID) == "" {
		return nil, httperr.BadRequest(40090, "evaluation_run_id is required")
	}
	evalRun, err := s.Store.GetEvaluationRun(ctx, tenantID, evaluationRunID)
	if err != nil {
		return nil, err
	}
	if evalRun == nil {
		return nil, httperr.NotFound("evaluation run not found")
	}
	if err := s.enforceEvalSetIDReadableByActor(ctx, tenantID, actorID, evalRun.EvalSetID); err != nil {
		return nil, err
	}
	if evalRun.Status != model.EvaluationRunCompleted {
		return nil, httperr.BadRequest(40090, "only a completed evaluation run can be judged")
	}
	if evalRun.ExecutionMode != "manual_result" {
		return nil, httperr.BadRequest(40090, "answer judge scores manual_result evaluation runs")
	}
	results, err := s.Store.ListEvaluationCaseResults(ctx, tenantID, evalRun.ID)
	if err != nil {
		return nil, err
	}
	withAnswers := 0
	for _, result := range results {
		if strings.TrimSpace(result.ActualAnswer) != "" {
			withAnswers++
		}
	}
	if withAnswers == 0 {
		return nil, httperr.BadRequest(40090, "evaluation run has no actual answers to judge")
	}
	policy, err := s.GetTenantEvalJudgePolicy(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(policy.AnswerJudgeCalibrationID) == "" {
		return nil, httperr.BadRequest(40090, "no calibrated answer judge is enabled for this tenant")
	}
	calibration, err := s.Store.GetAnswerJudgeCalibration(ctx, tenantID, policy.AnswerJudgeCalibrationID)
	if err != nil {
		return nil, err
	}
	if calibration == nil || calibration.Status != model.JudgeCalibrationValid || calibrationExpired(calibration, time.Now().UTC()) {
		return nil, httperr.BadRequest(40090, "enabled answer judge calibration is stale or expired")
	}
	protocol, err := s.Store.GetAnswerJudgeProtocol(ctx, tenantID, calibration.ProtocolID)
	if err != nil {
		return nil, err
	}
	if protocol == nil || protocol.Status != model.JudgeProtocolActive || protocolExpired(protocol, time.Now().UTC()) {
		return nil, httperr.BadRequest(40090, "answer judge protocol is inactive or expired")
	}
	if protocol.JudgeMethod != model.JudgeMethodLLMSemanticV1 {
		return nil, httperr.BadRequest(40090, "answer judge protocol method must be "+model.JudgeMethodLLMSemanticV1)
	}
	now := time.Now().UTC()
	run := &model.AnswerJudgeRun{
		ID: id.New(), TenantID: tenantID, EvaluationRunID: evalRun.ID,
		ProtocolID: protocol.ID, CalibrationID: calibration.ID,
		ProtocolVersion: protocol.ProtocolVersion, CalibrationVersion: calibration.CalibrationSetVersion,
		EvalSetID: evalRun.EvalSetID, JudgeMethod: protocol.JudgeMethod,
		ModelRoute: protocol.ModelRoute, ModelVersion: protocol.ModelVersion,
		PromptVersion: protocol.PromptVersion, PromptHash: protocol.PromptHash,
		Status: model.JudgeRunQueued, CreatedBy: actorID, CreatedAt: now, UpdatedAt: now,
	}
	created, existing, err := s.Store.CreateAnswerJudgeRunIfAbsent(ctx, run)
	if err != nil {
		return nil, err
	}
	if !created {
		return existing, nil
	}
	payload, _ := json.Marshal(map[string]string{"answer_judge_run_id": run.ID})
	if _, err := s.Store.EnqueueJob(ctx, &model.Job{
		Kind: model.JobKindAnswerJudge, Key: "answer_judge:" + run.ID,
		TenantID: tenantID, Payload: string(payload),
	}); err != nil {
		return nil, httperr.Internal("enqueue answer judge failed")
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "answer_judge_run.create",
		Resource: "eval-judge", ResourceID: run.ID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"evaluation_run_id": evalRun.ID, "protocol_id": protocol.ID,
			"calibration_id": calibration.ID,
		}),
	})
	return run, nil
}

// answerJudgeAutoRun reports whether the tenant opted into automatic judging.
func (s *Service) answerJudgeAutoRun(ctx context.Context) bool {
	revision, err := s.Store.GetCurrentSettingRevision(ctx)
	if err != nil {
		return false
	}
	var snapshot map[string]interface{}
	if revision == nil {
		snapshot = defaultSystemSettingsSnapshot()
	} else if err := json.Unmarshal([]byte(revision.SnapshotJSON), &snapshot); err != nil {
		return false
	}
	snapshot = withDefaultSettingGroups(snapshot)
	group := settingGroup(snapshot, "answer_judge")
	if group == nil {
		return false
	}
	enabled, _ := group["auto_run"].(bool)
	return enabled
}

// ListAnswerJudgeRuns returns judge runs newest first.
func (s *Service) ListAnswerJudgeRuns(ctx context.Context, tenantID, evaluationRunID string, page, pageSize int, actorIDs ...string) ([]model.AnswerJudgeRun, int64, error) {
	ids, restricted, err := s.evalSetIDsForActor(ctx, tenantID, knowledgeOpsActorID(actorIDs))
	if err != nil {
		return nil, 0, err
	}
	if restricted {
		return s.Store.ListAnswerJudgeRuns(ctx, tenantID, evaluationRunID, page, pageSize, ids...)
	}
	return s.Store.ListAnswerJudgeRuns(ctx, tenantID, evaluationRunID, page, pageSize)
}

func (s *Service) GetAnswerJudgeRun(ctx context.Context, tenantID, runID string, actorIDs ...string) (*model.AnswerJudgeRun, error) {
	run, err := s.Store.GetAnswerJudgeRun(ctx, tenantID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, httperr.NotFound("answer judge run not found")
	}
	if err := s.enforceEvalSetIDReadableByActor(ctx, tenantID, knowledgeOpsActorID(actorIDs), run.EvalSetID); err != nil {
		return nil, err
	}
	return run, nil
}

type answerJudgeWorker struct {
	svc *Service
}

func (w *answerJudgeWorker) Kind() string { return model.JobKindAnswerJudge }

func (w *answerJudgeWorker) Run(ctx context.Context, job *model.Job) error {
	var payload struct {
		RunID string `json:"answer_judge_run_id"`
	}
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil || payload.RunID == "" {
		return fmt.Errorf("invalid answer judge payload")
	}
	return w.svc.ExecuteAnswerJudgeRun(ctx, job.TenantID, payload.RunID)
}

// resolveAnswerJudgeTransport resolves a protocol's model declaration to a direct
// provider transport. Supported declarations:
//  1. `<model>@<instance>[@<provider>]` (the report review reference convention)
//  2. `<instance>` with `model_version` as the model name
//  3. `<instance>@<provider>` with `model_version` as the model name
//
// Any failure means the judge cannot name the model that answered, so the run
// degrades to unverifiable instead of claiming a verdict.
func (s *Service) resolveAnswerJudgeTransport(ctx context.Context, tenantID string, protocol *model.AnswerJudgeProtocol) (assuranceReviewTransport, error) {
	route := strings.TrimSpace(protocol.ModelRoute)
	version := strings.TrimSpace(protocol.ModelVersion)
	if route == "" {
		return nil, fmt.Errorf("judge protocol declares no model_route")
	}
	parts := strings.Split(route, "@")
	candidates := make([]ReportModelRef, 0, 2)
	switch len(parts) {
	case 1:
		if version == "" {
			return nil, fmt.Errorf("judge protocol model_route %q has no instance and model_version is empty", route)
		}
		candidates = append(candidates, ReportModelRef{Name: version, Instance: route})
	case 2:
		candidates = append(candidates, ReportModelRef{Name: strings.TrimSpace(parts[0]), Instance: strings.TrimSpace(parts[1])})
		if version != "" {
			candidates = append(candidates, ReportModelRef{Name: version, Instance: strings.TrimSpace(parts[0]), Provider: strings.TrimSpace(parts[1])})
		}
	case 3:
		candidates = append(candidates, ReportModelRef{
			Name: strings.TrimSpace(parts[0]), Instance: strings.TrimSpace(parts[1]), Provider: strings.TrimSpace(parts[2]),
		})
		if version != "" {
			candidates = append(candidates, ReportModelRef{
				Name: version, Instance: strings.TrimSpace(parts[1]), Provider: strings.TrimSpace(parts[2]),
			})
		}
	default:
		return nil, fmt.Errorf("judge protocol model_route %q is not a valid model@instance[@provider] reference", route)
	}
	lastReason := ""
	for _, ref := range candidates {
		if strings.TrimSpace(ref.Name) == "" || strings.TrimSpace(ref.Instance) == "" {
			continue
		}
		resolved := s.resolveAssuranceReviewRoute(ctx, tenantID, ref)
		if resolved.Direct() {
			return newDirectReviewTransport(s, resolved), nil
		}
		lastReason = resolved.Reason
	}
	if lastReason == "" {
		lastReason = "model reference is incomplete"
	}
	return nil, fmt.Errorf("judge model route is not an observable registered provider: %s", lastReason)
}

func (s *Service) answerJudgePrompt(protocol *model.AnswerJudgeProtocol, question, expectedAnswer, expectedKeywords, expectedCitationDocIDs, actualAnswer, references string) string {
	var b strings.Builder
	b.WriteString("你是企业知识问答的回答判分器。请根据给定材料判断“实际回答”是否回答了问题且与期望一致。\n")
	b.WriteString("只依据下列材料判断，不要引入外部知识。\n")
	b.WriteString("只输出一个 JSON 对象，不要输出 Markdown、解释或任何额外文字。\n")
	b.WriteString("JSON 契约：{\"verdict\":\"pass|fail|uncertain\",\"reason\":\"简短理由\",\"evidence\":[\"支持判断的证据片段或引用\"]}。\n")
	b.WriteString("verdict 只能是 pass（回答正确）、fail（回答错误）、uncertain（材料不足以判断）。evidence 必须是非空字符串数组。\n")
	b.WriteString("判分协议提示词版本：")
	b.WriteString(protocol.PromptVersion)
	b.WriteString("；输出契约：")
	b.WriteString(protocol.OutputSchemaJSON)
	b.WriteString("\n\n[问题]\n")
	b.WriteString(question)
	b.WriteString("\n\n[期望答案]\n")
	b.WriteString(expectedAnswer)
	b.WriteString("\n\n[期望关键词]\n")
	b.WriteString(expectedKeywords)
	b.WriteString("\n\n[期望引用文档]\n")
	b.WriteString(expectedCitationDocIDs)
	b.WriteString("\n\n[实际回答]\n")
	b.WriteString(actualAnswer)
	b.WriteString("\n\n[回答引用/材料]\n")
	b.WriteString(references)
	return b.String()
}

type parsedJudgeOutput struct {
	Verdict  string   `json:"verdict"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

// parseAnswerJudgeOutput enforces the strict JSON output contract. Any parse
// failure, unknown field, missing reason/evidence or invalid verdict returns an
// error, which the caller records as `unverifiable` and marks the run degraded.
func parseAnswerJudgeOutput(raw string) (parsedJudgeOutput, error) {
	var out parsedJudgeOutput
	decoder := json.NewDecoder(strings.NewReader(strings.TrimSpace(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		return out, fmt.Errorf("output is not the judge JSON contract: %v", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return out, fmt.Errorf("output contains trailing content after the judge JSON object")
	}
	switch strings.TrimSpace(out.Verdict) {
	case model.JudgeVerdictPass, model.JudgeVerdictFail, model.JudgeVerdictUncertain:
	default:
		return out, fmt.Errorf("output verdict %q is not pass, fail or uncertain", out.Verdict)
	}
	if strings.TrimSpace(out.Reason) == "" {
		return out, fmt.Errorf("output reason is empty")
	}
	if len(out.Evidence) == 0 {
		return out, fmt.Errorf("output evidence is empty")
	}
	for _, evidence := range out.Evidence {
		if strings.TrimSpace(evidence) == "" {
			return out, fmt.Errorf("output evidence contains an empty item")
		}
	}
	out.Verdict = strings.TrimSpace(out.Verdict)
	return out, nil
}

// ExecuteAnswerJudgeRun runs one queued judge execution and stores its terminal
// result. A terminal run is never re-executed; a retry of an in-flight run is
// allowed to proceed because the per-case output is deterministic to store once.
func (s *Service) ExecuteAnswerJudgeRun(ctx context.Context, tenantID, runID string) error {
	run, err := s.Store.GetAnswerJudgeRun(ctx, tenantID, runID)
	if err != nil {
		return err
	}
	if run == nil {
		return httperr.NotFound("answer judge run not found")
	}
	switch run.Status {
	case model.JudgeRunCompleted, model.JudgeRunDegraded, model.JudgeRunFailed:
		return nil
	case model.JudgeRunQueued:
		started, err := s.Store.MarkAnswerJudgeRunStarted(ctx, tenantID, runID, time.Now().UTC())
		if err != nil {
			return err
		}
		if !started {
			reloaded, loadErr := s.Store.GetAnswerJudgeRun(ctx, tenantID, runID)
			if loadErr != nil {
				return loadErr
			}
			if reloaded != nil && reloaded.Status != model.JudgeRunRunning {
				return nil
			}
		}
	}
	evalRun, err := s.Store.GetEvaluationRun(ctx, tenantID, run.EvaluationRunID)
	if err != nil {
		return err
	}
	if evalRun == nil {
		s.failAnswerJudgeRun(ctx, tenantID, runID, "evaluation run disappeared")
		return nil
	}
	protocol, err := s.Store.GetAnswerJudgeProtocol(ctx, tenantID, run.ProtocolID)
	if err != nil {
		return err
	}
	if protocol == nil {
		s.failAnswerJudgeRun(ctx, tenantID, runID, "judge protocol disappeared")
		return nil
	}
	results, err := s.Store.ListEvaluationCaseResults(ctx, tenantID, evalRun.ID)
	if err != nil {
		return err
	}
	transport, routeErr := s.resolveAnswerJudgeTransport(ctx, tenantID, protocol)
	now := time.Now().UTC()
	completedAt := now
	caseResults := make([]AnswerJudgeCaseResult, 0, len(results))
	passed, failed, uncertain, unverifiable := 0, 0, 0, 0
	degradedReason := ""
	for _, result := range results {
		if strings.TrimSpace(result.ActualAnswer) == "" {
			continue
		}
		caseVersion, caseErr := s.Store.GetEvaluationCaseVersion(ctx, tenantID, result.CaseVersionID)
		if caseErr != nil {
			return caseErr
		}
		entry := AnswerJudgeCaseResult{CaseResultID: result.ID, CaseID: result.CaseID}
		if caseVersion != nil {
			entry.Question = caseVersion.Question
		}
		if routeErr != nil {
			entry.Verdict = model.JudgeVerdictUnverifiable
			entry.Error = routeErr.Error()
		} else {
			prompt := ""
			if caseVersion != nil {
				prompt = s.answerJudgePrompt(protocol, caseVersion.Question, caseVersion.ExpectedAnswer,
					caseVersion.ExpectedKeywords, caseVersion.ExpectedCitationDocIDs, result.ActualAnswer, result.References)
			} else {
				prompt = s.answerJudgePrompt(protocol, "", "", "", "", result.ActualAnswer, result.References)
			}
			raw, callErr := transport.Chat(ctx, prompt)
			if callErr != nil {
				entry.Verdict = model.JudgeVerdictUnverifiable
				entry.Error = callErr.Error()
			} else {
				parsed, parseErr := parseAnswerJudgeOutput(raw)
				if parseErr != nil {
					entry.Verdict = model.JudgeVerdictUnverifiable
					entry.Error = parseErr.Error()
				} else {
					entry.Verdict = parsed.Verdict
					entry.Reason = parsed.Reason
					entry.Evidence = parsed.Evidence
				}
			}
		}
		switch entry.Verdict {
		case model.JudgeVerdictPass:
			passed++
		case model.JudgeVerdictFail:
			failed++
		case model.JudgeVerdictUncertain:
			uncertain++
		default:
			unverifiable++
			if degradedReason == "" {
				degradedReason = entry.Error
			}
		}
		caseResults = append(caseResults, entry)
	}
	total := passed + failed + uncertain + unverifiable
	var accuracy *float64
	if total > 0 {
		value := float64(passed) / float64(total)
		accuracy = &value
	}
	degraded := unverifiable > 0
	status := model.JudgeRunCompleted
	if degraded {
		status = model.JudgeRunDegraded
	}
	if degradedReason == "" && degraded {
		degradedReason = "some cases were unverifiable"
	}
	rawResults, _ := json.Marshal(caseResults)
	updates := map[string]interface{}{
		"status": status, "total": total, "passed": passed, "failed": failed,
		"uncertain": uncertain, "unverifiable": unverifiable, "accuracy": accuracy,
		"degraded": degraded, "reason": truncateKnowledgeText(degradedReason, 512),
		"results_json": string(rawResults), "completed_at": completedAt,
	}
	if _, err := s.Store.CompleteAnswerJudgeRun(ctx, tenantID, runID, updates); err != nil {
		return err
	}
	return nil
}

func (s *Service) failAnswerJudgeRun(ctx context.Context, tenantID, runID, reason string) {
	if _, err := s.Store.CompleteAnswerJudgeRun(ctx, tenantID, runID, map[string]interface{}{
		"status": model.JudgeRunFailed, "reason": truncateKnowledgeText(reason, 512),
		"completed_at": time.Now().UTC(),
	}); err != nil {
		logger.Warn("answer judge run failed to record failure", "run_id", runID, "error", err)
	}
}

// autoRequestAnswerJudge is called after a manual_result run completes; it never
// fails the completion, only logs a warning when the opt-in judge cannot start.
func (s *Service) autoRequestAnswerJudge(ctx context.Context, tenantID string, run *model.EvaluationRun) {
	if run == nil || run.ExecutionMode != "manual_result" {
		return
	}
	if !s.answerJudgeAutoRun(ctx) {
		return
	}
	actor := run.Actor
	if strings.TrimSpace(actor) == "" {
		actor = "system"
	}
	if _, err := s.RequestAnswerJudge(ctx, tenantID, actor, run.ID); err != nil {
		logger.Warn("auto answer judge request skipped", "evaluation_run_id", run.ID, "error", err)
	}
}
