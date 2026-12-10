package connector

import (
	"context"
	"strings"
	"testing"
	"time"
)

// oneTableSpec spells a flat v1 spec, which is also the shape the service
// derives for each table of a v2 spec.
func oneTableSpec(pairs ...string) map[string]any {
	out := make(map[string]any, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = pairs[i+1]
	}
	return out
}

func dbSpecFor(t *testing.T, dialect string, extra map[string]any) dbSpec {
	t.Helper()
	spec := map[string]any{
		"host":            "db.example",
		"database":        "erp",
		"table":           "orders",
		"primary_key":     "id",
		"content_columns": "title,body",
	}
	for k, v := range extra {
		spec[k] = v
	}
	out, err := parseDBSpec(dialect, spec)
	if err != nil {
		t.Fatalf("spec rejected: %v", err)
	}
	return out
}

func TestDBSpecDefaultsAndValidation(t *testing.T) {
	pg := dbSpecFor(t, "postgresql", nil)
	if pg.Port != 5432 || pg.Schema != "public" || pg.PageSize != dbDefaultPageRows || pg.SSLMode != "prefer" {
		t.Fatalf("postgres defaults: %+v", pg)
	}
	my := dbSpecFor(t, "mysql", nil)
	if my.Port != 3306 || my.Schema != "erp" {
		t.Fatalf("mysql defaults: %+v", my)
	}

	cases := []struct {
		name  string
		spec  map[string]any
		wants string
	}{
		{"no table", map[string]any{"host": "h", "database": "d", "primary_key": "id", "content_columns": "b"}, "table"},
		{"no pk", map[string]any{"host": "h", "database": "d", "table": "t", "content_columns": "b"}, "primary_key"},
		{"no content", map[string]any{"host": "h", "database": "d", "table": "t", "primary_key": "id"}, "content_columns"},
		{"injection", map[string]any{"host": "h", "database": "d", "table": "orders; DROP TABLE x", "primary_key": "id", "content_columns": "b"}, "identifier"},
		{"duplicate column", map[string]any{"host": "h", "database": "d", "table": "t", "primary_key": "id", "content_columns": "body,id"}, "twice"},
		{"bad sslmode", map[string]any{"host": "h", "database": "d", "table": "t", "primary_key": "id", "content_columns": "b", "sslmode": "sometimes"}, "sslmode"},
		{"bad page size", map[string]any{"host": "h", "database": "d", "table": "t", "primary_key": "id", "content_columns": "b", "page_size": "100000"}, "page_size"},
	}
	for _, c := range cases {
		if _, err := parseDBSpec("postgresql", c.spec); err == nil {
			t.Fatalf("%s: expected a rejection", c.name)
		} else if !strings.Contains(err.Error(), c.wants) {
			t.Fatalf("%s: error %q does not mention %q", c.name, err, c.wants)
		}
	}
}

func TestDBSelectSQLIsKeysetNotOffset(t *testing.T) {
	pg := dbSpecFor(t, "postgresql", map[string]any{"timestamp_column": "updated_at", "metadata_columns": "status"})
	query, args := pg.selectSQL(nil, 100)
	if strings.Contains(strings.ToUpper(query), "OFFSET") {
		t.Fatalf("query uses OFFSET: %s", query)
	}
	want := `SELECT "id", "updated_at", "title", "body", "status" FROM "public"."orders" ORDER BY "id" LIMIT 100`
	if query != want {
		t.Fatalf("first page query\n got: %s\nwant: %s", query, want)
	}
	if len(args) != 0 {
		t.Fatalf("first page should carry no args, got %v", args)
	}

	after := []dbValue{{kind: "int", text: "42"}}
	query, args = pg.selectSQL(after, 50)
	if !strings.Contains(query, `WHERE "id" > $1`) {
		t.Fatalf("keyset predicate missing: %s", query)
	}
	if len(args) != 1 || args[0].(int64) != 42 {
		t.Fatalf("args = %#v, want []any{int64(42)}", args)
	}

	// Composite key: one row comparison, not a chain of ORs.
	pg2 := dbSpecFor(t, "postgresql", map[string]any{"primary_key": "a,b", "content_columns": "body"})
	query, args = pg2.selectSQL([]dbValue{{kind: "int", text: "1"}, {kind: "text", text: "x"}}, 10)
	if !strings.Contains(query, `WHERE ("a", "b") > ($1, $2)`) {
		t.Fatalf("composite predicate missing: %s", query)
	}
	if len(args) != 2 || args[1].(string) != "x" {
		t.Fatalf("composite args = %#v", args)
	}
	if !strings.Contains(query, `ORDER BY "a", "b"`) {
		t.Fatalf("composite order missing: %s", query)
	}

	my := dbSpecFor(t, "mysql", nil)
	query, args = my.selectSQL([]dbValue{{kind: "int", text: "7"}}, 10)
	if !strings.Contains(query, "`orders`") || !strings.Contains(query, "WHERE `id` > ?") {
		t.Fatalf("mysql query shape: %s", query)
	}
	if len(args) != 1 {
		t.Fatalf("mysql args = %#v", args)
	}
}

