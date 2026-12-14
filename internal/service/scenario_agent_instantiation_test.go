package service

import (
	"context"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// canvasCaptureEngine records the exact canvas the service sends upstream. The
// agent DSL never comes back through the shadow table (RAGFlow owns it), so this
// is the only place a test can assert what would actually run.
type canvasCaptureEngine struct {
	ragflow.Client
	created []ragflow.CreateAgentRequest
}

func (e *canvasCaptureEngine) CreateAgent(ctx context.Context, req ragflow.CreateAgentRequest) (*ragflow.Agent, error) {
	e.created = append(e.created, req)
	return e.Client.CreateAgent(ctx, req)
}

// newAgentInstantiationService is newScenarioSeedService plus the capturing
// engine, wired before any template is seeded.
func newAgentInstantiationService(t *testing.T) (*Service, *canvasCaptureEngine) {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "agent-canvas.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	engine := &canvasCaptureEngine{Client: ragflow.NewMock()}
	svc := New(repository.NewStore(gdb), engine, jwt.NewManager("secret", 24), "canvas-secret")
	if err := svc.BootstrapAdmin(context.Background(), "admin", "admin123"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Store.Close() })
	return svc, engine
}

type agentInstantiationFixture struct {
	svc       *Service
	engine    *canvasCaptureEngine
	ctx       context.Context
	tenant    model.Tenant
	projectID string
	datasetID string
	// engineDatasetID is what the canvas must carry: kb_ids live in the engine's
	// id space, not the workspace's.
	engineDatasetID string
	// chatModelID is the tenant default chat model the canvas must run on; the
	// shipped canvases author none.
	chatModelID string
	templateID  string
}

// newAgentInstantiationFixture seeds the platform baseline and resolves one
// shipped template by key, so a test can prove "the shipped row builds an agent".
func newAgentInstantiationFixture(t *testing.T, key string) *agentInstantiationFixture {
	t.Helper()
	svc, engine := newAgentInstantiationService(t)
	ctx := context.Background()
	seedPlatformBaseline(t, svc)
	tenant, err := svc.CreateTenant(ctx, "Agent Canvas Tenant")
	if err != nil {
		t.Fatal(err)
	}
	project, err := svc.CreateProject(ctx, tenant.ID, actorID(t, svc), "canvas project", "")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "制度流程")
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link for %s: %v", dataset.ID, err)
	}
	baseline, err := svc.Store.GetPlatformScenarioTemplateByKey(ctx, key)
	if err != nil || baseline == nil {
		t.Fatalf("seeded template %q missing: %v", key, err)
	}
	// A tenant default chat model is what an instantiated agent canvas runs on:
	// mock-chat-model is the chat model the mock engine lists, so the four-state
	// read answers "ok" rather than "invalid".
	if err := svc.RAGFlow.SetDefaultModel(ctx, ragflow.SetDefaultModelRequest{
		ModelType: "chat", ModelID: "mock-chat-model",
	}); err != nil {
		t.Fatal(err)
	}
	return &agentInstantiationFixture{
		svc: svc, engine: engine, ctx: ctx, tenant: tenant,
		projectID: project.ID, datasetID: dataset.ID, engineDatasetID: link.RAGFlowDatasetID,
		chatModelID: "mock-chat-model",
		templateID:  baseline.ID,
	}
}

// boundCanvasIDs returns the kb_ids of the canvas that actually reached upstream.
func (f *agentInstantiationFixture) boundCanvasIDs(t *testing.T) [][]string {
	t.Helper()
	if len(f.engine.created) == 0 {
		t.Fatal("no canvas was created upstream")
	}
	out := make([][]string, 0, len(f.engine.created))
	for _, req := range f.engine.created {
		nodes := scenarioCanvasKnowledgeNodes(req.Dsl)
		for _, node := range nodes {
			out = append(out, scenarioCanvasDatasetIDs(node.Params))
		}
	}
	return out
}

// boundCanvasModels returns the llm_id of every LLM node of the canvas that
// actually reached upstream.
func (f *agentInstantiationFixture) boundCanvasModels(t *testing.T) []string {
	t.Helper()
	if len(f.engine.created) == 0 {
		t.Fatal("no canvas was created upstream")
	}
	out := make([]string, 0, 1)
	for _, req := range f.engine.created {
		for _, node := range scenarioCanvasNodes(req.Dsl) {
			if !scenarioCanvasLLMComponents[node.Component] {
				continue
			}
			id, _ := node.Params["llm_id"].(string)
			out = append(out, id)
		}
	}
	return out
}

