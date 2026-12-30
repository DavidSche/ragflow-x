package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// A legacy answer snapshot keeps its immutable empty project_id, but read,
// export and audit replay resolve the project attribution from the cited
// datasets without backfilling the stored row (C-20).
func TestLegacySnapshotProjectIDResolvesOnReadExportAndAudit(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.SetDatasetProject(ctx, tenantID, "link-biz-1", "proj-biz-1"); err != nil {
		t.Fatalf("set dataset project: %v", err)
	}
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, approverID, approverID, model.DataScopeSubjectUser, approverID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, approverID, approverID, model.DataScopeSubjectUser, approverID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})

	snapshot := projectionTestSnapshot(t, svc, tenantID, "chat-biz-1", "ds20-export-req", `[{"dataset_id":"link-biz-1"}]`)
	if snapshot.ProjectID != "" {
		t.Fatalf("snapshot project_id = %q, test requires empty legacy project_id", snapshot.ProjectID)
	}
	if got := sProjectIDForTest(svc, ctx, tenantID, &model.AnswerSnapshot{ProjectID: "proj-stored"}); got != "proj-stored" {
		t.Fatalf("stored project_id precedence = %q, want proj-stored", got)
	}

	got, projection, err := svc.GetAnswerSnapshot(ctx, actorID, tenantID, snapshot.ID, "web")
	if err != nil {
		t.Fatalf("GetAnswerSnapshot = %v", err)
	}
	if got.ProjectID != "" {
		t.Fatalf("returned snapshot project_id changed to %q; stored row must stay immutable", got.ProjectID)
	}
	if projection == nil || projection.ProjectID != "proj-biz-1" {
		t.Fatalf("projection = %+v, want project proj-biz-1 resolved from citations", projection)
	}

	exported, err := svc.CreateExportForAnswer(ctx, actorID, tenantID, ExportRequest{
		AnswerSnapshotID: snapshot.ID, Format: model.ExportFormatJSON, IdempotencyKey: "ds20-export",
	})
	if err != nil {
		t.Fatalf("CreateExportForAnswer = %v", err)
	}
	if exported.Job == nil || exported.Job.ProjectID != "proj-biz-1" {
		t.Fatalf("export job = %+v, want project proj-biz-1", exported.Job)
	}
	legacyJob := &model.ExportJob{TenantID: tenantID, AnswerSnapshotID: "conv-legacy-synthetic", ExportSnapshotID: exported.Job.ExportSnapshotID}
	if got := svc.effectiveExportJobProjectID(ctx, tenantID, legacyJob); got != "proj-biz-1" {
		t.Fatalf("legacy export job project_id = %q, want proj-biz-1", got)
	}

	audited, err := svc.CreateAuditExportForAnswer(ctx, approverID, tenantID, AuditExportInput{
		AnswerSnapshotID: snapshot.ID, IdempotencyKey: "ds20-audit",
	})
	if err != nil {
		t.Fatalf("CreateAuditExportForAnswer = %v", err)
	}
	if audited.Job == nil || audited.Job.ProjectID != "proj-biz-1" {
		t.Fatalf("audit export job = %+v, want project proj-biz-1", audited.Job)
	}
}

func sProjectIDForTest(svc *Service, ctx context.Context, tenantID string, snapshot *model.AnswerSnapshot) string {
	return svc.effectiveSnapshotProjectID(ctx, tenantID, snapshot)
}