func TestDBEntryKeyAndRevision(t *testing.T) {
	ds := dbSpecFor(t, "mysql", nil)
	key := ds.entryKey("id=10086")
	if key != "mysql:erp:id=10086.md" {
		t.Fatalf("key = %q, want mysql:erp:id=10086.md", key)
	}
	// A key that would need sanitizing still has to be unique, so it carries a
	// hash of the original instead of collapsing into its neighbor.
	odd := ds.entryKey("code=A/B")
	odd2 := ds.entryKey("code=A_B")
	if odd == odd2 {
		t.Fatalf("sanitized keys collided: %q", odd)
	}
	if !strings.HasSuffix(odd, ".md") || strings.Contains(odd, "/") {
		t.Fatalf("odd key %q is not a document name", odd)
	}

	// A v2 mapping carries table_scope, and then the key names the table twice: in
	// the prefix (identity) and in the basename (display name). Without the second
	// half every table of a database would hand the engine a document called
	// `id=10086.md` (doc/410 §4.1, §5.8).
	scoped := ds
	scoped.TableScope = "erp.orders"
	got := scoped.entryKey("id=10086")
	if got != "mysql:erp:erp.orders:orders__id=10086.md" {
		t.Fatalf("scoped key = %q", got)
	}
	if !strings.HasSuffix(got, ":orders__id=10086.md") {
		t.Fatalf("the key's last segment must carry the table, got %q", got)
	}
	if key == got {
		t.Fatal("a scoped key must not collide with the unscoped one")
	}
	if _, err := parseDBSpec("postgresql", oneTableSpec("host", "h", "database", "d", "table", "kb_articles",
		"primary_key", "id", "content_columns", "*", "table_scope", "public.kb_links")); err == nil {
		t.Fatal("table_scope must name the table it is attached to")
	}
	if _, err := parseDBSpec("postgresql", oneTableSpec("host", "h", "database", "d", "table", "kb_articles",
		"primary_key", "id", "content_columns", "*", "table_scope", "public.a.b.kb_articles")); err == nil {
		t.Fatal("table_scope must not be deeper than schema.table")
	}
	if parsed, err := parseDBSpec("postgresql", oneTableSpec("host", "h", "database", "d", "table", "kb_articles",
		"primary_key", "id", "content_columns", "*", "table_scope", "public.kb_articles")); err != nil || parsed.TableScope != "public.kb_articles" {
		t.Fatalf("a well-formed scope must parse: %v %q", err, parsed.TableScope)
	}

	row := ds.bindRow(ds.selectedColumns(), []dbValue{
		{kind: "int", text: "1"}, {kind: "text", text: "title"}, {kind: "text", text: "body"},
	})
	base := ds.revision(row)
	if base == "" || !strings.HasPrefix(base, "db:") {
		t.Fatalf("revision = %q", base)
	}
	changed := ds.bindRow(ds.selectedColumns(), []dbValue{
		{kind: "int", text: "1"}, {kind: "text", text: "Title"}, {kind: "text", text: "body"},
	})
	if ds.revision(changed) == base {
		t.Fatal("a changed value kept the revision: the diff would skip the row")
	}
	// A row's revision must not depend on the order the columns were rendered in.
	same := ds.bindRow(ds.selectedColumns(), []dbValue{
		{kind: "int", text: "1"}, {kind: "text", text: "title"}, {kind: "text", text: "body"},
	})
	if ds.revision(same) != base {
		t.Fatal("revision is not deterministic")
	}
}

