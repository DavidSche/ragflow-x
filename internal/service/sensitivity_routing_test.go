package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// The judging criterion for doc/develop/419 row 11 is one sentence: "the same
// question, under different sensitivity levels, routes to a different model and
// a different retrieval depth, and the degradation carries a readable reason".
// These tests pin each half of that sentence.

// TestSensitivityRoutingDifferentLevelsRouteDifferently is the criterion itself.
func TestSensitivityRoutingDifferentLevelsRouteDifferently(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()

	// Two datasets, two levels, one question. The lightest level is `internal`;
	// both levels are canonical and each reads its own rule.
	internalDS := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityInternal, false)
	confDS := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityConfidential, false)

	// One rule for each level: internal keeps the default depth, confidential is
	// capped. The point is the same question lands on different depths.
	if _, err := svc.SaveSensitivityRoutingPolicy(ctx, tenant.ID, "admin", SensitivityRoutingPolicyInput{
		Sensitivity: model.SensitivityInternal, MaxTopK: 20, MaxTopN: 10,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveSensitivityRoutingPolicy(ctx, tenant.ID, "admin", SensitivityRoutingPolicyInput{
		Sensitivity: model.SensitivityConfidential, MaxTopK: 2, MaxTopN: 4, MinSimilarityThreshold: 0.8,
	}); err != nil {
		t.Fatal(err)
	}

	internalReq := &ragflow.CompletionRequest{ChatID: "chat-1", Messages: []ragflow.Message{}}
	internalEvidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{internalDS.ID}, internalReq)
	if internalEvidence == nil || internalEvidence.Sensitivity != model.SensitivityInternal || internalEvidence.Reason != model.RoutingReasonCapApplied {
		t.Fatalf("internal evidence = %+v", internalEvidence)
	}
	if internalReq.TopK != 20 || internalReq.TopN != 10 {
		t.Fatalf("internal depth = top_k %d top_n %d, want 20/10", internalReq.TopK, internalReq.TopN)
	}

	confReq := &ragflow.CompletionRequest{ChatID: "chat-1", Messages: []ragflow.Message{}}
	confEvidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{confDS.ID}, confReq)
	if confEvidence == nil || confEvidence.Sensitivity != model.SensitivityConfidential || confEvidence.Reason != model.RoutingReasonCapApplied {
		t.Fatalf("confidential evidence = %+v", confEvidence)
	}
	if confReq.TopK != 2 || confReq.TopN != 4 || confReq.SimilarityThreshold != 0.8 {
		t.Fatalf("confidential depth = top_k %d top_n %d threshold %v, want 2/4/0.8",
			confReq.TopK, confReq.TopN, confReq.SimilarityThreshold)
	}
	if confReq.TopK == internalReq.TopK {
		t.Fatal("the same question under two levels ended up with the same depth")
	}
}

// TestSensitivityRoutingNoPolicyIsNotSilent pins the "no rule is not the
// default route" property: the evidence says so with its own reason.
func TestSensitivityRoutingNoPolicyIsNotSilent(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()
	ds := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityConfidential, false)

	req := &ragflow.CompletionRequest{ChatID: "chat-1"}
	evidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{ds.ID}, req)
	if evidence == nil {
		t.Fatal("expected evidence even without a rule")
	}
	if evidence.Reason != model.RoutingReasonNoPolicy {
		t.Fatalf("reason = %q, want %q", evidence.Reason, model.RoutingReasonNoPolicy)
	}
	if evidence.Sensitivity != model.SensitivityConfidential {
		t.Fatalf("sensitivity = %q, want confidential", evidence.Sensitivity)
	}
	// Nothing was applied to the request.
	if req.TopK != 0 || req.TopN != 0 || req.SimilarityThreshold != 0 {
		t.Fatalf("no rule must not change the request, got top_k %d top_n %d threshold %v",
			req.TopK, req.TopN, req.SimilarityThreshold)
	}
}

// TestSensitivityRoutingCapsOnlyTighten pins "a rule can never widen a retrieval".
func TestSensitivityRoutingCapsOnlyTighten(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()
	ds := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityRestricted, false)
	if _, err := svc.SaveSensitivityRoutingPolicy(ctx, tenant.ID, "admin", SensitivityRoutingPolicyInput{
		Sensitivity: model.SensitivityRestricted, MaxTopK: 8, MaxTopN: 4,
	}); err != nil {
		t.Fatal(err)
	}
	// The request already asked for fewer than the cap: the cap must not widen it.
	req := &ragflow.CompletionRequest{ChatID: "chat-1", TopK: 3, TopN: 2}
	evidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{ds.ID}, req)
	if req.TopK != 3 || req.TopN != 2 {
		t.Fatalf("cap widened the request: top_k %d top_n %d", req.TopK, req.TopN)
	}
	if evidence.TopK != 0 || evidence.TopN != 0 {
		t.Fatalf("evidence claims a cap that was not applied: %+v", evidence)
	}
}

