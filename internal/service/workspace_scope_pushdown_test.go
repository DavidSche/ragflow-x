package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

type workspacePushdownStore struct {
	repository.Store
	chatFilter           repository.ChatFilter
	chatSelectorCalls    int
	chatListCalls        int
	agentFilter          repository.AgentFilter
	agentSelectorCalls   int
	agentListCalls       int
	searchFilter         repository.SearchAppFilter
	searchSelectorCalls  int
	searchListCalls      int
	catalogFilter        repository.AssistantCatalogFilter
	catalogSelectorCall  int
	catalogListCalls     int
	pageFilter           repository.DatasetFilter
	pageCalls            int
	tenantFilter         repository.DatasetFilter
	tenantCalls          int
	datasetScopeFilter   repository.DatasetFilter
	datasetScopeCalls    int
	claimedQueryIDs      []string
	claimedExcludeTenant string
	claimedCalls         int
}

func (s *workspacePushdownStore) ListChatShadowsForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.ChatFilter, page, pageSize int,
) ([]model.ChatShadow, int64, error) {
	s.chatFilter = filter
	s.chatListCalls++
	return s.Store.ListChatShadowsForScope(ctx, scopeAll, tenantIDs, filter, page, pageSize)
}

func (s *workspacePushdownStore) ListChatShadowSelectorsForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.ChatFilter,
) ([]model.ChatShadow, error) {
	s.chatSelectorCalls++
	return s.Store.ListChatShadowSelectorsForScope(ctx, scopeAll, tenantIDs, filter)
}

func (s *workspacePushdownStore) ListAgentShadowsForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.AgentFilter, page, pageSize int,
) ([]model.AgentShadow, int64, error) {
	s.agentFilter = filter
	s.agentListCalls++
	return s.Store.ListAgentShadowsForScope(ctx, scopeAll, tenantIDs, filter, page, pageSize)
}

func (s *workspacePushdownStore) ListAgentShadowSelectorsForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.AgentFilter,
) ([]model.AgentShadow, error) {
	s.agentSelectorCalls++
	return s.Store.ListAgentShadowSelectorsForScope(ctx, scopeAll, tenantIDs, filter)
}

func (s *workspacePushdownStore) ListSearchAppShadowsForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.SearchAppFilter, page, pageSize int,
) ([]model.SearchAppShadow, int64, error) {
	s.searchFilter = filter
	s.searchListCalls++
	return s.Store.ListSearchAppShadowsForScope(ctx, scopeAll, tenantIDs, filter, page, pageSize)
}

func (s *workspacePushdownStore) ListSearchAppShadowSelectorsForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.SearchAppFilter,
) ([]model.SearchAppShadow, error) {
	s.searchSelectorCalls++
	return s.Store.ListSearchAppShadowSelectorsForScope(ctx, scopeAll, tenantIDs, filter)
}

func (s *workspacePushdownStore) ListAssistantCatalogs(
	ctx context.Context, tenantID string, filter repository.AssistantCatalogFilter, page, pageSize int,
) ([]model.AssistantCatalog, int64, error) {
	s.catalogFilter = filter
	s.catalogListCalls++
	return s.Store.ListAssistantCatalogs(ctx, tenantID, filter, page, pageSize)
}

func (s *workspacePushdownStore) ListAssistantCatalogSelectors(
	ctx context.Context, tenantID string, filter repository.AssistantCatalogFilter,
) ([]model.AssistantCatalog, error) {
	s.catalogSelectorCall++
	return s.Store.ListAssistantCatalogSelectors(ctx, tenantID, filter)
}

func (s *workspacePushdownStore) ListByTenant(
	ctx context.Context, tenantID string, filter repository.DatasetFilter,
) ([]model.DatasetLink, error) {
	s.tenantFilter = filter
	s.tenantCalls++
	return s.Store.ListByTenant(ctx, tenantID, filter)
}

func (s *workspacePushdownStore) ListDatasetLinksForScopePage(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.DatasetFilter, page, pageSize int,
) ([]model.DatasetLink, int64, error) {
	s.pageFilter = filter
	s.pageCalls++
	return s.Store.ListDatasetLinksForScopePage(ctx, scopeAll, tenantIDs, filter, page, pageSize)
}

