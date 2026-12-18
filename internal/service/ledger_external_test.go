package service

import (
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func TestLedgerExternalReportClassifiesOutsideDocumentsWithoutWriting(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	links, err := svc.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenant.ID})
	if err != nil {
		t.Fatalf("list dataset links: %v", err)
	}
	var engineDatasetID string
	for _, link := range links {
		if link.ID == dataset.ID {
			engineDatasetID = link.RAGFlowDatasetID
		}
	}
	if engineDatasetID == "" {
		t.Fatal("fixture dataset has no engine dataset id")
	}
	mock := svc.RAGFlow.(*ragflow.Mock)

	const deletedConnector = "connector-deleted"
	const liveConnector = "connector-live"
	for _, connector := range []model.Connector{
		{
			ID: deletedConnector, TenantID: tenant.ID, Name: "deleted binding",
			Provider: model.ConnectorProviderPostgreSQL, AdapterKind: model.ConnectorAdapterNative,
			TargetDatasetID: dataset.ID, SourceOwnershipKey: "ownership-deleted",
			SpecJSON: "{}", ScheduleKind: model.ConnectorScheduleManual,
			Enabled: true, Status: model.ConnectorStatusIdle,
		},
		{
			ID: liveConnector, TenantID: tenant.ID, Name: "live binding",
			Provider: model.ConnectorProviderPostgreSQL, AdapterKind: model.ConnectorAdapterNative,
			TargetDatasetID: dataset.ID, SourceOwnershipKey: "ownership-live",
			SpecJSON: "{}", ScheduleKind: model.ConnectorScheduleManual,
			Enabled: true, Status: model.ConnectorStatusIdle,
		},
	} {
		if err := svc.Store.CreateConnector(ctx, &connector); err != nil {
			t.Fatalf("create connector %s: %v", connector.ID, err)
		}
	}
	if _, err := svc.Store.DeleteConnector(ctx, tenant.ID, deletedConnector); err != nil {
		t.Fatalf("soft-delete connector: %v", err)
	}

	seed := func(name string) ragflow.Document {
		doc, err := mock.SeedDocument(engineDatasetID, name, []byte(name))
		if err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		return doc
	}
	tracked := seed("tracked.md")
	legacyDoc := seed("legacy.md")
	seed("deleted-source__id=1.md")
	seed("live-source__id=2(1).md")
	seed("m1-diff-probe.md")

	ledger := func(revision int64, sourceKey, name, documentID string, legacy bool) {
		row := &model.IncrementalLedger{
			ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID,
			SourceKey: sourceKey, Revision: revision, Name: name,
			ContentSHA256: strings.Repeat("a", 64), ParserPolicyHash: strings.Repeat("b", 64),
			EmbeddingRef: "embedding", RAGFlowDocumentID: documentID,
			State: model.IncrementalStateActive, Legacy: legacy,
		}
		if legacy {
			row.State = model.IncrementalStateReplaced
		}
		if err := svc.Store.CreateIncrementalLedger(ctx, row); err != nil {
			t.Fatalf("create ledger row %s: %v", sourceKey, err)
		}
	}
	ledger(1, "connector:"+liveConnector+":tracked.md", "tracked.md", tracked.ID, false)
	ledger(-1, "connector:"+liveConnector+":legacy.md", "legacy.md", legacyDoc.ID, true)

	identity := func(connectorID, baseName, logicalID string) {
		key := "connector:" + connectorID + ":" + baseName
		row := &model.SourceIdentityMap{
			ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID,
			SourceKey: key, SourceKeyHash: id.New(),
			LogicalDocumentID: logicalID, MappingOrigin: model.SourceIdentityOriginConnector,
			Confidence: model.SourceIdentityConfidenceExact, Status: model.SourceIdentityActive,
			CreatedBy: "admin",
		}
		if err := svc.Store.CreateSourceIdentityMap(ctx, row); err != nil {
			t.Fatalf("create identity %s: %v", key, err)
		}
	}
	identity(deletedConnector, "deleted-source__id=1.md", id.New())
	identity(liveConnector, "live-source__id=2.md", id.New())

	before, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("list ledger before: %v", err)
	}
	report, err := svc.ListLedgerExternalDocuments(ctx, tenant.ID)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	after, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("list ledger after: %v", err)
	}
	if len(before) != len(after) {
		t.Fatalf("read-only report changed the ledger: before=%d after=%d", len(before), len(after))
	}
	if report.Summary.ScannedDatasets != 1 || report.Summary.DatasetsWithOutside != 1 {
		t.Fatalf("unexpected dataset summary: %+v", report.Summary)
	}
	if report.Summary.OutsideDocuments != 3 || report.Summary.EngineDocuments != 5 {
		t.Fatalf("unexpected document summary: %+v", report.Summary)
	}
	if report.Summary.LedgerRows != 2 || report.Summary.LegacyRows != 1 {
		t.Fatalf("unexpected ledger summary: %+v", report.Summary)
	}
	if report.Summary.IdentityDeletedConnector != 1 || report.Summary.IdentityLiveConnector != 1 ||
		report.Summary.NoSourceIdentity != 1 || report.Summary.IdentityMatched != 2 {
		t.Fatalf("unexpected classification summary: %+v", report.Summary)
	}

	byName := map[string]LedgerExternalDocument{}
	for _, doc := range report.Datasets[0].Documents {
		byName[doc.Name] = doc
	}
	if got := byName["deleted-source__id=1.md"].Classification; got != LedgerExternalIdentityDeletedConnector {
		t.Fatalf("deleted connector identity classified as %s", got)
	}
	if got := byName["live-source__id=2(1).md"].Classification; got != LedgerExternalIdentityLiveConnector {
		t.Fatalf("live connector identity classified as %s", got)
	}
	probe := byName["m1-diff-probe.md"]
	if probe.Classification != LedgerExternalNoSourceIdentity || len(probe.IdentityIDs) != 0 || len(probe.ConnectorIDs) != 0 {
		t.Fatalf("unmatched document must be reported without identity attribution: %+v", probe)
	}
	if len(byName["deleted-source__id=1.md"].LogicalDocumentIDs) != 1 {
		t.Fatalf("identity logical document id missing: %+v", byName["deleted-source__id=1.md"])
	}

	reading := report.Datasets[0]
	connectors := map[string]LedgerExternalConnector{}
	for _, connector := range reading.Connectors {
		connectors[connector.ID] = connector
	}
	if connectors[deletedConnector].DeletedAt == nil || connectors[deletedConnector].OutsideDocuments != 1 {
		t.Fatalf("deleted connector not represented as deleted with one outside doc: %+v", connectors[deletedConnector])
	}
	if connectors[liveConnector].DeletedAt != nil || connectors[liveConnector].OutsideDocuments != 1 ||
		connectors[liveConnector].IdentityRows != 1 {
		t.Fatalf("live connector distribution wrong: %+v", connectors[liveConnector])
	}
}
