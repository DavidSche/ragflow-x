package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// datasetNames returns the names of a dataset summary list for assertions.
func datasetNames(items []DatasetSummary) []string {
	out := make([]string, 0, len(items))
	for _, d := range items {
		out = append(out, d.Name)
	}
	return out
}

// TestDatasetListFilterNotPollutedByCache is a regression test for the P1
// cache bug: DatasetList used to memoize results under a tenant-only key while
// applying the name filter inside the loader, so two different filtered
// requests in the same tenant within the TTL returned the first request's
// rows. Filtered requests must now bypass the shared cache entirely.
func TestDatasetListFilterNotPollutedByCache(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	tb, err := svc.CreateTenant(ctx, "TenantB")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []model.DatasetLink{
		{ID: "d1", TenantID: ta.ID, RAGFlowDatasetID: "r1", Name: "alpha"},
		{ID: "d2", TenantID: ta.ID, RAGFlowDatasetID: "r2", Name: "beta"},
		{ID: "d3", TenantID: tb.ID, RAGFlowDatasetID: "r3", Name: "gamma"},
	} {
		if err := svc.Store.CreateDatasetLink(ctx, &d); err != nil {
			t.Fatalf("create dataset link %s: %v", d.ID, err)
		}
	}

	byName := func(filter repository.DatasetFilter) []string {
		items, err := svc.ListDatasets(ctx, ta.ID, filter)
		if err != nil {
			t.Fatalf("list datasets: %v", err)
		}
		return datasetNames(items)
	}

	// Populate the unfiltered cache first on purpose.
	all := byName(repository.DatasetFilter{})
	if len(all) != 2 {
		t.Fatalf("expected 2 tenant datasets, got %v", all)
	}

	// A filtered request must not be served the unfiltered cached rows.
	beta := byName(repository.DatasetFilter{Name: "beta"})
	if len(beta) != 1 || beta[0] != "beta" {
		t.Fatalf("filtered (beta) result polluted by cache: got %v", beta)
	}
	alpha := byName(repository.DatasetFilter{Name: "alpha"})
	if len(alpha) != 1 || alpha[0] != "alpha" {
		t.Fatalf("filtered (alpha) result polluted by cache: got %v", alpha)
	}

	// Unfiltered still returns the full tenant set.
	again := byName(repository.DatasetFilter{})
	if len(again) != 2 {
		t.Fatalf("unfiltered result changed after filtered calls: got %v", again)
	}

	// Cross-tenant list applies tenant_id without leaking.
	items, err := svc.ListAllDatasets(ctx, repository.DatasetFilter{TenantID: tb.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Name != "gamma" {
		t.Fatalf("cross-tenant tenant_id filter: got %v", datasetNames(items))
	}
}

// TestListAllDatasetsCacheKeyTracksDataScopePolicyVersion covers C-09 for the
// cross-tenant list: the shared "all" cache entry must not survive an active
// tenant policy activation or a policy version bump, because the handler
// filters those cached rows per actor and policy.
func TestListAllDatasetsCacheKeyTracksDataScopePolicyVersion(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Cache Key Tenant")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "cache-key-ds", TenantID: tenant.ID, RAGFlowDatasetID: "cache-key-rag", Name: "policy dataset",
	}); err != nil {
		t.Fatalf("create dataset link: %v", err)
	}
	names := func() []string {
		t.Helper()
		items, listErr := svc.ListAllDatasets(ctx, repository.DatasetFilter{})
		if listErr != nil {
			t.Fatalf("list all datasets: %v", listErr)
		}
		return datasetNames(items)
	}
	contains := func(values []string, target string) bool {
		for _, value := range values {
			if value == target {
				return true
			}
		}
		return false
	}
	seedStale := func(key string) {
		t.Helper()
		svc.dsCacheMu.Lock()
		svc.dsCache[key] = dsCacheEntry{
			items: []DatasetSummary{{ID: "stale", Name: "stale-cache-entry"}},
			at:    time.Now(),
		}
		svc.dsCacheMu.Unlock()
	}
	hasCacheKey := func(key string) bool {
		svc.dsCacheMu.Lock()
		defer svc.dsCacheMu.Unlock()
		_, ok := svc.dsCache[key]
		return ok
	}

	if got := names(); !contains(got, "policy dataset") {
		t.Fatalf("initial cross-tenant list = %v, want real dataset", got)
	}
	seedStale("all")

	now := time.Now().UTC()
	if err := svc.Store.CreateDataScopeState(ctx, &model.DataScopeState{
		TenantID: tenant.ID, PolicyVersion: 1, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
		ActivatedAt: now, Mode: model.DataScopeModeEnforcing, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("activate DataScope state: %v", err)
	}
	if got := names(); !contains(got, "policy dataset") || contains(got, "stale-cache-entry") {
		t.Fatalf("active DataScope reused stale all cache: %v", got)
	}
	keyV1 := "all:ds-" + tenant.ID + "=1:" + model.DataScopePolicySchemaVersion
	if !hasCacheKey(keyV1) {
		t.Fatalf("expected policy-versioned cache key %q", keyV1)
	}
	seedStale(keyV1)

	if _, err := svc.Store.BumpDataScopePolicyVersion(ctx, tenant.ID, 1); err != nil {
		t.Fatalf("bump policy version: %v", err)
	}
	if got := names(); !contains(got, "policy dataset") || contains(got, "stale-cache-entry") {
		t.Fatalf("policy version bump reused prior cache key: %v", got)
	}
	keyV2 := "all:ds-" + tenant.ID + "=2:" + model.DataScopePolicySchemaVersion
	if !hasCacheKey(keyV2) {
		t.Fatalf("expected bumped policy-versioned cache key %q", keyV2)
	}
}
