package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func dsGrantAllowForLifecycleTest(t *testing.T, svc *Service, ds *DataScopeService, tenantID, actorID, resourceType, selectorType, selectorID string) {
	t.Helper()
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, resourceType, selectorType, selectorID, model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, resourceType, selectorType, selectorID, model.DataScopeEffectAllow)); err != nil {
		t.Fatalf("grant %s %s: %v", resourceType, selectorID, err)
	}
}

func TestDataScopeAssistantDisableRestoreInvalidatesRelationAndProjection(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	nowFn := func() time.Time { return time.Now().UTC() }
	ds.Now = nowFn
	svc.dataScopeNow = nowFn

	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, time.Now().UTC().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	if ids, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); err != nil || len(ids) != 1 || ids[0] != "rag-biz-1" {
		t.Fatalf("pre-disable target = %v, %v", ids, err)
	}
	snapshot := projectionTestSnapshot(t, svc, tenantID, "chat-biz-1", "req-ds-lifecycle",
		`[{"id":"c1","dataset_id":"link-biz-1","chunk_id":"chunk-1","citation_locator":"doc#L1"}]`)
	firstProjection, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, "web")
	if err != nil {
		t.Fatalf("first projection: %v", err)
	}

	// Disabling the assistant bumps the tenant generation in the same
	// transaction and forces the relation to be re-verified on restore.
	stateBefore, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if err := svc.BatchUpdateChatStatus(ctx, tenantID, false, []string{"chat-biz-1"}, model.TenantStatusDisabled, actorID); err != nil {
		t.Fatalf("disable: %v", err)
	}
	stateDisabled, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateDisabled.PolicyVersion != stateBefore.PolicyVersion+1 {
		t.Fatalf("disable version = %d, want %d", stateDisabled.PolicyVersion, stateBefore.PolicyVersion+1)
	}
	rel, _ := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationStatus != model.DataScopeRelationUnverifiable || rel.PolicyVersion != stateDisabled.PolicyVersion {
		t.Fatalf("relation after disable = %+v", rel)
	}
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("disabled target = %v, want 41314", err)
	}
	audits, _ := svc.Store.ListDataScopeAuditEvents(ctx, tenantID, 1)
	if len(audits) != 1 || audits[0].EventType != "data_scope.assistant_lifecycle_changed" ||
		audits[0].OldPolicyVersion != stateBefore.PolicyVersion || audits[0].NewPolicyVersion != stateDisabled.PolicyVersion {
		t.Fatalf("disable audit = %+v", audits)
	}

	// Repeating the same status is idempotent: no new generation is burned.
	if err := svc.BatchUpdateChatStatus(ctx, tenantID, false, []string{"chat-biz-1"}, model.TenantStatusDisabled, actorID); err != nil {
		t.Fatalf("repeat disable: %v", err)
	}
	stateRepeat, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateRepeat.PolicyVersion != stateDisabled.PolicyVersion {
		t.Fatalf("repeat disable bumped version %d -> %d", stateDisabled.PolicyVersion, stateRepeat.PolicyVersion)
	}

	// Restoring also invalidates first; the next use must re-verify the live
	// relation and produce a fresh generation/projection rather than reuse old.
	if err := svc.BatchUpdateChatStatus(ctx, tenantID, false, []string{"chat-biz-1"}, model.TenantStatusActive, actorID); err != nil {
		t.Fatalf("restore: %v", err)
	}
	stateRestored, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateRestored.PolicyVersion != stateDisabled.PolicyVersion+1 {
		t.Fatalf("restore version = %d, want %d", stateRestored.PolicyVersion, stateDisabled.PolicyVersion+1)
	}
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationStatus != model.DataScopeRelationUnverifiable || rel.PolicyVersion != stateRestored.PolicyVersion {
		t.Fatalf("relation after restore invalidation = %+v", rel)
	}
	if ids, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); err != nil || len(ids) != 1 {
		t.Fatalf("restored target = %v, %v", ids, err)
	}
	stateVerified, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateVerified.PolicyVersion <= stateRestored.PolicyVersion {
		t.Fatalf("re-verification did not bump version: %d", stateVerified.PolicyVersion)
	}
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationStatus != model.DataScopeRelationVerified || rel.RelationHash != DataScopeRelationHash([]string{"rag-biz-1"}) ||
		rel.PolicyVersion != stateVerified.PolicyVersion {
		t.Fatalf("relation after re-verification = %+v", rel)
	}
	secondProjection, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, "web")
	if err != nil {
		t.Fatalf("second projection: %v", err)
	}
	if secondProjection.ID == firstProjection.ID || secondProjection.PolicyRevision != stateVerified.PolicyVersion {
		t.Fatalf("old projection reused after restore: first=%+v second=%+v state=%+v", firstProjection, secondProjection, stateVerified)
	}

	// Deleting the assistant also bumps and invalidates its relation.
	if err := svc.DeleteChat(ctx, tenantID, "chat-biz-1", false, actorID); err != nil {
		t.Fatalf("delete chat: %v", err)
	}
	stateDeleted, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateDeleted.PolicyVersion != stateVerified.PolicyVersion+1 {
		t.Fatalf("delete version = %d, want %d", stateDeleted.PolicyVersion, stateVerified.PolicyVersion+1)
	}
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationStatus != model.DataScopeRelationUnverifiable || rel.PolicyVersion != stateDeleted.PolicyVersion {
		t.Fatalf("relation after delete = %+v", rel)
	}
	if shadow, _ := svc.Store.GetChatShadow(ctx, tenantID, "chat-biz-1", false); shadow != nil {
		t.Fatalf("chat shadow survived delete: %+v", shadow)
	}
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("deleted target = %v, want 41314", err)
	}
}

