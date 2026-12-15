// Package connector implements the data-source provider runtime for dataset
// ingestion (doc/225 §8). Providers scan a page at a time and advance a
// process-local pagination token; content revisions are owned by the durable
// Connector.CursorJSON map and diffed by BuildPlan. The package is pure Go and
// has no engine coupling: engine connectors enter through the adapter layer
// (doc/225 §8.1) rather than bespoke scanning code.
package connector

import (
	"context"
	"sort"
	"time"
)

// Entry is a single scanned object in provider-relative form (doc/225 §8).
type Entry struct {
	Key      string    `json:"key"`      // provider-relative path
	Size     int64     `json:"size"`     // bytes
	MTime    time.Time `json:"mtime"`    // last modified time (UTC)
	Revision string    `json:"revision"` // content fingerprint (ETag / mtime+size)
	Kind     string    `json:"kind"`     // "file"
}

// Provider is the deterministic-source scanning contract. List returns at most
// one page (bounded by the caller's budget, model.ConnectorMaxBatch) and an
// opaque next-token; an empty token means the scan is exhausted. Implementations
// must check ctx.Err() every batch so the 30-minute hard deadline and the
// per-batch context check (doc/225 §8 F5/F8) cancel promptly.
type Provider interface {
	// Type returns the stable provider key registered in the registry.
	Type() string
	// ValidateSpec validates the connector spec (non-credential).
	ValidateSpec(spec map[string]any) error
	// Test performs a connectivity probe without a full scan.
	Test(ctx context.Context, spec map[string]any, cred map[string]string) error
	// List scans the next page after token ("", starts at the beginning).
	List(ctx context.Context, spec map[string]any, cred map[string]string, token string) ([]Entry, string, error)
	// Download fetches full content for a scanned key. This is the v0
	// materialization step feeding UploadDocumentWithSourceKey; the streaming
	// FetchStream(ctx, spec, cred, cursor, emit) contract (doc/225 §8) is the
	// declared evolution for large-object sources.
	Download(ctx context.Context, spec map[string]any, cred map[string]string, key string) ([]byte, error)
}

// Closer is implemented by providers that hold a resource for the length of a
// run (a database pool, for instance). The runtime closes the instance it
// created, so a pool never outlives the scan that needed it.
type Closer interface {
	Close() error
}

// CloseProvider releases a provider instance if it holds anything. It is safe on
// providers that do not implement Closer.
func CloseProvider(p Provider) {
	if c, ok := p.(Closer); ok {
		_ = c.Close()
	}
}

// ScanStats is a provider's own accounting for one run: what it read, how many
// round trips it spent, and how much of its time was spent waiting on purpose
// (a rate limit) rather than on the source. The runtime reads it once, after the
// last page, and writes it into the run's detail_json plus two counters; a
// provider that does not implement the reporter simply reports zeroes, which is
// the truth for a local-filesystem scan.
type ScanStats struct {
	Pages          int   `json:"pages"`
	Rows           int   `json:"rows"`
	Requests       int   `json:"requests"`
	QueryMillis    int64 `json:"query_ms"`
	ThrottleMillis int64 `json:"throttle_ms"`
	// SoftDeleted counts rows the source still lists but has marked deleted
	// (`soft_delete_column`). They are rows scanned, not documents published.
	SoftDeleted int `json:"soft_deleted"`
}

// ScanStatsReporter is implemented by providers that can account for their own
// scan. It is an optional interface so the four existing providers keep working
// untouched and a new provider cannot forget a required method.
type ScanStatsReporter interface {
	ScanStats() ScanStats
}

// ScanStatsOf returns the provider's accounting, or zeroes when it does not
// keep one.
func ScanStatsOf(p Provider) ScanStats {
	if r, ok := p.(ScanStatsReporter); ok {
		return r.ScanStats()
	}
	return ScanStats{}
}