// TestSensitivityRoutingEgressBlocksConfidential pins the other half of G8:
// a level at or above restricted must not leave the deployment.
func TestSensitivityRoutingEgressBlocksConfidential(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	svc.SetProviderURLPolicy(true)
	ctx := context.Background()
	ds := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityConfidential, false)

	// One provider with no egress class: fails closed to external.
	provider, err := svc.CreateModelProvider(ctx, tenant.ID, CreateModelProviderRequest{
		ProviderType: "openai", Name: "external-provider", BaseURL: "https://api.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if provider.EgressClass != "" {
		t.Fatalf("a fresh provider must carry no egress class, got %q", provider.EgressClass)
	}
	if _, err := svc.CreateModelRoute(ctx, tenant.ID, CreateModelRouteRequest{
		ProviderID: provider.ID, ModelAlias: "external-alias", TargetModel: "gpt-x",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveSensitivityRoutingPolicy(ctx, tenant.ID, "admin", SensitivityRoutingPolicyInput{
		Sensitivity: model.SensitivityConfidential, ModelAlias: "external-alias",
	}); err != nil {
		t.Fatal(err)
	}

	req := &ragflow.CompletionRequest{ChatID: "chat-1"}
	evidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{ds.ID}, req)
	if evidence.Reason != model.RoutingReasonEgressBlocked {
		t.Fatalf("reason = %q, want %q", evidence.Reason, model.RoutingReasonEgressBlocked)
	}
	if RoutingRefusalError(evidence) == nil {
		t.Fatal("an egress_blocked evidence must turn into a refusal")
	}
}

// TestSensitivityRoutingEgressLocalAllowsConfidential: declaring the provider
// local is what unlocks the route.
func TestSensitivityRoutingEgressLocalAllowsConfidential(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	svc.SetProviderURLPolicy(true)
	ctx := context.Background()
	ds := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityConfidential, false)

	provider, err := svc.CreateModelProvider(ctx, tenant.ID, CreateModelProviderRequest{
		ProviderType: "openai", Name: "local-provider", BaseURL: "https://local-provider.example/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetModelProviderEgressClass(ctx, tenant.ID, provider.ID, model.EgressClassLocal); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateModelRoute(ctx, tenant.ID, CreateModelRouteRequest{
		ProviderID: provider.ID, ModelAlias: "local-alias", TargetModel: "qwen",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveSensitivityRoutingPolicy(ctx, tenant.ID, "admin", SensitivityRoutingPolicyInput{
		Sensitivity: model.SensitivityConfidential, ModelAlias: "local-alias",
	}); err != nil {
		t.Fatal(err)
	}

	req := &ragflow.CompletionRequest{ChatID: "chat-1"}
	evidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{ds.ID}, req)
	if evidence.Reason != model.RoutingReasonRoutedBySensitivity {
		t.Fatalf("reason = %q, want %q", evidence.Reason, model.RoutingReasonRoutedBySensitivity)
	}
	if evidence.ModelAlias != "local-alias" || evidence.EgressClass != model.EgressClassLocal {
		t.Fatalf("evidence = %+v", evidence)
	}
	if RoutingRefusalError(evidence) != nil {
		t.Fatal("a routed evidence must not be a refusal")
	}
}

// TestSensitivityRoutingDisabledIsItsOwnReason: a rule an admin switched off is
// not the same as "no rule written".
func TestSensitivityRoutingDisabledIsItsOwnReason(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()
	ds := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityRestricted, false)
	disabled := false
	if _, err := svc.SaveSensitivityRoutingPolicy(ctx, tenant.ID, "admin", SensitivityRoutingPolicyInput{
		Sensitivity: model.SensitivityRestricted, MaxTopK: 5, Enabled: &disabled,
	}); err != nil {
		t.Fatal(err)
	}
	req := &ragflow.CompletionRequest{ChatID: "chat-1"}
	evidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{ds.ID}, req)
	if evidence.Reason != model.RoutingReasonPolicyDisabled {
		t.Fatalf("reason = %q, want %q", evidence.Reason, model.RoutingReasonPolicyDisabled)
	}
	if req.TopK != 0 {
		t.Fatalf("a disabled rule must not cap, got top_k %d", req.TopK)
	}
}

// TestSensitivityRankIsFailClosed: the routing adapter fails closed at
// top_secret for unknown or empty values (doc/develop/434 F3-02).
func TestSensitivityRankIsFailClosed(t *testing.T) {
	if model.SensitivityRank("") != 4 || model.SensitivityRank("  ") != 4 {
		t.Fatal("empty sensitivity must fail closed at top_secret (4)")
	}
	if model.SensitivityRank("mystery") != 4 {
		t.Fatal("unknown sensitivity must fail closed at top_secret (4)")
	}
	if model.SensitivityRank("public") >= model.SensitivityRank("confidential") {
		t.Fatal("public must rank below confidential")
	}
	if model.SensitivityRank(model.SensitivityTopSecret) != 4 {
		t.Fatal("top_secret must rank 4")
	}
}

