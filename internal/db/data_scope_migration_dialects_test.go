package db

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// Migration 223-226 froze the G1 DataScope schema, the DS-24/30 turn-evidence
// extension, the G2 attachment ticket state machine and the C-08 content
// permission reconciliation across SQLite, PostgreSQL and MySQL
// (doc/develop/435 §2.1). The SQLite equivalence lives in
// data_scope_migration_test.go; these contracts replay the same assertions on
// PostgreSQL and MySQL using fresh isolated databases.
//
// PostgreSQL runs the frozen migration chain to 226. MySQL is not a runtime
// driver in this repository and older migrations predate MySQL syntax support,
// so the MySQL contract starts from the minimal tables migrations 223-226 need
// (permission and schema_version) and invokes those migrations directly, which
// still exercises every dialect branch they own.

func TestMigrationV223ToV226DataScopeAttachmentPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := MigrateTo(gdb, 226); err != nil {
		t.Fatalf("migrate to 226: %v", err)
	}
	assertMigrationVersionsTo(t, gdb, 223, 224, 225, 226)
	assertDataScopeV223Schema(t, gdb, "postgres")
	// Simulate the pre-224 table shape: fresh runs already contain the DS-24/30
	// columns because migration 223 AutoMigrates the current model. Dropping
	// them proves the 224 extension restores every column on an existing table.
	dropDataScopeTurnEvidenceChainColumns(t, gdb, "postgres")
	runNamedMigration(t, gdb, "data_scope_turn_evidence_chain", "postgres", false)
	assertDataScopeTurnEvidenceChainColumns(t, gdb, "postgres")
	assertAttachmentTicketV225Schema(t, gdb, "postgres")
	assertKnowledgeOpsContentPermissionV226(t, gdb, "postgres")

	// Replay the additive migrations and the versioned chain: all idempotent.
	for _, name := range []string{
		"data_scope_authorization_v2",
		"data_scope_turn_evidence_chain",
		"attachment_ticket_state_machine",
		"knowledge_ops_content_permission",
	} {
		runNamedMigration(t, gdb, name, "postgres", true)
	}
	assertDataScopeV223Schema(t, gdb, "postgres")
	assertAttachmentTicketV225Schema(t, gdb, "postgres")
	if err := MigrateTo(gdb, 226); err != nil {
		t.Fatalf("idempotent migrate to 226: %v", err)
	}
	// Run the default probe only after the last DDL: PostgreSQL rejects a
	// cached SELECT * plan whose result type changed when the 224 columns were
	// dropped and re-added.
	assertDataScopeTextDefaults(t, gdb, "postgres")
}

func TestMigrationV223ToV226DataScopeAttachmentMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	if err := gdb.AutoMigrate(&model.SchemaVersion{}, &model.Permission{}); err != nil {
		t.Fatalf("create mysql baseline tables: %v", err)
	}
	for _, name := range []string{
		"data_scope_authorization_v2",
		"data_scope_turn_evidence_chain",
		"attachment_ticket_state_machine",
		"knowledge_ops_content_permission",
	} {
		runNamedMigration(t, gdb, name, "mysql", true)
	}
	assertMigrationVersionsTo(t, gdb, 223, 224, 225, 226)
	assertDataScopeV223Schema(t, gdb, "mysql")
	dropDataScopeTurnEvidenceChainColumns(t, gdb, "mysql")
	runNamedMigration(t, gdb, "data_scope_turn_evidence_chain", "mysql", false)
	assertDataScopeTurnEvidenceChainColumns(t, gdb, "mysql")
	assertAttachmentTicketV225Schema(t, gdb, "mysql")
	assertKnowledgeOpsContentPermissionV226(t, gdb, "mysql")

	for _, name := range []string{
		"data_scope_authorization_v2",
		"data_scope_turn_evidence_chain",
		"attachment_ticket_state_machine",
		"knowledge_ops_content_permission",
	} {
		runNamedMigration(t, gdb, name, "mysql", false)
	}
	assertDataScopeV223Schema(t, gdb, "mysql")
	assertAttachmentTicketV225Schema(t, gdb, "mysql")
	assertDataScopeTextDefaults(t, gdb, "mysql")
}

