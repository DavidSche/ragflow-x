package connector

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	mysqldrv "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// databaseProvider is the structured-source provider of doc/306 §10.3: one
// table per connector, read-only, one row per document. Identity is the primary
// key (`mysql:<db>:<pk>` / `postgresql:<db>:<pk>` per doc/306 §6.2.1), revision
// is a fingerprint of the *typed* row, and the scan enumerates the table in
// primary-key order with keyset pagination so a page boundary can never skip or
// repeat a row (doc/306 §6.2.1: no OFFSET, because a concurrent insert shifts
// the window).
//
// Batch 1 enumerates the table on every run and lets the runtime's cursor diff
// decide what changed. The watermark window (`updated_at` since last run) needs a
// persisted per-source checkpoint and a partial-scan path that is forbidden from
// tombstoning unseen rows; both are batch 2. Until then `timestamp_column` is
// used for `updated_at`-style metadata and as the scan's MTime, never as a filter
// — which keeps the loop correct, just more expensive than it needs to be.
//
// Two spec options exist because a real business table is neither a clean
// column whitelist nor purely append-only:
//
//   - `content_columns: "*"` + `exclude_columns` is the subtraction direction: a
//     30-column table with three sensitive columns is declared as "everything
//     except these three". Resolution happens after `information_schema` answers
//     (in ordinal order), so it is deterministic for a given schema.
//   - `soft_delete_column` (+ `soft_delete_values`, default 1/true/t/yes/y) is the
//     deletion convention most business tables actually use: the row stays, the
//     flag flips. A flagged row is scanned and then *withheld* from the page, so
//     the runtime's cursor diff tombstones it exactly as if the row were gone.
//     Withholding is the whole mechanism: there is no second delete path to keep
//     in sync, and un-flagging the row makes it reappear as an addition.
type databaseProvider struct {
	dialect string

	once sync.Once
	db   *sql.DB
	err  error

	colMu  sync.Mutex
	cols   map[string]string // lower-cased column name -> information_schema data_type
	colSeq []string          // column names in ordinal_position order
	colsAt string            // table identity the cached cols belong to

	cache renderedCache

	stMu sync.Mutex
	st   ScanStats
	// pkSeq holds the encoded primary key of every row this run published. It is
	// the raw material of the completeness proof (doc/306 §8.6): the runtime
	// cannot derive "which rows existed" from a cursor that only remembers
	// revisions, and a provider is the only place that ever held the key values.
	pkSeq []string
}

const (
	// dbDefaultPageRows bounds one List page. It matches the runtime's batch
	// budget (model.ConnectorMaxBatch) so one page is one commit.
	dbDefaultPageRows = 100
	// dbMaxPageRows is the hard ceiling for the spec's page_size.
	dbMaxPageRows = 1000
	// dbQueryTimeout bounds every single query of a scan.
	dbQueryTimeout = 60 * time.Second
	// dbConnectTimeout bounds opening a connection.
	dbConnectTimeout = 10 * time.Second
	// dbCacheMaxBytes bounds rendered rows held for a run.
	dbCacheMaxBytes = 32 << 20
	// dbRenderVersion is mixed into every fingerprint: bump it when the renderer
	// changes shape, so the next scan republishes rows rather than serving a
	// document rendered by the old rules.
	dbRenderVersion = "db-row/v1"
)

// MySQLProvider / PostgresProvider are the registry-facing types. Two names, one
// implementation: the SQL they emit differs, the contract does not.
type MySQLProvider struct{ databaseProvider }

type PostgresProvider struct{ databaseProvider }

var dbIdentRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,62}$`)

func newMySQLProvider() *MySQLProvider {
	return &MySQLProvider{databaseProvider{dialect: "mysql"}}
}

func newPostgresProvider() *PostgresProvider {
	return &PostgresProvider{databaseProvider{dialect: "postgresql"}}
}

func (p *MySQLProvider) Type() string    { return "mysql" }
func (p *PostgresProvider) Type() string { return "postgresql" }

// Close releases the connection pool a scan opened. The runtime calls it at the
// end of a run (see CloseProvider); without it every run would leak a pool.
func (p *databaseProvider) Close() error {
	p.once.Do(func() {})
	if p.db == nil {
		return nil
	}
	err := p.db.Close()
	p.db = nil
	return err
}

// dbDefaultSoftDeleteValues is what a boolean/tinyint/int "deleted" column looks
// like after normalization: PostgreSQL boolean renders `true`/`false`, MySQL
// tinyint renders `1`/`0`. The set is compared case-insensitively against the
// normalized text, so a source that stores `Y`/`yes` still works without a spec.
var dbDefaultSoftDeleteValues = []string{"1", "true", "t", "yes", "y"}

type dbSpec struct {
	Dialect  string
	Host     string
	Port     int
	Database string
	Schema   string
	Table    string
	// TableScope, when set, is the table path the document key carries: `schema.table`
	// for postgresql and `table` for mysql. It exists only for v2 (multi-table)
	// specs, which the service flattens back into this one-table shape; a v1 spec
	// leaves it empty and keeps its key untouched (doc/410 §4.1, §11.1).
	TableScope  string
	PK          []string
	Timestamp   string
	Content     []string
	Metadata    []string
	ContentAll  bool     // content_columns was "*": fill from the live schema
	Exclude     []string // exclude_columns: columns never read in ContentAll mode
	SoftDelete  string   // soft_delete_column: a matching row counts as deleted
	SoftValues  []string // soft_delete_values, lower-cased
	PageSize    int
	SSLMode     string
	ConnectSecs int
}

func (p *databaseProvider) ValidateSpec(spec map[string]any) error {
	_, err := parseDBSpec(p.dialect, spec)
	return err
}

// ValidateConnSpec validates everything ValidateSpec does except `table`, so the
// wizard can check "this triple reaches a database" while it is still choosing
// tables. It is the same parseDBConn that ListTables uses, which is the point:
// the check and the read cannot disagree about what a valid connection is.
func (p *databaseProvider) ValidateConnSpec(spec map[string]any) error {
	_, err := parseDBConn(p.dialect, spec)
	return err
}

// parseDBConn reads the connection-shaped half of a DB spec: host, port,
// database, schema, sslmode, connect timeout. It exists because table discovery
// has to run *before* a table name exists (doc/409 T06), so "table is required"
// belongs to parseDBSpec and not here — a wizard that cannot see the tables
// first can only be answered by a human copying names out of psql.
func parseDBConn(dialect string, spec map[string]any) (dbSpec, error) {
	out := dbSpec{
		Dialect:  dialect,
		Host:     strings.TrimSpace(specString(spec, "host")),
		Database: strings.TrimSpace(specString(spec, "database")),
		Schema:   strings.TrimSpace(specString(spec, "schema")),
		SSLMode:  strings.TrimSpace(specString(spec, "sslmode")),
	}
	if out.Host == "" {
		return out, errors.New("host is required")
	}
	if out.Database == "" {
		return out, errors.New("database is required")
	}
	defPort := 3306
	if dialect == "postgresql" {
		defPort = 5432
	}
	port, err := specInt(spec, "port", defPort)
	if err != nil {
		return out, err
	}
	if port < 1 || port > 65535 {
		return out, fmt.Errorf("port must be between 1 and 65535, got %d", port)
	}
	out.Port = port
	secs, err := specInt(spec, "connect_timeout_sec", int(dbConnectTimeout/time.Second))
	if err != nil {
		return out, err
	}
	if secs < 1 || secs > 120 {
		return out, fmt.Errorf("connect_timeout_sec must be between 1 and 120, got %d", secs)
	}
	out.ConnectSecs = secs
	if out.Schema == "" {
		if dialect == "postgresql" {
			out.Schema = "public"
		} else {
			// MySQL's information_schema calls the database the schema.
			out.Schema = out.Database
		}
	}
	if out.SSLMode == "" {
		out.SSLMode = "prefer"
	}
	switch out.SSLMode {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		return out, fmt.Errorf("sslmode %q is not one of disable/allow/prefer/require/verify-ca/verify-full", out.SSLMode)
	}
	for _, id := range []string{out.Database, out.Schema} {
		if !dbIdentRE.MatchString(id) {
			return out, fmt.Errorf("%q is not a plain SQL identifier", id)
		}
	}
	return out, nil
}

func parseDBSpec(dialect string, spec map[string]any) (dbSpec, error) {
	out, err := parseDBConn(dialect, spec)
	if err != nil {
		return out, err
	}
	out.Table = strings.TrimSpace(specString(spec, "table"))
	out.PK = specList(spec, "primary_key")
	out.Timestamp = strings.TrimSpace(specString(spec, "timestamp_column"))
	out.Metadata = specList(spec, "metadata_columns")
	out.Exclude = specList(spec, "exclude_columns")
	out.SoftDelete = strings.TrimSpace(specString(spec, "soft_delete_column"))
	// `content_columns: "*"` is the subtraction direction and must be alone: a
	// wildcard mixed with names has no reading that is not a guess.
	content := specList(spec, "content_columns")
	switch {
	case len(content) == 1 && content[0] == "*":
		out.ContentAll = true
	case containsString(content, "*"):
		return out, errors.New(`content_columns: "*" must be the only entry (it means every column not excluded)`)
	default:
		out.Content = content
	}
	if out.Table == "" {
		return out, errors.New("table is required")
	}
	if !dbIdentRE.MatchString(out.Table) {
		return out, fmt.Errorf("%q is not a plain SQL identifier", out.Table)
	}
	// table_scope is written by the service when it flattens a v2 mapping, never by
	// a human: it decides the document key, so it must describe this very table.
	out.TableScope = strings.TrimSpace(specString(spec, "table_scope"))
	if out.TableScope != "" {
		segments := strings.Split(out.TableScope, ".")
		if len(segments) > 2 {
			return out, fmt.Errorf("table_scope %q has more than schema and table", out.TableScope)
		}
		for _, segment := range segments {
			if !dbIdentRE.MatchString(segment) {
				return out, fmt.Errorf("table_scope %q is not a plain SQL identifier path", out.TableScope)
			}
		}
		if segments[len(segments)-1] != out.Table {
			return out, fmt.Errorf("table_scope %q does not name table %q", out.TableScope, out.Table)
		}
	}
	size, err := specInt(spec, "page_size", dbDefaultPageRows)
	if err != nil {
		return out, err
	}
	if size < 1 || size > dbMaxPageRows {
		return out, fmt.Errorf("page_size must be between 1 and %d, got %d", dbMaxPageRows, size)
	}
	out.PageSize = size
	if len(out.PK) == 0 {
		return out, errors.New("primary_key is required (comma-separated for a composite key)")
	}
	seen := map[string]bool{}
	declared := append(append(append([]string{}, out.PK...), out.Content...), out.Metadata...)
	if out.SoftDelete != "" {
		declared = append(declared, out.SoftDelete)
	}
	declared = append(declared, out.Exclude...)
	for _, c := range declared {
		if !dbIdentRE.MatchString(c) {
			return out, fmt.Errorf("column %q is not a plain SQL identifier", c)
		}
		if seen[c] {
			return out, fmt.Errorf("column %q is listed twice", c)
		}
		seen[c] = true
	}
	if len(out.Exclude) > 0 && !out.ContentAll {
		return out, errors.New(`exclude_columns only applies when content_columns is "*"`)
	}
	if out.SoftDelete == "" {
		if len(specList(spec, "soft_delete_values")) > 0 {
			return out, errors.New("soft_delete_values is set but soft_delete_column is empty")
		}
	} else {
		vals := specList(spec, "soft_delete_values")
		if len(vals) == 0 {
			vals = dbDefaultSoftDeleteValues
		}
		out.SoftValues = make([]string, 0, len(vals))
		for _, v := range vals {
			v = strings.ToLower(strings.TrimSpace(v))
			if v == "" {
				continue
			}
			out.SoftValues = append(out.SoftValues, v)
		}
		if len(out.SoftValues) == 0 {
			return out, errors.New("soft_delete_values resolved to nothing")
		}
	}
	if out.Timestamp != "" {
		if !dbIdentRE.MatchString(out.Timestamp) {
			return out, fmt.Errorf("timestamp_column %q is not a plain SQL identifier", out.Timestamp)
		}
		if seen[out.Timestamp] {
			return out, fmt.Errorf("timestamp_column %q is already a key or content column", out.Timestamp)
		}
	}
	if len(out.Content) == 0 && !out.ContentAll {
		return out, errors.New(`content_columns is required: it decides what the document says (use "*" for every column not excluded)`)
	}
	return out, nil
}

func (p *databaseProvider) Test(ctx context.Context, spec map[string]any, cred map[string]string) error {
	ds, err := parseDBSpec(p.dialect, spec)
	if err != nil {
		return err
	}
	db, err := p.open(ds, cred)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, dbQueryTimeout)
	defer cancel()
	cols, err := p.columns(ctx, db, ds)
	if err != nil {
		return err
	}
	resolved, rerr := ds.resolve(p.columnOrder(ds))
	if rerr != nil {
		return rerr
	}
	for _, c := range resolved.selectedColumns() {
		if _, ok := cols[strings.ToLower(c)]; !ok {
			return fmt.Errorf("table %s has no column %q", ds.Table, c)
		}
	}
	// A read-only probe of the real query shape: it proves grants, the table and
	// the columns, not just that the port is open.
	if err := p.probe(ctx, db, resolved); err != nil {
		return err
	}
	return nil
}

func (p *databaseProvider) List(ctx context.Context, spec map[string]any, cred map[string]string, token string) ([]Entry, string, error) {
	ds, err := parseDBSpec(p.dialect, spec)
	if err != nil {
		return nil, "", err
	}
	db, err := p.open(ds, cred)
	if err != nil {
		return nil, "", err
	}
	after, err := decodeDBToken(token)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, dbQueryTimeout)
	defer cancel()
	if _, err := p.columns(ctx, db, ds); err != nil {
		return nil, "", err
	}
	resolved, rerr := ds.resolve(p.columnOrder(ds))
	if rerr != nil {
		return nil, "", rerr
	}
	ds = resolved

	// The page is accounted as one round trip from here on: spec errors and
	// column lookups fail before any row is read, and counting them as a scanned
	// page would make the run's `scan.pages` disagree with its `scan.rows`.
	started := time.Now()
	scanned := 0
	soft := 0
	defer func() { p.noteScanPage(scanned, soft, time.Since(started)) }()

	query, args := ds.selectSQL(after, ds.PageSize)
	rows, err := p.queryReadOnly(ctx, db, query, args...)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = rows.Close() }()

	cols := ds.selectedColumns()
	types := p.columnTypes(ds)
	entries := make([]Entry, 0, ds.PageSize)
	var last []dbValue
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, "", err
		}
		vals := make([]dbValue, len(cols))
		for i, c := range cols {
			vals[i] = normalizeDBValue(raw[i], types[strings.ToLower(c)])
		}
		row := ds.bindRow(cols, vals)
		// Advance the keyset position before deciding anything about the row: a
		// withheld row still occupies its place in the scan, and a page whose
		// last row is withheld must still hand out a token that moves past it.
		last = row.pkValues()
		scanned++
		if ds.softDeleted(row) {
			soft++
			continue
		}
		key := ds.entryKey(row.pkDisplay())
		content := ds.render(row)
		p.cache.remember(key, content)
		p.notePrimaryKey(row.pkValues())
		entries = append(entries, Entry{
			Key:      key,
			Size:     int64(len(content)),
			MTime:    row.mtime,
			Revision: ds.revision(row),
			Kind:     "record",
		})
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	// The token follows the rows *read*, not the rows kept: a page of withheld
	// rows is a full page, and answering "scan finished" there would let the
	// runtime tombstone every row the scan never reached.
	if scanned >= ds.PageSize {
		next = encodeDBToken(last)
	}
	return entries, next, nil
}

func (p *databaseProvider) Download(ctx context.Context, spec map[string]any, cred map[string]string, key string) ([]byte, error) {
	if content, ok := p.cache.get(key); ok {
		return content, nil
	}
	return nil, fmt.Errorf("row %q was not in the current scan page; a database document is rendered while it is scanned (fetch it through a sync run, not in isolation)", key)
}

// open returns the provider's pool, building it on first use. One provider
// instance is one sync run, so the pool lives exactly as long as the run.
func (p *databaseProvider) open(ds dbSpec, cred map[string]string) (*sql.DB, error) {
	p.once.Do(func() {
		p.cache.max = dbCacheMaxBytes
		dsn, err := ds.dsn(cred)
		if err != nil {
			p.err = err
			return
		}
		db, err := sql.Open(ds.driver(), dsn)
		if err != nil {
			p.err = err
			return
		}
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(2)
		db.SetConnMaxLifetime(10 * time.Minute)
		p.db = db
	})
	if p.err != nil {
		return nil, p.err
	}
	if p.db == nil {
		return nil, errors.New("database handle is closed")
	}
	return p.db, nil
}

func (ds dbSpec) driver() string {
	if ds.Dialect == "mysql" {
		return "mysql"
	}
	return "pgx"
}

func (ds dbSpec) dsn(cred map[string]string) (string, error) {
	user := strings.TrimSpace(cred["username"])
	if user == "" {
		return "", errors.New("credential username is required")
	}
	pass := cred["password"]
	host := ds.Host
	if ds.Dialect == "mysql" {
		cfg := mysqldrv.NewConfig()
		cfg.User = user
		cfg.Passwd = pass
		cfg.Net = "tcp"
		cfg.Addr = net.JoinHostPort(host, strconv.Itoa(ds.Port))
		cfg.DBName = ds.Database
		cfg.ParseTime = true
		cfg.Loc = time.UTC
		cfg.Timeout = time.Duration(ds.ConnectSecs) * time.Second
		cfg.ReadTimeout = dbQueryTimeout
		cfg.WriteTimeout = dbQueryTimeout
		return cfg.FormatDSN(), nil
	}
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(user, pass),
		Host:   net.JoinHostPort(host, strconv.Itoa(ds.Port)),
		Path:   "/" + ds.Database,
	}
	q := url.Values{}
	q.Set("sslmode", ds.SSLMode)
	q.Set("connect_timeout", strconv.Itoa(ds.ConnectSecs))
	q.Set("application_name", "ragflow-x-connector")
	// Both statements are enforced by the server, not by us trusting our own
	// SQL: this connector only ever reads, and no query may outlive the scan.
	q.Set("options", "-c default_transaction_read_only=on -c statement_timeout=60000")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// queryReadOnly runs one statement inside a read-only transaction, so a source
// user with write grants still cannot be made to write through this connector.
func (p *databaseProvider) queryReadOnly(ctx context.Context, db *sql.DB, query string, args ...any) (*txRows, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	// The rows are read to completion before the transaction ends: querying a
	// page and closing the tx underneath it is not allowed, and the page is
	// bounded, so holding it open for the page is the simple correct answer.
	return &txRows{Rows: rows, tx: tx}, nil
}

// txRows ties a row set to the transaction that produced it.
type txRows struct {
	*sql.Rows
	tx *sql.Tx
}

func (r *txRows) Close() error {
	err := r.Rows.Close()
	if rerr := r.tx.Rollback(); err == nil && rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
		err = rerr
	}
	return err
}

func (p *databaseProvider) probe(ctx context.Context, db *sql.DB, ds dbSpec) error {
	cols := ds.selectedColumns()
	query := ds.selectPrefix() + ds.quotedList(cols) + " FROM " + ds.qualifiedTable() + ds.limitClause(1)
	rows, err := p.queryReadOnly(ctx, db, query)
	if err != nil {
		return err
	}
	return rows.Close()
}

// columns reads the table's column -> data_type map once per run. It is also the
// column-existence check, so a typo fails with the column's name instead of a
// bare SQL error.
func (p *databaseProvider) columns(ctx context.Context, db *sql.DB, ds dbSpec) (map[string]string, error) {
	p.colMu.Lock()
	defer p.colMu.Unlock()
	ident := ds.Schema + "." + ds.Table
	if p.cols != nil && p.colsAt == ident {
		return p.cols, nil
	}
	var query string
	var args []any
	if ds.Dialect == "mysql" {
		query = "SELECT column_name, data_type FROM information_schema.columns WHERE table_schema = ? AND table_name = ? ORDER BY ordinal_position"
		args = []any{ds.Schema, ds.Table}
	} else {
		query = "SELECT column_name, data_type FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 ORDER BY ordinal_position"
		args = []any{ds.Schema, ds.Table}
	}
	rows, err := p.queryReadOnly(ctx, db, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	order := make([]string, 0, 16)
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return nil, err
		}
		out[strings.ToLower(name)] = strings.ToLower(typ)
		order = append(order, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("table %s.%s does not exist or is not visible to this user", ds.Schema, ds.Table)
	}
	p.cols = out
	p.colSeq = order
	p.colsAt = ident
	return out, nil
}

// dbMaxDiscoveredTables bounds a discovery answer. A schema with thousands of
// tables is a real thing (a warehouse), and silently returning the first N is
// how a wizard shows a list that is missing the table the operator wants. This
// refuses instead: the fix is to narrow the schema or bind by name, and both of
// those are decisions a human can make from the sentence.
const dbMaxDiscoveredTables = 500

// ListTables answers "what can I bind to?" against the connection alone. The
// response keeps the source's own ordinal column order, which is the order a
// `content_columns: "*"` spec resolves to — what the wizard shows is what a
// scan will read.
func (p *databaseProvider) ListTables(ctx context.Context, spec map[string]any, cred map[string]string) ([]TableInfo, error) {
	ds, err := parseDBConn(p.dialect, spec)
	if err != nil {
		return nil, err
	}
	db, err := p.open(ds, cred)
	if err != nil {
		return nil, err
	}
	// No `defer db.Close()` here: the pool belongs to the provider instance, not to
	// this call. Discover-then-scan is one request on one instance
	// (PreviewConnector fingerprints and then renders rows), so closing here hands
	// the scan a closed pool and it fails with "sql: database is closed" — measured
	// on 151 against the v1.1.0 engine, 2026-12-08. CloseProvider closes it once, at
	// the end of the run.
	ctx, cancel := context.WithTimeout(ctx, dbQueryTimeout)
	defer cancel()
	// One round trip for tables *and* columns: a per-table column query turns a
	// 200-table schema into 201 requests against a source the operator was told
	// would be read cheaply. MySQL reports views as 'VIEW' and tables as
	// 'BASE TABLE', same words PostgreSQL uses for ordinary tables.
	var query string
	if ds.Dialect == "mysql" {
		query = `SELECT t.table_name, t.table_type, c.column_name, c.data_type
