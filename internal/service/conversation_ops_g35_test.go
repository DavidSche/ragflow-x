package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func TestConversationWelcomeModesEmptyStateAndValidation(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "welcome-tenant")
	if err != nil {
		t.Fatal(err)
	}

	empty, err := svc.ConversationWelcome(ctx, tenant.ID, "u1", "", "", "zh-CN")
	if err != nil {
		t.Fatal(err)
	}
	if empty.Welcome != "" || len(empty.SuggestedQuestions) != 0 {
		t.Fatalf("empty context must have no welcome copy: %+v", empty)
	}
	if len(empty.Modes) != 3 {
		t.Fatalf("expected 3 explicit modes, got %+v", empty.Modes)
	}
	en, err := svc.ConversationWelcome(ctx, tenant.ID, "u1", "chat", "", "en-US")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(en.Welcome, "Hi!") || en.Mode != "knowledge_qa" || en.Source != "default" {
		t.Fatalf("unexpected en welcome: %+v", en)
	}
	zh, err := svc.ConversationWelcome(ctx, tenant.ID, "u1", "search", "", "zh")
	if err != nil {
		t.Fatal(err)
	}
	if zh.Mode != "deep_analysis" || len(zh.SuggestedQuestions) == 0 {
		t.Fatalf("unexpected search welcome: %+v", zh)
	}
	if _, err := svc.ConversationWelcome(ctx, tenant.ID, "u1", "podcast", "", "zh"); err == nil {
		t.Fatal("unknown kind must be rejected")
	} else if appErr, ok := err.(*httperr.Error); !ok || appErr.Code != 40000 {
		t.Fatalf("expected 40000, got %v", err)
	}
	if _, err := svc.ConversationWelcome(ctx, tenant.ID, "u1", "", "chat-1", "zh"); err == nil {
		t.Fatal("target_id without kind must be rejected")
	}
}

func TestConversationWelcomePriorityTemplateThenAssistantThenDefault(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "welcome-priority")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{
		"description":     "tpl",
		"sampleQuestions": []string{"模板问题"},
		"translations": map[string]ScenarioTemplateTranslation{
			"zh":    {SampleQuestions: []string{"模板中文问题"}, Name: "模板"},
			"zh-CN": {SampleQuestions: []string{"模板中文问题"}, Name: "模板"},
		},
	})
	// Template prompt prologue arrives through the canonical pack projection;
	// plain v2 payload still uses its sample questions first.
	asset := &model.ScenarioTemplateAsset{
		ID: "tpl-welcome", TenantID: tenant.ID, Key: "tpl-welcome", Name: "模板",
		AppTypes: "chat", Status: model.AssetStatusPublished, Source: model.TemplateSourceCustom,
		PayloadJSON: string(payload), LatestVersion: 1, CreatedAt: now, UpdatedAt: now,
	}
	version := &model.ScenarioTemplateVersion{
		ID: "tplv-welcome", TenantID: tenant.ID, TemplateID: asset.ID, Version: 1,
		PayloadJSON: string(payload), PayloadSchema: model.TemplatePayloadSchemaV2, CreatedAt: now,
	}
	if err := svc.Store.CreateScenarioTemplate(ctx, asset, version); err != nil {
		t.Fatal(err)
	}
	chat := &model.ChatShadow{
		ID: "chat-welcome", TenantID: tenant.ID, Name: "助手", Status: "active",
		ConfigJSON:         `{"prompt_config":{"prologue":"助手欢迎语","suggested_questions":["助手问题"]}}`,
		ScenarioTemplateID: asset.ID, ScenarioTemplateVersion: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.UpsertChatShadow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	got, err := svc.ConversationWelcome(ctx, tenant.ID, "u1", "chat", chat.ID, "zh")
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != "template" {
		t.Fatalf("template source expected, got %+v", got)
	}
	if len(got.SuggestedQuestions) == 0 || got.SuggestedQuestions[0] != "模板中文问题" {
		t.Fatalf("template questions must win: %+v", got.SuggestedQuestions)
	}
	if got.Welcome != "助手欢迎语" {
		t.Fatalf("assistant welcome fills a missing template welcome: %q", got.Welcome)
	}

	assistantOnly := &model.ChatShadow{
		ID: "chat-assistant", TenantID: tenant.ID, Name: "助手2", Status: "active",
		ConfigJSON: `{"prompt_config":{"prologue":"助手欢迎语","suggested_questions":["助手问题"]}}`,
		CreatedAt:  now, UpdatedAt: now,
	}
	if err := svc.Store.UpsertChatShadow(ctx, assistantOnly); err != nil {
		t.Fatal(err)
	}
	got, err = svc.ConversationWelcome(ctx, tenant.ID, "u1", "chat", assistantOnly.ID, "zh")
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != "assistant" || got.Welcome != "助手欢迎语" || got.SuggestedQuestions[0] != "助手问题" {
		t.Fatalf("assistant source expected: %+v", got)
	}
}

