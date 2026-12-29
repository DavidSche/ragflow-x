package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// ScenarioID: SC-DS-12
// A trial run row created while the dataset grant was valid must fail closed
// with data_scope_denied and perform no retrieval when it executes after the
// grant is revoked. The positive run proves the same fixture reaches retrieval
// while the grant is still present, so the denial is caused by revocation alone.
func TestDataScopeTrialRunDeniedAfterRevoke(t *testing.T) {
	f := newTrialFixture(t)
	ctx := f.ctx
	actorUser, err := f.svc.CreateUser(ctx, f.tenant.ID, "", CreateUserRequest{
		Username: "ds-trial-actor", Password: "secret123", Role: "business_user",
	})
	if err != nil {
		t.Fatal(err)
	}
	actor := actorUser.ID
	approver, err := f.svc.CreateUser(ctx, f.tenant.ID, "", CreateUserRequest{
		Username: "ds-trial-approver", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	ds := NewDataScopeService(f.svc.Store)
	ds.Bindings = allowAllBindings{}
	ds.Now = func() time.Time { return time.Now().UTC() }
	f.svc.dataScopeNow = ds.Now
	activateDS(t, f.svc, ds, f.tenant.ID, actor, approver.ID)

	chat, err := f.svc.Store.GetChatShadow(ctx, f.tenant.ID, f.chat.ID, false)
	if err != nil || chat == nil {
		t.Fatalf("chat shadow: %+v, %v", chat, err)
	}
	live, ok := f.svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("trial fixture provider = %T", f.svc.RAGFlow)
	}
	liveChat, err := live.GetChat(ctx, chat.ID)
	if err != nil || liveChat == nil {
		t.Fatalf("live chat: %+v, %v", liveChat, err)
	}
	liveRefs := splitDataScopeRefs(strings.Join(liveChat.DatasetIDs, ","))
	if len(liveRefs) == 0 {
		t.Fatalf("trial chat has no live dataset refs: %+v", liveChat)
	}
	datasetRefs := splitCSV(chat.DatasetIDs)
	if len(datasetRefs) == 0 {
		t.Fatalf("trial chat has no snapshot dataset ids: %+v", chat)
	}

	dsGrantAllowForRecentTest(t, f.svc, ds, f.tenant.ID, actor, approver.ID,
		model.DataScopeSubjectUser, actor,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, chat.ID)
	grantIDs := make(map[string]string)
	for _, ref := range append(append([]string{}, liveRefs...), datasetRefs...) {
		link, err := f.svc.resolveDataScopeDatasetLink(ctx, f.tenant.ID, ref)
		if err != nil || link == nil {
			t.Fatalf("resolve dataset link %q: %+v, %v", ref, link, err)
		}
		if _, seen := grantIDs[link.ID]; seen {
			continue
		}
		grantIDs[link.ID] = dsGrantAllowForRecentTest(t, f.svc, ds, f.tenant.ID, actor, approver.ID,
			model.DataScopeSubjectUser, actor,
			model.DataScopeResourceDataset, model.DataScopeSelectorDataset, link.ID)
		dsAllowPassthrough(t, f.svc, ds, f.tenant.ID, actor, approver.ID, link.ID, chat.ID)
	}
	state, err := f.svc.Store.GetDataScopeState(ctx, f.tenant.ID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, f.svc, ds, f.tenant.ID, actor, chat.ID, state.PolicyVersion,
		time.Now().UTC().Add(24*time.Hour), liveRefs)

	makeRun := func(key string) *model.TrialRun {
		snapshot, err := json.Marshal(TrialAuthoringSnapshot{
			AssistantID: chat.ID, AssistantName: chat.Name,
			AssistantKind: model.TrialAssistantKindChat, DatasetIDs: datasetRefs,
			Mode: model.TrialModeRetrievalOnly, PolicyID: trialPolicyID,
		})
		if err != nil {
			t.Fatal(err)
		}
		datasetJSON, err := mustJSON(datasetRefs)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		run := &model.TrialRun{
			ID: id.New(), TenantID: f.tenant.ID, IdempotencyKey: key,
			ScenarioTemplateID: f.template.ID, TemplateVersion: f.template.LatestVersion,
			AssistantID: chat.ID, AssistantKind: model.TrialAssistantKindChat,
			PolicyID: trialPolicyID, Mode: model.TrialModeRetrievalOnly,
			ValidationScope:   model.TrialModeRetrievalOnly,
			AuthoringSnapshot: string(snapshot), DatasetIDs: datasetJSON,
			Status: model.TrialRunQueued, CreatedAt: now, UpdatedAt: now, Actor: actor,
		}
		if err := f.svc.Store.CreateTrialRun(ctx, run); err != nil {
			t.Fatalf("create trial run row: %v", err)
		}
		return run
	}

	// Positive: the same setup reaches retrieval while the grant is present.
	allowed := makeRun("ds-trial-positive")
	f.svc.executeTrialRun(allowed, "", []model.EvalCase{{ID: "case-allowed", Question: "差旅住宿标准是多少？"}})
	if allowed.Status != model.TrialRunCompleted {
		t.Fatalf("positive trial run status = %s, want completed", allowed.Status)
	}
	if live.LastRetrievalRequest() == nil {
		t.Fatal("positive trial run must call retrieval")
	}
	allowedCases, err := f.svc.Store.ListTrialCaseResults(ctx, f.tenant.ID, allowed.ID)
	if err != nil || len(allowedCases) != 1 || !allowedCases[0].Returned {
		t.Fatalf("positive trial run cases = %+v, %v", allowedCases, err)
	}

	// Queued while granted, executed after revocation.
	queued := makeRun("ds-trial-revoked")
	for _, grantID := range grantIDs {
		dsRevokeForRecentTest(t, f.svc, ds, f.tenant.ID, actor, grantID)
	}
	f.svc.executeTrialRun(queued, "", []model.EvalCase{{ID: "case-revoked", Question: "差旅住宿标准是多少？"}})
	if queued.Status != model.TrialRunFailed || queued.FailureReason != "data_scope_denied" {
		t.Fatalf("revoked trial run = status %s reason %q, want failed/data_scope_denied",
			queued.Status, queued.FailureReason)
	}
	revokedCases, err := f.svc.Store.ListTrialCaseResults(ctx, f.tenant.ID, queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(revokedCases) != 0 {
		t.Fatalf("revoked trial run must not execute cases: %+v", revokedCases)
	}
}
