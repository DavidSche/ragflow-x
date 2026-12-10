// Package connectorid owns the canonical "one logical source, one connector"
// identity used by both the connector service and the migration that backfills
// legacy rows (doc/227 C2.3). It depends only on the standard library so the
// database migration can use exactly the same normalization as runtime.
package connectorid

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// OwnershipKey returns the tenant-scoped identity of a logical source. The
// target dataset is part of the identity because one bucket/path may feed two
// datasets, but only once each. Credentials are deliberately excluded so
// rotation never changes identity.
func OwnershipKey(tenantID, provider, datasetID string, spec map[string]any) string {
	target := CanonicalTarget(provider, spec)
	sum := sha256.Sum256([]byte(strings.Join([]string{
		"v1", tenantID, provider, datasetID, target,
	}, "\n")))
	return "src:v1:" + hex.EncodeToString(sum[:])
}

// CanonicalTarget normalizes the provider-specific source target so equivalent
// spellings (trailing slashes, "." segments, Windows path casing) share one
// identity instead of creating duplicate bindings.
func CanonicalTarget(provider string, spec map[string]any) string {
	switch provider {
	case "local_folder":
		root := filepath.Clean(strings.TrimSpace(SpecString(spec, "root")))
		if runtime.GOOS == "windows" {
			root = strings.ToLower(root)
		}
		return "root=" + root
	case "s3":
		return strings.Join([]string{
			"endpoint=" + strings.ToLower(strings.TrimRight(strings.TrimSpace(SpecString(spec, "endpoint")), "/")),
			"region=" + strings.TrimSpace(SpecString(spec, "region")),
			"bucket=" + strings.TrimSpace(SpecString(spec, "bucket")),
			"prefix=" + strings.Trim(strings.TrimSpace(SpecString(spec, "prefix")), "/"),
		}, "|")
	case "webdav":
		davPath := strings.TrimSpace(SpecString(spec, "path"))
		if davPath == "" {
			davPath = "/"
		}
		if !strings.HasPrefix(davPath, "/") {
			davPath = "/" + davPath
		}
		rawBase := strings.TrimSpace(SpecString(spec, "base_url"))
		u, err := url.Parse(rawBase)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return "base_url=" + strings.TrimRight(rawBase, "/") + "|path=" + path.Clean(davPath)
		}
		// Scheme and host are case-insensitive; the collection path is not.
		// Merge base path + connector path so both spellings of one collection
		// share identity, and drop userinfo because credentials live elsewhere.
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		u.User = nil
		u.Path = path.Join("/", u.Path, davPath)
		u.RawPath = ""
		u.RawQuery = ""
		u.Fragment = ""
		return "url=" + u.String()
	case "mysql", "postgresql":
		// A structured source is a set of tables, not one database: two connectors may
		// read two tables of the same database, and the same table spelled with a
		// different page size is still the same source. Host is the only part that
		// is case-insensitive (DNS); identifiers keep their case because PostgreSQL
		// would treat two casings as two tables.
		scope := dbScopeFields(provider, spec)
		// One table keeps the single-table tail byte for byte: a connector that names
		// `table=kb_articles` and a v2 spec with exactly that one table are the same
		// source, so re-saving the spec must not mint a second binding (doc/410 §4.4).
		if names := TableNames(spec); len(names) > 1 {
			return strings.Join(append(scope, TableSetID(names)), "|")
		} else if len(names) == 1 {
			// A one-entry set names its table where the flat spelling does.
			return strings.Join(append(scope, "table="+names[0]), "|")
		}
		return strings.Join(append(scope, "table="+SpecString(spec, "table")), "|")
	case "rest_json":
		// A REST collection is its URL plus the two fields that decide identity:
		// the same endpoint read with another id field is another set of objects.
		raw := strings.TrimSpace(SpecString(spec, "base_url"))
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return "base_url=" + strings.TrimRight(raw, "/")
		}
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		u.User = nil
		u.Path = path.Clean(u.Path)
		u.RawPath = ""
		u.RawQuery = ""
		u.Fragment = ""
		return strings.Join([]string{
			"url=" + u.String(),
			"items_path=" + SpecString(spec, "items_path"),
			"id_field=" + SpecString(spec, "id_field"),
		}, "|")
	default:
		b, _ := json.Marshal(spec)
		return string(b)
	}
}

// DatabaseScope returns the connection-shaped part of a database provider's
// canonical target: everything except the table/tables tail. Two connectors may
// share a scope while reading disjoint table sets, and that is exactly the case
// the overlap guard has to tell apart from a real duplicate (doc/410 §4.4).
func DatabaseScope(provider string, spec map[string]any) string {
	switch provider {
	case "mysql", "postgresql":
		return strings.Join(dbScopeFields(provider, spec), "|")
	default:
		return CanonicalTarget(provider, spec)
	}
}

// TableNames lists the tables a spec declares, deduplicated and sorted so the
// identity does not depend on the order the wizard sent them in. A spec with no
// `tables[]` (every v1 connector) declares none: its table lives in `table`.
func TableNames(spec map[string]any) []string {
	raw, _ := spec["tables"].([]any)
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	names := make([]string, 0, len(raw))
	for _, item := range raw {
		entry, _ := item.(map[string]any)
		name := SpecString(entry, "table")
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TableSetID is the tail of a multi-table canonical target. The names are hashed
// rather than joined because the target is stored in a row with a fixed width and
// fifty table names would not fit; the sorted order makes "the same set sent as a
// list and as a set" one identity.
func TableSetID(names []string) string {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return "tables=" + strconv.Itoa(len(sorted)) + ":" + hex.EncodeToString(sum[:8])
}

func dbScopeFields(provider string, spec map[string]any) []string {
	port := SpecString(spec, "port")
	if port == "" {
		if provider == "mysql" {
			port = "3306"
		} else {
			port = "5432"
		}
	}
	schema := SpecString(spec, "schema")
	if schema == "" {
		if provider == "mysql" {
			schema = SpecString(spec, "database")
		} else {
			schema = "public"
		}
	}
	return []string{
		"host=" + strings.ToLower(strings.TrimSpace(SpecString(spec, "host"))),
		"port=" + port,
		"database=" + SpecString(spec, "database"),
		"schema=" + schema,
	}
}

// SpecString reads a string field from a decoded connector spec.
func SpecString(spec map[string]any, key string) string {
	v, _ := spec[key].(string)
	return v
}