func TestDBRenderThenDownload(t *testing.T) {
	ds := dbSpecFor(t, "postgresql", map[string]any{
		"timestamp_column": "updated_at",
		"metadata_columns": "status",
	})
	cols := ds.selectedColumns()
	vals := []dbValue{
		{kind: "int", text: "7"},
		{kind: "time", text: "2026-12-08T09:30:00Z"},
		{kind: "text", text: "标题"},
		{kind: "text", text: "第一行\n第二行"},
		{kind: "text", text: "open"},
	}
	row := ds.bindRow(cols, vals)
	out := string(ds.render(row))
	for _, want := range []string{
		"# id=7",
		"- source: postgresql:erp.orders",
		"- updated_at: 2026-12-08T09:30:00Z",
		"- status: open",
		"## title",
		"## body",
		"第二行",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("render missing %q:\n%s", want, out)
		}
	}
	if ds.render(row) != nil && string(ds.render(row)) != out {
		t.Fatal("render is not deterministic")
	}

	// Download is served from the page the scan rendered; a cold key is an error,
	// never a guessed primary key.
	p := &databaseProvider{dialect: "postgresql"}
	p.cache.max = 1024
	key := ds.entryKey(row.pkDisplay())
	p.cache.remember(key, []byte(out))
	if got, err := p.Download(context.Background(), nil, nil, key); err != nil || string(got) != out {
		t.Fatalf("cached download = %q, %v", got, err)
	}
	if _, err := p.Download(context.Background(), nil, nil, ds.entryKey("id=8")); err == nil {
		t.Fatal("a key outside the scan must be refused")
	}
}

func TestDBNormalizeValueKinds(t *testing.T) {
	ts := time.Date(2026, 12, 8, 1, 2, 3, 456000000, time.UTC)
	cases := []struct {
		raw      any
		dataType string
		kind     string
		text     string
	}{
		{nil, "text", "null", "null"},
		{int64(42), "bigint", "int", "42"},
		{3.5, "double", "float", "3.5"},
		{true, "boolean", "bool", "true"},
		{ts, "timestamptz", "time", "2026-12-08T01:02:03.456Z"},
		{[]byte("hello"), "text", "text", "hello"},
		{[]byte(`{"b":2,"a":1}`), "jsonb", "json", "{\n  \"a\": 1,\n  \"b\": 2\n}"},
		{[]byte{0x00, 0x01}, "bytea", "binary", "<binary 2 bytes>"},
		{[]byte{0xff, 0xfe}, "text", "binary", "<non-utf8 2 bytes>"},
	}
	for _, c := range cases {
		got := normalizeDBValue(c.raw, c.dataType)
		if got.kind != c.kind || got.text != c.text {
			t.Fatalf("normalize(%#v, %s) = {%s %q}, want {%s %q}", c.raw, c.dataType, got.kind, got.text, c.kind, c.text)
		}
	}
	// Prepared-statement arguments must go back as the same type they came from,
	// or a keyset comparison against an indexed column stops using the index.
	if v := (dbValue{kind: "time", text: "2026-12-08T01:02:03Z"}).arg(); v.(time.Time).IsZero() {
		t.Fatal("time value did not round-trip")
	}
	if v := (dbValue{kind: "int", text: "9"}).arg(); v.(int64) != 9 {
		t.Fatalf("int arg = %#v", v)
	}
}