func TestConversationOpsMetadataOnlyLegacyAndCSVInjection(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "ops-tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "ops-admin", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seed := []*model.KnowledgeOpsEvent{
		{
			RequestID: "ops-1", TenantID: tenant.ID, UserID: admin.ID,
			AttributionSource: model.AttributionSourceActor, AppType: "chat", AppID: "=cmd|' /C calc'!A0",
			SessionID: "sess-1", Question: "SECRET QUESTION", QuestionHash: "h1",
			AnswerExcerpt: "SECRET ANSWER", Status: model.KnowledgeOpsCompleted,
			CitationsCount: 1, TokensIn: 10, TokensOut: 5, CreatedAt: now, UpdatedAt: now,
		},
		{
			RequestID: "ops-2", TenantID: tenant.ID, UserID: "old-owner",
			AttributionSource: model.AttributionSourceOwnerLegacy, AppType: "chat", AppID: "+SUM(A1)",
			SessionID: "sess-2", Question: "SECRET LEGACY", QuestionHash: "h2",
			AnswerExcerpt: "SECRET LEGACY ANSWER", Status: model.KnowledgeOpsNoAnswer,
			TokensIn: 2, CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, event := range seed {
		if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	dashboard, err := svc.ConversationOpsSummary(ctx, tenant.ID, false, model.ConversationOpsFilter{
		DateFrom: now.Add(-time.Hour).Format(time.RFC3339), DateTo: now.Add(time.Hour).Format(time.RFC3339),
	}, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !dashboard.MetadataOnly || dashboard.Summary.TotalTurns != 2 || dashboard.Summary.LegacyOwnerTurns != 1 || dashboard.Summary.ActiveUsers != 1 {
		t.Fatalf("unexpected legacy accounting: %+v", dashboard.Summary)
	}
	raw, _ := json.Marshal(dashboard)
	for _, forbidden := range []string{"SECRET QUESTION", "SECRET ANSWER", "SECRET LEGACY", `"question"`, `"answer_excerpt"`} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("dashboard leaked %q: %s", forbidden, raw)
		}
	}
	filtered, _, _, _, err := svc.ConversationOpsSessions(ctx, tenant.ID, false, model.ConversationOpsFilter{
		DateFrom: now.Add(-time.Hour).Format(time.RFC3339), DateTo: now.Add(time.Hour).Format(time.RFC3339),
		UserID: admin.ID,
	}, 1, 20, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0].SessionID != "sess-1" {
		t.Fatalf("user filter must only match actor attribution: %+v", filtered)
	}
	rows, data, err := svc.ExportConversationOpsSessions(ctx, tenant.ID, false, model.ConversationOpsFilter{
		DateFrom: now.Add(-time.Hour).Format(time.RFC3339), DateTo: now.Add(time.Hour).Format(time.RFC3339),
	}, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("expected 2 exported rows, got %d", rows)
	}
	csvText := string(data)
	if strings.Contains(csvText, "SECRET") {
		t.Fatalf("CSV leaked conversation text: %s", csvText)
	}
	for _, cell := range []string{"'=cmd", "'+SUM"} {
		if !strings.Contains(csvText, cell) {
			t.Fatalf("formula cell must be prefixed: %s", csvText)
		}
	}
	detail, err := svc.ConversationOpsSessionDetail(ctx, tenant.ID, false, "sess-1", model.ConversationOpsFilter{
		DateFrom: now.Add(-time.Hour).Format(time.RFC3339), DateTo: now.Add(time.Hour).Format(time.RFC3339),
	}, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	rawDetail, _ := json.Marshal(detail)
	if strings.Contains(string(rawDetail), "SECRET") {
		t.Fatalf("session detail leaked conversation text: %s", rawDetail)
	}
	if _, err := svc.ConversationOpsSessionDetail(ctx, tenant.ID, false, "missing-session", model.ConversationOpsFilter{}, admin.ID); err == nil {
		t.Fatal("missing session must be not found")
	}
}

func TestKnowledgeTagsCRUDDuplicateAndDatasetAssociation(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "tags-tenant")
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateKnowledgeTag(ctx, tenant.ID, KnowledgeTagInput{Name: "  合同  ", Description: "合同类", Color: "#abc"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "合同" {
		t.Fatalf("name should be trimmed: %q", created.Name)
	}
	if _, err := svc.CreateKnowledgeTag(ctx, tenant.ID, KnowledgeTagInput{Name: "合同"}); err == nil {
		t.Fatal("duplicate tag name must be rejected")
	} else if appErr, ok := err.(*httperr.Error); !ok || appErr.Code != 40911 {
		t.Fatalf("expected 40911 duplicate, got %v", err)
	}
	if _, err := svc.UpdateKnowledgeTag(ctx, tenant.ID, created.ID, KnowledgeTagInput{Name: "制度"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateKnowledgeTag(ctx, tenant.ID, KnowledgeTagInput{Name: "x", Color: "red"}); err == nil {
		t.Fatal("invalid color must be rejected")
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "合同库")
	if err != nil {
		t.Fatal(err)
	}
	tags, err := svc.SetDatasetTags(ctx, tenant.ID, dataset.ID, "", []string{created.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 1 || tags[0].Name != "制度" {
		t.Fatalf("unexpected dataset tags: %+v", tags)
	}
	taggedDatasets, err := svc.ListKnowledgeTagDatasets(ctx, tenant.ID, created.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(taggedDatasets) != 1 || taggedDatasets[0].ID != dataset.ID {
		t.Fatalf("tag dataset listing mismatch: %+v", taggedDatasets)
	}
	all, err := svc.ListKnowledgeTags(ctx, tenant.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].DatasetCount != 1 {
		t.Fatalf("expected tag usage count 1: %+v", all)
	}
	if _, err := svc.SetDatasetTags(ctx, tenant.ID, dataset.ID, "", []string{"unknown"}); err == nil {
		t.Fatal("unknown tag id must be rejected")
	}
	if _, err := svc.GetDatasetTags(ctx, tenant.ID, "missing", ""); err == nil {
		t.Fatal("missing dataset must fail")
	}
	if err := svc.DeleteKnowledgeTag(ctx, tenant.ID, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetDatasetTags(ctx, tenant.ID, dataset.ID, ""); err != nil {
		t.Fatal(err)
	}
}

func TestConversationOpsDatasetAttributionCoverageAndCompleteness(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "ops-ds25")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "ops-ds25-admin", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, link := range []*model.DatasetLink{
		{ID: "ds-complete", TenantID: tenant.ID, RAGFlowDatasetID: "rag-complete", Name: "Complete KB"},
		{ID: "ds-partial", TenantID: tenant.ID, RAGFlowDatasetID: "rag-partial", Name: "Partial KB"},
	} {
		if err := svc.Store.CreateDatasetLink(ctx, link); err != nil {
			t.Fatal(err)
		}
	}
	completeEvent := knowledgeEvent(tenant.ID, admin.ID, "chat", "chat-1", "sess-c", "req-complete", "q", "answer", 1, 10, 5, 25)
	completeEvent.CreatedAt, completeEvent.UpdatedAt = now, now
	applyKnowledgeEventDatasetAttribution(completeEvent,
		[]string{"ds-complete", "ds-configured-only"},
		[]string{"ds-requested-only"},
		[]string{"ds-complete"},
		[]string{"ds-complete"},
		model.AttributionCompletenessComplete, model.AttributionCompletenessComplete,
	)
	partialEvent := knowledgeEvent(tenant.ID, admin.ID, "chat", "chat-1", "sess-p", "req-partial", "q", "answer", 1, 4, 2, 30)
	partialEvent.CreatedAt, partialEvent.UpdatedAt = now, now
	applyKnowledgeEventDatasetAttribution(partialEvent,
		[]string{"ds-partial"}, []string{"ds-partial"}, []string{"ds-partial"}, []string{"ds-partial"},
		model.AttributionCompletenessPartial, model.AttributionCompletenessComplete,
	)
	for _, event := range []*model.KnowledgeOpsEvent{completeEvent, partialEvent} {
		if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	for _, ref := range []*model.CitationReference{
		{ID: "cite-complete", TenantID: tenant.ID, ChatID: "chat-1", SessionID: "sess-c", RequestID: "req-complete", DatasetID: "ds-complete", DocumentID: "doc-c", ChunkID: "chunk-c", RetrievedAt: now},
		{ID: "cite-partial", TenantID: tenant.ID, ChatID: "chat-1", SessionID: "sess-p", RequestID: "req-partial", DatasetID: "ds-partial", DocumentID: "doc-p", ChunkID: "chunk-p", RetrievedAt: now},
	} {
		if err := svc.Store.CreateCitationReference(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	filter := model.ConversationOpsFilter{
		DateFrom: now.Add(-time.Hour).Format(time.RFC3339),
		DateTo:   now.Add(time.Hour).Format(time.RFC3339),
	}
	dashboard, err := svc.ConversationOpsSummary(ctx, tenant.ID, false, filter, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	gaps := dashboard.Summary.AttributionGaps
	if gaps.RetrievedComplete != 1 || gaps.RetrievedPartial != 1 || gaps.MissingDatasetEvents != 1 {
		t.Fatalf("unexpected retrieved attribution gaps: %+v", gaps)
	}
	if gaps.CitedComplete != 2 || gaps.CitedUnknown != 0 {
		t.Fatalf("unexpected cited attribution gaps: %+v", gaps)
	}
	// configured/requested-only datasets must never enter usage ranking.
	if len(dashboard.TopDatasets) != 1 || dashboard.TopDatasets[0].DatasetID != "ds-complete" {
		t.Fatalf("only complete retrieved events may enter top datasets: %+v", dashboard.TopDatasets)
	}
	if len(dashboard.ByUser) != 1 || dashboard.ByUser[0].UserID != admin.ID || dashboard.ByUser[0].Turns != 2 {
		t.Fatalf("unexpected by-user grouping: %+v", dashboard.ByUser)
	}
	// A completed write with no explicit attribution must stay unknown, never complete.
	plain := knowledgeEvent(tenant.ID, admin.ID, "chat", "chat-1", "sess-n", "req-plain", "q", "answer", 0, 1, 1, 10)
	plain.CreatedAt, plain.UpdatedAt = now, now
	if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, plain); err != nil {
		t.Fatal(err)
	}
	stored, err := svc.Store.GetKnowledgeOpsEvent(ctx, tenant.ID, plain.ID, false)
	if err != nil || stored == nil {
		t.Fatalf("load plain event: %v %+v", err, stored)
	}
	if stored.AttributionCompleteness != model.AttributionCompletenessUnknown || stored.RetrievedAttributionCompleteness != model.AttributionCompletenessUnknown {
		t.Fatalf("unset attribution must persist unknown: %+v", stored)
	}
	rows, data, err := svc.ExportConversationOpsSessions(ctx, tenant.ID, false, filter, admin.ID)
	if err != nil || rows != 3 {
		t.Fatalf("export rows=%d err=%v", rows, err)
	}
	for _, column := range []string{"retrieved_complete", "retrieved_partial", "retrieved_unknown", "cited_complete", "cited_partial", "cited_unknown", "missing_dataset_events"} {
		if !strings.Contains(string(data), column) {
			t.Fatalf("CSV missing attribution gap column %q: %s", column, data)
		}
	}
}
