package db

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"gorm.io/gorm"
)

// The schema in these tests is the same for every case, and replaying all
// migration steps per test costs minutes once the pure-Go sqlite driver runs
// under -race (nightly 2026-11-11: internal/db took 1556s; 2027-01-02: all 235
// steps still took ~46s even after the version-set lookup and RBAC reconcile
// stopped rescanning/replacing every row). Build checkpoint snapshots once per
// test binary and hand out copies instead.
//
// A package-local helper (rather than internal/db/dbtest) is required: dbtest
// imports this package, so using it from package db's own tests would be an
// import cycle.
const sqliteTemplateStep = 10

var (
	testTemplateOnce sync.Once
	testTemplatePath string
	testTemplateErr  error

	versionedTemplateOnce sync.Once
	versionedTemplateDir  string
	versionedAnchors      map[int64]string
	versionedTemplateErr  error
	versionedTargetMu     sync.Mutex
	versionedTargetPaths  map[int64]string
)

func migratedSQLiteTemplate() (string, error) {
	testTemplateOnce.Do(func() {
		testTemplatePath, testTemplateErr = versionedSQLiteTemplate(LatestMigrationVersion())
	})
	return testTemplatePath, testTemplateErr
}

// versionedSQLiteTemplate builds the full migration chain once from version 0,
// checkpointing a snapshot at every sqliteTemplateStep version (and at the
// latest version, which is built with Migrate so the startup RBAC seed and
// platform-tenant check run exactly as they do in production). A snapshot for
// an exact MigrateTo target is then derived from the closest lower anchor by
// applying only the remaining migrations once and cached for the rest of the
// test binary. Tests keep calling MigrateTo(gdb, target) on their own copy:
// it becomes an applied-version check because the copy already sits at target.
func versionedSQLiteTemplate(target int64) (string, error) {
	versionedTemplateOnce.Do(buildVersionedSQLiteTemplates)
	if versionedTemplateErr != nil {
		return "", versionedTemplateErr
	}
	latest := LatestMigrationVersion()
	if target > latest {
		target = latest
	}
	if target < 0 {
		target = 0
	}
	if path, ok := versionedAnchors[target]; ok {
		return path, nil
	}
	if !migrationTargetExists(target) {
		return "", fmt.Errorf("unknown migration target %d", target)
	}

	versionedTargetMu.Lock()
	defer versionedTargetMu.Unlock()
	if path, ok := versionedTargetPaths[target]; ok {
		return path, nil
	}
	baseVersion := (target / sqliteTemplateStep) * sqliteTemplateStep
	basePath, ok := versionedAnchors[baseVersion]
	if !ok {
		return "", fmt.Errorf("missing sqlite template anchor %d", baseVersion)
	}
	path := filepath.Join(versionedTemplateDir, fmt.Sprintf("target-%d.db", target))
	if err := copyTemplateFile(basePath, path); err != nil {
		return "", fmt.Errorf("copy sqlite template anchor %d: %w", baseVersion, err)
	}
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: path})
	if err != nil {
		return "", fmt.Errorf("open sqlite template target %d: %w", target, err)
	}
	if err := MigrateTo(gdb, target); err != nil {
		_ = closeTemplateConnection(gdb)
		return "", fmt.Errorf("build sqlite template target %d: %w", target, err)
	}
	if err := checkpointTemplate(gdb, path); err != nil {
		return "", err
	}
	versionedTargetPaths[target] = path
	return path, nil
}

func buildVersionedSQLiteTemplates() {
	dir, err := os.MkdirTemp("", "rgx-db-templates-")
	if err != nil {
		versionedTemplateErr = err
		return
	}
	versionedTemplateDir = dir
	versionedAnchors = make(map[int64]string)
	versionedTargetPaths = make(map[int64]string)

	emptyPath := filepath.Join(dir, "v0.db")
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: emptyPath})
	if err != nil {
		versionedTemplateErr = fmt.Errorf("open sqlite template anchor 0: %w", err)
		return
	}
	if err := checkpointTemplate(gdb, emptyPath); err != nil {
		versionedTemplateErr = err
		return
	}
	versionedAnchors[0] = emptyPath
	latest := LatestMigrationVersion()
	previous := emptyPath
	for version := int64(sqliteTemplateStep); version <= latest; version += sqliteTemplateStep {
		if version == latest {
			break
		}
		path := filepath.Join(dir, fmt.Sprintf("v%d.db", version))
		if err := buildSQLiteTemplateStep(previous, path, func(db *gorm.DB) error {
			return MigrateTo(db, version)
		}); err != nil {
			versionedTemplateErr = fmt.Errorf("build sqlite template anchor %d: %w", version, err)
			return
		}
		versionedAnchors[version] = path
		previous = path
	}
	if _, ok := versionedAnchors[latest]; !ok {
		path := filepath.Join(dir, fmt.Sprintf("v%d.db", latest))
		if err := buildSQLiteTemplateStep(previous, path, Migrate); err != nil {
			versionedTemplateErr = fmt.Errorf("build sqlite template latest %d: %w", latest, err)
			return
		}
		versionedAnchors[latest] = path
	}
}

