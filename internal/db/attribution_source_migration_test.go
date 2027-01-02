package db

import (
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV232AttributionSourceSQLite(t *testing.T) {
	gdb := openFreshSQLiteAtVersion(t, "attribution-source-v232.db", 231)
	if err := MigrateTo(gdb, 231); err != nil {
		t.Fatalf("migrate to 231: %v", err)
	}
	// Fresh schemas may already carry the columns because earlier AutoMigrate
	// steps use the current model; the backfill test below covers the
	// deployed-v231 ALTER TABLE ADD COLUMN path.
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate v232: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	var count int64
	if err := gdb.Model(&model.SchemaVersion{}).Where("version = ?", 232).Count(&count).Error; err != nil {
		t.Fatalf("count schema version 232: %v", err)
	}
	if count != 1 {
		t.Fatalf("schema version 232 rows = %d, want 1", count)
	}
	if err := applyAttributionSourceMigration(gdb); err != nil {
		t.Fatalf("idempotent rerun: %v", err)
	}
}

func TestMigrationV232BackfillClassifiesLegacyOwnerRows(t *testing.T) {
	gdb := openFreshSQLite(t, "attribution-backfill-v232.db")
	// Minimal pre-v232 tables: only the columns the migration reads/updates.
	statements := []string{
		`CREATE TABLE rgx_knowledge_ops_event (id TEXT PRIMARY KEY, user_id TEXT, app_type TEXT)`,
		`CREATE TABLE rgx_cost_metric (id TEXT PRIMARY KEY, user_id TEXT, scenario TEXT)`,
		`CREATE TABLE rgx_metering_intent (id TEXT PRIMARY KEY, user_id TEXT, scenario TEXT)`,
		`CREATE TABLE rgx_quota_usage (id TEXT PRIMARY KEY, user_id TEXT, key_id TEXT)`,
		`CREATE TABLE rgx_answer_authorization_projection (id TEXT PRIMARY KEY, principal_id TEXT)`,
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
			t.Fatalf("seed legacy schema (%s): %v", statement, err)
		}
	}
	if err := applyAttributionSourceMigration(gdb); err != nil {
		t.Fatalf("apply migration 232: %v", err)
	}
	assertSource := func(table, id, want string) {
		t.Helper()
		var got string
		if err := gdb.Raw("SELECT attribution_source FROM "+table+" WHERE id = ?", id).Scan(&got).Error; err != nil {
			t.Fatalf("read source %s/%s: %v", table, id, err)
		}
		if got != want {
			t.Fatalf("%s/%s attribution_source = %q, want %q", table, id, got, want)
		}
	}
	// Search and agent were owner-attributed before DS-21; chat, retrieval
	// tests, memory and keyed usage rows recorded the caller.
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
	// Projections are immutable evidence and cannot be classified per path:
	// they stay marked legacy rather than rewritten.
	assertSource("rgx_answer_authorization_projection", "p1", model.AttributionSourceOwnerLegacy)

	// A live instance may write an explicit marker between the schema change
	// and the migration's backfill; rerunning never overwrites it.
	if err := gdb.Exec("UPDATE rgx_knowledge_ops_event SET attribution_source = 'actor' WHERE id = 'e-search'").Error; err != nil {
		t.Fatalf("mark live row: %v", err)
	}
	if err := applyAttributionSourceMigration(gdb); err != nil {
		t.Fatalf("rerun migration 232: %v", err)
	}
	assertSource("rgx_knowledge_ops_event", "e-search", model.AttributionSourceActor)
}
