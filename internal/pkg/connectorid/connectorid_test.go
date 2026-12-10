package connectorid

// The identity in this package is the thing that decides "is this the connector I
// already have?" — `rgx_connector` has a unique index on
// (tenant_id, source_ownership_key), so a spelling that should have collapsed and
// did not creates a second connector over the same source, and the two then fight
// over the same documents. Conversely, a spelling that collapsed when it should not
// have merges two different sources into one binding, and one of them silently stops
// being scanned.
//
// Both classes are invisible at runtime — nothing errors, the graph is just wrong —
// which is why every structured provider gets explicit cases here instead of the
// `default: json.Marshal(spec)` fallback. The fallback is the bug this file exists to
// catch: it would make `page_size` part of the identity, so a wizard edit from 100 to
// 200 rows would look like a brand-new source.

import (
	"strings"
	"testing"
)

func spec(pairs ...string) map[string]any {
	out := make(map[string]any, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = pairs[i+1]
	}
	return out
}

func TestOwnershipKeyShapeAndStability(t *testing.T) {
	key := OwnershipKey("tenant-1", "local_folder", "dataset-1", spec("root", "/srv/docs"))
	if !strings.HasPrefix(key, "src:v1:") {
		t.Fatalf("ownership key must carry its version prefix, got %q", key)
	}
	// The length is a contract with `rgx_connector.source_ownership_key` (varchar(128))
	// and with `rgx_change_event.binding_id`, which stores this same string.
	if len(key) != len("src:v1:")+64 {
		t.Fatalf("ownership key = %q (%d bytes), want 7+64", key, len(key))
	}
	again := OwnershipKey("tenant-1", "local_folder", "dataset-1", spec("root", "/srv/docs"))
	if again != key {
		t.Fatalf("the same source produced two identities: %q vs %q", key, again)
	}
	// Every component of the join is load-bearing.
	for name, other := range map[string]string{
		"tenant":   OwnershipKey("tenant-2", "local_folder", "dataset-1", spec("root", "/srv/docs")),
		"provider": OwnershipKey("tenant-1", "s3", "dataset-1", spec("root", "/srv/docs")),
		"dataset":  OwnershipKey("tenant-1", "local_folder", "dataset-2", spec("root", "/srv/docs")),
		"target":   OwnershipKey("tenant-1", "local_folder", "dataset-1", spec("root", "/srv/other")),
	} {
		if other == key {
			t.Fatalf("changing the %s must change the identity", name)
		}
	}
}

func TestCanonicalTargetLocalFolderNormalizesSpelling(t *testing.T) {
	base := CanonicalTarget("local_folder", spec("root", "/srv/docs"))
	for _, spelling := range []string{"/srv/docs/", "/srv/docs/.", "/srv/./docs", "/srv/docs/arch/.."} {
		if got := CanonicalTarget("local_folder", spec("root", spelling)); got != base {
			t.Fatalf("root %q canonicalized to %q, want %q", spelling, got, base)
		}
	}
	if got := CanonicalTarget("local_folder", spec("root", "/srv/docs2")); got == base {
		t.Fatal("two different roots must not share a target")
	}
}

func TestCanonicalTargetS3IgnoresEndpointSpelling(t *testing.T) {
	base := CanonicalTarget("s3", spec(
		"endpoint", "https://MinIO.Example.com:9000", "region", "cn-north-1",
		"bucket", "kb", "prefix", "/docs/2026/",
	))
	// Credentials/rotation and endpoint case/trailing slash are spelling, not identity.
	again := CanonicalTarget("s3", spec(
		"endpoint", "https://minio.example.com:9000/", "region", "cn-north-1",
		"bucket", "kb", "prefix", "docs/2026",
	))
	if again != base {
		t.Fatalf("equivalent S3 targets diverged: %q vs %q", base, again)
	}
	for name, changed := range map[string]string{
		"bucket": CanonicalTarget("s3", spec("endpoint", "https://minio.example.com:9000", "region", "cn-north-1", "bucket", "kb2", "prefix", "/docs/2026/")),
		"prefix": CanonicalTarget("s3", spec("endpoint", "https://minio.example.com:9000", "region", "cn-north-1", "bucket", "kb", "prefix", "/docs")),
		"region": CanonicalTarget("s3", spec("endpoint", "https://minio.example.com:9000", "region", "cn-north-2", "bucket", "kb", "prefix", "/docs/2026/")),
	} {
		if changed == base {
			t.Fatalf("changing the %s must change the identity", name)
		}
	}
}