FROM information_schema.tables t
JOIN information_schema.columns c
  ON c.table_schema = t.table_schema AND c.table_name = t.table_name
WHERE t.table_schema = ? AND t.table_type IN ('BASE TABLE', 'VIEW')
ORDER BY t.table_name, c.ordinal_position`
	} else {
		query = `SELECT t.table_name, t.table_type, c.column_name, c.data_type
FROM information_schema.tables t
JOIN information_schema.columns c
  ON c.table_schema = t.table_schema AND c.table_name = t.table_name
WHERE t.table_schema = $1 AND t.table_type IN ('BASE TABLE', 'VIEW')
ORDER BY t.table_name, c.ordinal_position`
	}
	rows, err := p.queryReadOnly(ctx, db, query, ds.Schema)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]TableInfo, 0, 32)
	for rows.Next() {
		var table, kind, column, typ string
		if err := rows.Scan(&table, &kind, &column, &typ); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].Name != table {
			k, ok := tableKind(kind)
			if !ok {
				return nil, fmt.Errorf("%s.%s reports table_type %q, which is neither a table nor a view", ds.Schema, table, kind)
			}
			out = append(out, TableInfo{Name: table, Kind: k, Columns: make([]ColumnInfo, 0, 8)})
		}
		last := &out[len(out)-1]
		last.Columns = append(last.Columns, ColumnInfo{Name: column, Type: strings.ToLower(typ)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Release the read transaction before the constraint reads: they are separate
	// statements on the same pool, and holding one connection per discovery step
	// is how a 100-table schema meets a pool of four.
	_ = rows.Close()
	if err := p.attachConstraints(ctx, db, ds, out); err != nil {
		return nil, err
	}
	if len(out) > dbMaxDiscoveredTables {
		return nil, fmt.Errorf("schema %s has more than %d tables; narrow the schema instead of binding to a truncated list", ds.Schema, dbMaxDiscoveredTables)
	}
	return out, nil
}

// discoveredKey is one index or primary-key constraint exactly as the catalog
// reports it: grouped by its own identity, columns in index order, each column
// carrying whether it is NOT NULL.
//
// The not-null flag travels with the column rather than being a property of
// the index because a *nullable* unique index does not identify a row — SQL
// permits any number of NULLs in it — so the caller has to see which column made
// the difference (doc/410 §6.2 R2).
type discoveredKey struct {
	table   string
	id      string // index identity: `indexrelid` on PostgreSQL, index name on MySQL
	primary bool
	columns []string
	notNull []bool
}

// discoveryKeys reads every primary-key constraint and unique index of the
// schema in one round trip per dialect. Partial indexes are excluded: a unique
// index over `WHERE deleted_at IS NULL` is unique *among live rows*, and offering
// it as the document identity would make a resurrected row a duplicate key the
// source itself considers legal.
func (p *databaseProvider) discoveryKeys(ctx context.Context, db *sql.DB, ds dbSpec) ([]discoveredKey, error) {
	var query string
	if ds.Dialect == "mysql" {
		query = `SELECT s.table_name, s.index_name, s.column_name, c.is_nullable
