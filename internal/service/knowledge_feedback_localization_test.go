package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestFeedbackLocalizationJoinsExistingEvidence(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Localization Tenant")
	if err != nil {
		t.Fatal(err)
	}
	requestID := "req-localization"
	question := "差旅报销上限是多少？"

	excerpt := "差旅报销上限按城市等级执行，一线城市每晚六百元。"
	citation := model.AnswerCitation{
		ID: "cite-1", Title: "差旅制度", DatasetID: "dataset-1", DocumentID: "doc-1",
		DocumentVersion: "v3", ChunkID: "chunk-7",
		CitedContentExcerpt: excerpt, CitationLocator: "p.3#section-2",
		CitationContentHash: sha256Hex(excerpt),
	}
	pushdownCondition := map[string]interface{}{"field": "department", "value": "sales"}
	routing := &SensitivityRoutingEvidence{
		Policy: "sensitivity-routing.v1", Sensitivity: "internal", Rank: 1,
		TopK: 8, TopN: 4, Reason: "policy_applied",
	}
	delivery, err := svc.FinalizeAnswerDelivery(ctx, AnswerDeliveryInput{
		TenantID: tenant.ID, SessionID: "sess-1", AssistantID: "chat-app",
		PrincipalID: "user-1", Question: question, Model: "chat-model",
		RequestID: requestID, AnswerStatus: model.AnswerStatusAnswered,
		CompletionReason: model.CompletionReasonNormal, ReasonCode: "ANSWER_DELIVERED",
		Content: "依据差旅制度，报销上限为 500 元。", Citations: []model.AnswerCitation{citation},
		Limitations: []string{}, Actions: []map[string]interface{}{},
		Pushdown: &pushdownEvidence{
			Status: "applied", Policy: "retrieval-pushdown.v1", Condition: &pushdownCondition,
		},
		Routing: routing,
	})
	if err != nil {
		t.Fatalf("seed answer delivery: %v", err)
	}
	if err := svc.Store.UpsertTraceRun(ctx, &model.TraceRun{
		TenantID: tenant.ID, TraceID: "trace-localization", RequestID: requestID,
		SessionID: "sess-1", UserID: "user-1", AppType: "chat", AppID: "chat-app",
		Status: model.TraceRunCompleted,
	}); err != nil {
		t.Fatalf("seed trace: %v", err)
	}

	now := time.Now().UTC()
	logicalID := id.New()
	if err := svc.Store.CreateLogicalDocument(ctx, &model.LogicalDocument{
		ID: logicalID, TenantID: tenant.ID, DatasetID: "dataset-1", Name: "差旅制度",
		CreatedBy: "test", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed logical document: %v", err)
	}
	evalSetID, evalCaseID := id.New(), id.New()
	if err := svc.Store.CreateEvalCases(ctx, tenant.ID, []model.EvalCase{{
		ID: evalCaseID, TenantID: tenant.ID, EvalSetID: evalSetID, Question: question,
		Source: model.EvalSourceBadcase, SourceRequestID: requestID,
		Status: model.EvalStatusPublished, BindingStatus: "partial",
		SourceAnswerSnapshotID: delivery.Snapshot.ID,
		CreatedBy:              "test", CreatedAt: now, UpdatedAt: now,
	}}); err != nil {
		t.Fatalf("seed eval case: %v", err)
	}
	if _, err := svc.CreateEvidenceSnapshot(ctx, tenant.ID, "tester", EvidenceSnapshotInput{
		EvalCaseID: evalCaseID, DatasetIDs: []string{"dataset-1"},
		Dependencies: []EvidenceDependencyInput{{
			LogicalDocumentID: logicalID, BindingType: model.EvidenceBindingRetrieval,
		}},
		RetrievalPolicyVersion: "retrieval-v1", PromptVersion: "prompt-v1",
		ModelVersion: "model-v1", ParserPolicyVersion: "parser-v1",
		ToolPolicyVersion: "tool-v1", AuthorizationPolicyVersion: "authorization-v1",
	}); err != nil {
		t.Fatalf("seed evidence snapshot: %v", err)
	}

	event := &model.KnowledgeOpsEvent{
		RequestID: requestID, TenantID: tenant.ID, UserID: "user-1",
		AppType: "chat", AppID: "chat-app", SessionID: "sess-1",
		Question: question, QuestionHash: "hash-localization",
		AnswerExcerpt: "报销上限为 500 元", Status: model.KnowledgeOpsCompleted,
		CitationsCount: 1, FeedbackRating: model.FeedbackNegative,
		FeedbackAttribution: model.FeedbackAttributionRetrieval,
		AnswerabilityJSON:   `{"answerable":true,"confidence":0.4,"source":"model","abstain_reason":"none","citation_count":1,"distinct_docs":1}`,
		AbstainReason:       "none", EvalSetID: evalSetID, EvalCaseID: evalCaseID,
	}
	if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.InsertChatCitationAuditFindings(ctx, []model.ChatCitationAuditFinding{{
		TenantID: tenant.ID, RunID: "run-1", EventID: event.ID, RequestID: requestID,
		CitationID: "cite-1", DocumentID: "doc-1", ChunkID: "chunk-7",
		Verdict: model.ChatCitationVerdictUnsupported, Method: "mechanical",
		Reason: model.ChatCitationReasonExcerptAbsent, CreatedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("seed citation finding: %v", err)
	}

	view, err := svc.FeedbackLocalization(ctx, tenant.ID, event.ID, false)
	if err != nil {
		t.Fatalf("feedback localization: %v", err)
	}
	if view.Event.ID != event.ID || view.Diagnosis.Attribution != FeedbackAttributionRetrieval {
		t.Fatalf("unexpected event/diagnosis: %+v", view)
	}
	if view.Diagnosis.Basis != "negative_feedback_attribution" || len(view.Diagnosis.Signals) == 0 {
		t.Fatalf("diagnosis must carry its recorded basis: %+v", view.Diagnosis)
	}
	if !view.SnapshotFound || view.SnapshotID != delivery.Snapshot.ID {
		t.Fatalf("snapshot was not joined: %+v", view)
	}
	if len(view.Citations) != 1 || view.Citations[0].ChunkID != "chunk-7" ||
		view.Citations[0].CitationLocator != "p.3#section-2" ||
		view.Citations[0].CitationContentHash != sha256Hex(excerpt) {
		t.Fatalf("citation drill-down missing: %+v", view.Citations)
	}
	if view.Retrieval.TopSimilarity != nil {
		t.Fatalf("unmeasured similarity must stay nil, got %v", *view.Retrieval.TopSimilarity)
	}
	if !view.Retrieval.ProjectionRecorded || view.Retrieval.RetrievalPushdown == nil ||
		view.Retrieval.RetrievalPushdown.Status != "applied" ||
		view.Retrieval.RetrievalPushdown.Policy != "retrieval-pushdown.v1" {
		t.Fatalf("retrieval pushdown evidence missing: %+v", view.Retrieval)
	}
	if view.Retrieval.SensitivityRouting == nil || view.Retrieval.SensitivityRouting.Reason != "policy_applied" {
		t.Fatalf("sensitivity routing evidence missing: %+v", view.Retrieval.SensitivityRouting)
	}
	if len(view.CitationAudit) != 1 || view.CitationAudit[0].Reason != model.ChatCitationReasonExcerptAbsent {
		t.Fatalf("citation audit findings missing: %+v", view.CitationAudit)
	}
	if view.Trace == nil || view.Trace.TraceID != "trace-localization" {
		t.Fatalf("trace was not joined: %+v", view.Trace)
	}
	if view.EvalCase == nil || view.EvalCase.EvalCaseID != evalCaseID ||
		!view.EvalCase.EvidenceRecorded || view.EvalCase.StaleStatus != model.EvidenceStatusFresh ||
		len(view.EvalCase.Dependencies) != 1 || view.EvalCase.Dependencies[0].LogicalDocumentID != logicalID ||
		view.EvalCase.SnapshotHash == "" {
		t.Fatalf("eval case evidence bundle missing: %+v", view.EvalCase)
	}

	// The view is tenant-scoped: another tenant sees no event.
	other, err := svc.CreateTenant(ctx, "Other Tenant")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FeedbackLocalization(ctx, other.ID, event.ID, false); err == nil {
		t.Fatal("cross-tenant localization must be refused")
	} else {
		var appErr *httperr.Error
		if !errors.As(err, &appErr) || appErr.Status != 404 {
			t.Fatalf("cross-tenant error = %v, want 404", err)
		}
	}
}

func TestFeedbackLocalizationUnclassifiedAndNoSnapshot(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Empty Localization Tenant")
	if err != nil {
		t.Fatal(err)
	}
	event := &model.KnowledgeOpsEvent{
		RequestID: "req-empty", TenantID: tenant.ID, UserID: "user-1",
		AppType: "chat", AppID: "chat-app", SessionID: "sess-empty",
		Question: "没有信号的问题", QuestionHash: "hash-empty",
		Status: model.KnowledgeOpsCompleted, ReviewStatus: model.KnowledgeOpsReviewOpen,
	}
	if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	view, err := svc.FeedbackLocalization(ctx, tenant.ID, event.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if view.Diagnosis.Attribution != FeedbackAttributionUnclassified ||
		view.Diagnosis.Basis != "no_diagnostic_signal" ||
		!strings.Contains(view.Diagnosis.BasisDetail, "证据不足") {
		t.Fatalf("no-signal diagnosis must say so explicitly: %+v", view.Diagnosis)
	}
	if len(view.Diagnosis.Signals) != 0 {
		t.Fatalf("no-signal diagnosis must not invent evidence: %+v", view.Diagnosis.Signals)
	}
	if view.SnapshotFound || view.CitationsNote != "snapshot_not_recorded" {
		t.Fatalf("missing snapshot must be distinguishable from empty citations: %+v", view)
	}
	if len(view.Citations) != 0 || view.CitationAudit == nil || view.EvalCase != nil || view.Trace != nil {
		t.Fatalf("empty sections must remain explicitly empty: %+v", view)
	}
}

func TestFeedbackLocalizationDiagnosisPriorityAndReasons(t *testing.T) {
	// Negative feedback attribution wins over status/abstain signals and keeps the
	// original feedback value ("template" maps to generation without rewriting it).
	event := KnowledgeOpsEventView{KnowledgeOpsEvent: model.KnowledgeOpsEvent{
		Status: model.KnowledgeOpsFailed, FeedbackAttribution: model.FeedbackAttributionTemplate,
	}}
	diagnosis := diagnoseFeedbackLocalization(event, &AnswerabilityClaim{AbstainReason: AbstainReasonLowSimilarity}, nil)
	if diagnosis.Attribution != FeedbackAttributionGeneration {
		t.Fatalf("template feedback attribution = %q, want generation", diagnosis.Attribution)
	}
	if diagnosis.Signals[0].Value != model.FeedbackAttributionTemplate {
		t.Fatalf("original feedback value must be preserved: %+v", diagnosis.Signals[0])
	}

	// A failed turn without feedback is a generation problem; low similarity is a
	// retrieval problem; no_answer/no_evidence/self_abstain are knowledge gaps.
	cases := []struct {
		name  string
		event KnowledgeOpsEventView
		claim *AnswerabilityClaim
		want  string
	}{
		{"failed", KnowledgeOpsEventView{KnowledgeOpsEvent: model.KnowledgeOpsEvent{Status: model.KnowledgeOpsFailed}}, nil, FeedbackAttributionGeneration},
		{"no_answer status", KnowledgeOpsEventView{KnowledgeOpsEvent: model.KnowledgeOpsEvent{Status: model.KnowledgeOpsNoAnswer}}, nil, FeedbackAttributionKnowledge},
		{"low similarity", KnowledgeOpsEventView{KnowledgeOpsEvent: model.KnowledgeOpsEvent{Status: model.KnowledgeOpsCompleted}}, &AnswerabilityClaim{AbstainReason: AbstainReasonLowSimilarity}, FeedbackAttributionRetrieval},
		{"no evidence", KnowledgeOpsEventView{KnowledgeOpsEvent: model.KnowledgeOpsEvent{Status: model.KnowledgeOpsCompleted}}, &AnswerabilityClaim{AbstainReason: AbstainReasonNoEvidence}, FeedbackAttributionKnowledge},
		{"self abstain", KnowledgeOpsEventView{KnowledgeOpsEvent: model.KnowledgeOpsEvent{Status: model.KnowledgeOpsCompleted}}, &AnswerabilityClaim{AbstainReason: AbstainReasonSelfAbstain}, FeedbackAttributionKnowledge},
	}
	for _, testCase := range cases {
		got := diagnoseFeedbackLocalization(testCase.event, testCase.claim, nil)
		if got.Attribution != testCase.want {
			t.Fatalf("%s: attribution = %q, want %q", testCase.name, got.Attribution, testCase.want)
		}
	}

	// Citation audit reasons split by whether the evidence failed to exist/parse
	// (retrieval) or was not used/supported (generation); unknown reasons never
	// force a bucket.
	if citationAuditReasonAttribution(model.ChatCitationReasonEvidenceMissing) != FeedbackAttributionRetrieval {
		t.Fatal("missing evidence must attribute to retrieval")
	}
	if citationAuditReasonAttribution(model.ChatCitationReasonExcerptEmpty) != FeedbackAttributionRetrieval {
		t.Fatal("empty excerpt must attribute to retrieval")
	}
	if citationAuditReasonAttribution(model.ChatCitationReasonSemanticUnsupported) != FeedbackAttributionGeneration {
		t.Fatal("unsupported semantic citation must attribute to generation")
	}
	if citationAuditReasonAttribution("something_new") != FeedbackAttributionUnclassified {
		t.Fatal("unknown citation reason must not be force-classified")
	}

	// Only unsupported findings feed the diagnosis; a supported finding is context.
	findings := []model.ChatCitationAuditFinding{
		{Verdict: model.ChatCitationVerdictSupported, Reason: model.ChatCitationReasonAnswerContainsQuote},
		{Verdict: model.ChatCitationVerdictUnsupported, Reason: model.ChatCitationReasonEvidenceMissing},
	}
	got := diagnoseFeedbackLocalization(KnowledgeOpsEventView{KnowledgeOpsEvent: model.KnowledgeOpsEvent{Status: model.KnowledgeOpsCompleted}}, nil, findings)
	if got.Attribution != FeedbackAttributionRetrieval || got.Basis != "citation_audit_evidence_missing" {
		t.Fatalf("citation finding diagnosis = %+v", got)
	}
}
