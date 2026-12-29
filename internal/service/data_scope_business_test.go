package service

import (
	"context"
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
