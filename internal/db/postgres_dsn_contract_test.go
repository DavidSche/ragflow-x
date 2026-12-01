package db_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
)

// These two contracts need a real server, and they need it for one reason only: the
// unit table in dsn_test.go proves which string the resolver *returns*, and a string
// is not a connection. The defect this slice fixes was invisible on both sides of that
// boundary — `RGX_DB_DSN=postgres://…` was accepted, stored, and never dialled — so the
// proof has to be a dial that only the DSN could have made.
//
// (doc/develop/304 §4 E179: a sweep whose findings have only ever been produced on a
// file database is evidence about that file database. Same rule, connection instead of
// query.)

// impossibleFields is a configuration that cannot connect to anything: TEST-NET-3
// (203.0.113.0/24) is reserved for documentation, port 1 is not a database port, and
// the role does not exist. If any of it reaches the network, the dial fails and the
// contract goes red for the right reason.
func impossibleFields() config.Database {
	return config.Database{
		Driver: "postgres", Host: "203.0.113.9", Port: 1,
		User: "nobody", Password: "irrelevant", Name: "does_not_exist", SSLMode: "require",
	}
}

func TestDatabaseDSNDialsWhatTheDSNSaysPostgreSQL(t *testing.T) {
	dsn := dbtest.PostgresDSN(t, "dsn_authority")
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("the fixture's own DSN does not parse: %v", err)
	}
	wantDatabase := strings.TrimPrefix(parsed.Path, "/")
	if wantDatabase == "" {
		t.Fatalf("fixture DSN names no database: %s", dsn)
	}
	if parsed.User == nil {
		t.Fatalf("fixture DSN carries no userinfo: %s", dsn)
	}
	wantRole := parsed.User.Username()
	wantPassword, _ := parsed.User.Password()

	cfg := impossibleFields()
	cfg.DSN = dsn

	gdb, err := db.Open(cfg)
	if err != nil {
		t.Fatalf("open with a DSN: %v (the discrete fields in this config cannot connect, so the DSN was not used)", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	var database, role string
	if err := gdb.Raw("SELECT current_database(), current_user").Row().Scan(&database, &role); err != nil {
		t.Fatalf("query identity: %v", err)
	}
	if database != wantDatabase {
		t.Fatalf("connected to %q, want the DSN's %q", database, wantDatabase)
	}
	if role != wantRole {
		t.Fatalf("connected as %q, want the DSN's %q", role, wantRole)
	}
	if got := db.PostgresRole(cfg); got != wantRole {
		t.Fatalf("PostgresRole = %q, want %q (setup's migration/runtime guard reads it)", got, wantRole)
	}

	t.Run("opens as an explicitly named role", func(t *testing.T) {
		// A role that does not exist proves the override reached the server: a client
		// that silently ignored it would have connected fine and reported success.
		if _, err := db.OpenAs(cfg, "rgx_role_that_does_not_exist", "irrelevant"); err == nil {
			t.Fatal("OpenAs with an absent role must fail: the override never reached the server")
		} else if !strings.Contains(err.Error(), "rgx_role_that_does_not_exist") {
			t.Fatalf("failure = %v, want it to name the role it tried", err)
		}

		// And the same role the DSN names still works through the rewrite path, so the
		// failure above is about the role, not about a broken URL rewrite.
		asSameRole, err := db.OpenAs(cfg, wantRole, wantPassword)
		if err != nil {
			t.Fatalf("OpenAs as the DSN's own role: %v", err)
		}
		t.Cleanup(func() {
			if sqlDB, err := asSameRole.DB(); err == nil {
				_ = sqlDB.Close()
			}
		})
		var roledBack string
		if err := asSameRole.Raw("SELECT current_user").Row().Scan(&roledBack); err != nil {
			t.Fatalf("query identity: %v", err)
		}
		if roledBack != wantRole {
			t.Fatalf("OpenAs role = %q, want %q", roledBack, wantRole)
		}
	})

	t.Run("a sqlite-form DSN leaves the discrete fields in charge", func(t *testing.T) {
		// Rule 2's compatibility promise, proven against the driver rather than against
		// the string: the connection must be attempted at the fields' address, which
		// here means it must fail fast instead of quietly opening a file.
		sqliteForm := config.Database{
			// Loopback with a closed port: refused immediately, so a broken rule 2 shows
			// up as a red contract instead of a two-minute TCP timeout.
			Driver: "postgres", Host: "127.0.0.1", Port: 1,
			User: "nobody", Password: "irrelevant", Name: "does_not_exist", SSLMode: "disable",
		}
		sqliteForm.DSN = "file:./ragflow-x.db?cache=shared"
		if _, err := db.Open(sqliteForm); err == nil {
			t.Fatal("a config whose fields cannot connect must not connect: the sqlite-form DSN was treated as a postgres DSN")
		}
	})
}
