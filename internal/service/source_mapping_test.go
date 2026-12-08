package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// pageProvider answers with one page of two stable rows, so a mapping change is the
// only thing that can make a later run see a different revision.
type pageProvider struct{ calls int }

func (p *pageProvider) Type() string                      { return "page-provider" }
func (p *pageProvider) ValidateSpec(map[string]any) error { return nil }
func (p *pageProvider) Test(context.Context, map[string]any, map[string]string) error {
	return nil
}

func (p *pageProvider) List(_ context.Context, _ map[string]any, _ map[string]string, token string) ([]connectorpkg.Entry, string, error) {
	if token != "" {
		return nil, "", nil
	}
	p.calls++
	return []connectorpkg.Entry{
		{Key: "id=1.md", Size: 3, Revision: "r1", Kind: "record"},
		{Key: "id=2.md", Size: 3, Revision: "r2", Kind: "record"},
	}, "", nil
}

func (p *pageProvider) Download(_ context.Context, _ map[string]any, _ map[string]string, key string) ([]byte, error) {
	return []byte("row " + key), nil
}

// TestMappingSaveRefusesAnUnopenKnowledgeModel pins doc/306 §11.3's refusal: the
// column reserves other models, the API does not accept them, and the difference
// matters because a stored `sheet` mapping would render as `row` while looking
// configured.
func TestMappingSaveRefusesAnUnopenKnowledgeModel(t *testing.T) {
	svc := newScanBatchTestService(t)
	seedScanBatchDataset(t, svc, "tenant-map", "ds-map")
	c := &model.Connector{
		ID: "conn-map", TenantID: "tenant-map", Name: "map",
		Provider: "page-provider", AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-map", SourceOwnershipKey: "map:tenant",
		SpecJSON:     `{"table":"kb_articles"}`,
		ScheduleKind: model.ConnectorScheduleManual, Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}
	_, _, err := svc.SaveConnectorMapping(context.Background(), true, nil, c.ID, SourceMappingInput{
		ObjectName: "kb_articles", KnowledgeModel: "sheet",
	})
	if err == nil || !strings.Contains(err.Error(), "not open") {
		t.Fatalf("knowledge_model=sheet must be refused by name, got %v", err)
	}
	if _, _, err := svc.SaveConnectorMapping(context.Background(), true, nil, c.ID, SourceMappingInput{
		ObjectName: "kb_links",
	}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a mapping for another object must be refused, got %v", err)
	}
	saved, changed, err := svc.SaveConnectorMapping(context.Background(), true, nil, c.ID, SourceMappingInput{
		ObjectName: "kb_articles", PrimaryKey: []string{"id"}, KnowledgeModel: "row",
	})
	if err != nil {
		t.Fatalf("save mapping: %v", err)
	}
	if !changed || saved.MappingVersion != 1 {
		t.Fatalf("first save = changed:%v version:%d, want true/1", changed, saved.MappingVersion)
	}
	if !saved.StableIdentity {
		t.Fatal("a mapping with a primary key must be marked stable_identity")
	}
	// Saving the identical form again is not a re-publish: the version, and therefore
	// every document's revision, must stay put.
	again, changedAgain, err := svc.SaveConnectorMapping(context.Background(), true, nil, c.ID, SourceMappingInput{
		ObjectName: "kb_articles", PrimaryKey: []string{"id"}, KnowledgeModel: "row",
	})
	if err != nil {
		t.Fatalf("re-save: %v", err)
	}
	if changedAgain || again.MappingVersion != 1 {
		t.Fatalf("an unchanged re-save bumped the version: changed:%v version:%d", changedAgain, again.MappingVersion)
	}
}