// TestShippedTemplateInstantiatesAgentWithSelectedDatasets is the end-to-end gate
// for the shipped canvases: the template's knowledge node is authored empty, and
// instantiation writes the caller's choice into a private copy of the canvas.
func TestShippedTemplateInstantiatesAgentWithSelectedDatasets(t *testing.T) {
	f := newAgentInstantiationFixture(t, "operations")
	result, err := f.svc.InstantiateScenarioTemplate(f.ctx, f.tenant.ID, actorID(t, f.svc), f.templateID, "agent-key",
		UnifiedInstantiateInput{
			AppType: "agent", Name: "运维排障助手", ProjectID: f.projectID,
			DatasetIDs: []string{f.datasetID},
		})
	if err != nil {
		t.Fatalf("instantiate agent: %v", err)
	}
	if result.Agent == nil || result.InstantiationState != model.InstantiationCompleted {
		t.Fatalf("expected a completed agent instantiation, got %+v", result)
	}
	if result.Agent.ScenarioTemplateID != f.templateID {
		t.Fatalf("agent must record template provenance: %+v", result.Agent)
	}
	bound := f.boundCanvasIDs(t)
	if len(bound) == 0 {
		t.Fatal("shipped canvas must carry a knowledge node")
	}
	for _, ids := range bound {
		if len(ids) != 1 || ids[0] != f.engineDatasetID {
			t.Fatalf("canvas knowledge node kb_ids = %v, want the engine dataset [%s]", ids, f.engineDatasetID)
		}
	}
	// The canvas names no model, but the engine does not apply the tenant default to
	// an agent canvas: an empty llm_id answers the first question with
	// `invalid param "model_id": required` (live 151, 2026-12-12).
	models := f.boundCanvasModels(t)
	if len(models) == 0 {
		t.Fatal("shipped canvas must carry an LLM node")
	}
	for _, modelID := range models {
		if modelID != f.chatModelID {
			t.Fatalf("canvas LLM node llm_id = %q, want the tenant default %q", modelID, f.chatModelID)
		}
	}
	// A conversational canvas must be created as one. Created as dataflow_canvas it
	// is refused by the platform's own chat guard with 400/40162, so the very first
	// question a user asks would come back as an error bubble (live 151, 2026-12-12).
	if got := f.engine.created[0].CanvasCategory; got != model.AgentCanvasCategoryWorkflow {
		t.Fatalf("template canvas created as %q, want %q", got, model.AgentCanvasCategoryWorkflow)
	}
	// The shared built-in canvas must stay authored-empty: a second workspace
	// must not inherit this tenant's dataset or model.
	again := builtinScenarioCanvas("operations")
	for _, node := range scenarioCanvasKnowledgeNodes(again) {
		if ids := scenarioCanvasDatasetIDs(node.Params); len(ids) != 0 {
			t.Fatalf("builtin canvas leaked dataset ids %v into the shared tree", ids)
		}
	}
	for _, node := range scenarioCanvasNodes(again) {
		if id, _ := node.Params["llm_id"].(string); id != "" {
			t.Fatalf("builtin canvas leaked model %q into the shared tree", id)
		}
	}
}

// TestAgentInstantiationWithoutDefaultChatModelFailsLoudly pins the other half: a
// canvas whose LLM node has no model cannot answer, so instantiation refuses
// instead of creating an agent that errors on the first question.
func TestAgentInstantiationWithoutDefaultChatModelFailsLoudly(t *testing.T) {
	f := newAgentInstantiationFixture(t, "operations")
	if err := f.svc.RAGFlow.SetDefaultModel(f.ctx, ragflow.SetDefaultModelRequest{
		ModelType: "chat", ModelID: "",
	}); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.InstantiateScenarioTemplate(f.ctx, f.tenant.ID, actorID(t, f.svc), f.templateID, "agent-no-model",
		UnifiedInstantiateInput{
			AppType: "agent", Name: "无模型智能体", ProjectID: f.projectID,
			DatasetIDs: []string{f.datasetID},
		})
	assertUpstreamHTTPError(t, err, 400, httperr.CodeScenarioModelDefaultMissing, "set the tenant default chat model")
	if len(f.engine.created) != 0 {
		t.Fatalf("no canvas may reach upstream without a chat model: %+v", f.engine.created)
	}
}

// TestAgentInstantiationWithoutDatasetsFailsLoudly pins 41107: the canvas answers
// from the knowledge base, so an empty selection is a refusal, not an empty canvas.
func TestAgentInstantiationWithoutDatasetsFailsLoudly(t *testing.T) {
	f := newAgentInstantiationFixture(t, "operations")
	_, err := f.svc.InstantiateScenarioTemplate(f.ctx, f.tenant.ID, actorID(t, f.svc), f.templateID, "agent-no-ds",
		UnifiedInstantiateInput{AppType: "agent", Name: "无库智能体", ProjectID: f.projectID})
	assertUpstreamHTTPError(t, err, 400, httperr.CodeCanvasDatasetsMissing, "select at least one dataset")
	if len(f.engine.created) != 0 {
		t.Fatalf("no canvas may reach upstream when the selection is empty: %+v", f.engine.created)
	}
	// The claimed instance must be released, otherwise a retry with the same key
	// replays a failure forever.
	if _, err := f.svc.InstantiateScenarioTemplate(f.ctx, f.tenant.ID, actorID(t, f.svc), f.templateID, "agent-no-ds",
		UnifiedInstantiateInput{
			AppType: "agent", Name: "无库智能体", ProjectID: f.projectID, DatasetIDs: []string{f.datasetID},
		}); err != nil {
		t.Fatalf("retry after a refused agent instantiation: %v", err)
	}
}

