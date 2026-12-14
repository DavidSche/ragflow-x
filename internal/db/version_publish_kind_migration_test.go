package db

// doc/411 M1 N-02: `intent_kind` (with the citations reading beside it) is the column
// that lets an approval approve the action that was actually requested. The two
// properties this test pins are the ones an additive migration has to get right:
//
//  1. every row written before migration 213 reads as an ordinary publish, because
//     that is the only kind of attempt that could have created one — the default is a
//     statement of fact about history, not a guess;
//  2. the column is NOT NULL with that default, so no row can ever carry an empty
//     fourth, unnamed kind that every reader would then have to interpret.

import (
	"context"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestVersionPublishIntentKindMigration(t *testing.T) {
	if LatestMigrationVersion() < 213 {
		t.Fatalf("latest migration = %d, want at least 213 for the publish intent kind", LatestMigrationVersion())
	}
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: migratedTestDSN(t, "publish-kind.db")})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	type column struct {
		Name    string  `gorm:"column:name"`
		Type    string  `gorm:"column:type"`
		NotNull int     `gorm:"column:notnull"`
		Default *string `gorm:"column:dflt_value"`
	}
	var columns []column
	if err := gdb.Raw("PRAGMA table_info(rgx_version_publish_attempt)").Scan(&columns).Error; err != nil {
		t.Fatalf("read columns: %v", err)
	}
	found := map[string]column{}
	for _, entry := range columns {
		found[entry.Name] = entry
	}
	kind, ok := found["intent_kind"]
	if !ok {
		t.Fatal("intent_kind column missing after migrate")
	}
	if kind.NotNull != 1 {
		t.Fatal("intent_kind is nullable: an empty kind would be a fourth, unnamed kind")
	}
	if kind.Default == nil {
		t.Fatal("intent_kind has no default: a pre-213 row would read an empty kind")
	}
	if got := strings.Trim(*kind.Default, "'\""); got != model.VersionPublishKindPublish {
		t.Fatalf("intent_kind default = %q, want %q", got, model.VersionPublishKindPublish)
	}
	for _, name := range []string{"citations", "citations_acknowledged"} {
		entry, ok := found[name]
		if !ok {
			t.Fatalf("%s column missing after migrate", name)
		}
		if entry.NotNull != 1 {
			t.Fatalf("%s is nullable", name)
		}
	}

	// A row written the way pre-213 code wrote one — no kind, no citation reading —
	// must read back as a first publication with nothing confirmed.
	ctx := context.Background()
	legacy := &model.VersionPublishAttempt{
		ID: id.New(), TenantID: "tenant-kind", LogicalDocumentID: "logical-kind",
		NewVersionID: "version-kind", State: model.VersionPublishCommitted,
		SourceStatus: model.DocumentVersionDraft, Attempts: 1,
	}
	if err := gdb.WithContext(ctx).Omit("intent_kind", "citations", "citations_acknowledged").Create(legacy).Error; err != nil {
		t.Fatalf("write a pre-213 shaped row: %v", err)
	}
	var reloaded model.VersionPublishAttempt
	if err := gdb.WithContext(ctx).Where("id = ?", legacy.ID).First(&reloaded).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.Kind != model.VersionPublishKindPublish {
		t.Fatalf("kind of a pre-213 row = %q, want %q", reloaded.Kind, model.VersionPublishKindPublish)
	}
	if reloaded.Citations != 0 || reloaded.CitationsAcknowledged {
		t.Fatalf("pre-213 row carries a citation reading: %+v", reloaded)
	}
	if reloaded.IntentKind() != model.VersionPublishKindPublish {
		t.Fatalf("IntentKind() = %q, want publish", reloaded.IntentKind())
	}
}