func TestCanonicalTargetWebDAVDropsCredentialsAndQuery(t *testing.T) {
	base := CanonicalTarget("webdav", spec("base_url", "https://dav.example.com/remote.php/webdav/", "path", "/kb/2026"))
	again := CanonicalTarget("webdav", spec(
		"base_url", "https://user:secret@DAV.example.com/remote.php/webdav?token=abc#frag",
		"path", "kb/2026/",
	))
	if again != base {
		t.Fatalf("equivalent WebDAV targets diverged:\n %q\n %q", base, again)
	}
	if strings.Contains(base, "secret") || strings.Contains(base, "token=") {
		t.Fatalf("a target must not carry credentials or query state: %q", base)
	}
	// The collection path is case-sensitive: WebDAV servers may host both.
	if got := CanonicalTarget("webdav", spec("base_url", "https://dav.example.com/remote.php/webdav/", "path", "/KB/2026")); got == base {
		t.Fatal("a case-different collection is a different source")
	}
}

func TestCanonicalTargetDatabaseIsOneTable(t *testing.T) {
	pg := spec("host", "pg.corp.internal", "port", "5433", "database", "rgx_src",
		"table", "kb_articles", "primary_key", "id", "content_columns", "title,body",
		"page_size", "100", "sslmode", "prefer")
	base := CanonicalTarget("postgresql", pg)
	if !strings.Contains(base, "table=kb_articles") || !strings.Contains(base, "schema=public") {
		t.Fatalf("target must name the table and its schema, got %q", base)
	}

	// Runtime knobs and rendering columns are not identity: editing the page size or
	// adding a content column must not orphan the documents already uploaded.
	for name, mutate := range map[string]func(map[string]any){
		"page_size":        func(s map[string]any) { s["page_size"] = "500" },
		"sslmode":          func(s map[string]any) { s["sslmode"] = "require" },
		"content_columns":  func(s map[string]any) { s["content_columns"] = "title,body,notes" },
		"metadata_columns": func(s map[string]any) { s["metadata_columns"] = "category" },
		"timestamp_column": func(s map[string]any) { s["timestamp_column"] = "updated_at" },
		"primary_key":      func(s map[string]any) { s["primary_key"] = "id,section" },
	} {
		changed := map[string]any{}
		for k, v := range pg {
			changed[k] = v
		}
		mutate(changed)
		if got := CanonicalTarget("postgresql", changed); got != base {
			t.Fatalf("%s is not identity, but it changed the target:\n %q\n %q", name, base, got)
		}
	}

	// DNS is case-insensitive, identifiers are not (two casings are two tables in
	// PostgreSQL, and quoted identifiers in MySQL agree).
	if a, b := CanonicalTarget("postgresql", withField(pg, "host", "PG.Internal")),
		CanonicalTarget("postgresql", withField(pg, "host", "pg.internal")); a != b {
		t.Fatalf("host case must normalize: %q vs %q", a, b)
	}
	if a, b := CanonicalTarget("postgresql", withField(pg, "host", "pg.internal")),
		CanonicalTarget("postgresql", withField(pg, "host", "pg.other")); a == b {
		t.Fatal("a different host is a different source")
	}
	if got := CanonicalTarget("postgresql", withField(pg, "table", "KB_Articles")); got == base {
		t.Fatal("a case-different table is a different source on PostgreSQL")
	}
	if got := CanonicalTarget("postgresql", withField(pg, "database", "rgx_other")); got == base {
		t.Fatal("another database is a different source")
	}

	// Defaults are identity too: an omitted port/schema means the same source as the
	// explicit default, and the default schema differs per dialect.
	implicit := spec("host", "pg.corp.internal", "port", "5432", "database", "rgx_src", "table", "kb_articles")
	if got := CanonicalTarget("postgresql", spec("host", "pg.corp.internal", "database", "rgx_src", "table", "kb_articles")); got != CanonicalTarget("postgresql", implicit) {
		t.Fatalf("an omitted port must mean 5432, got %q", got)
	}
	myImplicit := CanonicalTarget("mysql", spec("host", "h", "database", "erp", "table", "t"))
	if !strings.Contains(myImplicit, "port=3306") {
		t.Fatalf("mysql default port is 3306, got %q", myImplicit)
	}
	if !strings.Contains(myImplicit, "schema=erp") {
		t.Fatalf("mysql has no schema layer: the schema defaults to the database, got %q", myImplicit)
	}
	if !strings.Contains(CanonicalTarget("postgresql", spec("host", "h", "database", "d", "table", "t")), "schema=public") {
		t.Fatal("postgres defaults to the public schema")
	}
	// The two dialects never collide even for a byte-identical table.
	if CanonicalTarget("mysql", spec("host", "h", "database", "d", "table", "t")) ==
		CanonicalTarget("postgresql", spec("host", "h", "database", "d", "table", "t")) {
		t.Fatal("mysql and postgresql targets must be distinguishable")
	}
}

