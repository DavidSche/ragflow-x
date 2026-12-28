package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func unresolvedAgentDSL(datasetIDs ...string) map[string]interface{} {
	kbIDs := make([]interface{}, 0, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		kbIDs = append(kbIDs, datasetID)
	}
	return map[string]interface{}{
		"components": map[string]interface{}{
			"begin": map[string]interface{}{"obj": map[string]interface{}{"component_name": "Begin", "params": map[string]interface{}{}}},
			"retr": map[string]interface{}{"obj": map[string]interface{}{
				"component_name": "Knowledge", "params": map[string]interface{}{"kb_ids": kbIDs},
				"upstream": []interface{}{"begin"}, "downstream": []interface{}{"answer"},
			}},
			"answer": map[string]interface{}{"obj": map[string]interface{}{
				"component_name": "Answer", "params": map[string]interface{}{}, "upstream": []interface{}{"retr"},
			}},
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

func TestDataScopeGovernanceListsUnresolvedAssistants(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	live := svc.RAGFlow.(*dsBusinessClient)
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, time.Now().UTC().Add(time.Hour), []string{"rag-biz-1"})

	// A fully resolved assistant with a fresh verified relation is not listed.
	list, err := svc.ListDataScopeUnresolvedAssistants(ctx, tenantID)
	if err != nil {
		t.Fatalf("list resolved: %v", err)
	}
	if !list.Activated || list.PolicyVersion == 0 || list.Count != 0 || len(list.Unresolved) != 0 || !list.NoBusinessContent {
		t.Fatalf("resolved governance list = %+v", list)
	}

	// A search app pointing at tenant-unregistered datasets is listed with the
	// unresolved dataset ids, sorted deterministically, and no relation is
	// fabricated by the read-only governance view.
	if err := svc.Store.UpsertSearchAppShadow(ctx, &model.SearchAppShadow{
		ID: "search-unresolved", TenantID: tenantID, Name: "secret search name", DatasetIDs: "stale", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	live.SetSearchApp("search-unresolved", []string{"rag-missing-b", "rag-missing-a"}, 200)
	// An agent canvas referencing an unregistered dataset must also be listed.
	if err := svc.Store.UpsertAgentShadow(ctx, &model.AgentShadow{
		ID: "agent-unresolved", TenantID: tenantID, Title: "secret agent title", Status: "active", OwnerID: actorID,
	}); err != nil {
		t.Fatal(err)
	}
	live.SetAgent("agent-unresolved", unresolvedAgentDSL("rag-agent-missing"), 201)
	// Live upstream unreadable for a chat shadow that previously had a verified
	// relation. Reading the governance view must not downgrade it or bump the
	// policy version; it only reports that trust cannot be established now.
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-unreadable", TenantID: tenantID, Name: "secret chat name", DatasetIDs: "link-biz-1", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	live.SetChat("chat-unreadable", []string{"rag-biz-1"}, 203)
	boundState, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || boundState == nil {
		t.Fatalf("bound state: %+v, %v", boundState, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-unreadable", boundState.PolicyVersion, time.Now().UTC().Add(time.Hour), []string{"rag-biz-1"})
	if err := live.DeleteChat(ctx, "chat-unreadable"); err != nil {
		t.Fatal(err)
	}
	// Live dataset resolves but the relation has not been bound yet.
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-unverified", TenantID: tenantID, Name: "secret chat name two", DatasetIDs: "link-biz-1", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	live.SetChat("chat-unverified", []string{"rag-biz-1"}, 202)
	// Orphan stored relation without an ownership shadow.
	orphanState, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || orphanState == nil {
		t.Fatalf("orphan state: %+v, %v", orphanState, err)
	}
	if err := svc.Store.UpsertDataScopeAssistantRelation(ctx, &model.DataScopeAssistantRelation{
		TenantID: tenantID, AssistantID: "ghost-orphan", RelationHash: DataScopeRelationHash([]string{"rag-biz-1"}),
		Source: "ragflow", RelationStatus: model.DataScopeRelationUnverifiable,
		RelationValidUntil: time.Now().UTC().Add(time.Hour),
		PolicyVersion:      orphanState.PolicyVersion, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	stateBeforeRead, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || stateBeforeRead == nil {
		t.Fatalf("state before read: %+v, %v", stateBeforeRead, err)
	}
	list, err = svc.ListDataScopeUnresolvedAssistants(ctx, tenantID)
	if err != nil {
		t.Fatalf("list unresolved: %v", err)
	}
	if !list.NoBusinessContent || list.Count != 5 || len(list.Unresolved) != 5 {
		t.Fatalf("unresolved list = %+v, want 5 entries", list)
	}
	byID := map[string]DataScopeUnresolvedAssistant{}
	for _, row := range list.Unresolved {
		byID[row.AssistantID] = row
	}
	searchRow, ok := byID["search-unresolved"]
	if !ok || searchRow.AssistantKind != "search" || searchRow.ReasonCode != "unregistered_dataset" ||
		len(searchRow.UnresolvedDatasetRefs) != 2 || searchRow.UnresolvedDatasetRefs[0] != "rag-missing-a" || searchRow.UnresolvedDatasetRefs[1] != "rag-missing-b" {
		t.Fatalf("search unresolved row = %+v", searchRow)
	}
	agentRow, ok := byID["agent-unresolved"]
	if !ok || agentRow.AssistantKind != "agent" || agentRow.ReasonCode != "unregistered_dataset" ||
		len(agentRow.UnresolvedDatasetRefs) != 1 || agentRow.UnresolvedDatasetRefs[0] != "rag-agent-missing" {
		t.Fatalf("agent unresolved row = %+v", agentRow)
	}
	unreadableRow, ok := byID["chat-unreadable"]
	if !ok || unreadableRow.AssistantKind != "chat" || unreadableRow.ReasonCode != "relation_unavailable" ||
		unreadableRow.RelationStatus != model.DataScopeRelationUnverifiable {
		t.Fatalf("unreadable chat row = %+v", unreadableRow)
	}
	stateAfterRead, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || stateAfterRead == nil || stateAfterRead.PolicyVersion != stateBeforeRead.PolicyVersion {
		t.Fatalf("governance read mutated policy version: before=%+v after=%+v err=%v", stateBeforeRead, stateAfterRead, err)
	}
	storedUnreadable, err := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-unreadable")
	if err != nil || storedUnreadable == nil || storedUnreadable.RelationStatus != model.DataScopeRelationVerified {
		t.Fatalf("governance read mutated stored relation: %+v err=%v", storedUnreadable, err)
	}
	unverifiedRow, ok := byID["chat-unverified"]
	if !ok || unverifiedRow.ReasonCode != "relation_missing" || unverifiedRow.RelationStatus != "missing" {
		t.Fatalf("unverified chat row = %+v", unverifiedRow)
	}
	orphanRow, ok := byID["ghost-orphan"]
	if !ok || orphanRow.AssistantKind != "unknown" || orphanRow.ReasonCode != "assistant_shadow_missing" {
		t.Fatalf("orphan relation row = %+v", orphanRow)
	}
	for i := 1; i < len(list.Unresolved); i++ {
		prev, cur := list.Unresolved[i-1], list.Unresolved[i]
		if prev.AssistantKind > cur.AssistantKind ||
			(prev.AssistantKind == cur.AssistantKind && prev.AssistantID > cur.AssistantID) {
			t.Fatalf("unresolved list not sorted: %+v", list.Unresolved)
		}
	}
	// The governance view never fabricates a verified relation.
	for _, assistantID := range []string{"search-unresolved", "agent-unresolved"} {
		rel, err := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, assistantID)
		if err != nil || rel != nil {
			t.Fatalf("relation %s must remain absent, got %+v, %v", assistantID, rel, err)
		}
	}
	body, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"secret search name", "secret agent title", "secret chat name", "biz-kb"} {
		if strings.Contains(string(body), forbidden) {
			t.Fatalf("governance view leaked %q: %s", forbidden, body)
		}
	}
}
