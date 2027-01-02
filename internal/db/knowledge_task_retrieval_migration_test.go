package db

import (
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV235KnowledgeTaskRetrievalEvidence(t *testing.T) {
	gdb := openFreshSQLiteAtVersion(t, "knowledge-task-retrieval-235.db", 234)
	if err := MigrateTo(gdb, 234); err != nil {
		t.Fatalf("migrate to 234: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := gdb.Exec(`INSERT INTO rgx_knowledge_task
		(id, tenant_id, title, category, owner_id, priority, status, regression_eval_set_id,
		 regression_status, created_by, created_at, updated_at)
		VALUES ('task-eval', 't1', 'eval task', 'knowledge', 'u1', 'medium', 'open', 'set-1', 'pending', 'u1', ?, ?)`, now, now).Error; err != nil {
		t.Fatalf("insert legacy eval task: %v", err)
	}
	if err := gdb.Exec(`INSERT INTO rgx_knowledge_task
		(id, tenant_id, title, category, owner_id, priority, status,
		 regression_status, created_by, created_at, updated_at)
		VALUES ('task-plain', 't1', 'plain task', 'knowledge', 'u1', 'medium', 'open', 'pending', 'u1', ?, ?)`, now, now).Error; err != nil {
		t.Fatalf("insert legacy plain task: %v", err)
	}

	if err := MigrateTo(gdb, 235); err != nil {
		t.Fatalf("migrate to 235: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	for _, column := range []string{"regression_mode", "regression_evidence_json", "regression_verified_at"} {
		if !gdb.Migrator().HasColumn(&model.KnowledgeTask{}, column) {
			t.Fatalf("rgx_knowledge_task missing column %s", column)
		}
	}
	var evalMode, plainMode string
	if err := gdb.Raw("SELECT regression_mode FROM rgx_knowledge_task WHERE id='task-eval'").Scan(&evalMode).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Raw("SELECT regression_mode FROM rgx_knowledge_task WHERE id='task-plain'").Scan(&plainMode).Error; err != nil {
		t.Fatal(err)
	}
	if evalMode != model.KnowledgeTaskRegressionModeEval {
		t.Fatalf("legacy eval task regression_mode = %q, want %q", evalMode, model.KnowledgeTaskRegressionModeEval)
	}
	if plainMode != "" {
		t.Fatalf("legacy unverified task regression_mode = %q, want empty", plainMode)
	}
}