// ColumnInfo is one column of a discovered table. `Type` is the source's own
// data_type string (`bigint`, `jsonb`, `tinyint`), not a normalized type: the
// wizard's job is to let a human pick columns against what the database says,
// and a normalized type would be a second vocabulary to reconcile.
type ColumnInfo struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// TableInfo is one table or view offered by a structured source, with the
// columns in the source's own ordinal order (the order a wildcard content spec
// resolves to, so what the wizard shows is what a scan will read).
//
// The three constraint fields exist so a suggestion can be *derived* rather than
// guessed (doc/410 §6.1): a table's identity is a fact the catalog already
// knows, and a wizard that asks a human to name a primary key it could have
// read is asking them to retype the schema. They are all `omitempty`, so the
// existing consumers of this type see exactly the bytes they saw before.
type TableInfo struct {
	Name    string       `json:"name"`
	Kind    string       `json:"kind"` // "table" | "view"
	Columns []ColumnInfo `json:"columns"`
	// PrimaryKey is the primary-key constraint's columns in constraint order
	// (`pg_constraint.conkey` / MySQL `seq_in_index`), not in ordinal order: a
	// composite key compared in the wrong order is a different key.
	PrimaryKey []string `json:"primary_key,omitempty"`
	// UniqueKeys holds the unique indexes whose columns are all NOT NULL, each in
	// index order. A nullable unique index is not listed: SQL allows any number of
	// NULLs in it, so it does not identify a row (doc/410 §6.2 R2).
	UniqueKeys [][]string `json:"unique_keys,omitempty"`
	// EstimatedRows is the source's own row estimate (`pg_class.reltuples` /
	// `information_schema.tables.table_rows`), not a count: it is 0 for a table
	// never analyzed, and it is used to warn about size before a scan, never to
	// decide whether a row exists.
	EstimatedRows int64 `json:"estimated_rows,omitempty"`
}

// TableLister is the discovery capability of a structured source. It exists so
// the binding wizard can offer a list instead of asking a human to copy table
// names out of psql — a hand-typed table name is the failure this replaces,
// and a typo in it is indistinguishable from "the source is empty".
//
// Discovery runs against the connection fields only: a binding cannot name its
// table before someone has seen the tables, so an implementation must work with
// a spec that has no table in it (doc/409 T06).
type TableLister interface {
	ListTables(ctx context.Context, spec map[string]any, cred map[string]string) ([]TableInfo, error)
}

// ConnSpecValidator is the optional half of spec validation that discovery needs:
// the connection, without the table. `ValidateSpec` answers "is this a spec I can
// scan with", which for a database includes `table` — and the wizard asks for
// suggestions *before* a table exists (doc/410 §8.2). A provider that does not
// implement this is validated through ValidateSpec, because a filesystem's spec
// has no such split.
type ConnSpecValidator interface {
	ValidateConnSpec(spec map[string]any) error
}

// ValidateConnSpecOf validates the connection-shaped part of a spec, preferring
// the provider's own split when it has one.
func ValidateConnSpecOf(p Provider, spec map[string]any) error {
	if v, ok := p.(ConnSpecValidator); ok {
		return v.ValidateConnSpec(spec)
	}
	return p.ValidateSpec(spec)
}

// ListTablesOf reports whether the provider can discover tables and, when it
// can, what it found. A provider that cannot is not an error at the registry
// level: `ok=false` is the honest answer for a filesystem.
func ListTablesOf(ctx context.Context, p Provider, spec map[string]any, cred map[string]string) ([]TableInfo, bool, error) {
	l, ok := p.(TableLister)
	if !ok {
		return nil, false, nil
	}
	tables, err := l.ListTables(ctx, spec, cred)
	return tables, true, err
}

// SchemaFingerprinter reports the identity of a table's shape: the sorted set of
// (column, type) pairs, hashed with length prefixes so `ab`+`c` and `a`+`bc`
// cannot collide. The point is to make an unnoticed schema change impossible: a
// column added to a `content_columns: "*"` table changes what every document
// says, and a run that keeps publishing through it produces a knowledge base
// nobody decided to produce (doc/409 T07).
type SchemaFingerprinter interface {
	SchemaFingerprint(ctx context.Context, spec map[string]any, cred map[string]string) (string, error)
}

// SchemaFingerprintOf returns the provider's schema fingerprint, or the empty
// string for a provider whose shape is not a schema (a filesystem has none).
func SchemaFingerprintOf(ctx context.Context, p Provider, spec map[string]any, cred map[string]string) (string, error) {
	f, ok := p.(SchemaFingerprinter)
	if !ok {
		return "", nil
	}
	return f.SchemaFingerprint(ctx, spec, cred)
}

// StreamProvider is the reserved streaming contract (doc/225 §8). Providers that
// can emit entries incrementally may implement it; the scheduler keeps using
// List page-by-page until the ingestion bridge supports streaming uploads.
type StreamProvider interface {
	FetchStream(ctx context.Context, spec map[string]any, cred map[string]string, cursor string, emit func([]Entry) error) error
}

// Registry maps provider type -> factory and exposes metadata for UIs.
type Registry struct {
	factories map[string]func() Provider
	meta      map[string]Meta
}

