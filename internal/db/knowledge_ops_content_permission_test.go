package db

import (
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV226KnowledgeOpsContentPermission(t *testing.T) {
	gdb := openMigratedSQLite(t, "knowledge-ops-content-permission.db")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	wanted := map[string]int64{
		model.RolePlatformAdmin: 1,
		model.RoleTenantAdmin:   1,
		model.RoleOperator:      0,
		model.RoleBusinessUser:  0,
		model.RoleViewer:        0,
		model.RoleTeamAdmin:     0,
	}
	for role, want := range wanted {
		var n int64
		if err := gdb.Table("rgx_permission").
			Where("role_id = ? AND action = ? AND resource = ?", role, "read-content", "knowledge-ops").
			Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("role %s read-content:knowledge-ops grants = %d, want %d", role, n, want)
		}
	}
}
