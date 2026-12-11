package service

// Multi-table connector specs (doc/410 §4, §5, §10).
//
// A v1 connector spec is one flat table mapping: host, database, table and the
// column choices all live in the same JSON object, which is why two tables of one
// database need two connectors. A v2 spec splits the two halves — one connection,
// a `tables[]` array of mappings — and this file is where the split is read back
// into the shape the rest of the runtime already understands: *one table at a
// time*. The provider never learns that a connector can hold several tables, the
// scan loop never learns that a table came from an array, and the key format is
// the only place where the difference is visible on purpose (doc/410 §4.1).
//
// Nothing here reads a database column to decide the version: `spec_json` is the
// whole record, so a v2 spec needs no migration and a rollback is a binary
// rollback (doc/410 §10.3).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/connectorid"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// connectorSpecVersionLatest is the version this binary writes and understands.
// A spec that claims a newer one is refused instead of being read as "roughly
// version 2": the difference between the two is a difference in document
// identity, and guessing it would re-key a knowledge base silently.
const connectorSpecVersionLatest = 2

// Table-scoped error codes (doc/410 §8.7, segment 40341–40349; 40349 lives with the update path in connector_table_actions.go).
const (
	errConnectorTableGone   = "connector table is gone from the source"
	errConnectorTableBound  = "connector table set overlaps another connector"
	errConnectorSpecVersion = "connector spec version is not supported"
)

// connSpec is a connector spec read into the two halves the runtime needs: the
// connection (everything the provider needs to reach the source) and the tables
// (everything that decides what a table's documents say).
type connSpec struct {
	Version int
	Conn    map[string]any
	Tables  []ConnectorValidateMapping
}

// connectorTableRun is one table's slice of a run: the spec the provider sees,
// the key scope folded into it, and the cursor prefix that slice owns.
type connectorTableRun struct {
	Table    string
	Spec     map[string]any
	KeyScope string
	Prefix   string
}

// connectorTableRunStats is one table's accounting inside the run's detail_json
// (doc/410 §4.7). The run's own numbers stay the totals, so the list page keeps
// reading one row while the detail page can say which table failed.
type connectorTableRunStats struct {
	Table              string `json:"table"`
	Status             string `json:"status"`
	Added              int    `json:"added"`
	Changed            int    `json:"changed"`
	Deleted            int    `json:"deleted"`
	Skipped            int    `json:"skipped"`
	Failed             int    `json:"failed"`
	Rows               int    `json:"rows"`
	Pages              int    `json:"pages"`
	SnapshotStatus     string `json:"snapshot_status,omitempty"`
	DeletionCandidates int    `json:"deletion_candidates,omitempty"`
	Error              string `json:"error,omitempty"`
}

const (
	// connectorTableOK means the table's scan reached its end and its deletions
	// were decided by evidence. Per-row failures do not take this away: a page of
	// uploads that failed is a number in `failed`, not a table nobody read.
	connectorTableOK = "ok"
	// connectorTableFailed means the table's scan could not finish; the table is
	// frozen at its current cursor and the run carries on with the next one.
	connectorTableFailed = "failed"
	// connectorTableMissing means the source no longer has the table. Its
	// documents are kept (doc/410 §3.4: a removed table freezes, it does not
	// retire a knowledge base) and nothing is scanned.
	connectorTableMissing = "missing"
	// connectorTableDeferred means the run's upload budget was spent before this
	// table started (doc/410 §5.6). Nothing was read, so nothing can be inferred
	// from it — least of all a deletion; the next run puts this table first.
	connectorTableDeferred = "deferred"
)

// isDatabaseProvider reports whether a provider reads tables at all. The other
// providers keep the v1 shape whatever the spec says, because for them one
// connector is already one source.
func isDatabaseProvider(provider string) bool {
	return provider == "postgresql" || provider == "mysql"
}

