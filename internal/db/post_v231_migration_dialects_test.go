package db

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// Migrations 232-235 are the last schema changes before v0.8: the DS-21
// attribution-source marker, the G3 knowledge tag catalogue, the DS-25/G4
// dataset attribution columns and the C2 knowledge-task retrieval evidence.
// The SQLite contracts for 232 and the backfill cases live in
// attribution_source_migration_test.go and
// knowledge_task_retrieval_migration_test.go. This file replays the deployed
// pre-migration shapes on PostgreSQL and MySQL (plus SQLite for 233-235) so
// every dialect exercises its own ALTER TABLE / AutoMigrate / backfill branch
// rather than inheriting columns from a fresh AutoMigrate of the current model.

func TestMigrationV232AttributionSourcePostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	runMigrationV232Contract(t, gdb, "postgres")
}

func TestMigrationV232AttributionSourceMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	runMigrationV232Contract(t, gdb, "mysql")
}

func runMigrationV232Contract(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	mustAutoMigrateMigrationBaseline(t, gdb, dialect)
	statements := []string{
		`CREATE TABLE rgx_knowledge_ops_event (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(64), app_type VARCHAR(32))`,
		`CREATE TABLE rgx_cost_metric (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(64), scenario VARCHAR(32))`,
		`CREATE TABLE rgx_metering_intent (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(64), scenario VARCHAR(32))`,
		`CREATE TABLE rgx_quota_usage (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(64), key_id VARCHAR(64))`,
		`CREATE TABLE rgx_answer_authorization_projection (id VARCHAR(64) PRIMARY KEY, principal_id VARCHAR(64))`,
		`INSERT INTO rgx_knowledge_ops_event (id, user_id, app_type) VALUES
			('e-chat','u1','chat'), ('e-search','u1','search'), ('e-agent','u1','agent'), ('e-retrieval','u1','retrieval_test')`,
		`INSERT INTO rgx_cost_metric (id, user_id, scenario) VALUES
			('c-chat','u1','chat'), ('c-search','u1','search'), ('c-agent','u1','agent'), ('c-memory','u1','memory'), ('c-empty','u1',NULL)`,
		`INSERT INTO rgx_metering_intent (id, user_id, scenario) VALUES
			('m-chat','u1','chat'), ('m-search','u1','search'), ('m-agent','u1','agent'), ('m-empty','u1',NULL)`,
		`INSERT INTO rgx_quota_usage (id, user_id, key_id) VALUES
			('q-key','u1','k1'), ('q-no-key','u1',''), ('q-null-key','u1',NULL)`,
		`INSERT INTO rgx_answer_authorization_projection (id, principal_id) VALUES ('p1','u1')`,
	}
	for _, statement := range statements {
		if err := gdb.Exec(statement).Error; err != nil {
			t.Fatalf("seed legacy schema on %s (%s): %v", dialect, statement, err)
		}
	}

	runNamedMigration(t, gdb, "attribution_source_legacy_owner_marking", dialect, true)
	assertMigrationVersionsTo(t, gdb, 232)
	for _, table := range []string{
		"rgx_knowledge_ops_event", "rgx_cost_metric", "rgx_metering_intent",
		"rgx_quota_usage", "rgx_answer_authorization_projection",
	} {
		if !dialectColumnExists(t, gdb, dialect, table, "attribution_source") {
			t.Fatalf("migration 232 missing attribution_source on %s.%s (%s)", table, dialect, dialect)
		}
	}

	assertSource := func(table, id, want string) {
		t.Helper()
		var got string
		if err := gdb.Raw("SELECT attribution_source FROM "+table+" WHERE id = ?", id).Scan(&got).Error; err != nil {
			t.Fatalf("read source %s/%s on %s: %v", table, id, dialect, err)
		}
		if got != want {
			t.Fatalf("%s/%s attribution_source = %q on %s, want %q", table, id, got, dialect, want)
		}
	}
	assertSource("rgx_knowledge_ops_event", "e-chat", model.AttributionSourceActor)
	assertSource("rgx_knowledge_ops_event", "e-retrieval", model.AttributionSourceActor)
	assertSource("rgx_knowledge_ops_event", "e-search", model.AttributionSourceOwnerLegacy)
	assertSource("rgx_knowledge_ops_event", "e-agent", model.AttributionSourceOwnerLegacy)
	assertSource("rgx_cost_metric", "c-chat", model.AttributionSourceActor)
	assertSource("rgx_cost_metric", "c-memory", model.AttributionSourceActor)
	assertSource("rgx_cost_metric", "c-empty", model.AttributionSourceActor)
	assertSource("rgx_cost_metric", "c-search", model.AttributionSourceOwnerLegacy)
	assertSource("rgx_cost_metric", "c-agent", model.AttributionSourceOwnerLegacy)
	assertSource("rgx_metering_intent", "m-chat", model.AttributionSourceActor)
	assertSource("rgx_metering_intent", "m-empty", model.AttributionSourceActor)
	assertSource("rgx_metering_intent", "m-search", model.AttributionSourceOwnerLegacy)
	assertSource("rgx_metering_intent", "m-agent", model.AttributionSourceOwnerLegacy)
	assertSource("rgx_quota_usage", "q-key", model.AttributionSourceActor)
	assertSource("rgx_quota_usage", "q-no-key", model.AttributionSourceOwnerLegacy)
	assertSource("rgx_quota_usage", "q-null-key", model.AttributionSourceOwnerLegacy)
	assertSource("rgx_answer_authorization_projection", "p1", model.AttributionSourceOwnerLegacy)

	if err := gdb.Exec("UPDATE rgx_knowledge_ops_event SET attribution_source = 'actor' WHERE id = 'e-search'").Error; err != nil {
		t.Fatalf("mark live row on %s: %v", dialect, err)
	}
	runNamedMigration(t, gdb, "attribution_source_legacy_owner_marking", dialect, false)
	assertSource("rgx_knowledge_ops_event", "e-search", model.AttributionSourceActor)
}

