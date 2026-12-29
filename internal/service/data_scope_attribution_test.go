package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func knowledgeEventByRequestForTest(t *testing.T, svc *Service, tenantID, requestID string) *model.KnowledgeOpsEvent {
	t.Helper()
	ctx := context.Background()
	rows, _, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, true, 1, 200, repository.KnowledgeOpsFilter{})
	if err != nil {
		t.Fatalf("list knowledge ops events: %v", err)
	}
	for index := range rows {
		if rows[index].RequestID == requestID {
			return &rows[index]
		}
	}
	t.Fatalf("knowledge ops event for request %q not found", requestID)
	return nil
}

func assertAttributionForTest(t *testing.T, svc *Service, tenantID, callerID, requestID string, expectMetering bool) {
	t.Helper()
	ctx := context.Background()
	event := knowledgeEventByRequestForTest(t, svc, tenantID, requestID)
	if event.UserID != callerID {
		t.Fatalf("event attribution user_id = %q, want caller %q", event.UserID, callerID)
	}
	if event.AttributionSource != model.AttributionSourceActor {
		t.Fatalf("event attribution source = %q, want actor", event.AttributionSource)
	}
	snapshot, projection, err := svc.GetAnswerSnapshotByRequest(ctx, callerID, tenantID, requestID, "")
	if err != nil {
		t.Fatalf("answer snapshot for caller %s: %v", callerID, err)
	}
	if snapshot == nil || projection == nil {
		t.Fatalf("answer snapshot/projection missing for %s", requestID)
	}
	if projection.PrincipalID != callerID {
		t.Fatalf("answer projection principal = %q, want caller %q", projection.PrincipalID, callerID)
	}
	if projection.AttributionSource != model.AttributionSourceActor {
		t.Fatalf("answer projection attribution source = %q, want actor", projection.AttributionSource)
	}
	if expectMetering {
		intent, err := svc.Store.GetMeteringIntent(ctx, requestID)
		if err != nil {
			t.Fatalf("metering intent: %v", err)
		}
		if intent == nil || intent.UserID != callerID {
			t.Fatalf("metering intent attribution = %+v, want caller %q", intent, callerID)
		}
		if intent.AttributionSource != model.AttributionSourceActor {
			t.Fatalf("metering intent attribution source = %q, want actor", intent.AttributionSource)
		}
	}
}

type failSearchAttributionClient struct {
	*ragflow.Mock
}

func (c *failSearchAttributionClient) SearchAppCompletion(context.Context, string, ragflow.SearchAppCompletionRequest) (*ragflow.SearchAppCompletionResult, error) {
	return nil, errors.New("search upstream failed")
}

type failAgentAttributionClient struct {
	*ragflow.Mock
}

func (c *failAgentAttributionClient) AgentChatCompletion(context.Context, ragflow.CompletionRequest) (*ragflow.CompletionResponse, error) {
	return nil, errors.New("agent upstream failed")
}

// ScenarioID: SC-DS-21
// Search app events, answer snapshots, projections and metering are attributed
// to the calling actor, not to the app owner stored on the shadow row.
func TestSearchAppAttributionUsesCallingActor(t *testing.T) {
	svc, tenant, owner := newMemoryPolicySvc(t)
	ctx := context.Background()
	caller, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "attr-search-caller", Password: "secret123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "attr-search-kb")
	if err != nil {
		t.Fatal(err)
	}
	app, err := svc.CreateSearchApp(ctx, tenant.ID, "attr-search-app", &ragflow.SearchConfig{KbIDs: []string{dataset.RAGFlowDatasetID}})
	if err != nil {
		t.Fatal(err)
	}
	shadow, err := svc.Store.GetSearchAppShadow(ctx, tenant.ID, app.ID, true)
	if err != nil || shadow == nil {
		t.Fatalf("search shadow: %+v, %v", shadow, err)
	}
	shadow.OwnerID = owner.ID
	if err := svc.Store.UpsertSearchAppShadow(ctx, shadow); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.SearchAppCompletion(ctx, tenant.ID, caller.ID, app.ID, "who gets attribution", "req-attr-search-ok", false); err != nil {
		t.Fatalf("search success path: %v", err)
	}
	assertAttributionForTest(t, svc, tenant.ID, caller.ID, "req-attr-search-ok", true)

	mcok := svc.RAGFlow.(*ragflow.Mock)
	svc.RAGFlow = &failSearchAttributionClient{Mock: mcok}
	if _, err := svc.SearchAppCompletion(ctx, tenant.ID, caller.ID, app.ID, "who failed", "req-attr-search-fail", false); err == nil {
		t.Fatal("search failure path must fail")
	}
	assertAttributionForTest(t, svc, tenant.ID, caller.ID, "req-attr-search-fail", false)
}

