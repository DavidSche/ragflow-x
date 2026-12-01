package setup

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/pkg/secretstore"
)

// strongTestJWTSecret satisfies jwt.ValidateSecret (>= 32 bytes).
const strongTestJWTSecret = "test-jwt-secret-0123456789abcdef0123456789abcdef"

func TestApplyPersistsAndReconnects(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	var swapped http.Handler
	cfg := &config.Config{
		App:       config.App{Name: "ragflow-x", JWTSecret: strongTestJWTSecret, JWTExpireHours: 24, EncryptionKey: "test-encryption-key", DataDir: dir},
		Database:  config.Database{Driver: "sqlite", DSN: filepath.Join(dir, "s.db")},
		RAGFlow:   config.RAGFlow{Provider: "mock"},
		FactGuard: config.FactGuard{Mode: "strict"},
		Setup: config.Setup{
			Enabled:     true,
			SecretsFile: filepath.Join(dir, "secrets.json"),
			RSAKeyPath:  filepath.Join(dir, "rsa.pem"),
		},
	}

	m, err := New(cfg, func(h http.Handler) error {
		swapped = h
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	seal := func(s string) string {
		out, err := m.rsa.Encrypt(s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	req := ApplyRequest{
		Database: DatabaseReq{Driver: "sqlite", Name: "main", Password: seal("db-pass")},
		RAGFlow:  RAGFlowReq{Provider: "mock", BaseURL: "http://engine", APIKey: seal("engine-key")},
		Admin:    &AdminReq{Username: "root", Password: seal("strong-admin-pass")},
	}
	if err := m.Apply(ctx, req); err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	if swapped == nil {
		t.Fatal("expected the running handler to be swapped after apply")
	}
	if m.svc == nil {
		t.Fatal("expected operational service after apply")
	}
	if !m.Configured() {
		t.Fatal("expected manager to report configured")
	}
	if mode := m.svc.CurrentFactGuardConfig().Mode; mode != "strict" {
		t.Fatalf("fact guard mode = %q, want strict", mode)
	}

	u, err := m.svc.Store.GetUserByUsername(ctx, "root")
	if err != nil || u == nil {
		t.Fatalf("first admin not created: %v", err)
	}
	if u.Role != "platform_admin" {
		t.Fatalf("expected platform_admin, got %s", u.Role)
	}

	// The on-disk file must reload with the same master key and contain the
	// plaintext secrets only after decryption (never literally on disk).
	loaded, err := secretstore.Load(cfg.Setup.SecretsFile, m.masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if loaded == nil || loaded.RAGFlow.APIKey != "engine-key" {
		t.Fatalf("reload mismatch: %+v", loaded)
	}
	if loaded.JWTSecret != strongTestJWTSecret {
		t.Fatalf("expected operator-supplied jwt secret to be persisted, got %q", loaded.JWTSecret)
	}
	if raw, err := os.ReadFile(cfg.Setup.SecretsFile); err == nil {
		if contains(string(raw), "engine-key") {
			t.Fatal("plaintext api key present on disk")
		}
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func TestDatabaseDSNRoundTrip(t *testing.T) {
	cfg := &config.Config{Database: config.Database{Driver: "sqlite", DSN: "file:/tmp/op.db?cache=shared"}}
	sec := &secretstore.Secrets{Database: toSecretDB(cfg.Database)}

	// Persisted secret carries the DSN for SQLite.
	if sec.Database.DSN != cfg.Database.DSN || sec.Database.Driver != "sqlite" {
		t.Fatalf("toSecretDB must preserve sqlite DSN: %+v", sec.Database)
	}
	// Merging brings it back into the runtime config.
	merged := mergeDB(cfg, sec)
	if merged.Driver != "sqlite" || merged.DSN != cfg.Database.DSN {
		t.Fatalf("mergeDB must restore sqlite DSN: %+v", merged)
	}

	// Empty secret DSN falls back to the base config DSN.
	merge2 := mergeDB(cfg, &secretstore.Secrets{Database: secretstore.Database{Driver: "sqlite"}})
	if merge2.DSN != cfg.Database.DSN {
		t.Fatalf("mergeDB must fall back to base DSN: %q", merge2.DSN)
	}
}

func TestValidateConnectionConfig(t *testing.T) {
	validPostgres := config.Database{Driver: "postgres", Host: "db", User: "postgres", Password: "secret", Name: "ragflow-x"}
	validRAGFlow := config.RAGFlow{Provider: "http", BaseURL: "http://engine", APIKey: "key"}
	if err := validateConnectionConfig(validPostgres, validRAGFlow); err != nil {
		t.Fatalf("valid postgres config rejected: %v", err)
	}
	if err := validateConnectionConfig(config.Database{Driver: "postgres", Host: "db", User: "postgres", Name: "ragflow-x"}, validRAGFlow); err == nil {
		t.Fatal("expected postgres without password to be rejected")
	}
	if err := validateConnectionConfig(config.Database{Driver: "sqlite"}, validRAGFlow); err == nil {
		t.Fatal("expected sqlite without dsn to be rejected")
	}
}

// A postgres configuration that names a DSN has no host/user/name/password to check:
// it has a connection string, and the only authority on whether it is usable is the
// driver's own parser. Rejecting it here (the old rule) made the wizard refuse a
// configuration the process would have accepted — after this slice the process really
// does dial the DSN, so a second set of rules in the wizard would be a second truth.
func TestValidateConnectionConfigAcceptsADSNOnlyPostgres(t *testing.T) {
	rag := config.RAGFlow{Provider: "http", BaseURL: "http://engine", APIKey: "key"}

	dsnOnly := config.Database{Driver: "postgres", DSN: "postgres://app:pw@db.internal:5432/prod?sslmode=require"}
	if err := validateConnectionConfig(dsnOnly, rag); err != nil {
		t.Fatalf("a DSN-only postgres config must validate: %v", err)
	}

	keyword := config.Database{Driver: "postgres", DSN: "host=db.internal user=app password=pw dbname=prod"}
	if err := validateConnectionConfig(keyword, rag); err != nil {
		t.Fatalf("a keyword/value postgres DSN must validate: %v", err)
	}

	broken := config.Database{Driver: "postgres", DSN: "postgres://db.internal/prod?sslmode=nonsense"}
	if err := validateConnectionConfig(broken, rag); err == nil {
		t.Fatal("a DSN the driver cannot parse must be refused before it is persisted")
	} else if strings.Contains(err.Error(), "pw@") {
		t.Fatalf("the refusal echoed credentials: %v", err)
	}

	// The discrete-field path keeps its own message, because that is the form the
	// wizard actually shows and the message is what the operator can act on.
	noPassword := config.Database{Driver: "postgres", Host: "db", User: "postgres", Name: "ragflow-x"}
	if err := validateConnectionConfig(noPassword, rag); err == nil || !strings.Contains(err.Error(), "password are required") {
		t.Fatalf("expected the field-level message, got %v", err)
	}
}

// The migration/runtime split must compare roles, not struct fields: with a DSN the
// runtime role is inside the connection string, so `MigrationUser == User` compared a
// field with itself and approved migrations that ran as the very role the split exists
// to keep unprivileged.
func TestMigrateDatabaseRefusesTheRuntimeRoleAsMigrationRoleWithADSN(t *testing.T) {
	dbc := config.Database{
		Driver: "postgres", Host: "127.0.0.1", Port: 1, Name: "nope",
		User: "ragflow_x", Password: "runtime",
		DSN:               "postgres://runtime:runtime@127.0.0.1:1/nope",
		MigrationUser:     "runtime",
		MigrationPassword: "migration",
		EnforcePrivileges: true,
	}
	err := migrateDatabase(dbc)
	if err == nil {
		t.Fatal("migration as the runtime role must be refused")
	}
	if !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("error = %v, want the role-separation guard (not a dial failure)", err)
	}

	// And a distinct migration role gets past the guard (it then fails to dial, which
	// is how this test knows it reached the connection instead of the guard).
	dbc.MigrationUser = "migrator"
	err = migrateDatabase(dbc)
	if err == nil {
		t.Fatal("dialling 127.0.0.1:1 cannot succeed")
	}
	if strings.Contains(err.Error(), "must differ") {
		t.Fatalf("a distinct migration role must pass the guard, got %v", err)
	}
}

// Two pages submit a DSN and one of them posts the sqlite placeholder for every
// driver. An Apply must not let a placeholder overwrite the real connection string.
func TestPersistedDSN(t *testing.T) {
	const postgresDSN = "postgres://app:pw@db:5432/prod?sslmode=require"
	const sqliteDSN = "file:./ragflow-x.db?cache=shared"

	cases := []struct {
		name      string
		driver    string
		requested string
		existing  string
		want      string
		why       string
	}{
		{"sqlite form keeps the wizard's choice", "sqlite", sqliteDSN, sqliteDSN, sqliteDSN,
			"the form edits the DSN, so what it sent wins"},
		{"postgres ignores the placeholder", "postgres", sqliteDSN, postgresDSN, postgresDSN,
			"the system-configuration page posts file:./ragflow-x.db for every driver"},
		{"postgres accepts a real DSN", "postgres", "", postgresDSN, postgresDSN,
			"an empty submission keeps what is there"},
		{"postgres takes a new DSN", "postgres", "postgres://b:2@db2/x", postgresDSN, "postgres://b:2@db2/x",
			"an explicit new URL is a deliberate change"},
		{"postgres with nothing before", "postgres", sqliteDSN, "", "",
			"no real DSN exists, so a placeholder must not become one"},
	}
	for _, tc := range cases {
		if got := persistedDSN(tc.driver, tc.requested, tc.existing); got != tc.want {
			t.Errorf("%s: persistedDSN = %q, want %q (%s)", tc.name, got, tc.want, tc.why)
		}
	}
}

// The configuration page reports `has_password` for every credential; it must not hand
// back the one place a password is spelled out in full.
func TestConfigViewDoesNotEchoAPostgresDSN(t *testing.T) {
	sec := &secretstore.Secrets{Database: secretstore.Database{
		Driver: "postgres", Host: "db", Port: 5432, User: "app", Name: "prod",
		DSN: "postgres://app:topsecret@db:5432/prod",
	}}
	cfg := &config.Config{Database: config.Database{Driver: "postgres", Host: "db", Port: 5432, User: "app", Name: "prod"}}
	view := configViewDSN(mergeDB(cfg, sec))
	if view != "" {
		t.Fatalf("configViewDSN returned %q for a postgres DSN, want it withheld", view)
	}
	sqlite := mergeDB(&config.Config{Database: config.Database{Driver: "sqlite", DSN: "file:/tmp/x.db"}},
		&secretstore.Secrets{Database: secretstore.Database{Driver: "sqlite"}})
	if got := configViewDSN(sqlite); got != "file:/tmp/x.db" {
		t.Fatalf("sqlite DSN must stay visible for the form, got %q", got)
	}
}

// TestBootstrapRouterServesEmbeddedFrontend pins the first-run UX: a release
// binary that has no usable database boots the setup wizard, and the wizard is
// a page in the embedded SPA. Without the webfs fallback GET / answered a bare
// "404 page not found" (text/plain), which reads as "the build has no UI" even
// though web/dist is embedded.
func TestBootstrapRouterServesEmbeddedFrontend(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		App:       config.App{Name: "ragflow-x", JWTSecret: strongTestJWTSecret, JWTExpireHours: 24, EncryptionKey: "test-encryption-key", DataDir: dir},
		Database:  config.Database{Driver: "postgres", Host: "127.0.0.1", Port: 1, Name: "nope"},
		RAGFlow:   config.RAGFlow{Provider: "mock"},
		FactGuard: config.FactGuard{Mode: "strict"},
		Setup: config.Setup{
			Enabled:     true,
			SecretsFile: filepath.Join(dir, "secrets.json"),
			RSAKeyPath:  filepath.Join(dir, "rsa.pem"),
		},
	}
	m, err := New(cfg, func(http.Handler) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	router := m.bootstrapRouter()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / must serve the embedded UI, got %d (%s)", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET / must be html, got %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "RAGFlow-X") {
		t.Fatalf("GET / body is not the bundled index.html: %q", rec.Body.String())
	}

	// Deep links in the wizard survive a refresh via the SPA fallback.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "RAGFlow-X") {
		t.Fatalf("GET /setup must fall back to index.html, got %d", rec.Code)
	}

	// API 404 must stay JSON, never the UI shell.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/nope", nil))
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("unknown API path must be a JSON 404, got %d %q", rec.Code, rec.Body.String())
	}

	// The setup endpoints themselves still answer.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/setup/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status endpoint broke, got %d", rec.Code)
	}
}
