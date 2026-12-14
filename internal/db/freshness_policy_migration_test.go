package db

import (
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// doc/306 §11.5 G4: migration 212 creates the freshness policy table and grants
// the new `freshness-policy` resource to the two roles that own a workspace-wide
// promise. Three claims a release can silently break:
//
//   - the scope uniqueness carries the tenant, so two workspaces can each have a
//     default without colliding;
//   - a dataset that is its own tenant's default is still two rows (a tenant row
//     and a dataset row may both exist — the override is data, not a second table);
//   - `team_admin` does not get the grant: it manages the datasets it runs, not
//     the promise every dataset in the workspace inherits.
func TestFreshnessPolicyMigrationCreatesScopedTableAndGrants(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "freshness-policy.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := gdb.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}
	if latest := LatestMigrationVersion(); latest < 212 {
		t.Fatalf("latest migration = %d, want at least 212 for the freshness policy table", latest)
	}
	if !gdb.Migrator().HasTable("rgx_freshness_policy") {
		t.Fatal("rgx_freshness_policy was not created")
	}

	minutes := 60
	tenantRow := model.FreshnessPolicy{
		ID: "fp-tenant-a", TenantID: "tenant-a", ScopeType: model.FreshnessScopeTenant,
		SyncSLAMinutes: &minutes,
	}
	if err := gdb.Create(&tenantRow).Error; err != nil {
		t.Fatalf("create tenant policy: %v", err)
	}
	otherTenant := model.FreshnessPolicy{
		ID: "fp-tenant-b", TenantID: "tenant-b", ScopeType: model.FreshnessScopeTenant,
		PublishSLAMinutes: &minutes,
	}
	if err := gdb.Create(&otherTenant).Error; err != nil {
		t.Fatalf("a second tenant's default must not collide with the first: %v", err)
	}
	duplicate := model.FreshnessPolicy{
		ID: "fp-tenant-a-dup", TenantID: "tenant-a", ScopeType: model.FreshnessScopeTenant,
		CheckIntervalMinutes: &minutes,
	}
	if err := gdb.Create(&duplicate).Error; err == nil {
		t.Fatal("two tenant-scoped rows for one tenant were allowed; the unique scope index is missing")
	}

	datasetRow := model.FreshnessPolicy{
		ID: "fp-dataset-a", TenantID: "tenant-a", ScopeType: model.FreshnessScopeDataset,
		ScopeID: "ds-1", SyncSLAMinutes: &minutes,
	}
	if err := gdb.Create(&datasetRow).Error; err != nil {
		t.Fatalf("a dataset override must coexist with the tenant default: %v", err)
	}

	grants := map[string]bool{}
	var perms []model.Permission
	if err := gdb.Where("resource = ?", "freshness-policy").Find(&perms).Error; err != nil {
		t.Fatalf("read grants: %v", err)
	}
	for _, perm := range perms {
		grants[perm.RoleID+"|"+perm.Action] = true
	}
	for _, want := range []string{
		model.RolePlatformAdmin + "|read", model.RolePlatformAdmin + "|manage",
		model.RoleTenantAdmin + "|read", model.RoleTenantAdmin + "|manage",
	} {
		if !grants[want] {
			t.Fatalf("missing grant %s on freshness-policy; grants=%v", want, grants)
		}
	}
	if grants[model.RoleTeamAdmin+"|manage"] {
		t.Fatal("team_admin was granted freshness-policy:manage; it owns its datasets, not the workspace default")
	}

	if err := Migrate(gdb); err != nil {
		t.Fatalf("migration 212 must be idempotent: %v", err)
	}
	var kept int64
	if err := gdb.Model(&model.FreshnessPolicy{}).Count(&kept).Error; err != nil {
		t.Fatalf("count after re-run: %v", err)
	}
	if kept != 3 {
		t.Fatalf("re-running migrations changed the policy rows: got %d, want 3", kept)
	}
}