func withField(in map[string]any, key, value string) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	out[key] = value
	return out
}

func TestCanonicalTargetRESTIsURLPlusIdentityFields(t *testing.T) {
	base := CanonicalTarget("rest_json", spec(
		"base_url", "https://api.example.com/v1/articles", "items_path", "data.items", "id_field", "id",
		"content_fields", "title,body", "page_size", "2", "max_pages", "50",
	))
	// Spelling of the endpoint and runtime knobs are not identity.
	again := CanonicalTarget("rest_json", spec(
		"base_url", "https://API.example.com/v1/articles/?utm=x#frag", "items_path", "data.items",
		"id_field", "id", "content_fields", "title", "page_size", "100", "max_pages", "10",
	))
	if again != base {
		t.Fatalf("equivalent REST collections diverged:\n %q\n %q", base, again)
	}
	// The two fields that decide *which objects exist* are identity.
	if got := CanonicalTarget("rest_json", spec("base_url", "https://api.example.com/v1/articles", "items_path", "data.items", "id_field", "key")); got == base {
		t.Fatal("another id field means another set of objects")
	}
	if got := CanonicalTarget("rest_json", spec("base_url", "https://api.example.com/v1/articles", "items_path", "data.records", "id_field", "id")); got == base {
		t.Fatal("another items path means another collection")
	}
	if got := CanonicalTarget("rest_json", spec("base_url", "https://api.example.com/v1/faq", "items_path", "data.items", "id_field", "id")); got == base {
		t.Fatal("another endpoint is another source")
	}
	// A URL that does not parse falls back to the trimmed literal rather than panicking
	// or collapsing to the empty string (which would merge every broken connector).
	if got := CanonicalTarget("rest_json", spec("base_url", "not a url/")); got != "base_url=not a url" {
		t.Fatalf("an unparseable base_url must fall back to its literal, got %q", got)
	}
}

func TestCanonicalTargetUnknownProviderFallsBack(t *testing.T) {
	// The fallback is documented behaviour for providers without a normalizer, and it
	// is why every structured provider above needs its own case: here the whole spec is
	// the identity, runtime knobs included.
	a := CanonicalTarget("custom_api", spec("url", "https://x", "page_size", "10"))
	b := CanonicalTarget("custom_api", spec("url", "https://x", "page_size", "20"))
	if a == b {
		t.Fatal("the fallback must serialize the whole spec")
	}
	if a != `{"page_size":"10","url":"https://x"}` {
		t.Fatalf("fallback = %q", a)
	}
}

