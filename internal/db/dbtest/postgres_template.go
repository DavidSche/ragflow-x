package dbtest

// Template clones: "a migrated database" without replaying the migration.
//
// Measured on the drill box (2026-12-02, PostgreSQL 16 over the LAN):
//
//	CREATE DATABASE                39 ms
//	db.Migrate (fresh, empty)     18.9 s   <- ~200 DDL migrations, one round trip each
//	db.Migrate (already applied)  770 ms   <- idempotent replay, version check per migration
//	CREATE DATABASE ... TEMPLATE   185 ms  <- PostgreSQL copies files, it does not replay DDL
//
// internal/repository alone pays the 18.9 s thirty-four times (one per contract), which is
// 707 s of a 732 s `s07` row. A contract that only needs "a database with the schema" does
// not need to *derive* the schema: it can clone one that was derived once.
//
// What must keep using PostgresDSN: the migration contracts themselves. They assert what a
// migration does starting from nothing, and a clone of a fully migrated database would let
// every one of them pass while doing nothing (doc/develop/304 E194's cousin: a green that
// measured the wrong thing).

import (
	"database/sql"
	"fmt"
	"hash/fnv"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
)

// Target is a database handed to a template build function. It carries both shapes because
// callers differ: some open gorm with a DSN, others must walk db.Open with config.Database
// (the path cmd/server takes, pool settings included).
type Target struct {
	dsn string
	cfg config.Database
}

// DSN is the connection-string form.
func (t Target) DSN() string { return t.dsn }

// Database is the config.Database form.
func (t Target) Database() config.Database { return t.cfg }

// PostgresTemplate returns an isolated database that is already migrated, cloned from a
// template built once per (prefix, fingerprint).
//
// build runs at most once per fingerprint per cluster — in whichever process asks first —
// and receives an *empty* database, exactly like PostgresDSN hands out. fingerprint must
// change whenever the schema changes (pass the migration version, not a timestamp): that
// is what makes the same commit reuse the same template across runs.
//
// The template's name carries the fingerprint, so a new migration selects a different
// template instead of quietly testing the previous schema. A template is reused only when
// its marker table says the build finished; a run killed mid-migration leaves a corpse,
// and a corpse gets rebuilt rather than cloned.
func PostgresTemplate(tb testing.TB, prefix, fingerprint string, build func(tb testing.TB, target Target)) Target {
	tb.Helper()
	base := postgresBaseURL(tb)
	admin := postgresAdminPool(tb, base)

	template := postgresTemplateName(prefix, fingerprint)
	// An advisory lock, not a lock table: `go test ./...` runs packages in parallel, and two
	// of them can reach an unbuilt template at the same moment. The loser must wait for a
	// *finished* template, not clone one that is still being migrated.
	lock := advisoryKey(template)
	if _, err := admin.Exec("SELECT pg_advisory_lock($1)", lock); err != nil {
		tb.Fatalf("lock postgres template %s: %v", template, err)
	}
	defer func() { _, _ = admin.Exec("SELECT pg_advisory_unlock($1)", lock) }()

	if !templateReady(tb, base, template, fingerprint) {
		dropTemplatesWithPrefix(tb, admin, prefix, template)
		if _, err := admin.Exec("CREATE DATABASE " + template); err != nil {
			tb.Fatalf("create postgres template %s: %v", template, err)
		}
		build(tb, targetFor(base, template))
		// A caller that forgot to close its pool leaves a session attached, and CREATE
		// DATABASE ... TEMPLATE then refuses — reported as a clone error, which is not what
		// the reader needs to hear.
		terminateSessions(tb, admin, template)
		markTemplateBuilt(tb, base, template, fingerprint)
	}

	clone := postgresDatabaseName(prefix)
	if _, err := admin.Exec("CREATE DATABASE " + clone + " TEMPLATE " + template); err != nil {
		tb.Fatalf("clone postgres template %s into %s: %v", template, clone, err)
	}
	tb.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE IF EXISTS " + clone + " WITH (FORCE)"); err != nil {
			tb.Logf("drop cloned postgres database %s: %v (residue left behind)", clone, err)
		}
	})
	return targetFor(base, clone)
}

// markTemplateBuilt records that the template finished migrating. Written through the
// template's own connection so it lands in the template's files before any clone is taken.
func markTemplateBuilt(tb testing.TB, base *url.URL, template, fingerprint string) {
	tb.Helper()
	conn, err := sql.Open("pgx", targetFor(base, template).dsn)
	if err != nil {
		tb.Fatalf("open postgres template %s to mark it built: %v", template, err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Exec("CREATE TABLE IF NOT EXISTS rgx_test_template_marker (fingerprint text NOT NULL)"); err != nil {
		tb.Fatalf("create marker table in %s: %v", template, err)
	}
	if _, err := conn.Exec("DELETE FROM rgx_test_template_marker"); err != nil {
		tb.Fatalf("clear marker in %s: %v", template, err)
	}
	if _, err := conn.Exec("INSERT INTO rgx_test_template_marker (fingerprint) VALUES ($1)", fingerprint); err != nil {
		tb.Fatalf("write marker in %s: %v", template, err)
	}
}

// templateReady reports whether the template exists *and* was built for this fingerprint.
func templateReady(tb testing.TB, base *url.URL, template, fingerprint string) bool {
	tb.Helper()
	conn, err := sql.Open("pgx", targetFor(base, template).dsn)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	var found string
	if err := conn.QueryRow("SELECT fingerprint FROM rgx_test_template_marker LIMIT 1").Scan(&found); err != nil {
		// Either the database does not exist, or it exists without a marker: a corpse from a
		// run killed mid-migration. Both mean "build it".
		return false
	}
	if found != fingerprint {
		tb.Logf("postgres template %s holds fingerprint %q, want %q: rebuilding", template, found, fingerprint)
		return false
	}
	return true
}

// dropTemplatesWithPrefix removes abandoned templates for the same prefix — an older
// fingerprint, or a half-built corpse — so residue stays at one template per prefix rather
// than one per version ever tested.
func dropTemplatesWithPrefix(tb testing.TB, admin *sql.DB, prefix, keep string) {
	tb.Helper()
	rows, err := admin.Query(
		"SELECT datname FROM pg_database WHERE datname LIKE $1 AND datname <> $2",
		postgresTemplatePrefix(prefix)+"%", keep)
	if err != nil {
		tb.Logf("list stale postgres templates: %v", err)
		return
	}
	var stale []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			stale = append(stale, name)
		}
	}
	_ = rows.Close()
	for _, name := range stale {
		terminateSessions(tb, admin, name)
		if _, err := admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)"); err != nil {
			tb.Logf("drop stale postgres template %s: %v", name, err)
		}
	}
}