FROM information_schema.statistics s
JOIN information_schema.columns c
  ON c.table_schema = s.table_schema AND c.table_name = s.table_name AND c.column_name = s.column_name
WHERE s.table_schema = ? AND s.non_unique = 0
ORDER BY s.table_name, s.index_name, s.seq_in_index`
	} else {
		// `unnest(indkey)` needs the cast: `int2vector` is not an array type. `attnum = 0`
		// marks an expression column, whose index we drop entirely rather than
		// report half of.
		query = `SELECT c.relname, i.indisprimary, i.indexrelid::text, a.attname, a.attnotnull
FROM pg_index i
JOIN pg_class c ON c.oid = i.indrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN LATERAL unnest(i.indkey::smallint[]) WITH ORDINALITY AS k(attnum, ord) ON true
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = k.attnum
WHERE n.nspname = $1
  AND i.indisvalid AND i.indisready AND i.indpred IS NULL
  AND (i.indisprimary OR i.indisunique)
  AND NOT (0 = ANY (i.indkey::smallint[]))
ORDER BY c.relname, i.indexrelid, k.ord`
	}
	rows, err := p.queryReadOnly(ctx, db, query, ds.Schema)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []discoveredKey
	for rows.Next() {
		var table, id, column string
		var primary, notNull bool
		if ds.Dialect == "mysql" {
			var nullable string
			if err := rows.Scan(&table, &id, &column, &nullable); err != nil {
				return nil, err
			}
			primary = strings.EqualFold(id, "PRIMARY")
			notNull = strings.EqualFold(nullable, "NO")
		} else {
			if err := rows.Scan(&table, &primary, &id, &column, &notNull); err != nil {
				return nil, err
			}
		}
		if n := len(out); n == 0 || out[n-1].id != id || out[n-1].table != table {
			out = append(out, discoveredKey{table: table, id: id, primary: primary})
		}
		last := &out[len(out)-1]
		last.columns = append(last.columns, column)
		last.notNull = append(last.notNull, notNull)
	}
	return out, rows.Err()
}

// discoveryRowEstimates reads the source's own row estimate per table. It is an
// estimate on purpose: `COUNT(*)` on a 12-million-row table is a scan, and the
// only question this answers is "is this table big enough to warn about"
// (doc/410 §6.1).
func (p *databaseProvider) discoveryRowEstimates(ctx context.Context, db *sql.DB, ds dbSpec) (map[string]int64, error) {
	var query string
	if ds.Dialect == "mysql" {
		query = `SELECT table_name, COALESCE(table_rows, 0) FROM information_schema.tables WHERE table_schema = ?`
	} else {
		// `reltuples` is -1 for a table the planner has never analyzed; GREATEST keeps
		// that from arriving as a negative document count.
		query = `SELECT c.relname, GREATEST(c.reltuples, 0)::bigint
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f')`
	}
	rows, err := p.queryReadOnly(ctx, db, query, ds.Schema)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]int64, 32)
	for rows.Next() {
		var table string
		var estimate int64
		if err := rows.Scan(&table, &estimate); err != nil {
			return nil, err
		}
		out[table] = estimate
	}
	return out, rows.Err()
}

