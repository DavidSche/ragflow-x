package db

import (
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV220KnowledgeLifecycleSchema(t *testing.T) {
	gdb := openMigratedSQLite(t, "lifecycle-schema.db")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	for _, table := range []any{
		&model.AssetDependency{}, &model.KnowledgeChangeCase{},
		&model.ChangeImpactItem{}, &model.RetrievalControl{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("missing lifecycle table %T", table)
		}
	}
	for _, idx := range []string{
		"uk_rgx_asset_dependency", "idx_rgx_asset_dependency_target",
		"uk_rgx_kcc_open", "uk_rgx_kcc_idempotency", "uk_rgx_rc_tenant_seq",
	} {
		var n int64
		if err := gdb.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing", idx)
		}
	}
	for _, trg := range []string{
		"trg_rgx_asset_dependency_guard_insert",
		"trg_rgx_knowledge_change_case_guard_insert",
		"trg_rgx_change_impact_item_guard_insert",
		"trg_rgx_retrieval_control_guard_insert",
	} {
		var n int64
		if err := gdb.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name=?", trg).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("trigger %s missing", trg)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := gdb.Exec(`INSERT INTO rgx_knowledge_change_case
		(id, tenant_id, asset_type, asset_id, change_type, state, open_marker, impact_level,
		 impact_index_status, impact_index_reasons_json, created_by, updated_by, row_version, created_at, updated_at)
		VALUES ('c1', 't1', 'dataset', 'd1', 'update', 'detected', 'open', 'unknown', 'not_built', '[]', 'u1', 'u1', 1, ?, ?)`, now, now).Error; err != nil {
		t.Fatalf("valid case insert: %v", err)
	}
	err := gdb.Exec(`INSERT INTO rgx_knowledge_change_case
		(id, tenant_id, asset_type, asset_id, change_type, state, open_marker, impact_level,
		 impact_index_status, impact_index_reasons_json, created_by, updated_by, row_version, created_at, updated_at)
		VALUES ('c2', 't1', 'dataset', 'd2', 'update', 'bogus', 'open', 'unknown', 'not_built', '[]', 'u1', 'u1', 1, ?, ?)`, now, now).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_knowledge_change_case_guard_insert") {
		t.Fatalf("invalid state expected guard trigger, got %v", err)
	}
	err = gdb.Exec(`INSERT INTO rgx_knowledge_change_case
		(id, tenant_id, asset_type, asset_id, change_type, state, close_reason, open_marker, impact_level,
		 impact_index_status, impact_index_reasons_json, created_by, updated_by, row_version, created_at, updated_at)
		VALUES ('c3', 't1', 'dataset', 'd3', 'update', 'published', 'withdrawn', NULL, 'unknown', 'not_built', '[]', 'u1', 'u1', 1, ?, ?)`, now, now).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_knowledge_change_case_guard_insert") {
		t.Fatalf("invalid close_reason expected guard trigger, got %v", err)
	}
}

func TestMigrationV220KnowledgeLifecycleSchemaPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate postgres: %v", err)
	}
	assertMigrationV220Schema(t, gdb, "postgres")
}

func TestMigrationV220KnowledgeLifecycleSchemaMySQL(t *testing.T) {
	gdb := openMySQLKnowledgeGovernanceBaseline(t)
	runMigration219(t, gdb)
	m, ok := migrationByName("knowledge_lifecycle")
	if !ok || m.Version != 220 {
		t.Fatal("migration 220 knowledge_lifecycle not registered")
	}
	if err := m.Migrate(gdb); err != nil {
		t.Fatalf("apply migration 220: %v", err)
	}
	assertMigrationV220Schema(t, gdb, "mysql")
}

func assertMigrationV220Schema(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	for _, table := range []any{
		&model.AssetDependency{}, &model.KnowledgeChangeCase{},
		&model.ChangeImpactItem{}, &model.RetrievalControl{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("%s missing lifecycle table %T", dialect, table)
		}
	}
	var n int64
	if dialect == "postgres" {
		idx := "uk_rgx_kcc_open"
		if err := gdb.Raw("SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = ?", idx).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
	} else {
		if err := gdb.Raw("SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics WHERE table_schema = DATABASE() AND index_name = ?", "uk_rgx_kcc_open").Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
	}
	if n != 1 {
		t.Fatalf("%s index uk_rgx_kcc_open missing (count=%d)", dialect, n)
	}
}

func TestMigrationV220KnowledgeLifecycleConstraintsRegistered(t *testing.T) {
	checks := knowledgeLifecycleChecks()
	if len(checks) < 10 {
		t.Fatalf("expected lifecycle constraints, got %d", len(checks))
	}
	for _, c := range checks {
		if c.name == "" || c.table == "" || strings.TrimSpace(c.condition) == "" {
			t.Fatalf("malformed constraint %+v", c)
		}
	}
}
