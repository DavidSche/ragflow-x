package repository

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

func newFreshnessPolicyStore(t *testing.T) *store {
	t.Helper()
	gdb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "freshness-policy.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	s := &store{DB: gdb}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// The three upsert claims this test pins are the ones a "save" can get wrong:
//
//   - a second save of the same scope updates instead of inserting, so a tenant
//     never ends up with two defaults;
//   - clearing one field back to null is stored as null (an upsert built with
//     COALESCE would silently keep the old value and the panel would keep showing
//     a promise nobody made any more);
//   - the two scope types do not shadow each other.
func TestUpsertFreshnessPolicyIsScopedAndClearsFields(t *testing.T) {
	s := newFreshnessPolicyStore(t)
	ctx := context.Background()
	sync, publish := 60, 240
	if err := s.UpsertFreshnessPolicy(ctx, &model.FreshnessPolicy{
		ID: "fp-1", TenantID: "tenant-a", ScopeType: model.FreshnessScopeTenant,
		SyncSLAMinutes: &sync, PublishSLAMinutes: &publish,
		UpdatedBy: "u-1", UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("save tenant default: %v", err)
	}
	if err := s.UpsertFreshnessPolicy(ctx, &model.FreshnessPolicy{
		ID: "fp-2", TenantID: "tenant-a", ScopeType: model.FreshnessScopeTenant,
		SyncSLAMinutes: &sync, UpdatedBy: "u-2", UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("re-save tenant default: %v", err)
	}
	rows, err := s.ListFreshnessPolicies(ctx, "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("tenant rows = %d, want 1: a re-save must not add a second default", len(rows))
	}
	if rows[0].PublishSLAMinutes != nil {
		t.Fatalf("publish_sla_minutes = %d after being cleared in the second save; a cleared field must stay cleared",
			*rows[0].PublishSLAMinutes)
	}
	if rows[0].UpdatedBy != "u-2" {
		t.Fatalf("updated_by = %q, want the second writer", rows[0].UpdatedBy)
	}

	override := model.FreshnessPolicy{
		ID: "fp-3", TenantID: "tenant-a", ScopeType: model.FreshnessScopeDataset, ScopeID: "ds-1",
		SyncSLAMinutes: &publish, UpdatedAt: time.Now().UTC(),
	}
	if err := s.UpsertFreshnessPolicy(ctx, &override); err != nil {
		t.Fatalf("save dataset override: %v", err)
	}
	tenantRow, err := s.GetFreshnessPolicy(ctx, "tenant-a", model.FreshnessScopeTenant, "")
	if err != nil || tenantRow == nil {
		t.Fatalf("tenant default disappeared after writing an override: %v", err)
	}
	datasetRow, err := s.GetFreshnessPolicy(ctx, "tenant-a", model.FreshnessScopeDataset, "ds-1")
	if err != nil || datasetRow == nil {
		t.Fatalf("dataset override not readable: %v", err)
	}
	missing, err := s.GetFreshnessPolicy(ctx, "tenant-b", model.FreshnessScopeTenant, "")
	if err != nil {
		t.Fatal(err)
	}
	if missing != nil {
		t.Fatal("another tenant's default was readable; the read is not tenant-scoped")
	}
	if _, err := s.GetFreshnessPolicy(ctx, "tenant-a", model.FreshnessScopeDataset, "ds-2"); err != nil {
		t.Fatal(err)
	}

	if removed, err := s.DeleteFreshnessPolicy(ctx, "tenant-a", model.FreshnessScopeDataset, "ds-1"); err != nil || !removed {
		t.Fatalf("delete override = %v, %v; want removed", removed, err)
	}
	if removed, err := s.DeleteFreshnessPolicy(ctx, "tenant-a", model.FreshnessScopeDataset, "ds-1"); err != nil || removed {
		t.Fatalf("second delete = %v, %v; want a no-op rather than an error", removed, err)
	}
	if again, err := s.GetFreshnessPolicy(ctx, "tenant-a", model.FreshnessScopeTenant, ""); err != nil || again == nil {
		t.Fatalf("deleting an override removed the tenant default: %v", err)
	}
}
