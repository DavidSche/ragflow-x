package db

import (
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV223DataScopeSchemaAndIdempotency(t *testing.T) {
	gdb := openMigratedSQLite(t, "data-scope-schema.db")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	for _, table := range []any{
		&model.DataScopeState{}, &model.DataScopeGrant{}, &model.DataScopeAuditEvent{},
		&model.DataScopeDecision{}, &model.DataScopeCapabilityDeclaration{},
		&model.DataScopePassthroughException{}, &model.DataScopeEmergencyException{},
		&model.DataScopeAssistantRelation{}, &model.DataScopeTurnEvidence{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("missing G1 Table %T", table)
		}
	}
	for _, idx := range []string{
		"uk_rgx_dsgrant_scope_key", "uk_rgx_dsaudit_tenant_seq", "uk_rgx_dsdecision_request",
		"uk_rgx_dscap_dataset", "uk_rgx_dsrelation_assistant", "uk_rgx_dsturn_key",
	} {
		var n int64
		if err := gdb.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing", idx)
		}
	}
	for _, col := range []string{"tenant_id", "subject_type", "subject_id", "resource_type", "selector_type", "selector_id", "effect", "expires_at", "review_due_at", "policy_version"} {
		if !gdb.Migrator().HasColumn(&model.DataScopeGrant{}, col) {
			t.Fatalf("rgx_data_scope_grant missing column %s", col)
		}
	}
	if !gdb.Migrator().HasColumn(&model.DataScopeDecision{}, "explanation_hash") {
		t.Fatalf("decision table missing explanation_hash")
	}
	for _, col := range []string{
		"assistant_id", "target_kind", "evidence_mode", "attribution_completeness",
		"sources_json", "acl_summary_json", "evidence_digest", "relation_valid_until",
	} {
		if !gdb.Migrator().HasColumn(&model.DataScopeTurnEvidence{}, col) {
			t.Fatalf("rgx_data_scope_turn_evidence missing column %s", col)
		}
	}
	for _, table := range []any{
		&model.AttachmentTicket{}, &model.AttachmentConsumeRequest{},
		&model.AttachmentResultSnapshot{}, &model.AttachmentOrphanCleanup{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("missing G2 Table %T", table)
		}
	}
	for _, idx := range []string{
		"uk_rgx_att_ticket_file", "uk_rgx_att_consume_scope",
		"uk_rgx_att_result_consume", "uk_rgx_att_orphan_file",
	} {
		var n int64
		if err := gdb.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing", idx)
		}
	}
	// Migrate twice: additive migration 223 must be idempotent.
	if err := Migrate(gdb); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	assertDataScopeTextDefaults(t, gdb, "sqlite")
	var version int
	if err := gdb.Raw("SELECT version FROM rgx_schema_version WHERE version = 223").Scan(&version).Error; err != nil {
		t.Fatalf("read schema version 223: %v", err)
	}
	if version != 223 {
		t.Fatalf("schema version 223 missing after migrate")
	}
}
