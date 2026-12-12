package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func newScenarioSeedService(t *testing.T) *Service {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "seed.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), jwt.NewManager("secret", 24), "seed-secret")
	if err := svc.BootstrapAdmin(context.Background(), "admin", "admin123"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Store.Close() })
	return svc
}

// actorID returns the bootstrap admin id: fork/publish enforce RBAC inside the
// service (not only in the handler), so tests must pass a real subject.
func actorID(t *testing.T, svc *Service) string {
	t.Helper()
	user, err := svc.Store.GetUserByUsername(context.Background(), "admin")
	if err != nil || user == nil {
		t.Fatalf("bootstrap admin missing: %v", err)
	}
	return user.ID
}

// seedPlatformBaseline publishes the shipped catalog as the platform baseline,
// which is what startup does (doc/276 §7.1 step 1).
func seedPlatformBaseline(t *testing.T, svc *Service) {
	t.Helper()
	if _, err := svc.EnsureBuiltinScenarioTemplates(context.Background(), model.PlatformTenantID); err != nil {
		t.Fatal(err)
	}
}

// TestCreateTenantLeavesBaselineToPlatformCatalog replaces the doc/228 trigger:
// a fresh workspace no longer owns a copy of the 9 templates (doc/276 §7.1
// step 2). It still *sees* all 9, because the catalog merges the platform
// baseline, and it owns zero rows until it explicitly forks.
func TestCreateTenantLeavesBaselineToPlatformCatalog(t *testing.T) {
	svc := newScenarioSeedService(t)
	ctx := context.Background()
	seedPlatformBaseline(t, svc)
	tenant, err := svc.CreateTenant(ctx, "Seed Tenant")
	if err != nil {
		t.Fatal(err)
	}
	own, total, err := svc.Store.ListScenarioTemplates(ctx, tenant.ID, 1, 100, repository.GovernanceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(own) != 0 {
		t.Fatalf("a new workspace must own no template rows, got %d", total)
	}
	items, err := svc.ScenarioTemplateCatalog(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != len(builtinScenarioTemplates) {
		t.Fatalf("expected %d baseline templates, got %d", len(builtinScenarioTemplates), len(items))
	}
	for _, item := range items {
		if item.Source != "builtin" || item.Status != "published" || item.LatestVersion != 1 {
			t.Fatalf("unexpected baseline template shape: %+v", item)
		}
		if item.OverridesBaseline || item.BaselineKey != item.Key {
			t.Fatalf("baseline item must not be reported as a workspace override: %+v", item)
		}
		// v3 packs inline their prompt, so the row keeps no preset id: the content
		// itself is the contract and must be present.
		if strings.TrimSpace(item.Prompt.System) == "" || item.ParameterProfileID == "" {
			t.Fatalf("seeded template must carry an inline prompt and a parameter profile: %+v", item)
		}
		if len(item.SampleQuestions) == 0 || len(item.EvaluationQuestions) == 0 {
			t.Fatalf("seeded template must carry sample and evaluation questions: %+v", item.Key)
		}
		if item.Knowledge == nil || len(item.Knowledge.Datasets) == 0 {
			t.Fatalf("seeded template must carry the knowledge contract: %+v", item.Key)
		}
		if len(item.Knowledge.RequiredCapabilities) == 0 {
			t.Fatalf("seeded template must declare required capabilities: %+v", item.Key)
		}
	}
}

// TestEnsureBuiltinScenarioTemplatesIsIdempotent replays the platform bootstrap
// twice: no duplicate assets, no version churn.
func TestEnsureBuiltinScenarioTemplatesIsIdempotent(t *testing.T) {
	svc := newScenarioSeedService(t)
	ctx := context.Background()
	created, err := svc.EnsureBuiltinScenarioTemplates(ctx, model.PlatformTenantID)
	if err != nil {
		t.Fatal(err)
	}
	if created != len(builtinScenarioTemplates) {
		t.Fatalf("first bootstrap must create %d rows, created=%d", len(builtinScenarioTemplates), created)
	}
	created, err = svc.EnsureBuiltinScenarioTemplates(ctx, model.PlatformTenantID)
	if err != nil {
		t.Fatal(err)
	}
	if created != 0 {
		t.Fatalf("replay must create nothing, created=%d", created)
	}
	assets, total, err := svc.Store.ListScenarioTemplates(ctx, model.PlatformTenantID, 1, 100, repository.GovernanceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total != int64(len(builtinScenarioTemplates)) {
		t.Fatalf("unexpected template count after replay: %d", total)
	}
	for _, asset := range assets {
		versions, err := svc.Store.ListScenarioTemplateVersions(ctx, model.PlatformTenantID, asset.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(versions) != 1 {
			t.Fatalf("bootstrap must not append versions: key=%s versions=%d", asset.Key, len(versions))
		}
		if asset.Source != model.TemplateSourceBuiltin || asset.LineageState != model.LineageStateConfirmedBaseline {
			t.Fatalf("baseline row must be builtin/confirmed: %+v", asset)
		}
	}
}

// TestEnsureBuiltinScenarioTemplatesKeepsTenantCustomization asserts the seed
// never touches a workspace row: after a fork + edit, re-running the platform
// bootstrap must leave the tenant payload and version untouched.
func TestEnsureBuiltinScenarioTemplatesKeepsTenantCustomization(t *testing.T) {
	svc := newScenarioSeedService(t)
	ctx := context.Background()
	seedPlatformBaseline(t, svc)
	tenant, err := svc.CreateTenant(ctx, "Custom Tenant")
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := svc.Store.GetPlatformScenarioTemplateByKey(ctx, "finance")
	if err != nil || baseline == nil {
		t.Fatalf("platform finance baseline missing: %v", err)
	}
	forked, err := svc.ForkScenarioTemplate(ctx, tenant.ID, actorID(t, svc), baseline.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateScenarioTemplate(ctx, tenant.ID, "owner", forked.ID, ScenarioTemplateInput{
		Name:        "财务自定义",
		AppTypes:    []string{"chat"},
		Description: "tenant owned",
		Payload: ScenarioTemplatePayload{
			PromptPresetID: "finance", ParameterProfileID: "safe",
		},
		ChangeNote: "tenant edit",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureBuiltinScenarioTemplates(ctx, model.PlatformTenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureBuiltinScenarioTemplates(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	loaded, err := svc.Store.GetScenarioTemplate(ctx, tenant.ID, forked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Name != "财务自定义" || loaded.LatestVersion != 2 {
		t.Fatalf("seed must not overwrite tenant customization: %+v", loaded)
	}
	if loaded.Source != model.TemplateSourceCopy || loaded.LineageState != model.LineageStateConfirmedBaseline {
		t.Fatalf("fork provenance must survive the seed: %+v", loaded)
	}
}

// TestEnsureBuiltinScenarioTemplatesUpgradesV2BaselineToV3 is the deploy path for
// an installation that seeded the older v2 catalog: the shipped payload changed, so
// the upgrade appends an immutable v3 version instead of rewriting version 1.
func TestEnsureBuiltinScenarioTemplatesUpgradesV2BaselineToV3(t *testing.T) {
	svc := newScenarioSeedService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	v2Payload := `{"payload_schema":"` + scenarioTemplateSchema + `","role":"legacy"}`
	legacy := &model.ScenarioTemplateAsset{
		ID: id.New(), TenantID: model.PlatformTenantID, Key: "enterprise-qa", Name: "enterprise qa",
		AppTypes: "chat,search", Description: "legacy", LatestVersion: 1,
		Source: model.TemplateSourceBuiltin, Status: model.AssetStatusPublished,
		PayloadJSON: v2Payload, BaselineKey: "enterprise-qa", BaselineVersion: 1,
		LineageState: model.LineageStateConfirmedBaseline,
		CreatedBy:    builtinScenarioBootstrapActor, CreatedAt: now, UpdatedAt: now,
	}
	version := &model.ScenarioTemplateVersion{
		ID: id.New(), TenantID: model.PlatformTenantID, TemplateID: legacy.ID, Version: 1,
		PayloadJSON: v2Payload, PayloadSchema: scenarioTemplateSchema, SnapshotProvenance: model.SnapshotAuthored,
		ChangeNote: "legacy seed", CreatedBy: builtinScenarioBootstrapActor, CreatedAt: now,
	}
	if err := svc.Store.CreateScenarioTemplate(ctx, legacy, version); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureBuiltinScenarioTemplates(ctx, model.PlatformTenantID); err != nil {
		t.Fatal(err)
	}
	upgraded, err := svc.Store.GetPlatformScenarioTemplateByKey(ctx, "enterprise-qa")
	if err != nil || upgraded == nil {
		t.Fatalf("baseline missing after upgrade: %v", err)
	}
	if upgraded.LatestVersion != 2 {
		t.Fatalf("a changed baseline must append a version, latest=%d", upgraded.LatestVersion)
	}
	if !containsString(splitAssetAppTypes(upgraded.AppTypes), "agent") {
		t.Fatalf("upgraded row must advertise the agent form: %q", upgraded.AppTypes)
	}
	versions, err := svc.Store.ListScenarioTemplateVersions(ctx, model.PlatformTenantID, upgraded.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 {
		t.Fatalf("baseline must carry exactly two versions, got %d", len(versions))
	}
	byVersion := map[int64]model.ScenarioTemplateVersion{}
	for _, item := range versions {
		byVersion[item.Version] = item
	}
	if byVersion[1].PayloadSchema != scenarioTemplateSchema {
		t.Fatalf("the v2 version must stay immutable: %+v", byVersion[1])
	}
	if byVersion[2].PayloadSchema != model.TemplatePayloadSchemaV3 {
		t.Fatalf("appended version schema = %q, want %q", byVersion[2].PayloadSchema, model.TemplatePayloadSchemaV3)
	}
	payload, err := parseTemplatePayload(byVersion[2].PayloadJSON)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Pack == nil || !scenarioCanvasReadsKnowledge(payload.Pack.RuntimeExtension.RAGFlow.CanvasDSL) {
		t.Fatalf("upgraded payload must ship the agent canvas")
	}
}

// TestBuiltinScenarioContentIsComplete enforces the content contract: every
// template ships a v3 pack whose prompt/parameters resolve from the shipped
// preset and profile tables, a canvas for every form that needs one, and a full
// English translation so the wizard has a single source of truth for both
// locales.
func TestBuiltinScenarioContentIsComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, item := range builtinScenarioTemplates {
		if seen[item.Key] {
			t.Fatalf("duplicate builtin template key: %s", item.Key)
		}
		seen[item.Key] = true
		if !templateKeyPattern.MatchString(item.Key) {
			t.Fatalf("invalid template key: %s", item.Key)
		}
		pack := item.Payload.Pack
		if pack == nil {
			t.Fatalf("builtin template %s must ship a v3 pack", item.Key)
		}
		if _, err := validAppTypes(item.Forms()); err != nil {
			t.Fatalf("invalid app types for %s: %v", item.Key, err)
		}
		if !containsString(item.Forms(), "agent") {
			t.Fatalf("every shipped template offers the agent form, %s does not", item.Key)
		}
		// The prompt and the retrieval knobs resolve from the preset/profile
		// tables, so a template cannot drift away from its shipped preset.
		want := builtinScenarioPrompt(item.Key)
		if pack.Application.Prompt.System != want.System || pack.Application.Prompt.Prologue != want.Prologue ||
			pack.Application.Prompt.EmptyResponse != want.EmptyResponse {
			t.Fatalf("prompt for %s does not match the preset %q", item.Key, item.Key)
		}
		if _, ok := scenarioParameterProfiles[pack.Application.ProfileSource]; !ok {
			t.Fatalf("unknown parameter profile %q for %s", pack.Application.ProfileSource, item.Key)
		}
		if pack.Application.Parameters.TopN == 0 || pack.Application.Parameters.LLMSetting == nil {
			t.Fatalf("parameters for %s did not resolve from the profile", item.Key)
		}
		if err := pack.Validate(); err != nil {
			t.Fatalf("pack for %s is not publishable: %v", item.Key, err)
		}
		if _, err := RenderScenarioPack(pack); err != nil {
			t.Fatalf("pack for %s is not renderable: %v", item.Key, err)
		}
		// Every agent form needs a canvas that reads the knowledge base: that is
		// the shape instantiation knows how to bind datasets into.
		if !scenarioCanvasReadsKnowledge(pack.RuntimeExtension.RAGFlow.CanvasDSL) {
			t.Fatalf("canvas for %s has no knowledge node", item.Key)
		}
		en, ok := item.Payload.Translations["en"]
		if !ok {
			t.Fatalf("missing en translation for %s", item.Key)
		}
		if en.Name == "" || en.Description == "" || en.ExpectedOutcome == "" || en.PermissionAdvice == "" {
			t.Fatalf("incomplete en copy for %s", item.Key)
		}
		if len(en.SampleQuestions) == 0 || len(en.EvaluationQuestions) == 0 ||
			len(en.DatasetSuggestions) == 0 || len(en.PublishChecklist) == 0 {
			t.Fatalf("incomplete en lists for %s", item.Key)
		}
		if containsCJK(en.Name + en.Description + en.ExpectedOutcome + en.PermissionAdvice) {
			t.Fatalf("en copy for %s must not contain CJK characters", item.Key)
		}
	}
}

// TestScenarioTemplateCatalogIsReadOnly asserts the catalog GET never mutates
// state: bootstrap happens on tenant creation/startup only (doc/228 §4.4).
func TestScenarioTemplateCatalogIsReadOnly(t *testing.T) {
	svc := newScenarioSeedService(t)
	ctx := context.Background()
	seedPlatformBaseline(t, svc)
	tenant, err := svc.CreateTenant(ctx, "Read Only Tenant")
	if err != nil {
		t.Fatal(err)
	}
	before, totalBefore, err := svc.Store.ListScenarioTemplates(ctx, tenant.ID, 1, 100, repository.GovernanceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	_ = before
	for i := 0; i < 3; i++ {
		if _, err := svc.ScenarioTemplateCatalog(ctx, tenant.ID); err != nil {
			t.Fatal(err)
		}
	}
	_, totalAfter, err := svc.Store.ListScenarioTemplates(ctx, tenant.ID, 1, 100, repository.GovernanceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if totalBefore != totalAfter {
		t.Fatalf("catalog read must not write: before=%d after=%d", totalBefore, totalAfter)
	}
}

func containsCJK(value string) bool {
	for _, r := range value {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}
