package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// dsBusinessClient gives the DataScope business tests a live upstream chat
// whose dataset relation can be changed independently of the local shadow,
// modelling the DS-32 rule that RAGFlow is the execution fact and final source.
type dsBusinessClient struct {
	*ragflow.Mock
	mu         sync.Mutex
	chats      map[string]*ragflow.Chat
	searchApps map[string]*ragflow.SearchApp
	agents     map[string]*ragflow.Agent
	sessions   map[string]map[string]*ragflow.Session
}

func newDSBusinessClient() *dsBusinessClient {
	return &dsBusinessClient{
		Mock: ragflow.NewMock(), chats: map[string]*ragflow.Chat{},
		searchApps: map[string]*ragflow.SearchApp{}, agents: map[string]*ragflow.Agent{},
		sessions: map[string]map[string]*ragflow.Session{},
	}
}

func (c *dsBusinessClient) SetSession(chatID, sessionID string, messages []ragflow.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions[chatID] == nil {
		c.sessions[chatID] = map[string]*ragflow.Session{}
	}
	c.sessions[chatID][sessionID] = &ragflow.Session{
		ID: sessionID, ChatID: chatID, Messages: append([]ragflow.Message(nil), messages...),
	}
}

func (c *dsBusinessClient) GetChatSession(ctx context.Context, chatID, sessionID string) (*ragflow.Session, error) {
	c.mu.Lock()
	if byChat := c.sessions[chatID]; byChat != nil {
		if sess := byChat[sessionID]; sess != nil {
			copy := *sess
			copy.Messages = append([]ragflow.Message(nil), sess.Messages...)
			c.mu.Unlock()
			return &copy, nil
		}
	}
	c.mu.Unlock()
	return c.Mock.GetChatSession(ctx, chatID, sessionID)
}

func (c *dsBusinessClient) SetSearchApp(id string, datasetIDs []string, updated int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.searchApps[id] = &ragflow.SearchApp{
		ID: id, Name: id, UpdateTime: updated,
		SearchConfig: &ragflow.SearchConfig{KbIDs: append([]string(nil), datasetIDs...)},
	}
}

func (c *dsBusinessClient) GetSearchApp(_ context.Context, id string) (*ragflow.SearchApp, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	app, ok := c.searchApps[id]
	if !ok {
		return nil, fmt.Errorf("search app not found: %s", id)
	}
	copy := *app
	if app.SearchConfig != nil {
		cfg := *app.SearchConfig
		cfg.KbIDs = append([]string(nil), app.SearchConfig.KbIDs...)
		copy.SearchConfig = &cfg
	}
	return &copy, nil
}

func (c *dsBusinessClient) SetAgent(id string, dsl map[string]interface{}, updated int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.agents[id] = &ragflow.Agent{ID: id, Title: id, Dsl: dsl, UpdateTime: updated}
}

func (c *dsBusinessClient) GetAgent(_ context.Context, id string) (*ragflow.Agent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	agent, ok := c.agents[id]
	if !ok {
		return nil, fmt.Errorf("agent not found: %s", id)
	}
	copy := *agent
	return &copy, nil
}

func (c *dsBusinessClient) ListChatSessions(_ context.Context, chatID string, _ ragflow.SessionListOptions) ([]ragflow.Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.chats[chatID]; !ok {
		return nil, fmt.Errorf("chat not found: %s", chatID)
	}
	return nil, nil
}

func (c *dsBusinessClient) DeleteSearchApp(_ context.Context, searchAppID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.searchApps[searchAppID]; !ok {
		return fmt.Errorf("search app not found: %s", searchAppID)
	}
	delete(c.searchApps, searchAppID)
	return nil
}

func (c *dsBusinessClient) DeleteAgent(_ context.Context, agentID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.agents[agentID]; !ok {
		return fmt.Errorf("agent not found: %s", agentID)
	}
	delete(c.agents, agentID)
	return nil
}

func (c *dsBusinessClient) SetChat(chatID string, datasetIDs []string, updated int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chats[chatID] = &ragflow.Chat{ID: chatID, Name: chatID, Status: "active", DatasetIDs: append([]string(nil), datasetIDs...), CreateTime: 1, UpdateTime: updated}
}

func (c *dsBusinessClient) DeleteDataset(_ context.Context, _ string) error {
	return nil
}

func (c *dsBusinessClient) ListChats(_ context.Context) ([]ragflow.Chat, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ragflow.Chat, 0, len(c.chats))
	for _, chat := range c.chats {
		copy := *chat
		copy.DatasetIDs = append([]string(nil), chat.DatasetIDs...)
		out = append(out, copy)
	}
	return out, nil
}

func (c *dsBusinessClient) DeleteChat(_ context.Context, chatID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.chats, chatID)
	return nil
}

func (c *dsBusinessClient) GetChat(_ context.Context, chatID string) (*ragflow.Chat, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	chat, ok := c.chats[chatID]
	if !ok {
		return nil, fmt.Errorf("chat not found: %s", chatID)
	}
	copy := *chat
	copy.DatasetIDs = append([]string(nil), chat.DatasetIDs...)
	return &copy, nil
}

func dsBusinessFixture(t *testing.T) (*Service, *DataScopeService, string, string, string) {
	t.Helper()
	svc, ds, tenantID, _ := newDataScopeKernel(t)
	live := newDSBusinessClient()
	live.SetChat("chat-biz-1", []string{"rag-biz-1"}, 100)
	svc.RAGFlow = live
	ctx := context.Background()
	actor, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-biz-actor", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-biz-approver", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-1", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-1", Name: "biz-kb",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-biz-1", TenantID: tenantID, Name: "biz chat", DatasetIDs: "link-biz-1", OwnerID: actor.ID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	activateDS(t, svc, ds, tenantID, actor.ID, approver.ID)
	return svc, ds, tenantID, actor.ID, approver.ID
}

func dsBindRelation(t *testing.T, svc *Service, ds *DataScopeService, tenantID, actorID, assistantID string, expectedVersion int64, validUntil time.Time, datasetIDs []string) {
	t.Helper()
	v := expectedVersion
	if _, err := ds.BindAssistantRelation(context.Background(), DataScopeAssistantRelationRequest{
		TenantID: tenantID, AssistantID: assistantID, Source: "ragflow",
		RelationHash: DataScopeRelationHash(datasetIDs), RelationValidUntil: validUntil,
		ActorID: actorID, ExpectedPolicyVersion: &v,
	}); err != nil {
		t.Fatal(err)
	}
}

func dsAllowPassthrough(t *testing.T, svc *Service, ds *DataScopeService, tenantID, actorID, approverID, datasetID, assistantID string) {
	t.Helper()
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	objectID := DataScopePassthroughExceptionObjectID(datasetID, assistantID)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopePassthroughException, model.ApprovalActionException, objectID)
	version := state.PolicyVersion
	if _, err := ds.CreatePassthroughException(ctx, DataScopePassthroughExceptionRequest{
		TenantID: tenantID, DatasetID: datasetID, AssistantID: assistantID,
		RequestedBy: actorID, ApprovedBy: approverID, ApprovalID: ap,
		Reason: "test passthrough exception", ResidualRiskNotice: "no document-level filtering",
		ExpiresAt: ds.Now().Add(24 * time.Hour), ExpectedPolicyVersion: &version,
	}); err != nil {
		t.Fatalf("passthrough exception: %v", err)
	}
}

func TestDataScopeBusinessTargetEnforcesAssistantAndDataset(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()

	// Without a grant the business target must fail closed with the dedicated band.
	_, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1")
	if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("unbound chat relation = %v, want 41314", err)
	}

	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	grantDataset := func(effect string, version int64) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", effect)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, version,
			model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", effect)); err != nil {
			t.Fatalf("grant dataset %s: %v", effect, err)
		}
	}
	grantAssistant := func(effect string, version int64) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", effect)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, version,
			model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", effect)); err != nil {
			t.Fatalf("grant assistant %s: %v", effect, err)
		}
	}
	grantDataset(model.DataScopeEffectAllow, state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	grantAssistant(model.DataScopeEffectAllow, state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})

	// DS-28: grants alone are not enough for a passthrough entry point.
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopePassthroughIneligible {
		t.Fatalf("passthrough without proof = %v, want 41312", err)
	}
	// An approved, time-boxed exception enables the passthrough path.
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	ids, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1")
	if err != nil || len(ids) != 1 || ids[0] != "rag-biz-1" {
		t.Fatalf("granted chat = %v, %v", ids, err)
	}

	// An explicit dataset deny overrides the allow and cannot be bypassed.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	grantDataset(model.DataScopeEffectDeny, state.PolicyVersion)
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("denied dataset must refuse target, got %v", err)
	}
}

func TestDataScopeTurnEvidenceContinuationFailsClosed(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := svc.DataScope().RecordTurnEvidence(ctx, DataScopeTurnEvidenceRequest{
		TenantID: tenantID, ConversationID: "session-biz-1", TurnID: "turn-biz-1", ActorID: actorID,
		DatasetIDs: []string{"rag-biz-1"}, ValidUntil: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-biz-1", "session-biz-1", []string{"rag-biz-1"}); err != nil {
		t.Fatalf("matching continuation = %v", err)
	}
	if err := svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-biz-1", "session-biz-1", []string{"rag-biz-2"}); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("changed relation = %v, want 41314", err)
	}
}

func TestDataScopeTurnContinuationIgnoresOpenerGreetingButRejectsUserHistory(t *testing.T) {
	svc, _, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	live := svc.RAGFlow.(*dsBusinessClient)

	// A freshly created RAGFlow v1.1 session only holds the assistant opener
	// greeting (assistant role, no prior user turn), so the first turn is allowed.
	live.SetSession("chat-biz-1", "session-opener-only", []ragflow.Message{
		{Role: "assistant", Content: "你好！请输入制度主题。"},
	})
	if err := svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-biz-1", "session-opener-only", []string{"rag-biz-1"}); err != nil {
		t.Fatalf("opener-only session = %v, want allowed", err)
	}

	// Once a user turn exists without a recorded snapshot, continuation fails closed.
	live.SetSession("chat-biz-1", "session-with-history", []ragflow.Message{
		{Role: "assistant", Content: "你好！请输入制度主题。"},
		{Role: "user", Content: "制度文件的用途是什么？"},
		{Role: "assistant", Content: "用于规范流程。"},
	})
	if err := svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-biz-1", "session-with-history", []string{"rag-biz-1"}); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("session with user history = %v, want 41314", err)
	}
}

func TestDataScopeAnswerSnapshotRechecksCurrentPolicy(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}
	snapshot := &model.AnswerSnapshot{
		ID: id.New(), TenantID: tenantID, AnswerSchemaVersion: model.AnswerSchemaVersion,
		CitationsJSON: `[{"dataset_id":"link-biz-1"}]`,
	}
	if err := svc.enforceAnswerSnapshotDataScope(ctx, actorID, tenantID, snapshot); err != nil {
		t.Fatalf("allowed snapshot = %v", err)
	}
	snapshot.CitationsJSON = `[{"dataset_id":"link-not-linked"}]`
	if err := svc.enforceAnswerSnapshotDataScope(ctx, actorID, tenantID, snapshot); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("unregistered dataset in snapshot = %v, want 41316", err)
	}
}

