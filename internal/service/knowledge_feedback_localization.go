package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Feedback localization is the read-only drill-down behind a badcase turn
// (doc/develop/427 §3, 432 §5): it joins the evidence that already exists —
// knowledge-ops ledger, answer snapshot, authorization projection, citation
// audit findings, trace run and eval-case evidence binding — into one view.
//
// It deliberately owns no table and writes nothing: a second evidence store
// would let the localization and the audit disagree about which answer was
// delivered. The diagnosis is a deterministic reading of recorded facts, not a
// model call, so the same event always yields the same attribution and basis.

const (
	FeedbackAttributionKnowledge    = "knowledge"
	FeedbackAttributionRetrieval    = "retrieval"
	FeedbackAttributionGeneration   = "generation"
	FeedbackAttributionUnclassified = "unclassified"
)

// FeedbackLocalizationSignal is one recorded fact used by the diagnosis. The
// UI shows every signal next to the attribution so a reader can see why the
// view named a layer instead of trusting an opaque label.
type FeedbackLocalizationSignal struct {
	Code     string `json:"code"`
	Source   string `json:"source"`
	Value    string `json:"value"`
	Supports string `json:"supports"`
}

type FeedbackLocalizationDiagnosis struct {
	Attribution string                       `json:"attribution"`
	Basis       string                       `json:"basis"`
	BasisDetail string                       `json:"basis_detail"`
	Signals     []FeedbackLocalizationSignal `json:"signals"`
}

type FeedbackLocalizationRetrieval struct {
	// TopSimilarity is nil when the turn recorded no measurable similarity.
	// 0 would read as "similarity was zero", which is a different statement.
	TopSimilarity       *float64                    `json:"top_similarity"`
	RetrievalPushdown   *model.RetrievalPushdown    `json:"retrieval_pushdown"`
	SensitivityRouting  *SensitivityRoutingEvidence `json:"sensitivity_routing"`
	ProjectionRecorded  bool                        `json:"projection_recorded"`
	Policy              string                      `json:"policy,omitempty"`
	ProjectionCreatedAt *string                     `json:"projection_created_at,omitempty"`
}

type FeedbackLocalizationEvalCase struct {
	EvalCaseID         string                     `json:"eval_case_id"`
	EvalSetID          string                     `json:"eval_set_id,omitempty"`
	Status             string                     `json:"status,omitempty"`
	BindingStatus      string                     `json:"binding_status,omitempty"`
	Source             string                     `json:"source,omitempty"`
	SourceRequestID    string                     `json:"source_request_id,omitempty"`
	EvidenceSnapshotID string                     `json:"evidence_snapshot_id,omitempty"`
	SnapshotHash       string                     `json:"snapshot_hash,omitempty"`
	StaleStatus        string                     `json:"stale_status,omitempty"`
	StaleDetectedAt    *string                    `json:"stale_detected_at,omitempty"`
	RevalidatedAt      *string                    `json:"revalidated_at,omitempty"`
	EvidenceRecorded   bool                       `json:"evidence_recorded"`
	Dependencies       []model.EvalCaseDependency `json:"dependencies"`
}

type FeedbackLocalizationView struct {
	Event         KnowledgeOpsEventView            `json:"event"`
	Diagnosis     FeedbackLocalizationDiagnosis    `json:"diagnosis"`
	SnapshotID    string                           `json:"snapshot_id,omitempty"`
	SnapshotFound bool                             `json:"snapshot_found"`
	Citations     []model.AnswerCitation           `json:"citations"`
	CitationsNote string                           `json:"citations_note,omitempty"`
	Retrieval     FeedbackLocalizationRetrieval    `json:"retrieval"`
	CitationAudit []model.ChatCitationAuditFinding `json:"citation_audit"`
	Trace         *model.TraceRun                  `json:"trace"`
	EvalCase      *FeedbackLocalizationEvalCase    `json:"eval_case"`
}