// attachConstraints fills the three constraint fields of a discovery answer.
// Failure here fails the whole answer: a suggestion derived from a partially read
// catalog would present "no unique index" as fact, which is exactly the guess
// this feature exists to replace.
func (p *databaseProvider) attachConstraints(ctx context.Context, db *sql.DB, ds dbSpec, out []TableInfo) error {
	keys, err := p.discoveryKeys(ctx, db, ds)
	if err != nil {
		return err
	}
	estimates, err := p.discoveryRowEstimates(ctx, db, ds)
	if err != nil {
		return err
	}
	byTable := make(map[string][]discoveredKey, len(out))
	for _, k := range keys {
		byTable[k.table] = append(byTable[k.table], k)
	}
	for i := range out {
		out[i].PrimaryKey, out[i].UniqueKeys = splitDiscoveredKeys(byTable[out[i].Name])
		out[i].EstimatedRows = estimates[out[i].Name]
	}
	return nil
}

// splitDiscoveredKeys separates the primary key from the usable unique indexes.
// A unique index is usable as an identity only when every one of its columns is
// NOT NULL, and an index that repeats the primary key's column set is dropped:
// offering the same identity twice makes the wizard look like it has a choice
// where it does not. Survivors are ordered fewest-columns-first, which is the
// order doc/410 §6.2 R3 picks from.
func splitDiscoveredKeys(keys []discoveredKey) (primary []string, unique [][]string) {
	for _, k := range keys {
		if k.primary {
			primary = append([]string(nil), k.columns...)
		}
	}
	seen := make(map[string]bool, len(keys))
	if len(primary) > 0 {
		seen[strings.Join(primary, "\x00")] = true
	}
	for _, k := range keys {
		if k.primary || len(k.columns) == 0 || !allTrue(k.notNull) {
			continue
		}
		sig := strings.Join(k.columns, "\x00")
		if seen[sig] {
			continue
		}
		seen[sig] = true
		unique = append(unique, append([]string(nil), k.columns...))
	}
	sort.SliceStable(unique, func(i, j int) bool {
		if len(unique[i]) != len(unique[j]) {
			return len(unique[i]) < len(unique[j])
		}
		return strings.Join(unique[i], ",") < strings.Join(unique[j], ",")
	})
	return primary, unique
}