func TestDataScopeBusinessRelationSyncsOnWriteAndDrift(t *testing.T) {
	svc, _, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()

	// No relation exists until a write path records the verified snapshot.
	if err := svc.bindBusinessTargetRelation(ctx, tenantID, actorID, "chat", "chat-biz-1"); err != nil {
		t.Fatalf("bind relation: %v", err)
	}
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	rel, err := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if err != nil || rel == nil {
		t.Fatalf("relation after create = %+v, %v", rel, err)
	}
	if rel.RelationHash != DataScopeRelationHash([]string{"rag-biz-1"}) || rel.PolicyVersion != state.PolicyVersion {
		t.Fatalf("relation snapshot = %+v, want hash of rag-biz-1 at v%d", rel, state.PolicyVersion)
	}

	// A rename does not change the relation and must not bump the generation.
	versionBefore := state.PolicyVersion
	if err := svc.bindBusinessTargetRelation(ctx, tenantID, actorID, "chat", "chat-biz-1"); err != nil {
		t.Fatalf("rebind unchanged relation: %v", err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	if state.PolicyVersion != versionBefore {
		t.Fatalf("unchanged relation bumped policy version %d -> %d", versionBefore, state.PolicyVersion)
	}

	// Upstream drift is detected at use time, re-bound, and bumps the generation.
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	shadow, err := svc.Store.GetChatShadow(ctx, tenantID, "chat-biz-1", false)
	if err != nil || shadow == nil {
		t.Fatalf("shadow: %+v, %v", shadow, err)
	}
	shadow.DatasetIDs = "link-biz-1,link-biz-2"
	if err := svc.Store.UpsertChatShadow(ctx, shadow); err != nil {
		t.Fatal(err)
	}
	if live, ok := svc.RAGFlow.(*dsBusinessClient); ok {
		live.SetChat("chat-biz-1", []string{"rag-biz-1", "rag-biz-2"}, 101)
	}
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("drifted target without grant = %v, want 41316", err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	wantHash := DataScopeRelationHash([]string{"rag-biz-1", "rag-biz-2"})
	if rel == nil || rel.RelationHash != wantHash || rel.PolicyVersion != state.PolicyVersion || state.PolicyVersion <= versionBefore {
		t.Fatalf("drift not synced: rel=%+v state=%+v", rel, state)
	}
}

func TestDataScopeRelationBindingAcceptsChatAndSearchAssistants(t *testing.T) {
	svc, _, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.UpsertSearchAppShadow(ctx, &model.SearchAppShadow{
		ID: "search-biz-1", TenantID: tenantID, Name: "biz search", DatasetIDs: "link-biz-1", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	ds := NewDataScopeService(svc.Store)
	for _, assistantID := range []string{"chat-biz-1", "search-biz-1"} {
		state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
		version := state.PolicyVersion
		if _, err := ds.BindAssistantRelation(ctx, DataScopeAssistantRelationRequest{
			TenantID: tenantID, AssistantID: assistantID, Source: "ragflow",
			RelationHash: DataScopeRelationHash([]string{"rag-biz-1"}), RelationValidUntil: ds.Now().Add(time.Hour),
			ActorID: actorID, ExpectedPolicyVersion: &version,
		}); err != nil {
			t.Fatalf("bind relation for %s: %v", assistantID, err)
		}
	}
}

func TestDataScopeFiltersDatasetListAndReferenceReads(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-ref", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}
	items, err := svc.FilterDatasetsForActor(ctx, actorID, []DatasetSummary{
		{ID: "link-biz-1", TenantID: tenantID, Name: "biz-kb"},
		{ID: "link-biz-2", TenantID: tenantID, Name: "biz-kb-2"},
	})
	if err != nil {
		t.Fatalf("filter datasets: %v", err)
	}
	if len(items) != 1 || items[0].ID != "link-biz-1" {
		t.Fatalf("filtered datasets = %+v, want only link-biz-1", items)
	}
	// C-05: chunk/reference reads enforce the actor's dataset DataScope.
	if _, err := svc.GetChatChunk(ctx, tenantID, actorID, "rag-biz-ref", "doc", "chunk", false); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("ungranted chunk read = %v, want 41316", err)
	}
}

func TestDataScopeAuthorizationProjectionIncludesPolicyAndDecisionSummary(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	projectionHash := func(citations string) string {
		t.Helper()
		projection, err := svc.buildAuthorizationProjection(ctx, tenantID, "", id.New(), actorID, "", "web", citations, nil, nil, model.AttributionSourceActor)
		if err != nil {
			t.Fatalf("build projection: %v", err)
		}
		return projection.PolicyInputHash
	}
	denied := projectionHash(`[{"dataset_id":"link-biz-1"}]`)
	noCitations := projectionHash(`[]`)
	if denied == noCitations {
		t.Fatal("projection hash must bind the DataScope decision summary (deny vs no_citations)")
	}

	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}
	allowed := projectionHash(`[{"dataset_id":"link-biz-1"}]`)
	if allowed == denied {
		t.Fatal("projection hash must change when the dataset decision flips from deny to allow")
	}

	// A policy-version bump with the same decision must also change the hash.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	assistantKey := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", model.DataScopeEffectAllow)
	ap2 := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, assistantKey)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap2, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}
	afterVersionBump := projectionHash(`[{"dataset_id":"link-biz-1"}]`)
	if afterVersionBump == allowed {
		t.Fatal("projection hash must bind data_scope_policy_version")
	}
}

func TestDataScopeContentPlaneEntriesFailClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()

	// Audit export must recheck the answer snapshot's datasets for the caller.
	snapshot := &model.AnswerSnapshot{
		ID: id.New(), TenantID: tenantID, AnswerRunID: "",
		AnswerSchemaVersion: model.AnswerSchemaVersion, LifecycleState: "delivered",
		AnswerStatus: model.AnswerStatusAnswered, CompletionReason: model.CompletionReasonNormal,
		ReasonCode: "TEST_ANSWERED", Content: "answer", CitationsJSON: `[{"dataset_id":"link-biz-1"}]`,
		CanonicalHash: id.New() + id.New(), HashAlgorithm: "sha256", BindingStatus: "unbound",
	}
	if err := svc.Store.CreateAnswerSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateAuditExportForAnswer(ctx, approverID, tenantID, AuditExportInput{
		AnswerSnapshotID: snapshot.ID, IdempotencyKey: "ds-audit-1", TraceID: "ds-audit-trace",
	}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("audit export without dataset grant = %v, want 41316", err)
	}
	if _, err := svc.ListDocumentsForUser(ctx, tenantID, "link-biz-1", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("document list without dataset grant = %v, want 41316", err)
	}
	ownScope := TenantScope{Kind: TenantScopeCurrent, ActorTenantID: tenantID, AllowedTenantIDs: []string{tenantID}}
	if _, _, err := svc.ListDocumentChunksForScope(ctx, ownScope, actorID, "link-biz-1", "doc-1", 1, 10); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("document chunks without dataset grant = %v, want 41316", err)
	}
	if _, _, err := svc.GetDocumentContentForScope(ctx, ownScope, actorID, "link-biz-1", "doc-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("document preview without dataset grant = %v, want 41316", err)
	}
	// DS-01/DS-02: a direct dataset id lookup, graph, config or document list
	// must not bypass the actor-filtered dataset list.
	if _, err := svc.GetDatasetForScope(ctx, ownScope, actorID, "link-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("dataset detail without dataset grant = %v, want 41316", err)
	}
	if _, err := svc.GetDatasetGraphForScope(ctx, ownScope, actorID, "link-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("dataset graph without dataset grant = %v, want 41316", err)
	}
	if _, err := svc.GetDatasetConfigForScope(ctx, ownScope, actorID, "link-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("dataset config without dataset grant = %v, want 41316", err)
	}
	if _, err := svc.ListDocumentsForScope(ctx, ownScope, actorID, "link-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("scoped document list without dataset grant = %v, want 41316", err)
	}
	if _, err := svc.GetParseProfileForScope(ctx, ownScope, actorID, "link-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("parse profile without dataset grant = %v, want 41316", err)
	}

	// Agent upload must verify the assistant relation before touching RAGFlow.
	if err := svc.Store.UpsertAgentShadow(ctx, &model.AgentShadow{
		ID: "agent-biz-1", TenantID: tenantID, Title: "biz agent", Status: "active", OwnerID: actorID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadAgentFile(ctx, tenantID, "agent-biz-1", actorID, "note.txt", []byte("hello")); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("agent upload without relation = %v, want 41314", err)
	}

	// Report revisions must recheck frozen dataset bindings (and fail closed on malformed JSON).
	revision := &model.ReportRevision{TenantID: tenantID, DatasetsJSON: `[{"dataset_id":"link-biz-1","engine_dataset_id":"rag-biz-1"}]`}
	if err := svc.enforceReportRevisionDataScope(ctx, actorID, tenantID, revision); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("report revision without dataset grant = %v, want 41316", err)
	}
	malformed := &model.ReportRevision{TenantID: tenantID, DatasetsJSON: `{bad`}
	if err := svc.enforceReportRevisionDataScope(ctx, actorID, tenantID, malformed); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("malformed report bindings = %v, want 41314", err)
	}

	// Native retrieval (knowledge strategy) and the last model-call choke point
	// (egress gate) must also fail closed for an unauthorized dataset.
	if err := svc.Store.CreateKnowledgeStrategy(ctx, &model.KnowledgeStrategy{
		ID: "strategy-biz-1", TenantID: tenantID, DatasetID: "link-biz-1",
		StrategyType: model.KnowledgeStrategySemantic, RAGFlowCapability: "retrieval",
		Config: `{}`, FallbackStrategy: "", AuthorizationScope: "{}", ProbeStatus: model.KnowledgeProbeStatusUnknown,
		Active: true, CreatedBy: actorID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ExecuteKnowledgeStrategy(ctx, tenantID, actorID, "strategy-biz-1", KnowledgeStrategyRetrieveInput{Question: "hello"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("knowledge strategy without dataset grant = %v, want 41316", err)
	}
	if err := svc.EnforceEgressGate(ctx, EgressGateInput{
		Path: "chat", TenantID: tenantID, ActorID: actorID, DatasetIDs: []string{"link-biz-1"}, TargetModel: "external-model",
	}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("egress gate without dataset grant = %v, want 41316", err)
	}
	if err := svc.EnforceEgressGate(ctx, EgressGateInput{
		Path: "chat", TenantID: tenantID, ActorID: actorID, ContextClaimed: true, TargetModel: "external-model",
	}); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("egress context without dataset source = %v, want 41314", err)
	}

	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}
	if err := svc.enforceReportRevisionDataScope(ctx, actorID, tenantID, revision); err != nil {
		t.Fatalf("granted report revision = %v", err)
	}
	if ds, err := svc.GetDatasetForScope(ctx, ownScope, actorID, "link-biz-1"); err != nil || ds.ID != "link-biz-1" {
		t.Fatalf("granted dataset detail = %+v, %v", ds, err)
	}
	if _, err := svc.GetDatasetGraphForScope(ctx, ownScope, actorID, "link-biz-1"); err != nil {
		t.Fatalf("granted dataset graph = %v", err)
	}
	if _, err := svc.GetDatasetConfigForScope(ctx, ownScope, actorID, "link-biz-1"); err != nil {
		t.Fatalf("granted dataset config = %v", err)
	}
	if _, err := svc.ListDocumentsForScope(ctx, ownScope, actorID, "link-biz-1"); err != nil {
		t.Fatalf("granted scoped document list = %v", err)
	}
	if _, err := svc.GetParseProfileForScope(ctx, ownScope, actorID, "link-biz-1"); err != nil {
		t.Fatalf("granted parse profile = %v", err)
	}
}

