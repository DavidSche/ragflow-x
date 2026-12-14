package db

// doc/409 T25: migration 214 adds `rgx_job.started_at`, the column that lets
// `POST /tasks/sync` answer "when did the pass that is running now begin". The
// two properties pinned here are the ones that make the column safe to add to a
// table every other feature already writes:
//
//  1. it is NULLABLE and carries no default — a row written before this
//     migration never recorded a start, and inventing one would be a claim
//     about a run nobody timed (the reader falls back to created_at instead);
//  2. an existing row keeps reading back as it was: the migration must not
//     rewrite history to make the new reading look complete.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestJobStartedAtMigration(t *testing.T) {
	if LatestMigrationVersion() < 214 {
		t.Fatalf("latest migration = %d, want at least 214 for job started_at", LatestMigrationVersion())
	}
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: migratedTestDSN(t, "job-started-at.db")})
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
		NotNull int     `gorm:"column:notnull"`
		Default *string `gorm:"column:dflt_value"`
	}
	var columns []column
	if err := gdb.Raw("PRAGMA table_info(rgx_job)").Scan(&columns).Error; err != nil {
		t.Fatalf("read columns: %v", err)
	}
	var started *column
	for i := range columns {
		if columns[i].Name == "started_at" {
			started = &columns[i]
		}
	}
	if started == nil {
		t.Fatal("started_at column missing after migrate")
	}
	if started.NotNull != 0 {
		t.Fatal("started_at must stay nullable: a pre-214 row has no start to report")
	}
	if started.Default != nil {
		t.Fatalf("started_at has a default (%v): a defaulted timestamp would claim every old row started then", *started.Default)
	}

	// A row written the way pre-214 code wrote one must read back with no start
	// at all — not a zero time, which a reader could mistake for "started at the
	// epoch" and render as an absurd age.
	ctx := context.Background()
	legacy := &model.Job{
		ID: id.New(), Kind: model.JobKindDocumentSync, Key: "legacy-started-at",
		TenantID: "tenant-started", Status: model.JobStatusRunning,
		RunAfter: time.Now().UTC(),
	}
	if err := gdb.WithContext(ctx).Omit("started_at").Create(legacy).Error; err != nil {
		t.Fatalf("write a pre-214 shaped row: %v", err)
	}
	var reloaded model.Job
	if err := gdb.WithContext(ctx).Where("id = ?", legacy.ID).First(&reloaded).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.StartedAt != nil {
		t.Fatalf("pre-214 row carries a start: %v", reloaded.StartedAt)
	}
	if reloaded.CreatedAt.IsZero() {
		t.Fatal("created_at is the fallback the reader uses; it must still be there")
	}
}
