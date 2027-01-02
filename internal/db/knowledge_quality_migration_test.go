package db

import (
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV221KnowledgeQualitySchema(t *testing.T) {
	gdb := openMigratedSQLite(t, "knowledge-quality-schema.db")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	for _, table := range []any{
		&model.AnswerJudgeProtocol{}, &model.AnswerJudgeCalibration{}, &model.TenantEvalJudgePolicy{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("missing quality table %T", table)
		}
	}
	for _, idx := range []string{
		"idx_rgx_eval_case_source_snapshot", "idx_rgx_eval_case_source_event", "idx_rgx_ajp_tenant_version",
	} {
		var n int64
		if err := gdb.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing", idx)
		}
	}
	for _, column := range []string{
		"source_answer_snapshot_id", "knowledge_version", "assistant_release_id",
		"retrieval_config_version", "binding_status", "redaction_summary_json", "confirmed_at",
	} {
		if !gdb.Migrator().HasColumn(&model.EvalCase{}, column) {
			t.Fatalf("rgx_eval_case missing column %s", column)
		}
	}
	for _, column := range []string{
		"knowledge_version", "assistant_release_id", "retrieval_config_version",
		"knowledge_binding_json", "binding_status",
	} {
		if !gdb.Migrator().HasColumn(&model.AnswerSnapshot{}, column) {
			t.Fatalf("rgx_answer_snapshot missing column %s", column)
		}
	}
	for _, column := range []string{"validation_eval_set_id", "validation_wait_reason"} {
		if !gdb.Migrator().HasColumn(&model.KnowledgeChangeCase{}, column) {
			t.Fatalf("rgx_knowledge_change_case missing column %s", column)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := gdb.Exec(`INSERT INTO rgx_answer_snapshot
		(id, tenant_id, answer_run_id, answer_schema_version, lifecycle_state, answer_status,
		 completion_reason, reason_code, content, citations_json, artifacts_json, execution_json,
		 limitations_json, actions_json, canonical_hash, hash_algorithm, created_at)
		VALUES ('snap1', 't1', 'run1', 'v1', 'completed', 'answered', 'stop', '', '', '[]', '{}', '{}', '[]', '[]', 'hash', 'sha256', ?)`, now).Error; err != nil {
		t.Fatalf("legacy snapshot without binding must default unbound: %v", err)
	}
	var binding string
	if err := gdb.Raw("SELECT binding_status FROM rgx_answer_snapshot WHERE id='snap1'").Scan(&binding).Error; err != nil {
		t.Fatal(err)
	}
	if binding != model.BindingStatusUnbound {
		t.Fatalf("legacy snapshot binding = %q, want unbound", binding)
	}
	for _, trigger := range []string{
		"trg_evaluation_run_scope_insert", "trg_evidence_bundle_scope_insert",
	} {
		var sql string
		if err := gdb.Raw("SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?", trigger).Scan(&sql).Error; err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sql, "knowledge_change") {
			t.Fatalf("%s not widened for knowledge_change scope: %s", trigger, sql)
		}
	}
	if _, ok := migrationByName("knowledge_quality"); !ok {
		t.Fatal("migration 221 knowledge_quality not registered")
	}
	if m, _ := migrationByName("knowledge_quality"); m.Migrate != nil {
		if err := m.Migrate(gdb); err != nil {
			t.Fatalf("migration 221 must be re-runnable: %v", err)
		}
	}
}