func (s *workspacePushdownStore) ListDatasetLinksForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.DatasetFilter,
) ([]model.DatasetLink, error) {
	s.datasetScopeFilter = filter
	s.datasetScopeCalls++
	return s.Store.ListDatasetLinksForScope(ctx, scopeAll, tenantIDs, filter)
}

func (s *workspacePushdownStore) ListClaimedRAGFlowDatasetIDs(
	ctx context.Context, ragflowDatasetIDs []string, excludeTenantID string,
) ([]string, error) {
	s.claimedQueryIDs = append([]string(nil), ragflowDatasetIDs...)
	s.claimedExcludeTenant = excludeTenantID
	s.claimedCalls++
	return s.Store.ListClaimedRAGFlowDatasetIDs(ctx, ragflowDatasetIDs, excludeTenantID)
}

// TestWorkspaceListSurfacesPushDataScopeBeforeQuery covers the C-22 pushdown
// for chat, agent, search app, assistant catalog and resource-sync relink
// option lists: visible targets are resolved through selector-only queries and
// then passed into the authoritative repository filter (SQL IN + COUNT +
// LIMIT). A no-grant actor produces an explicit empty restriction, never a
// tenant-wide scan.
func TestWorkspaceListSurfacesPushDataScopeBeforeQuery(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	live := svc.RAGFlow.(*dsBusinessClient)
	live.SetChat("chat-biz-2", []string{"rag-biz-1"}, 100)

	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-biz-2", TenantID: tenantID, Name: "hidden chat", DatasetIDs: "link-biz-1", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertAgentShadow(ctx, &model.AgentShadow{
		ID: "agent-hidden-1", TenantID: tenantID, Title: "hidden agent", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertSearchAppShadow(ctx, &model.SearchAppShadow{
		ID: "search-hidden-1", TenantID: tenantID, Name: "hidden search app", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}

	// Grant chat-biz-1 through its bound dataset and relation proof; chat-biz-2
	// stays hidden (no assistant grant and no relation binding).
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", model.DataScopeEffectAllow)
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})

	// Seed the discovery catalog directly and skip the upstream reconcile pull.
	visibleShadow, err := svc.Store.GetChatShadow(ctx, tenantID, "chat-biz-1", false)
	if err != nil || visibleShadow == nil {
		t.Fatalf("visible chat shadow: %+v, %v", visibleShadow, err)
	}
	hiddenShadow, err := svc.Store.GetChatShadow(ctx, tenantID, "chat-biz-2", false)
	if err != nil || hiddenShadow == nil {
		t.Fatalf("hidden chat shadow: %+v, %v", hiddenShadow, err)
	}
	for _, shadow := range []*model.ChatShadow{visibleShadow, hiddenShadow} {
		if err := svc.Store.UpsertAssistantCatalog(ctx, chatAssistant(shadow)); err != nil {
			t.Fatal(err)
		}
	}
	hiddenAgent, err := svc.Store.GetAgentShadow(ctx, tenantID, "agent-hidden-1", false)
	if err != nil || hiddenAgent == nil {
		t.Fatalf("hidden agent shadow: %+v, %v", hiddenAgent, err)
	}
	if err := svc.Store.UpsertAssistantCatalog(ctx, agentAssistant(hiddenAgent, "")); err != nil {
		t.Fatal(err)
	}
	svc.catalogReconcileMu.Lock()
	svc.catalogReconcileLast[tenantID] = time.Now().UTC()
	svc.catalogReconcileMu.Unlock()

	rec := &workspacePushdownStore{Store: svc.Store}
	svc.Store = rec
	scope := TenantScope{
		Kind: TenantScopeCurrent, ActorTenantID: tenantID,
		TargetTenantID: tenantID, AllowedTenantIDs: []string{tenantID},
	}

	chats, total, err := svc.ListChatsForScope(ctx, scope, repository.ChatFilter{}, 1, 10, actorID)
	if err != nil {
		t.Fatalf("list chats: %v", err)
	}
	if total != 1 || len(chats) != 1 || chats[0].ID != "chat-biz-1" {
		t.Fatalf("chats = %+v total=%d, want only chat-biz-1", chats, total)
	}
	if !rec.chatFilter.RestrictShadowIDs || len(rec.chatFilter.ShadowIDs) != 1 || rec.chatFilter.ShadowIDs[0] != "chat-biz-1" {
		t.Fatalf("chat pushdown filter = %+v, want explicit [chat-biz-1]", rec.chatFilter)
	}
	if rec.chatSelectorCalls != 1 || rec.chatListCalls != 1 {
		t.Fatalf("chat selector/list calls = %d/%d, want 1/1", rec.chatSelectorCalls, rec.chatListCalls)
	}
	agents, total, err := svc.ListAgentsForScope(ctx, scope, repository.AgentFilter{}, 1, 10, actorID)
	if err != nil {
		t.Fatalf("list agents: %v", err)
	}
	if total != 0 || len(agents) != 0 {
		t.Fatalf("agents = %+v total=%d, want hidden", agents, total)
	}
	if !rec.agentFilter.RestrictShadowIDs || len(rec.agentFilter.ShadowIDs) != 0 {
		t.Fatalf("agent pushdown filter = %+v, want explicit empty restriction", rec.agentFilter)
	}
	if rec.agentSelectorCalls != 1 || rec.agentListCalls != 1 {
		t.Fatalf("agent selector/list calls = %d/%d, want 1/1", rec.agentSelectorCalls, rec.agentListCalls)
	}
	apps, total, err := svc.ListSearchAppsForScope(ctx, scope, repository.SearchAppFilter{}, 1, 10, actorID)
	if err != nil {
		t.Fatalf("list search apps: %v", err)
	}
	if total != 0 || len(apps) != 0 {
		t.Fatalf("search apps = %+v total=%d, want hidden", apps, total)
	}
	if !rec.searchFilter.RestrictShadowIDs || len(rec.searchFilter.ShadowIDs) != 0 {
		t.Fatalf("search pushdown filter = %+v, want explicit empty restriction", rec.searchFilter)
	}
	if rec.searchSelectorCalls != 1 || rec.searchListCalls != 1 {
		t.Fatalf("search selector/list calls = %d/%d, want 1/1", rec.searchSelectorCalls, rec.searchListCalls)
	}

	assistants, total, err := svc.ListConversationAssistants(ctx, actorID, tenantID, "", nil, 1, 10)
	if err != nil {
		t.Fatalf("list assistants: %v", err)
	}
	if total != 1 || len(assistants) != 1 || assistants[0].ID != "chat-biz-1" {
		t.Fatalf("assistants = %+v total=%d, want only chat-biz-1", assistants, total)
	}
	if !rec.catalogFilter.RestrictTargets || len(rec.catalogFilter.TargetIDs) != 1 ||
		len(rec.catalogFilter.TargetIDs[model.AssistantKindChat]) != 1 ||
		rec.catalogFilter.TargetIDs[model.AssistantKindChat][0] != "chat-biz-1" {
		t.Fatalf("catalog pushdown filter = %+v, want only chat-biz-1", rec.catalogFilter)
	}
	if rec.catalogSelectorCall != 1 || rec.catalogListCalls != 1 {
		t.Fatalf("catalog selector/list calls = %d/%d, want 1/1", rec.catalogSelectorCall, rec.catalogListCalls)
	}

	// Resource-sync relink options share the same pushdown.
	options, total, err := svc.ListResourceSyncRelinkResourceOptions(ctx, actorID, tenantID, model.SyncItemTypeDataset, "current", "", "", 1, 10)
	if err != nil {
		t.Fatalf("relink dataset options: %v", err)
	}
	if total != 1 || len(options) != 1 || options[0].LocalID != "link-biz-1" {
		t.Fatalf("relink dataset options = %+v total=%d, want only link-biz-1", options, total)
	}
	if !rec.pageFilter.RestrictDatasetIDs || len(rec.pageFilter.DatasetIDs) != 1 || rec.pageFilter.DatasetIDs[0] != "link-biz-1" {
		t.Fatalf("relink dataset pushdown filter = %+v, want explicit [link-biz-1]", rec.pageFilter)
	}
	chatOptions, total, err := svc.ListResourceSyncRelinkResourceOptions(ctx, actorID, tenantID, model.SyncItemTypeChat, "current", "", "", 1, 10)
	if err != nil {
		t.Fatalf("relink chat options: %v", err)
	}
	if total != 1 || len(chatOptions) != 1 || chatOptions[0].LocalID != "chat-biz-1" {
		t.Fatalf("relink chat options = %+v total=%d, want only chat-biz-1", chatOptions, total)
	}
	if !rec.chatFilter.RestrictShadowIDs || len(rec.chatFilter.ShadowIDs) != 1 || rec.chatFilter.ShadowIDs[0] != "chat-biz-1" {
		t.Fatalf("relink chat pushdown filter = %+v, want explicit [chat-biz-1]", rec.chatFilter)
	}

	// No-grant actor: the empty visible set must still be passed as an
	// explicit restriction, never widening to the tenant's rows.
	noGrant, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-no-grant", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	options, total, err = svc.ListResourceSyncRelinkResourceOptions(ctx, noGrant.ID, tenantID, model.SyncItemTypeDataset, "current", "", "", 1, 10)
	if err != nil {
		t.Fatalf("relink dataset options no grant: %v", err)
	}
	if total != 0 || len(options) != 0 {
		t.Fatalf("no-grant relink dataset options = %+v total=%d, want 0", options, total)
	}
	if !rec.pageFilter.RestrictDatasetIDs || len(rec.pageFilter.DatasetIDs) != 0 {
		t.Fatalf("no-grant relink dataset filter = %+v, want explicit empty restriction", rec.pageFilter)
	}
	chats, total, err = svc.ListChatsForScope(ctx, scope, repository.ChatFilter{}, 1, 10, noGrant.ID)
	if err != nil {
		t.Fatalf("list chats no grant: %v", err)
	}
	if total != 0 || len(chats) != 0 {
		t.Fatalf("no-grant chats = %+v total=%d, want 0", chats, total)
	}
	if !rec.chatFilter.RestrictShadowIDs || len(rec.chatFilter.ShadowIDs) != 0 {
		t.Fatalf("no-grant chat filter = %+v, want explicit empty restriction", rec.chatFilter)
	}

	// The freshness overview narrows datasets through the same pushdown before
	// its row cap is applied.
	if _, err := svc.GetKnowledgeFreshnessOverview(ctx, tenantID, actorID); err != nil {
		t.Fatalf("freshness overview: %v", err)
	}
	if !rec.tenantFilter.RestrictDatasetIDs || len(rec.tenantFilter.DatasetIDs) != 1 ||
		rec.tenantFilter.DatasetIDs[0] != "link-biz-1" {
		t.Fatalf("freshness dataset pushdown filter = %+v, want explicit [link-biz-1]", rec.tenantFilter)
	}

	// Search App dataset options narrow linked rows before the query and fail
	// closed for an actor with no visible datasets.
	searchOptions, err := svc.SearchAppDatasetOptions(ctx, scope, actorID)
	if err != nil {
		t.Fatalf("search app dataset options: %v", err)
	}
	if len(searchOptions) != 1 || searchOptions[0].LinkID != "link-biz-1" {
		t.Fatalf("search app options = %+v, want only link-biz-1", searchOptions)
	}
	if !rec.datasetScopeFilter.RestrictDatasetIDs || len(rec.datasetScopeFilter.DatasetIDs) != 1 ||
		rec.datasetScopeFilter.DatasetIDs[0] != "link-biz-1" {
		t.Fatalf("search app dataset pushdown filter = %+v, want explicit [link-biz-1]", rec.datasetScopeFilter)
	}
	searchOptions, err = svc.SearchAppDatasetOptions(ctx, scope, noGrant.ID)
	if err != nil {
		t.Fatalf("search app dataset options no grant: %v", err)
	}
	if len(searchOptions) != 0 {
		t.Fatalf("search app options no grant = %+v, want 0", searchOptions)
	}
	if !rec.datasetScopeFilter.RestrictDatasetIDs || len(rec.datasetScopeFilter.DatasetIDs) != 0 {
		t.Fatalf("no-grant search app dataset filter = %+v, want explicit empty restriction", rec.datasetScopeFilter)
	}

	if rec.claimedCalls != 0 {
		t.Fatalf("search app options should skip engine fallback in active DataScope, claimed calls = %d", rec.claimedCalls)
	}

	// Claimed engine dataset ids are queried directly instead of scanning the
	// whole link table.
	claimed, err := svc.Store.ListClaimedRAGFlowDatasetIDs(ctx, []string{"rag-biz-1"}, "other-tenant")
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 1 || claimed[0] != "rag-biz-1" {
		t.Fatalf("claimed by other tenant = %v, want [rag-biz-1]", claimed)
	}
	claimed, err = svc.Store.ListClaimedRAGFlowDatasetIDs(ctx, []string{"rag-biz-1"}, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 0 {
		t.Fatalf("claimed excluding owner tenant = %v, want empty", claimed)
	}

	// Knowledge health narrows its dataset lifecycle query before aggregation.
	health, err := svc.KnowledgeHealth(ctx, tenantID, actorID)
	if err != nil {
		t.Fatalf("knowledge health: %v", err)
	}
	if health.DatasetCount != 1 {
		t.Fatalf("knowledge health dataset count = %d, want 1", health.DatasetCount)
	}
	if !rec.tenantFilter.RestrictDatasetIDs || len(rec.tenantFilter.DatasetIDs) != 1 ||
		rec.tenantFilter.DatasetIDs[0] != "link-biz-1" {
		t.Fatalf("knowledge health dataset filter = %+v, want explicit [link-biz-1]", rec.tenantFilter)
	}

	// Dashboard dataset/document counts use the same query-before-COUNT filter
	// for non-governance callers.
	dashboard, err := svc.Dashboard(ctx, actorID, tenantID)
	if err != nil {
		t.Fatalf("dashboard: %v", err)
	}
	if dashboard.Datasets != 1 {
		t.Fatalf("dashboard datasets = %d, want 1", dashboard.Datasets)
	}
	if !rec.tenantFilter.RestrictDatasetIDs || len(rec.tenantFilter.DatasetIDs) != 1 ||
		rec.tenantFilter.DatasetIDs[0] != "link-biz-1" {
		t.Fatalf("dashboard dataset filter = %+v, want explicit [link-biz-1]", rec.tenantFilter)
	}
	dashboard, err = svc.Dashboard(ctx, noGrant.ID, tenantID)
	if err != nil {
		t.Fatalf("dashboard no grant: %v", err)
	}
	if dashboard.Datasets != 0 || !rec.tenantFilter.RestrictDatasetIDs || len(rec.tenantFilter.DatasetIDs) != 0 {
		t.Fatalf("no-grant dashboard = %+v filter %+v, want 0 with explicit empty restriction", dashboard, rec.tenantFilter)
	}

	// Repository filters also enforce an explicit empty restriction directly.
	rows, rowTotal, err := svc.Store.ListChatShadows(ctx, tenantID, false, repository.ChatFilter{
		RestrictShadowIDs: true, ShadowIDs: []string{},
	}, 1, 50)
	if err != nil || rowTotal != 0 || len(rows) != 0 {
		t.Fatalf("empty chat restriction = rows %+v total %d err %v, want zero", rows, rowTotal, err)
	}
	catalogRows, catalogTotal, err := svc.Store.ListAssistantCatalogs(ctx, tenantID, repository.AssistantCatalogFilter{
		RestrictTargets: true, TargetIDs: map[string][]string{},
	}, 1, 50)
	if err != nil || catalogTotal != 0 || len(catalogRows) != 0 {
		t.Fatalf("empty catalog restriction = rows %+v total %d err %v, want zero", catalogRows, catalogTotal, err)
	}
	catalogRows, catalogTotal, err = svc.Store.ListAssistantCatalogs(ctx, tenantID, repository.AssistantCatalogFilter{
		RestrictTargets: true,
		TargetIDs:       map[string][]string{model.AssistantKindChat: {"chat-biz-1"}, model.AssistantKindAgent: {"agent-hidden-1"}},
	}, 1, 50)
	if err != nil || catalogTotal != 2 || len(catalogRows) != 2 {
		t.Fatalf("multi-kind catalog restriction = rows %+v total %d err %v, want chat + agent", catalogRows, catalogTotal, err)
	}
}