func TestMigrationV233KnowledgeTagsSQLite(t *testing.T) {
	gdb := openFreshSQLite(t, "knowledge-tags-v233.db")
	runMigrationV233Contract(t, gdb, "sqlite")
}

func TestMigrationV233KnowledgeTagsPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	runMigrationV233Contract(t, gdb, "postgres")
}

func TestMigrationV233KnowledgeTagsMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	runMigrationV233Contract(t, gdb, "mysql")
}

func runMigrationV233Contract(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	mustAutoMigrateMigrationBaseline(t, gdb, dialect)
	if err := gdb.Create(&model.Permission{
		ID: "stale-permission", RoleID: model.RolePlatformAdmin,
		Action: "stale", Resource: "stale", Effect: model.PermissionEffectAllow,
	}).Error; err != nil {
		t.Fatalf("seed stale permission on %s: %v", dialect, err)
	}

	runNamedMigration(t, gdb, "knowledge_tags", dialect, true)
	assertMigrationVersionsTo(t, gdb, 233)
	for _, table := range []string{"rgx_knowledge_tag", "rgx_dataset_tag", "rgx_document_tag"} {
		if !dialectTableExists(t, gdb, dialect, table) {
			t.Fatalf("migration 233 missing table %s on %s", table, dialect)
		}
	}
	for _, index := range []struct{ table, name string }{
		{"rgx_knowledge_tag", "idx_knowledge_tag_tenant_name"},
		{"rgx_dataset_tag", "idx_dataset_tag_scope"},
		{"rgx_document_tag", "idx_document_tag_scope"},
	} {
		if dialectIndexCount(t, gdb, dialect, index.table, index.name) != 1 {
			t.Fatalf("migration 233 missing unique index %s on %s.%s (%s)", index.name, index.table, index.name, dialect)
		}
	}

	var stale int64
	if err := gdb.Model(&model.Permission{}).Where("action = ? AND resource = ?", "stale", "stale").Count(&stale).Error; err != nil {
		t.Fatalf("count stale permission on %s: %v", dialect, err)
	}
	if stale != 0 {
		t.Fatalf("migration 233 kept %d stale permission rows on %s", stale, dialect)
	}
	assertPermissionGrant(t, gdb, model.RolePlatformAdmin, "manage", "knowledge-lifecycle")
	assertPermissionGrant(t, gdb, model.RoleTenantAdmin, "manage", "knowledge-lifecycle")
	assertPermissionGrant(t, gdb, model.RolePlatformAdmin, "read-content", "knowledge-ops")
	assertPermissionGrant(t, gdb, model.RoleTenantAdmin, "read-content", "knowledge-ops")
	wantPermissions := canonicalBuiltinPermissionCount()
	var gotPermissions int64
	if err := gdb.Model(&model.Permission{}).Count(&gotPermissions).Error; err != nil {
		t.Fatalf("count permissions on %s: %v", dialect, err)
	}
	if gotPermissions != int64(wantPermissions) {
		t.Fatalf("migration 233 permission rows = %d on %s, want %d", gotPermissions, dialect, wantPermissions)
	}

	now := time.Now().UTC()
	first := model.KnowledgeTag{ID: "tag-1", TenantID: "tenant-1", Name: "ops", CreatedAt: now, UpdatedAt: now}
	if err := gdb.Create(&first).Error; err != nil {
		t.Fatalf("insert knowledge tag on %s: %v", dialect, err)
	}
	duplicate := model.KnowledgeTag{ID: "tag-2", TenantID: "tenant-1", Name: "ops", CreatedAt: now, UpdatedAt: now}
	if err := gdb.Create(&duplicate).Error; err == nil {
		t.Fatalf("duplicate knowledge tag name accepted on %s", dialect)
	}

	runNamedMigration(t, gdb, "knowledge_tags", dialect, false)
	var tags int64
	if err := gdb.Model(&model.KnowledgeTag{}).Where("tenant_id = ? AND name = ?", "tenant-1", "ops").Count(&tags).Error; err != nil {
		t.Fatalf("count knowledge tags on %s: %v", dialect, err)
	}
	if tags != 1 {
		t.Fatalf("knowledge tag count = %d after replay on %s, want 1", tags, dialect)
	}
	if err := gdb.Model(&model.Permission{}).Count(&gotPermissions).Error; err != nil {
		t.Fatalf("recount permissions on %s: %v", dialect, err)
	}
	if gotPermissions != int64(wantPermissions) {
		t.Fatalf("replayed migration 233 permission rows = %d on %s, want %d", gotPermissions, dialect, wantPermissions)
	}
}