// specVersionOf answers which spec shape this JSON is, in the precedence
// doc/410 §10.3 fixes: an explicit `spec_version` wins, a `tables[]` array means
// 2, and everything else is the v1 flat shape. A value that is neither 1 nor 2
// returns -1 so the caller can refuse instead of falling back.
func specVersionOf(raw map[string]any) int {
	if v, ok := raw["spec_version"]; ok && v != nil {
		n, ok := specVersionNumber(v)
		if !ok {
			return -1
		}
		return n
	}
	if _, ok := raw["tables"]; ok {
		return connectorSpecVersionLatest
	}
	return 1
}

func specVersionNumber(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), t == float64(int(t))
	case int:
		return t, true
	case int64:
		return int(t), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	default:
		return 0, false
	}
}

// parseConnSpec reads a stored spec into its two halves. A v1 spec keeps the raw
// object as its connection half *and* as the provider spec of its single table:
// re-deriving it would be a chance to drop a field nobody is looking at, and v1
// behavior is supposed to stay byte-identical (doc/410 §11.1).
func parseConnSpec(provider string, raw map[string]any) (connSpec, error) {
	switch version := specVersionOf(raw); version {
	case 1:
		out := connSpec{Version: 1, Conn: raw}
		if isDatabaseProvider(provider) {
			out.Tables = []ConnectorValidateMapping{connectorMappingOf(raw)}
		}
		return out, nil
	case connectorSpecVersionLatest:
		if !isDatabaseProvider(provider) {
			return connSpec{}, httperr.BadRequest(40348, errConnectorSpecVersion+
				": spec_version only applies to database providers")
		}
		return parseConnSpecV2(raw)
	default:
		return connSpec{}, httperr.BadRequest(40348, errConnectorSpecVersion+
			": "+fmt.Sprintf("%v", raw["spec_version"]))
	}
}

// parseConnSpecV2 reads the connection half and one mapping per table entry. The
// mapping fields accept both the array form the new wizard sends and the
// comma-separated string the flat spec used, because a hand-written spec and a
// migrated one must not read differently.
func parseConnSpecV2(raw map[string]any) (connSpec, error) {
	conn := make(map[string]any, len(raw))
	for k, v := range raw {
		switch k {
		case "tables", "spec_version", "table_mappings_meta":
			// Not part of the connection: `tables[]` is read below, the other two
			// describe the spec rather than the source.
		default:
			conn[k] = v
		}
	}
	items, ok := raw["tables"].([]any)
	if !ok || len(items) == 0 {
		return connSpec{}, httperr.BadRequest(40341, errConnectorTableMapping+
			": spec_version 2 requires a non-empty tables[] array")
	}
	if len(items) > connectorValidateMaxTables {
		return connSpec{}, httperr.BadRequest(40344, errConnectorTableLimit+
			": "+strconv.Itoa(len(items))+" > "+strconv.Itoa(connectorValidateMaxTables))
	}
	out := connSpec{Version: connectorSpecVersionLatest, Conn: conn, Tables: make([]ConnectorValidateMapping, 0, len(items))}
	seen := make(map[string]bool, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return connSpec{}, httperr.BadRequest(40333, errConnectorSpecInvalid+
				": tables["+strconv.Itoa(i)+"] is not an object")
		}
		row := connectorMappingOf(entry)
		if row.Table == "" {
			return connSpec{}, httperr.BadRequest(40341, errConnectorTableMapping+
				": tables["+strconv.Itoa(i)+"].table is empty")
		}
		if seen[row.Table] {
			return connSpec{}, httperr.BadRequest(40333, errConnectorSpecInvalid+
				": table "+row.Table+" is listed twice; each table may bind once")
		}
		seen[row.Table] = true
		out.Tables = append(out.Tables, row)
	}
	return out, nil
}

// multiTable reports whether this spec uses the v2 identity. It is the one
// question the runtime asks when it decides whether keys carry a table (doc/410
// §11.1): a v1 connector keeps its keys forever, because they are the identity of
// documents that already exist.
func (cs connSpec) multiTable() bool {
	return cs.Version == connectorSpecVersionLatest
}

