package db

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ragflow-x/ragflow-x/internal/config"
)

// The resolver is a policy, so the tests are a table: which input decides where the
// driver dials, and which inputs are refused. Each row names the rule it pins
// (dsn.go's numbered list), because a future reader will otherwise "simplify" rule 2
// away and take every pre-existing config file with it.

func postgresFixture() config.Database {
	return config.Database{
		Driver: "postgres", Host: "db.internal", Port: 6543,
		User: "ragflow_x", Password: "s3cret", Name: "ragflow_x", SSLMode: "require",
	}
}

func TestPostgresDSNPrefersAURLOverTheDiscreteFields(t *testing.T) {
	cfg := postgresFixture()
	cfg.DSN = "postgres://app:pw@db.example:5432/prod?sslmode=verify-full"

	dsn, err := postgresDSN(cfg, credentials{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	parsed, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("the driver cannot parse what we produced: %v (%q)", err, dsn)
	}
	// Rule 1: one source of truth. A blend of the URL and the fields is what produced
	// this slice's bug in the first place (a URL silently read by nobody).
	if parsed.Host != "db.example" || parsed.Port != 5432 || parsed.Database != "prod" {
		t.Fatalf("dialled %s:%d/%s, want the URL's db.example:5432/prod", parsed.Host, parsed.Port, parsed.Database)
	}
	if parsed.User != "app" || parsed.Password != "pw" {
		t.Fatalf("role = %s/%s, want the URL's app/pw", parsed.User, parsed.Password)
	}
	// sslmode=verify-full travels in the URL's query string, where the discrete
	// SSLMode field cannot reach it.
	if parsed.TLSConfig == nil || parsed.TLSConfig.InsecureSkipVerify {
		t.Fatalf("sslmode=verify-full from the URL was not honoured: %+v", parsed.TLSConfig)
	}
}

func TestPostgresDSNKeepsTheKeywordValueForm(t *testing.T) {
	cfg := postgresFixture()
	cfg.DSN = "host=kv.internal port=5433 user=kv password=kvpw dbname=kvdb sslmode=disable"

	dsn, err := postgresDSN(cfg, credentials{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	parsed, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("the driver cannot parse what we produced: %v", err)
	}
	if parsed.Host != "kv.internal" || parsed.Database != "kvdb" || parsed.User != "kv" {
		t.Fatalf("dialled %s/%s as %s, want the keyword/value string's kv.internal/kvdb as kv", parsed.Host, parsed.Database, parsed.User)
	}
}

// Rule 2 is a compatibility promise. Every config file written before this slice has
// `dsn: file:./ragflow-x.db?cache=shared` next to `driver: postgres`, because that was
// the shipped default; refusing it would turn an upgrade into an outage.
func TestPostgresDSNIgnoresASQLiteFormDSN(t *testing.T) {
	for _, dsn := range []string{
		"file:./ragflow-x.db?cache=shared",
		"file:/var/lib/ragflow-x/ragflow-x.db?_pragma=busy_timeout(5000)",
		"sqlite:///tmp/x.db",
		"sqlite3:/tmp/x.db",
		":memory:",
		"./relative/ragflow-x.db",
		"  file:./padded.db  ",
	} {
		cfg := postgresFixture()
		cfg.DSN = dsn
		resolved, err := postgresDSN(cfg, credentials{})
		if err != nil {
			t.Fatalf("%q: a sqlite-form DSN must be ignored, not rejected: %v", dsn, err)
		}
		parsed, err := pgconn.ParseConfig(resolved)
		if err != nil {
			t.Fatalf("%q: %v", dsn, err)
		}
		if parsed.Host != cfg.Host || parsed.Database != cfg.Name || parsed.User != cfg.User {
			t.Fatalf("%q: dialled %s/%s as %s, want the discrete fields %s/%s as %s",
				dsn, parsed.Host, parsed.Database, parsed.User, cfg.Host, cfg.Name, cfg.User)
		}
	}
}

func TestPostgresDSNRefusesAnotherDriversURLWithoutEchoingIt(t *testing.T) {
	cfg := postgresFixture()
	cfg.DSN = "mysql://app:topsecret@db.example/prod"

	_, err := postgresDSN(cfg, credentials{})
	if err == nil {
		t.Fatal("a mysql URL must be refused: it names a driver this process cannot dial")
	}
	if !strings.Contains(err.Error(), "mysql") {
		t.Fatalf("error must name the scheme it refused: %v", err)
	}
	// A startup error lands in a log, a GitHub Actions annotation, a support ticket.
	if strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("error echoed the password: %v", err)
	}
}

func TestPostgresDSNFillsAnAnonymousURLFromTheFields(t *testing.T) {
	cfg := postgresFixture()
	cfg.DSN = "postgres://db.example:5432/prod?sslmode=disable"

	dsn, err := postgresDSN(cfg, credentials{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	parsed, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("the driver cannot parse what we produced: %v", err)
	}
	// Not libpq's fallback to the operating-system user: in a container that is
	// `root`, and the error it produces reads like a permissions problem in the
	// database rather than a missing role in the configuration.
	if parsed.User != cfg.User || parsed.Password != cfg.Password {
		t.Fatalf("role = %s/%s, want the fields' %s/%s", parsed.User, parsed.Password, cfg.User, cfg.Password)
	}
}

func TestPostgresDSNOpensAsAnotherRole(t *testing.T) {
	cfg := postgresFixture()
	cfg.DSN = "postgres://runtime:runtimepw@db.example:5432/prod?sslmode=disable"

	dsn, err := postgresDSN(cfg, credentials{user: "migrator", password: "migpw"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	parsed, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("the driver cannot parse what we produced: %v", err)
	}
	if parsed.User != "migrator" || parsed.Password != "migpw" {
		t.Fatalf("role = %s/%s, want the override migrator/migpw", parsed.User, parsed.Password)
	}
	if parsed.Host != "db.example" || parsed.Database != "prod" {
		t.Fatalf("the override must not move the connection: dialled %s/%s", parsed.Host, parsed.Database)
	}
	if got := PostgresRole(cfg); got != "runtime" {
		t.Fatalf("PostgresRole = %q, want the URL's runtime role (setup compares it with the migration role)", got)
	}
}

func TestPostgresDSNRefusesARoleOverrideOnKeywordValue(t *testing.T) {
	cfg := postgresFixture()
	cfg.DSN = "host=kv.internal user=runtime dbname=kvdb"

	_, err := postgresDSN(cfg, credentials{user: "migrator", password: "migpw"})
	if err == nil {
		t.Fatal("rewriting user= inside libpq syntax must be refused, not attempted")
	}
	if !strings.Contains(err.Error(), "postgres://") {
		t.Fatalf("the refusal must say which form works: %v", err)
	}
}

func TestPostgresDSNQuotesKeywordValues(t *testing.T) {
	cfg := postgresFixture()
	cfg.Password = `pa ss'wo\rd`
	cfg.DSN = ""

	dsn, err := postgresDSN(cfg, credentials{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !strings.Contains(dsn, `password='pa ss\'wo\\rd'`) {
		t.Fatalf("keyword/value form did not quote the password: %s", dsn)
	}
	// The point of quoting is not the string, it is that the driver reads one
	// parameter where an unquoted value would have produced three.
	parsed, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("the driver cannot parse the quoted form: %v", err)
	}
	if parsed.Password != cfg.Password {
		t.Fatalf("password round-tripped as %q, want %q", parsed.Password, cfg.Password)
	}
	if parsed.Host != cfg.Host || int(parsed.Port) != cfg.Port || parsed.Database != cfg.Name {
		t.Fatalf("dialled %s:%d/%s, want %s:%d/%s", parsed.Host, parsed.Port, parsed.Database, cfg.Host, cfg.Port, cfg.Name)
	}
}

func TestCheckPostgresConfigRejectsAnUnparseableDSN(t *testing.T) {
	cfg := postgresFixture()
	cfg.DSN = "postgres://db.example:5432/prod?sslmode=nonsense"

	err := CheckPostgresConfig(cfg)
	if err == nil {
		t.Fatal("sslmode=nonsense must be refused by the driver's own parser before it is persisted")
	}
	if !strings.Contains(err.Error(), "not usable") {
		t.Fatalf("error = %v, want it to say the settings cannot be dialled", err)
	}

	ok := postgresFixture()
	if err := CheckPostgresConfig(ok); err != nil {
		t.Fatalf("the discrete-field configuration must still validate: %v", err)
	}
}
