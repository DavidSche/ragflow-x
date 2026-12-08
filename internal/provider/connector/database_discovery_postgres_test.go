package connector

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// postgresDSNFor turns the isolated database's connection fields back into a URL,
// so the test can seed its own catalog without going through the provider it is
// testing. `dbtest` hands out fields (that is what the server takes), not a DSN.
func postgresDSNFor(t *testing.T, db config.Database) string {
	t.Helper()
	u := &url.URL{
		Scheme: "postgres",
		Host:   net.JoinHostPort(db.Host, strconv.Itoa(db.Port)),
		Path:   "/" + db.Name,
	}
	if db.User != "" {
		u.User = url.UserPassword(db.User, db.Password)
	}
	q := url.Values{}
	if db.SSLMode != "" {
		q.Set("sslmode", db.SSLMode)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// TestDBListTablesMatchesInformationSchema is doc/409 T06's second criterion,
// "发现结果与 information_schema 一致", written as a comparison rather than as a
// claim: the test reads information_schema with its own query and requires the
// provider's answer to be that answer — same names, same order, same columns in the
// source's own ordinal order, same table/view kind.
//
// It runs on PostgreSQL only, because a discovery answer is a property of one
// dialect's catalog and a green sqlite run would prove nothing about the query the
// wizard actually issues. Without RGX_TEST_POSTGRES_DSN it skips, like every other
// contract in this tree.
func TestDBListTablesMatchesInformationSchema(t *testing.T) {
	db := dbtest.PostgresDatabase(t, "connector_discovery")
	admin, err := sql.Open("pgx", postgresDSNFor(t, db))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	defer admin.Close()

	const schema = "disc_probe"
	for _, stmt := range []string{
		`CREATE SCHEMA ` + schema,
		// Two ordinary tables whose names sort around the view, so an answer that
		// returned them in creation order would be caught.
		`CREATE TABLE ` + schema + `.alpha (id integer NOT NULL PRIMARY KEY, title text, body varchar(64))`,
		`CREATE TABLE ` + schema + `.zeta (k bigint, note text)`,
		`CREATE VIEW ` + schema + `.mid_view AS SELECT id, title FROM ` + schema + `.alpha`,
		// A table of the same shape outside the schema: discovery is scoped by
		// `schema`, and an unscoped answer is how a wizard offers another team's
		// table.
		`CREATE TABLE public.not_in_scope (x integer)`,
	} {
		if _, err := admin.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}

	p := NewRegistry().New("postgresql").(*PostgresProvider)
	defer func() { _ = p.Close() }()
	spec := map[string]any{
		"host":     db.Host,
		"port":     db.Port,
		"database": db.Name,
		"schema":   schema,
		"sslmode":  db.SSLMode,
	}
	cred := map[string]string{"username": db.User, "password": db.Password}

	got, err := p.ListTables(context.Background(), spec, cred)
	if err != nil {
		t.Fatalf("ListTables: %v", err)
	}

	type column struct{ name, typ string }
	want := []struct {
		table string
		kind  string
		cols  []column
	}{
		{"alpha", "table", []column{{"id", "integer"}, {"title", "text"}, {"body", "character varying"}}},
		{"mid_view", "view", []column{{"id", "integer"}, {"title", "text"}}},
		{"zeta", "table", []column{{"k", "bigint"}, {"note", "text"}}},
	}
	if len(got) != len(want) {
		t.Fatalf("discovered %d tables (%+v), want %d", len(got), got, len(want))
	}
	for i, w := range want {
		if got[i].Name != w.table || got[i].Kind != w.kind {
			t.Fatalf("table %d = %q/%q, want %q/%q", i, got[i].Name, got[i].Kind, w.table, w.kind)
		}
		if len(got[i].Columns) != len(w.cols) {
			t.Fatalf("%s columns = %+v, want %+v", w.table, got[i].Columns, w.cols)
		}
		for j, c := range w.cols {
			if got[i].Columns[j].Name != c.name || got[i].Columns[j].Type != c.typ {
				t.Fatalf("%s column %d = %+v, want %+v", w.table, j, got[i].Columns[j], c)
			}
		}
	}

	// The independent half: the same question asked of the catalog directly. The
	// provider's answer is only "consistent with information_schema" if it equals
	// this, so the assertion does not merely restate the implementation.
	rows, err := admin.Query(`SELECT table_name FROM information_schema.tables
WHERE table_schema = $1 AND table_type IN ('BASE TABLE','VIEW') ORDER BY table_name`, schema)
	if err != nil {
		t.Fatalf("read information_schema: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan information_schema: %v", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("information_schema rows: %v", err)
	}
	gotNames := make([]string, 0, len(got))
	for _, table := range got {
		gotNames = append(gotNames, table.Name)
	}
	if strings.Join(gotNames, ",") != strings.Join(names, ",") {
		t.Fatalf("discovery = %v, information_schema = %v", gotNames, names)
	}
}

// TestDBUnknownTableIsNamedByTheError is doc/409 T06's first criterion at the
// provider level: a hand-typed table that does not exist must come back as an
// error that names it. The service turns this into 502/40332; what matters here is
// that the sentence carries the name, because "connection failed" leaves an
// operator unable to tell a typo from a permission problem.
func TestDBUnknownTableIsNamedByTheError(t *testing.T) {
	db := dbtest.PostgresDatabase(t, "connector_unknown_table")
	admin, err := sql.Open("pgx", postgresDSNFor(t, db))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	defer admin.Close()

	p := NewRegistry().New("postgresql").(*PostgresProvider)
	defer func() { _ = p.Close() }()
	spec := map[string]any{
		"host":            db.Host,
		"port":            db.Port,
		"database":        db.Name,
		"sslmode":         db.SSLMode,
		"table":           "no_such_table",
		"primary_key":     "id",
		"content_columns": "*",
	}
	_, _, err = p.List(context.Background(), spec, map[string]string{
		"username": db.User, "password": db.Password,
	}, "")
	if err == nil {
		t.Fatal("a scan of a table that does not exist must fail")
	}
	if !strings.Contains(err.Error(), "no_such_table") {
		t.Fatalf("error %q does not name the table", err)
	}
}

// TestDBDiscoveryRefusesATruncatedSchema pins the bound: a schema with more tables
// than the wizard can show is refused by name instead of silently truncated. A
// list that is missing the table someone wants is worse than a sentence saying the
// schema is too wide.
func TestDBDiscoveryRefusesATruncatedSchema(t *testing.T) {
	db := dbtest.PostgresDatabase(t, "connector_wide_schema")
	admin, err := sql.Open("pgx", postgresDSNFor(t, db))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	defer admin.Close()

	const schema = "wide_probe"
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	if _, err := admin.Exec(fmt.Sprintf(
		`DO $$ BEGIN FOR i IN 1..%d LOOP EXECUTE format('CREATE TABLE %s.t%%s (id int)', i); END LOOP; END $$`,
		dbMaxDiscoveredTables+1, schema)); err != nil {
		t.Fatalf("create %d tables: %v", dbMaxDiscoveredTables+1, err)
	}

	p := NewRegistry().New("postgresql").(*PostgresProvider)
	defer func() { _ = p.Close() }()
	_, err = p.ListTables(context.Background(), map[string]any{
		"host": db.Host, "port": db.Port, "database": db.Name, "schema": schema, "sslmode": db.SSLMode,
	}, map[string]string{"username": db.User, "password": db.Password})
	if err == nil {
		t.Fatal("a schema wider than the bound must be refused, not truncated")
	}
	if !strings.Contains(err.Error(), fmt.Sprint(dbMaxDiscoveredTables)) {
		t.Fatalf("error %q does not name the bound", err)
	}
}

// TestDBDiscoveryKeepsTheRunPoolUsable pins pool ownership, which is the rule that
// broke: discovery and the scan that follows it run on ONE provider instance in ONE
// request (PreviewConnector fingerprints the table, then renders its rows), so a
// discovery call must not close the pool it did not open. The first version of
// ListTables/SchemaFingerprint did close it and the preview answered 40332
// "connector source unreachable: sql: database is closed" — measured 2026-12-08 on
// 151. `Test` pings on the same pool, so a closed pool fails here instead of in
// production.
func TestDBDiscoveryKeepsTheRunPoolUsable(t *testing.T) {
	db := dbtest.PostgresDatabase(t, "connector_pool_owner")
	admin, err := sql.Open("pgx", postgresDSNFor(t, db))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	defer admin.Close()

	const schema = "pool_probe"
	for _, stmt := range []string{
		`CREATE SCHEMA ` + schema,
		`CREATE TABLE ` + schema + `.rows (id integer NOT NULL PRIMARY KEY, body text)`,
	} {
		if _, err := admin.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}

	p := NewRegistry().New("postgresql").(*PostgresProvider)
	defer func() { _ = p.Close() }()
	spec := map[string]any{
		"host":            db.Host,
		"port":            db.Port,
		"database":        db.Name,
		"schema":          schema,
		"table":           "rows",
		"content_columns": "body",
		"primary_key":     "id",
		"sslmode":         db.SSLMode,
	}
	cred := map[string]string{"username": db.User, "password": db.Password}
	ctx := context.Background()

	if _, err := p.ListTables(ctx, spec, cred); err != nil {
		t.Fatalf("ListTables: %v", err)
	}
	if err := p.Test(ctx, spec, cred); err != nil {
		t.Fatalf("Test after ListTables reused a closed pool: %v", err)
	}
	if _, err := p.SchemaFingerprint(ctx, spec, cred); err != nil {
		t.Fatalf("SchemaFingerprint: %v", err)
	}
	if err := p.Test(ctx, spec, cred); err != nil {
		t.Fatalf("Test after SchemaFingerprint reused a closed pool: %v", err)
	}
	// CloseProvider must still be the only thing that ends the pool.
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := p.Test(ctx, spec, cred); err == nil {
		t.Fatal("Test after Close succeeded; the pool owner is not Close")
	}
}