func allTrue(flags []bool) bool {
	for _, f := range flags {
		if !f {
			return false
		}
	}
	return len(flags) > 0
}

// tableKind translates `information_schema.tables.table_type` into the two words
// the API documents (`interface.go` TableInfo.Kind: "table" | "view").
//
// It exists because the first cut lower-cased the source's own wording, so every
// ordinary table arrived as "base table" — a value no client switching on the
// documented kind can match, and one the 151 contract test caught rather than a
// wizard rendering an empty badge. A word outside the two is an error instead of a
// new kind invented on the wire: a client that has never heard of it cannot render
// it, and a table we cannot classify is not one a binding should be built on.
func tableKind(reported string) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(reported)) {
	case "BASE TABLE", "TABLE":
		return "table", true
	case "VIEW":
		return "view", true
	}
	return "", false
}

// SchemaFingerprint hashes the table's (column, type) set. Sorted, so an
// unrelated column reorder is not drift; length-prefixed, so the encoding
// cannot be made ambiguous by a column called `bigint` in a table whose types
// spell another column's name.
func (p *databaseProvider) SchemaFingerprint(ctx context.Context, spec map[string]any, cred map[string]string) (string, error) {
	ds, err := parseDBSpec(p.dialect, spec)
	if err != nil {
		return "", err
	}
	db, err := p.open(ds, cred)
	if err != nil {
		return "", err
	}
	// Same ownership rule as ListTables: the fingerprint is one step of a run on
	// this instance (PreviewConnector calls it before the rows are rendered), so the
	// pool outlives the call.
	ctx, cancel := context.WithTimeout(ctx, dbQueryTimeout)
	defer cancel()
	cols, err := p.columns(ctx, db, ds)
	if err != nil {
		return "", err
	}
	return schemaFingerprintOfColumns(cols), nil
}

// schemaFingerprintOfColumns is the pure half of the fingerprint: sorted so an
// unrelated column reorder is not drift, length-prefixed so a column literally
// named `bigint` cannot impersonate a type, and versioned so a future change to
// the encoding is a visible new prefix instead of a silent re-fingerprint of
// every binding in the product.
func schemaFingerprintOfColumns(cols map[string]string) string {
	names := make([]string, 0, len(cols))
	for name := range cols {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	h.Write([]byte("schema/v1\n"))
	for _, name := range names {
		_, _ = fmt.Fprintf(h, "%d:%s=%d:%s\n", len(name), name, len(cols[name]), cols[name])
	}
	return "schema/v1:" + hex.EncodeToString(h.Sum(nil))[:32]
}

// noteScanPage accumulates one page of the run's accounting.
func (p *databaseProvider) noteScanPage(rows, soft int, took time.Duration) {
	p.stMu.Lock()
	defer p.stMu.Unlock()
	p.st.Pages++
	p.st.Rows += rows
	p.st.SoftDeleted += soft
	p.st.QueryMillis += took.Milliseconds()
}

// ScanStats implements ScanStatsReporter: the run's own numbers, read once by
// the runtime after the last page.
func (p *databaseProvider) ScanStats() ScanStats {
	p.stMu.Lock()
	defer p.stMu.Unlock()
	return p.st
}

// notePrimaryKey records one published row's key tuple. Withheld (soft-deleted)
// rows are deliberately left out: the set is "what should be live in the target",
// and a withheld row is already being tombstoned by the diff. Counting it here
// would let the proof claim a row that no document represents.
func (p *databaseProvider) notePrimaryKey(values []dbValue) {
	tuple := make([]KeyValue, 0, len(values))
	for _, v := range values {
		tuple = append(tuple, KeyValue{Type: v.kind, Value: v.text})
	}
	encoded := EncodeKeyTuple(tuple)
	p.stMu.Lock()
	p.pkSeq = append(p.pkSeq, encoded)
	p.stMu.Unlock()
}

// ScannedPrimaryKeys implements PrimaryKeySetReporter.
func (p *databaseProvider) ScannedPrimaryKeys() []string {
	p.stMu.Lock()
	defer p.stMu.Unlock()
	out := make([]string, len(p.pkSeq))
	copy(out, p.pkSeq)
	return out
}

// columnOrder returns the table's columns in ordinal order (the order a human
// reads in the information_schema panel), which is what makes a wildcard
// resolution deterministic.
func (p *databaseProvider) columnOrder(ds dbSpec) []string {
	p.colMu.Lock()
	defer p.colMu.Unlock()
	if p.colsAt != ds.Schema+"."+ds.Table || p.colSeq == nil {
		return nil
	}
	return append([]string(nil), p.colSeq...)
}

// resolve fills `content_columns: "*"` from the live schema. It runs after the
// column lookup because "everything except these three" needs to know what
// "everything" is; the ordinal order is what makes two scans of an unchanged
// table agree, and an added column shows up as a content change rather than as
// silence.
func (ds dbSpec) resolve(order []string) (dbSpec, error) {
	if !ds.ContentAll {
		return ds, nil
	}
	skip := map[string]bool{}
	mark := func(list ...string) {
		for _, c := range list {
			if c != "" {
				skip[strings.ToLower(c)] = true
			}
		}
	}
	mark(ds.PK...)
	mark(ds.Metadata...)
	mark(ds.Exclude...)
	mark(ds.Timestamp, ds.SoftDelete)
	content := make([]string, 0, len(order))
	for _, c := range order {
		if skip[strings.ToLower(c)] {
			continue
		}
		content = append(content, c)
	}
	if len(content) == 0 {
		return ds, fmt.Errorf(`content_columns "*" resolved to no columns on %s: every column is a key, the timestamp, metadata, excluded or the soft-delete column`, ds.Table)
	}
	out := ds
	out.Content = content
	out.ContentAll = false
	return out, nil
}

func (p *databaseProvider) columnTypes(ds dbSpec) map[string]string {
	p.colMu.Lock()
	defer p.colMu.Unlock()
	if p.colsAt != ds.Schema+"."+ds.Table || p.cols == nil {
		return map[string]string{}
	}
	return p.cols
}

func (ds dbSpec) qualifiedTable() string {
	if ds.Dialect == "mysql" {
		return ds.quoteIdent(ds.Database) + "." + ds.quoteIdent(ds.Table)
	}
	return ds.quoteIdent(ds.Schema) + "." + ds.quoteIdent(ds.Table)
}

func (ds dbSpec) quoteIdent(ident string) string {
	if ds.Dialect == "mysql" {
		return "`" + ident + "`"
	}
	return `"` + ident + `"`
}

func (ds dbSpec) quotedList(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = ds.quoteIdent(c)
	}
	return strings.Join(out, ", ")
}

