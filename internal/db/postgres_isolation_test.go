package db

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
)

// isolatedPostgresDB opens a fresh, per-test PostgreSQL database and returns a
// migrated-ready gorm handle pointed at it, registering cleanup so the database
// is dropped when the test finishes.
//
// Why per-test isolation: several PostgreSQL contract tests used to connect to
// the shared RGX_TEST_POSTGRES_DSN base database directly and mutate it
// (Migrate + seeded business rows). Under `go test -shuffle=on` the leftover
// schema/data from one test surfaced in another — e.g. the release-candidate
// pagination contract failed in 0.01s because the shared base had no/lost
// schema, and migration-invariant tests hit UNIQUE collisions against rows a
// sibling left behind. Each test now owns its database, so no test can observe
// another's mutation regardless of visit order (doc/283 §2).
//
// The handle is returned open; callers must still run Migrate/MigrateTo as they
// did before. Cleanup order: database drop happens via t.Cleanup (LIFO), after
// the gorm handle is closed.
//
// The admin connection is closed by a cleanup too, and registered *before* the drop so
// that LIFO runs it last: closing it with `defer` (as this did) closed it as soon as the
// helper returned, so the drop executed against a closed *sql.DB, its error was
// discarded by the `_ =`, and the database stayed behind forever. A drill box accumulated
// 36 of them without one word of complaint — a cleanup that cannot run and never says so
// is worse than no cleanup, because it reads as one.
func isolatedPostgresDB(t *testing.T) *gorm.DB {
	t.Helper()
	_, gdb := isolatedPostgresDSN(t)
	return gdb
}

// isolatedPostgresDSN is isolatedPostgresDB plus the connection string, for the one
// contract that must dial the isolated database a second time as a different role
// (SC-PG-001, the runtime privilege baseline): it needs the address, not only a handle.
// isolatedPostgresSeq disambiguates database names between parallel contracts.
var isolatedPostgresSeq int64

func isolatedPostgresDSN(t *testing.T) (string, *gorm.DB) {
	t.Helper()
	// Parallel on purpose: every caller gets its own database and the package shares no
	// mutable state with them (no t.Setenv anywhere in internal/db), so the sixteen
	// contracts can replay their migrations at the same time instead of queueing behind
	// each other. `internal/db` was the last long pole of `s07` at 350 s wall, ~19 s per
	// contract spent in DDL round trips (doc/develop/352).
	t.Parallel()
	baseDSN := os.Getenv("RGX_TEST_POSTGRES_DSN")
	if strings.TrimSpace(baseDSN) == "" {
		t.Skip("set RGX_TEST_POSTGRES_DSN to run the PostgreSQL contract")
	}
	admin, err := sql.Open("pgx", baseDSN)
	if err != nil {
		t.Fatalf("open postgres admin: %v", err)
	}
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Logf("close postgres admin: %v", err)
		}
	})
	if err := admin.Ping(); err != nil {
		t.Fatalf("ping postgres admin: %v", err)
	}
	// The clock alone is not unique here: Windows' wall clock granularity is coarser than
	// the gap between two parallel tests, and two contracts then ask for the same database
	// name and one of them loses with a 23505 on pg_database_datname_index. The counter is
	// what makes the name unique; the timestamp is only there to stay readable.
	name := strings.ToLower(fmt.Sprintf("rgx_db_contract_%x_%d",
		time.Now().UnixNano(), atomic.AddInt64(&isolatedPostgresSeq, 1)))
	if err := createPostgresDatabase(admin, name, ""); err != nil {
		t.Fatalf("create isolated postgres database %s: %v", name, err)
	}
	isolatedDSN := swapPostgresDatabase(baseDSN, name)
	gdb, err := openPostgresContractDB(isolatedDSN)
	if err != nil {
		_ = dropPostgresDatabase(admin, name)
		t.Fatalf("open isolated postgres database %s: %v", name, err)
	}
	t.Cleanup(func() {
		// Not `_ =`: a failed drop is residue on a shared drill box, and the only
		// way anyone learns about it is this line.
		if err := dropPostgresDatabase(admin, name); err != nil {
			t.Logf("drop isolated postgres database %s: %v (residue left behind)", name, err)
		}
	})
	// Registered after the drop so LIFO closes the handle first: the drop then has no
	// connection of ours to fight (it still uses WITH (FORCE) for stray sessions).
	t.Cleanup(func() { _ = closePostgresContractDB(gdb) })
	return isolatedDSN, gdb
}