func TestDataScopeSearchAndAgentDeleteInvalidatesRelation(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	nowFn := func() time.Time { return time.Now().UTC() }
	ds.Now = nowFn
	svc.dataScopeNow = nowFn
	if err := svc.Store.UpsertSearchAppShadow(ctx, &model.SearchAppShadow{
		ID: "search-biz-1", TenantID: tenantID, Name: "biz search", DatasetIDs: "link-biz-1", Status: model.TenantStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertAgentShadow(ctx, &model.AgentShadow{
		ID: "agent-biz-1", TenantID: tenantID, Title: "biz agent", Status: model.TenantStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	live := svc.RAGFlow.(*dsBusinessClient)
	live.SetSearchApp("search-biz-1", []string{"rag-biz-1"}, 1)
	live.SetAgent("agent-biz-1", map[string]interface{}{}, 1)
	for _, assistantID := range []string{"search-biz-1", "agent-biz-1"} {
		state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
		dsBindRelation(t, svc, ds, tenantID, actorID, assistantID, state.PolicyVersion, time.Now().UTC().Add(24*time.Hour), []string{"rag-biz-1"})
	}
	stateBefore, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if err := svc.DeleteSearchApp(ctx, tenantID, "search-biz-1", false, actorID); err != nil {
		t.Fatalf("delete search app: %v", err)
	}
	stateAfterSearch, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateAfterSearch.PolicyVersion != stateBefore.PolicyVersion+1 {
		t.Fatalf("search delete version = %d, want %d", stateAfterSearch.PolicyVersion, stateBefore.PolicyVersion+1)
	}
	if rel, _ := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "search-biz-1"); rel == nil ||
		rel.RelationStatus != model.DataScopeRelationUnverifiable || rel.PolicyVersion != stateAfterSearch.PolicyVersion {
		t.Fatalf("search relation after delete = %+v", rel)
	}
	if _, err := svc.DeleteAgent(ctx, tenantID, "agent-biz-1", false, actorID); err != nil {
		t.Fatalf("delete agent: %v", err)
	}
	stateAfterAgent, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateAfterAgent.PolicyVersion != stateAfterSearch.PolicyVersion+1 {
		t.Fatalf("agent delete version = %d, want %d", stateAfterAgent.PolicyVersion, stateAfterSearch.PolicyVersion+1)
	}
	if rel, _ := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "agent-biz-1"); rel == nil ||
		rel.RelationStatus != model.DataScopeRelationUnverifiable || rel.PolicyVersion != stateAfterAgent.PolicyVersion {
		t.Fatalf("agent relation after delete = %+v", rel)
	}
}

func TestDataScopeLifecycleInvalidationIsNoopBeforeActivation(t *testing.T) {
	svc, _, tenantID, _ := newDataScopeKernel(t)
	ctx := context.Background()
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-pre-activation", TenantID: tenantID, Name: "unactivated chat", DatasetIDs: "link-none", Status: model.TenantStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.BatchUpdateChatStatus(ctx, tenantID, false, []string{"chat-pre-activation"}, model.TenantStatusDisabled); err != nil {
		t.Fatalf("pre-activation disable: %v", err)
	}
	if state, err := svc.Store.GetDataScopeState(ctx, tenantID); err != nil || state != nil {
		t.Fatalf("pre-activation disable created state: %+v, %v", state, err)
	}
}

func TestDataScopeDatasetDeleteInvalidatesRelationsAndReplayAcceptsEvent(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	nowFn := func() time.Time { return time.Now().UTC() }
	ds.Now = nowFn
	svc.dataScopeNow = nowFn

	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, time.Now().UTC().Add(24*time.Hour), []string{"rag-biz-1"})
	dsBindRelation(t, svc, ds, tenantID, actorID, "unrelated-biz-2", state.PolicyVersion+1, time.Now().UTC().Add(24*time.Hour), []string{"rag-other"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	if ids, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); err != nil || len(ids) != 1 || ids[0] != "rag-biz-1" {
		t.Fatalf("pre-delete target = %v, %v", ids, err)
	}
	snapshot := projectionTestSnapshot(t, svc, tenantID, "chat-biz-1", "req-ds-dataset-delete",
		`[{"id":"c1","dataset_id":"link-biz-1","chunk_id":"chunk-1","citation_locator":"doc#L1"}]`)
	oldProjection, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, "web")
	if err != nil {
		t.Fatalf("pre-delete projection: %v", err)
	}

	stateBefore, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	outcome, err := svc.DeleteDataset(ctx, tenantID, "link-biz-1", actorID)
	if err != nil || outcome.DatasetID != "link-biz-1" {
		t.Fatalf("delete dataset = %+v, %v", outcome, err)
	}
	stateAfter, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateAfter.PolicyVersion != stateBefore.PolicyVersion+1 {
		t.Fatalf("delete dataset version = %d, want %d", stateAfter.PolicyVersion, stateBefore.PolicyVersion+1)
	}
	// The link and every relation are invalidated, including assistants whose
	// relation hash did not mention the deleted dataset: hashes are not invertible
	// and a later use must re-verify from the live engine.
	if link, err := svc.Store.GetDatasetLink(ctx, tenantID, "link-biz-1"); err != nil || link != nil {
		t.Fatalf("dataset link after delete = %+v, %v", link, err)
	}
	for _, assistantID := range []string{"chat-biz-1", "unrelated-biz-2"} {
		rel, err := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, assistantID)
		if err != nil || rel == nil || rel.RelationStatus != model.DataScopeRelationUnverifiable ||
			rel.RelationVerifiedAt != nil || rel.UpstreamRevision != "" ||
			rel.PolicyVersion != stateAfter.PolicyVersion {
			t.Fatalf("relation %s after dataset delete = %+v, %v", assistantID, rel, err)
		}
	}
	var audit *model.DataScopeAuditEvent
	audits, _ := svc.Store.ListDataScopeAuditEvents(ctx, tenantID, 200)
	for i := range audits {
		if audits[i].EventType == "data_scope.dataset_deleted" {
			audit = &audits[i]
			break
		}
	}
	if audit == nil || audit.AggregateType != "data_scope_dataset" || audit.AggregateID != "link-biz-1" ||
		audit.ActorID != actorID || audit.Source != "data_scope.lifecycle" ||
		audit.OldPolicyVersion != stateBefore.PolicyVersion || audit.NewPolicyVersion != stateAfter.PolicyVersion ||
		!strings.Contains(audit.AfterJSON, "chat-biz-1") || !strings.Contains(audit.AfterJSON, "unrelated-biz-2") {
		t.Fatalf("dataset delete audit = %+v", audit)
	}
	if _, err := svc.DeleteDataset(ctx, tenantID, "link-biz-1", actorID); err == nil {
		t.Fatalf("repeat dataset delete succeeded")
	}
	stateRepeat, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateRepeat.PolicyVersion != stateAfter.PolicyVersion {
		t.Fatalf("repeat dataset delete bumped version %d -> %d", stateAfter.PolicyVersion, stateRepeat.PolicyVersion)
	}
	// The old projection is never reused after the dataset generation bump.
	fresh, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, "web")
	if err == nil && fresh.ID == oldProjection.ID {
		t.Fatalf("old projection reused after dataset delete: %+v", fresh)
	}
	// DS-31 replay accepts the new lifecycle event at the new policy version.
	if _, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, stateAfter.PolicyVersion,
		dsEvalDataset(tenantID, actorID, "link-biz-1"), nowFn()); err != nil {
		t.Fatalf("replay across dataset delete event: %v", err)
	}
}

