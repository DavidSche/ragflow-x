package db

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ragflow-x/ragflow-x/internal/config"
)

// This file is the one place that answers "which database does this configuration
// actually point at", for the postgres driver. It exists because the answer used to
// be "the discrete fields, always": `Database.DSN` was read by the sqlite branch
// only, so `RGX_DB_DSN=postgres://…` — the form every operator, every CI workflow
// and doc/environment/10 used — was accepted, stored, and then ignored. A knob that
// is read by nothing is indistinguishable from a knob that works until the day you
// need it to have worked (doc/develop/306 §「墓碑」, and this slice's doc/346 §0).
//
// Three rules, in this order, and no fourth:
//
//  1. A DSN that is a postgres URL (`postgres://`, `postgresql://`) or pgx
//     keyword/value form is the connection. The discrete host/port/name/sslmode
//     fields are not consulted: one source of truth, not a blend of two.
//  2. A DSN that is a sqlite name (`file:…`, `sqlite://…`, `:memory:`, a bare path)
//     is not a postgres connection. It is ignored, because the shipped defaults and
//     every config file written before this change carry `file:./ragflow-x.db` next
//     to `driver: postgres`; refusing those would turn an upgrade into an outage
//     for a field that was never read anyway.
//  3. Anything else (a `mysql://` URL, a typo'd scheme) is an error, and the error
//     names the scheme and nothing else — a DSN carries a password, so it must never
//     be echoed into a startup error that lands in a log or a GitHub Actions
//     annotation.
//
// Credentials have one extra rule because the migration/runtime role split needs it:
// when the DSN carries no userinfo, the discrete user/password fill it in (so a
// password can stay out of the URL); when it does carry userinfo, that wins — unless
// the caller explicitly opens *as* another role (OpenAs), which is how setup migrates
// as the privileged role while the process later runs as the unprivileged one.

// credentials is an explicit role override. Zero value means "whatever the
// configuration says", which is what Open/OpenQuiet use.
type credentials struct {
	user     string
	password string
}

func (c credentials) set() bool { return c.user != "" }

// errDSNKeywordCredentials is returned when a caller asks to open as another role
// but the DSN is in keyword/value form. Rewriting `user=` inside a libpq string
// means re-implementing its escaping rules to change one field; asking for the URL
// form is a smaller, checkable requirement than a second parser that is almost right.
var errDSNKeywordCredentials = fmt.Errorf(
	"cannot open a keyword/value postgres dsn as a different role: use a postgres:// url when separating migration and runtime roles")

// postgresDSN returns what the postgres driver should dial.
func postgresDSN(cfg config.Database, cred credentials) (string, error) {
	// The keyword/value form is built from the discrete fields, and two details there
	// are not cosmetic:
	//
	//   - escaping: an unquoted password with a space silently becomes two parameters,
	//     and the driver then complains about a parameter it has never heard of, which
	//     reads like an operator's mistake rather than a bug here;
	//   - omission: a key that was never set is left out instead of emitted empty
	//     (`sslmode=` is not "prefer", it is unparseable), so a hand-written config
	//     that only fills host/user/password/name still dials with the driver's own
	//     defaults for the rest.
	fromFields := func() string {
		user, password := cfg.User, cfg.Password
		if cred.set() {
			user, password = cred.user, cred.password
		}
		pairs := make([]string, 0, 6)
		add := func(key, value string) {
			if value == "" {
				return
			}
			pairs = append(pairs, key+"="+quoteKeywordValue(value))
		}
		add("host", cfg.Host)
		if cfg.Port > 0 {
			add("port", strconv.Itoa(cfg.Port))
		}
		add("user", user)
		add("password", password)
		add("dbname", cfg.Name)
		add("sslmode", cfg.SSLMode)
		return strings.Join(pairs, " ")
	}

	raw := strings.TrimSpace(cfg.DSN)
	if raw == "" || isSQLiteDSNForm(raw) {
		return fromFields(), nil
	}

	if parsed, ok := parsePostgresURL(raw); ok {
		if cred.set() {
			parsed.User = url.UserPassword(cred.user, cred.password)
		} else if parsed.User == nil && cfg.User != "" {
			// A URL without userinfo is a common way to keep the password out of the
			// environment; fill the role in from the fields rather than letting libpq
			// fall back to the operating-system user (which is never the intended
			// database role in a container).
			parsed.User = url.UserPassword(cfg.User, cfg.Password)
		}
		return parsed.String(), nil
	}

	if looksLikeKeywordValue(raw) {
		if cred.set() {
			return "", errDSNKeywordCredentials
		}
		return raw, nil
	}

	return "", fmt.Errorf("database dsn scheme %q is not supported by the postgres driver: use postgres://user:pass@host:port/name?sslmode=…", dsnScheme(raw))
}