func TestDataScopeScopedReadsAndSessionsFailClosed(t *testing.T) {
	svc, _, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	ownScope := TenantScope{Kind: TenantScopeCurrent, ActorTenantID: tenantID, AllowedTenantIDs: []string{tenantID}}
	if err := svc.Store.UpsertAgentShadow(ctx, &model.AgentShadow{
		ID: "agent-biz-read", TenantID: tenantID, Title: "biz agent", Status: "active", OwnerID: actorID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertSearchAppShadow(ctx, &model.SearchAppShadow{
		ID: "search-biz-read", TenantID: tenantID, Name: "biz search", Status: "active", OwnerID: actorID,
	}); err != nil {
		t.Fatal(err)
	}

	// Lists hide rows the actor cannot verify instead of failing the page.
	chats, total, err := svc.ListChatsForScope(ctx, ownScope, repository.ChatFilter{}, 1, 20, actorID)
	if err != nil || total != 0 || len(chats) != 0 {
		t.Fatalf("hidden chat list = %+v, %d, %v; want empty", chats, total, err)
	}
	agents, total, err := svc.ListAgentsForScope(ctx, ownScope, repository.AgentFilter{}, 1, 20, actorID)
	if err != nil || total != 0 || len(agents) != 0 {
		t.Fatalf("hidden agent list = %+v, %d, %v; want empty", agents, total, err)
	}
	apps, total, err := svc.ListSearchAppsForScope(ctx, ownScope, repository.SearchAppFilter{}, 1, 20, actorID)
	if err != nil || total != 0 || len(apps) != 0 {
		t.Fatalf("hidden search list = %+v, %d, %v; want empty", apps, total, err)
	}

	// Direct reads and every session surface must refuse before touching upstream.
	if _, err := svc.GetChatForScope(ctx, ownScope, "chat-biz-1", actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted chat read = %v, want 41314", err)
	}
	if _, err := svc.GetAgentForScope(ctx, ownScope, "agent-biz-read", actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted agent read = %v, want 41314", err)
	}
	if _, err := svc.GetAgentDetailForScope(ctx, ownScope, "agent-biz-read", actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted agent detail read = %v, want 41314", err)
	}
	if _, err := svc.GetSearchAppForScope(ctx, ownScope, "search-biz-read", actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted search app read = %v, want 41314", err)
	}
	if _, err := svc.ListChatSessions(ctx, tenantID, "chat-biz-1", false, ragflow.SessionListOptions{}, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted chat session list = %v, want 41314", err)
	}
	if _, err := svc.GetChatSession(ctx, tenantID, "chat-biz-1", "session-1", false, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted chat session read = %v, want 41314", err)
	}
	if _, _, err := svc.ListChatSessionMessages(ctx, tenantID, "chat-biz-1", "session-1", false, ragflow.SessionMessagePageOptions{}, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted chat session messages = %v, want 41314", err)
	}
	if _, err := svc.CreateChatSession(ctx, tenantID, "chat-biz-1", "new", false, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted chat session create = %v, want 41314", err)
	}
	if _, err := svc.UpdateChatSession(ctx, tenantID, "chat-biz-1", "session-1", "renamed", false, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted chat session rename = %v, want 41314", err)
	}
	if err := svc.DeleteChatSessions(ctx, tenantID, "chat-biz-1", []string{"session-1"}, false, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted chat session delete = %v, want 41314", err)
	}
	if _, _, err := svc.ListAgentSessions(ctx, tenantID, "agent-biz-read", false, ragflow.SessionListOptions{}, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted agent session list = %v, want 41314", err)
	}
	if _, err := svc.CreateAgentSession(ctx, tenantID, "agent-biz-read", "new", false, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted agent session create = %v, want 41314", err)
	}
	if _, err := svc.GetAgentSession(ctx, tenantID, "agent-biz-read", "session-1", false, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted agent session read = %v, want 41314", err)
	}
	if _, _, err := svc.ListAgentSessionMessages(ctx, tenantID, "agent-biz-read", "session-1", false, ragflow.SessionMessagePageOptions{}, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted agent session messages = %v, want 41314", err)
	}
	if err := svc.DeleteAgentSession(ctx, tenantID, "agent-biz-read", "session-1", false, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ungranted agent session delete = %v, want 41314", err)
	}

	// The dataset picker hides ungranted links and does not leak engine fallback.
	opts, err := svc.SearchAppDatasetOptions(ctx, ownScope, actorID)
	if err != nil || len(opts) != 0 {
		t.Fatalf("ungranted dataset options = %+v, %v; want empty", opts, err)
	}
}

// ScenarioID: SC-DS-33
// Trial runs persist question text and evidence excerpts. Reading, listing,
// idempotent replay and cancelling them must re-evaluate the actor's DataScope;
// hidden runs must be removed before the 20-row cap and must not starve a
// visible older run out of the response.
func TestDataScopeTrialRunReadsAndCancelFailClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion,
		ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID,
		model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID,
		model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")

	seedRun := func(runID, key, assistantID string, datasetIDs []string, createdAt time.Time) *model.TrialRun {
		t.Helper()
		snapshot, err := json.Marshal(TrialAuthoringSnapshot{
			AssistantID: assistantID, AssistantKind: model.TrialAssistantKindChat,
			DatasetIDs: datasetIDs, Mode: model.TrialModeRetrievalOnly, PolicyID: trialPolicyID,
		})
		if err != nil {
			t.Fatal(err)
		}
		datasetJSON, err := json.Marshal(datasetIDs)
		if err != nil {
			t.Fatal(err)
		}
		run := &model.TrialRun{
			ID: runID, TenantID: tenantID, IdempotencyKey: key,
			ScenarioTemplateID: "tpl-trial-ds", AssistantID: assistantID,
			AssistantKind: model.TrialAssistantKindChat, PolicyID: trialPolicyID,
			Mode: model.TrialModeRetrievalOnly, ValidationScope: model.TrialModeRetrievalOnly,
			AuthoringSnapshot: string(snapshot), DatasetIDs: string(datasetJSON),
			Status: model.TrialRunQueued, CreatedAt: createdAt, UpdatedAt: createdAt, Actor: actorID,
		}
		if err := svc.Store.CreateTrialRun(ctx, run); err != nil {
			t.Fatalf("seed trial run %s: %v", runID, err)
		}
		return run
	}

	now := time.Now().UTC()
	// More hidden runs than the 20-row response cap and all newer than the one
	// visible run. A post-limit filter would return an empty page here.
	hiddenIDs := make([]string, 0, 25)
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("trial-hidden-%02d", i)
		hiddenIDs = append(hiddenIDs, id)
		seedRun(id, "hidden-key-"+id, "chat-missing", []string{"link-biz-1"},
			now.Add(-time.Duration(25-i)*time.Minute))
	}
	visible := seedRun("trial-visible", "visible-key", "chat-biz-1", []string{"link-biz-1"},
		now.Add(-2*time.Hour))

	if _, err := svc.GetTrialRun(ctx, tenantID, hiddenIDs[0], actorID); dsErrCode(err) == 0 {
		t.Fatalf("hidden trial run read must fail closed, got nil")
	}
	if _, err := svc.GetTrialRun(ctx, tenantID, visible.ID, actorID); err != nil {
		t.Fatalf("visible trial run read: %v", err)
	}
	listed, err := svc.ListTrialRuns(ctx, tenantID, TrialRunInput{}, actorID)
	if err != nil {
		t.Fatalf("list trial runs: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != visible.ID {
		t.Fatalf("filtered trial run list = %+v, want only %s", listed, visible.ID)
	}
	// Idempotency replay of a hidden run must not bypass DataScope.
	if _, err := svc.CreateTrialRun(ctx, tenantID, actorID, TrialRunInput{
		ScenarioTemplateID: "tpl-trial-ds", AssistantID: "chat-missing",
		IdempotencyKey: "hidden-key-" + hiddenIDs[0],
	}); dsErrCode(err) == 0 {
		t.Fatal("hidden trial run idempotency replay must fail closed")
	}
	if _, err := svc.CreateTrialRun(ctx, tenantID, actorID, TrialRunInput{
		ScenarioTemplateID: "tpl-trial-ds", AssistantID: visible.AssistantID,
		IdempotencyKey: visible.IdempotencyKey,
	}); err != nil {
		t.Fatalf("visible trial run idempotency replay: %v", err)
	}
	// Cancel must check scope before mutating the run.
	if _, err := svc.CancelTrialRun(ctx, tenantID, actorID, hiddenIDs[0]); dsErrCode(err) == 0 {
		t.Fatal("hidden trial run cancel must fail closed")
	}
	stored, err := svc.Store.GetTrialRun(ctx, tenantID, hiddenIDs[0])
	if err != nil || stored == nil || stored.Status != model.TrialRunQueued {
		t.Fatalf("hidden trial run changed after denied cancel: %+v, %v", stored, err)
	}
	cancelled, err := svc.CancelTrialRun(ctx, tenantID, actorID, visible.ID)
	if err != nil || cancelled.Status != model.TrialRunCancelled {
		t.Fatalf("visible trial run cancel = %+v, %v", cancelled, err)
	}
	// Onboarding readiness projects chat/trial/answer facts and must also fail
	// closed for a hidden assistant or an unscoped tenant-wide aggregate.
	if _, err := svc.OnboardingReadiness(ctx, tenantID, "chat-missing", actorID); dsErrCode(err) == 0 {
		t.Fatal("onboarding readiness for hidden assistant must fail closed")
	}
	if _, err := svc.OnboardingReadiness(ctx, tenantID, "", actorID); dsErrCode(err) == 0 {
		t.Fatal("tenant-wide onboarding readiness without an assistant must fail closed")
	}
	if _, err := svc.OnboardingReadiness(ctx, tenantID, visible.AssistantID, actorID); err != nil {
		t.Fatalf("visible onboarding readiness: %v", err)
	}
	// Revoking the dataset grant hides the immutable run on subsequent reads.
	grants, err := svc.Store.ListDataScopeGrants(ctx, tenantID, model.DataScopeResourceDataset)
	if err != nil {
		t.Fatal(err)
	}
	datasetGrantID := ""
	for _, grant := range grants {
		if grant.SubjectType == model.DataScopeSubjectUser && grant.SubjectID == actorID &&
			grant.SelectorID == "link-biz-1" && grant.Effect == model.DataScopeEffectAllow {
			datasetGrantID = grant.ID
		}
	}
	if datasetGrantID == "" {
		t.Fatalf("dataset grant not found in %+v", grants)
	}
	dsRevokeForRecentTest(t, svc, ds, tenantID, actorID, datasetGrantID)
	if _, err := svc.GetTrialRun(ctx, tenantID, visible.ID, actorID); dsErrCode(err) == 0 {
		t.Fatal("revoked trial run read must fail closed")
	}
	listed, err = svc.ListTrialRuns(ctx, tenantID, TrialRunInput{}, actorID)
	if err != nil || len(listed) != 0 {
		t.Fatalf("revoked trial run list = %+v, %v; want empty", listed, err)
	}
}

func TestDataScopeFiltersKnowledgeOpsBoardAndDatasetFilter(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-biz-2", TenantID: tenantID, Name: "biz chat 2", DatasetIDs: "link-biz-2", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	grant := func(resource, selector, value string) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, resource, selector, value, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		st, err := svc.Store.GetDataScopeState(ctx, tenantID)
		if err != nil || st == nil {
			t.Fatal(err)
		}
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, st.PolicyVersion,
			model.DataScopeSubjectUser, actorID, resource, selector, value, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s/%s: %v", resource, value, err)
		}
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	grant(model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})

	seed := func(eventID, appType, appID string) {
		t.Helper()
		if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, &model.KnowledgeOpsEvent{
			ID: eventID, RequestID: "req-" + eventID, TenantID: tenantID, UserID: actorID,
			AppType: appType, AppID: appID, Question: "q", QuestionHash: "h", Status: model.KnowledgeOpsCompleted,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("ev-allowed", "chat", "chat-biz-1")
	seed("ev-denied", "chat", "chat-biz-2")
	seed("ev-dataset-ok", KnowledgeOpsAppTypeRetrievalTest, "link-biz-1")
	seed("ev-dataset-denied", KnowledgeOpsAppTypeRetrievalTest, "link-biz-2")

	events, total, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, false, 1, 50, repository.KnowledgeOpsFilter{}, actorID)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if total != 2 || len(events) != 2 {
		t.Fatalf("scoped events = %d/%d, want 2", len(events), total)
	}
	for _, event := range events {
		if event.ID != "ev-allowed" && event.ID != "ev-dataset-ok" {
			t.Fatalf("unexpected event visible: %s", event.ID)
		}
	}
	// Governance scopeAll keeps the tenant-wide view.
	_, totalAll, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, true, 1, 50, repository.KnowledgeOpsFilter{})
	if err != nil || totalAll != 4 {
		t.Fatalf("governance events = %d, %v, want 4", totalAll, err)
	}
	if _, err := svc.FeedbackLocalization(ctx, tenantID, "ev-denied", false, actorID); err == nil {
		t.Fatal("denied event localization must fail")
	}
	if err := svc.ReviewKnowledgeOpsEvent(ctx, tenantID, "ev-denied", false, repository.KnowledgeOpsReview{Status: model.KnowledgeOpsReviewResolved}, actorID); err == nil {
		t.Fatal("denied event review must fail")
	}
	// Cost attribution must not leak unauthorized or tenant-global buckets.
	for _, metric := range []*model.CostMetric{
		{RequestID: "cm-ok", TenantID: tenantID, UserID: actorID, Date: "2026-12-23", XDatasetID: "link-biz-1", TokensIn: 10, TokensOut: 5},
		{RequestID: "cm-denied", TenantID: tenantID, UserID: actorID, Date: "2026-12-23", XDatasetID: "link-biz-2", TokensIn: 20, TokensOut: 10},
		{RequestID: "cm-global", TenantID: tenantID, UserID: actorID, Date: "2026-12-23", TokensIn: 30, TokensOut: 15},
	} {
		if _, err := svc.Store.RecordCostMetric(ctx, metric); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := svc.KnowledgeOpsSummary(ctx, tenantID, false, "2026-12-23", "2026-12-23", "", actorID)
	if err != nil {
		t.Fatalf("scoped summary: %v", err)
	}
	if len(summary.CostAttribution) != 1 || summary.CostAttribution[0].DatasetID != "link-biz-1" {
		t.Fatalf("cost attribution leaked rows: %+v", summary.CostAttribution)
	}

	// DS-13 / G4-02: an unauthorized x_dataset_id is rejected, not silently empty.
	if _, err := svc.KnowledgeOpsSummary(ctx, tenantID, false, "", "", "link-biz-2", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("unauthorized dataset filter = %v, want 41316", err)
	}
	if _, err := svc.KnowledgeOpsSummary(ctx, tenantID, true, "", "", "link-does-not-exist", actorID); err == nil {
		t.Fatal("unregistered dataset filter must be rejected")
	}
	if _, err := svc.KnowledgeOpsSummary(ctx, tenantID, false, "", "", "link-biz-1", actorID); err != nil {
		t.Fatalf("authorized dataset filter = %v", err)
	}
}

func TestDataScopeContextDecisionReplayInvalidatedByPolicyVersion(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	grant := func(resource, selector, value string) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, resource, selector, value, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		st, err := svc.Store.GetDataScopeState(ctx, tenantID)
		if err != nil || st == nil {
			t.Fatal(err)
		}
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, st.PolicyVersion,
			model.DataScopeSubjectUser, actorID, resource, selector, value, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s/%s: %v", resource, value, err)
		}
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	grant(model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")

	input := ConversationContextAuthorizationInput{
		RequestID: "ds-ctx-req-1", RequestKind: model.ContextDecisionChat,
		TargetKind: "chat", AssistantID: "chat-biz-1", SessionID: "ds-ctx-session", Query: "hello",
	}
	decision, err := svc.AuthorizeConversationContext(ctx, tenantID, actorID, input)
	if decision == nil {
		t.Fatalf("expected a persisted context decision: %v", err)
	}
	detail := decisionDetailMap(decision)
	if detail["data_scope_policy_version"] == nil || detail["data_scope_policy_version"] == "" {
		t.Fatalf("context decision missing data-scope version: %+v", detail)
	}
	// The list is filtered by current assistant access before pagination.
	items, total, err := svc.ListConversationContextDecisions(ctx, tenantID, actorID,
		repository.ContextDecisionFilter{}, 1, 10)
	if err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("authorized decision list = %d/%d, %v", len(items), total, err)
	}
	// Any policy version bump invalidates the old decision on replay (DS-25).
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-2")
	if _, err := svc.AuthorizeConversationContext(ctx, tenantID, actorID, input); dsErrCode(err) != 40960 {
		t.Fatalf("replay after policy change = %v, want 40960", err)
	}
	// An explicit assistant deny hides existing decisions from a governance list.
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", model.DataScopeEffectDeny)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	st, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, st.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", model.DataScopeEffectDeny)); err != nil {
		t.Fatal(err)
	}
	items, total, err = svc.ListConversationContextDecisions(ctx, tenantID, actorID,
		repository.ContextDecisionFilter{}, 1, 10)
	if err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("denied decision list = %d/%d, %v", len(items), total, err)
	}
}