func TestDataScopeDatasetDeleteInvalidationIsNoopBeforeActivation(t *testing.T) {
	svc, _, tenantID, _ := newDataScopeKernel(t)
	svc.RAGFlow = newDSBusinessClient()
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-pre-activation", TenantID: tenantID, RAGFlowDatasetID: "rag-pre", Name: "pre",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteDataset(ctx, tenantID, "link-pre-activation"); err != nil {
		t.Fatalf("pre-activation dataset delete: %v", err)
	}
	if state, err := svc.Store.GetDataScopeState(ctx, tenantID); err != nil || state != nil {
		t.Fatalf("pre-activation dataset delete created state: %+v, %v", state, err)
	}
	audits, err := svc.Store.ListDataScopeAuditEvents(ctx, tenantID, 10)
	if err != nil || len(audits) != 0 {
		t.Fatalf("pre-activation dataset delete wrote audits: %+v, %v", audits, err)
	}
}

func TestDataScopeReconcileDatasetAndChatDeletionInvalidatesRelations(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	nowFn := func() time.Time { return time.Now().UTC() }
	ds.Now = nowFn
	svc.dataScopeNow = nowFn
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, time.Now().UTC().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")

	// The dataset left the engine out-of-band: reconciliation removes the link and
	// invalidates the cached DataScope generation/relations in the same transaction.
	stateBefore, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if err := svc.ReconcileExternalResources(ctx, tenantID); err != nil {
		t.Fatalf("reconcile dataset: %v", err)
	}
	stateAfterDataset, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateAfterDataset.PolicyVersion != stateBefore.PolicyVersion+1 {
		t.Fatalf("reconcile dataset version = %d, want %d", stateAfterDataset.PolicyVersion, stateBefore.PolicyVersion+1)
	}
	rel, _ := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationStatus != model.DataScopeRelationUnverifiable ||
		rel.PolicyVersion != stateAfterDataset.PolicyVersion {
		t.Fatalf("relation after reconcile dataset = %+v", rel)
	}
	// The chat is still live upstream, so reconciliation left its shadow in place.
	if shadow, _ := svc.Store.GetChatShadow(ctx, tenantID, "chat-biz-1", false); shadow == nil {
		t.Fatalf("live chat shadow was removed by dataset reconciliation")
	}

	// Now the assistant disappears upstream too: reconciliation removes its shadow
	// and invalidates the assistant relation/generation.
	live := svc.RAGFlow.(*dsBusinessClient)
	if err := live.DeleteChat(ctx, "chat-biz-1"); err != nil {
		t.Fatalf("delete upstream chat: %v", err)
	}
	if err := svc.ReconcileExternalResources(ctx, tenantID); err != nil {
		t.Fatalf("reconcile chat: %v", err)
	}
	stateAfterChat, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateAfterChat.PolicyVersion != stateAfterDataset.PolicyVersion+1 {
		t.Fatalf("reconcile chat version = %d, want %d", stateAfterChat.PolicyVersion, stateAfterDataset.PolicyVersion+1)
	}
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationStatus != model.DataScopeRelationUnverifiable ||
		rel.PolicyVersion != stateAfterChat.PolicyVersion {
		t.Fatalf("relation after reconcile chat = %+v", rel)
	}
	if shadow, _ := svc.Store.GetChatShadow(ctx, tenantID, "chat-biz-1", false); shadow != nil {
		t.Fatalf("chat shadow survived reconciliation: %+v", shadow)
	}
}

