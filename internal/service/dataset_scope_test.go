package service

import (
	"context"
	"encoding/csv"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

type datasetPushdownStore struct {
	repository.Store
	tenantFilter  repository.DatasetFilter
	scopeFilter   repository.DatasetFilter
	pageFilter    repository.DatasetFilter
	allFilter     repository.DatasetFilter
	tenantCalls   int
	scopeCalls    int
	pageCalls     int
	allCalls      int
	scopeFiltered bool
}

func (s *datasetPushdownStore) ListByTenant(ctx context.Context, tenantID string, filter repository.DatasetFilter) ([]model.DatasetLink, error) {
	s.tenantFilter = filter
	s.tenantCalls++
	return s.Store.ListByTenant(ctx, tenantID, filter)
}

func (s *datasetPushdownStore) ListDatasetLinksForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.DatasetFilter,
) ([]model.DatasetLink, error) {
	s.scopeFilter = filter
	s.scopeCalls++
	s.scopeFiltered = scopeAll
	return s.Store.ListDatasetLinksForScope(ctx, scopeAll, tenantIDs, filter)
}

func (s *datasetPushdownStore) ListDatasetLinksForScopePage(
	ctx context.Context, scopeAll bool, tenantIDs []string, filter repository.DatasetFilter, page, pageSize int,
) ([]model.DatasetLink, int64, error) {
	s.pageFilter = filter
	s.pageCalls++
	return s.Store.ListDatasetLinksForScopePage(ctx, scopeAll, tenantIDs, filter, page, pageSize)
}

func (s *datasetPushdownStore) ListAllDatasetLinks(ctx context.Context, filter repository.DatasetFilter) ([]model.DatasetLink, error) {
	s.allFilter = filter
	s.allCalls++
	return s.Store.ListAllDatasetLinks(ctx, filter)
}