func TestDBTokenRoundTrip(t *testing.T) {
	in := []dbValue{{kind: "int", text: "1"}, {kind: "time", text: "2026-12-08T01:02:03Z"}, {kind: "text", text: "a,b"}}
	token := encodeDBToken(in)
	if token == "" {
		t.Fatal("empty token for a non-empty key")
	}
	out, err := decodeDBToken(token)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out) != len(in) {
		t.Fatalf("round trip kept %d of %d values", len(out), len(in))
	}
	for i := range in {
		if out[i] != in[i] {
			t.Fatalf("value %d round-tripped to %+v, want %+v", i, out[i], in[i])
		}
	}
	if _, err := decodeDBToken("{not json"); err == nil {
		t.Fatal("a corrupt token must fail the page, not restart the scan")
	}
	if vals, err := decodeDBToken(""); err != nil || vals != nil {
		t.Fatalf("empty token = %v, %v", vals, err)
	}
}

func TestDBDSN(t *testing.T) {
	pg := dbSpecFor(t, "postgresql", nil)
	dsn, err := pg.dsn(map[string]string{"username": "rgx", "password": "p@ss word"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"postgres://rgx:", "db.example:5432/erp", "sslmode=prefer", "default_transaction_read_only%3Don"} {
		if !strings.Contains(dsn, want) {
			t.Fatalf("pg dsn %q missing %q", dsn, want)
		}
	}
	if strings.Contains(dsn, "p@ss word") {
		t.Fatal("password must be percent-encoded in the DSN")
	}
	my := dbSpecFor(t, "mysql", nil)
	dsn, err = my.dsn(map[string]string{"username": "rgx", "password": "p@ss"})
	if err != nil {
		t.Fatal(err)
	}
	// Loc defaults to UTC in the driver, so it is not written out; parseTime must
	// be on or every datetime column arrives as an opaque []byte.
	for _, want := range []string{"rgx:", "@tcp(db.example:3306)/erp", "parseTime=true", "readTimeout=1m0s"} {
		if !strings.Contains(dsn, want) {
			t.Fatalf("mysql dsn %q missing %q", dsn, want)
		}
	}
	if _, err := pg.dsn(map[string]string{}); err == nil {
		t.Fatal("a missing database username must be refused before dialing")
	}
}

func TestDBProviderTypes(t *testing.T) {
	r := NewRegistry()
	for _, ty := range []string{"mysql", "postgresql"} {
		p := r.New(ty)
		if p.Type() != ty {
			t.Fatalf("type = %q, want %q", p.Type(), ty)
		}
		// Close is part of the contract: a run must not leak a pool.
		if _, ok := p.(Closer); !ok {
			t.Fatalf("%s does not implement Closer", ty)
		}
		if err := p.(Closer).Close(); err != nil {
			t.Fatalf("%s close on an unused provider: %v", ty, err)
		}
	}
	// A closed provider must refuse work instead of nil-dereferencing.
	p := r.New("postgresql").(*PostgresProvider)
	_ = p.Close()
	if _, _, err := p.List(context.Background(), map[string]any{"host": "h", "database": "d", "table": "t", "primary_key": "id", "content_columns": "b"}, nil, ""); err == nil {
		t.Fatal("a closed provider accepted a scan")
	}
}

func TestDBWildcardResolvesFromLiveSchemaOrder(t *testing.T) {
	ds, err := parseDBSpec("postgresql", map[string]any{
		"host":               "db.example",
		"database":           "erp",
		"table":              "orders",
		"primary_key":        "id",
		"content_columns":    "*",
		"timestamp_column":   "updated_at",
		"metadata_columns":   "status",
		"exclude_columns":    "secret_note,internal_memo",
		"soft_delete_column": "is_deleted",
	})
	if err != nil {
		t.Fatalf("spec rejected: %v", err)
	}
	if !ds.ContentAll || len(ds.Content) != 0 {
		t.Fatalf("wildcard spec: all=%v content=%v", ds.ContentAll, ds.Content)
	}
	// information_schema order is the truth; the resolution must keep it so two
	// scans of an unchanged table render the same document.
	order := []string{"id", "title", "secret_note", "updated_at", "status", "is_deleted", "body", "internal_memo"}
	resolved, err := ds.resolve(order)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := strings.Join(resolved.Content, ","); got != "title,body" {
		t.Fatalf("resolved content = %q, want title,body", got)
	}
	if resolved.ContentAll {
		t.Fatal("a resolved spec must not stay in wildcard mode")
	}
	// Resolving twice must be a no-op, because Test and List both resolve.
	again, err := resolved.resolve(order)
	if err != nil || strings.Join(again.Content, ",") != "title,body" {
		t.Fatalf("second resolve = %v, %v", again.Content, err)
	}
}

func TestDBWildcardRejections(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]any
		wants string
	}{
		{"star mixed with names", map[string]any{"content_columns": "*,title"}, "only entry"},
		{"exclude without star", map[string]any{"exclude_columns": "memo"}, "only applies"},
		{"soft values without column", map[string]any{"soft_delete_values": "1"}, "soft_delete_column"},
		{"soft column collides with content", map[string]any{"content_columns": "body", "soft_delete_column": "body"}, "twice"},
		{"exclude collides with metadata", map[string]any{"content_columns": "*", "exclude_columns": "status", "metadata_columns": "status"}, "twice"},
	}
	for _, c := range cases {
		spec := map[string]any{"host": "db.example", "database": "erp", "table": "orders", "primary_key": "id"}
		for k, v := range c.extra {
			spec[k] = v
		}
		if _, err := parseDBSpec("postgresql", spec); err == nil {
			t.Fatalf("%s: expected a rejection", c.name)
		} else if !strings.Contains(err.Error(), c.wants) {
			t.Fatalf("%s: error %q does not mention %q", c.name, err, c.wants)
		}
	}
}