func TestApprovalDeleteExecutorsAttributeLifecycleAuditToRequester(t *testing.T) {
	svc, _, tenantID, _, requesterID := dsBusinessFixture(t)
	ctx := context.Background()
	live := svc.RAGFlow.(*dsBusinessClient)
	live.SetAgent("agent-biz-1", map[string]interface{}{}, 100)
	if err := svc.Store.UpsertAgentShadow(ctx, &model.AgentShadow{
		ID: "agent-biz-1", TenantID: tenantID, Title: "biz agent", Status: model.TenantStatusActive,
	}); err != nil {
		t.Fatal(err)
	}

	chatApproval := &model.Approval{
		ID: "ap-chat-delete", TenantID: tenantID, TargetTenantID: tenantID,
		RequesterID: requesterID, ObjectType: model.ApprovalObjectChat,
		Action: model.ApprovalActionDelete, ObjectID: "chat-biz-1",
	}
	if _, err := svc.executeChatDelete(ctx, nil, chatApproval); err != nil {
		t.Fatalf("execute chat delete: %v", err)
	}
	chatAudits, err := svc.Store.ListDataScopeAuditEvents(ctx, tenantID, 1)
	if err != nil || len(chatAudits) != 1 || chatAudits[0].EventType != "data_scope.assistant_lifecycle_changed" ||
		chatAudits[0].AggregateID != "chat-biz-1" || chatAudits[0].ActorID != requesterID {
		t.Fatalf("chat delete audit = %+v, %v", chatAudits, err)
	}

	agentApproval := &model.Approval{
		ID: "ap-agent-delete", TenantID: tenantID, TargetTenantID: tenantID,
		RequesterID: requesterID, ObjectType: model.ApprovalObjectAgent,
		Action: model.ApprovalActionDelete, ObjectID: "agent-biz-1",
	}
	if _, err := svc.executeAgentDelete(ctx, nil, agentApproval); err != nil {
		t.Fatalf("execute agent delete: %v", err)
	}
	agentAudits, err := svc.Store.ListDataScopeAuditEvents(ctx, tenantID, 1)
	if err != nil || len(agentAudits) != 1 || agentAudits[0].EventType != "data_scope.assistant_lifecycle_changed" ||
		agentAudits[0].AggregateID != "agent-biz-1" || agentAudits[0].ActorID != requesterID {
		t.Fatalf("agent delete audit = %+v, %v", agentAudits, err)
	}
}
