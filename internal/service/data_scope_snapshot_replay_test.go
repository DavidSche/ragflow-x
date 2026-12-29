package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// ScenarioID: SC-DS-22
// A legacy chat/search answer snapshot whose project_id is empty must resolve
// ownership through its answer-run assistant binding and cited datasets. It
// replays while those grants hold, fails closed after either the assistant or
// the dataset grant is revoked, and never treats the empty project_id as an
// allow.
func TestDataScopeLegacySnapshotReplayWithEmptyProjectID(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	live, ok := svc.RAGFlow.(*dsBusinessClient)
	if !ok {
		t.Fatalf("unexpected upstream client %T", svc.RAGFlow)
	}
	live.SetSearchApp("search-biz-1", []string{"rag-biz-1"}, 200)
	if err := svc.Store.UpsertSearchAppShadow(ctx, &model.SearchAppShadow{
		ID: "search-biz-1", TenantID: tenantID, Name: "biz search",
		DatasetIDs: "link-biz-1", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}

	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	chatGrantID := dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	searchGrantID := dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "search-biz-1")
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "search-biz-1")
	for _, assistantID := range []string{"chat-biz-1", "search-biz-1"} {
		state, err := svc.Store.GetDataScopeState(ctx, tenantID)
		if err != nil || state == nil {
			t.Fatalf("state: %+v, %v", state, err)
		}
		dsBindRelation(t, svc, ds, tenantID, actorID, assistantID, state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	}

	chatSnapshot := projectionTestSnapshot(t, svc, tenantID, "chat-biz-1", "ds22-chat-req", `[{"dataset_id":"link-biz-1"}]`)
	searchSnapshot := projectionTestSnapshot(t, svc, tenantID, "search-biz-1", "ds22-search-req", `[{"dataset_id":"link-biz-1"}]`)
	chatRequestID := "ds22-chat-req"
	searchRequestID := "ds22-search-req"
	for name, snapshot := range map[string]*model.AnswerSnapshot{"chat": chatSnapshot, "search": searchSnapshot} {
		if snapshot.ProjectID != "" {
			t.Fatalf("%s snapshot project_id = %q, test requires an empty legacy project_id", name, snapshot.ProjectID)
		}
	}

	// Positive: both replay entry points authorize via assistant binding + cited dataset.
	for name, snapshot := range map[string]*model.AnswerSnapshot{"chat": chatSnapshot, "search": searchSnapshot} {
		got, projection, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, snapshot.ID, "web")
		if err != nil {
			t.Fatalf("%s GetAnswerSnapshot = %v", name, err)
		}
		if got.ID != snapshot.ID || got.ProjectID != "" || projection == nil {
			t.Fatalf("%s replay = snapshot %+v projection %+v", name, got, projection)
		}
		requestID := chatRequestID
		if name == "search" {
			requestID = searchRequestID
		}
		got, projection, err = svc.GetAnswerSnapshotByRequest(ctx, actorID, tenantID, requestID, "web")
		if err != nil {
			t.Fatalf("%s GetAnswerSnapshotByRequest = %v", name, err)
		}
		if got.ID != snapshot.ID || projection == nil {
			t.Fatalf("%s request replay = snapshot %+v projection %+v", name, got, projection)
		}
	}

	// Negative: an unregistered citation still fails closed while grants hold.
	unregistered := projectionTestSnapshot(t, svc, tenantID, "chat-biz-1", "ds22-unregistered-req", `[{"dataset_id":"link-not-linked"}]`)
	if _, _, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, unregistered.ID, "web"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("unregistered citation replay = %v, want 41316", err)
	}

	// Revoking only the chat assistant grant refuses chat replay first; search
	// remains independently authorized rather than inheriting the denial.
	dsRevokeForRecentTest(t, svc, ds, tenantID, actorID, chatGrantID)
	if _, _, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, chatSnapshot.ID, "web"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("chat replay after assistant revoke = %v, want 41316", err)
	}
	if _, _, err := svc.GetAnswerSnapshotByRequest(ctx, actorID, tenantID, chatRequestID, "web"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("chat request replay after assistant revoke = %v, want 41316", err)
	}
	if _, _, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, searchSnapshot.ID, "web"); err != nil {
		t.Fatalf("search replay must remain allowed: %v", err)
	}

	// Revoking the search assistant grant refuses search replay.
	dsRevokeForRecentTest(t, svc, ds, tenantID, actorID, searchGrantID)
	for name, snapshot := range map[string]*model.AnswerSnapshot{"chat": chatSnapshot, "search": searchSnapshot} {
		if _, _, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, snapshot.ID, "web"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
			t.Fatalf("%s replay after both assistant revokes = %v, want 41316", name, err)
		}
	}
}

// ScenarioID: SC-DS-22
// Revoking only the cited dataset grant is enough to refuse replay of a legacy
// chat snapshot with an empty project_id even while its assistant binding and
// passthrough exception remain valid.
func TestDataScopeLegacySnapshotReplayDeniedOnDatasetRevoke(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	datasetGrantID := dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	snapshot := projectionTestSnapshot(t, svc, tenantID, "chat-biz-1", "ds22-dataset-revoke-req", `[{"dataset_id":"link-biz-1"}]`)
	if snapshot.ProjectID != "" {
		t.Fatalf("snapshot project_id = %q, want empty", snapshot.ProjectID)
	}
	if _, _, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, snapshot.ID, "web"); err != nil {
		t.Fatalf("replay before dataset revoke = %v", err)
	}
	dsRevokeForRecentTest(t, svc, ds, tenantID, actorID, datasetGrantID)
	if _, _, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, snapshot.ID, "web"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("replay after dataset revoke = %v, want 41316", err)
	}
	if _, _, err := svc.GetAnswerSnapshotByRequest(ctx, actorID, tenantID, "ds22-dataset-revoke-req", "web"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("request replay after dataset revoke = %v, want 41316", err)
	}
}
