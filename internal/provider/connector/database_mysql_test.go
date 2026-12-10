package connector

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
)

// The MySQL half of the catalog and probe contracts. Discovery and probing are
// dialect-specific SQL — `information_schema.statistics`, `table_rows`, backtick
// quoting, `LIMIT` inside a derived table — so a green PostgreSQL run says
// nothing about the statements a MySQL source receives. The PostgreSQL contracts
// (`database_discovery_postgres_test.go`, `database_probe_postgres_test.go`) are
// the same questions asked of the other dialect.
//
// `dbtest` provisions PostgreSQL only, so this file carries its own fixture: a
// scratch database created through the DSN's credentials and dropped at cleanup.
// RGX_TEST_MYSQL_DSN is a go-sql-driver DSN
// (`user:pass@tcp(host:3306)/`), the same shape RGX_TEST_MYSQL_ADMIN_DSN already
// uses elsewhere in this tree; its credentials must be allowed to CREATE and DROP
// a database. Without the variable the contracts skip, like every other real-source
// contract here.

// mysqlContractFixture is one isolated MySQL database plus the spec and credential
// a connector run would be handed for it.
type mysqlContractFixture struct {
	db    *sql.DB
	name  string
	spec  map[string]any
	cred  map[string]string
	admin *sql.DB
}

func quoteMySQLIdent(ident string) string { return "`" + strings.ReplaceAll(ident, "`", "``") + "`" }

// mysqlDSNEnv reads the server half of the DSN once, failing the test rather than
// skipping when it is set but malformed: a typo in an opt-in variable must not look
// like "not configured".
func mysqlDSNEnv(t *testing.T) *mysqldrv.Config {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv("RGX_TEST_MYSQL_DSN"))
	if raw == "" {
		t.Skip("set RGX_TEST_MYSQL_DSN to run the MySQL discovery/probe contracts")
	}
	cfg, err := mysqldrv.ParseDSN(raw)
	if err != nil {
		t.Fatalf("parse RGX_TEST_MYSQL_DSN: %v", err)
	}
	if cfg.Net == "" || cfg.Addr == "" {
		t.Fatalf("RGX_TEST_MYSQL_DSN must name a TCP address (net=%q addr=%q)", cfg.Net, cfg.Addr)
	}
	return cfg
}

// openMySQLConn opens a connection to `database` ("": no default database) with the
// test's credentials and a bounded dial, so a wrong host fails like a test failure
// instead of hanging the run.
func openMySQLConn(t *testing.T, cfg *mysqldrv.Config, database string) *sql.DB {
	t.Helper()
	dsnCfg := *cfg
	dsnCfg.DBName = database
	dsnCfg.Timeout = 10 * time.Second
	dsnCfg.ReadTimeout = 30 * time.Second
	dsnCfg.WriteTimeout = 30 * time.Second
	db, err := sql.Open("mysql", dsnCfg.FormatDSN())
	if err != nil {
		t.Fatalf("open mysql %q: %v", database, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		t.Skipf("mysql contract database unavailable: %v", err)
	}
	return db
}

// newMySQLContractFixture creates the scratch database. The name is generated per
// run, so two contract runs on one server cannot see each other's tables and the
// discovery assertion can require an exact table set instead of a subset.
func newMySQLContractFixture(t *testing.T, label string) *mysqlContractFixture {
	t.Helper()
	cfg := mysqlDSNEnv(t)
	admin := openMySQLConn(t, cfg, cfg.DBName)
	t.Cleanup(func() { _ = admin.Close() })

	name := fmt.Sprintf("rgx_conn_%s_%d", label, time.Now().UnixNano()%1_000_000_000)
	if _, err := admin.Exec("CREATE DATABASE " + quoteMySQLIdent(name) + " CHARACTER SET utf8mb4"); err != nil {
		t.Fatalf("create scratch database %s (the DSN credentials need CREATE/DROP DATABASE): %v", name, err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE IF EXISTS " + quoteMySQLIdent(name)); err != nil {
			t.Logf("drop scratch database %s: %v", name, err)
		}
	})

	host, portText, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		t.Fatalf("split DSN address %q: %v", cfg.Addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("DSN address %q has a non-numeric port", cfg.Addr)
	}
	return &mysqlContractFixture{
		db:    openMySQLConn(t, cfg, name),
		name:  name,
		admin: admin,
		spec: map[string]any{
			"host": host, "port": port, "database": name,
			// MySQL's information_schema calls the database the schema; leaving it
			// out is what an operator's spec does, and discovery must agree with the
			// run about the default (parseDBConn).
			"sslmode": "disable",
		},
		cred: map[string]string{"username": cfg.User, "password": cfg.Passwd},
	}
}

