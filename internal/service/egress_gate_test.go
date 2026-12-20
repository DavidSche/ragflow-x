package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

func seedGateSensitivityOrigin(t *testing.T, svc *Service, tenantID, datasetID, state string) {
	t.Helper()
	src := model.OriginGovernanceSourceTenantDefault
	now := time.Now().UTC()
	policyVersion := int64(1)
	row := &model.AssetGovernanceOrigin{
		ID: id.New(), TenantID: tenantID, AssetType: "dataset", AssetID: datasetID,
		Field: model.GovernanceFieldSensitivity, ConfirmationState: state,
		Source: &src, PolicyVersion: &policyVersion, CreatedAt: now, UpdatedAt: now,
	}
	if state == model.GovernanceStateConfirmed {
		by := "u1"
		reason := "confirmed for gate test"
		row.ConfirmedBy = &by
		row.ConfirmedAt = &now
		row.ConfirmReason = &reason
	}
	ctx := context.Background()
	existing, err := svc.Store.ListAssetGovernanceOrigins(ctx, tenantID, "dataset", datasetID)
	if err != nil {
		t.Fatalf("list existing origins: %v", err)
	}
	for i := range existing {
		if existing[i].Field == model.GovernanceFieldSensitivity {
			row.ID = existing[i].ID
			if err := svc.Store.UpdateAssetGovernanceOrigin(ctx, row); err != nil {
				t.Fatalf("update sensitivity origin: %v", err)
			}
			return
		}
	}
	if err := svc.Store.CreateAssetGovernanceOrigin(ctx, row); err != nil {
		t.Fatalf("seed sensitivity origin: %v", err)
	}
}

func confirmedPublicGateDataset(t *testing.T, svc *Service, tenantID, name string) *model.DatasetLink {
	t.Helper()
	ctx := context.Background()
	dataset, err := svc.CreateDataset(ctx, tenantID, name)
	if err != nil {
		t.Fatalf("create dataset: %v", err)
	}
	link, err := svc.Store.GetDatasetLink(ctx, tenantID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("load dataset link: %v", err)
	}
	link.Sensitivity = model.SensitivityPublic
	expected := link.GovernanceVersion
	link.GovernanceVersion++
	if _, err := svc.Store.UpdateDatasetGovernance(ctx, link, expected); err != nil {
		t.Fatalf("set dataset sensitivity: %v", err)
	}
	seedGateSensitivityOrigin(t, svc, tenantID, link.ID, model.GovernanceStateConfirmed)
	return link
}