func (ds dbSpec) placeholder(n int) string {
	if ds.Dialect == "mysql" {
		return "?"
	}
	return "$" + strconv.Itoa(n)
}

func (ds dbSpec) limitClause(n int) string {
	return " LIMIT " + strconv.Itoa(n)
}

func (ds dbSpec) selectPrefix() string { return "SELECT " }

// selectedColumns is the scan's column list: keys first (they order the scan),
// then the timestamp, then what the document says.
func (ds dbSpec) selectedColumns() []string {
	out := make([]string, 0, len(ds.PK)+len(ds.Content)+len(ds.Metadata)+2)
	out = append(out, ds.PK...)
	if ds.Timestamp != "" {
		out = append(out, ds.Timestamp)
	}
	if ds.SoftDelete != "" {
		out = append(out, ds.SoftDelete)
	}
	out = append(out, ds.Content...)
	out = append(out, ds.Metadata...)
	return out
}

// softDeleted answers the one question the spec's soft-delete column asks: does
// this row still exist for readers? The comparison is on the normalized text so
// a PostgreSQL `true`, a MySQL `1` and a `Y` all work from the same default set.
func (ds dbSpec) softDeleted(row dbRow) bool {
	if ds.SoftDelete == "" {
		return false
	}
	i := indexOf(row.cols, ds.SoftDelete)
	if i < 0 || i >= len(row.vals) {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(row.vals[i].text))
	for _, v := range ds.SoftValues {
		if text == v {
			return true
		}
	}
	return false
}

// selectSQL is one keyset page. The comparison is a row constructor so a
// composite key pages lexicographically in one predicate instead of a chain of
// ORs that a planner can turn back into a scan.
func (ds dbSpec) selectSQL(after []dbValue, limit int) (string, []any) {
	var b strings.Builder
	b.WriteString(ds.selectPrefix())
	b.WriteString(ds.quotedList(ds.selectedColumns()))
	b.WriteString(" FROM ")
	b.WriteString(ds.qualifiedTable())
	args := make([]any, 0, len(ds.PK)+1)
	if len(after) == len(ds.PK) && len(after) > 0 {
		placeholders := make([]string, len(ds.PK))
		for i, v := range after {
			placeholders[i] = ds.placeholder(i + 1)
			args = append(args, v.arg())
		}
		if len(ds.PK) == 1 {
			b.WriteString(" WHERE " + ds.quoteIdent(ds.PK[0]) + " > " + placeholders[0])
		} else {
			b.WriteString(" WHERE (" + ds.quotedList(ds.PK) + ") > (" + strings.Join(placeholders, ", ") + ")")
		}
	}
	b.WriteString(" ORDER BY " + ds.quotedList(ds.PK))
	b.WriteString(ds.limitClause(limit))
	return b.String(), args
}

// dbRow is one scanned row after normalization: the columns in scan order, the
// typed values, and the two derived fields the ledger and the document need.
type dbRow struct {
	cols  []string
	vals  []dbValue
	pk    int
	mtime time.Time
	tsV   *dbValue
}

func (ds dbSpec) bindRow(cols []string, vals []dbValue) dbRow {
	row := dbRow{cols: cols, vals: vals, pk: len(ds.PK)}
	if ds.Timestamp != "" {
		if i := indexOf(cols, ds.Timestamp); i >= 0 {
			v := vals[i]
			row.tsV = &v
			if t, ok := v.timeValue(); ok {
				row.mtime = t
			}
		}
	}
	return row
}

func (r dbRow) pkValues() []dbValue {
	if r.pk > len(r.vals) {
		return append([]dbValue(nil), r.vals...)
	}
	return append([]dbValue(nil), r.vals[:r.pk]...)
}

// pkDisplay is the human half of the source id: `id=42`, or `a=1,b=7`.
func (r dbRow) pkDisplay() string {
	parts := make([]string, 0, r.pk)
	for i := 0; i < r.pk && i < len(r.cols) && i < len(r.vals); i++ {
		parts = append(parts, r.cols[i]+"="+r.vals[i].text)
	}
	return strings.Join(parts, ",")
}

// entryKey is doc/306 §6.2.1's stable id, made into a document name: the
// provider and database identify the source, the primary key identifies the row.
//
// A v2 connector adds the table to both halves (doc/410 §4.1): the prefix gets the
// table scope, because the same primary key exists in every table of the database,
// and the basename gets it as well, because `path.Base(key)` is the document's
// display name and a set of tables sharing one name (`id=1.md` fifty times) is not
// a set anybody can read.
func (ds dbSpec) entryKey(pkDisplay string) string {
	if ds.TableScope == "" {
		return sourceDocKey(ds.Dialect+":"+ds.Database, pkDisplay)
	}
	return sourceDocKey(ds.Dialect+":"+ds.Database+":"+ds.TableScope, ds.Table+"__"+pkDisplay)
}