// execAll seeds the scratch database, failing on the first statement so a broken
// fixture cannot be mistaken for a wrong answer about the source.
func (f *mysqlContractFixture) execAll(t *testing.T, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		if _, err := f.db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// mysqlCatalogTables seeds the shape the discovery contract asserts on: two
// ordinary tables, a composite primary key declared in an order that differs from
// the column order, a view, a nullable unique index and a table with no key at all.
func (f *mysqlContractFixture) mysqlCatalogTables(t *testing.T) {
	t.Helper()
	q := quoteMySQLIdent
	f.execAll(t,
		// `key` and `order` are reserved words: quoting is not cosmetic here.
		`CREATE TABLE `+q("m_unique")+` (
			id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
			`+q("key")+` VARCHAR(32) NOT NULL,
			`+q("order")+` INT NOT NULL,
			title VARCHAR(64) NULL,
			body TEXT,
			updated_at DATETIME NOT NULL,
			UNIQUE KEY uq_key (`+q("key")+`),
			UNIQUE KEY uq_order_title (`+q("order")+`, title)
		)`,
		`CREATE TABLE `+q("m_composite")+` (
			b INT NOT NULL,
			a INT NOT NULL,
			note TEXT,
			PRIMARY KEY (a, b)
		)`,
		// No key at all: the shape a heuristic has to guess about.
		`CREATE TABLE `+q("m_dup")+` (id INT NOT NULL, body TEXT)`,
		// A nullable unique index: SQL permits any number of NULLs in it, so it must
		// not be offered as an identity (doc/410 §6.2 R2).
		`CREATE TABLE `+q("m_null")+` (
			code VARCHAR(16) NULL,
			body TEXT,
			UNIQUE KEY uq_code (code)
		)`,
		`CREATE VIEW `+q("m_view")+` AS SELECT id, title FROM `+q("m_unique")+``,
	)
}

// TestDBMySQLDiscoveryReportsKeysAndEstimates is doc/409 T06's criterion ("发现结果与
// information_schema 一致") asked of MySQL: the provider's answer must equal the
// answer read straight from the catalog by this test, plus the three fields P0
// added — primary key in constraint order, usable unique indexes only, and the
// source's own row estimate.
func TestDBMySQLDiscoveryReportsKeysAndEstimates(t *testing.T) {
	f := newMySQLContractFixture(t, "discovery")
	f.mysqlCatalogTables(t)
	// A row estimate only exists after the source has statistics: a table nobody
	// analyzed reports 0, which the wizard reads as "no size signal", not as "empty".
	f.execAll(t,
		`INSERT INTO `+quoteMySQLIdent("m_unique")+` (`+quoteMySQLIdent("key")+`, `+quoteMySQLIdent("order")+`, title, updated_at)
			VALUES ('k1',1,'t1','2026-12-01 00:00:00'),('k2',2,'t2','2026-12-01 00:00:00'),('k3',3,'t3','2026-12-01 00:00:00')`,
		`ANALYZE TABLE `+quoteMySQLIdent("m_unique"),
	)

	p := NewRegistry().New("mysql").(*MySQLProvider)
	defer func() { _ = p.Close() }()

	got, err := p.ListTables(context.Background(), f.spec, f.cred)
	if err != nil {
		t.Fatalf("ListTables: %v", err)
	}

	// The independent half: the same question asked of information_schema directly.
	rows, err := f.admin.Query(`SELECT table_name FROM information_schema.tables
WHERE table_schema = ? AND table_type IN ('BASE TABLE','VIEW') ORDER BY table_name`, f.name)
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

	byName := make(map[string]TableInfo, len(got))
	for _, table := range got {
		byName[table.Name] = table
	}

	unique := byName["m_unique"]
	if unique.Kind != "table" {
		t.Fatalf("m_unique kind = %q, want table", unique.Kind)
	}
	if len(unique.PrimaryKey) != 1 || unique.PrimaryKey[0] != "id" {
		t.Fatalf("m_unique primary key = %v, want [id]", unique.PrimaryKey)
	}
	// Two-column index first (fewest columns first is the pick order, and
	// `uq_order_title` carries a nullable column — `title` — so it must not appear
	// at all).
	if len(unique.UniqueKeys) != 1 || strings.Join(unique.UniqueKeys[0], ",") != "key" {
		t.Fatalf("m_unique unique keys = %v, want exactly [key]", unique.UniqueKeys)
	}
	// The estimate is the catalog's own number, not a count this provider invented.
	var catalogEstimate sql.NullInt64
	if err := f.admin.QueryRow(`SELECT table_rows FROM information_schema.tables
WHERE table_schema = ? AND table_name = 'm_unique'`, f.name).Scan(&catalogEstimate); err != nil {
		t.Fatalf("read catalog row estimate: %v", err)
	}
	if !catalogEstimate.Valid || catalogEstimate.Int64 <= 0 {
		t.Fatalf("catalog row estimate = %v, want a positive number after ANALYZE TABLE", catalogEstimate)
	}
	if unique.EstimatedRows != catalogEstimate.Int64 {
		t.Fatalf("m_unique estimated rows = %d, catalog says %d", unique.EstimatedRows, catalogEstimate.Int64)
	}
	wantColumns := []string{"id", "key", "order", "title", "body", "updated_at"}
	if len(unique.Columns) != len(wantColumns) {
		t.Fatalf("m_unique columns = %+v, want %v", unique.Columns, wantColumns)
	}
	for i, name := range wantColumns {
		if unique.Columns[i].Name != name {
			t.Fatalf("m_unique column %d = %q, want %q (ordinal order)", i, unique.Columns[i].Name, name)
		}
	}
	if unique.Columns[0].Type != "bigint" || unique.Columns[1].Type != "varchar" ||
		unique.Columns[4].Type != "text" || unique.Columns[5].Type != "datetime" {
		t.Fatalf("m_unique types = %+v, want the source's lowercase data_type words", unique.Columns)
	}

	// Constraint order, not ordinal order: the table declares b before a and the key
	// (a, b). A key compared in ordinal order is a different key.
	composite := byName["m_composite"]
	if strings.Join(composite.PrimaryKey, ",") != "a,b" {
		t.Fatalf("m_composite primary key = %v, want the constraint order [a b]", composite.PrimaryKey)
	}
	if composite.Columns[0].Name != "b" {
		t.Fatalf("m_composite first column = %q, want b (ordinal order)", composite.Columns[0].Name)
	}

	// A nullable unique index does not identify a row.
	if nulls := byName["m_null"]; len(nulls.PrimaryKey) != 0 || len(nulls.UniqueKeys) != 0 {
		t.Fatalf("m_null keys = %v / %v, want none (its unique index is nullable)",
			nulls.PrimaryKey, nulls.UniqueKeys)
	}
	if dups := byName["m_dup"]; len(dups.PrimaryKey) != 0 || len(dups.UniqueKeys) != 0 {
		t.Fatalf("m_dup keys = %v / %v, want none (the table has no key)", dups.PrimaryKey, dups.UniqueKeys)
	}
	if view := byName["m_view"]; view.Kind != "view" {
		t.Fatalf("m_view kind = %q, want view", view.Kind)
	}
}

// TestDBMySQLProbeReportsUniquenessNullsAndCoverage is the probe contract on
// MySQL: the three verdicts are the feature, and the duplicate-key examples are
// read back through the MySQL driver — which hands numeric columns over as
// []byte — so a `[1 3]` assertion here also pins the text rendering an operator
// sees.
func TestDBMySQLProbeReportsUniquenessNullsAndCoverage(t *testing.T) {
	f := newMySQLContractFixture(t, "probe")
	f.mysqlCatalogTables(t)
	q := quoteMySQLIdent
	f.execAll(t,
		`INSERT INTO `+q("m_unique")+` (`+q("key")+`, `+q("order")+`, title, updated_at)
			SELECT CONCAT('k', n), n, CONCAT('title ', n), '2026-12-01 00:00:00'
			FROM (SELECT tens.n + ones.n * 10 + 1 AS n
				FROM (SELECT 0 n UNION SELECT 1 UNION SELECT 2 UNION SELECT 3) tens
				CROSS JOIN (SELECT 0 n UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4
					UNION SELECT 5 UNION SELECT 6 UNION SELECT 7 UNION SELECT 8 UNION SELECT 9) ones
			) AS seq`,
		`INSERT INTO `+q("m_dup")+` (id, body) VALUES (1,'a'),(1,'b'),(2,'c'),(3,'d'),(3,'e')`,
		`INSERT INTO `+q("m_null")+` (code, body) VALUES ('c1','a'),(NULL,'b'),(NULL,'c'),('c4','d')`,
		`ANALYZE TABLE `+q("m_unique"),
	)

	p := NewRegistry().New("mysql").(*MySQLProvider)
	defer func() { _ = p.Close() }()
	probe := func(t *testing.T, table, pk, content string, limits ProbeLimits) TableProbeResult {
		t.Helper()
		spec := map[string]any{"table": table, "primary_key": pk, "content_columns": content}
		for k, v := range f.spec {
			spec[k] = v
		}
		res, err := p.ProbeTable(context.Background(), spec, f.cred, limits)
		if err != nil {
			t.Fatalf("ProbeTable(%s): %v", table, err)
		}
		return res
	}
	// A generous budget proves the whole table; a tight one cannot.
	roomy := ProbeLimits{SampleRows: 50000, FullScanMaxRows: 50000, EstimatedRows: 40}

	t.Run("proven unique key", func(t *testing.T) {
		res := probe(t, "m_unique", "id", "key,order,title", roomy)
		if res.Identity.Verdict != ProbeProven {
			t.Fatalf("verdict = %q, want proven", res.Identity.Verdict)
		}
		if res.Identity.ExaminedRows != 40 {
			t.Fatalf("examined = %d, want the whole table (40)", res.Identity.ExaminedRows)
		}
		if len(res.Identity.Duplicates) != 0 || res.Identity.NullRows != 0 {
			t.Fatalf("identity = %+v, want no findings", res.Identity)
		}
		if res.Content == nil || res.Content.Verdict != ProbeProven || res.Content.ExaminedRows != 1 {
			t.Fatalf("content = %+v, want one proven row", res.Content)
		}
	})

	t.Run("duplicate keys are named", func(t *testing.T) {
		res := probe(t, "m_dup", "id", "body", roomy)
		if res.Identity.Verdict != ProbeProven || res.Identity.ExaminedRows != 5 {
			t.Fatalf("identity = %+v, want proven over 5 rows", res.Identity)
		}
		// MySQL returns these as []byte; the operator must still read `1` and `3`.
		if len(res.Identity.Duplicates) != 2 || res.Identity.Duplicates[0] != "1" || res.Identity.Duplicates[1] != "3" {
			t.Fatalf("duplicates = %v, want the two repeated keys 1 and 3", res.Identity.Duplicates)
		}
	})

	t.Run("null keys are counted not named as duplicates", func(t *testing.T) {
		res := probe(t, "m_null", "code", "body", roomy)
		if res.Identity.NullRows != 2 {
			t.Fatalf("null rows = %d, want 2", res.Identity.NullRows)
		}
		if len(res.Identity.Duplicates) != 0 {
			t.Fatalf("duplicates = %v, want none (NULL is P2's finding, not P1's)", res.Identity.Duplicates)
		}
	})

	t.Run("a tight budget samples instead of claiming proof", func(t *testing.T) {
		tight := ProbeLimits{SampleRows: 5, FullScanMaxRows: 10, EstimatedRows: 40}
		res := probe(t, "m_unique", "id", "title", tight)
		if res.Identity.Verdict != ProbeSampled {
			t.Fatalf("verdict = %q, want sampled", res.Identity.Verdict)
		}
		if res.Identity.ExaminedRows != 5 {
			t.Fatalf("examined = %d, want the sample bound (5)", res.Identity.ExaminedRows)
		}
	})

	t.Run("an unanalyzed table samples rather than proving", func(t *testing.T) {
		unknown := ProbeLimits{SampleRows: 5, FullScanMaxRows: 50000, EstimatedRows: 0}
		res := probe(t, "m_unique", "id", "title", unknown)
		if res.Identity.Verdict != ProbeSampled {
			t.Fatalf("verdict = %q, want sampled", res.Identity.Verdict)
		}
	})

	t.Run("an empty table proves nothing", func(t *testing.T) {
		res := probe(t, "m_composite", "a,b", "note", roomy)
		if res.Identity.Verdict != ProbeNotChecked || res.Identity.Note == "" {
			t.Fatalf("identity = %+v, want not_checked with a reason", res.Identity)
		}
		if res.Content == nil || res.Content.Verdict != ProbeNotChecked || res.Content.Note == "" {
			t.Fatalf("content = %+v, want not_checked with a reason", res.Content)
		}
	})

	t.Run("a wildcard content spec resolves like a scan", func(t *testing.T) {
		res := probe(t, "m_unique", "id", "*", roomy)
		if res.Content == nil || res.Content.Verdict != ProbeProven {
			t.Fatalf("content = %+v, want proven", res.Content)
		}
	})

	t.Run("a composite key is grouped as one key", func(t *testing.T) {
		// Its own table: a fixture another subtest reads must not grow underneath it.
		f.execAll(t,
			// No key declared: the pair is the mapping under test, the same shape a
			// heuristic produces for a table with no primary key.
			`CREATE TABLE `+q("m_pair")+` (a INT NOT NULL, b INT NOT NULL, note TEXT)`,
			`INSERT INTO `+q("m_pair")+` (a, b, note) VALUES (1,1,'x'),(1,1,'y'),(1,2,'z')`,
		)
		res := probe(t, "m_pair", "a,b", "note", roomy)
		if len(res.Identity.Duplicates) != 1 || res.Identity.Duplicates[0] != "1/1" {
			t.Fatalf("duplicates = %v, want the one repeated pair 1/1", res.Identity.Duplicates)
		}
	})

	t.Run("a missing table is an error not a verdict", func(t *testing.T) {
		spec := map[string]any{"table": "m_gone", "primary_key": "id", "content_columns": "body"}
		for k, v := range f.spec {
			spec[k] = v
		}
		_, err := p.ProbeTable(context.Background(), spec, f.cred, roomy)
		if err == nil || !strings.Contains(err.Error(), "m_gone") {
			t.Fatalf("probing a missing table = %v, want an error naming it", err)
		}
	})
}