func TestDataScopeFiltersTraceRunsAndQualitySampleItems(t *testing.T) {
	svc, ds, tenantID, _, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	operator, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{
		Username: "ds-qo-operator", Password: "secret123", Role: string(model.RoleOperator),
	})
	if err != nil {
		t.Fatal(err)
	}
	grant := func(resource, selector, value string) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, operator.ID, resource, selector, value, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, operator.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		st, err := svc.Store.GetDataScopeState(ctx, tenantID)
		if err != nil || st == nil {
			t.Fatal(err)
		}
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, operator.ID, ap, st.PolicyVersion,
			model.DataScopeSubjectUser, operator.ID, resource, selector, value, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s/%s: %v", resource, value, err)
		}
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	grant(model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, operator.ID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, operator.ID, approverID, "link-biz-1", "chat-biz-1")

	now := time.Now().UTC()
	for _, trace := range []*model.TraceRun{
		{ID: "trace-ds-ok", TenantID: tenantID, TraceID: "trace-ok", SpanID: "root", RequestID: "req-ok", UserID: operator.ID, AppType: "chat", AppID: "chat-biz-1", Status: model.TraceRunCompleted, CreatedAt: now},
		{ID: "trace-ds-retrieval", TenantID: tenantID, TraceID: "trace-ds", SpanID: "root", RequestID: "req-ds", UserID: operator.ID, AppType: KnowledgeOpsAppTypeRetrievalTest, AppID: "link-biz-1", Status: model.TraceRunCompleted, CreatedAt: now},
		{ID: "trace-ds-denied", TenantID: tenantID, TraceID: "trace-denied", SpanID: "root", RequestID: "req-denied", UserID: operator.ID, AppType: "chat", AppID: "chat-biz-2", Status: model.TraceRunCompleted, CreatedAt: now},
	} {
		if err := svc.Store.UpsertTraceRun(ctx, trace); err != nil {
			t.Fatal(err)
		}
	}
	runs, total, err := svc.ListTraceRuns(ctx, operator.ID, tenantID, 1, 50, repository.TraceRunFilter{})
	if err != nil {
		t.Fatalf("list trace runs: %v", err)
	}
	if total != 2 || len(runs) != 2 {
		t.Fatalf("trace runs = %d/%d, want 2/2", len(runs), total)
	}
	for _, run := range runs {
		if run.AppID == "chat-biz-2" {
			t.Fatalf("trace run leaked denied app: %+v", run)
		}
	}
	if _, err := svc.GetTraceRun(ctx, operator.ID, tenantID, "trace-ok"); err != nil {
		t.Fatalf("allowed trace get: %v", err)
	}
	if _, err := svc.GetTraceRun(ctx, operator.ID, tenantID, "trace-denied"); err == nil {
		t.Fatal("denied trace get must fail")
	}

	seedBatch := func(batchID, period, requestID, appType, appID string) {
		t.Helper()
		if _, _, err := svc.Store.CreateQualitySampleBatchIfAbsent(ctx, &model.QualitySampleBatch{
			ID: batchID, TenantID: tenantID, PeriodStart: period, PeriodEnd: period, Quota: 10,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Store.CreateQualitySampleItemIfAbsent(ctx, &model.QualitySampleItem{
			ID: "item-" + batchID, TenantID: tenantID, BatchID: batchID, PeriodStart: period,
			RequestID: requestID, EventID: "ev-" + requestID, UserID: operator.ID,
			AppType: appType, AppID: appID, Question: "q", AnswerExcerpt: "a",
			Tier: model.QualitySampleTierRandom, ReviewStatus: model.QualitySampleStatusPending,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedBatch("qb-allowed", "2026-12-14", "req-s1", "chat", "chat-biz-1")
	seedBatch("qb-dataset", "2026-12-07", "req-s2", KnowledgeOpsAppTypeRetrievalTest, "link-biz-1")
	seedBatch("qb-denied", "2026-11-30", "req-s3", "chat", "chat-biz-2")

	batches, batchTotal, err := svc.ListQualitySampleBatches(ctx, tenantID, 1, 50, operator.ID)
	if err != nil {
		t.Fatalf("list sample batches: %v", err)
	}
	if batchTotal != 2 || len(batches) != 2 {
		t.Fatalf("sample batches = %d/%d, want 2/2", len(batches), batchTotal)
	}
	items, itemTotal, err := svc.ListQualitySampleItems(ctx, tenantID, "qb-dataset", "", 1, 50, operator.ID)
	if err != nil || itemTotal != 1 || len(items) != 1 || items[0].AppID != "link-biz-1" {
		t.Fatalf("dataset sample items = %d/%d, %v", len(items), itemTotal, err)
	}
	if _, _, err := svc.ListQualitySampleItems(ctx, tenantID, "qb-denied", "", 1, 50, operator.ID); err == nil {
		t.Fatal("denied batch items must fail closed")
	}
}

func TestDataScopeFiltersCompilationRecovery(t *testing.T) {
	svc, ds, tenantID, _, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	operator, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{
		Username: "ds-recovery-operator", Password: "secret123", Role: string(model.RoleOperator),
	})
	if err != nil {
		t.Fatal(err)
	}
	grant := func(resource, selector, value string) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, operator.ID, resource, selector, value, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, operator.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		st, err := svc.Store.GetDataScopeState(ctx, tenantID)
		if err != nil || st == nil {
			t.Fatal(err)
		}
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, operator.ID, ap, st.PolicyVersion,
			model.DataScopeSubjectUser, operator.ID, resource, selector, value, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s/%s: %v", resource, value, err)
		}
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, operator.ID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	_ = approverID
	for _, datasetID := range []string{"link-biz-1", "link-biz-2"} {
		id := "recovery-" + datasetID
		if err := svc.Store.CreateCompilationRun(ctx, &model.CompilationRun{
			ID: id, TenantID: tenantID, DatasetID: datasetID, Kind: "wiki",
			IdempotencyKey: "idem-" + id, State: model.CompilationRunUnknown,
			ManifestHash: "m-" + id, TemplateHash: "t-" + id, PipelineHash: "p-" + id,
			DocumentIDs: "[]",
		}); err != nil {
			t.Fatal(err)
		}
	}
	items, total, err := svc.ListCompilationRecovery(ctx, operator.ID, tenantID, "", 1, 50)
	if err != nil {
		t.Fatalf("list compilation recovery: %v", err)
	}
	if total != 1 || len(items) != 1 || items[0].Run.DatasetID != "link-biz-1" {
		t.Fatalf("recovery queue = %d/%d, %v", len(items), total, items)
	}
	if _, _, err := svc.ListCompilationRecovery(ctx, operator.ID, tenantID, "link-biz-2", 1, 50); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("unauthorized recovery dataset filter = %v, want 41316", err)
	}
	if _, err := svc.ProbeCompilationRecoveryRun(ctx, operator.ID, tenantID, "recovery-link-biz-2"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("unauthorized recovery probe = %v, want 41316", err)
	}
	svc.SetApprovalConfig(config.Approval{Enabled: true, DefaultExpireHours: 72, PolicyCacheTTLSec: 60})
	if _, err := svc.RequestCompilationRecoveryApproval(ctx, operator.ID, tenantID, "recovery-link-biz-2", CompilationRecoveryApprovalRequest{Action: model.ApprovalActionConfirmDownstreamAbsent, Reason: "ds test", IdempotencyKey: "ds-recovery-approval"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("unauthorized recovery approval = %v, want 41316", err)
	}
}

func TestDataScopeKnowledgeChangeEvaluationFailsClosed(t *testing.T) {
	svc, _, tenantID, actorID, _ := dsBusinessFixture(t)
	run := &model.EvaluationRun{
		ID: "run-kc-ds", TenantID: tenantID, Actor: actorID, EvaluationScope: "knowledge_change",
		ExecutionConfig: `{"binding":{"asset_type":"dataset","asset_id":"link-biz-1"}}`,
	}
	if _, err := svc.executeScopedEvaluationArm(context.Background(), run, nil, model.EvaluationArmBaseline, scopedEvaluationProtocol{}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("knowledge_change evaluation without dataset grant = %v, want 41316", err)
	}
}

func TestDataScopeRelationLiveReadFailureDegradesAndDriftRebinds(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	live := svc.RAGFlow.(*dsBusinessClient)
	live.SetChat("chat-biz-1", []string{"rag-biz-1"}, 100)

	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, time.Now().UTC().Add(time.Hour), []string{"rag-biz-1"})
	versionBefore, _ := svc.Store.GetDataScopeState(ctx, tenantID)

	// Upstream unreadable: fail closed AND persist the degraded state.
	if err := live.DeleteChat(ctx, "chat-biz-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("unreadable live relation = %v, want 41314", err)
	}
	rel, err := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if err != nil || rel == nil {
		t.Fatalf("relation after unreadable = %+v, %v", rel, err)
	}
	if rel.RelationStatus != model.DataScopeRelationUnverifiable || rel.RelationVerifiedAt != nil || rel.UpstreamRevision != "" {
		t.Fatalf("relation was not degraded: %+v", rel)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	if state.PolicyVersion <= versionBefore.PolicyVersion {
		t.Fatalf("degrading a verified relation did not bump policy version: %d -> %d", versionBefore.PolicyVersion, state.PolicyVersion)
	}
	policyInput := map[string]string{}
	if _, err := svc.authorizationProjectionBoundary(ctx, tenantID, actorID, "chat-biz-1", nil, state, nil, time.Now().UTC(), policyInput); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("projection with unverifiable relation = %v, want 41314", err)
	}

	// Restoring live upstream re-verifies; the hash drift to rag-biz-2 is
	// detected against live RAGFlow and bumps the generation again.
	live.SetChat("chat-biz-1", []string{"rag-biz-1"}, 100)
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("re-verified relation without grants = %v, want 41316", err)
	}
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationStatus != model.DataScopeRelationVerified || rel.RelationVerifiedAt == nil || rel.UpstreamRevision != "100" {
		t.Fatalf("relation was not re-verified: %+v", rel)
	}
	beforeDrift, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	live.SetChat("chat-biz-1", []string{"rag-biz-2"}, 101)
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("drifted relation without grants = %v, want 41316", err)
	}
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	if rel == nil || rel.RelationHash != DataScopeRelationHash([]string{"rag-biz-2"}) || rel.UpstreamRevision != "101" || state.PolicyVersion <= beforeDrift.PolicyVersion {
		t.Fatalf("drift was not bound/bumped: rel=%+v state=%+v", rel, state)
	}

	// An upstream revision change with the same dataset hash refreshes the
	// verification timestamp without churning the policy generation.
	versionSameHash := state.PolicyVersion
	live.SetChat("chat-biz-1", []string{"rag-biz-2"}, 102)
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("revision-only change without grants = %v, want 41316", err)
	}
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	if rel == nil || rel.UpstreamRevision != "102" || state.PolicyVersion != versionSameHash {
		t.Fatalf("revision-only refresh = rel %+v state %+v, want revision 102 and version %d", rel, state, versionSameHash)
	}
}

func TestParseAgentCanvasDatasetRefs(t *testing.T) {
	dsl := func(retrievalParams map[string]interface{}, downstream []interface{}) map[string]interface{} {
		return map[string]interface{}{
			"components": map[string]interface{}{
				"begin": map[string]interface{}{"obj": map[string]interface{}{"component_name": "Begin", "params": map[string]interface{}{}}},
				"retr": map[string]interface{}{
					"obj": map[string]interface{}{
						"component_name": "Knowledge", "params": retrievalParams,
						"upstream": []interface{}{"begin"}, "downstream": downstream,
					},
				},
				"answer": map[string]interface{}{"obj": map[string]interface{}{"component_name": "Answer", "params": map[string]interface{}{}, "upstream": []interface{}{"retr"}}},
			},
			"graph": map[string]interface{}{
				"nodes": []interface{}{
					map[string]interface{}{"id": "begin"}, map[string]interface{}{"id": "retr"}, map[string]interface{}{"id": "answer"},
				},
				"edges": []interface{}{
					map[string]interface{}{"source": "begin", "target": "retr"},
					map[string]interface{}{"source": "retr", "target": "answer"},
				},
			},
		}
	}
	refs, err := parseAgentCanvasDatasetRefs(dsl(map[string]interface{}{"kb_ids": []interface{}{"rag-b", "rag-a", "rag-a"}}, []interface{}{"answer"}))
	if err != nil || len(refs) != 2 || refs[0] != "rag-a" || refs[1] != "rag-b" {
		t.Fatalf("kb_ids relation = %v, %v", refs, err)
	}
	refs, err = parseAgentCanvasDatasetRefs(dsl(map[string]interface{}{"kb_ids": []interface{}{}, "dataset_ids": []interface{}{"rag-fallback"}}, []interface{}{"answer"}))
	if err != nil || len(refs) != 1 || refs[0] != "rag-fallback" {
		t.Fatalf("dataset_ids fallback = %v, %v", refs, err)
	}
	// The live engine canvas stores retrieval_from="dataset" for a knowledge
	// base retrieval node; it must not be skipped as if it were memory/QA.
	refs, err = parseAgentCanvasDatasetRefs(dsl(map[string]interface{}{"retrieval_from": "dataset", "kb_ids": []interface{}{"rag-live"}}, []interface{}{"answer"}))
	if err != nil || len(refs) != 1 || refs[0] != "rag-live" {
		t.Fatalf("retrieval_from=dataset relation = %v, %v", refs, err)
	}
	refs, err = parseAgentCanvasDatasetRefs(dsl(map[string]interface{}{"retrieval_from": "memory", "kb_ids": []interface{}{"rag-not-a-kb"}}, []interface{}{"answer"}))
	if err != nil || len(refs) != 0 {
		t.Fatalf("retrieval_from=memory must not be treated as dataset = %v, %v", refs, err)
	}
	if _, err := parseAgentCanvasDatasetRefs(dsl(map[string]interface{}{"kb_ids": []interface{}{"rag-a"}}, []interface{}{"ghost"})); err == nil {
		t.Fatal("dataset node referencing a missing node must fail closed")
	}
	if _, err := parseAgentCanvasDatasetRefs(map[string]interface{}{}); err == nil {
		t.Fatal("empty canvas must fail closed")
	}
	if _, err := parseAgentCanvasDatasetRefs(map[string]interface{}{"components": "not-an-object"}); err == nil {
		t.Fatal("unparseable components must fail closed")
	}
	if _, err := parseAgentCanvasDatasetRefs(dsl(map[string]interface{}{"kb_ids": []interface{}{float64(1)}}, []interface{}{"answer"})); err == nil {
		t.Fatal("non-string dataset id must fail closed")
	}
}