// ScenarioID: SC-DS-21
// Agent events, answer snapshots, projections and metering follow the invoking
// user instead of the canvas owner on both success and failure paths.
func TestAgentAttributionUsesCallingActor(t *testing.T) {
	svc, tenant, owner := newMemoryPolicySvc(t)
	ctx := context.Background()
	caller, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "attr-agent-caller", Password: "secret123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "attr-agent", map[string]interface{}{"x": 1}, true, model.AgentCanvasCategoryWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	shadow, err := svc.Store.GetAgentShadow(ctx, tenant.ID, agent.ID, true)
	if err != nil || shadow == nil {
		t.Fatalf("agent shadow: %+v, %v", shadow, err)
	}
	shadow.OwnerID = owner.ID
	if err := svc.Store.UpsertAgentShadow(ctx, shadow); err != nil {
		t.Fatal(err)
	}
	messages := []ragflow.Message{{Role: "user", Content: "who invoked this agent"}}
	if _, err := svc.AgentChatCompletion(ctx, tenant.ID, agent.ID, caller.ID, messages, nil, "req-attr-agent-ok", "attr-agent-session"); err != nil {
		t.Fatalf("agent success path: %v", err)
	}
	assertAttributionForTest(t, svc, tenant.ID, caller.ID, "req-attr-agent-ok", true)

	mock := svc.RAGFlow.(*ragflow.Mock)
	svc.RAGFlow = &failAgentAttributionClient{Mock: mock}
	if _, err := svc.AgentChatCompletion(ctx, tenant.ID, agent.ID, caller.ID, messages, nil, "req-attr-agent-fail", "attr-agent-session"); err == nil {
		t.Fatal("agent failure path must fail")
	}
	assertAttributionForTest(t, svc, tenant.ID, caller.ID, "req-attr-agent-fail", false)
}

