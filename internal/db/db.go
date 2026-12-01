// Package db manages the operational (shadow) store connection.
package db

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/ragflow-x/ragflow-x/internal/config"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// withSQLitePragmas appends connection-level SQLite pragmas that are safe for
// production development setups and tests alike: WAL journaling (readers do
// not block the writer, far fewer fsyncs), NORMAL synchronous mode (the
// recommended pairing with WAL) and a busy timeout so transient lock
// contention waits instead of failing immediately. Pragmas already supplied
// by the caller win over the defaults.
func withSQLitePragmas(dsn string) (string, error) {
	base, query := dsn, ""
	if i := strings.IndexByte(dsn, '?'); i >= 0 {
		base, query = dsn[:i], dsn[i+1:]
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		// Not a parseable query string; open the DSN as-is.
		return dsn, nil
	}
	// journal_mode(WAL) is the first half of the pair the comment above
	// describes and was missing: without it every commit fsyncs the rollback
	// journal, which costs ~200ms per write on the Windows CI runner (the
	// migration seed inserts alone then take minutes per test database).
	defaults := []string{"busy_timeout(5000)", "synchronous(NORMAL)"}
	if !sqliteMemoryDSN(base, values) {
		// An in-memory database has no journal file, so sqlite rejects WAL there.
		defaults = append(defaults, "journal_mode(WAL)")
	}
	for _, def := range defaults {
		name := def[:strings.IndexByte(def, '(')]
		direct := values["_"+name]
		covered := len(direct) > 0
		for _, p := range values["_pragma"] {
			if strings.HasPrefix(p, name+"(") {
				covered = true
				break
			}
		}
		if !covered {
			values.Add("_pragma", def)
		}
	}
	return base + "?" + values.Encode(), nil
}

// sqliteMemoryDSN reports whether the DSN names a private or shared in-memory
// database, where journal_mode(WAL) does not apply.
func sqliteMemoryDSN(base string, values url.Values) bool {
	if strings.Contains(base, ":memory:") || strings.Contains(base, "mode=memory") {
		return true
	}
	return strings.EqualFold(values.Get("mode"), "memory")
}

// Open creates a GORM connection based on configuration. Supported drivers:
// "postgres" and "sqlite" (sqlite is for local development and tests).
//
// For postgres, a DSN that is a postgres URL or pgx keyword/value string is the
// connection and the discrete fields are not consulted (dsn.go states the rules).
func Open(cfg config.Database) (*gorm.DB, error) {
	return open(cfg, credentials{}, gormlogger.Warn)
}

// OpenAs behaves like Open but connects as an explicitly named role. It exists for
// the migration/runtime privilege split: with a DSN the credentials live inside the
// connection string, so replacing `cfg.User` and calling Open would migrate as the
// runtime role and then verify privileges for a role the process never used.
func OpenAs(cfg config.Database, user, password string) (*gorm.DB, error) {
	return open(cfg, credentials{user: user, password: password}, gormlogger.Warn)
}

// OpenQuiet behaves like Open but never writes the driver's own error into the
// log. Connectivity probes use it: their outcome is reported to the caller (the
// setup wizard prints the driver message in the UI), so an unpack-and-run
// archive that cannot reach the built-in placeholder database must not paint an
// ANSI-red "failed to initialize database" block on the console before the
// wizard has even opened.
func OpenQuiet(cfg config.Database) (*gorm.DB, error) {
	return open(cfg, credentials{}, gormlogger.Silent)
}

func open(cfg config.Database, cred credentials, logLevel gormlogger.LogLevel) (*gorm.DB, error) {
	var dialector gorm.Dialector
	switch cfg.Driver {
	case "postgres":
		dsn, err := postgresDSN(cfg, cred)
		if err != nil {
			return nil, err
		}
		dialector = postgres.Open(dsn)
	case "sqlite":
		dsn := cfg.DSN
		if dsn == "" {
			dsn = "file:./ragflow-x.db?cache=shared"
		}
		dsn, err := withSQLitePragmas(dsn)
		if err != nil {
			return nil, err
		}
		dialector = sqlite.Open(dsn)
	default:
		return nil, fmt.Errorf("unsupported database driver: %s", cfg.Driver)
	}

	gdb, err := gorm.Open(dialector, &gorm.Config{
		Logger: gormlogger.Default.LogMode(logLevel),
	})
	if err != nil {
		return nil, err
	}

	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, err
	}
	maxOpen := cfg.MaxOpenConns
	maxIdle := cfg.MaxIdleConns
	if cfg.Driver == "sqlite" {
		if maxOpen <= 0 {
			maxOpen = 1
		}
		if maxIdle < 0 {
			maxIdle = 1
		}
		// MaxIdleConns(0) would drop the pool after every query, forcing a
		// fresh SQLite file connection per query. Keep the single connection
		// cached by default.
		if maxIdle == 0 {
			maxIdle = maxOpen
		}
	} else {
		if maxOpen <= 0 {
			maxOpen = 25
		}
		if maxIdle < 0 {
			maxIdle = 5
		}
		if maxIdle == 0 {
			maxIdle = maxOpen
		}
		if maxIdle > maxOpen {
			maxIdle = maxOpen
		}
	}
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxIdle)
	if cfg.ConnMaxLifetimeSec > 0 {
		sqlDB.SetConnMaxLifetime(time.Duration(cfg.ConnMaxLifetimeSec) * time.Second)
	}
	if cfg.ConnMaxIdleTimeSec > 0 {
		sqlDB.SetConnMaxIdleTime(time.Duration(cfg.ConnMaxIdleTimeSec) * time.Second)
	}
	return gdb, nil
}