// runNamedMigration invokes one frozen migration directly. recordVersion is
// false only for an already-applied version replayed to prove idempotency.
func runNamedMigration(t *testing.T, gdb *gorm.DB, name, dialect string, recordVersion bool) {
	t.Helper()
	m, ok := migrationByName(name)
	if !ok {
		t.Fatalf("migration %s not registered", name)
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := m.Migrate(tx); err != nil {
			return err
		}
		if !recordVersion {
			return nil
		}
		var count int64
		if err := tx.Model(&model.SchemaVersion{}).Where("version = ?", m.Version).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
		return tx.Create(&model.SchemaVersion{Version: m.Version, AppliedAt: time.Now().UTC()}).Error
	}); err != nil {
		t.Fatalf("migration %d (%s) on %s: %v", m.Version, m.Name, dialect, err)
	}
}

func assertMigrationVersionsTo(t *testing.T, gdb *gorm.DB, versions ...int64) {
	t.Helper()
	for _, version := range versions {
		var count int64
		if err := gdb.Model(&model.SchemaVersion{}).Where("version = ?", version).Count(&count).Error; err != nil {
			t.Fatalf("read schema version %d: %v", version, err)
		}
		if count != 1 {
			t.Fatalf("schema version %d recorded %d times, want 1", version, count)
		}
	}
}

func dialectIndexCount(t *testing.T, gdb *gorm.DB, dialect, table, index string) int64 {
	t.Helper()
	var count int64
	var err error
	switch dialect {
	case "postgres":
		err = gdb.Raw(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = 'public' AND tablename = ? AND indexname = ?`, table, index).Scan(&count).Error
	case "mysql":
		err = gdb.Raw(`SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?`, table, index).Scan(&count).Error
	default:
		err = gdb.Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name = ?`, table, index).Scan(&count).Error
	}
	if err != nil {
		t.Fatalf("query index %s on %s: %v", index, dialect, err)
	}
	return count
}

func dialectTableExists(t *testing.T, gdb *gorm.DB, dialect, table string) bool {
	t.Helper()
	var count int64
	var err error
	switch dialect {
	case "postgres":
		err = gdb.Raw(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = ?`, table).Scan(&count).Error
	case "mysql":
		err = gdb.Raw(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?`, table).Scan(&count).Error
	default:
		err = gdb.Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count).Error
	}
	if err != nil {
		t.Fatalf("query table %s on %s: %v", table, dialect, err)
	}
	return count == 1
}

func dialectColumnExists(t *testing.T, gdb *gorm.DB, dialect, table, column string) bool {
	t.Helper()
	var count int64
	var err error
	switch dialect {
	case "postgres":
		err = gdb.Raw(`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = ? AND column_name = ?`, table, column).Scan(&count).Error
	case "mysql":
		err = gdb.Raw(`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`, table, column).Scan(&count).Error
	default:
		err = gdb.Raw(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&count).Error
	}
	if err != nil {
		t.Fatalf("query column %s.%s on %s: %v", table, column, dialect, err)
	}
	return count == 1
}