func seedGateProvider(t *testing.T, svc *Service, tenantID, class string) *model.ModelProvider {
	t.Helper()
	p := &model.ModelProvider{
		ID: id.New(), TenantID: tenantID, ProviderType: "OpenAI-API-Compatible",
		Name: "gate-provider-" + id.New(), BaseURL: "http://local-model", EgressClass: class,
		Enabled: true, Status: "active", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateModelProvider(context.Background(), p); err != nil {
		t.Fatalf("create provider: %v", err)
	}
	return p
}

func seedGateCompositeModel(t *testing.T, svc *Service, tenantID, class string) (modelID string) {
	t.Helper()
	ctx := context.Background()
	p := seedGateProvider(t, svc, tenantID, class)
	inst := &model.ModelProviderInstance{
		ID: id.New(), TenantID: tenantID, ProviderID: p.ID, InstanceName: "inst-1",
		Status: "active", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateModelProviderInstance(ctx, inst); err != nil {
		t.Fatalf("create instance: %v", err)
	}
	m := &model.ModelProviderModel{
		ID: id.New(), TenantID: tenantID, ProviderID: p.ID, InstanceID: inst.ID,
		ModelName: "local-chat", ModelType: 1, Status: "active", MaxTokens: 4096,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateModelProviderModel(ctx, m); err != nil {
		t.Fatalf("create model: %v", err)
	}
	return m.ModelName + "@" + inst.InstanceName + "@" + p.ProviderType
}

func gateAudits(t *testing.T, svc *Service, tenantID string) []model.AuditLog {
	t.Helper()
	rows, err := svc.Store.ListAuditsAll(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	out := []model.AuditLog{}
	for _, row := range rows {
		if row.Action == EgressGateAuditAction {
			out = append(out, row)
		}
	}
	return out
}

func TestEgressGateNoKnowledgeContextNotApplicable(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	p := seedGateProvider(t, svc, tenant.ID, "")
	ctx := context.Background()
	decision := svc.EvaluateEgressGate(ctx, EgressGateInput{
		Path: "gateway", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-none",
		Provider: p, TargetModel: "unknown-model",
	})
	if decision.Applicable || !decision.Allowed {
		t.Fatalf("no-context request must be gate N/A, got %+v", decision)
	}
	if decision.Reason != EgressGateReasonNoContext {
		t.Fatalf("reason = %q", decision.Reason)
	}
	if err := svc.EnforceEgressGate(ctx, EgressGateInput{
		Path: "gateway", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-none",
		Provider: p, TargetModel: "unknown-model",
	}); err != nil {
		t.Fatalf("no-context request was refused: %v", err)
	}
	if rows := gateAudits(t, svc, tenant.ID); len(rows) != 0 {
		t.Fatalf("no-context request wrote denial audit: %+v", rows)
	}
}

func TestEgressGateMissingDatasetIsUnavailableTopSecret(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()
	in := EgressGateInput{
		Path: "chat", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-missing",
		DatasetIDs: []string{"dataset-does-not-exist"}, TargetModel: "external-model",
	}
	err := svc.EnforceEgressGate(ctx, in)
	var he *httperr.Error
	if !errors.As(err, &he) || he.Status != 403 || he.Code != EgressGateBusinessCode {
		t.Fatalf("want 403/42262, got %v", err)
	}
	data, ok := he.Data.(map[string]any)
	if !ok || data["effective_sensitivity"] != model.SensitivityTopSecret || data["effective_reason"] != EgressGateReasonGovernanceUnavailable {
		t.Fatalf("refusal data = %+v", he.Data)
	}
	rows := gateAudits(t, svc, tenant.ID)
	if len(rows) != 1 {
		t.Fatalf("denial audit rows = %d, want 1", len(rows))
	}
	if rows[0].Result != "DENIED" || rows[0].AuthorizationDecision != "DENY" || rows[0].TraceID != "req-missing" || rows[0].ResourceID != "chat" {
		t.Fatalf("audit row = %+v", rows[0])
	}
	var detail map[string]any
	if err := json.Unmarshal([]byte(rows[0].DetailJSON), &detail); err != nil {
		t.Fatalf("audit detail: %v", err)
	}
	if detail["path"] != "chat" || detail["tenant_id"] != tenant.ID || detail["effective_reason"] != EgressGateReasonGovernanceUnavailable || detail["result"] != "blocked" {
		t.Fatalf("audit detail = %+v", detail)
	}
	assets, _ := detail["assets"].([]any)
	if len(assets) != 1 {
		t.Fatalf("audit assets = %+v", detail["assets"])
	}
}

func TestEgressGateExternalMatrixAndAggregation(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()

	confirmedPublic := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityPublic, false)
	seedGateSensitivityOrigin(t, svc, tenant.ID, confirmedPublic.ID, model.GovernanceStateConfirmed)
	confirmedInternal := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityInternal, false)
	seedGateSensitivityOrigin(t, svc, tenant.ID, confirmedInternal.ID, model.GovernanceStateConfirmed)
	confirmedRestricted := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityRestricted, false)
	seedGateSensitivityOrigin(t, svc, tenant.ID, confirmedRestricted.ID, model.GovernanceStateConfirmed)
	unclassified := svc.mustCreatePushdownDataset(t, tenant.ID, "", false)
	pendingPublic := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityPublic, false)
	seedGateSensitivityOrigin(t, svc, tenant.ID, pendingPublic.ID, model.GovernanceStatePendingConfirmation)
	pendingTop := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityTopSecret, false)
	seedGateSensitivityOrigin(t, svc, tenant.ID, pendingTop.ID, model.GovernanceStateSuggested)
	invalid := svc.mustCreatePushdownDataset(t, tenant.ID, "legacy-garbage", false)
	seedGateSensitivityOrigin(t, svc, tenant.ID, invalid.ID, model.GovernanceStateConfirmed)

	cases := []struct {
		name       string
		datasetIDs []string
		allowed    bool
		sens       string
		reason     string
	}{
		{"confirmed public allowed", []string{confirmedPublic.ID}, true, model.SensitivityPublic, EgressGateReasonConfirmed},
		{"confirmed internal allowed", []string{confirmedInternal.ID}, true, model.SensitivityInternal, EgressGateReasonConfirmed},
		{"confirmed restricted blocked", []string{confirmedRestricted.ID}, false, model.SensitivityRestricted, EgressGateReasonConfirmed},
		{"unclassified blocked", []string{unclassified.ID}, false, model.SensitivityConfidential, EgressGateReasonUnclassifiedFallback},
		{"pending public escalates internal", []string{pendingPublic.ID}, false, model.SensitivityInternal, EgressGateReasonUnconfirmedEscalation},
		{"pending top stays top", []string{pendingTop.ID}, false, model.SensitivityTopSecret, EgressGateReasonUnconfirmedEscalation},
		{"invalid value blocked top", []string{invalid.ID}, false, model.SensitivityTopSecret, EgressGateReasonInvalidValueFallback},
		{"max rank across assets", []string{confirmedPublic.ID, pendingPublic.ID}, false, model.SensitivityInternal, EgressGateReasonUnconfirmedEscalation},
		{"reason priority invalid over unconfirmed", []string{pendingPublic.ID, invalid.ID}, false, model.SensitivityTopSecret, EgressGateReasonInvalidValueFallback},
		{"reason priority unavailable over invalid", []string{invalid.ID, "missing-dataset"}, false, model.SensitivityTopSecret, EgressGateReasonGovernanceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision := svc.EvaluateEgressGate(ctx, EgressGateInput{
				Path: "chat", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-" + tc.name,
				DatasetIDs: tc.datasetIDs, TargetModel: "unresolved-external-model",
			})
			if !decision.Applicable || decision.Allowed != tc.allowed {
				t.Fatalf("decision applicable=%v allowed=%v, want allowed=%v: %+v", decision.Applicable, decision.Allowed, tc.allowed, decision)
			}
			if decision.EffectiveSensitivity != tc.sens || decision.EffectiveReason != tc.reason {
				t.Fatalf("effective = %s/%s, want %s/%s", decision.EffectiveSensitivity, decision.EffectiveReason, tc.sens, tc.reason)
			}
			if decision.EgressClass != model.EgressClassExternal {
				t.Fatalf("egress class = %q, want external", decision.EgressClass)
			}
		})
	}
}