// plan turns the parsed spec into the ordered list of table runs. Order is the
// spec's own order (doc/410 §10.2): it is the schedule's order, and sorting it
// would make "which table got the budget" depend on a name.
func (cs connSpec) plan(provider string) []connectorTableRun {
	if !cs.multiTable() {
		return []connectorTableRun{{Spec: cs.Conn}}
	}
	out := make([]connectorTableRun, 0, len(cs.Tables))
	for _, row := range cs.Tables {
		scope := connectorTableKeyScope(provider, cs.Conn, row.Table)
		out = append(out, connectorTableRun{
			Table:    row.Table,
			Spec:     connectorTableSpec(cs.Conn, row.Table, row.Mapping, scope),
			KeyScope: scope,
			Prefix:   connectorCursorPrefix(provider, cs.Conn, row.Table),
		})
	}
	return out
}

// connectorPreviewTableName is the label one dry-run slice is reported under. A
// v2 binding names each of its tables; a v1 database connector knows its table
// from the flat spec and names it too, so the same list reads correctly at both
// versions. Everything else (folders, buckets, DAV collections, REST, and any
// other object source) is not tabular at all: it gets no label, and the preview
// reports its entries without a table list rather than a row with an empty name.
func connectorPreviewTableName(provider string, cs connSpec, run connectorTableRun) string {
	if cs.multiTable() {
		return run.Table
	}
	if !isDatabaseProvider(provider) {
		return ""
	}
	return specStringValue(cs.Conn, "table")
}

// connectorPublishableEntry reports whether an entry of this source can become a
// document at all. A database row and a REST record are documents by
// construction; a file is one only if the parse pipeline accepts its extension,
// and a folder or a bucket is expected to hold logos, archives and exports next
// to its documents.
func connectorPublishableEntry(provider, key string) bool {
	switch provider {
	case model.ConnectorProviderLocalFolder, model.ConnectorProviderS3, model.ConnectorProviderWebDAV:
		return supportedDocumentExtension(key)
	}
	return true
}

// connectorTableKeyScope is the table path a v2 document key carries: postgresql
// keys are `schema.table` because two schemas of one database can hold the same
// table name, mysql keys are the table alone because its schema *is* the database
// (doc/410 §4.1).
func connectorTableKeyScope(provider string, conn map[string]any, table string) string {
	if provider == "postgresql" {
		schema := strings.TrimSpace(specStringValue(conn, "schema"))
		if schema == "" {
			schema = "public"
		}
		return schema + "." + table
	}
	return table
}

// connectorCursorPrefix is the key prefix one table owns. A v1 run owns the whole
// cursor (empty prefix), because its keys predate the table segment.
func connectorCursorPrefix(provider string, conn map[string]any, table string) string {
	return provider + ":" + specStringValue(conn, "database") + ":" +
		connectorTableKeyScope(provider, conn, table) + ":"
}