// ScenarioID: SC-DS-21
// Historical owner-attributed rows cannot be backfilled to the real caller;
// they are marked owner_legacy and excluded from per-user metrics instead of
// being silently counted as that user's behavior.
func TestLegacyOwnerAttributionExcludedFromPerUserMetrics(t *testing.T) {
	svc, tenant, owner := newMemoryPolicySvc(t)
	ctx := context.Background()
	caller, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "attr-legacy-caller", Password: "secret123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	seedEvent := func(requestID string, userID, source string) {
		t.Helper()
		event := &model.KnowledgeOpsEvent{
			RequestID: requestID, TenantID: tenant.ID, UserID: userID,
			AppType: "search", AppID: "legacy-app", Question: "q-" + requestID,
			AnswerExcerpt: "a", Status: model.KnowledgeOpsCompleted,
		}
		if source != "" {
			event.AttributionSource = source
		}
		if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
			t.Fatalf("seed event %s: %v", requestID, err)
		}
	}
	// One actor-attributed turn for the caller, one unmarked write (fails closed
	// to owner_legacy), and one owner_legacy turn where the caller id was
	// actually recorded as the owner's id.
	seedEvent("req-attr-actor", caller.ID, model.AttributionSourceActor)
	seedEvent("req-attr-unmarked", caller.ID, "")
	seedEvent("req-attr-owner", owner.ID, model.AttributionSourceOwnerLegacy)
	// Cost rows: one actor and one unmarked legacy row for the same user id.
	date := time.Now().UTC().Format("2006-01-02")
	if _, err := svc.Store.RecordCostMetric(ctx, &model.CostMetric{
		RequestID: "req-cost-actor", TenantID: tenant.ID, UserID: caller.ID,
		AttributionSource: model.AttributionSourceActor, Date: date,
		Model: "search-app", Scenario: "search", TokensIn: 10, TokensOut: 5, EstimatedCost: 1,
	}); err != nil {
		t.Fatalf("seed actor cost: %v", err)
	}
	if _, err := svc.Store.RecordCostMetric(ctx, &model.CostMetric{
		RequestID: "req-cost-legacy", TenantID: tenant.ID, UserID: caller.ID,
		Date: date, Model: "search-app", Scenario: "search", TokensIn: 20, TokensOut: 10, EstimatedCost: 2,
	}); err != nil {
		t.Fatalf("seed legacy cost: %v", err)
	}

	summary, err := svc.Store.KnowledgeOpsSummary(ctx, tenant.ID, true, "", "")
	if err != nil {
		t.Fatalf("knowledge ops summary: %v", err)
	}
	if summary.TotalTurns != 3 || summary.ActiveUsers != 1 || summary.LegacyOwnerTurns != 2 {
		t.Fatalf("summary = total %d active_users %d legacy %d, want 3/1/2",
			summary.TotalTurns, summary.ActiveUsers, summary.LegacyOwnerTurns)
	}

	rows, total, err := svc.ListKnowledgeOpsEvents(ctx, tenant.ID, true, 1, 50, repository.KnowledgeOpsFilter{UserID: caller.ID})
	if err != nil {
		t.Fatalf("per-user event list: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].RequestID != "req-attr-actor" {
		t.Fatalf("per-user events = total %d rows %+v, want only req-attr-actor", total, rows)
	}

	costRows, costTotal, err := svc.ListUsageDetail(ctx, tenant.ID, true, 1, 50, repository.CostMetricFilter{UserID: caller.ID})
	if err != nil {
		t.Fatalf("per-user usage detail: %v", err)
	}
	if costTotal != 1 || len(costRows) != 1 || costRows[0].RequestID != "req-cost-actor" {
		t.Fatalf("per-user usage = total %d rows %+v, want only req-cost-actor", costTotal, costRows)
	}
	// Tenant-wide spend still counts every metered request; only per-user
	// behavior metrics exclude legacy attribution.
	allCost, allTotal, err := svc.ListUsageDetail(ctx, tenant.ID, true, 1, 50, repository.CostMetricFilter{})
	if err != nil {
		t.Fatalf("all usage detail: %v", err)
	}
	if allTotal != 2 || len(allCost) != 2 {
		t.Fatalf("all usage = total %d rows %d, want 2 metered requests", allTotal, len(allCost))
	}
}

// ScenarioID: SC-DS-21
// A metering write without explicit provenance fails closed to owner_legacy.
func TestMeteringWithoutProvenanceFailsClosedToOwnerLegacy(t *testing.T) {
	svc, tenant, _ := newMemoryPolicySvc(t)
	ctx := context.Background()
	svc.MeterSearchCompletion(ctx, tenant.ID, "caller-1", "req-meta-failclosed", 10, "")
	intent, err := svc.Store.GetMeteringIntent(ctx, "req-meta-failclosed")
	if err != nil {
		t.Fatalf("metering intent: %v", err)
	}
	if intent == nil || intent.AttributionSource != model.AttributionSourceOwnerLegacy {
		t.Fatalf("intent = %+v, want owner_legacy source", intent)
	}
}