func buildSQLiteTemplateStep(previous, path string, apply func(*gorm.DB) error) error {
	if err := copyTemplateFile(previous, path); err != nil {
		return fmt.Errorf("copy previous template: %w", err)
	}
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: path})
	if err != nil {
		return fmt.Errorf("open template database: %w", err)
	}
	if err := apply(gdb); err != nil {
		_ = closeTemplateConnection(gdb)
		return err
	}
	return checkpointTemplate(gdb, path)
}

func checkpointTemplate(gdb *gorm.DB, path string) error {
	// The connection runs in WAL mode, so committed rows may still live in
	// <path>-wal. The copy takes only the .db file, and a template missing its
	// rows would leave tests running against a half-populated schema.
	if err := gdb.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
		_ = closeTemplateConnection(gdb)
		return fmt.Errorf("checkpoint template %s: %w", path, err)
	}
	if err := closeTemplateConnection(gdb); err != nil {
		return fmt.Errorf("close template %s: %w", path, err)
	}
	if info, err := os.Stat(path + "-wal"); err == nil && info.Size() > 0 {
		return fmt.Errorf("template write-ahead log is not empty (%d bytes) after checkpoint", info.Size())
	}
	return nil
}

func closeTemplateConnection(gdb *gorm.DB) error {
	conn, err := gdb.DB()
	if err != nil {
		return err
	}
	return conn.Close()
}

// migratedTestDSN returns a per-test sqlite DSN holding a copy of the migrated
// schema. Callers still run Migrate on it as before; that is a version check now.
//
// Bound: a test that must observe a migration *happening* cannot start from the
// migrated schema. Three shapes need a fresh file (keep
// filepath.Join(t.TempDir(), ...) there): seeding rows that an early step
// backfills, seeding rows that a later step's constraint would reject, and
// MigrateTo targets below LatestMigrationVersion. Such tests fail loudly, not
// silently, when templated — that is how the template rollout found them.
//
// The directory is removed best-effort instead of through t.TempDir(), because a
// late write from a store finaliser can recreate the journal file mid-removal.
// When the template cannot be built the caller migrates from scratch, and the
// reason is logged so the slowdown is never silent.
func migratedTestDSN(t *testing.T, name string) string {
	t.Helper()
	return migratedTestDSNAt(t, name, 0)
}

// migratedToTestDSN is migratedTestDSN for a test whose first call is
// MigrateTo(gdb, target): the copy already holds the schema at that exact
// version, so only migrations applied after the test seeds legacy rows still
// run. Seeding rows that an early backfill reads or that a later constraint
// rejects stays valid because the schema is the one at target.
func migratedToTestDSN(t *testing.T, name string, target int64) string {
	t.Helper()
	return migratedTestDSNAt(t, name, target)
}

func migratedTestDSNAt(t *testing.T, name string, target int64) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rgx-db-test-")
	if err != nil {
		t.Fatalf("create test temp dir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Logf("test temp dir %s: %v (residue left behind)", dir, err)
		}
	})
	dsn := filepath.Join(dir, name)
	var template string
	if target == 0 {
		template, err = migratedSQLiteTemplate()
	} else {
		template, err = versionedSQLiteTemplate(target)
	}
	if err != nil {
		t.Logf("migrated sqlite template unavailable, test migrates from scratch: %v", err)
		return dsn
	}
	if err := copyTemplateFile(template, dsn); err != nil {
		t.Logf("sqlite template copy failed, test migrates from scratch: %v", err)
	}
	return dsn
}

func copyTemplateFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