func TestMigrationV234KnowledgeOpsDatasetAttributionSQLite(t *testing.T) {
	gdb := openFreshSQLite(t, "knowledge-ops-attribution-v234.db")
	runMigrationV234Contract(t, gdb, "sqlite")
}

func TestMigrationV234KnowledgeOpsDatasetAttributionPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	runMigrationV234Contract(t, gdb, "postgres")
}

func TestMigrationV234KnowledgeOpsDatasetAttributionMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	runMigrationV234Contract(t, gdb, "mysql")
}

func runMigrationV234Contract(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	mustAutoMigrateMigrationBaseline(t, gdb, dialect)
	if err := gdb.Exec(`CREATE TABLE rgx_knowledge_ops_event (id VARCHAR(64) PRIMARY KEY, request_id VARCHAR(64), updated_at TIMESTAMP NULL DEFAULT NULL)`).Error; err != nil {
		t.Fatalf("create pre-v234 knowledge ops table on %s: %v", dialect, err)
	}
	if err := gdb.Exec(`INSERT INTO rgx_knowledge_ops_event (id, request_id) VALUES ('legacy-row', 'req-1')`).Error; err != nil {
		t.Fatalf("seed pre-v234 knowledge ops row on %s: %v", dialect, err)
	}

	runNamedMigration(t, gdb, "knowledge_ops_dataset_attribution", dialect, true)
	assertMigrationVersionsTo(t, gdb, 234)
	for _, column := range []string{
		"configured_dataset_ids_json", "requested_dataset_ids_json",
		"retrieved_dataset_ids_json", "cited_dataset_ids_json",
		"retrieved_attribution_completeness", "cited_attribution_completeness",
		"attribution_completeness",
	} {
		if !dialectColumnExists(t, gdb, dialect, "rgx_knowledge_ops_event", column) {
			t.Fatalf("migration 234 missing column %s on rgx_knowledge_ops_event (%s)", column, dialect)
		}
	}
	assertCompleteness := func(id, column, want string) {
		t.Helper()
		var got string
		if err := gdb.Raw("SELECT "+column+" FROM rgx_knowledge_ops_event WHERE id = ?", id).Scan(&got).Error; err != nil {
			t.Fatalf("read %s for %s on %s: %v", column, id, dialect, err)
		}
		if got != want {
			t.Fatalf("%s/%s = %q on %s, want %q", id, column, got, dialect, want)
		}
	}
	assertCompleteness("legacy-row", "retrieved_attribution_completeness", model.AttributionCompletenessUnknown)
	assertCompleteness("legacy-row", "cited_attribution_completeness", model.AttributionCompletenessUnknown)
	assertCompleteness("legacy-row", "attribution_completeness", model.AttributionCompletenessUnknown)

	if err := gdb.Exec(`INSERT INTO rgx_knowledge_ops_event (id, request_id, attribution_completeness) VALUES ('empty-row', 'req-2', '')`).Error; err != nil {
		t.Fatalf("seed empty attribution row on %s: %v", dialect, err)
	}
	if err := gdb.Exec(`UPDATE rgx_knowledge_ops_event SET attribution_completeness = 'complete' WHERE id = 'legacy-row'`).Error; err != nil {
		t.Fatalf("mark explicit completeness on %s: %v", dialect, err)
	}
	runNamedMigration(t, gdb, "knowledge_ops_dataset_attribution", dialect, false)
	assertCompleteness("empty-row", "attribution_completeness", model.AttributionCompletenessUnknown)
	assertCompleteness("legacy-row", "attribution_completeness", "complete")
}