func TestDBWildcardThatResolvesToNothingIsRefused(t *testing.T) {
	ds := dbSpecFor(t, "postgresql", map[string]any{"content_columns": "*", "primary_key": "id"})
	if _, err := ds.resolve(nil); err == nil {
		t.Fatal("an empty schema must not resolve to an empty document")
	}
	ds, err := parseDBSpec("postgresql", map[string]any{
		"host": "db.example", "database": "erp", "table": "orders", "primary_key": "id",
		"content_columns": "*", "exclude_columns": "title,body",
	})
	if err != nil {
		t.Fatalf("spec rejected: %v", err)
	}
	if _, err := ds.resolve([]string{"id", "title", "body"}); err == nil {
		t.Fatal("a wildcard whose every column is excluded must be refused, not rendered empty")
	}
}

func TestDBSoftDeleteColumn(t *testing.T) {
	ds := dbSpecFor(t, "postgresql", map[string]any{"soft_delete_column": "is_deleted"})
	if len(ds.SoftValues) != len(dbDefaultSoftDeleteValues) {
		t.Fatalf("default soft delete values = %v", ds.SoftValues)
	}
	if got := strings.Join(ds.selectedColumns(), ","); !strings.Contains(got, "is_deleted") {
		t.Fatalf("selected columns %q do not read the soft-delete column", got)
	}
	cols := []string{"id", "title", "is_deleted"}
	cases := []struct {
		value   string
		deleted bool
	}{
		{"true", true}, {"1", true}, {"Y", true}, {" t ", true},
		{"false", false}, {"0", false}, {"", false},
	}
	for _, c := range cases {
		row := ds.bindRow(cols, []dbValue{{kind: "text", text: "42"}, {kind: "text", text: "t"}, {kind: "text", text: c.value}})
		if got := ds.softDeleted(row); got != c.deleted {
			t.Fatalf("softDeleted(%q) = %v, want %v", c.value, got, c.deleted)
		}
	}
	// A spec without the column never withholds a row.
	plain := dbSpecFor(t, "postgresql", nil)
	if plain.softDeleted(plain.bindRow([]string{"id"}, []dbValue{{kind: "text", text: "42"}})) {
		t.Fatal("a spec without soft_delete_column withheld a row")
	}
	// The custom value set replaces the default rather than extending it: a table
	// that stores `DELETED` must not also treat `1` as deleted.
	custom := dbSpecFor(t, "postgresql", map[string]any{"soft_delete_column": "state", "soft_delete_values": "DELETED"})
	row := custom.bindRow([]string{"id", "state"}, []dbValue{{kind: "text", text: "42"}, {kind: "text", text: "deleted"}})
	if !custom.softDeleted(row) {
		t.Fatal("custom soft_delete_values did not match case-insensitively")
	}
	row = custom.bindRow([]string{"id", "state"}, []dbValue{{kind: "text", text: "42"}, {kind: "text", text: "1"}})
	if custom.softDeleted(row) {
		t.Fatal("custom soft_delete_values must replace the defaults, not extend them")
	}
}