// MaxObjectBytes bounds a single connector object/materialized document. It
// mirrors the document upload ceiling (doc/225 §6.2: single document ≤25 MiB).
const MaxObjectBytes int64 = 25 << 20

// Connector tiers come from doc/227 §4.2.4. Tier A is the private-cloud
// native path that must close the whole business loop inside X; Tier B is a
// restricted upstream adapter (not enabled in this release); Tier C is an
// explicit non-goal (internet wiki/consumer SaaS) and must not appear in the
// provider registry.
const (
	TierNative      = "A"
	TierRestricted  = "B"
	TierUnsupported = "C"

	ClosureFull        = "full"
	ClosureRestricted  = "restricted"
	ClosureUnsupported = "unsupported"
)

// Meta carries UI-facing provider metadata (label, spec form schema) plus the
// coverage contract so the wizard cannot advertise a source whose business
// loop is not closed in X (doc/227 C2.1).
type Meta struct {
	Type          string      `json:"type"`
	Label         string      `json:"label"`
	Tier          string      `json:"tier"`
	Closure       string      `json:"closure"`
	TargetVersion string      `json:"target_version,omitempty"`
	SpecFields    []FieldSpec `json:"spec_fields"`
	// CredFields describes the credential form (sealed KV map). S3 needs two
	// values (access_key_id/access_secret) and WebDAV two (username/password),
	// so the wizard cannot be driven by a single field name.
	CredFields []FieldSpec `json:"cred_fields"`
	// Discovery says the wizard can ask the source what tables it has
	// (`GET /connectors/:id/tables`) instead of making a human type one.
	// It is a capability flag, not a promise: the endpoint re-checks the
	// provider at call time.
	Discovery bool `json:"discovery"`
}

// FieldSpec describes one spec form field.
// Field scopes. A field is either part of the connection the whole binding shares or
// part of one table's mapping (doc/410 §7.1 S10, §9.2).
const (
	// FieldScopeConnection is the default: the value is the same for every table of
	// the binding, so the wizard asks for it once on the connection step.
	FieldScopeConnection = "connection"
	// FieldScopeTable is a value the binding holds per table, so the wizard must not
	// ask for it on the connection step — one value for the whole database is exactly
	// the mistake multi-table mode exists to prevent.
	FieldScopeTable = "table"
)