func TestDataScopeRelationReconcilePeriodic(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	live := svc.RAGFlow.(*dsBusinessClient)
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, time.Now().UTC().Add(time.Hour), []string{"rag-biz-1"})

	// A second shadow whose upstream is unreadable has a previously verified
	// relation that the reconciler must degrade.
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-biz-2", TenantID: tenantID, Name: "unreadable chat", DatasetIDs: "link-biz-1", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-2", state.PolicyVersion, time.Now().UTC().Add(time.Hour), []string{"rag-biz-1"})
	// An orphan stored relation whose assistant shadow no longer exists must
	// also be degraded rather than trusted.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "ghost-chat", state.PolicyVersion, time.Now().UTC().Add(time.Hour), []string{"rag-biz-1"})

	svc.SetDataScopePolicy(config.DataScope{RelationReconcileEnabled: true, RelationReconcileIntervalSec: 3600, RelationMaxVerifySec: 3600})
	summary, err := svc.ReconcileDataScopeRelations(ctx)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !summary.Enabled || summary.Tenants != 2 || summary.Skipped != 1 || summary.Assistants != 3 || summary.Verified != 1 || summary.Unverifiable != 2 {
		t.Fatalf("reconcile summary = %+v, want tenants=2 skipped=1 assistants=3 verified=1 unverifiable=2", summary)
	}
	rel, _ := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationStatus != model.DataScopeRelationVerified || rel.UpstreamRevision != "100" {
		t.Fatalf("verified relation after reconcile = %+v", rel)
	}
	for _, assistantID := range []string{"chat-biz-2", "ghost-chat"} {
		rel, _ := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, assistantID)
		if rel == nil || rel.RelationStatus != model.DataScopeRelationUnverifiable || rel.RelationVerifiedAt != nil || rel.UpstreamRevision != "" {
			t.Fatalf("relation %s was not degraded: %+v", assistantID, rel)
		}
	}
	_ = live
	// A later live upstream change is picked up by the next pass and bumps the
	// tenant generation without needing a user request.
	before, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	live.SetChat("chat-biz-1", []string{"rag-biz-1", "rag-biz-2"}, 103)
	if _, err := svc.ReconcileDataScopeRelations(ctx); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	after, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	rel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if rel == nil || rel.RelationHash != DataScopeRelationHash([]string{"rag-biz-1", "rag-biz-2"}) || after.PolicyVersion <= before.PolicyVersion {
		t.Fatalf("periodic drift not applied: rel=%+v state=%+v", rel, after)
	}
}

func TestDataScopeRelationReconcileScheduleAndConfig(t *testing.T) {
	svc := newUninitializedSvc(t)
	ctx := context.Background()
	if _, err := svc.CreateTenant(ctx, "tenant-reconcile"); err != nil {
		t.Fatal(err)
	}

	svc.SetDataScopePolicy(config.DataScope{RelationReconcileEnabled: false})
	if queued, err := svc.ScheduleDataScopeRelation(ctx, ""); err != nil || queued {
		t.Fatalf("disabled schedule = queued %v err %v, want false nil", queued, err)
	}
	summary, err := svc.ReconcileDataScopeRelations(ctx)
	if err != nil || summary == nil || summary.Enabled || summary.Assistants != 0 {
		t.Fatalf("disabled reconcile = %+v, %v", summary, err)
	}

	svc.SetupWorker(DefaultWorkerConfig())
	svc.SetupDataScopeRelation(config.DataScope{RelationReconcileEnabled: true, RelationReconcileIntervalSec: 1, RelationMaxVerifySec: 3600})
	queued, err := svc.ScheduleDataScopeRelation(ctx, "")
	if err != nil || !queued {
		t.Fatalf("first schedule = queued %v err %v, want true nil", queued, err)
	}
	queuedAgain, err := svc.ScheduleDataScopeRelation(ctx, "")
	if err != nil || queuedAgain {
		t.Fatalf("duplicate schedule = queued %v err %v, want false nil", queued, err)
	}
	active, err := svc.Store.CountActiveJobsExcept(ctx, model.JobKindDataScopeRelationReconcile, SystemTenantID, "")
	if err != nil || active != 1 {
		t.Fatalf("active reconcile jobs = %d, %v; want 1", active, err)
	}
	if got := svc.dataScopeRelationMaxVerify(); got != time.Hour {
		t.Fatalf("relation max verify = %v, want 1h", got)
	}
	if got := svc.dataScopeRelationReconcileInterval(); got != time.Second {
		t.Fatalf("relation reconcile interval = %v, want 1s", got)
	}

	svc.SetDataScopePolicy(config.DataScope{RelationReconcileEnabled: false})
	summary, err = svc.ReconcileDataScopeRelations(ctx)
	if err != nil || summary == nil || summary.Enabled {
		t.Fatalf("re-disabled reconcile = %+v, %v", summary, err)
	}
}

func TestDataScopeBusinessRelationUsesLiveSearchAndAgentCanvas(t *testing.T) {
	svc, _, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	live := svc.RAGFlow.(*dsBusinessClient)
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-agent-1", TenantID: tenantID, RAGFlowDatasetID: "rag-agent-1", Name: "agent-kb",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertSearchAppShadow(ctx, &model.SearchAppShadow{
		ID: "search-biz-1", TenantID: tenantID, Name: "biz search", DatasetIDs: "link-stale", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertAgentShadow(ctx, &model.AgentShadow{
		ID: "agent-biz-1", TenantID: tenantID, Title: "biz agent", Status: "active", OwnerID: actorID,
	}); err != nil {
		t.Fatal(err)
	}

	// Search app relation comes from live SearchConfig.kb_ids, never the shadow.
	live.SetSearchApp("search-biz-1", []string{"rag-biz-1"}, 200)
	if err := svc.bindBusinessTargetRelation(ctx, tenantID, actorID, "search", "search-biz-1"); err != nil {
		t.Fatalf("bind search relation: %v", err)
	}
	searchRel, _ := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "search-biz-1")
	if searchRel == nil || searchRel.RelationStatus != model.DataScopeRelationVerified ||
		searchRel.RelationHash != DataScopeRelationHash([]string{"rag-biz-1"}) || searchRel.UpstreamRevision != "200" {
		t.Fatalf("search relation = %+v", searchRel)
	}

	// Agent relation is parsed from the current canvas retrieval nodes.
	canvas := func(kbIDs []interface{}, downstream []interface{}) map[string]interface{} {
		return map[string]interface{}{
			"components": map[string]interface{}{
				"begin": map[string]interface{}{"obj": map[string]interface{}{"component_name": "Begin", "params": map[string]interface{}{}}},
				"retr": map[string]interface{}{"obj": map[string]interface{}{
					"component_name": "Knowledge", "params": map[string]interface{}{"kb_ids": kbIDs},
					"upstream": []interface{}{"begin"}, "downstream": downstream,
				}},
				"answer": map[string]interface{}{"obj": map[string]interface{}{"component_name": "Answer", "params": map[string]interface{}{}, "upstream": []interface{}{"retr"}}},
			},
			"graph": map[string]interface{}{
				"nodes": []interface{}{map[string]interface{}{"id": "begin"}, map[string]interface{}{"id": "retr"}, map[string]interface{}{"id": "answer"}},
			},
		}
	}
	live.SetAgent("agent-biz-1", canvas([]interface{}{"rag-agent-1"}, []interface{}{"answer"}), 300)
	if err := svc.bindBusinessTargetRelation(ctx, tenantID, actorID, "agent", "agent-biz-1"); err != nil {
		t.Fatalf("bind agent relation: %v", err)
	}
	agentRel, _ := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "agent-biz-1")
	if agentRel == nil || agentRel.RelationStatus != model.DataScopeRelationVerified ||
		agentRel.RelationHash != DataScopeRelationHash([]string{"rag-agent-1"}) || agentRel.UpstreamRevision != "300" {
		t.Fatalf("agent relation = %+v", agentRel)
	}

	// An unparsable live canvas degrades the stored relation and fails closed.
	live.SetAgent("agent-biz-1", map[string]interface{}{"components": "broken"}, 301)
	if err := svc.bindBusinessTargetRelation(ctx, tenantID, actorID, "agent", "agent-biz-1"); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("bind broken canvas = %v, want 41314", err)
	}
	agentRel, _ = svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "agent-biz-1")
	if agentRel == nil || agentRel.RelationStatus != model.DataScopeRelationUnverifiable || agentRel.RelationVerifiedAt != nil {
		t.Fatalf("agent relation after broken canvas = %+v", agentRel)
	}
}

func TestDataScopeLogicalDocumentReadsFailClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-hidden", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-hidden", Name: "hidden-kb",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	visible := &model.LogicalDocument{
		ID: id.New(), TenantID: tenantID, DatasetID: "link-biz-1", Name: "Visible Policy",
		CreatedBy: approverID, CreatedAt: now, UpdatedAt: now,
	}
	hidden := &model.LogicalDocument{
		ID: id.New(), TenantID: tenantID, DatasetID: "link-biz-hidden", Name: "Hidden Policy",
		CreatedBy: approverID, CreatedAt: now.Add(time.Minute), UpdatedAt: now.Add(time.Minute),
	}
	for _, doc := range []*model.LogicalDocument{visible, hidden} {
		if err := svc.Store.CreateLogicalDocument(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	governance := func(datasetID, documentID string, updatedAt time.Time) *model.DocumentGovernance {
		return &model.DocumentGovernance{
			ID: id.New(), TenantID: tenantID, DatasetID: datasetID, DocumentID: documentID,
			Level: model.GovernanceLevelInternal, Authority: 50, Status: model.GovernanceStatusPublished,
			Source: "manual", ApprovalState: model.GovernanceApprovalNone,
			CreatedBy: approverID, CreatedAt: updatedAt, UpdatedAt: updatedAt,
		}
	}
	if err := svc.Store.UpsertDocumentGovernance(ctx, governance("link-biz-1", "doc-biz-visible", now)); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertDocumentGovernance(ctx, governance("link-biz-hidden", "doc-biz-hidden", now.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}

	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}

	items, total, err := svc.ListLogicalDocuments(ctx, tenantID, actorID, repository.DocumentVersionFilter{}, 1, 20)
	if err != nil || total != 1 || len(items) != 1 || items[0].ID != visible.ID {
		t.Fatalf("list logical documents = %+v total=%d err=%v", items, total, err)
	}
	items, total, err = svc.ListLogicalDocuments(ctx, tenantID, actorID, repository.DocumentVersionFilter{DatasetID: "link-biz-hidden"}, 1, 20)
	if err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("hidden dataset filter = %+v total=%d err=%v", items, total, err)
	}
	if _, err := svc.GetLogicalDocument(ctx, tenantID, visible.ID, actorID); err != nil {
		t.Fatalf("visible logical document = %v", err)
	}
	if _, err := svc.GetLogicalDocument(ctx, tenantID, hidden.ID, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden logical document = %v, want 41316", err)
	}
	if _, _, err := svc.ListDocumentVersions(ctx, tenantID, hidden.ID, 1, 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden versions = %v, want 41316", err)
	}
	if _, _, err := svc.ListVersionPublishAttempts(ctx, tenantID, hidden.ID, 1, 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden publish attempts = %v, want 41316", err)
	}
	if _, err := svc.GetDocumentStatus(ctx, tenantID, hidden.ID, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden document status = %v, want 41316", err)
	}
	if _, err := svc.InspectLogicalDocumentCitationImpact(ctx, tenantID, hidden.ID, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden citation impact = %v, want 41316", err)
	}
	if _, err := svc.InspectDocumentVersionDiff(ctx, tenantID, hidden.ID, "from-v", "to-v", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden version diff = %v, want 41316", err)
	}

	if _, err := svc.GetDocumentGovernance(ctx, tenantID, "link-biz-hidden", "doc-biz-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden governance get = %v, want 41316", err)
	}
	if rec, err := svc.GetDocumentGovernance(ctx, tenantID, "link-biz-1", "doc-biz-visible", actorID); err != nil || rec == nil {
		t.Fatalf("visible governance get = %+v, %v", rec, err)
	}
	govRows, govTotal, err := svc.ListDocumentGovernance(ctx, tenantID, repository.DocumentGovernanceFilter{}, 1, 20, actorID)
	if err != nil || govTotal != 1 || len(govRows) != 1 || govRows[0].DatasetID != "link-biz-1" {
		t.Fatalf("list governance = %+v total=%d err=%v", govRows, govTotal, err)
	}
	govRows, govTotal, err = svc.ListDocumentGovernance(ctx, tenantID, repository.DocumentGovernanceFilter{DatasetID: "link-biz-hidden"}, 1, 20, actorID)
	if err != nil || govTotal != 0 || len(govRows) != 0 {
		t.Fatalf("hidden governance filter = %+v total=%d err=%v", govRows, govTotal, err)
	}
	// Internal callers without an actor keep the tenant-level read path.
	if _, err := svc.GetDocumentGovernance(ctx, tenantID, "link-biz-hidden", "doc-biz-hidden"); err != nil {
		t.Fatalf("internal governance get = %v", err)
	}
	if _, _, err := svc.ListWeeklyQualityReports(ctx, tenantID, 1, 20, actorID); err == nil {
		t.Fatalf("weekly report with business actor succeeded, want governance refusal")
	}
}

