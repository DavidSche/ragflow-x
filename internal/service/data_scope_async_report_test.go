package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func dsReportDownloadAuditCount(t *testing.T, fx *reportFixture, artifactID string) int64 {
	t.Helper()
	var count int64
	if err := fx.gdb.Model(&model.ExportDownloadAudit{}).
		Where("export_artifact_id = ?", artifactID).Count(&count).Error; err != nil {
		t.Fatalf("count report download audit rows: %v", err)
	}
	return count
}

// ScenarioID: SC-DS-12
// A report artifact already generated before revocation is no longer
// downloadable after the owner's dataset grant is revoked; the denial writes no
// download audit row. A report slice created before revocation also fails closed
// with 41316 when it executes after the revocation.
func TestDataScopeReportArtifactAndSliceDeniedAfterRevoke(t *testing.T) {
	fx, engine := newReportRunFixture(t, "ds-report")
	ctx := context.Background()
	approver, err := fx.svc.CreateUser(ctx, fx.tenantID, "", CreateUserRequest{
		Username: "ds-report-approver", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	ds := NewDataScopeService(fx.svc.Store)
	ds.Bindings = allowAllBindings{}
	ds.Now = func() time.Time { return time.Now().UTC() }
	fx.svc.dataScopeNow = ds.Now
	activateDS(t, fx.svc, ds, fx.tenantID, fx.owner.ID, approver.ID)
	grantID := dsGrantAllowForRecentTest(t, fx.svc, ds, fx.tenantID, fx.owner.ID, approver.ID,
		model.DataScopeSubjectUser, fx.owner.ID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, fx.datasetLink)

	revision := publishReport(t, fx, successSeeds())
	exported, err := fx.svc.CreateReportExport(ctx, fx.owner.ID, fx.tenantID, ReportExportRequest{
		ReportID: revision.ReportID, Revision: revision.Revision, Format: model.ExportFormatDOCX,
	})
	if err != nil {
		t.Fatalf("create report export: %v", err)
	}
	if _, err := fx.svc.OpenReportArtifact(ctx, fx.owner.ID, fx.tenantID,
		revision.ReportID, revision.Revision, exported.Artifact.ID); err != nil {
		t.Fatalf("download before revoke: %v", err)
	}
	if count := dsReportDownloadAuditCount(t, fx, exported.Artifact.ID); count != 1 {
		t.Fatalf("expected one report download audit row before revoke, got %d", count)
	}

	// A report slice armed before revocation models an async report job that
	// executes after the grant is gone.
	draft := fx.outlineJob(t, fx.datasetLink, "req-dsreport-0001")
	fx.runSlice(t, draft.Job.ID)
	if _, err := fx.svc.ConfirmReportOutline(ctx, fx.owner.ID, fx.tenantID,
		draft.Report.ID, 1, ConfirmReportOutlineRequest{}); err != nil {
		t.Fatalf("confirm outline before revoke: %v", err)
	}
	armed := fx.reportJob(t, draft.Job.ID)
	if armed.CurrentRuntimeJobID == "" {
		t.Fatal("outline slice must arm the next report slice")
	}
	runtimeJob := fx.runtimeJobRow(t, armed.CurrentRuntimeJobID)
	payload, err := parseReportSlicePayload(runtimeJob.Payload)
	if err != nil {
		t.Fatalf("parse armed report slice payload: %v", err)
	}

	dsRevokeForRecentTest(t, fx.svc, ds, fx.tenantID, fx.owner.ID, grantID)

	if _, err := fx.svc.OpenReportArtifact(ctx, fx.owner.ID, fx.tenantID,
		revision.ReportID, revision.Revision, exported.Artifact.ID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("download after revoke = %v, want 41316", err)
	}
	if count := dsReportDownloadAuditCount(t, fx, exported.Artifact.ID); count != 1 {
		t.Fatalf("denied report download must not append an audit row, got %d", count)
	}
	if _, err := fx.svc.CreateReportExport(ctx, fx.owner.ID, fx.tenantID, ReportExportRequest{
		ReportID: revision.ReportID, Revision: revision.Revision, Format: model.ExportFormatDOCX,
	}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("new report export after revoke = %v, want 41316", err)
	}
	beforeRetrievals := len(engine.retrievals)
	if err := fx.svc.runReportSlice(ctx, runtimeJob, payload); err != nil {
		t.Fatalf("report slice must converge on data-scope denial, got error: %v", err)
	}
	if len(engine.retrievals) != beforeRetrievals {
		t.Fatalf("revoked report slice must not call upstream retrieval, got %d new calls",
			len(engine.retrievals)-beforeRetrievals)
	}
	failedSections := 0
	for _, section := range fx.reportSections(t, draft.Revision.ID) {
		if section.Status == model.ReportSectionSucceeded || section.ContentMD != "" || section.CitationCount != 0 {
			t.Fatalf("section after revoked slice must fail closed without content: %+v", section)
		}
		if section.Status == model.ReportSectionFailed {
			failedSections++
		}
	}
	if failedSections == 0 {
		t.Fatal("revoked report slice must record at least one failed section")
	}
}
