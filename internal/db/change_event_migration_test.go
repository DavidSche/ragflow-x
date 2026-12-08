package db

// P0b S1 (doc/develop/340): the two knowledge-update tables, and the four claims
// their indexes are supposed to make. Each subtest below would have to be rewritten
// if the claim were removed, which is the point — a schema whose invariants live only
// in a service comment is a schema with no invariants.

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/connectorid"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func openChangeEventMigrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	if LatestMigrationVersion() < 195 {
		t.Fatalf("latest migration = %d, want at least 195 for the change-event tables", LatestMigrationVersion())
	}
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: migratedTestDSN(t, "change-event.db")})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// A re-run must be a no-op: the migration creates indexes by name and checks for
	// them first, so replay is the same code path production uses on restart.
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate is not replayable: %v", err)
	}
	return gdb
}

func changeEventFixture(now time.Time, dataset, sourceKeyHash, op, status, dedupe string) model.ChangeEvent {
	key := dedupe
	evt := model.ChangeEvent{
		ID:                id.New(),
		TenantID:          "tenant-1",
		DatasetID:         dataset,
		BindingID:         "binding-1",
		SourceKey:         "docs/" + sourceKeyHash,
		Op:                op,
		SourceKeyHash:     sourceKeyHash,
		IdempotencyKey:    id.New(),
		SourceFingerprint: "fingerprint-" + sourceKeyHash,
		ScanID:            "scan-1",
		SourceEventSeq:    1,
		Status:            status,
		ObservedAt:        now,
		LastSeenAt:        now,
		ObservationCount:  1,
	}
	if key != "" {
		evt.OpenDedupeKey = &key
	}
	return evt
}

func TestChangeEventMigrationCreatesBothTables(t *testing.T) {
	gdb := openChangeEventMigrationDB(t)
	for _, table := range []interface{ TableName() string }{
		&model.ChangeEvent{}, &model.SourceEventHead{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("table %s is missing after migrate", table.TableName())
		}
	}
	for _, idx := range []struct {
		model interface{ TableName() string }
		name  string
	}{
		{&model.SourceEventHead{}, "uk_rgx_source_event_head_source"},
		{&model.ChangeEvent{}, "uk_rgx_change_event_idempotency"},
		{&model.ChangeEvent{}, "uk_rgx_change_event_open_content"},
		{&model.ChangeEvent{}, "uk_rgx_change_event_open_acl"},
		{&model.ChangeEvent{}, "idx_rgx_change_event_claim"},
		{&model.ChangeEvent{}, "idx_rgx_change_event_open_lookup"},
	} {
		if !gdb.Migrator().HasIndex(idx.model, idx.name) {
			t.Fatalf("index %s is missing after migrate", idx.name)
		}
	}
}