func TestDataScopePreviewAndPreModelMemoryFailClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	grant := func(resource, selector, resourceID string, version int64) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, resource, selector, resourceID, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, version,
			model.DataScopeSubjectUser, actorID, resource, selector, resourceID, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s/%s: %v", resource, resourceID, err)
		}
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	grant(model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	policy, memory := activateSelfMemoryPolicy(t, svc, tenantID, actorID, "chat-biz-1")

	previewInput := ConversationContextPreviewInput{
		RequestKind: model.ContextDecisionChat, AssistantID: "chat-biz-1",
		SessionID: "s1", RequestID: "ds-preview-1",
	}
	preview, err := svc.PreviewConversationContext(ctx, tenantID, actorID, previewInput)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.Decision.Decision != "memory_denied" || preview.MemoryEligible || preview.Reason != "memory_source_unverifiable" {
		t.Fatalf("preview under active data scope = %+v", preview)
	}
	detail := decisionDetailMap(preview.Decision)
	if detail["data_scope_policy_version"] == "" || detail["data_scope_policy_version"] == "inactive" ||
		detail["data_scope_policy_schema_version"] == "" || detail["data_scope_decision_summary"] == "" {
		t.Fatalf("preview decision detail missing data-scope summary: %+v", detail)
	}
	if detail["policy_id"] != nil {
		t.Fatalf("preview decision must not bind policy id in detail: %+v", detail)
	}
	replay, err := svc.PreviewConversationContext(ctx, tenantID, actorID, previewInput)
	if err != nil {
		t.Fatalf("preview replay: %v", err)
	}
	if replay.Decision.ID != preview.Decision.ID || replay.Reason != "memory_source_unverifiable" || replay.MemoryEligible {
		t.Fatalf("preview replay = %+v", replay)
	}

	// Any policy-version change invalidates the replay instead of reusing the
	// decision produced under the previous DataScope policy.
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-2", state.PolicyVersion)
	if _, err := svc.PreviewConversationContext(ctx, tenantID, actorID, previewInput); dsErrCode(err) != 40960 {
		t.Fatalf("preview after policy version change = %v, want 40960", err)
	}

	authDecision, err := svc.AuthorizeConversationContext(ctx, tenantID, actorID, ConversationContextAuthorizationInput{
		RequestID: "ds-auth-1", RequestKind: model.ContextDecisionChat, TargetKind: "chat",
		AssistantID: "chat-biz-1", SessionID: "s1", Query: "hello deployment", MemoryID: memory.ID,
	})
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if authDecision.Decision != "memory_denied" {
		t.Fatalf("pre-model decision under active data scope = %+v", authDecision)
	}
	authDetail := decisionDetailMap(authDecision)
	if authDetail["reason"] != "memory_source_unverifiable" ||
		authDetail["data_scope_policy_version"] == "" ||
		authDetail["data_scope_policy_version"] == "inactive" ||
		authDetail["data_scope_decision_summary"] == "" {
		t.Fatalf("pre-model decision detail = %+v", authDetail)
	}

	// Defense in depth: an older persisted memory_allowed decision must not be
	// used to collect memory after DataScope became active.
	forged := &model.ContextDecision{
		ID: "legacy-memory-allowed", TenantID: tenantID, AssistantID: "chat-biz-1",
		UserID: actorID, SessionID: "s1", Decision: "memory_allowed",
		MemoryPolicyID: policy.ID, Detail: `{"reason":"active_policy"}`,
	}
	if _, err := svc.CollectPreModelMemoryContext(ctx, tenantID, actorID, "hello", forged); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("collect memory under active data scope = %v, want 41314", err)
	}
}

func TestDataScopeQualityLayersAndGatesFailClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-hidden", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-hidden", Name: "hidden-kb",
	}); err != nil {
		t.Fatal(err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	grant := func(resource, selector, resourceID string, version int64) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, resource, selector, resourceID, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, version,
			model.DataScopeSubjectUser, actorID, resource, selector, resourceID, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s/%s: %v", resource, resourceID, err)
		}
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	grant(model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})

	now := time.Now().UTC()
	for _, item := range []struct{ id, datasetID string }{
		{"task-biz-visible", "link-biz-1"}, {"task-biz-hidden", "link-biz-hidden"},
	} {
		if err := svc.Store.CreateTask(ctx, &model.Task{
			ID: item.id, TenantID: tenantID, DatasetID: item.datasetID, TaskType: model.TaskTypeParse,
			Status: model.TaskStatusDone, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func(runID, assistantID, snapshotID string) {
		run := &model.AnswerRun{
			ID: runID, TenantID: tenantID, SessionID: "session-" + runID, AssistantID: assistantID,
			QuestionRef: "q-" + runID, RequestID: "request-" + runID, LifecycleState: "COMPLETED",
			AnswerStatus: "ANSWERED", CompletionReason: model.CompletionReasonNormal, CreatedAt: now, CompletedAt: &now,
		}
		if err := svc.Store.CreateAnswerRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		if err := svc.Store.CreateAnswerSnapshot(ctx, &model.AnswerSnapshot{
			ID: snapshotID, TenantID: tenantID, AnswerRunID: run.ID, AnswerSchemaVersion: "1",
			LifecycleState: "COMPLETED", AnswerStatus: "ANSWERED", CompletionReason: model.CompletionReasonNormal,
			Content: "answer", CitationsJSON: "[]", ArtifactsJSON: "[]", ExecutionJSON: "{}",
			LimitationsJSON: "[]", ActionsJSON: "[]", CanonicalHash: "hash-" + snapshotID, HashAlgorithm: "sha256",
			KnowledgeVersion: "kv-1", AssistantReleaseID: "ar-1", RetrievalConfigVersion: "rc-1",
			BindingStatus: model.BindingStatusBound, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot("run-biz-visible", "chat-biz-1", "snap-biz-visible")
	snapshot("run-biz-hidden", "chat-biz-hidden", "snap-biz-hidden")

	createEvalSet := func(setID, name, datasetIDs string, confirmed bool) {
		set := &model.EvalSet{
			ID: setID, TenantID: tenantID, Name: name, Source: "manual", DatasetIDs: datasetIDs,
			Version: 1, ItemCount: 1, Status: "active", CreatedBy: approverID, CreatedAt: now, UpdatedAt: now,
		}
		item := model.EvalCase{
			ID: "case-" + setID, TenantID: tenantID, EvalSetID: setID, Question: "question " + setID,
			Source: "manual", Status: "active", BindingStatus: model.BindingStatusBound,
			CreatedBy: approverID, CreatedAt: now, UpdatedAt: now,
		}
		if confirmed {
			item.ConfirmedBy = approverID
			item.ConfirmedAt = &now
		}
		if err := svc.Store.CreateEvalSetWithCases(ctx, set, []model.EvalCase{item}); err != nil {
			t.Fatal(err)
		}
	}
	createEvalSet("eval-biz-visible", "visible", "link-biz-1", true)
	createEvalSet("eval-biz-hidden", "hidden", "link-biz-hidden", false)

	view, err := svc.GetQualityLayers(ctx, tenantID, actorID)
	if err != nil {
		t.Fatalf("quality layers: %v", err)
	}
	metric := func(card QualityLayerCard, key string) QualityLayerMetric {
		for _, item := range card.Metrics {
			if item.Key == key {
				return item
			}
		}
		t.Fatalf("metric %s missing in card %s", key, card.Key)
		return QualityLayerMetric{}
	}
	l1, l3 := view.Layers[0], view.Layers[2]
	if got := metric(l1, "governance_completeness").Denominator; got != 1 {
		t.Fatalf("L1 governance denominator = %d, want 1 (hidden dataset excluded)", got)
	}
	if got := metric(l1, "parse_done"); got.Numerator != 1 || got.Denominator != 1 {
		t.Fatalf("L1 parse_done = %+v, want 1/1 (hidden parse task excluded)", got)
	}
	if view.BindingCoverage.Bound != 1 || view.BindingCoverage.Total != 1 {
		t.Fatalf("binding coverage = %+v, want only visible snapshot counted", view.BindingCoverage)
	}
	if got := metric(l3, "eval_case_confirmed_rate"); got.Numerator != 1 || got.Denominator != 1 {
		t.Fatalf("L3 eval_case_confirmed_rate = %+v, want 1/1 (hidden eval set excluded)", got)
	}

	if _, err := svc.EvaluateQualityGates(ctx, tenantID, "link-biz-hidden", nil, "", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden dataset quality gates = %v, want 41316", err)
	}
	if _, err := svc.EvaluateQualityGates(ctx, tenantID, "link-biz-1", nil, "", actorID); err != nil {
		t.Fatalf("visible dataset quality gates = %v", err)
	}

	// Internal and governance callers keep the tenant-wide aggregates.
	health, err := svc.KnowledgeHealth(ctx, tenantID)
	if err != nil || health.DatasetCount != 2 || health.ParseHealth.TaskCount != 2 {
		t.Fatalf("internal health = %+v, %v", health, err)
	}
	allView, err := svc.GetQualityLayers(ctx, tenantID)
	if err != nil {
		t.Fatalf("internal quality layers: %v", err)
	}
	if allView.BindingCoverage.Total != 2 {
		t.Fatalf("internal binding coverage = %+v, want 2", allView.BindingCoverage)
	}
	if got := metric(allView.Layers[2], "eval_case_confirmed_rate").Denominator; got != 2 {
		t.Fatalf("internal eval denominator = %d, want 2", got)
	}
	if _, err := svc.KnowledgeHealth(ctx, tenantID, approverID); err != nil {
		t.Fatalf("governance health = %v", err)
	}
}

func TestDataScopeProjectionReadsFailClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-hidden", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-hidden", Name: "hidden-kb",
	}); err != nil {
		t.Fatal(err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatalf("grant visible dataset: %v", err)
	}

	now := time.Now().UTC()
	for _, datasetID := range []string{"link-biz-1", "link-biz-hidden"} {
		if _, err := svc.Store.AppendChangeEvent(ctx, repository.AppendChangeEventRequest{
			TenantID: tenantID, DatasetID: datasetID, BindingID: "bind-" + datasetID,
			SourceKey: "src/" + datasetID, SourceKeyHash: "hash-" + datasetID,
			Op: model.ChangeOpUpsert, ScanID: "scan-projection", IdempotencyKey: "idem-" + datasetID,
			ObservedAt: now, Now: now,
		}); err != nil {
			t.Fatalf("append change event %s: %v", datasetID, err)
		}
	}

	if _, err := svc.GetDatasetFreshness(ctx, tenantID, "link-biz-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden dataset freshness = %v, want 41316", err)
	}
	if _, _, err := svc.ListDatasetFreshnessSources(ctx, tenantID, "link-biz-hidden", FreshnessSourceFilter{}, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden freshness sources = %v, want 41316", err)
	}
	if _, err := svc.GetDatasetFreshnessPolicy(ctx, tenantID, "link-biz-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden freshness policy = %v, want 41316", err)
	}
	if _, _, err := svc.ListDocumentParseAttempts(ctx, tenantID, "link-biz-hidden", "doc-1", 1, 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden parse attempts = %v, want 41316", err)
	}
	if _, err := svc.GetLatestDocumentParseQualityReport(ctx, tenantID, "link-biz-hidden", "doc-1", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden latest parse report = %v, want 41316", err)
	}
	if _, _, err := svc.ListDocumentParseQualityReports(ctx, tenantID, "link-biz-hidden", "doc-1", 1, 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden parse reports = %v, want 41316", err)
	}
	if _, _, err := svc.ListDatasetLatestParseQualityReports(ctx, tenantID, "link-biz-hidden", 1, 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden dataset parse reports = %v, want 41316", err)
	}
	if _, err := svc.ListPublishQueue(ctx, tenantID, "link-biz-hidden", PublishQueueQuery{}, 1, 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden publish queue = %v, want 41316", err)
	}
	if _, err := svc.ListDatasetPublishAttempts(ctx, tenantID, "link-biz-hidden", PublishAttemptFilter{}, 1, 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden publish attempts = %v, want 41316", err)
	}
	if _, _, err := svc.ListSourceIdentities(ctx, tenantID, "link-biz-hidden", repository.SourceIdentityFilter{}, 1, 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden source identities = %v, want 41316", err)
	}
	if _, err := svc.ResolveSourceIdentity(ctx, tenantID, "link-biz-hidden", "src/key", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden source identity lookup = %v, want 41316", err)
	}
	if _, err := svc.ListSourceACLProjections(ctx, tenantID, "link-biz-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden ACL projections = %v, want 41316", err)
	}
	if _, err := svc.ListDatasetChangeEvents(ctx, tenantID, "link-biz-hidden", "open", 20, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden dataset change events = %v, want 41316", err)
	}
	if _, _, err := svc.ListCompilationRuns(ctx, tenantID, actorID, "link-biz-hidden", repository.CompilationRunFilter{}, 1, 20); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden compilation runs = %v, want 41316", err)
	}
	if _, _, err := svc.ListArtifactProjections(ctx, tenantID, actorID, "link-biz-hidden", "", 1, 20); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden artifact projections = %v, want 41316", err)
	}

	if _, err := svc.GetDatasetFreshness(ctx, tenantID, "link-biz-1", actorID); err != nil {
		t.Fatalf("visible dataset freshness = %v", err)
	}
	if _, _, err := svc.ListDatasetFreshnessSources(ctx, tenantID, "link-biz-1", FreshnessSourceFilter{}, actorID); err != nil {
		t.Fatalf("visible freshness sources = %v", err)
	}
	if _, err := svc.GetDatasetFreshnessPolicy(ctx, tenantID, "link-biz-1", actorID); err != nil {
		t.Fatalf("visible freshness policy = %v", err)
	}

	overview, err := svc.GetKnowledgeFreshnessOverview(ctx, tenantID, actorID)
	if err != nil {
		t.Fatalf("scoped freshness overview: %v", err)
	}
	if len(overview.Datasets) != 1 || overview.Datasets[0].DatasetID != "link-biz-1" {
		t.Fatalf("scoped freshness overview datasets = %+v, want only link-biz-1", overview.Datasets)
	}
	allOverview, err := svc.GetKnowledgeFreshnessOverview(ctx, tenantID)
	if err != nil || len(allOverview.Datasets) != 2 {
		t.Fatalf("internal freshness overview = %+v, %v", allOverview, err)
	}

	feed, err := svc.GetTenantChangeEventFeed(ctx, tenantID, "open", 20, actorID)
	if err != nil {
		t.Fatalf("scoped change event feed: %v", err)
	}
	if len(feed.Datasets) != 1 || feed.Datasets[0].DatasetID != "link-biz-1" {
		t.Fatalf("scoped feed datasets = %+v, want only link-biz-1", feed.Datasets)
	}
	if len(feed.Items) != 1 || feed.Items[0].DatasetID != "link-biz-1" {
		t.Fatalf("scoped feed items = %+v, want only link-biz-1", feed.Items)
	}
	if feed.Totals.Pending != 1 {
		t.Fatalf("scoped feed totals = %+v, want pending=1", feed.Totals)
	}
	allFeed, err := svc.GetTenantChangeEventFeed(ctx, tenantID, "open", 20)
	if err != nil || len(allFeed.Items) != 2 || len(allFeed.Datasets) != 2 {
		t.Fatalf("internal change event feed = %+v, %v", allFeed, err)
	}

	orphans, err := svc.GetTenantChangeEventOrphans(ctx, tenantID, "", 20, actorID)
	if err != nil {
		t.Fatalf("scoped orphan listing: %v", err)
	}
	if orphans.Checked.ScannedOpen != 1 {
		t.Fatalf("scoped orphan scanned_open = %d, want 1", orphans.Checked.ScannedOpen)
	}
	allOrphans, err := svc.GetTenantChangeEventOrphans(ctx, tenantID, "", 20)
	if err != nil || allOrphans.Checked.ScannedOpen != 2 {
		t.Fatalf("internal orphan listing = %+v, %v", allOrphans, err)
	}

	// Actorless internal calls keep the tenant-level contract.
	if _, err := svc.GetDatasetFreshness(ctx, tenantID, "link-biz-hidden"); err != nil {
		t.Fatalf("internal dataset freshness = %v", err)
	}
	if _, err := svc.GetDatasetFreshnessPolicy(ctx, tenantID, "link-biz-hidden"); err != nil {
		t.Fatalf("internal freshness policy = %v", err)
	}
	if _, err := svc.ListSourceACLProjections(ctx, tenantID, "link-biz-hidden"); err != nil {
		t.Fatalf("internal ACL projections = %v", err)
	}
	if _, err := svc.ListDatasetChangeEvents(ctx, tenantID, "link-biz-hidden", "open", 20); err != nil {
		t.Fatalf("internal dataset change events = %v", err)
	}

	// A business user with no dataset grant sees no datasets and no rows.
	none, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-biz-none", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	emptyFeed, err := svc.GetTenantChangeEventFeed(ctx, tenantID, "open", 20, none.ID)
	if err != nil || len(emptyFeed.Datasets) != 0 || len(emptyFeed.Items) != 0 || emptyFeed.Totals.Pending != 0 {
		t.Fatalf("ungranted feed = %+v, %v", emptyFeed, err)
	}
	emptyOverview, err := svc.GetKnowledgeFreshnessOverview(ctx, tenantID, none.ID)
	if err != nil || len(emptyOverview.Datasets) != 0 {
		t.Fatalf("ungranted freshness overview = %+v, %v", emptyOverview, err)
	}
	emptyOrphans, err := svc.GetTenantChangeEventOrphans(ctx, tenantID, "", 20, none.ID)
	if err != nil || emptyOrphans.Checked.ScannedOpen != 0 {
		t.Fatalf("ungranted orphan listing = %+v, %v", emptyOrphans, err)
	}
	_ = approverID
}