type FieldSpec struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Placeholder string `json:"placeholder,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Default     any    `json:"default,omitempty"`
	// Scope says which half of a binding this field belongs to. Empty means
	// FieldScopeConnection: a field that is not table-scoped is connection-scoped, and
	// saying so on every `host`/`port` of every provider would be noise the reader
	// still has to check (doc/410 §9.2).
	//
	// It is presentation metadata only. Validation reads the spec, never this flag, so
	// a v1 spec validates byte-for-byte as it did before this field existed.
	Scope string `json:"scope,omitempty"`
}

// NewRegistry returns the built-in provider registry for the first-release set
// (doc/225 §8: LocalFolder / S3 compatible / WebDAV).
func NewRegistry() *Registry {
	r := &Registry{factories: map[string]func() Provider{}, meta: map[string]Meta{}}
	r.Register(func() Provider { return &LocalFolder{} }, Meta{
		Type:          "local_folder",
		Label:         "本地目录 (LocalFolder)",
		Tier:          TierNative,
		Closure:       ClosureFull,
		TargetVersion: "v0.4.0 GA",
		SpecFields: []FieldSpec{
			{Key: "root", Label: "根目录", Required: true, Placeholder: `\\host\share\ 或 /srv/data`},
		},
	})
	r.Register(func() Provider { return &S3Provider{} }, Meta{
		Type:          "s3",
		Label:         "S3 / MinIO (S3 兼容)",
		Tier:          TierNative,
		Closure:       ClosureFull,
		TargetVersion: "v0.4.0 GA",
		SpecFields: []FieldSpec{
			{Key: "endpoint", Label: "Endpoint", Required: true, Placeholder: "https://s3.example.com"},
			{Key: "region", Label: "Region", Default: "us-east-1"},
			{Key: "bucket", Label: "Bucket", Required: true},
			{Key: "prefix", Label: "Prefix (可选)"},
		},
		CredFields: []FieldSpec{
			{Key: "access_key_id", Label: "Access Key ID", Required: true},
			{Key: "access_secret", Label: "Access Secret", Required: true, Secret: true},
		},
	})
	r.Register(func() Provider { return newMySQLProvider() }, Meta{
		Type:          "mysql",
		Label:         "MySQL / MariaDB",
		Tier:          TierNative,
		Closure:       ClosureFull,
		TargetVersion: "v0.7.5 P2a",
		SpecFields: []FieldSpec{
			{Key: "host", Label: "Host", Required: true, Placeholder: "db.example.internal"},
			{Key: "port", Label: "Port", Default: 3306},
			{Key: "database", Label: "Database", Required: true},
			{Key: "table", Scope: FieldScopeTable, Label: "Table", Required: true},
			{Key: "primary_key", Scope: FieldScopeTable, Label: "Primary key (逗号分隔复合键)", Required: true, Placeholder: "id"},
			{Key: "content_columns", Scope: FieldScopeTable, Label: "内容列 (逗号分隔)", Required: true, Placeholder: "title,body"},
			{Key: "timestamp_column", Scope: FieldScopeTable, Label: "时间列 (可选)", Placeholder: "updated_at"},
			{Key: "metadata_columns", Scope: FieldScopeTable, Label: "元数据列 (逗号分隔)", Placeholder: "status,owner"},
			{Key: "soft_delete_column", Scope: FieldScopeTable, Label: "软删列 (可选)", Placeholder: "is_deleted"},
			{Key: "soft_delete_values", Scope: FieldScopeTable, Label: "软删取值 (逗号分隔，默认 1,true,t,yes,y)"},
			{Key: "exclude_columns", Scope: FieldScopeTable, Label: "排除列 (仅 content_columns=\"*\" 时有效)", Placeholder: "secret_note,internal_memo"},
			{Key: "page_size", Label: "每页行数", Default: 100},
			{Key: "sslmode", Label: "SSL mode", Default: "prefer"},
		},
		CredFields: []FieldSpec{
			{Key: "username", Label: "Username", Required: true},
			{Key: "password", Label: "Password", Secret: true},
		},
		Discovery: true,
	})
	r.Register(func() Provider { return newPostgresProvider() }, Meta{
		Type:          "postgresql",
		Label:         "PostgreSQL",
		Tier:          TierNative,
		Closure:       ClosureFull,
		TargetVersion: "v0.7.5 P2a",
		SpecFields: []FieldSpec{
			{Key: "host", Label: "Host", Required: true, Placeholder: "db.example.internal"},
			{Key: "port", Label: "Port", Default: 5432},
			{Key: "database", Label: "Database", Required: true},
			{Key: "schema", Label: "Schema", Default: "public"},
			{Key: "table", Scope: FieldScopeTable, Label: "Table", Required: true},
			{Key: "primary_key", Scope: FieldScopeTable, Label: "Primary key (逗号分隔复合键)", Required: true, Placeholder: "id"},
			{Key: "content_columns", Scope: FieldScopeTable, Label: "内容列 (逗号分隔)", Required: true, Placeholder: "title,body"},
			{Key: "timestamp_column", Scope: FieldScopeTable, Label: "时间列 (可选)", Placeholder: "updated_at"},
			{Key: "metadata_columns", Scope: FieldScopeTable, Label: "元数据列 (逗号分隔)", Placeholder: "status,owner"},
			{Key: "soft_delete_column", Scope: FieldScopeTable, Label: "软删列 (可选)", Placeholder: "is_deleted"},
			{Key: "soft_delete_values", Scope: FieldScopeTable, Label: "软删取值 (逗号分隔，默认 1,true,t,yes,y)"},
			{Key: "exclude_columns", Scope: FieldScopeTable, Label: "排除列 (仅 content_columns=\"*\" 时有效)", Placeholder: "secret_note,internal_memo"},
			{Key: "page_size", Label: "每页行数", Default: 100},
			{Key: "sslmode", Label: "SSL mode", Default: "prefer"},
		},
		CredFields: []FieldSpec{
			{Key: "username", Label: "Username", Required: true},
			{Key: "password", Label: "Password", Secret: true},
		},
		Discovery: true,
	})
	r.Register(func() Provider { return &RESTProvider{} }, Meta{
		Type:          "rest_json",
		Label:         "REST JSON 集合",
		Tier:          TierNative,
		Closure:       ClosureFull,
		TargetVersion: "v0.7.5 P2b",
		SpecFields: []FieldSpec{
			{Key: "base_url", Label: "集合 URL", Required: true, Placeholder: "https://api.example.com/v1/articles"},
			{Key: "items_path", Label: "数组路径 (可选)", Placeholder: "data.items"},
			{Key: "id_field", Label: "业务 ID 字段", Default: "id"},
			{Key: "updated_field", Label: "更新时间字段 (可选)", Placeholder: "updated_at"},
			{Key: "content_fields", Label: "内容字段 (逗号分隔，空=全部)"},
			{Key: "metadata_fields", Label: "元数据字段 (逗号分隔)"},
			{Key: "exclude_fields", Label: "排除字段 (仅 content_fields 为空时有效)", Placeholder: "internal_memo,secret"},
			{Key: "min_interval_ms", Label: "请求间隔下限 (毫秒)", Default: 0},
			{Key: "page_size", Label: "每页条数", Default: 100},
			{Key: "page_param", Label: "页码参数", Default: "page"},
			{Key: "page_size_param", Label: "页大小参数", Default: "limit"},
			{Key: "next_path", Label: "下一页 token 路径 (可选)", Placeholder: "next"},
			// Without this field a cursor-paged source could only be configured by
			// hand-editing the spec: `token_param` was parsed and used by the scan but
			// never offered, so the panel advertised page paging only and every
			// connector created from it was page-number paged (doc/411 T11).
			{Key: "token_param", Label: "游标参数 (配了 next_path 才生效)", Default: "cursor"},
			{Key: "item_url", Label: "单条 URL 模板 (可选)", Placeholder: "https://api.example.com/v1/articles/{id}"},
			{Key: "max_pages", Label: "最大页数", Default: 200},
		},
		CredFields: []FieldSpec{
			{Key: "token", Label: "Bearer Token", Secret: true},
			{Key: "header_name", Label: "自定义认证头 (可选)", Placeholder: "X-API-Key"},
			{Key: "header_value", Label: "自定义认证值 (可选)", Secret: true},
		},
	})
	r.Register(func() Provider { return &WebDAVProvider{} }, Meta{
		Type:          "webdav",
		Label:         "WebDAV",
		Tier:          TierNative,
		Closure:       ClosureFull,
		TargetVersion: "v0.4.0 GA",
		SpecFields: []FieldSpec{
			{Key: "base_url", Label: "Base URL", Required: true, Placeholder: "https://dav.example.com/"},
			{Key: "path", Label: "根路径 (可选)", Default: "/"},
		},
		CredFields: []FieldSpec{
			{Key: "username", Label: "Username", Required: true},
			{Key: "password", Label: "Password", Required: true, Secret: true},
		},
	})
	return r
}

// Register installs a provider factory and its metadata. It panics on
// duplicate types so a colliding registration fails fast.
func (r *Registry) Register(factory func() Provider, meta Meta) {
	if _, ok := r.factories[factory().Type()]; ok {
		panic("duplicate connector provider type " + factory().Type())
	}
	r.factories[factory().Type()] = factory
	r.meta[factory().Type()] = meta
}

// Replace re-registers an existing provider type instead of refusing it. It exists
// for tests that must stand in for a real source under its own type — a PostgreSQL
// stub with two tables still has to be reached as `postgresql`, because the provider
// type is part of a document key and a friendlier test type would test a different
// product. Production registration uses Register, whose duplicate check is what
// keeps two providers from silently shadowing each other.
func (r *Registry) Replace(factory func() Provider, meta Meta) {
	r.factories[factory().Type()] = factory
	r.meta[factory().Type()] = meta
}

// New returns an instance for the type, or nil when unknown.
func (r *Registry) New(providerType string) Provider {
	f, ok := r.factories[providerType]
	if !ok {
		return nil
	}
	return f()
}

// MetaFor returns UI metadata for the type.
func (r *Registry) MetaFor(providerType string) (Meta, bool) {
	m, ok := r.meta[providerType]
	return m, ok
}

// Types returns the sorted provider types in the registry.
func (r *Registry) Types() []string {
	out := make([]string, 0, len(r.factories))
	for t := range r.factories {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// BuildPlan diffs the persisted revision cursor (key -> revision) against a
// scanned page and returns the added/changed/deleted candidate keys. Final
// idempotency is owned by the incremental ledger (doc/225 §5.3); this function
// is only the cursor-quick diff used to drive the apply/upload pipeline.
func BuildPlan(prev map[string]string, cur []Entry) (added, changed, deleted []string) {
	seen := make(map[string]bool, len(cur))
	for _, e := range cur {
		seen[e.Key] = true
		old, ok := prev[e.Key]
		switch {
		case !ok:
			added = append(added, e.Key)
		case old != e.Revision:
			changed = append(changed, e.Key)
		}
	}
	for k := range prev {
		if !seen[k] {
			deleted = append(deleted, k)
		}
	}
	sort.Strings(added)
	sort.Strings(changed)
	sort.Strings(deleted)
	return added, changed, deleted
}