// terminateSessions detaches anything still attached to a database.
func terminateSessions(tb testing.TB, admin *sql.DB, name string) {
	tb.Helper()
	if _, err := admin.Exec(
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()",
		name); err != nil {
		tb.Logf("detach sessions from %s: %v", name, err)
	}
}

// advisoryKey maps a template name onto a stable 64-bit advisory-lock key. A collision would
// only serialize two unrelated builds, never corrupt one.
func advisoryKey(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("rgx_template:" + name))
	return int64(h.Sum64())
}

// postgresTemplatePrefix is the stem every template for a prefix shares.
func postgresTemplatePrefix(prefix string) string {
	return "rgx_tpl_" + sanitizeIdentifier(prefix) + "_"
}

// postgresTemplateName = rgx_tpl_<prefix>_<fingerprint>, capped at PostgreSQL's 63 bytes.
// The fingerprint is what gets kept; the prefix is what gets truncated. Two fingerprints
// collapsing into one name would be worse than an unreadable name.
func postgresTemplateName(prefix, fingerprint string) string {
	const limit = 63
	tail := sanitizeIdentifier(fingerprint) // postgresTemplatePrefix already ends with "_"
	head := postgresTemplatePrefix(prefix)
	if len(head)+len(tail) > limit {
		keep := limit - len(tail)
		if keep < len("rgx_tpl_") {
			tail = tail[:limit-len("rgx_tpl_")]
			keep = limit - len(tail)
		}
		head = head[:keep]
	}
	return head + tail
}

// sanitizeIdentifier keeps [a-z0-9_]: CREATE DATABASE takes no placeholders, so the name is
// interpolated.
func sanitizeIdentifier(s string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			out.WriteRune(r)
		default:
			out.WriteByte('_')
		}
	}
	return out.String()
}

// targetFor builds the DSN/config pair pointing at one database on the base server.
func targetFor(base *url.URL, name string) Target {
	isolated := *base
	isolated.Path = "/" + name
	isolated.RawPath = ""

	port := 5432
	if raw := base.Port(); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			port = parsed
		}
	}
	user, password := "", ""
	if base.User != nil {
		user = base.User.Username()
		password, _ = base.User.Password()
	}
	sslMode := base.Query().Get("sslmode")
	if sslMode == "" {
		sslMode = "disable"
	}
	return Target{
		dsn: isolated.String(),
		cfg: config.Database{
			Driver: "postgres", Host: base.Hostname(), Port: port,
			User: user, Password: password, Name: name, SSLMode: sslMode,
		},
	}
}

// postgresBaseURL parses RGX_TEST_POSTGRES_DSN with the same rules the rest of this package
// uses: empty means skip, malformed means fail (a broken harness must not read as green).
func postgresBaseURL(tb testing.TB) *url.URL {
	tb.Helper()
	baseDSN := strings.TrimSpace(os.Getenv(PostgresDSNEnv))
	if baseDSN == "" {
		tb.Skipf("set %s to run the PostgreSQL contract", PostgresDSNEnv)
	}
	base, err := url.Parse(baseDSN)
	if err != nil || base.Host == "" || !strings.HasPrefix(base.Scheme, "postgres") {
		tb.Fatalf("%s must be a postgres:// URL, got %q", PostgresDSNEnv, baseDSN)
	}
	return base
}

// postgresAdminPool opens a pool on the base database and closes it with the test.
func postgresAdminPool(tb testing.TB, base *url.URL) *sql.DB {
	tb.Helper()
	admin, err := sql.Open("pgx", base.String())
	if err != nil {
		tb.Fatalf("open postgres admin: %v", err)
	}
	tb.Cleanup(func() { _ = admin.Close() })
	if err := admin.Ping(); err != nil {
		tb.Fatalf("ping postgres admin: %v", err)
	}
	return admin
}

// TemplateFingerprint is the conventional fingerprint for "the schema this commit ships".
// Callers pass the migration version themselves so that dbtest stays free of a dependency
// on internal/db: internal/db/sqlite_template_test.go is a `package db` test file that
// imports this package, so an import of db here would be a cycle.
//
// The version, not a timestamp: a timestamp would buy a fresh 18.9 s migration on every run
// and no correctness at all.
func TemplateFingerprint(migrationVersion int64) string {
	return fmt.Sprintf("v%d", migrationVersion)
}
