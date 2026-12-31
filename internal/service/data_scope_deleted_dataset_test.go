package service

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// ScenarioID: SC-DS-22
func TestDataScopeDeletedDatasetSnapshotReplayFailsClosed(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()

	for _, principal := range []string{actorID, approverID} {
		dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, principal,
			model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
		dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, principal,
			model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion,
		time.Now().UTC().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")

	requestID := "req-ds-deleted"
	snapshot := projectionTestSnapshot(t, svc, tenantID, "chat-biz-1", requestID,
		`[{"id":"c1","dataset_id":"link-biz-1","chunk_id":"chunk-1","citation_locator":"doc#L1"}]`)
	event := &model.KnowledgeOpsEvent{
		ID: "ev-ds-deleted", RequestID: requestID, TenantID: tenantID, UserID: actorID,
		AppType: "chat", AppID: "chat-biz-1", SessionID: "ds-projection-session",
		Question: "q", QuestionHash: "h", Status: model.KnowledgeOpsCompleted,
	}
	if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
		t.Fatalf("upsert event: %v", err)
	}

	// All content-plane reads and both export channels work before deletion.
	loadedSnapshot, projection, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, snapshot.ID, "web")
	if err != nil || loadedSnapshot.Content != "answer" {
		t.Fatalf("pre-delete snapshot = %+v, %v", loadedSnapshot, err)
	}
	if got, _, err := svc.GetAnswerSnapshotByRequest(ctx, actorID, tenantID, requestID, "web"); err != nil || got.ID != snapshot.ID {
		t.Fatalf("pre-delete snapshot by request = %+v, %v", got, err)
	}
	if _, _, err := svc.GetAnswerSnapshot(ctx, approverID, tenantID, snapshot.ID, "web"); err != nil {
		t.Fatalf("pre-delete approver snapshot: %v", err)
	}
	created, err := svc.CreateExportForAnswer(ctx, actorID, tenantID, ExportRequest{
		AnswerSnapshotID: snapshot.ID,
		Format:           model.ExportFormatMarkdown,
		Scope:            ExportScopeAnswer,
		IdempotencyKey:   "ds-deleted-export",
	})
	if err != nil || created == nil || created.Artifact == nil {
		t.Fatalf("pre-delete business export = %+v, %v", created, err)
	}
	queuedJob := &model.ExportJob{
		TenantID: tenantID, ProjectID: loadedSnapshot.ProjectID,
		ExportSnapshotID: created.Job.ExportSnapshotID, AnswerSnapshotID: snapshot.ID,
		RequestedBy: actorID, Format: model.ExportFormatMarkdown, Status: model.ExportJobQueued,
		TemplateVersion: created.Job.TemplateVersion, PolicyVersion: projection.PolicyVersion,
		PolicyEvaluatedAt: projection.PolicyEvaluatedAt, PolicyInputHash: projection.PolicyInputHash,
		TraceID: "trace-ds-deleted-queued", IdempotencyKey: "ds-deleted-queued", CreatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateExportJob(ctx, queuedJob); err != nil {
		t.Fatalf("create queued export job: %v", err)
	}
	// A second assistant/dataset lets a conversation export include two turns:
	// the seed snapshot stays valid after deletion while the other turn loses
	// its cited dataset, so replay and download must verify every snapshot.
	if live, ok := svc.RAGFlow.(*dsBusinessClient); ok {
		live.SetChat("chat-biz-2", []string{"rag-biz-2"}, 100)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatalf("create second dataset link: %v", err)
	}
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-biz-2", TenantID: tenantID, Name: "biz chat 2", DatasetIDs: "link-biz-2", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatalf("create second chat shadow: %v", err)
	}
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-2")
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-2")
	state, err = svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("second state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-2", state.PolicyVersion,
		time.Now().UTC().Add(24*time.Hour), []string{"rag-biz-2"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-2", "chat-biz-2")
	seedSnapshot := projectionTestSnapshot(t, svc, tenantID, "chat-biz-2", "req-ds-deleted-2",
		`[{"id":"c2","dataset_id":"link-biz-2","chunk_id":"chunk-2","citation_locator":"doc2#L1"}]`)
	conversationExport, err := svc.CreateExportForAnswer(ctx, actorID, tenantID, ExportRequest{
		AnswerSnapshotID: seedSnapshot.ID,
		Format:           model.ExportFormatMarkdown,
		Scope:            ExportScopeConversation,
		IdempotencyKey:   "ds-deleted-conversation",
	})
	if err != nil || conversationExport == nil || conversationExport.Artifact == nil {
		t.Fatalf("pre-delete conversation export = %+v, %v", conversationExport, err)
	}
	auditExport, err := svc.CreateAuditExportForAnswer(ctx, approverID, tenantID, AuditExportInput{
		AnswerSnapshotID: snapshot.ID,
		IdempotencyKey:   "ds-deleted-audit",
	})
	if err != nil || auditExport == nil || auditExport.Artifact == nil {
		t.Fatalf("pre-delete audit export = %+v, %v", auditExport, err)
	}
	if view, err := svc.FeedbackLocalization(ctx, tenantID, event.ID, true, approverID); err != nil || view == nil || !view.SnapshotFound {
		t.Fatalf("pre-delete feedback localization = %+v, %v", view, err)
	}
	projectionBefore, err := svc.Store.GetAuthorizationProjectionAny(ctx, tenantID, snapshot.ID)
	if err != nil || projectionBefore == nil {
		t.Fatalf("projection before delete = %+v, %v", projectionBefore, err)
	}

	if _, err := svc.DeleteDataset(ctx, tenantID, "link-biz-1", actorID); err != nil {
		t.Fatalf("delete dataset: %v", err)
	}

	denied := func(name string, err error) {
		t.Helper()
		if err == nil || dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
			t.Fatalf("%s = %v, want 41316", name, err)
		}
	}

	_, _, err = svc.GetAnswerSnapshot(ctx, actorID, tenantID, snapshot.ID, "web")
	denied("deleted snapshot read", err)
	_, _, err = svc.GetAnswerSnapshot(ctx, approverID, tenantID, snapshot.ID, "web")
	denied("deleted approver snapshot read", err)
	_, _, err = svc.GetAnswerSnapshotByRequest(ctx, actorID, tenantID, requestID, "web")
	denied("deleted snapshot by request", err)

	_, err = svc.CreateExportForAnswer(ctx, actorID, tenantID, ExportRequest{
		AnswerSnapshotID: snapshot.ID,
		Format:           model.ExportFormatMarkdown,
		Scope:            ExportScopeAnswer,
		IdempotencyKey:   "ds-deleted-export-after",
	})
	denied("deleted business export", err)
	_, err = svc.CreateExportForAnswer(ctx, actorID, tenantID, ExportRequest{
		AnswerSnapshotID: snapshot.ID,
		Format:           model.ExportFormatMarkdown,
		Scope:            ExportScopeAnswer,
		IdempotencyKey:   "ds-deleted-export",
	})
	denied("deleted business export idempotent replay", err)

	_, err = svc.CreateAuditExportForAnswer(ctx, approverID, tenantID, AuditExportInput{
		AnswerSnapshotID: snapshot.ID,
		IdempotencyKey:   "ds-deleted-audit-after",
	})
	denied("deleted audit export", err)
	_, err = svc.CreateAuditExportForAnswer(ctx, approverID, tenantID, AuditExportInput{
		AnswerSnapshotID: snapshot.ID,
		IdempotencyKey:   "ds-deleted-audit",
	})
	denied("deleted audit export idempotent replay", err)

	_, err = svc.OpenExportArtifact(ctx, actorID, tenantID, created.Artifact.ID, "trace-ds-deleted")
	denied("deleted artifact download", err)
	_, err = svc.OpenExportArtifact(ctx, actorID, tenantID, conversationExport.Artifact.ID, "trace-ds-deleted-conversation")
	denied("deleted conversation artifact download", err)

	_, err = svc.FeedbackLocalization(ctx, tenantID, event.ID, true, approverID)
	denied("deleted feedback localization", err)

	svc.processQueuedExport(loadedSnapshot, projection, queuedJob, created.Job.ExportSnapshotID)
	failedJob, err := svc.Store.GetExportJob(ctx, tenantID, queuedJob.ID)
	if err != nil || failedJob == nil || failedJob.Status != model.ExportJobFailed || failedJob.ErrorCode != "export_render_failed" {
		t.Fatalf("queued export after deletion = %+v, %v", failedJob, err)
	}
	if artifact, err := svc.Store.GetExportArtifactByJob(ctx, tenantID, queuedJob.ID); err == nil && artifact != nil {
		t.Fatalf("failed queued export persisted an artifact: %+v", artifact)
	}

	projectionAfter, err := svc.Store.GetAuthorizationProjectionAny(ctx, tenantID, snapshot.ID)
	if err != nil || projectionAfter == nil || projectionAfter.ID != projectionBefore.ID {
		t.Fatalf("projection changed after refusal: before=%+v after=%+v err=%v", projectionBefore, projectionAfter, err)
	}
	stored, err := svc.Store.GetAnswerSnapshot(ctx, tenantID, snapshot.ID)
	if err != nil || stored == nil || stored.Content != "answer" || stored.CitationsJSON != snapshot.CitationsJSON {
		t.Fatalf("stored snapshot was altered: %+v, %v", stored, err)
	}
	if _, err := os.Stat(created.Artifact.FileRef); err != nil {
		t.Fatalf("pre-delete artifact file was removed: %v", err)
	}
	if _, err := os.Stat(auditExport.Artifact.FileRef); err != nil {
		t.Fatalf("pre-delete audit artifact file was removed: %v", err)
	}
}