func TestMigrationV235KnowledgeTaskRetrievalEvidenceSQLite(t *testing.T) {
	gdb := openFreshSQLite(t, "knowledge-task-retrieval-v235.db")
	runMigrationV235Contract(t, gdb, "sqlite")
}

func TestMigrationV235KnowledgeTaskRetrievalEvidencePostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	runMigrationV235Contract(t, gdb, "postgres")
}

func TestMigrationV235KnowledgeTaskRetrievalEvidenceMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	runMigrationV235Contract(t, gdb, "mysql")
}

func runMigrationV235Contract(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	mustAutoMigrateMigrationBaseline(t, gdb, dialect)
	if err := gdb.Exec(`CREATE TABLE rgx_knowledge_task (
		id VARCHAR(64) PRIMARY KEY,
		regression_eval_set_id VARCHAR(64) NULL,
		regression_eval_case_id VARCHAR(64) NULL,
		updated_at TIMESTAMP NULL DEFAULT NULL
	)`).Error; err != nil {
		t.Fatalf("create pre-v235 knowledge task table on %s: %v", dialect, err)
	}
	if err := gdb.Exec(`INSERT INTO rgx_knowledge_task (id, regression_eval_set_id, regression_eval_case_id) VALUES
		('task-eval', 'set-1', NULL),
		('task-case', NULL, 'case-1'),
		('task-plain', NULL, NULL)`).Error; err != nil {
		t.Fatalf("seed pre-v235 knowledge tasks on %s: %v", dialect, err)
	}

	runNamedMigration(t, gdb, "knowledge_task_retrieval_evidence", dialect, true)
	assertMigrationVersionsTo(t, gdb, 235)
	for _, column := range []string{"regression_mode", "regression_evidence_json", "regression_verified_at"} {
		if !dialectColumnExists(t, gdb, dialect, "rgx_knowledge_task", column) {
			t.Fatalf("migration 235 missing column %s on rgx_knowledge_task (%s)", column, dialect)
		}
	}
	assertTaskMode := func(id, want string) {
		t.Helper()
		var got string
		if err := gdb.Raw("SELECT regression_mode FROM rgx_knowledge_task WHERE id = ?", id).Scan(&got).Error; err != nil {
			t.Fatalf("read regression_mode for %s on %s: %v", id, dialect, err)
		}
		if got != want {
			t.Fatalf("knowledge task %s regression_mode = %q on %s, want %q", id, got, dialect, want)
		}
	}
	assertTaskMode("task-eval", model.KnowledgeTaskRegressionModeEval)
	assertTaskMode("task-case", model.KnowledgeTaskRegressionModeEval)
	assertTaskMode("task-plain", "")
	for _, id := range []string{"task-eval", "task-case", "task-plain"} {
		var evidence string
		if err := gdb.Raw("SELECT regression_evidence_json FROM rgx_knowledge_task WHERE id = ?", id).Scan(&evidence).Error; err != nil {
			t.Fatalf("read regression_evidence_json for %s on %s: %v", id, dialect, err)
		}
		if evidence != "" {
			t.Fatalf("knowledge task %s regression_evidence_json = %q on %s, want empty", id, evidence, dialect)
		}
	}

	if err := gdb.Exec(`UPDATE rgx_knowledge_task SET regression_mode = ? WHERE id = 'task-eval'`, model.KnowledgeTaskRegressionModeRetrievalTest).Error; err != nil {
		t.Fatalf("mark retrieval-test task on %s: %v", dialect, err)
	}
	runNamedMigration(t, gdb, "knowledge_task_retrieval_evidence", dialect, false)
	assertTaskMode("task-eval", model.KnowledgeTaskRegressionModeRetrievalTest)
	assertTaskMode("task-case", model.KnowledgeTaskRegressionModeEval)
	assertTaskMode("task-plain", "")
}

func mustAutoMigrateMigrationBaseline(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	if err := gdb.AutoMigrate(&model.SchemaVersion{}, &model.Permission{}); err != nil {
		t.Fatalf("create migration baseline on %s: %v", dialect, err)
	}
}

func canonicalBuiltinPermissionCount() int {
	type key struct{ role, action, resource string }
	seen := map[key]struct{}{}
	for _, p := range BuiltinPermissionMatrix() {
		seen[key{role: p.Role, action: p.Action, resource: p.Resource}] = struct{}{}
	}
	return len(seen)
}