func assertDataScopeV223Schema(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	for _, table := range []string{
		"rgx_data_scope_state",
		"rgx_data_scope_grant",
		"rgx_data_scope_audit_event",
		"rgx_data_scope_decision",
		"rgx_data_scope_capability_declaration",
		"rgx_data_scope_passthrough_exception",
		"rgx_data_scope_emergency_exception",
		"rgx_data_scope_assistant_relation",
		"rgx_data_scope_turn_evidence",
	} {
		if !dialectTableExists(t, gdb, dialect, table) {
			t.Fatalf("migration 223 missing table %s on %s", table, dialect)
		}
	}
	for _, index := range []struct{ table, name string }{
		{"rgx_data_scope_grant", "uk_rgx_dsgrant_scope_key"},
		{"rgx_data_scope_audit_event", "uk_rgx_dsaudit_tenant_seq"},
		{"rgx_data_scope_decision", "uk_rgx_dsdecision_request"},
		{"rgx_data_scope_capability_declaration", "uk_rgx_dscap_dataset"},
		{"rgx_data_scope_assistant_relation", "uk_rgx_dsrelation_assistant"},
		{"rgx_data_scope_turn_evidence", "uk_rgx_dsturn_key"},
	} {
		if dialectIndexCount(t, gdb, dialect, index.table, index.name) != 1 {
			t.Fatalf("migration 223 missing unique index %s on %s", index.name, dialect)
		}
	}
	for _, col := range []string{
		"tenant_id", "subject_type", "subject_id", "resource_type", "selector_type",
		"selector_id", "effect", "expires_at", "review_due_at", "policy_version",
	} {
		if !dialectColumnExists(t, gdb, dialect, "rgx_data_scope_grant", col) {
			t.Fatalf("migration 223 rgx_data_scope_grant missing column %s on %s", col, dialect)
		}
	}
	if !dialectColumnExists(t, gdb, dialect, "rgx_data_scope_decision", "explanation_hash") {
		t.Fatalf("migration 223 decision table missing explanation_hash on %s", dialect)
	}
	if !dialectColumnExists(t, gdb, dialect, "rgx_data_scope_assistant_relation", "relation_hash") {
		t.Fatalf("migration 223 assistant relation missing relation_hash on %s", dialect)
	}
	// Migration 223 reconciles the built-in DataScope governance grants.
	assertPermissionGrant(t, gdb, model.RolePlatformAdmin, "manage", "data-scope")
	assertPermissionGrant(t, gdb, model.RoleTenantAdmin, "read", "data-scope")
}

// assertDataScopeTextDefaults proves the LOB defaults survive the MySQL
// expression-default rewrite: a GORM insert that omits the JSON columns must
// still read back the frozen '{}'/'[]' baseline values on every dialect.
func assertDataScopeTextDefaults(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	if err := gdb.Where("id = ?", "dst-default-audit").Delete(&model.DataScopeAuditEvent{}).Error; err != nil {
		t.Fatalf("reset audit default probe on %s: %v", dialect, err)
	}
	if err := gdb.Where("id = ?", "dst-default-turn").Delete(&model.DataScopeTurnEvidence{}).Error; err != nil {
		t.Fatalf("reset turn default probe on %s: %v", dialect, err)
	}
	now := time.Now().UTC()
	audit := model.DataScopeAuditEvent{
		ID: "dst-default-audit", TenantID: "dst-default", Seq: 1,
		EventType: "probe", CreatedAt: now,
	}
	if err := gdb.Create(&audit).Error; err != nil {
		t.Fatalf("insert audit event with default JSON on %s: %v", dialect, err)
	}
	var storedAudit model.DataScopeAuditEvent
	if err := gdb.Where("id = ?", audit.ID).First(&storedAudit).Error; err != nil {
		t.Fatalf("read audit event on %s: %v", dialect, err)
	}
	if storedAudit.BeforeJSON != "{}" || storedAudit.AfterJSON != "{}" {
		t.Fatalf("audit JSON defaults on %s = %q/%q, want {}/{}", dialect, storedAudit.BeforeJSON, storedAudit.AfterJSON)
	}
	turn := model.DataScopeTurnEvidence{
		ID: "dst-default-turn", TenantID: "dst-default",
		ConversationID: "conv-default", TurnID: "turn-default",
		ActorID: "actor-default", ValidUntil: now.Add(time.Hour), CreatedAt: now,
	}
	if err := gdb.Create(&turn).Error; err != nil {
		t.Fatalf("insert turn evidence with default JSON on %s: %v", dialect, err)
	}
	var storedTurn model.DataScopeTurnEvidence
	if err := gdb.Where("id = ?", turn.ID).First(&storedTurn).Error; err != nil {
		t.Fatalf("read turn evidence on %s: %v", dialect, err)
	}
	if storedTurn.DatasetIDsJSON != "[]" || storedTurn.SourcesJSON != "[]" || storedTurn.ACLSummaryJSON != "{}" {
		t.Fatalf("turn JSON defaults on %s = %q/%q/%q, want []/[]/{}", dialect,
			storedTurn.DatasetIDsJSON, storedTurn.SourcesJSON, storedTurn.ACLSummaryJSON)
	}
}