// settleMappingLedger stands in for the parsing worker. A scan hands the engine a
// revision and leaves its ledger row `parsing` until the parse answers; until that
// answer arrives, connector.go deliberately treats the revision as owned and will
// not upload a second one (the engine would refuse it with 409/40298 anyway).
//
// Every test that wants *two* renderings of the same row has to let the first one
// land, or it is testing the in-flight branch instead of the branch it names. That
// branch has its own test (`TestSyncConnectorOnceCountsInFlightRevisionsAsParsing`),
// so nothing is being papered over here.
func settleMappingLedger(t *testing.T, svc *Service, tenantID, datasetID string) {
	t.Helper()
	rows, err := svc.Store.ListIncrementalLedger(context.Background(), tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	for i := range rows {
		row := &rows[i]
		if row.State != model.IncrementalStateParsing {
			continue
		}
		now := time.Now().UTC()
		row.State = model.IncrementalStateActive
		row.VerifiedAt = &now
		if err := svc.Store.UpdateIncrementalLedger(context.Background(), row); err != nil {
			t.Fatalf("settle ledger %s: %v", row.SourceKey, err)
		}
	}
}

// TestMappingVersionBumpRepublishesEveryRow is the criterion doc/409 T09 asks for:
// bumping `mapping_version` must produce new revisions, so the next scan re-renders
// the table instead of answering "unchanged" for content nobody has seen.
func TestMappingVersionBumpRepublishesEveryRow(t *testing.T) {
	svc := newScanBatchTestService(t)
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.connectorRegistry.Register(func() connectorpkg.Provider { return &pageProvider{} }, connectorpkg.Meta{
		Type: "page-provider", Label: "page",
	})
	seedScanBatchDataset(t, svc, "tenant-bump", "ds-bump")
	c := &model.Connector{
		ID: "conn-bump", TenantID: "tenant-bump", Name: "bump",
		Provider: "page-provider", AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: "ds-bump", SourceOwnershipKey: "bump:tenant",
		SpecJSON:     `{"table":"kb_articles"}`,
		CursorJSON:   "{}",
		ScheduleKind: model.ConnectorScheduleManual, Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}
	if _, _, err := svc.SaveConnectorMapping(context.Background(), true, nil, c.ID, SourceMappingInput{
		ObjectName: "kb_articles", PrimaryKey: []string{"id"},
	}); err != nil {
		t.Fatalf("save mapping: %v", err)
	}
	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if stats.Added != 2 {
		t.Fatalf("first sync added = %d, want 2", stats.Added)
	}
	// The engine answered the first revision. Without this the bump below would be
	// refused as "already in flight", which is a different contract.
	settleMappingLedger(t, svc, c.TenantID, c.TargetDatasetID)
	// Same source, nothing edited: the mapping tag is stable, so nothing changes.
	persisted, _ := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	stats, err = svc.syncConnectorOnce(context.Background(), persisted)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if stats.Added != 0 || stats.Changed != 0 || stats.Unchanged != 2 {
		t.Fatalf("an unchanged mapping moved the cursor: %+v", stats)
	}
	// A content-columns edit is a different rendering of the same rows.
	if _, changed, err := svc.SaveConnectorMapping(context.Background(), true, nil, c.ID, SourceMappingInput{
		ObjectName: "kb_articles", PrimaryKey: []string{"id"}, ContentColumns: []string{"title"},
	}); err != nil || !changed {
		t.Fatalf("editing the field set must bump the mapping version: changed=%v err=%v", changed, err)
	}
	persisted, _ = svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	stats, err = svc.syncConnectorOnce(context.Background(), persisted)
	if err != nil {
		t.Fatalf("third sync: %v", err)
	}
	if stats.Changed != 2 || stats.Unchanged != 0 {
		t.Fatalf("a mapping bump did not produce new revisions: %+v", stats)
	}
	// The tag has to be *stored*, not only folded into the cursor: it is half of the
	// revision identity, so a row that forgets it makes the next identical scan look
	// changed forever (re-publishing on every run is the same defect as publishing
	// never).
	mapping, err := svc.Store.GetSourceMapping(context.Background(), c.TenantID, c.ID, "kb_articles")
	if err != nil || mapping == nil {
		t.Fatalf("read mapping: %v %v", mapping, err)
	}
	ledger, err := svc.Store.GetIncrementalLedger(context.Background(), c.TenantID, c.TargetDatasetID, connectorSourceKey(c, "id=1.md"))
	if err != nil || ledger == nil {
		t.Fatalf("read ledger: %v %v", ledger, err)
	}
	if ledger.MappingTag != mapping.RevisionTag() {
		t.Fatalf("ledger mapping tag = %q, want %q", ledger.MappingTag, mapping.RevisionTag())
	}
}
