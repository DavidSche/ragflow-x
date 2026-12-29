package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func dsExportDownloadAuditCount(t *testing.T, svc *Service, artifactID string) int {
	t.Helper()
	raw, ok := svc.Store.(repository.RawDBProvider)
	if !ok {
		t.Fatal("this test needs the gorm-backed store")
	}
	var count int
	if err := raw.RawDB().QueryRow(
		`SELECT COUNT(*) FROM rgx_export_download_audit WHERE export_artifact_id = ?`,
		artifactID,
	).Scan(&count); err != nil {
		t.Fatalf("count export download audit rows: %v", err)
	}
	return count
}

// ScenarioID: SC-DS-09
// ScenarioID: SC-DS-12
// A queued export and an already rendered artifact both fail closed once the
// actor's DataScope dataset grant is revoked: execution stops before rendering,
// the artifact download is denied with 41316, and the denial writes no download
// audit row even though the pre-revoke download was audited.
func TestDataScopeAsyncExportDeniedAfterRevoke(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	ds.Now = func() time.Time { return time.Now().UTC() }
	svc.dataScopeNow = ds.Now
	grantID := dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID,
		model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID,
		model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "assistant-1")
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "assistant-1", TenantID: tenantID, Name: "answer assistant", DatasetIDs: "link-biz-1", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if live, ok := svc.RAGFlow.(*dsBusinessClient); ok {
		live.SetChat("assistant-1", []string{"rag-biz-1"}, 100)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "assistant-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "assistant-1")

	answer, err := svc.FinalizeAnswerDelivery(ctx, AnswerDeliveryInput{
		TenantID: tenantID, SessionID: "ds-export-session", AssistantID: "assistant-1",
		PrincipalID: actorID, Question: "large export question", RequestID: "req-ds-export-1",
		AnswerStatus: model.AnswerStatusAnswered, CompletionReason: model.CompletionReasonNormal,
		ReasonCode: "TEST_ANSWERED", Summary: "summary", UserMessage: "large export question",
		Content: strings.Repeat("answer ", 40960),
		Citations: []model.AnswerCitation{{
			ID: "citation-1", DatasetID: "link-biz-1", DocumentID: "doc-biz-1",
			ChunkID: "chunk-1", Title: "Policy",
			CitedContentExcerpt: "Retrieval locates relevant policy text.",
			CitationLocator:     "policy.md#L1",
		}},
		Limitations: []string{}, Actions: []map[string]interface{}{},
	})
	if err != nil {
		t.Fatalf("finalize answer: %v", err)
	}
	created, err := svc.CreateExportForAnswer(ctx, actorID, tenantID, ExportRequest{
		AnswerSnapshotID: answer.Snapshot.ID, Format: model.ExportFormatMarkdown,
		IdempotencyKey: "ds-export-async-key", TraceID: "trace-ds-export-async",
	})
	if err != nil {
		t.Fatalf("create async export: %v", err)
	}
	if created.Job.Status != model.ExportJobQueued {
		t.Fatalf("large export must start queued: %+v", created.Job)
	}
	var job *model.ExportJob
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err = svc.Store.GetExportJob(ctx, tenantID, created.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == model.ExportJobSucceeded || job.Status == model.ExportJobFailed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job == nil || job.Status != model.ExportJobSucceeded {
		t.Fatalf("queued export must succeed before revoke: %+v", job)
	}
	artifact, err := svc.Store.GetExportArtifactByJob(ctx, tenantID, job.ID)
	if err != nil || artifact == nil {
		t.Fatalf("load artifact: %+v, %v", artifact, err)
	}

	// Before revocation the artifact downloads and appends one audit row.
	if _, err := svc.OpenExportArtifact(ctx, actorID, tenantID, artifact.ID, "trace-ds-before"); err != nil {
		t.Fatalf("download before revoke: %v", err)
	}
	if count := dsExportDownloadAuditCount(t, svc, artifact.ID); count != 1 {
		t.Fatalf("expected one download audit row before revoke, got %d", count)
	}

	// Queue another render task while the grant is still valid, but do not
	// execute it yet: it models an async job that was created before revocation.
	snapshot, projection, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, answer.Snapshot.ID, "web")
	if err != nil {
		t.Fatalf("load snapshot before revoke: %v", err)
	}
	now := time.Now().UTC()
	queuedJob := &model.ExportJob{
		TenantID: tenantID, ProjectID: snapshot.ProjectID,
		ExportSnapshotID: job.ExportSnapshotID, AnswerSnapshotID: snapshot.ID,
		RequestedBy: actorID, Format: model.ExportFormatMarkdown, Status: model.ExportJobQueued,
		TemplateVersion: job.TemplateVersion, PolicyVersion: projection.PolicyVersion,
		PolicyEvaluatedAt: projection.PolicyEvaluatedAt, PolicyInputHash: projection.PolicyInputHash,
		TraceID: "trace-ds-queued-before-revoke", IdempotencyKey: "ds-export-queued-before-revoke",
		CreatedAt: now,
	}
	if err := svc.Store.CreateExportJob(ctx, queuedJob); err != nil {
		t.Fatalf("create queued export job: %v", err)
	}

	dsRevokeForRecentTest(t, svc, ds, tenantID, actorID, grantID)

	// Existing artifact download is denied, and the denial does not append to
	// the download audit trail.
	if _, err := svc.OpenExportArtifact(ctx, actorID, tenantID, artifact.ID, "trace-ds-after"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("download after revoke = %v, want 41316", err)
	}
	if count := dsExportDownloadAuditCount(t, svc, artifact.ID); count != 1 {
		t.Fatalf("denied download must not append an audit row, got %d", count)
	}

	// A queued task whose grant was revoked before execution fails closed before
	// rendering and never persists an artifact.
	svc.processQueuedExport(snapshot, projection, queuedJob, job.ExportSnapshotID)
	failed, err := svc.Store.GetExportJob(ctx, tenantID, queuedJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != model.ExportJobFailed || failed.ErrorCode != "export_render_failed" {
		t.Fatalf("queued export after revoke must fail closed: %+v", failed)
	}
	if failedArtifact, err := svc.Store.GetExportArtifactByJob(ctx, tenantID, queuedJob.ID); err == nil && failedArtifact != nil {
		t.Fatalf("failed queued export must not persist an artifact: %+v", failedArtifact)
	}

	// Reading the old answer snapshot and creating a new export are both denied.
	if _, _, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, answer.Snapshot.ID, "web"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("old snapshot read after revoke = %v, want 41316", err)
	}
	if _, err := svc.CreateExportForAnswer(ctx, actorID, tenantID, ExportRequest{
		AnswerSnapshotID: answer.Snapshot.ID, Format: model.ExportFormatMarkdown,
		IdempotencyKey: "ds-export-after-revoke", TraceID: "trace-ds-new-after",
	}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("new export after revoke = %v, want 41316", err)
	}
}
