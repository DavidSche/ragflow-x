package connector

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"sort"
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
	defer func() { _ = admin.Close() }()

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
	defer func() { _ = rows.Close() }()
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
	defer func() { _ = admin.Close() }()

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
	defer func() { _ = admin.Close() }()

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
	defer func() { _ = admin.Close() }()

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

// TestDBDiscoveryReportsKeysAndEstimates is doc/410 §6.2/§8.2 at the provider
// level: identity is a property of the *catalog*, so the three things the wizard's
// "ready" promise rests on — the primary key in constraint order, the unique keys a
// row can be identified by, and a row estimate — must equal what pg_catalog says,
// including the two shapes that must NOT be offered as identity:
//
//   - a unique index with a NULLable column (SQL allows any number of NULLs in it),
//   - a partial or expression unique index (it identifies a row only inside its
//     predicate, which the scan does not have).
//
// It reads the catalog with its own SQL rather than restating the provider's query,
// so a green run means "the two answers agree", not "the query agrees with itself".
func TestDBDiscoveryReportsKeysAndEstimates(t *testing.T) {
	db := dbtest.PostgresDatabase(t, "connector_discovery_keys")
	admin, err := sql.Open("pgx", postgresDSNFor(t, db))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	defer func() { _ = admin.Close() }()

	const schema = "keys_probe"
	for _, stmt := range []string{
		`CREATE SCHEMA ` + schema,
		// Composite primary key declared (b, a): a provider that reports column order
		// instead of constraint order answers "a,b" and is caught here.
		`CREATE TABLE ` + schema + `.k_composite (a integer NOT NULL, b text NOT NULL, note text, PRIMARY KEY (b, a))`,
		// (email) and (slug, code) are identities; (nick) is nullable and must not be.
		`CREATE TABLE ` + schema + `.k_unique (
			id integer NOT NULL PRIMARY KEY,
			email text NOT NULL,
			slug text NOT NULL,
			code text NOT NULL,
			nick text,
			CONSTRAINT k_unique_email UNIQUE (email),
			CONSTRAINT k_unique_slug_code UNIQUE (slug, code),
			CONSTRAINT k_unique_nick UNIQUE (nick)
		)`,
		// A partial unique index and an expression unique index: both are excluded,
		// so this table reports *no* identity at all, which is what makes it blocked.
		`CREATE TABLE ` + schema + `.k_partial (id integer NOT NULL, deleted_at timestamptz, email text NOT NULL)`,
		`CREATE UNIQUE INDEX k_partial_deleted ON ` + schema + `.k_partial (deleted_at) WHERE deleted_at IS NOT NULL`,
		`CREATE UNIQUE INDEX k_partial_lower_email ON ` + schema + `.k_partial (lower(email))`,
	} {
		if _, err := admin.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	// Estimates come from the planner's statistics, so make sure there are some.
	if _, err := admin.Exec(`INSERT INTO ` + schema + `.k_unique (id, email, slug, code) SELECT i, 'a' || i, 's' || i, 'c' || i FROM generate_series(1, 40) i`); err != nil {
		t.Fatalf("seed rows: %v", err)
	}
	if _, err := admin.Exec(`ANALYZE ` + schema + `.k_unique`); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	p := NewRegistry().New("postgresql").(*PostgresProvider)
	defer func() { _ = p.Close() }()
	spec := map[string]any{
		"host": db.Host, "port": db.Port, "database": db.Name, "schema": schema, "sslmode": db.SSLMode,
	}
	got, err := p.ListTables(context.Background(), spec, map[string]string{"username": db.User, "password": db.Password})
	if err != nil {
		t.Fatalf("ListTables: %v", err)
	}
	byName := map[string]TableInfo{}
	for _, table := range got {
		byName[table.Name] = table
	}

	// --- primary key: constraint order ---
	if pk := byName["k_composite"].PrimaryKey; strings.Join(pk, ",") != "b,a" {
		t.Fatalf("k_composite primary key = %v, want the constraint's own order b,a", pk)
	}
	if pk := byName["k_unique"].PrimaryKey; strings.Join(pk, ",") != "id" {
		t.Fatalf("k_unique primary key = %v, want id", pk)
	}

	// --- unique keys: sorted by width, nullable/partial/expression excluded ---
	wantUniq := map[string]string{
		"k_unique": "email|slug,code",
		// No PRIMARY KEY, and both unique indexes are excluded, so there is nothing
		// to identify a row with. An empty list here is the *point*: it is what makes
		// the suggestion for this table `blocked` rather than `ready`.
		"k_partial": "",
	}
	for tableName, want := range wantUniq {
		keys := make([]string, len(byName[tableName].UniqueKeys))
		for i, k := range byName[tableName].UniqueKeys {
			keys[i] = strings.Join(k, ",")
		}
		if joined := strings.Join(keys, "|"); joined != want {
			t.Fatalf("%s unique keys = %q, want %q", tableName, joined, want)
		}
	}

	// --- the independent half: pg_catalog answers the same three questions ---
	rows, err := admin.Query(`
		SELECT c.relname, i.indisprimary, bool_and(a.attnotnull),
		       string_agg(a.attname, ',' ORDER BY k.ord)
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		CROSS JOIN unnest(i.indkey::smallint[]) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = k.attnum
		WHERE n.nspname = $1 AND i.indisvalid AND i.indisready
		  AND i.indpred IS NULL AND NOT (0 = ANY(i.indkey))
		GROUP BY c.relname, i.indexrelid, i.indisprimary, i.indisunique
		ORDER BY c.relname`, schema)
	if err != nil {
		t.Fatalf("read pg_index: %v", err)
	}
	defer func() { _ = rows.Close() }()
	catalogPK := map[string]string{}
	catalogUniq := map[string][]string{}
	for rows.Next() {
		var name, cols string
		var primary, allNotNull bool
		if err := rows.Scan(&name, &primary, &allNotNull, &cols); err != nil {
			t.Fatalf("scan pg_index: %v", err)
		}
		if primary {
			catalogPK[name] = cols
			continue
		}
		if allNotNull {
			catalogUniq[name] = append(catalogUniq[name], cols)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("pg_index rows: %v", err)
	}
	for _, table := range got {
		if want, ok := catalogPK[table.Name]; ok {
			if got := strings.Join(table.PrimaryKey, ","); got != want {
				t.Fatalf("%s primary key = %q, pg_catalog says %q", table.Name, got, want)
			}
		}
		keys := make([]string, len(table.UniqueKeys))
		for i, k := range table.UniqueKeys {
			keys[i] = strings.Join(k, ",")
		}
		sort.Strings(keys)
		want := append([]string(nil), catalogUniq[table.Name]...)
		sort.Strings(want)
		if strings.Join(keys, "|") != strings.Join(want, "|") {
			t.Fatalf("%s unique keys = %v, pg_catalog says %v", table.Name, keys, want)
		}
	}

	// --- estimate: the same GREATEST(reltuples,0) the planner would report ---
	var reltuples int64
	if err := admin.QueryRow(`SELECT GREATEST(reltuples,0)::bigint FROM pg_class WHERE oid = $1::regclass`,
		schema+".k_unique").Scan(&reltuples); err != nil {
		t.Fatalf("read reltuples: %v", err)
	}
	if byName["k_unique"].EstimatedRows != reltuples {
		t.Fatalf("k_unique estimated rows = %d, pg_class says %d", byName["k_unique"].EstimatedRows, reltuples)
	}
	if reltuples <= 0 {
		t.Fatalf("after ANALYZE of 40 rows, reltuples = %d: this test would pass on 0", reltuples)
	}
	// A never-analyzed table reports reltuples = -1, which the provider clamps to 0.
	// 0 means "no estimate" and must not become a negative row count on the wire.
	for _, table := range got {
		if table.EstimatedRows < 0 {
			t.Fatalf("%s estimated rows = %d, want >= 0", table.Name, table.EstimatedRows)
		}
	}
}