// FeedbackLocalization returns the read-only drill-down for one ledger event.
func (s *Service) FeedbackLocalization(ctx context.Context, tenantID, eventID string, scopeAll bool, actorIDs ...string) (*FeedbackLocalizationView, error) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" || len(eventID) > 32 {
		return nil, httperr.BadRequest(40000, "event id is required")
	}
	actorID := knowledgeOpsActorID(actorIDs)
	if actorID != "" {
		if err := s.RequireKnowledgeOpsContentAccess(ctx, actorID); err != nil {
			return nil, err
		}
	}
	scope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, err
	}
	event, err := s.Store.GetKnowledgeOpsEvent(ctx, tenantID, eventID, scopeAll, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	if event == nil {
		return nil, httperr.NotFound("knowledge ops event not found")
	}
	eventTenant := event.TenantID

	view := &FeedbackLocalizationView{
		Event:         KnowledgeOpsEventViews([]model.KnowledgeOpsEvent{*event})[0],
		Citations:     make([]model.AnswerCitation, 0),
		CitationAudit: make([]model.ChatCitationAuditFinding, 0),
	}
	claim := view.Event.Answerability

	snapshot, err := s.Store.GetAnswerSnapshotByRequest(ctx, eventTenant, event.RequestID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if snapshot != nil && snapshot.ID != "" {
		if err := s.enforceAnswerSnapshotDataScope(ctx, actorID, eventTenant, snapshot); err != nil {
			return nil, err
		}
		view.SnapshotID = snapshot.ID
		view.SnapshotFound = true
		if strings.TrimSpace(snapshot.CitationsJSON) != "" {
			var citations []model.AnswerCitation
			if unmarshalErr := json.Unmarshal([]byte(snapshot.CitationsJSON), &citations); unmarshalErr != nil {
				view.CitationsNote = "citations_json_unparseable"
			} else if citations != nil {
				view.Citations = citations
			}
		}
		// Re-verify the recorded projection summary before exposing it as
		// evidence: legacy authorization.v1 rows and stale hashes are replaced
		// by a fresh appended v2 projection (C-13/DS-29).
		projection, projectionErr := s.reverifyRecordedAuthorizationProjection(ctx, actorID, eventTenant, snapshot)
		if projectionErr != nil {
			return nil, projectionErr
		}
		if projection != nil && projection.ID != "" {
			view.Retrieval.ProjectionRecorded = true
			view.Retrieval.Policy = projection.PolicyVersion
			createdAt := projection.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")
			view.Retrieval.ProjectionCreatedAt = &createdAt
			if strings.TrimSpace(projection.RetrievalPushdownJSON) != "" {
				var pushdown model.RetrievalPushdown
				if unmarshalErr := json.Unmarshal([]byte(projection.RetrievalPushdownJSON), &pushdown); unmarshalErr == nil {
					view.Retrieval.RetrievalPushdown = &pushdown
				}
			}
			if strings.TrimSpace(projection.SensitivityRoutingJSON) != "" {
				var routing SensitivityRoutingEvidence
				if unmarshalErr := json.Unmarshal([]byte(projection.SensitivityRoutingJSON), &routing); unmarshalErr == nil {
					view.Retrieval.SensitivityRouting = &routing
				}
			}
		}
	} else {
		view.CitationsNote = "snapshot_not_recorded"
	}
	if event.TopSimilarity > 0 {
		similarity := event.TopSimilarity
		view.Retrieval.TopSimilarity = &similarity
	}

	findings, err := s.Store.ListChatCitationAuditFindingsByEvent(ctx, eventTenant, event.ID)
	if err != nil {
		return nil, err
	}
	if findings != nil {
		view.CitationAudit = findings
	}

	traces, _, err := s.Store.ListTraceRuns(ctx, eventTenant, false, 1, 1, repository.TraceRunFilter{RequestID: event.RequestID})
	if err != nil {
		return nil, err
	}
	if len(traces) > 0 {
		trace := traces[0]
		view.Trace = &trace
	}

	if strings.TrimSpace(event.EvalCaseID) != "" {
		view.EvalCase, err = s.feedbackLocalizationEvalCase(ctx, eventTenant, event)
		if err != nil {
			return nil, err
		}
	}

	view.Diagnosis = diagnoseFeedbackLocalization(view.Event, claim, view.CitationAudit)
	s.auditKnowledgeOpsContentRead(ctx, eventTenant, actorID, "knowledge_ops.event.localization.read", event.ID, map[string]interface{}{
		"scope_all": scopeAll,
	})
	return view, nil
}

func (s *Service) feedbackLocalizationEvalCase(ctx context.Context, tenantID string, event *model.KnowledgeOpsEvent) (*FeedbackLocalizationEvalCase, error) {
	out := &FeedbackLocalizationEvalCase{
		EvalCaseID:       event.EvalCaseID,
		EvalSetID:        event.EvalSetID,
		Dependencies:     make([]model.EvalCaseDependency, 0),
		EvidenceRecorded: false,
	}
	evalCase, err := s.Store.GetEvalCase(ctx, tenantID, event.EvalCaseID)
	if err != nil {
		return nil, err
	}
	if evalCase != nil {
		out.EvalSetID = evalCase.EvalSetID
		out.Status = evalCase.Status
		out.BindingStatus = evalCase.BindingStatus
		out.Source = evalCase.Source
		out.SourceRequestID = evalCase.SourceRequestID
	}
	bundle, err := s.Store.GetEvalCaseEvidenceBundle(ctx, tenantID, event.EvalCaseID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if bundle != nil && bundle.Evidence != nil {
		out.EvidenceRecorded = true
		out.EvidenceSnapshotID = bundle.Evidence.EvidenceSnapshotID
		out.StaleStatus = bundle.Evidence.StaleStatus
		if bundle.Evidence.StaleDetectedAt != nil {
			value := bundle.Evidence.StaleDetectedAt.UTC().Format("2006-01-02T15:04:05Z")
			out.StaleDetectedAt = &value
		}
		if bundle.Evidence.RevalidatedAt != nil {
			value := bundle.Evidence.RevalidatedAt.UTC().Format("2006-01-02T15:04:05Z")
			out.RevalidatedAt = &value
		}
		if bundle.Snapshot != nil {
			out.SnapshotHash = bundle.Snapshot.SnapshotHash
		}
		if bundle.Dependencies != nil {
			out.Dependencies = bundle.Dependencies
		}
	}
	return out, nil
}

func diagnoseFeedbackLocalization(event KnowledgeOpsEventView, claim *AnswerabilityClaim, findings []model.ChatCitationAuditFinding) FeedbackLocalizationDiagnosis {
	signals := make([]FeedbackLocalizationSignal, 0, 6)
	add := func(code, source, value, supports string) {
		if value == "" {
			return
		}
		signals = append(signals, FeedbackLocalizationSignal{
			Code: code, Source: source, Value: value, Supports: supports,
		})
	}

	if strings.TrimSpace(event.FeedbackAttribution) != "" {
		attribution := strings.TrimSpace(event.FeedbackAttribution)
		switch attribution {
		case FeedbackAttributionKnowledge, FeedbackAttributionRetrieval, FeedbackAttributionGeneration:
			add("negative_feedback_attribution", "feedback", attribution, attribution)
		case "template", "model":
			add("negative_feedback_attribution", "feedback", attribution, FeedbackAttributionGeneration)
		default:
			add("negative_feedback_attribution", "feedback", attribution, FeedbackAttributionUnclassified)
		}
	}
	if event.Status == model.KnowledgeOpsFailed {
		add("turn_failed", "turn_status", event.Status, FeedbackAttributionGeneration)
	}
	if event.Status == model.KnowledgeOpsNoAnswer {
		add("no_answer", "turn_status", event.Status, FeedbackAttributionKnowledge)
	}
	if claim != nil {
		switch claim.AbstainReason {
		case AbstainReasonNoAnswer:
			add("abstain_no_answer", "answerability", claim.AbstainReason, FeedbackAttributionKnowledge)
		case AbstainReasonSelfAbstain:
			add("abstain_self_abstain", "answerability", claim.AbstainReason, FeedbackAttributionKnowledge)
		case AbstainReasonNoEvidence:
			add("abstain_no_evidence", "answerability", claim.AbstainReason, FeedbackAttributionKnowledge)
		case AbstainReasonLowSimilarity:
			add("abstain_low_similarity", "answerability", claim.AbstainReason, FeedbackAttributionRetrieval)
		}
	}
	for _, finding := range findings {
		if finding.Verdict != model.ChatCitationVerdictUnsupported {
			continue
		}
		supports := citationAuditReasonAttribution(finding.Reason)
		add("citation_audit_"+finding.Reason, "citation_audit", finding.Reason, supports)
	}

	primary := FeedbackAttributionUnclassified
	basis := "no_diagnostic_signal"
	detail := "证据不足，未自动归因"
	for _, signal := range signals {
		if signal.Supports == FeedbackAttributionUnclassified {
			continue
		}
		primary = signal.Supports
		basis = signal.Code
		detail = localizationBasisDetail(signal)
		break
	}
	return FeedbackLocalizationDiagnosis{
		Attribution: primary,
		Basis:       basis,
		BasisDetail: detail,
		Signals:     signals,
	}
}

func citationAuditReasonAttribution(reason string) string {
	switch reason {
	case "evidence_missing", "excerpt_empty", "excerpt_hash_mismatch", "no_citations":
		return FeedbackAttributionRetrieval
	case "excerpt_absent_from_answer", "weak_overlap_unjudged", "semantic_unsupported":
		return FeedbackAttributionGeneration
	default:
		return FeedbackAttributionUnclassified
	}
}

func localizationBasisDetail(signal FeedbackLocalizationSignal) string {
	switch signal.Code {
	case "negative_feedback_attribution":
		return "用户反馈归因：" + signal.Value
	case "turn_failed":
		return "该轮回答执行失败"
	case "no_answer":
		return "该轮没有生成回答"
	case "abstain_no_answer":
		return "可回答性判定为无回答"
	case "abstain_self_abstain":
		return "模型主动拒答（诚实弃权）"
	case "abstain_no_evidence":
		return "有结论但未引用任何证据"
	case "abstain_low_similarity":
		return "引用存在但最高相似度低于证据门槛"
	case "citation_audit_evidence_missing":
		return "引用审计未找到对应证据"
	case "citation_audit_excerpt_empty":
		return "引用证据摘录为空"
	case "citation_audit_excerpt_hash_mismatch":
		return "引用摘录与证据哈希不一致"
	case "citation_audit_excerpt_absent_from_answer":
		return "回答未使用所引用的证据"
	case "citation_audit_weak_overlap_unjudged":
		return "回答与引用证据重叠不足，语义层未判定"
	case "citation_audit_semantic_unsupported":
		return "语义判定引用不支持回答"
	case "citation_audit_semantic_inconclusive":
		return "语义判定无法确认引用支持回答"
	default:
		return signal.Source + "：" + signal.Value
	}
}