// cursorSliceOf keeps the cursor entries one table's prefix owns. Deletion is the
// operation that needs this: a full-database diff would let the table that ran
// first retire every document the tables after it had not scanned yet (doc/410
// §4.5).
func cursorSliceOf(cursor map[string]string, prefix string) []string {
	out := make([]string, 0, len(cursor))
	for k := range cursor {
		if prefix != "" && !strings.HasPrefix(k, prefix) {
			continue
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// connectorTableSpec rebuilds the flat one-table spec the provider's scan already
// understands (doc/410 §5.1). Going through the same field names is what keeps
// the probe, the preview and the run reading the same columns.
func connectorTableSpec(base map[string]any, table string, m connectorpkg.TableMapping, keyScope string) map[string]any {
	spec := connectorProbeSpec(base, table, m)
	if keyScope != "" {
		spec["table_scope"] = keyScope
	}
	return spec
}

// connectorMappingOf reads one `tables[]` entry. Absent fields stay absent rather
// than being filled with defaults: a mapping that says nothing about its content
// columns must be refused by the provider's own validation, not silently turned
// into "*".
func connectorMappingOf(entry map[string]any) ConnectorValidateMapping {
	return ConnectorValidateMapping{
		Table: strings.TrimSpace(specStringValue(entry, "table")),
		Mapping: connectorpkg.TableMapping{
			PrimaryKey:       connectorSpecList(entry, "primary_key"),
			ContentColumns:   connectorSpecList(entry, "content_columns"),
			ContentAll:       connectorSpecBool(entry, "content_all") || connectorContentIsWildcard(entry),
			TimestampColumn:  strings.TrimSpace(specStringValue(entry, "timestamp_column")),
			MetadataColumns:  connectorSpecList(entry, "metadata_columns"),
			SoftDeleteColumn: strings.TrimSpace(specStringValue(entry, "soft_delete_column")),
			SoftDeleteValues: connectorSpecList(entry, "soft_delete_values"),
			ExcludeColumns:   connectorSpecList(entry, "exclude_columns"),
		},
	}
}

// connectorFlatMapping was removed: a v1 spec *is* a mapping, so the same reader
// handles it and a `tables[]` entry (see connectorMappingOf).

// connectorMappingFields are the spec keys that describe one table's mapping. A v1
// spec keeps them at the top level next to the connection's; the v2 shape moves them
// into `tables[]`. One list, read by the normalizer below and by nothing else, so
// "which keys are a mapping" cannot drift between the writer and a reader.
var connectorMappingFields = []string{
	"table",
	"primary_key",
	"content_columns",
	"content_all",
	"timestamp_column",
	"metadata_columns",
	"soft_delete_column",
	"soft_delete_values",
	"exclude_columns",
}

// connectorSpecV2FromFlat lifts a v1 spec into the one-table v2 shape without
// changing a value (doc/410 §4.3): the re-key moves the document's *identity*, and a
// normalization that also rewrote the connection or the column list would make one
// approval authorize two changes.
//
// No `spec_version`: the shape is what says which version a spec is (specVersionOf),
// and writing a version here would make a confirmed binding differ from one the
// wizard saved — the one difference a later release would have to guess about.
func connectorSpecV2FromFlat(raw map[string]any) map[string]any {
	entry := make(map[string]any, len(connectorMappingFields))
	mapping := make(map[string]struct{}, len(connectorMappingFields))
	for _, key := range connectorMappingFields {
		mapping[key] = struct{}{}
		if v, ok := raw[key]; ok {
			entry[key] = v
		}
	}
	if len(entry) == 0 {
		// Nothing table-specific to lift. Returning nil rather than an entry with no
		// fields keeps this function out of a REST spec's way: a source with no table
		// identity has nothing to re-key, and inventing `tables:[{}]` would make the
		// parser reject a spec that is perfectly valid as it stands.
		return nil
	}
	conn := make(map[string]any, len(raw))
	for key, v := range raw {
		if _, ok := mapping[key]; ok {
			continue
		}
		conn[key] = v
	}
	conn["tables"] = []any{entry}
	return conn
}

func connectorContentIsWildcard(entry map[string]any) bool {
	columns := connectorSpecList(entry, "content_columns")
	return len(columns) == 1 && columns[0] == "*"
}

// connectorSpecList mirrors the provider's specList: a JSON array, a
// comma-separated string, or a single scalar all read the same way. Two readers
// of `content_columns` that disagree would mean a preview and a run reading
// different columns from one spec.
func connectorSpecList(raw map[string]any, key string) []string {
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	var items []string
	switch t := v.(type) {
	case []string:
		items = t
	case []any:
		for _, item := range t {
			items = append(items, fmt.Sprint(item))
		}
	case string:
		items = strings.Split(t, ",")
	default:
		items = []string{fmt.Sprint(v)}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	if len(out) == 1 && out[0] == "*" {
		return out
	}
	return out
}

func connectorSpecBool(raw map[string]any, key string) bool {
	v, ok := raw[key]
	if !ok {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(strings.TrimSpace(t), "true")
	default:
		return false
	}
}

func specStringValue(raw map[string]any, key string) string {
	if v, ok := raw[key].(string); ok {
		return v
	}
	return ""
}

// connectorTableAbsentShape stands in for a configured table's fingerprint when the
// source no longer has it. It is a fixed marker on purpose: the fold must change
// exactly once when a table disappears — a shape change a human has to look at —
// and must then stay put run after run, or the binding would refuse forever over a
// fact nobody can clear from the source.
const connectorTableAbsentShape = "absent"

// connectorShapeFingerprint is the v2 fold both a run's gate and a preview compute,
// so what a human accepts in the preview is exactly what the next run demands
// (doc/410 §4.9). A configured table that discovery did not return contributes
// connectorTableAbsentShape instead of its columns: they cannot be read, and a
// table that publishes nothing must not be able to fail the whole binding — its
// documents freeze and the run reports it `missing` (doc/410 §3.4).
//
// `present` nil means discovery could not answer; the fold then treats every table
// as readable, which is the fail-closed reading of an unknown source.
func (s *Service) connectorShapeFingerprint(ctx context.Context, p connectorpkg.Provider, plan []connectorTableRun, present map[string]struct{}, cred map[string]string) (string, error) {
	perTable := make(map[string]string, len(plan))
	for _, run := range plan {
		if present != nil {
			if _, found := present[run.Table]; !found {
				perTable[run.Table] = connectorTableAbsentShape
				continue
			}
		}
		fp, ferr := connectorpkg.SchemaFingerprintOf(ctx, p, run.Spec, cred)
		if ferr != nil {
			return "", ferr
		}
		if fp != "" {
			perTable[run.Table] = fp
		}
	}
	if len(perTable) == 0 {
		return "", nil
	}
	return connectorFoldFingerprints(perTable), nil
}

// connectorFoldFingerprints turns per-table shape fingerprints into the one
// scalar a binding can store (doc/410 §4.6 needed a column per table; this
// release has no new columns, so the whole set is folded instead). A changed
// table changes the fold, which refuses the run — stricter than per-table drift
// and never looser.
func connectorFoldFingerprints(perTable map[string]string) string {
	names := make([]string, 0, len(perTable))
	for name := range perTable {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	_, _ = h.Write([]byte("multi-schema/v1\n"))
	for _, name := range names {
		_, _ = fmt.Fprintf(h, "%d:%s=%d:%s\n", len(name), name, len(perTable[name]), perTable[name])
	}
	return "multi-schema/v1:" + hex.EncodeToString(h.Sum(nil))[:32]
}

// connectorSameTableSet answers the one question a spec edit has to ask before it can
// leave the stored shape fingerprint alone: does this request publish the same tables?
//
// The fingerprint folds one entry per table (v1's single table included, since
// `parseConnSpec` fills `Tables` for it too), so adding or dropping a table changes the
// fold — while a mapping-only edit does not. Comparing the *set* rather than the whole
// spec is what keeps a page-size or credential edit from touching the fold.
func connectorSameTableSet(prev, next connSpec) bool {
	if len(prev.Tables) != len(next.Tables) {
		return false
	}
	names := make(map[string]struct{}, len(prev.Tables))
	for _, row := range prev.Tables {
		names[row.Table] = struct{}{}
	}
	for _, row := range next.Tables {
		if _, ok := names[row.Table]; !ok {
			return false
		}
	}
	return true
}

// connectorTablesBound reports whether the spec's tables are already read by
// another connector of this tenant and dataset (doc/410 §4.4, §8.7 40346).
//
// The ownership key cannot answer this on its own: it treats two disjoint table
// sets of one database as two sources, and rightly so, which means a v2 connector
// for `[a, b]` and a v1 connector for `b` are two different keys over one table.
// Comparing the sets is the only way to see that.
func (s *Service) connectorTablesBound(ctx context.Context, tenantID, datasetID, provider string, spec map[string]any, excludeID string) (bool, error) {
	wanted := connectorTablesOf(spec)
	if len(wanted) == 0 {
		return false, nil
	}
	rows, err := s.Store.ListConnectorsForDataset(ctx, tenantID, datasetID)
	if err != nil {
		return false, err
	}
	scope := connectorid.DatabaseScope(provider, spec)
	for i := range rows {
		row := &rows[i]
		if row.ID == excludeID || row.Provider != provider {
			continue
		}
		var existing map[string]any
		if uerr := json.Unmarshal([]byte(row.SpecJSON), &existing); uerr != nil || existing == nil {
			continue
		}
		if connectorid.DatabaseScope(provider, existing) != scope {
			continue
		}
		for name := range connectorTablesOf(existing) {
			if _, clash := wanted[name]; clash {
				return true, nil
			}
		}
	}
	return false, nil
}

// connectorTablesOf is the set of tables a spec reads, in both shapes: a v2
// `tables[]` array or the v1 single `table` field. The overlap question is about
// tables, not about versions — a v1 connector on one table is a subset of a v2
// connector that includes it.
func connectorTablesOf(spec map[string]any) map[string]struct{} {
	out := make(map[string]struct{}, 4)
	for _, name := range connectorid.TableNames(spec) {
		out[name] = struct{}{}
	}
	if table := strings.TrimSpace(specStringValue(spec, "table")); table != "" {
		out[table] = struct{}{}
	}
	return out
}

// connectorTableBoundDetail names the tables this spec asks for, so the operator
// can see which one clashes instead of reading a whole-database message and
// guessing (doc/410 §8.7).
func connectorTableBoundDetail(spec map[string]any) string {
	names := make([]string, 0, 4)
	for name := range connectorTablesOf(spec) {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// connectorSpecAccepted validates a spec in whichever shape it arrived. A v1 spec
// goes to the provider unchanged — that path is byte-for-byte what shipped — while
// a v2 spec is validated as a connection plus one derived spec per table, which is
// also exactly what the run will hand the provider (doc/410 §5.1). Validating the
// derived spec rather than a hand-written equivalent is what keeps "saved" and
// "scanned" the same document.
func connectorSpecAccepted(p connectorpkg.Provider, provider string, spec map[string]any) error {
	cs, err := parseConnSpec(provider, spec)
	if err != nil {
		return err
	}
	if !cs.multiTable() {
		if verr := p.ValidateSpec(spec); verr != nil {
			return httperr.BadRequest(40333, errConnectorSpecInvalid+": "+verr.Error())
		}
		return nil
	}
	if verr := connectorpkg.ValidateConnSpecOf(p, cs.Conn); verr != nil {
		return httperr.BadRequest(40333, errConnectorSpecInvalid+": "+verr.Error())
	}
	for _, run := range cs.plan(provider) {
		if verr := p.ValidateSpec(run.Spec); verr != nil {
			return httperr.BadRequest(40333, errConnectorSpecInvalid+" ("+run.Table+"): "+verr.Error())
		}
	}
	return nil
}

// connectorTestAccepted probes a spec the way it will be read: one table at a time
// for a v2 set, the whole spec for v1.
//
// The probe is per table on purpose. `Provider.Test` proves more than "the port is
// open" — it opens the table, resolves the configured columns and reads one page
// of the real query shape — and none of that can be asked of a spec that has no
// table. Handing the provider only the connection half would answer a weaker
// question than the one a save is supposed to answer, and it would answer it with
// "table is required".
func connectorTestAccepted(ctx context.Context, p connectorpkg.Provider, provider string, spec map[string]any, cred map[string]string) error {
	cs, err := parseConnSpec(provider, spec)
	if err != nil {
		return err
	}
	if !cs.multiTable() {
		return p.Test(ctx, spec, cred)
	}
	for _, run := range cs.plan(provider) {
		if terr := p.Test(ctx, run.Spec, cred); terr != nil {
			return fmt.Errorf("%s: %w", run.Table, terr)
		}
	}
	return nil
}