// TestSensitivityRoutingTopSecretAndUnknownDataset pins F3-02/F3-04: top_secret
// is routable, and an unknown or empty dataset sensitivity is evaluated as
// top_secret instead of being skipped.
func TestSensitivityRoutingTopSecretAndUnknownDataset(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()
	top := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityTopSecret, false)
	if _, err := svc.SaveSensitivityRoutingPolicy(ctx, tenant.ID, "admin", SensitivityRoutingPolicyInput{
		Sensitivity: model.SensitivityTopSecret, MaxTopK: 1,
	}); err != nil {
		t.Fatal(err)
	}
	req := &ragflow.CompletionRequest{ChatID: "chat-1"}
	evidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{top.ID}, req)
	if evidence == nil || evidence.Sensitivity != model.SensitivityTopSecret || evidence.Rank != 4 {
		t.Fatalf("top_secret evidence = %+v", evidence)
	}
	if evidence.Reason != model.RoutingReasonCapApplied || req.TopK != 1 {
		t.Fatalf("top_secret policy did not apply: %+v top_k=%d", evidence, req.TopK)
	}
	if evidence.Policy != "sensitivity-routing.v2" {
		t.Fatalf("new evidence must carry v2, got %q", evidence.Policy)
	}

	unknown := svc.mustCreatePushdownDataset(t, tenant.ID, "mystery-level", false)
	unknownEvidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{unknown.ID}, &ragflow.CompletionRequest{ChatID: "chat-1"})
	if unknownEvidence == nil || unknownEvidence.Sensitivity != model.SensitivityTopSecret || unknownEvidence.Rank != 4 {
		t.Fatalf("unknown dataset sensitivity must fail closed at top_secret: %+v", unknownEvidence)
	}
	empty := svc.mustCreatePushdownDataset(t, tenant.ID, "", false)
	emptyEvidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{empty.ID}, &ragflow.CompletionRequest{ChatID: "chat-1"})
	if emptyEvidence == nil || emptyEvidence.Sensitivity != model.SensitivityTopSecret || emptyEvidence.Rank != 4 {
		t.Fatalf("empty dataset sensitivity must fail closed at top_secret: %+v", emptyEvidence)
	}
}

// TestSensitivityRoutingStoredUnknownPolicyEvaluatedAsTopSecret pins that a
// legacy policy row with a non-canonical sensitivity participates as top_secret.
func TestSensitivityRoutingStoredUnknownPolicyEvaluatedAsTopSecret(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()
	ds := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityTopSecret, false)
	row := &model.SensitivityRoutingPolicy{
		ID: "legacy-policy", TenantID: tenant.ID, Sensitivity: "legacy-secret",
		Enabled: true, CreatedBy: "legacy",
	}
	if err := svc.Store.UpsertSensitivityRoutingPolicy(ctx, row); err != nil {
		t.Fatal(err)
	}
	req := &ragflow.CompletionRequest{ChatID: "chat-1"}
	evidence := svc.applySensitivityRouting(ctx, tenant.ID, []string{ds.ID}, req)
	if evidence == nil || evidence.Reason != model.RoutingReasonRoutedBySensitivity {
		t.Fatalf("stored unknown policy must be evaluated as top_secret: %+v", evidence)
	}
}

// TestValidateSensitivityRoutingPolicyRefusesBadInputs pins the field-level refusals.
func TestValidateSensitivityRoutingPolicyRefusesBadInputs(t *testing.T) {
	cases := []struct {
		name string
		in   SensitivityRoutingPolicyInput
	}{
		{"unknown level", SensitivityRoutingPolicyInput{Sensitivity: "secret"}},
		{"negative top_k", SensitivityRoutingPolicyInput{Sensitivity: model.SensitivityPublic, MaxTopK: -1}},
		{"similarity above 1", SensitivityRoutingPolicyInput{Sensitivity: model.SensitivityPublic, MinSimilarityThreshold: 1.5}},
		{"similarity below 0", SensitivityRoutingPolicyInput{Sensitivity: model.SensitivityPublic, MinSimilarityThreshold: -0.1}},
	}
	for _, tc := range cases {
		if err := ValidateSensitivityRoutingPolicyInput(tc.in); err == nil {
			t.Errorf("%s: expected refusal", tc.name)
		}
	}
}

