package dbtest

// Isolated PostgreSQL databases for contracts that can only fail on the production
// dialect.
//
// The sqlite side of this package exists because replaying the migration in every test is
// slow. This file exists for a different reason: a whole class of defect is invisible on
// sqlite. `MIN(timestamp)` comes back as time.Time from the pgx driver and as a string from
// sqlite; `varchar(32)` rejects values sqlite accepts; `ORDER BY observed_at DESC` sorts
// instants on timestamptz and text on sqlite. A guard that only ever runs on sqlite can be
// green while production reads every dead letter's age as null (doc/develop/304 §4 E179).
//
// So each caller gets its own database, migrated, and dropped afterwards. The drop is
// registered as a cleanup *after* the admin pool's own cleanup, which is what makes the
// ordering work: cleanups run LIFO, so the pool outlives the drop instead of dying with a
// `defer` the moment this helper returns. That mistake cost a drill box 36 databases and
// said nothing for three weeks — hence the explicit log line when a drop fails.

import (
	"database/sql"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver sql.Open needs
)

// PostgresDSNEnv names the base DSN. Every PostgreSQL contract in the tree reads it, so a
// machine without the drill box skips instead of failing.
const PostgresDSNEnv = "RGX_TEST_POSTGRES_DSN"

// PostgresDSN returns a DSN for a freshly created, empty PostgreSQL database and registers
// its removal. The database is *not* migrated: callers that go through db.Migrate do it
// themselves, and the ones opening gorm directly do too.
//
// Use it where the code under test takes a DSN (gorm.Open(postgres.Open(dsn))). Where the
// code under test takes config.Database — db.Open, i.e. the path the server walks — use
// PostgresDatabase instead of hand-parsing this string back into fields.
func PostgresDSN(tb testing.TB, prefix string) string {
	tb.Helper()
	return newIsolatedPostgres(tb, prefix).dsn
}

// PostgresDatabase returns the same kind of isolated database as a config.Database.
func PostgresDatabase(tb testing.TB, prefix string) config.Database {
	tb.Helper()
	return newIsolatedPostgres(tb, prefix).cfg
}

type isolatedPostgres struct {
	dsn string
	cfg config.Database
}

func newIsolatedPostgres(tb testing.TB, prefix string) isolatedPostgres {
	tb.Helper()
	baseDSN := strings.TrimSpace(os.Getenv(PostgresDSNEnv))
	if baseDSN == "" {
		tb.Skipf("set %s to run the PostgreSQL contract", PostgresDSNEnv)
	}
	base, err := url.Parse(baseDSN)
	if err != nil || base.Host == "" || !strings.HasPrefix(base.Scheme, "postgres") {
		// Fatal, not skip: a misspelt DSN is a broken harness, and skipping would let the
		// contract report green while never having run.
		tb.Fatalf("%s must be a postgres:// URL, got %q", PostgresDSNEnv, baseDSN)
	}

	admin, err := sql.Open("pgx", baseDSN)
	if err != nil {
		tb.Fatalf("open postgres admin: %v", err)
	}
	// Registered first, so LIFO runs it last: the drop below still has a live pool.
	tb.Cleanup(func() {
		if err := admin.Close(); err != nil {
			tb.Logf("close postgres admin: %v", err)
		}
	})
	if err := admin.Ping(); err != nil {
		tb.Fatalf("ping postgres admin: %v", err)
	}

	name := postgresDatabaseName(prefix)
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		tb.Fatalf("create isolated postgres database %s: %v", name, err)
	}
	tb.Cleanup(func() {
		// WITH (FORCE) covers sessions the test forgot to close (PG 13+); without it a
		// leaked handle turns the drop into `database is being accessed by other users`
		// and the database stays behind. Not `_ =`: that is exactly how 36 of them piled
		// up silently.
		if _, err := admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)"); err != nil {
			tb.Logf("drop isolated postgres database %s: %v (residue left behind)", name, err)
		}
	})

	isolated := *base
	isolated.Path = "/" + name
	isolated.RawPath = ""

	port := 5432
	if raw := base.Port(); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			tb.Fatalf("%s has a non-numeric port %q", PostgresDSNEnv, raw)
		}
		port = parsed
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
	return isolatedPostgres{
		dsn: isolated.String(),
		cfg: config.Database{
			Driver: "postgres", Host: base.Hostname(), Port: port,
			User: user, Password: password, Name: name, SSLMode: sslMode,
		},
	}
}

// postgresDatabaseName keeps the name inside PostgreSQL's 63-byte identifier limit while
// staying readable: rgx_<prefix>_<12 hex>. The suffix is what keeps parallel packages from
// colliding, and it survives the truncation because it is added after the prefix is capped.
func postgresDatabaseName(prefix string) string {
	var stem strings.Builder
	stem.WriteString("rgx_")
	for _, r := range strings.ToLower(prefix) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			stem.WriteRune(r)
		default:
			stem.WriteByte('_')
		}
	}
	unique := strings.ReplaceAll(id.New(), "-", "")
	if len(unique) > 12 {
		unique = unique[:12]
	}
	suffix := "_" + unique
	const limit = 63
	head := stem.String()
	if len(head)+len(suffix) > limit {
		head = head[:limit-len(suffix)]
	}
	return head + suffix
}