func TestEgressGateLocalBranchAndExplicitEgressResolution(t *testing.T) {
	svc, tenant := pushdownTestService(t)
	ctx := context.Background()
	topSecret := svc.mustCreatePushdownDataset(t, tenant.ID, model.SensitivityTopSecret, false)

	// Explicit local provider bypasses only this gate; local resolution must be
	// explicit (trimmed, case-insensitive). Empty/unknown class is external.
	localModel := seedGateCompositeModel(t, svc, tenant.ID, " LOCAL ")
	localDecision := svc.EvaluateEgressGate(ctx, EgressGateInput{
		Path: "agent", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-local",
		DatasetIDs: []string{topSecret.ID}, TargetModel: localModel,
	})
	if !localDecision.Applicable || !localDecision.Allowed || localDecision.EgressClass != model.EgressClassLocal {
		t.Fatalf("local decision = %+v", localDecision)
	}
	if err := svc.EnforceEgressGate(ctx, EgressGateInput{
		Path: "agent", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-local",
		DatasetIDs: []string{"missing-dataset"}, TargetModel: localModel,
	}); err != nil {
		t.Fatalf("local target must not be refused by egress gate (even unavailable governance): %v", err)
	}

	for _, class := range []string{"", "unknown", "external"} {
		modelID := seedGateCompositeModel(t, svc, tenant.ID, class)
		decision := svc.EvaluateEgressGate(ctx, EgressGateInput{
			Path: "chat", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-class-" + class,
			DatasetIDs: []string{topSecret.ID}, TargetModel: modelID,
		})
		if decision.EgressClass != model.EgressClassExternal || decision.Allowed {
			t.Fatalf("class %q must resolve external and block: %+v", class, decision)
		}
	}
	// Unknown/missing provider/model fail closed external.
	unknown := svc.EvaluateEgressGate(ctx, EgressGateInput{
		Path: "chat", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-unknown",
		DatasetIDs: []string{topSecret.ID}, TargetModel: "no-such-model@no-instance@NoProvider",
	})
	if unknown.EgressClass != model.EgressClassExternal || unknown.Allowed {
		t.Fatalf("unknown target must fail closed external: %+v", unknown)
	}
	// Route alias pointing at a local provider is local; alias pointing at an
	// external provider is not exempt.
	localProvider := seedGateProvider(t, svc, tenant.ID, model.EgressClassLocal)
	if err := svc.Store.CreateModelRoute(ctx, &model.ModelRoute{
		ID: id.New(), TenantID: tenant.ID, ProviderID: localProvider.ID, Scenario: "chat",
		ModelAlias: "local-alias", TargetModel: "local-chat", Enabled: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	aliasDecision := svc.EvaluateEgressGate(ctx, EgressGateInput{
		Path: "chat", TenantID: tenant.ID, ActorID: "u1", RequestID: "req-alias",
		DatasetIDs: []string{topSecret.ID}, TargetAlias: "local-alias",
	})
	if aliasDecision.EgressClass != model.EgressClassLocal || !aliasDecision.Allowed {
		t.Fatalf("local route alias decision = %+v", aliasDecision)
	}
}

func TestEgressGateChatPathBlocksBeforeProviderCall(t *testing.T) {
	ctx := context.Background()
	svc, m := chatAppSvc(t)
	tenant, err := svc.CreateTenant(ctx, "GateChatTenant")
	if err != nil {
		t.Fatal(err)
	}
	ds, err := svc.CreateDataset(ctx, tenant.ID, "gate-chat-ds")
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, ds.ID)
	if err != nil || link == nil {
		t.Fatal(err)
	}
	link.Sensitivity = model.SensitivityConfidential
	if _, err := svc.Store.UpdateDatasetLifecycle(ctx, link); err != nil {
		t.Fatal(err)
	}
	chat, err := m.CreateChat(ctx, ragflow.CreateChatRequest{Name: "gate-chat", DatasetIDs: []string{link.RAGFlowDatasetID}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: chat.ID, TenantID: tenant.ID, Name: chat.Name, Status: model.TenantStatusActive,
		DatasetIDs: ds.ID, ConfigJSON: `{"llm_id":"external-model"}`, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	session, err := m.CreateChatSession(ctx, chat.ID, "s")
	if err != nil {
		t.Fatal(err)
	}
	key := &model.APIKey{ID: "key-gate", TenantID: tenant.ID, UserID: "u-gate"}
	raw := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	_, err = svc.ChatAppCompletion(ctx, key, chat.ID, session.ID, raw, "req-gate-chat")
	var he *httperr.Error
	if !errors.As(err, &he) || he.Status != 403 || he.Code != EgressGateBusinessCode {
		t.Fatalf("want 403/42262 from chat path, got %v", err)
	}
	if m.ChatCompletionCalls() != 0 {
		t.Fatalf("provider was called %d times before gate refusal", m.ChatCompletionCalls())
	}
	if rows := gateAudits(t, svc, tenant.ID); len(rows) != 1 {
		t.Fatalf("chat gate denial audits = %d, want 1", len(rows))
	}

	// Stream half: same refusal before any SSE byte.
	var out []byte
	_, _, err = svc.StreamChatAppCompletion(ctx, key, chat.ID, session.ID, raw, &gateBytesWriter{buf: &out}, "req-gate-stream")
	if !errors.As(err, &he) || he.Status != 403 || he.Code != EgressGateBusinessCode {
		t.Fatalf("want 403/42262 from stream chat path, got %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("stream wrote %d bytes before refusal", len(out))
	}
	if m.StreamChatCompletionCalls() != 0 {
		t.Fatalf("stream provider called %d times before gate refusal", m.StreamChatCompletionCalls())
	}
}

func TestEgressGateAgentAndSearchPathsBlockBeforeProviderCall(t *testing.T) {
	ctx := context.Background()
	svc, m := chatAppSvc(t)
	tenant, err := svc.CreateTenant(ctx, "GateAgentSearchTenant")
	if err != nil {
		t.Fatal(err)
	}
	ds, err := svc.CreateDataset(ctx, tenant.ID, "gate-agent-ds")
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, ds.ID)
	if err != nil || link == nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "gate-agent", conversationalCanvasDsl(link.RAGFlowDatasetID), false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	messages := []ragflow.Message{{Role: "user", Content: "hi"}}
	var he *httperr.Error
	_, err = svc.AgentChatCompletion(ctx, tenant.ID, agent.ID, "user-1", messages, nil, "req-gate-agent", "")
	if !errors.As(err, &he) || he.Status != 403 || he.Code != EgressGateBusinessCode {
		t.Fatalf("want 403/42262 from agent path, got %v", err)
	}
	if m.AgentChatCompletionCalls() != 0 {
		t.Fatalf("agent provider called %d times before gate refusal", m.AgentChatCompletionCalls())
	}
	err = svc.StreamAgentChatCompletion(ctx, tenant.ID, agent.ID, "user-1", messages, nil, "req-gate-agent-stream", "", io.Discard)
	if !errors.As(err, &he) || he.Status != 403 || he.Code != EgressGateBusinessCode {
		t.Fatalf("want 403/42262 from agent stream path, got %v", err)
	}

	app, err := svc.CreateSearchApp(ctx, tenant.ID, "gate-search", &ragflow.SearchConfig{
		KbIDs: []string{link.ID}, Summary: true, LLMSetting: map[string]interface{}{"llm_id": "external-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SearchAppCompletion(ctx, tenant.ID, "user-1", app.ID, "hi", "req-gate-search", false); !errors.As(err, &he) || he.Status != 403 || he.Code != EgressGateBusinessCode {
		t.Fatalf("want 403/42262 from search path, got %v", err)
	}
	if m.SearchAppCompletionCalls() != 0 {
		t.Fatalf("search provider called %d times before gate refusal", m.SearchAppCompletionCalls())
	}
	if err := svc.StreamSearchAppCompletion(ctx, tenant.ID, "user-1", app.ID, "hi", "req-gate-search-stream", false, io.Discard); !errors.As(err, &he) || he.Status != 403 || he.Code != EgressGateBusinessCode {
		t.Fatalf("want 403/42262 from search stream path, got %v", err)
	}
}

type gateBytesWriter struct{ buf *[]byte }

func (w *gateBytesWriter) Write(p []byte) (int, error) {
	*w.buf = append(*w.buf, p...)
	return len(p), nil
}