// TestDatasetListAndExportPushDataScopeBeforeQuery covers the C-22 pushdown
// for dataset list/export: the actor's visible dataset ids must reach the
// repository filter (and therefore SQL COUNT/LIMIT) instead of projecting the
// whole tenant first and filtering rows in Go. Actorless internal callers keep
// the legacy tenant-wide query.
func TestDatasetListAndExportPushDataScopeBeforeQuery(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	compat, err := svc.CreateTenant(ctx, "Compat Tenant")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-compat-1", TenantID: compat.ID, RAGFlowDatasetID: "rag-compat-1", Name: "compat-kb",
	}); err != nil {
		t.Fatal(err)
	}
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)

	rec := &datasetPushdownStore{Store: svc.Store}
	svc.Store = rec
	scope := TenantScope{
		Kind: TenantScopeCurrent, ActorTenantID: tenantID,
		TargetTenantID: tenantID, AllowedTenantIDs: []string{tenantID},
	}

	// Governance-scope list path: the visibility predicate is pushed into the
	// repository filter before loading summaries.
	items, err := svc.ListDatasetsForScope(ctx, scope, repository.DatasetFilter{}, actorID)
	if err != nil {
		t.Fatalf("list datasets for scope: %v", err)
	}
	if len(items) != 1 || items[0].ID != "link-biz-1" {
		t.Fatalf("scoped list = %+v, want only link-biz-1", items)
	}
	if !rec.scopeFilter.RestrictDatasetIDs || len(rec.scopeFilter.DatasetIDs) != 1 || rec.scopeFilter.DatasetIDs[0] != "link-biz-1" {
		t.Fatalf("scope pushdown filter = %+v, want explicit [link-biz-1]", rec.scopeFilter)
	}
	if rec.scopeCalls != 1 {
		t.Fatalf("scope list store calls = %d, want 1", rec.scopeCalls)
	}

	// Current-tenant list path: actor-scoped call is filtered and bypasses the
	// unfiltered cache; the actorless internal call keeps all tenant rows.
	items, err = svc.ListDatasets(ctx, tenantID, repository.DatasetFilter{}, actorID)
	if err != nil {
		t.Fatalf("list datasets for actor: %v", err)
	}
	if len(items) != 1 || items[0].ID != "link-biz-1" {
		t.Fatalf("actor list = %+v, want only link-biz-1", items)
	}
	if !rec.tenantFilter.RestrictDatasetIDs || len(rec.tenantFilter.DatasetIDs) != 1 || rec.tenantFilter.DatasetIDs[0] != "link-biz-1" {
		t.Fatalf("tenant pushdown filter = %+v, want explicit [link-biz-1]", rec.tenantFilter)
	}
	allTenant, err := svc.ListDatasets(ctx, tenantID, repository.DatasetFilter{})
	if err != nil {
		t.Fatalf("list tenant datasets actorless: %v", err)
	}
	if len(allTenant) != 2 || rec.tenantFilter.RestrictDatasetIDs {
		t.Fatalf("actorless list = %+v filter=%+v, want two rows and no restriction", allTenant, rec.tenantFilter)
	}
	beforeCalls := rec.tenantCalls
	items, err = svc.ListDatasets(ctx, tenantID, repository.DatasetFilter{}, actorID)
	if err != nil || len(items) != 1 || items[0].ID != "link-biz-1" {
		t.Fatalf("post-cache actor list = %+v err=%v, want only link-biz-1", items, err)
	}
	if rec.tenantCalls != beforeCalls+1 {
		t.Fatalf("actor-filtered list was served from shared cache: calls %d -> %d", beforeCalls, rec.tenantCalls)
	}

	// Cross-tenant list path: only the actor's visible rows survive pushdown;
	// compat-tenant rows remain visible (no state row) and the actorless cache
	// still sees all three rows.
	items, err = svc.ListAllDatasets(ctx, repository.DatasetFilter{}, actorID)
	if err != nil {
		t.Fatalf("list all datasets for actor: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("actor cross-tenant list = %+v, want 2 visible rows", items)
	}
	visible := map[string]bool{}
	for _, item := range items {
		visible[item.ID] = true
	}
	if !visible["link-biz-1"] || !visible["link-compat-1"] || visible["link-biz-2"] {
		t.Fatalf("actor cross-tenant list = %+v", items)
	}
	if !rec.allFilter.RestrictDatasetIDs || len(rec.allFilter.DatasetIDs) != 2 {
		t.Fatalf("all pushdown filter = %+v, want two explicit ids", rec.allFilter)
	}
	allRows, err := svc.ListAllDatasets(ctx, repository.DatasetFilter{})
	if err != nil || len(allRows) != 3 || rec.allFilter.RestrictDatasetIDs {
		t.Fatalf("actorless cross-tenant list = %+v err=%v filter=%+v, want 3 rows, no restriction", allRows, err, rec.allFilter)
	}
	beforeAllCalls := rec.allCalls
	items, err = svc.ListAllDatasets(ctx, repository.DatasetFilter{}, actorID)
	if err != nil || len(items) != 2 {
		t.Fatalf("post-cache actor cross-tenant list = %+v err=%v, want 2 rows", items, err)
	}
	if rec.allCalls != beforeAllCalls+1 {
		t.Fatalf("actor-filtered cross-tenant list was served from shared cache: calls %d -> %d", beforeAllCalls, rec.allCalls)
	}

	// Export path: the same restriction reaches the paged repository query so
	// COUNT/LIMIT sees only visible rows, and CSV never contains hidden ids.
	rows, data, err := svc.ExportDatasetsForActor(ctx, scope, actorID)
	if err != nil {
		t.Fatalf("export datasets: %v", err)
	}
	if rows != 1 {
		t.Fatalf("export rows = %d, want 1", rows)
	}
	if !rec.pageFilter.RestrictDatasetIDs || len(rec.pageFilter.DatasetIDs) != 1 || rec.pageFilter.DatasetIDs[0] != "link-biz-1" {
		t.Fatalf("export pushdown filter = %+v, want explicit [link-biz-1]", rec.pageFilter)
	}
	csvText := string(data)
	if !strings.Contains(csvText, "link-biz-1") || strings.Contains(csvText, "link-biz-2") {
		t.Fatalf("export CSV leaked hidden row or missed visible row: %s", csvText)
	}

	// No-grant actor: empty visible set must still be an explicit restriction
	// (zero rows), never widening back to the tenant list.
	rows, data, err = svc.ExportDatasetsForActor(ctx, scope, "no-grant-actor")
	if err != nil {
		t.Fatalf("export datasets no grant: %v", err)
	}
	if rows != 0 {
		t.Fatalf("no-grant export rows = %d, want 0", rows)
	}
	if !rec.pageFilter.RestrictDatasetIDs || len(rec.pageFilter.DatasetIDs) != 0 {
		t.Fatalf("no-grant export filter = %+v, want explicit empty restriction", rec.pageFilter)
	}
	records, err := csv.NewReader(strings.NewReader(string(data))).ReadAll()
	if err != nil || len(records) != 1 {
		t.Fatalf("no-grant CSV records = %v err=%v, want header only", records, err)
	}
}