// TestOnlyOneOpenEventPerSourceStreamIsEnforcedByTheDatabase is the S49 core
// invariant in its cheapest form. The table is driven by the closed set of
// operations, so an operation added without deciding its stream fails here instead of
// on the day two Workers publish the same source key.
func TestOnlyOneOpenEventPerSourceStreamIsEnforcedByTheDatabase(t *testing.T) {
	gdb := openChangeEventMigrationDB(t)

	for _, tt := range []struct {
		name     string
		first    string
		second   string
		together bool
	}{
		// Two different operations in the content stream are the same stream: an
		// upsert then a delete must not both stay open.
		{name: "upsert then delete share the content slot", first: model.ChangeOpUpsert, second: model.ChangeOpDelete},
		{name: "delete then move share the content slot", first: model.ChangeOpDelete, second: model.ChangeOpMove},
		{name: "move then upsert share the content slot", first: model.ChangeOpMove, second: model.ChangeOpUpsert},
		{name: "two acl updates share the acl slot", first: model.ChangeOpACLUpdate, second: model.ChangeOpACLUpdate},
		// The two streams are independent: this is the case a single "one open event
		// per source key" index would break, and the damage would be silent — an ACL
		// update would either be swallowed by a pending content change or would make a
		// Worker skip content work.
		{name: "content and acl do not compete", first: model.ChangeOpUpsert, second: model.ChangeOpACLUpdate, together: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now().UTC()
			dataset, hash := id.New(), id.New()
			gdb.Exec(`DELETE FROM rgx_change_event`)

			first := changeEventFixture(now, dataset, hash, tt.first, model.ChangeEventPending, "dedupe-"+tt.first)
			if err := gdb.Create(&first).Error; err != nil {
				t.Fatalf("first open event (%s) should insert: %v", tt.first, err)
			}
			second := changeEventFixture(now, dataset, hash, tt.second, model.ChangeEventPending, "dedupe-"+tt.second)
			err := gdb.Create(&second).Error
			if tt.together {
				if err != nil {
					t.Fatalf("%s and %s belong to different streams and must coexist: %v", tt.first, tt.second, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("%s and %s are the same stream (%s) and must not both stay open",
					tt.first, tt.second, model.ChangeStreamOf(tt.first))
			}
		})
	}
}

// TestFailedEventStillOccupiesTheStreamSlot pins the deliberate asymmetry: `failed`
// is not terminal (doc/306 §5.2 constraint 8). If it were, a source that keeps failing
// would enqueue a fresh event on every scan and bury the operator's actual failure
// under copies of itself.
func TestFailedEventStillOccupiesTheStreamSlot(t *testing.T) {
	gdb := openChangeEventMigrationDB(t)
	now := time.Now().UTC()
	dataset, hash := id.New(), id.New()

	failed := changeEventFixture(now, dataset, hash, model.ChangeOpUpsert, model.ChangeEventFailed, "dedupe-a")
	failed.Attempts = 3
	failed.LastError = "upstream 502"
	if err := gdb.Create(&failed).Error; err != nil {
		t.Fatalf("create failed event: %v", err)
	}
	retry := changeEventFixture(now, dataset, hash, model.ChangeOpUpsert, model.ChangeEventPending, "dedupe-b")
	if err := gdb.Create(&retry).Error; err == nil {
		t.Fatal("a failed event must keep the stream slot: retrying is a failed->pending CAS, not a second row")
	}
	if !model.ChangeEventStatusIsOpen(model.ChangeEventFailed) {
		t.Fatal("failed must be modelled as open")
	}
}

// TestTerminalEventReleasesTheStreamSlot is the A→B→A shape at the schema level
// (doc/306 §5.2 constraint 9). The third A is a real change, so its fingerprint
// matching a historical revision must not stop it — what stops a *duplicate* is
// `open_dedupe_key`, and a terminal event must therefore hold none.
func TestTerminalEventReleasesTheStreamSlot(t *testing.T) {
	gdb := openChangeEventMigrationDB(t)
	now := time.Now().UTC()
	dataset, hash := id.New(), id.New()

	// A terminal event holds no dedupe key (empty argument) — that is the whole point.
	firstA := changeEventFixture(now, dataset, hash, model.ChangeOpUpsert, model.ChangeEventIgnored, "")
	firstA.IgnoredReason = strPtr(model.ChangeIgnoredSuperseded)
	firstA.SupersededByEventID = strPtr(id.New())
	if err := gdb.Create(&firstA).Error; err != nil {
		t.Fatalf("create terminal event without an open key: %v", err)
	}

	thirdA := changeEventFixture(now, dataset, hash, model.ChangeOpUpsert, model.ChangeEventPending, "dedupe-a")
	thirdA.SourceFingerprint = firstA.SourceFingerprint // same content as history
	if err := gdb.Create(&thirdA).Error; err != nil {
		t.Fatalf("a change that merely looks like history must still enqueue: %v", err)
	}

	// The row that still holds the key is the one that keeps the slot.
	if err := gdb.Model(&model.ChangeEvent{}).Where("id = ?", thirdA.ID).
		Update("status", model.ChangeEventPublished).Error; err != nil {
		t.Fatalf("publish: %v", err)
	}
	fourth := changeEventFixture(now, dataset, hash, model.ChangeOpUpsert, model.ChangeEventPending, "dedupe-a")
	err := gdb.Create(&fourth).Error
	if err == nil {
		t.Fatal("status=published with open_dedupe_key still set must keep the slot: clearing the key is what closes it")
	}
	// Clearing the key on the terminal row frees the stream — the write S2's CAS must
	// do in the same statement that sets the terminal status.
	if err := gdb.Model(&model.ChangeEvent{}).Where("id = ?", thirdA.ID).
		Update("open_dedupe_key", nil).Error; err != nil {
		t.Fatalf("clear the open key: %v", err)
	}
	if err := gdb.Create(&fourth).Error; err != nil {
		t.Fatalf("after the terminal row clears its key the slot must be free: %v", err)
	}
}

// TestIdempotencyKeyIsUniquePerSourceKey is the replay guard. It is a *different*
// column from open_dedupe_key on purpose: a retry of a published event must be a
// no-op, while a new logical change with the same fingerprint must run.
func TestIdempotencyKeyIsUniquePerSourceKey(t *testing.T) {
	gdb := openChangeEventMigrationDB(t)
	now := time.Now().UTC()
	dataset, hash := id.New(), id.New()

	original := changeEventFixture(now, dataset, hash, model.ChangeOpUpsert, model.ChangeEventPublished, "")
	if err := gdb.Create(&original).Error; err != nil {
		t.Fatalf("create published event: %v", err)
	}
	replay := changeEventFixture(now, dataset, hash, model.ChangeOpUpsert, model.ChangeEventPending, "")
	replay.IdempotencyKey = original.IdempotencyKey
	if err := gdb.Create(&replay).Error; err == nil {
		t.Fatal("the same idempotency_key for the same source key must be refused")
	}

	// The same delivery key in another dataset is a different event.
	otherDataset := changeEventFixture(now, id.New(), hash, model.ChangeOpUpsert, model.ChangeEventPublished, "")
	otherDataset.IdempotencyKey = original.IdempotencyKey
	if err := gdb.Create(&otherDataset).Error; err != nil {
		t.Fatalf("idempotency is scoped to (tenant, dataset, source key), got: %v", err)
	}
}

// TestSourceEventHeadIsOneRowPerSourceKey is the serialization anchor. Two rows for
// one source key would give two sequence counters, and the "newest event" question
// would go back to being a guess.
func TestSourceEventHeadIsOneRowPerSourceKey(t *testing.T) {
	gdb := openChangeEventMigrationDB(t)
	now := time.Now().UTC()
	dataset, hash := id.New(), id.New()

	head := model.SourceEventHead{
		ID: id.New(), TenantID: "tenant-1", DatasetID: dataset, SourceKeyHash: hash,
		LatestEventSeq: 4, LatestEventID: id.New(),
		CreatedAt: now, UpdatedAt: now,
	}
	if err := gdb.Create(&head).Error; err != nil {
		t.Fatalf("create head: %v", err)
	}
	duplicate := head
	duplicate.ID = id.New()
	if err := gdb.Create(&duplicate).Error; err == nil {
		t.Fatal("one source key must have exactly one head row")
	}

	// Different dataset, same source key hash: a separate sequence.
	other := head
	other.ID = id.New()
	other.DatasetID = id.New()
	if err := gdb.Create(&other).Error; err != nil {
		t.Fatalf("a head row is scoped per dataset, got: %v", err)
	}

	// The open pointers are per stream, and an unknown stream must not fall back to
	// the content pointer — that would let an ACL Worker publish content.
	contentID, aclID := id.New(), id.New()
	contentSeq, aclSeq := int64(4), int64(5)
	head.OpenContentEventID, head.OpenContentEventSeq = &contentID, &contentSeq
	head.OpenACLEventID, head.OpenACLEventSeq = &aclID, &aclSeq
	if got := head.OpenEventID(model.ChangeStreamContent); got == nil || *got != contentID {
		t.Fatalf("content pointer = %v", got)
	}
	if got := head.OpenEventID(model.ChangeStreamACL); got == nil || *got != aclID {
		t.Fatalf("acl pointer = %v", got)
	}
	if got := head.OpenEventID("metadata"); got != nil {
		t.Fatalf("an unknown stream must not resolve to a pointer, got %q", *got)
	}
	if got := head.OpenEventSeq("metadata"); got != nil {
		t.Fatalf("an unknown stream must not resolve to a sequence, got %d", *got)
	}
}

func strPtr(s string) *string { return &s }

// TestChangeEventBindingIDFitsOwnershipKey pins the one width in the change-event
// schema that is not free to choose (doc/340 S4).
//
// `binding_id` is written from `rgx_connector.source_ownership_key`, whose shape is
// fixed by connectorid.OwnershipKey: "src:v1:" plus 64 hex characters, i.e. 71 bytes
// today. Declaring the column narrower than its own producer is silently survivable
// on SQLite (text is unbounded there) and fatal on PostgreSQL, where the first real
// connector scan dies with SQLSTATE 22001 and takes the checkpoint of its batch down
// with the transaction. So the assertion is made against the producer, not against a
// round number: whoever shortens the tag, or lengthens the key format, is told here.
func TestChangeEventBindingIDFitsOwnershipKey(t *testing.T) {
	field, ok := reflect.TypeOf(model.ChangeEvent{}).FieldByName("BindingID")
	if !ok {
		t.Fatal("model.ChangeEvent has no BindingID field")
	}
	tag := field.Tag.Get("gorm")
	width := gormSizeOf(t, tag)
	key := connectorid.OwnershipKey("tenant-1", "local_folder", "dataset-1", map[string]any{"root": "/srv/docs"})
	if len(key) > width {
		t.Fatalf("binding_id is varchar(%d) but OwnershipKey() is %d bytes (%q): PostgreSQL rejects the insert",
			width, len(key), key)
	}
	// The column also has to be at least as wide as the connector column it copies,
	// or two tables would disagree about how long one identity may be.
	connectorField, _ := reflect.TypeOf(model.Connector{}).FieldByName("SourceOwnershipKey")
	if connectorWidth := gormSizeOf(t, connectorField.Tag.Get("gorm")); connectorWidth > width {
		t.Fatalf("rgx_change_event.binding_id (varchar(%d)) is narrower than rgx_connector.source_ownership_key (varchar(%d))",
			width, connectorWidth)
	}
}

// gormSizeOf reads the `size:N` fragment out of a GORM column tag.
func gormSizeOf(t *testing.T, tag string) int {
	t.Helper()
	for _, fragment := range strings.Split(tag, ";") {
		fragment = strings.TrimSpace(fragment)
		if !strings.HasPrefix(fragment, "size:") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(fragment, "size:"))
		if err != nil {
			t.Fatalf("unreadable size in tag %q: %v", tag, err)
		}
		return n
	}
	t.Fatalf("tag %q declares no size", tag)
	return 0
}