// revision is a fingerprint of the typed row, not of the rendered bytes, so a
// whitespace-only change in the renderer cannot pass for a content change. The
// renderer version is mixed in deliberately: changing the rendering *should*
// republish, and that has to be visible to the diff.
func (ds dbSpec) revision(row dbRow) string {
	parts := make([]string, 0, len(row.cols)+2)
	parts = append(parts, dbRenderVersion, ds.Dialect+":"+ds.Database+"."+ds.Table)
	for i, c := range row.cols {
		if i >= len(row.vals) {
			break
		}
		parts = append(parts, c+":"+row.vals[i].kind+":"+row.vals[i].text)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	return "db:" + hex.EncodeToString(sum[:16])
}

// render writes the row as Markdown: provenance, key, then one section per
// content column in the configured order. Deterministic by construction.
func (ds dbSpec) render(row dbRow) []byte {
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(row.pkDisplay())
	b.WriteString("\n\n- source: ")
	b.WriteString(ds.Dialect)
	b.WriteString(":")
	b.WriteString(ds.Database)
	b.WriteString(".")
	b.WriteString(ds.Table)
	b.WriteString("\n- primary key: ")
	b.WriteString(row.pkDisplay())
	if row.tsV != nil {
		b.WriteString("\n- ")
		b.WriteString(ds.Timestamp)
		b.WriteString(": ")
		b.WriteString(row.tsV.text)
	}
	for _, m := range ds.Metadata {
		if i := indexOf(row.cols, m); i >= 0 && i < len(row.vals) {
			b.WriteString("\n- ")
			b.WriteString(m)
			b.WriteString(": ")
			b.WriteString(row.vals[i].render())
		}
	}
	b.WriteString("\n")
	for _, c := range ds.Content {
		i := indexOf(row.cols, c)
		if i < 0 || i >= len(row.vals) {
			continue
		}
		b.WriteString("\n## ")
		b.WriteString(c)
		b.WriteString("\n\n")
		b.WriteString(row.vals[i].render())
		b.WriteString("\n")
	}
	return []byte(b.String())
}

// dbValue is one normalized column value: a kind (which decides the leading
// comparison encoding and the rendering) and its text form.
type dbValue struct {
	kind string
	text string
}

// MarshalJSON / UnmarshalJSON keep the cursor token compact and total: the
// values it has to rebuild are the kinds and texts it stored, nothing else.
func (v dbValue) MarshalJSON() ([]byte, error) {
	return json.Marshal([2]string{v.kind, v.text})
}

func (v *dbValue) UnmarshalJSON(b []byte) error {
	var pair []string
	if err := json.Unmarshal(b, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return errors.New("database cursor value must be a [kind, text] pair")
	}
	v.kind, v.text = pair[0], pair[1]
	return nil
}

func (v dbValue) render() string { return v.text }

func (v dbValue) arg() any {
	switch v.kind {
	case "null":
		return nil
	case "int":
		if n, err := strconv.ParseInt(v.text, 10, 64); err == nil {
			return n
		}
		return v.text
	case "uint":
		if n, err := strconv.ParseUint(v.text, 10, 64); err == nil {
			return n
		}
		return v.text
	case "float":
		if f, err := strconv.ParseFloat(v.text, 64); err == nil {
			return f
		}
		return v.text
	case "bool":
		return v.text == "true"
	case "time":
		if t, err := time.Parse(time.RFC3339Nano, v.text); err == nil {
			return t
		}
		return v.text
	default:
		return v.text
	}
}

func (v dbValue) timeValue() (time.Time, bool) {
	if v.kind != "time" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, v.text)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// normalizeDBValue fixes the text form of a scanned value. The driver hands back
// Go types that differ by dialect (MySQL integers are []byte unless the column is
// a number, PostgreSQL timestamps are time.Time), so everything that leaves this
// function is decision-free: one kind, one text.
func normalizeDBValue(raw any, dataType string) dbValue {
	switch t := raw.(type) {
	case nil:
		return dbValue{kind: "null", text: "null"}
	case int64:
		return dbValue{kind: "int", text: strconv.FormatInt(t, 10)}
	case uint64:
		return dbValue{kind: "uint", text: strconv.FormatUint(t, 10)}
	case int32:
		return dbValue{kind: "int", text: strconv.FormatInt(int64(t), 10)}
	case int:
		return dbValue{kind: "int", text: strconv.Itoa(t)}
	case float64:
		return dbValue{kind: "float", text: strconv.FormatFloat(t, 'g', -1, 64)}
	case float32:
		return dbValue{kind: "float", text: strconv.FormatFloat(float64(t), 'g', -1, 32)}
	case bool:
		return dbValue{kind: "bool", text: strconv.FormatBool(t)}
	case time.Time:
		return dbValue{kind: "time", text: t.UTC().Format(time.RFC3339Nano)}
	case string:
		return normalizeDBText([]byte(t), dataType)
	case []byte:
		return normalizeDBText(t, dataType)
	default:
		return dbValue{kind: "text", text: fmt.Sprint(t)}
	}
}

func normalizeDBText(raw []byte, dataType string) dbValue {
	switch dataType {
	case "json", "jsonb":
		var v any
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&v); err == nil {
			if norm, merr := canonicalJSONIndent(v); merr == nil {
				return dbValue{kind: "json", text: string(norm)}
			}
		}
		return dbValue{kind: "json", text: string(raw)}
	case "bytea", "blob", "tinyblob", "mediumblob", "longblob", "binary", "varbinary", "bit":
		if utf8.Valid(raw) && !hasControlBytes(raw) {
			return dbValue{kind: "text", text: string(raw)}
		}
		return dbValue{kind: "binary", text: fmt.Sprintf("<binary %d bytes>", len(raw))}
	}
	if !utf8.Valid(raw) {
		return dbValue{kind: "binary", text: fmt.Sprintf("<non-utf8 %d bytes>", len(raw))}
	}
	return dbValue{kind: "text", text: string(raw)}
}

func hasControlBytes(b []byte) bool {
	for _, c := range b {
		if c < 0x09 {
			return true
		}
	}
	return false
}

// dbToken is the opaque pagination token: the primary-key values of the last row
// of the page, encoded with their kinds so the comparison it rebuilds is the
// same comparison the previous page used.
type dbToken struct {
	After []dbValue `json:"after"`
}

func encodeDBToken(vals []dbValue) string {
	if len(vals) == 0 {
		return ""
	}
	b, err := json.Marshal(dbToken{After: vals})
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeDBToken(token string) ([]dbValue, error) {
	if strings.TrimSpace(token) == "" {
		return nil, nil
	}
	var t dbToken
	if err := json.Unmarshal([]byte(token), &t); err != nil {
		return nil, fmt.Errorf("invalid database cursor: %w", err)
	}
	return t.After, nil
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if strings.EqualFold(s, v) {
			return i
		}
	}
	return -1
}