// TestDBConnSpecWorksWithoutATable pins the split that makes discovery possible:
// a wizard that cannot see the tables first can only be answered by a human
// copying names out of psql (doc/409 T06). Discovery therefore parses the
// connection half alone, while a scan still refuses a spec with no table.
func TestDBConnSpecWorksWithoutATable(t *testing.T) {
	spec := map[string]any{"host": "db.example.internal", "database": "kb"}
	if _, err := parseDBConn("postgresql", spec); err != nil {
		t.Fatalf("discovery spec (no table) must parse: %v", err)
	}
	if _, err := parseDBSpec("postgresql", spec); err == nil || !strings.Contains(err.Error(), "table is required") {
		t.Fatalf("a scan spec with no table must be refused by name, got %v", err)
	}
	// The rules that only exist to keep a scan honest must not leak into
	// discovery: page_size is a scan knob, and requiring it would make the
	// wizard fill in a field the human has not been asked about yet.
	if _, err := parseDBConn("mysql", map[string]any{"host": "db.example.internal", "database": "kb", "page_size": 0}); err != nil {
		t.Fatalf("discovery must not validate scan-only fields: %v", err)
	}
	if _, err := parseDBConn("mysql", map[string]any{"database": "kb"}); err == nil || !strings.Contains(err.Error(), "host is required") {
		t.Fatalf("missing host must be refused by name, got %v", err)
	}
}

// TestDBSchemaFingerprintIsOrderIndependentAndUnambiguous pins the two properties
// the drift check relies on: a column reorder is not drift (PostgreSQL can return
// information_schema in any order), and two different shapes cannot hash alike
// because a column name happens to spell another column's type.
func TestDBSchemaFingerprintIsOrderIndependentAndUnambiguous(t *testing.T) {
	base := map[string]string{"id": "bigint", "note": "text"}
	reordered := map[string]string{"note": "text", "id": "bigint"}
	if a, b := schemaFingerprintOfColumns(base), schemaFingerprintOfColumns(reordered); a != b {
		t.Fatalf("column order changed the fingerprint: %s vs %s", a, b)
	}
	if a, b := schemaFingerprintOfColumns(base), schemaFingerprintOfColumns(map[string]string{"id": "bigint"}); a == b {
		t.Fatal("a dropped column did not change the fingerprint")
	}
	if a, b := schemaFingerprintOfColumns(map[string]string{"id": "bigint"}), schemaFingerprintOfColumns(map[string]string{"id": "bigintx"}); a == b {
		t.Fatal("a widened type did not change the fingerprint")
	}
	// The ambiguity this refuses: `ab`+`c` vs `a`+`bc` in a naive concatenation.
	left := schemaFingerprintOfColumns(map[string]string{"ab": "c"})
	right := schemaFingerprintOfColumns(map[string]string{"a": "bc"})
	if left == right {
		t.Fatal("length-prefixed encoding still collided on ab=c vs a=bc")
	}
	if !strings.HasPrefix(schemaFingerprintOfColumns(base), "schema/v1:") {
		t.Fatal("fingerprint is not version-prefixed; a future encoding change would be invisible")
	}
}
