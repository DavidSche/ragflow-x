package db

// The audit log's `resource_id` used to be sized like an opaque id (64) while its
// longest producer is a *source key* — the connector's document identity
// (`connector:<connector id>:postgresql:<db>:id=3.md`). The mismatch cost every
// connector document audit row on PostgreSQL (SQLSTATE 22001, downgraded to a WARN
// by the best-effort writer, so nothing looked broken) and cost nothing on SQLite,
// where a varchar width is decoration. This file is the guard that would have gone
// red: it compares the two declared widths and the producer's real key shape.
//
// The same test class as change_event_migration_test.go's binding_id guard, and for
// the same reason: **a declared width is defined by the producer, never by what
// looks roomy enough.**

import (
	"reflect"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestAuditLogResourceIDFitsSourceKey pins the audit column against the table it
// copies from. The recursive dependency is deliberate: whichever of the two grows
// first, the other has to follow, because one writes the other's value verbatim.
func TestAuditLogResourceIDFitsSourceKey(t *testing.T) {
	auditTag := gormTag(t, model.AuditLog{}, "ResourceID")
	ledgerTag := gormTag(t, model.IncrementalLedger{}, "SourceKey")
	auditWidth := gormSizeOf(t, auditTag)
	ledgerWidth := gormSizeOf(t, ledgerTag)
	if auditWidth < ledgerWidth {
		t.Fatalf("rgx_audit_log.resource_id is varchar(%d) but the source key it stores is varchar(%d): "+
			"PostgreSQL rejects the insert with SQLSTATE 22001 while SQLite accepts it, so the audit "+
			"chain loses exactly the connector events worth auditing", auditWidth, ledgerWidth)
	}

	// The claim above is only worth anything if a real connector source key actually
	// reaches the column's neighbourhood. Build one the way the scan does and check
	// it would have overflowed the *old* width, so the test documents why it exists.
	key := connectorDocumentKeyForTest()
	if len(key) <= 64 {
		t.Fatalf("connector source key %q is %d bytes; this guard exists because keys like it "+
			"overflowed the old varchar(64) — if the identity format shortened, re-read the guard "+
			"instead of deleting it", key, len(key))
	}
	if len(key) > auditWidth {
		t.Fatalf("connector source key %q is %d bytes, wider than resource_id varchar(%d)",
			key, len(key), auditWidth)
	}
}

// connectorDocumentKeyForTest mirrors internal/service's `connectorSourceKey` shape
// without importing the service package (which imports this one). It is written out
// rather than derived so a change in the writer's format shows up here as a diff.
func connectorDocumentKeyForTest() string {
	connectorID := strings.Repeat("a", 32)
	return "connector:" + connectorID + ":postgresql:rgx_src:id=3.md"
}

// gormTag returns the `gorm:"..."` value of the named field, failing when the field
// is renamed: a guard that silently stops looking at the column is worse than none.
func gormTag(t *testing.T, target any, name string) string {
	t.Helper()
	structType := reflect.TypeOf(target)
	if structType.Kind() == reflect.Pointer {
		structType = structType.Elem()
	}
	field, ok := structType.FieldByName(name)
	if !ok {
		t.Fatalf("%s has no field %s: the width guard no longer reads the column it claims to",
			structType.Name(), name)
	}
	tag := field.Tag.Get("gorm")
	if tag == "" {
		t.Fatalf("%s.%s has no gorm tag", structType.Name(), name)
	}
	return tag
}