// PostgresRole reports the role the postgres driver will connect as. Setup uses it
// for the one guard that must compare the migration role with the runtime role:
// comparing the configured field with itself would pass while the DSN named a
// completely different role.
func PostgresRole(cfg config.Database) string {
	if parsed, ok := parsePostgresURL(strings.TrimSpace(cfg.DSN)); ok {
		if parsed.User != nil && parsed.User.Username() != "" {
			return parsed.User.Username()
		}
	}
	return cfg.User
}

// isSQLiteDSNForm reports whether the DSN names a sqlite database. Kept as one
// named predicate because rule 2 above is a compatibility promise, not dead code:
// deleting it because "postgres never reads a file: DSN" would break every config
// file written while the field was a sqlite-only field.
func isSQLiteDSNForm(dsn string) bool {
	lower := strings.ToLower(dsn)
	if strings.Contains(lower, ":memory:") || strings.Contains(lower, "mode=memory") {
		return true
	}
	for _, prefix := range []string{"file:", "sqlite:", "sqlite3:"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	// A bare filesystem path has no scheme and no parameter grammar.
	return !strings.Contains(dsn, "://") && !strings.Contains(dsn, "=")
}

func parsePostgresURL(dsn string) (*url.URL, bool) {
	if dsn == "" {
		return nil, false
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Host == "" {
		return nil, false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "postgres", "postgresql":
		return parsed, true
	default:
		return nil, false
	}
}

func looksLikeKeywordValue(dsn string) bool {
	if strings.Contains(dsn, "://") {
		return false
	}
	return strings.Contains(dsn, "=")
}

// dsnScheme returns just the scheme, for error messages. It deliberately returns
// "unknown" rather than a fragment of the string: the error may be printed on a
// console the operator pastes into a ticket.
func dsnScheme(dsn string) string {
	i := strings.Index(dsn, "://")
	if i <= 0 {
		return "unknown"
	}
	return strings.ToLower(dsn[:i])
}

// quoteKeywordValue renders one libpq keyword/value parameter, escaping what libpq
// treats as syntax. Values that need no quoting stay bare so existing logs and
// operator expectations do not change shape.
func quoteKeywordValue(value string) string {
	if value != "" && !strings.ContainsAny(value, " '\\\t\n\r") {
		return value
	}
	escaped := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value)
	return "'" + escaped + "'"
}

// IsSQLiteDSNForm reports whether a DSN names a sqlite database. It is exported for
// the one caller that must not overwrite a postgres DSN with a form default: the
// system-configuration page submits its sqlite placeholder for every driver, and the
// setup wizard persists whatever it is given.
func IsSQLiteDSNForm(dsn string) bool { return isSQLiteDSNForm(strings.TrimSpace(dsn)) }

// CheckPostgresConfig reports whether the postgres settings can be dialled at all,
// using the same parser the driver uses. Setup calls it before persisting a
// configuration: a form that saves a DSN nobody can parse costs an operator a restart
// and a log, and a log is where the reason is least likely to be read.
func CheckPostgresConfig(cfg config.Database) error {
	dsn, err := postgresDSN(cfg, credentials{})
	if err != nil {
		return err
	}
	if _, err := pgconn.ParseConfig(dsn); err != nil {
		// ParseConfigError redacts the password it may otherwise echo.
		return fmt.Errorf("postgres connection settings are not usable: %w", err)
	}
	return nil
}