// TestAgentInstantiationKeepsAuthoredDatasets protects custom packs: a canvas that
// names its datasets is the author's decision, so binding must only fill empties.
func TestAgentInstantiationKeepsAuthoredDatasets(t *testing.T) {
	svc, engine := newAgentInstantiationService(t)
	ctx := context.Background()
	tenant, err := svc.CreateTenant(ctx, "Authored Canvas Tenant")
	if err != nil {
		t.Fatal(err)
	}
	project, err := svc.CreateProject(ctx, tenant.ID, actorID(t, svc), "authored project", "")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "authored-kb")
	if err != nil {
		t.Fatal(err)
	}
	canvas := canvasWithNodes(map[string]map[string]interface{}{
		"retr": knowledgeNode("retrieval", []interface{}{"kb-authored"}),
	})
	// The canvas still has to run on some model, so the tenant needs a usable one.
	if err := svc.RAGFlow.SetDefaultModel(ctx, ragflow.SetDefaultModelRequest{
		ModelType: "chat", ModelID: "mock-chat-model",
	}); err != nil {
		t.Fatal(err)
	}
	asset, err := svc.CreateScenarioTemplate(ctx, tenant.ID, actorID(t, svc), ScenarioTemplateInput{
		Key: "authored-canvas", Name: "作者指定画布", AppTypes: []string{"agent"},
		Status: model.AssetStatusPublished,
		Payload: ScenarioTemplatePayload{Pack: &ScenarioPack{
			Schema:   ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{Role: "authored"},
			Application: ScenarioPackApplication{
				AppType: "agent",
				Prompt:  ScenarioPackPrompt{System: "answer from the authored knowledge base"},
			},
			RuntimeExtension: ScenarioPackRuntimeExtension{RAGFlow: &ScenarioPackRAGFlowExtension{
				CanvasDSL: canvas,
			}},
			Requires: ScenarioPackRequires{PackSchema: "v3"},
		}},
	})
	if err != nil {
		t.Fatalf("create authored template: %v", err)
	}
	if _, err := svc.InstantiateScenarioTemplate(ctx, tenant.ID, actorID(t, svc), asset.ID, "authored-key",
		UnifiedInstantiateInput{
			AppType: "agent", Name: "作者指定画布实例", ProjectID: project.ID,
			DatasetIDs: []string{dataset.ID},
		}); err != nil {
		t.Fatalf("instantiate authored agent: %v", err)
	}
	if len(engine.created) != 1 {
		t.Fatalf("expected one canvas, got %d", len(engine.created))
	}
	ids := scenarioCanvasDatasetIDs(canvasNodeParams(t, engine.created[0].Dsl, "retr"))
	if len(ids) != 1 || ids[0] != "kb-authored" {
		t.Fatalf("authored kb_ids were overwritten: %v", ids)
	}
}

// TestOneTemplateServesEveryDeclaredForm is the reason the pack carries a form
// set: the same row must still build a chat and a search assistant after it
// started offering the agent form.
func TestOneTemplateServesEveryDeclaredForm(t *testing.T) {
	f := newAgentInstantiationFixture(t, "customer-service")
	for _, form := range []string{"chat", "search", "agent"} {
		result, err := f.svc.InstantiateScenarioTemplate(f.ctx, f.tenant.ID, actorID(t, f.svc), f.templateID,
			"form-"+form, UnifiedInstantiateInput{
				AppType: form, Name: "客服助手-" + form, ProjectID: f.projectID,
				DatasetIDs: []string{f.datasetID},
			})
		if err != nil {
			t.Fatalf("instantiate %s: %v", form, err)
		}
		if result.TemplateID != f.templateID {
			t.Fatalf("%s instantiation lost template provenance: %+v", form, result)
		}
		switch form {
		case "chat":
			if result.Chat == nil {
				t.Fatalf("chat form did not create a chat: %+v", result)
			}
		case "search":
			if result.SearchApp == nil {
				t.Fatalf("search form did not create a search app: %+v", result)
			}
		case "agent":
			if result.Agent == nil {
				t.Fatalf("agent form did not create an agent: %+v", result)
			}
		}
	}
}

// canvasNodeParams finds one node's params, failing when the canvas does not
// carry it: an authored node that vanished would silently skip a real assertion.
func canvasNodeParams(t *testing.T, dsl map[string]interface{}, id string) map[string]interface{} {
	t.Helper()
	for _, node := range scenarioCanvasNodes(dsl) {
		if node.ID == id {
			return node.Params
		}
	}
	t.Fatalf("canvas node %q not found", id)
	return nil
}
