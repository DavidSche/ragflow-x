package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// TestE4GoldenPathAcceptance is the replayable E4 golden path (doc/develop/427
// E4 acceptance, doc/develop/432 E4-T2): the prerequisite is an installed and
// initialised instance; deployment, migration and recovery are separate drills.
//
// It drives the same service entry points the HTTP handlers call, in this order:
//
//	access local folder -> automatic registration -> modify one file ->
//	workbench impact and re-validation -> publish -> chat citation trace -> retire
//
// The in-memory RAGFlow mock is deliberate: the golden path certifies the
// product loop, not an external engine or a GPU model. A real deployment
// replaces only the provider.
func TestE4GoldenPathAcceptance(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	started := time.Now()

	tenant, err := svc.CreateTenant(ctx, "E4 Golden Path")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "e4-golden-admin", Password: "password123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDatasetWithActor(ctx, tenant.ID, admin.ID, "E4 Golden Path Dataset")
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, dataset.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link missing: %v", err)
	}
	mock := svc.RAGFlow.(*ragflow.Mock)

	// 1. Access a local directory: a manual local_folder connector is created
	// through the normal validation path and scans the folder once.
	root := t.TempDir()
	policyPath := filepath.Join(root, "policy.md")
	guidePath := filepath.Join(root, "guide.md")
	if err := os.WriteFile(policyPath, []byte("# 制度\n差旅报销须在 30 日内提交。\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(guidePath, []byte("# 作业指导\n归档前核对签字页。\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	connector, err := svc.CreateConnector(ctx, tenant.ID, ConnectorCreateInput{
		Name: "E4 local folder", Provider: model.ConnectorProviderLocalFolder,
		AdapterKind: model.ConnectorAdapterNative, TargetDatasetID: dataset.ID,
		SpecJSON: fmt.Sprintf(`{"root":%q}`, root), ScheduleKind: model.ConnectorScheduleManual,
		CreatedBy: admin.ID,
	})
	if err != nil {
		t.Fatalf("create local folder connector: %v", err)
	}
	stats, err := svc.syncConnectorOnce(ctx, connector)
	if err != nil {
		t.Fatalf("first local folder scan: %v", err)
	}
	if stats.Added != 2 || stats.Failed != 0 {
		t.Fatalf("first scan = %+v, want 2 added and 0 failed", stats)
	}

	// 2. Automatic registration: the parse-polling pass converges the ledger,
	// activates the revisions, and the source identities become logical
	// documents with one active revision each.
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync task progress after first scan: %v", err)
	}
	logicalDocs, _, err := svc.Store.ListLogicalDocuments(ctx, tenant.ID,
		repository.DocumentVersionFilter{DatasetID: dataset.ID}, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	var policyDoc *model.LogicalDocument
	for index := range logicalDocs {
		if logicalDocs[index].Name == "policy.md" {
			policyDoc = &logicalDocs[index]
		}
	}
	if policyDoc == nil {
		t.Fatalf("policy.md was not registered as a logical document: %d logical documents", len(logicalDocs))
	}
	versions, total, err := svc.Store.ListDocumentVersions(ctx, tenant.ID, policyDoc.ID, 1, 50)
	if err != nil || total == 0 {
		t.Fatalf("policy revisions missing: total=%d err=%v", total, err)
	}
	var firstActive *model.DocumentVersion
	for index := range versions {
		if versions[index].Status == model.DocumentVersionActive {
			firstActive = &versions[index]
		}
	}
	if firstActive == nil {
		t.Fatalf("policy.md has no active revision after automatic registration: %+v", versions)
	}
	ledgerRows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	activeLedger := 0
	for _, row := range ledgerRows {
		if row.State == model.IncrementalStateActive {
			activeLedger++
		}
	}
	if activeLedger != 2 {
		t.Fatalf("active incremental ledger rows = %d, want 2", activeLedger)
	}
	t.Logf("golden_source_files=2")
	t.Logf("golden_registered_documents=%d", len(logicalDocs))
	t.Logf("golden_active_ledger_sources=%d", activeLedger)

	// 3. Modify one file. The next connector scan sees the changed source and
	// uploads it as the next revision of the same logical document, waiting as a
	// draft for the governance loop.
	newPolicy := []byte("# 制度\n差旅报销须在 15 日内提交，逾期需部门负责人批准。\n")
	if err := os.WriteFile(policyPath, newPolicy, 0o700); err != nil {
		t.Fatal(err)
	}
	reloaded, err := svc.Store.GetConnector(ctx, tenant.ID, connector.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	changedStats, err := svc.syncConnectorOnce(ctx, reloaded)
	if err != nil {
		t.Fatalf("second local folder scan: %v", err)
	}
	if changedStats.Changed != 1 {
		t.Fatalf("second scan = %+v, want 1 changed", changedStats)
	}
	modified, _, err := svc.Store.ListDocumentVersions(ctx, tenant.ID, policyDoc.ID, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	var newEngineDoc *model.DocumentVersion
	for index := range modified {
		if modified[index].Version > firstActive.Version {
			newEngineDoc = &modified[index]
		}
	}
	if newEngineDoc == nil {
		t.Fatalf("modified policy revision was not registered: %+v", modified)
	}
	uploaded := &ragflow.Document{ID: newEngineDoc.RAGFlowDocumentID}
	// Seed deterministic parse output so the diff and publication gate see real
	// chunks from the provider rather than an empty parse.
	mock.SeedDocumentChunk(link.RAGFlowDatasetID, firstActive.RAGFlowDocumentID,
		"chunk-policy-old", "差旅报销须在 30 日内提交。", true)
	mock.SeedDocumentChunk(link.RAGFlowDatasetID, uploaded.ID,
		"chunk-policy-new", "差旅报销须在 15 日内提交，逾期需部门负责人批准。", true)
	t.Logf("golden_modified_revision_version=%d", newEngineDoc.Version)
	t.Logf("golden_modified_revision_draft=%t", newEngineDoc.Status == model.DocumentVersionDraft)

	// 4. Workbench impact and re-validation.
	created, err := svc.OpenKnowledgeChangeCase(ctx, tenant.ID, admin.ID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeLogicalDocument, AssetID: policyDoc.ID,
		ChangeType: model.ChangeTypeUpdate, TargetVersionID: newEngineDoc.ID,
		TargetVersionLabel: fmt.Sprintf("v%d", newEngineDoc.Version),
		IdempotencyKey:     "e4-golden-policy-update",
	})
	if err != nil {
		t.Fatalf("open change case: %v", err)
	}
	analyzed, err := svc.AnalyzeKnowledgeChangeCase(ctx, tenant.ID, admin.ID, created.ID, created.RowVersion)
	if err != nil {
		t.Fatalf("impact analysis: %v", err)
	}
	if analyzed.ImpactLevel == model.ImpactLevelUnknown {
		t.Fatalf("impact analysis left impact level unknown: %+v", analyzed)
	}
	validated, err := svc.RequestKnowledgeValidationGate(ctx, tenant.ID, admin.ID, created.ID,
		analyzed.RowVersion, "pass", "")
	if err != nil {
		t.Fatalf("validation gate: %v", err)
	}
	if validated.State != model.CaseStateApprovalPending {
		t.Fatalf("validation gate state = %q, want approval_pending", validated.State)
	}
	t.Logf("golden_impact_level=%s", analyzed.ImpactLevel)
	t.Logf("golden_validation_state=%s", validated.State)

	// 5. Publish through the lifecycle case (approval decision -> publication gate).
	ready, err := svc.DecideKnowledgeChangeApproval(ctx, tenant.ID, admin.ID, created.ID,
		validated.RowVersion, model.CaseStatePublishPending, "")
	if err != nil {
		t.Fatalf("approval decision: %v", err)
	}
	published, err := svc.ExecuteKnowledgeChangePublish(ctx, tenant.ID, admin.ID, created.ID,
		ready.RowVersion, "E4 golden path publish")
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if published.State != model.CaseStatePublished {
		t.Fatalf("publish state = %q, want published", published.State)
	}
	activeAfterPublish, err := svc.Store.GetActiveDocumentVersion(ctx, tenant.ID, policyDoc.ID)
	if err != nil || activeAfterPublish == nil || activeAfterPublish.ID != newEngineDoc.ID {
		t.Fatalf("active revision after publish = %+v, want %s", activeAfterPublish, newEngineDoc.ID)
	}
	t.Logf("golden_publish_state=%s", published.State)
	t.Logf("golden_published_version=%d", activeAfterPublish.Version)

	// 6. Chat citation trace: a chat scoped to the dataset records the engine's
	// citation payload, and the citation impact view names the published revision.
	chat, err := svc.CreateChat(ctx, tenant.ID, "E4 golden path chat", []string{dataset.ID})
	if err != nil {
		t.Fatalf("create chat: %v", err)
	}
	svc.recordCitationReferences(ctx, tenant.ID, chat.ID, "e4-golden-session", "e4-golden-request",
		[]map[string]interface{}{{
			"dataset_id":  link.RAGFlowDatasetID,
			"document_id": uploaded.ID,
			"chunk_id":    "chunk-policy-new",
			"content":     "差旅报销须在 15 日内提交，逾期需部门负责人批准。",
		}})
	refs, err := svc.ListChatReferences(ctx, tenant.ID, "", chat.ID, "e4-golden-session")
	if err != nil {
		t.Fatalf("list chat references: %v", err)
	}
	if len(refs) != 1 || refs[0].Revision != activeAfterPublish.Version {
		t.Fatalf("chat citation trace = %+v, want one reference to revision %d", refs, activeAfterPublish.Version)
	}
	impact, err := svc.InspectLogicalDocumentCitationImpact(ctx, tenant.ID, policyDoc.ID)
	if err != nil {
		t.Fatalf("inspect citation impact: %v", err)
	}
	if impact.Status != model.CitationImpactComputed || impact.Totals.Citations != 1 {
		t.Fatalf("citation impact = %+v, want computed with 1 citation", impact)
	}
	t.Logf("golden_citation_rows=%d", len(refs))
	t.Logf("golden_citation_revision=%d", refs[0].Revision)
	t.Logf("golden_citation_impact_status=%s", impact.Status)

	// 7. Retire the logical document: block retrieval, verify cleanup, confirm.
	retire, err := svc.StartKnowledgeChangeRetirement(ctx, tenant.ID, admin.ID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeLogicalDocument, AssetID: policyDoc.ID,
		SourceEventID: "e4-golden-retire", IdempotencyKey: "e4-golden-policy-retire",
	})
	if err != nil {
		t.Fatalf("start retirement: %v", err)
	}
	if retire.State != model.CaseStateRetirementPending || retire.RetirementRequestID == "" {
		t.Fatalf("retirement case = %+v", retire)
	}
	if _, err := svc.ReconcilePendingKnowledgeRetirements(ctx, tenant.ID); err != nil {
		t.Fatalf("retirement cleanup: %v", err)
	}
	confirmed, err := svc.ConfirmKnowledgeRetirement(ctx, tenant.ID, admin.ID, retire.ID, retire.RowVersion)
	if err != nil {
		t.Fatalf("confirm retirement: %v", err)
	}
	if confirmed.State != model.CaseStateRetired {
		t.Fatalf("retirement state = %q, want retired", confirmed.State)
	}
	t.Logf("golden_retirement_state=%s", confirmed.State)
	t.Logf("golden_path_elapsed_seconds=%.3f", time.Since(started).Seconds())
	if elapsed := time.Since(started); elapsed > 15*time.Minute {
		t.Fatalf("golden path took %s, exceeds the 15-minute acceptance budget", elapsed)
	}
}