// TestEgressClassNormalization pins the fail-closed read.
func TestEgressClassNormalization(t *testing.T) {
	if model.NormalizeEgressClass("") != model.EgressClassExternal {
		t.Fatal("empty egress class must normalize to external")
	}
	if model.NormalizeEgressClass("LOCAL") != model.EgressClassLocal {
		t.Fatal("LOCAL must normalize to local")
	}
	if model.NormalizeEgressClass("anything") != model.EgressClassExternal {
		t.Fatal("unknown egress class must normalize to external")
	}
}

// TestSensitivityRoutingEvidenceSerializes pins the persisted evidence shape.
func TestSensitivityRoutingEvidenceSerializes(t *testing.T) {
	evidence := &SensitivityRoutingEvidence{
		Policy: model.SensitivityRoutingPolicyVersion, Sensitivity: model.SensitivityConfidential,
		Rank: 3, ModelAlias: "local-qwen", TopK: 4, TopN: 8,
		EgressClass: model.EgressClassLocal, Reason: model.RoutingReasonCapApplied,
	}
	raw := routingEvidenceJSON(evidence)
	if raw == "" {
		t.Fatal("evidence must serialize")
	}
	for _, want := range []string{"sensitivity-routing.v2", "confidential", "cap_applied"} {
		if !strings.Contains(raw, want) {
			t.Errorf("evidence JSON missing %q: %s", want, raw)
		}
	}
}

// TestAttachRoutingNoteIsAdditive pins the "answer carries a readable reason"
// half of the criterion: the note is added beside the answer's own fields and a
// body that does not parse is returned untouched.
func TestAttachRoutingNoteIsAdditive(t *testing.T) {
	evidence := &SensitivityRoutingEvidence{
		Policy: model.SensitivityRoutingPolicyVersion, Sensitivity: model.SensitivityConfidential,
		Rank: 3, Reason: model.RoutingReasonCapApplied, TopK: 4,
	}
	body := []byte(`{"id":"cmpl-1","choices":[{"message":{"content":"answer"}}]}`)
	merged := attachRoutingNote(body, evidence)
	var obj map[string]interface{}
	if err := json.Unmarshal(merged, &obj); err != nil {
		t.Fatalf("merged body is not JSON: %v (%s)", err, merged)
	}
	if obj["id"] != "cmpl-1" {
		t.Fatalf("the note must not drop the answer's own fields: %v", obj)
	}
	note, ok := obj["x_ragflow_routing"].(map[string]interface{})
	if !ok {
		t.Fatalf("x_ragflow_routing missing from merged body: %v", obj)
	}
	if note["reason"] != model.RoutingReasonCapApplied {
		t.Fatalf("note reason = %v", note["reason"])
	}

	if got := attachRoutingNote([]byte("not json"), evidence); string(got) != "not json" {
		t.Fatalf("a non-JSON body must be returned unchanged, got %s", got)
	}
	if got := attachRoutingNote(body, nil); string(got) != string(body) {
		t.Fatalf("no evidence must leave the body unchanged, got %s", got)
	}
}

// TestStreamRoutingComment pins the SSE comment frame shape.
func TestStreamRoutingComment(t *testing.T) {
	note := streamRoutingComment(&SensitivityRoutingEvidence{
		Policy: model.SensitivityRoutingPolicyVersion, Sensitivity: model.SensitivityInternal, Reason: model.RoutingReasonNoPolicy,
	})
	if !strings.HasPrefix(note, ": x_ragflow_routing ") || !strings.HasSuffix(note, "\n\n") {
		t.Fatalf("comment frame = %q", note)
	}
	if streamRoutingComment(nil) != "" {
		t.Fatal("nil evidence must not write a frame")
	}
}

// TestRoutingEvidenceEntersPolicyInputHash pins that the routing evidence is
// part of the audit-recomputable policy input (audit recomputation covers the
// routing layer, like it covers the pushdown layer).
func TestRoutingEvidenceEntersPolicyInputHash(t *testing.T) {
	input := map[string]string{}
	routingPolicyInputHashInputs(input, &SensitivityRoutingEvidence{
		Policy: model.SensitivityRoutingPolicyVersion, Sensitivity: model.SensitivityConfidential,
		Reason: model.RoutingReasonCapApplied,
	})
	if input["routing_policy_version"] != model.SensitivityRoutingPolicyVersion {
		t.Fatalf("routing policy version not in input: %v", input)
	}
	if input["routing_sensitivity"] != model.SensitivityConfidential {
		t.Fatalf("routing sensitivity not in input: %v", input)
	}
	if input["routing_reason"] != model.RoutingReasonCapApplied {
		t.Fatalf("routing reason not in input: %v", input)
	}
	// nil evidence must not add keys: an older answer with no routing channel
	// must keep its original policy input hash.
	plain := map[string]string{"x": "1"}
	routingPolicyInputHashInputs(plain, nil)
	if len(plain) != 1 {
		t.Fatalf("nil evidence added keys: %v", plain)
	}
}