func TestDataScopeEvalSetAndJudgeReadsFailClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-hidden", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-hidden", Name: "hidden-kb",
	}); err != nil {
		t.Fatal(err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	grant := func(resource, selector, resourceID string, version int64) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, resource, selector, resourceID, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, version,
			model.DataScopeSubjectUser, actorID, resource, selector, resourceID, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s/%s: %v", resource, resourceID, err)
		}
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	grant(model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")

	now := time.Now().UTC()
	createSet := func(id, name, datasetIDs, appType, appID string, updated time.Time) {
		item := model.EvalCase{
			ID: "case-" + id, TenantID: tenantID, EvalSetID: id, Question: "question " + id,
			Source: "manual", Status: "active", BindingStatus: model.BindingStatusBound,
			CreatedBy: approverID, CreatedAt: updated, UpdatedAt: updated,
		}
		if err := svc.Store.CreateEvalSetWithCases(ctx, &model.EvalSet{
			ID: id, TenantID: tenantID, Name: name, Source: "manual", AppType: appType, AppID: appID,
			DatasetIDs: datasetIDs, Version: 1, ItemCount: 1, Status: "active",
			CreatedBy: approverID, CreatedAt: updated, UpdatedAt: updated,
		}, []model.EvalCase{item}); err != nil {
			t.Fatalf("create eval set %s: %v", id, err)
		}
	}
	createSet("eval-biz-visible", "visible", "link-biz-1", "", "", now.Add(1*time.Minute))
	createSet("eval-biz-app", "app-bound", "", "chat", "chat-biz-1", now)
	createSet("eval-biz-orphan", "orphan", "", "", "", now.Add(2*time.Minute))
	createSet("eval-biz-hidden", "hidden", "link-biz-hidden", "", "", now.Add(3*time.Minute))

	// List is filtered before count and pagination: hidden sets updated newest
	// must not consume a visible slot.
	sets, total, err := svc.ListEvalSets(ctx, tenantID, false, 1, 1, repository.GovernanceFilter{}, actorID)
	if err != nil || total != 2 || len(sets) != 1 || sets[0].ID != "eval-biz-visible" {
		t.Fatalf("scoped eval sets page 1 = %+v total=%d err=%v, want eval-biz-visible / 2", sets, total, err)
	}
	sets, total, err = svc.ListEvalSets(ctx, tenantID, false, 2, 1, repository.GovernanceFilter{}, actorID)
	if err != nil || total != 2 || len(sets) != 1 || sets[0].ID != "eval-biz-app" {
		t.Fatalf("scoped eval sets page 2 = %+v total=%d err=%v, want eval-biz-app / 2", sets, total, err)
	}
	if _, allTotal, err := svc.ListEvalSets(ctx, tenantID, false, 1, 10, repository.GovernanceFilter{}); err != nil || allTotal != 4 {
		t.Fatalf("internal eval sets total = %d, %v, want 4", allTotal, err)
	}

	if _, _, err := svc.GetEvalSet(ctx, tenantID, "eval-biz-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden eval set detail = %v, want 41316", err)
	}
	if _, _, err := svc.GetEvalSet(ctx, tenantID, "eval-biz-orphan", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("orphan eval set detail = %v, want 41316", err)
	}
	if set, cases, err := svc.GetEvalSet(ctx, tenantID, "eval-biz-visible", actorID); err != nil || set == nil || set.ID != "eval-biz-visible" || len(cases) != 1 {
		t.Fatalf("visible eval set detail = %+v cases=%d err=%v", set, len(cases), err)
	}
	if set, _, err := svc.GetEvalSet(ctx, tenantID, "eval-biz-app", actorID); err != nil || set == nil || set.ID != "eval-biz-app" {
		t.Fatalf("app-bound eval set detail = %+v, %v", set, err)
	}

	createRun := func(id, evalSetID string, created time.Time) {
		if err := svc.Store.CreateEvaluationRun(ctx, &model.EvaluationRun{
			ID: id, TenantID: tenantID, EvaluationScope: "knowledge_change", EvalSetID: evalSetID,
			EvalSetVersion: 1, EvalSetHash: "set-hash",
			EvaluationPolicyVersion: "v1", EvaluationPolicyHash: "policy-hash",
			AggregationPolicyVersion: "v1", AggregationPolicyHash: "agg-hash",
			ExecutionMode: "manual_result", ExecutionConfig: "{}", Status: model.EvaluationRunCompleted,
			Actor: approverID, CreatedAt: created, UpdatedAt: created, CompletedAt: &created,
		}); err != nil {
			t.Fatalf("create evaluation run %s: %v", id, err)
		}
	}
	createRun("evalrun-visible", "eval-biz-visible", now.Add(2*time.Minute))
	createRun("evalrun-app", "eval-biz-app", now.Add(1*time.Minute))
	createRun("evalrun-orphan", "eval-biz-orphan", now.Add(4*time.Minute))
	createRun("evalrun-missing", "eval-biz-missing", now.Add(5*time.Minute))
	createRun("evalrun-hidden", "eval-biz-hidden", now.Add(3*time.Minute))

	runs, total, err := svc.ListEvaluationRuns(ctx, tenantID, repository.EvaluationScopeFilter{}, 1, 1, actorID)
	if err != nil || total != 2 || len(runs) != 1 || runs[0].ID != "evalrun-visible" {
		t.Fatalf("scoped evaluation runs page 1 = %+v total=%d err=%v, want evalrun-visible / 2", runs, total, err)
	}
	runs, total, err = svc.ListEvaluationRuns(ctx, tenantID, repository.EvaluationScopeFilter{}, 2, 1, actorID)
	if err != nil || total != 2 || len(runs) != 1 || runs[0].ID != "evalrun-app" {
		t.Fatalf("scoped evaluation runs page 2 = %+v total=%d err=%v, want evalrun-app / 2", runs, total, err)
	}
	if _, allTotal, err := svc.ListEvaluationRuns(ctx, tenantID, repository.EvaluationScopeFilter{}, 1, 10); err != nil || allTotal != 5 {
		t.Fatalf("internal evaluation runs total = %d, %v, want 5", allTotal, err)
	}

	createJudgeRun := func(id, evalRunID, evalSetID string, created time.Time) {
		if _, _, err := svc.Store.CreateAnswerJudgeRunIfAbsent(ctx, &model.AnswerJudgeRun{
			ID: id, TenantID: tenantID, EvaluationRunID: evalRunID, ProtocolID: "proto-1",
			EvalSetID: evalSetID, Status: "queued", CreatedBy: approverID, CreatedAt: created, UpdatedAt: created,
		}); err != nil {
			t.Fatalf("create judge run %s: %v", id, err)
		}
	}
	createJudgeRun("judge-visible", "evalrun-visible", "eval-biz-visible", now.Add(2*time.Minute))
	createJudgeRun("judge-app", "evalrun-app", "eval-biz-app", now.Add(1*time.Minute))
	createJudgeRun("judge-orphan", "evalrun-orphan", "", now.Add(4*time.Minute))
	createJudgeRun("judge-hidden", "evalrun-hidden", "eval-biz-hidden", now.Add(3*time.Minute))

	judges, total, err := svc.ListAnswerJudgeRuns(ctx, tenantID, "", 1, 1, actorID)
	if err != nil || total != 2 || len(judges) != 1 || judges[0].ID != "judge-visible" {
		t.Fatalf("scoped answer judge runs page 1 = %+v total=%d err=%v, want judge-visible / 2", judges, total, err)
	}
	judges, total, err = svc.ListAnswerJudgeRuns(ctx, tenantID, "", 2, 1, actorID)
	if err != nil || total != 2 || len(judges) != 1 || judges[0].ID != "judge-app" {
		t.Fatalf("scoped answer judge runs page 2 = %+v total=%d err=%v, want judge-app / 2", judges, total, err)
	}
	if _, allTotal, err := svc.ListAnswerJudgeRuns(ctx, tenantID, "", 1, 10); err != nil || allTotal != 4 {
		t.Fatalf("internal answer judge runs total = %d, %v, want 4", allTotal, err)
	}

	if _, err := svc.GetAnswerJudgeRun(ctx, tenantID, "judge-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden answer judge run = %v, want 41316", err)
	}
	if _, err := svc.GetAnswerJudgeRun(ctx, tenantID, "judge-orphan", actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("orphan answer judge run = %v, want 41314", err)
	}
	if run, err := svc.GetAnswerJudgeRun(ctx, tenantID, "judge-visible", actorID); err != nil || run == nil || run.ID != "judge-visible" {
		t.Fatalf("visible answer judge run = %+v, %v", run, err)
	}
	if _, err := svc.RequestAnswerJudge(ctx, tenantID, actorID, "evalrun-hidden"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("request answer judge on hidden eval set = %v, want 41316", err)
	}
	if _, err := svc.RequestAnswerJudge(ctx, tenantID, actorID, "evalrun-orphan"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("request answer judge on orphan eval set = %v, want 41316", err)
	}
	if _, err := svc.RequestAnswerJudge(ctx, tenantID, actorID, "evalrun-missing"); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("request answer judge on missing eval set = %v, want 41314", err)
	}

	// A governance reader with tenant-wide read keeps the unfiltered view.
	admin, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("platform admin lookup = %+v, %v", admin, err)
	}
	if !svc.KnowledgeOpsScopeAll(ctx, admin.ID) {
		t.Fatalf("platform admin must hold governance.read scopeAll")
	}
	if _, total, err := svc.ListEvalSets(ctx, tenantID, false, 1, 10, repository.GovernanceFilter{}, admin.ID); err != nil || total != 4 {
		t.Fatalf("governance eval sets total = %d, %v, want 4", total, err)
	}
	if _, total, err := svc.ListEvaluationRuns(ctx, tenantID, repository.EvaluationScopeFilter{}, 1, 10, admin.ID); err != nil || total != 5 {
		t.Fatalf("governance evaluation runs total = %d, %v, want 5", total, err)
	}
	if _, total, err := svc.ListAnswerJudgeRuns(ctx, tenantID, "", 1, 10, admin.ID); err != nil || total != 4 {
		t.Fatalf("governance answer judge runs total = %d, %v, want 4", total, err)
	}
	if _, _, err := svc.GetEvalSet(ctx, tenantID, "eval-biz-hidden", admin.ID); err != nil {
		t.Fatalf("governance hidden eval set detail = %v", err)
	}
	if _, err := svc.GetAnswerJudgeRun(ctx, tenantID, "judge-hidden", admin.ID); err != nil {
		t.Fatalf("governance hidden answer judge run = %v", err)
	}

	// A business user with no grants sees no sets, runs, or judge rows.
	none, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-biz-eval-none", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	if rows, total, err := svc.ListEvalSets(ctx, tenantID, false, 1, 10, repository.GovernanceFilter{}, none.ID); err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("ungranted eval sets = %+v total=%d err=%v", rows, total, err)
	}
	if rows, total, err := svc.ListEvaluationRuns(ctx, tenantID, repository.EvaluationScopeFilter{}, 1, 10, none.ID); err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("ungranted evaluation runs = %+v total=%d err=%v", rows, total, err)
	}
	if rows, total, err := svc.ListAnswerJudgeRuns(ctx, tenantID, "", 1, 10, none.ID); err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("ungranted answer judge runs = %+v total=%d err=%v", rows, total, err)
	}
}

func TestDataScopeConnectorReadsFailClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-hidden", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-hidden", Name: "hidden-kb",
	}); err != nil {
		t.Fatal(err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	createConnector := func(id, datasetID string, created time.Time) {
		if err := svc.Store.CreateConnector(ctx, &model.Connector{
			ID: id, TenantID: tenantID, Name: "ds-conn-" + id, Provider: "postgres",
			AdapterKind: "native", TargetDatasetID: datasetID, SourceOwnershipKey: "own-" + id,
			SpecJSON: "{}", ScheduleKind: "manual", CreatedAt: created, UpdatedAt: created,
		}); err != nil {
			t.Fatalf("create connector %s: %v", id, err)
		}
	}
	createConnector("conn-ds-visible", "link-biz-1", now.Add(time.Minute))
	createConnector("conn-ds-hidden", "link-biz-hidden", now.Add(2*time.Minute))
	createConnector("conn-ds-visible-2", "link-biz-1", now.Add(3*time.Minute))
	createConnector("conn-ds-hidden-2", "link-biz-hidden", now.Add(4*time.Minute))
	createConnector("conn-ds-blank", "", now.Add(5*time.Minute))

	// List is filtered before count and pagination: the two hidden connectors
	// are newer than the visible ones and must not consume a slot or inflate total.
	page1, total, err := svc.ListConnectors(ctx, false, []string{tenantID}, "", "", 1, 1, actorID)
	if err != nil || total != 2 || len(page1) != 1 || page1[0].ID != "conn-ds-visible-2" {
		t.Fatalf("scoped connectors page 1 = %+v total=%d err=%v, want conn-ds-visible-2 / 2", page1, total, err)
	}
	page2, total, err := svc.ListConnectors(ctx, false, []string{tenantID}, "", "", 2, 1, actorID)
	if err != nil || total != 2 || len(page2) != 1 || page2[0].ID != "conn-ds-visible" {
		t.Fatalf("scoped connectors page 2 = %+v total=%d err=%v, want conn-ds-visible / 2", page2, total, err)
	}
	if rows, allTotal, err := svc.ListConnectors(ctx, false, []string{tenantID}, "", "", 1, 10); err != nil || allTotal != 5 || len(rows) != 5 {
		t.Fatalf("internal connectors = %+v total=%d err=%v, want 5", rows, allTotal, err)
	}
	if rows, hiddenTotal, err := svc.ListConnectors(ctx, false, []string{tenantID}, "", "link-biz-hidden", 1, 10, actorID); err != nil || hiddenTotal != 0 || len(rows) != 0 {
		t.Fatalf("scoped hidden connector filter = %+v total=%d err=%v", rows, hiddenTotal, err)
	}
	if rows, visibleTotal, err := svc.ListConnectors(ctx, false, []string{tenantID}, "", "link-biz-1", 1, 10, actorID); err != nil || visibleTotal != 2 || len(rows) != 2 {
		t.Fatalf("scoped visible connector filter = %+v total=%d err=%v", rows, visibleTotal, err)
	}

	if _, err := svc.GetConnectorForScope(ctx, false, []string{tenantID}, "conn-ds-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector detail = %v, want 41316", err)
	}
	if c, err := svc.GetConnectorForScope(ctx, false, []string{tenantID}, "conn-ds-visible", actorID); err != nil || c == nil || c.ID != "conn-ds-visible" {
		t.Fatalf("visible connector detail = %+v, %v", c, err)
	}
	if _, err := svc.GetConnectorForScope(ctx, false, []string{tenantID}, "conn-ds-blank", actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("blank target dataset connector detail = %v, want 41314", err)
	}
	if _, _, err := svc.ListConnectorRuns(ctx, false, []string{tenantID}, "conn-ds-blank", 1, 10, actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("blank target dataset connector runs = %v, want 41314", err)
	}
	if _, err := svc.ListConnectorMappings(ctx, false, []string{tenantID}, "conn-ds-blank", actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("blank target dataset connector mappings = %v, want 41314", err)
	}
	if _, err := svc.GetConnectorACLPolicy(ctx, tenantID, "conn-ds-blank", actorID); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("blank target dataset connector acl policy = %v, want 41314", err)
	}
	if _, err := svc.GetConnectorForScope(ctx, false, []string{tenantID}, "conn-ds-missing", actorID); dsErrCode(err) != 40330 {
		t.Fatalf("missing connector detail = %v, want 40330", err)
	}
	if _, err := svc.GetConnectorForScope(ctx, false, []string{tenantID}, "conn-ds-hidden"); err != nil {
		t.Fatalf("actorless hidden connector detail = %v", err)
	}

	for _, run := range []*model.ConnectorRun{
		{ID: "run-ds-visible", ConnectorID: "conn-ds-visible", TenantID: tenantID, Trigger: "manual", TriggeredBy: actorID, Status: model.ConnectorRunStatusSucceeded, CreatedAt: now},
		{ID: "run-ds-hidden", ConnectorID: "conn-ds-hidden", TenantID: tenantID, Trigger: "manual", TriggeredBy: actorID, Status: model.ConnectorRunStatusSucceeded, CreatedAt: now},
	} {
		if err := svc.Store.CreateConnectorRun(ctx, run); err != nil {
			t.Fatalf("create connector run %s: %v", run.ID, err)
		}
	}
	if _, total, err := svc.ListConnectorRuns(ctx, false, []string{tenantID}, "conn-ds-hidden", 1, 10, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector runs total=%d err=%v, want 41316", total, err)
	}
	if runs, total, err := svc.ListConnectorRuns(ctx, false, []string{tenantID}, "conn-ds-visible", 1, 10, actorID); err != nil || total != 1 || len(runs) != 1 || runs[0].ID != "run-ds-visible" {
		t.Fatalf("visible connector runs = %+v total=%d err=%v", runs, total, err)
	}
	if runs, total, err := svc.ListConnectorRuns(ctx, false, []string{tenantID}, "conn-ds-hidden", 1, 10); err != nil || total != 1 || len(runs) != 1 || runs[0].ID != "run-ds-hidden" {
		t.Fatalf("actorless hidden connector runs = %+v total=%d err=%v", runs, total, err)
	}
	if _, err := svc.GetConnectorRun(ctx, false, []string{tenantID}, "conn-ds-hidden", "run-ds-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector run detail = %v, want 41316", err)
	}
	if run, err := svc.GetConnectorRun(ctx, false, []string{tenantID}, "conn-ds-visible", "run-ds-visible", actorID); err != nil || run == nil || run.ID != "run-ds-visible" {
		t.Fatalf("visible connector run detail = %+v, %v", run, err)
	}
	if run, err := svc.GetConnectorRun(ctx, false, []string{tenantID}, "conn-ds-hidden", "run-ds-hidden"); err != nil || run == nil {
		t.Fatalf("actorless hidden connector run detail = %+v, %v", run, err)
	}
	if _, err := svc.GetConnectorRun(ctx, false, []string{tenantID}, "conn-ds-visible", "run-missing", actorID); err == nil {
		t.Fatalf("missing connector run detail should fail")
	}

	if _, err := svc.ListConnectorMappings(ctx, false, []string{tenantID}, "conn-ds-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector mappings = %v, want 41316", err)
	}
	if rows, err := svc.ListConnectorMappings(ctx, false, []string{tenantID}, "conn-ds-visible", actorID); err != nil || len(rows) != 0 {
		t.Fatalf("visible connector mappings = %+v, %v", rows, err)
	}
	if _, err := svc.ListConnectorMappings(ctx, false, []string{tenantID}, "conn-ds-hidden"); err != nil {
		t.Fatalf("actorless hidden connector mappings = %v", err)
	}
	if _, err := svc.ConnectorTablesOverview(ctx, false, []string{tenantID}, "conn-ds-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector tables overview = %v, want 41316", err)
	}
	if _, err := svc.SampleConnector(ctx, false, []string{tenantID}, "conn-ds-hidden", 1, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector sample = %v, want 41316", err)
	}
	if _, err := svc.TestConnectorByID(ctx, false, []string{tenantID}, "conn-ds-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector test = %v, want 41316", err)
	}

	if policy, err := svc.GetConnectorACLPolicy(ctx, tenantID, "conn-ds-hidden", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector acl policy = %+v, %v, want 41316", policy, err)
	}
	if policy, err := svc.GetConnectorACLPolicy(ctx, tenantID, "conn-ds-visible", actorID); err != nil || policy == nil || policy.Mode != model.ACLModeRestricted {
		t.Fatalf("visible connector acl policy = %+v, %v", policy, err)
	}
	if policy, err := svc.GetConnectorACLPolicy(ctx, tenantID, "conn-ds-hidden"); err != nil || policy == nil {
		t.Fatalf("actorless hidden connector acl policy = %+v, %v", policy, err)
	}

	if _, err := svc.SuggestConnectorTableFor(ctx, false, []string{tenantID}, "conn-ds-hidden", "orders", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector table suggest = %v, want 41316", err)
	}
	if _, _, err := svc.AdoptConnectorTable(ctx, false, []string{tenantID}, "conn-ds-hidden", ConnectorTableAdoptInput{Table: "orders", ActorID: actorID}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector table adopt = %v, want 41316", err)
	}
	if _, err := svc.PreviewConnectorTableRetire(ctx, false, []string{tenantID}, "conn-ds-hidden", []string{"orders"}, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector table retire preview = %v, want 41316", err)
	}
	if _, err := svc.RetireConnectorTables(ctx, false, []string{tenantID}, "conn-ds-hidden", []string{"orders"}, false, actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("hidden connector table retire = %v, want 41316", err)
	}

	// A governance reader with tenant-wide read keeps the unfiltered view.
	admin, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("platform admin lookup = %+v, %v", admin, err)
	}
	if !svc.KnowledgeOpsScopeAll(ctx, admin.ID) {
		t.Fatalf("platform admin must hold governance.read scopeAll")
	}
	if rows, total, err := svc.ListConnectors(ctx, false, []string{tenantID}, "", "", 1, 10, admin.ID); err != nil || total != 5 || len(rows) != 5 {
		t.Fatalf("governance connectors = %+v total=%d err=%v, want 5", rows, total, err)
	}
	if c, err := svc.GetConnectorForScope(ctx, false, []string{tenantID}, "conn-ds-blank", admin.ID); err != nil || c == nil {
		t.Fatalf("governance blank connector = %+v, %v", c, err)
	}
	if c, err := svc.GetConnectorForScope(ctx, false, []string{tenantID}, "conn-ds-hidden", admin.ID); err != nil || c == nil {
		t.Fatalf("governance hidden connector = %+v, %v", c, err)
	}
	if runs, total, err := svc.ListConnectorRuns(ctx, false, []string{tenantID}, "conn-ds-hidden", 1, 10, admin.ID); err != nil || total != 1 || len(runs) != 1 {
		t.Fatalf("governance hidden connector runs = %+v total=%d err=%v", runs, total, err)
	}
	if _, err := svc.GetConnectorACLPolicy(ctx, tenantID, "conn-ds-hidden", admin.ID); err != nil {
		t.Fatalf("governance hidden connector acl policy = %v", err)
	}

	// A business user with no grants sees no connectors and is refused detail reads.
	none, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-biz-connector-none", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	if rows, total, err := svc.ListConnectors(ctx, false, []string{tenantID}, "", "", 1, 10, none.ID); err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("ungranted connectors = %+v total=%d err=%v", rows, total, err)
	}
	if _, err := svc.GetConnectorForScope(ctx, false, []string{tenantID}, "conn-ds-visible", none.ID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("ungranted visible connector detail = %v, want 41316", err)
	}
	if _, err := svc.GetConnectorACLPolicy(ctx, tenantID, "conn-ds-visible", none.ID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("ungranted visible connector acl policy = %v, want 41316", err)
	}
	_ = approverID
}