func assertPermissionGrant(t *testing.T, gdb *gorm.DB, role, action, resource string) {
	t.Helper()
	var count int64
	if err := gdb.Model(&model.Permission{}).
		Where("role_id = ? AND action = ? AND resource = ?", role, action, resource).
		Count(&count).Error; err != nil {
		t.Fatalf("query permission %s:%s:%s: %v", role, action, resource, err)
	}
	if count != 1 {
		t.Fatalf("permission %s %s %s count = %d, want 1", role, action, resource, count)
	}
}

func dropDataScopeTurnEvidenceChainColumns(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	columns := []string{
		"assistant_id",
		"target_kind",
		"evidence_mode",
		"attribution_completeness",
		"sources_json",
		"acl_summary_json",
		"evidence_digest",
		"relation_valid_until",
	}
	for _, col := range columns {
		if !dialectColumnExists(t, gdb, dialect, "rgx_data_scope_turn_evidence", col) {
			continue
		}
		if err := gdb.Exec("ALTER TABLE rgx_data_scope_turn_evidence DROP COLUMN " + col).Error; err != nil {
			t.Fatalf("drop legacy turn evidence column %s on %s: %v", col, dialect, err)
		}
	}
}

func assertDataScopeTurnEvidenceChainColumns(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	for _, col := range []string{
		"assistant_id",
		"target_kind",
		"evidence_mode",
		"attribution_completeness",
		"sources_json",
		"acl_summary_json",
		"evidence_digest",
		"relation_valid_until",
	} {
		if !dialectColumnExists(t, gdb, dialect, "rgx_data_scope_turn_evidence", col) {
			t.Fatalf("migration 224 rgx_data_scope_turn_evidence missing column %s on %s", col, dialect)
		}
	}
}

func assertAttachmentTicketV225Schema(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	for _, table := range []string{
		"rgx_attachment_ticket",
		"rgx_attachment_consume_request",
		"rgx_attachment_result_snapshot",
		"rgx_attachment_orphan_cleanup",
	} {
		if !dialectTableExists(t, gdb, dialect, table) {
			t.Fatalf("migration 225 missing table %s on %s", table, dialect)
		}
	}
	for _, index := range []struct{ table, name string }{
		{"rgx_attachment_ticket", "uk_rgx_att_ticket_file"},
		{"rgx_attachment_consume_request", "uk_rgx_att_consume_scope"},
		{"rgx_attachment_result_snapshot", "uk_rgx_att_result_consume"},
		{"rgx_attachment_orphan_cleanup", "uk_rgx_att_orphan_file"},
	} {
		if dialectIndexCount(t, gdb, dialect, index.table, index.name) != 1 {
			t.Fatalf("migration 225 missing unique index %s on %s", index.name, dialect)
		}
	}
}

func assertKnowledgeOpsContentPermissionV226(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	// Migration 226's purpose is to reconcile read-content:knowledge-ops onto
	// existing deployments. Simulate the pre-226 state, then replay it.
	if err := gdb.Where("action = ? AND resource = ?", "read-content", "knowledge-ops").
		Delete(&model.Permission{}).Error; err != nil {
		t.Fatalf("remove pre-226 content permission on %s: %v", dialect, err)
	}
	runNamedMigration(t, gdb, "knowledge_ops_content_permission", dialect, false)
	assertPermissionGrant(t, gdb, model.RolePlatformAdmin, "read-content", "knowledge-ops")
	assertPermissionGrant(t, gdb, model.RoleTenantAdmin, "read-content", "knowledge-ops")
}