// The multi-table identity has three jobs at once: keep a one-table v2 spec
// indistinguishable from the `table=` spelling it replaces, make the set order
// free, and stay small enough for the binding rows. Each of them is invisible
// until it is wrong — a target that drifts mints a second connector over the same
// source, and a target that collapses makes two sources share one cursor.
func TestMultiTableTargetKeepsOneTableIdenticalAndHashesSets(t *testing.T) {
	conn := spec("host", "pg.corp.internal", "database", "rgx_src", "schema", "public")
	one := withField(conn, "table", "kb_articles")
	two := withAnyField(conn, "tables", []any{
		map[string]any{"table": "kb_articles"},
		map[string]any{"table": "kb_links"},
	})
	reversed := withAnyField(conn, "tables", []any{
		map[string]any{"table": "kb_links"},
		map[string]any{"table": "kb_articles"},
	})

	if got := CanonicalTarget("postgresql", one); !strings.Contains(got, "|table=kb_articles") {
		t.Fatalf("a one-table spec must keep the single-table tail, got %q", got)
	}
	// The same table, spelled as a one-entry list: same source, so the target must
	// not change, or re-saving the spec would create a second binding.
	if a, b := CanonicalTarget("postgresql", one),
		CanonicalTarget("postgresql", withAnyField(conn, "tables", []any{map[string]any{"table": "kb_articles"}})); a != b {
		t.Fatalf("one table must have one identity:\n  table= %q\n  tables= %q", a, b)
	}
	if a, b := CanonicalTarget("postgresql", two), CanonicalTarget("postgresql", reversed); a != b {
		t.Fatalf("the set order must not be part of the identity:\n  %q\n  %q", a, b)
	}
	if got := CanonicalTarget("postgresql", two); !strings.Contains(got, "|tables=2:") {
		t.Fatalf("a multi-table target must name its cardinality, got %q", got)
	}
	if a, b := CanonicalTarget("postgresql", two), CanonicalTarget("postgresql", one); a == b {
		t.Fatal("two tables and one table of the same database are different sources")
	}
	// A third table is a different set; so is the same set on another database.
	three := withAnyField(conn, "tables", []any{
		map[string]any{"table": "kb_articles"},
		map[string]any{"table": "kb_links"},
		map[string]any{"table": "kb_tags"},
	})
	if a, b := CanonicalTarget("postgresql", two), CanonicalTarget("postgresql", three); a == b {
		t.Fatal("adding a table must change the set identity")
	}
	if a, b := CanonicalTarget("postgresql", two),
		CanonicalTarget("postgresql", withField(two, "database", "rgx_other")); a == b {
		t.Fatal("the same tables in another database are another source")
	}
	// Page size is a read knob, not part of what is read.
	if a, b := CanonicalTarget("postgresql", two),
		CanonicalTarget("postgresql", withAnyField(two, "page_size", float64(500))); a != b {
		t.Fatal("page_size must not change identity")
	}
	// The scope is the connection half, so two connectors reading disjoint tables
	// share it — that is what the overlap guard compares.
	if a, b := DatabaseScope("postgresql", one), DatabaseScope("postgresql", two); a != b {
		t.Fatalf("scope must not depend on the table set:\n  %q\n  %q", a, b)
	}
	if a, b := DatabaseScope("postgresql", two), DatabaseScope("postgresql", withField(two, "schema", "archive")); a == b {
		t.Fatal("scope must include the schema")
	}
	if a, b := DatabaseScope("mysql", two), DatabaseScope("postgresql", two); a == b {
		t.Fatal("mysql has no separate schema layer and must not share a scope with postgresql")
	}
	if got := TableNames(two); len(got) != 2 || got[0] != "kb_articles" || got[1] != "kb_links" {
		t.Fatalf("TableNames must be sorted and deduped, got %v", got)
	}
	if got := TableNames(withAnyField(conn, "tables", []any{
		map[string]any{"table": "b"}, map[string]any{"table": "a"}, map[string]any{"table": "b"},
		map[string]any{"table": ""},
	})); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("TableNames must drop empties and repeats, got %v", got)
	}
	if got := TableNames(one); len(got) != 0 {
		t.Fatalf("a v1 spec declares no table set, got %v", got)
	}
}

// withAnyField is withField for the values that are not strings (a table set, a
// number), kept separate so the string helper stays a string helper.
func withAnyField(in map[string]any, key string, value any) map[string]any {
	out := make(map[string]any, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	out[key] = value
	return out
}
