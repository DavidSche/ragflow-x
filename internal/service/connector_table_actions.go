package service

// The two acts a human performs on a table after the binding exists: adopt a table
// the source grew, and retire a table that should stop publishing (doc/410 §3.4,
// §8.4, §12 P6).
//
// Both were deliberately left out of the read-only table view (P5): seeing drift is
// free and reversing it is not. Adopting publishes rows nobody has seen yet;
// retiring tombstones documents readers are using. Each is therefore its own
// endpoint, its own confirmation, and its own audit line — the view says what is
// true, these say what someone decided.
//
// The semantics come straight from §3.4's matrix: a table the source lost and a
// table a human removed are the same event from the dataset's point of view, and
// both mean "these documents stop being updated". Nothing here deletes from the
// dataset except through `TombstoneIncrementalSource`, which is the same retirement
// every other disappearance path uses, and nothing here retires a single document
// without the mass-removal rule seeing the count first.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Table-action error texts. They join the same 4034x segment as the table-set
// errors in connector_tables.go (doc/410 §8.7); the literals live here because the
// sentence a human reads is about an act, not about a shape (service/connector.go:30
// style).
const (
	errConnectorTableNotConfigured = "connector does not publish from this table"
	errConnectorTableAdoptV1       = "connector publishes one table under the v1 key shape; re-key it before adopting another table"
	errConnectorTableRetireV1      = "connector publishes one table under the v1 key shape; delete the connector instead of retiring its only table"
	errConnectorTableRetireLast    = "refusing to retire every table of a binding; delete the connector instead"
	errConnectorTableAlreadyBound  = "connector already publishes from this table"
	// Shrinking `tables[]` in place was never a removal, it only looked like one:
	// the documents stayed live under keys no registered table covered, so the next
	// run met the re-key gate (409/40347) and then the schema gate. The sentence
	// therefore names the endpoint that does the whole act, not the one that was
	// called (doc/410 §13 Q11).
	errConnectorTableShrinkNeedsRetire = "connector table removal needs the retire endpoint"
)

// connectorTableRemoval is one table a spec change would orphan, with the number of
// live documents it still owns. The count is the same number the retirement preview
// reports (`connectorTableLiveKeys`), so "3 documents" never means two things.
type connectorTableRemoval struct {
	Table     string
	Documents int
}

// connectorTableRetireBatch bounds how many retirements one commit carries, for the
// same reason a scan flushes in pages: one transaction holding every event of a
// hundred-thousand-row table is a commit the database has to hold in memory.
const connectorTableRetireBatch = 200

// ConnectorTableAdoptInput is one table's adoption: the table and the mapping the
// operator accepted for it. The connection half is never part of this request — it
// is already stored, and an endpoint that could rewrite it would be the
// whole-connector update this one exists to avoid (doc/410 §8.4).
type ConnectorTableAdoptInput struct {
	Table   string
	Mapping connectorpkg.TableMapping
	// ActorID is the operator who adopted the table; the handler passes it so
	// the audit row names a person rather than the system fallback.
	ActorID string
	// Probe runs the data-dependent checks (uniqueness, timestamp parseability)
	// before saving. The wizard asks for it because a mapping that only looks right
	// is how a table publishes duplicate documents once a week.
	Probe bool
}

// ConnectorTableAdoptResult is the answer of POST /connectors/{id}/tables.
type ConnectorTableAdoptResult struct {
	Table string `json:"table"`
	// EstimatedRows is what discovery said about the table, so the operator learns
	// how much work they just authorized rather than only that it was accepted.
	EstimatedRows int64 `json:"estimated_rows,omitempty"`
	// Validate is the verdict the mapping earned, echoed so the dialog can show the
	// probe it ran instead of claiming success without evidence.
	Validate *ConnectorValidateResult `json:"validate,omitempty"`
}

// ConnectorTableRetireRow is one table in a retire preview or result.
type ConnectorTableRetireRow struct {
	Table string `json:"table"`
	// Documents is how many live documents this table owns right now — the same
	// number the table view shows, read from the ledger rather than estimated.
	Documents int `json:"documents"`
	// Missing marks a table the source no longer has: retiring it is the same act,
	// but the reason shown to the operator is different.
	Missing bool `json:"missing"`
}

// ConnectorTableRetirePreview is what the confirmation dialog shows before anyone
// clicks: how many documents would stop being updated, out of how many the dataset
// has, and whether this removal is large enough to need the explicit second word.
type ConnectorTableRetirePreview struct {
	Tables []ConnectorTableRetireRow `json:"tables"`
	// LiveDocuments is the dataset's live source count, the denominator the
	// mass-removal rule measures against.
	LiveDocuments int `json:"live_documents"`
	// Documents is the sum of `tables[].documents`: the numerator.
	Documents int `json:"documents"`
	// MassRemovalRequired means the request will be refused with 409 unless it
	// carries `mass_removal_approved: true`. It is computed with the same rule the
	// write applies, so the dialog cannot promise a quiet retry the server will
	// refuse.
	MassRemovalRequired bool `json:"mass_removal_required"`
	// Refusal is the rule's own sentence, empty when the removal is small enough.
	Refusal string `json:"refusal,omitempty"`
}

// ConnectorTableRetireResult is the answer of POST /connectors/{id}/tables/retire.
type ConnectorTableRetireResult struct {
	Tables []string `json:"tables"`
	// Tombstoned counts the documents that stopped being live. Zero is a legitimate
	// answer: a table can be retired before it ever published.
	Tombstoned int `json:"tombstoned"`
	// MassRemovalApproved echoes the confirmation this request carried, because the
	// audit detail is the only other place it is written down.
	MassRemovalApproved bool `json:"mass_removal_approved"`
}

// SuggestConnectorTableFor derives a default mapping for one table the binding does
// not publish from yet (doc/410 §8.2). Discovery reads the stored spec and
// credential, so the dialog cannot be used to probe a source the caller cannot
// already reach.
func (s *Service) SuggestConnectorTableFor(ctx context.Context, scopeAll bool, tenantIDs []string, id, table string, actorIDs ...string) (*ConnectorSuggestResult, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id, actorIDs...)
	if err != nil {
		return nil, err
	}
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, httperr.BadRequest(40341, errConnectorTableNotFound)
	}
	if !isDatabaseProvider(c.Provider) {
		return nil, httperr.BadRequest(40333, errConnectorDiscoveryUnsup)
	}
	tables, terr := s.connectorListTables(ctx, c)
	if terr != nil {
		return nil, terr
	}
	// One table, one suggestion: the limit is the caller's own budget, and asking for
	// the whole schema here would be a second, unlabelled discovery.
	return buildConnectorSuggestions(tables, []string{table}, 1)
}

// AdoptConnectorTable adds one table to the binding's spec (doc/410 §3.4, §8.4).
//
// It writes exactly one entry: the other tables' mappings are copied through
// byte-for-byte, so two operators adopting two tables at once cannot overwrite each
// other's work the way a whole-spec update would. The table is validated the same
// way the wizard validates a new one — static rules, then the probes — because a
// table that is adopted without its identity being proven publishes duplicates for
// as long as nobody looks.
func (s *Service) AdoptConnectorTable(ctx context.Context, scopeAll bool, tenantIDs []string, id string, in ConnectorTableAdoptInput) (*model.Connector, *ConnectorTableAdoptResult, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id, in.ActorID)
	if err != nil {
		return nil, nil, err
	}
	table := strings.TrimSpace(in.Table)
	if table == "" {
		return nil, nil, httperr.BadRequest(40341, errConnectorTableNotFound)
	}
	if !isDatabaseProvider(c.Provider) {
		return nil, nil, httperr.BadRequest(40333, errConnectorDiscoveryUnsup)
	}
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return nil, nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	cs, cerr := parseConnSpec(c.Provider, spec)
	if cerr != nil {
		return nil, nil, cerr
	}
	if !cs.multiTable() {
		// A v1 binding's documents carry no table segment, so a second table cannot be
		// adopted into it without re-keying first: the two tables' keys would collide
		// on every shared primary key.
		return nil, nil, httperr.BadRequest(40341, errConnectorTableAdoptV1)
	}
	for _, row := range cs.Tables {
		if row.Table == table {
			return nil, nil, httperr.BadRequest(40341, errConnectorTableAlreadyBound+": "+table)
		}
	}
	if len(cs.Tables)+1 > connectorValidateMaxTables {
		return nil, nil, httperr.BadRequest(40344, errConnectorTableLimit)
	}
	// The probe runs here, not one helper deeper: its own refusals (40342 "the probe
	// did not pass", 40332 "the source went away") are part of this endpoint's
	// contract, and `cmd/apicontract -audit-hand` derives reachable codes two calls
	// below the handler — a third hop makes a code the endpoint really returns look
	// unreachable (s36, doc/310 §22.5). The credential is decrypted here rather than
	// accepted from the request: an endpoint that took one would be a second way to
	// write a credential.
	cred, cerr := s.connectorCredential(ctx, c)
	if cerr != nil {
		return nil, nil, cerr
	}
	credJSON, _ := json.Marshal(cred)
	validate, verr := s.ValidateConnectorTables(ctx, ConnectorValidateInput{
		Provider:       c.Provider,
		SpecJSON:       mustSpecJSON(connectorConnectionHalf(spec)),
		CredentialJSON: string(credJSON),
		Tables:         []ConnectorValidateMapping{{Table: table, Mapping: in.Mapping}},
		Probe:          in.Probe,
	})
	if verr != nil {
		return nil, nil, verr
	}
	next := connectorTableSetWith(spec, table, in.Mapping)
	if bound, berr := s.connectorTablesBound(ctx, c.TenantID, c.TargetDatasetID, c.Provider, next, c.ID); berr != nil {
		return nil, nil, berr
	} else if bound {
		return nil, nil, httperr.New(409, 40346, errConnectorTableBound+": "+table)
	}
	if err := s.writeConnectorTableSet(ctx, c, next); err != nil {
		return nil, nil, err
	}
	detail, _ := json.Marshal(map[string]any{"table": table, "docs": 0})
	s.recordConnectorAudit(ctx, c.TenantID, in.ActorID, "connector.tables.adopt", c.ID, "SUCCESS", string(detail))
	result := &ConnectorTableAdoptResult{Table: table, Validate: validate}
	for _, row := range validate.Tables {
		if row.Table == table {
			result.EstimatedRows = row.EstimatedRows
		}
	}
	return c, result, nil
}

// connectorConnectionHalf is the spec minus `tables[]`: `tables[]` is not part of what
// the provider is asked to validate, and handing it the whole spec would make a v2
// spec look like one with an unknown field.
func connectorConnectionHalf(spec map[string]any) map[string]any {
	out := make(map[string]any, len(spec))
	for key, value := range spec {
		if key == "tables" || key == "spec_version" {
			continue
		}
		out[key] = value
	}
	return out
}

// connectorTableSetWith returns the spec with one table's entry appended. Existing
// entries are the raw JSON objects the spec already held, not values re-derived from
// the parse, so a field this release does not know about survives an adoption.
func connectorTableSetWith(spec map[string]any, table string, m connectorpkg.TableMapping) map[string]any {
	entries := connectorSpecEntryList(spec)
	entries = append(entries, connectorMappingEntry(table, m))
	out := make(map[string]any, len(spec)+1)
	for key, value := range spec {
		if key == "tables" || key == "spec_version" {
			continue
		}
		out[key] = value
	}
	out["tables"] = entries
	return out
}

// connectorTableSetWithout returns the spec with the named tables' entries removed,
// keeping every other entry and the connection half untouched.
func connectorTableSetWithout(spec map[string]any, tables map[string]struct{}) map[string]any {
	kept := make([]any, 0, len(connectorSpecEntryList(spec)))
	for _, entry := range connectorSpecEntryList(spec) {
		row := connectorMappingOf(specEntryMap(entry))
		if _, drop := tables[row.Table]; drop {
			continue
		}
		kept = append(kept, entry)
	}
	out := make(map[string]any, len(spec))
	for key, value := range spec {
		if key == "tables" || key == "spec_version" {
			continue
		}
		out[key] = value
	}
	out["tables"] = kept
	return out
}

// connectorSpecEntryList is the spec's `tables[]` as it was stored.
func connectorSpecEntryList(spec map[string]any) []any {
	raw, ok := spec["tables"].([]any)
	if !ok {
		return []any{}
	}
	out := make([]any, 0, len(raw)+1)
	out = append(out, raw...)
	return out
}

func specEntryMap(entry any) map[string]any {
	if row, ok := entry.(map[string]any); ok {
		return row
	}
	return map[string]any{}
}

// connectorMappingEntry writes one mapping back in the spec's own vocabulary: the
// same keys connectorMappingOf reads, so a saved mapping and a re-read one are the
// same mapping. `content_all` is written as the boolean the parser understands and
// `content_columns: ["*"]` is kept out of it, because two ways to say "all columns"
// in one file is how they drift apart.
func connectorMappingEntry(table string, m connectorpkg.TableMapping) map[string]any {
	entry := map[string]any{"table": table}
	if len(m.PrimaryKey) > 0 {
		entry["primary_key"] = append([]string{}, m.PrimaryKey...)
	}
	if m.ContentAll {
		entry["content_all"] = true
	} else if len(m.ContentColumns) > 0 {
		entry["content_columns"] = append([]string{}, m.ContentColumns...)
	}
	if m.TimestampColumn != "" {
		entry["timestamp_column"] = m.TimestampColumn
	}
	if len(m.MetadataColumns) > 0 {
		entry["metadata_columns"] = append([]string{}, m.MetadataColumns...)
	}
	if m.SoftDeleteColumn != "" {
		entry["soft_delete_column"] = m.SoftDeleteColumn
	}
	if len(m.SoftDeleteValues) > 0 {
		entry["soft_delete_values"] = append([]string{}, m.SoftDeleteValues...)
	}
	if len(m.ExcludeColumns) > 0 {
		entry["exclude_columns"] = append([]string{}, m.ExcludeColumns...)
	}
	return entry
}

// writeConnectorTableSet persists a changed table set and the shape it now has.
//
// The fingerprint is recomputed here rather than left to the next run: the gate
// compares the stored fold against the source on every run, so a spec whose fold
// still describes the old table set would refuse the very next run — and an
// adoption that breaks syncing is worse than no adoption at all. The preview
// fingerprint is cleared for the same reason it is cleared when a human accepts a
// new shape: nothing is waiting to be previewed.
func (s *Service) writeConnectorTableSet(ctx context.Context, c *model.Connector, spec map[string]any) error {
	p := s.connectorProviders().New(c.Provider)
	if p == nil {
		return httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	defer connectorpkg.CloseProvider(p)
	cs, err := parseConnSpec(c.Provider, spec)
	if err != nil {
		return err
	}
	if serr := connectorSpecAccepted(p, c.Provider, spec); serr != nil {
		return serr
	}
	cred, cerr := s.connectorCredential(ctx, c)
	if cerr != nil {
		return cerr
	}
	fingerprint, ferr := s.connectorShapeFingerprint(ctx, p, cs.plan(c.Provider), s.connectorPresentTables(ctx, p, cs, cred), cred)
	if ferr != nil {
		return fmt.Errorf("connector schema fingerprint: %w", ferr)
	}
	c.SpecJSON = mustSpecJSON(spec)
	c.SourceOwnershipKey = connectorSourceOwnershipKey(c.TenantID, c.Provider, c.TargetDatasetID, spec)
	ok, uerr := s.Store.UpdateConnector(ctx, c)
	if uerr != nil {
		if isConnectorOwnershipConflict(uerr) {
			return httperr.New(409, httperr.CodeConnectorSourceBound, "connector source is already bound to another connector in this tenant and dataset")
		}
		return uerr
	}
	if !ok {
		return httperr.New(404, 40330, errConnectorNotFound)
	}
	// The fold is written second, and its own columns are a separate statement: the
	// spec is the decision and the fold is derived from it. A failure between the two
	// leaves a binding whose stored fold describes the old table set, which the next
	// run answers with "preview me" — the safe failure, since the alternative is
	// scanning a table nobody adopted.
	if _, serr := s.Store.SetConnectorSchema(ctx, c.TenantID, c.ID, fingerprint, ""); serr != nil {
		return fmt.Errorf("connector table set schema write: %w", serr)
	}
	c.SchemaFingerprint = fingerprint
	c.SchemaPreviewFingerprint = ""
	return nil
}

// PreviewConnectorTableRetire sizes a retirement before anyone confirms it
// (doc/410 §3.4). Read-only: it counts, it does not decide.
func (s *Service) PreviewConnectorTableRetire(ctx context.Context, scopeAll bool, tenantIDs []string, id string, tables []string, actorIDs ...string) (*ConnectorTableRetirePreview, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id, actorIDs...)
	if err != nil {
		return nil, err
	}
	configured, missing, names, cerr := s.connectorRetireTargets(ctx, c, tables)
	if cerr != nil {
		return nil, cerr
	}
	live, total, lerr := s.connectorTableLiveKeys(ctx, c, configured)
	if lerr != nil {
		return nil, lerr
	}
	out := &ConnectorTableRetirePreview{Tables: make([]ConnectorTableRetireRow, 0, len(names)), LiveDocuments: total}
	for _, name := range names {
		row := ConnectorTableRetireRow{Table: name, Documents: len(live[name]), Missing: missing[name]}
		out.Documents += row.Documents
		out.Tables = append(out.Tables, row)
	}
	if gerr := guardIncrementalMassRemoval(out.Documents, total, false); gerr != nil {
		out.MassRemovalRequired = true
		out.Refusal = gerr.Error()
	}
	return out, nil
}

// RetireConnectorTables removes the named tables from the binding and retires their
// documents (doc/410 §3.4, §12 P6).
//
// The order is retirement first, spec second. A failure between the two leaves a
// binding that still reads the table with no cursor for it, which the next run
// republishes — noisy but self-healing. The other order would leave documents
// nobody will ever update again, with no binding that mentions them.
func (s *Service) RetireConnectorTables(ctx context.Context, scopeAll bool, tenantIDs []string, id string, tables []string, approved bool, actorID string) (*ConnectorTableRetireResult, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id, actorID)
	if err != nil {
		return nil, err
	}
	configured, _, names, cerr := s.connectorRetireTargets(ctx, c, tables)
	if cerr != nil {
		return nil, cerr
	}
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	cs, perr := parseConnSpec(c.Provider, spec)
	if perr != nil {
		return nil, perr
	}
	if len(cs.Tables)-len(names) <= 0 {
		return nil, httperr.BadRequest(40341, errConnectorTableRetireLast)
	}
	live, total, lerr := s.connectorTableLiveKeys(ctx, c, configured)
	if lerr != nil {
		return nil, lerr
	}
	dropping := make(map[string]struct{}, len(names))
	candidates := 0
	for _, name := range names {
		dropping[name] = struct{}{}
		candidates += len(live[name])
	}
	// The same rule the scan's own removals go through, with the confirmation the
	// caller brought: a retirement above the threshold is refused before anything is
	// written, so "refused" and "nothing changed" mean the same thing.
	if gerr := guardIncrementalMassRemoval(candidates, total, approved); gerr != nil {
		return nil, fmt.Errorf("connector table retirement refused, nothing was tombstoned: %w", gerr)
	}
	tombstoned, terr := s.retireConnectorTableSources(ctx, c, live, dropping, "connector table retired")
	if terr != nil {
		return nil, terr
	}
	next := connectorTableSetWithout(spec, dropping)
	if werr := s.writeConnectorTableSet(ctx, c, next); werr != nil {
		return nil, werr
	}
	detail, _ := json.Marshal(map[string]any{
		"tables": names, "tombstoned": tombstoned, "mass_removal_approved": approved,
	})
	s.recordConnectorAudit(ctx, c.TenantID, actorID, "connector.tables.retire", c.ID, "SUCCESS", string(detail))
	return &ConnectorTableRetireResult{Tables: names, Tombstoned: tombstoned, MassRemovalApproved: approved}, nil
}

// connectorTableShrinkWithDocuments names the tables a `PUT /connectors/:id` spec
// change would orphan while they still own live documents.
//
// The comparison only applies to a binding that already publishes several tables: a
// v1 binding has no table list to shrink, and its own "change the table" path is the
// re-key gate's business (§11.2 keeps v1 byte-for-byte). A table with no live
// documents is not returned — dropping the row of a table that never synced is a
// correction, not a retirement, and refusing it would send the operator through a
// retirement that has nothing to retire.
//
// `datasetID` is the dataset the documents actually live in. The update being
// validated may also move the binding to another dataset, and the old one is where
// these documents stay; counting in the new one would report zero and let the
// removal through, after which the retire endpoint can no longer see them.
func (s *Service) connectorTableShrinkWithDocuments(ctx context.Context, c *model.Connector, prev, next map[string]any, datasetID string) ([]connectorTableRemoval, error) {
	prevSpec, perr := parseConnSpec(c.Provider, prev)
	if perr != nil {
		return nil, nil
	}
	nextSpec, nerr := parseConnSpec(c.Provider, next)
	if nerr != nil {
		return nil, nil
	}
	kept := make(map[string]struct{}, len(nextSpec.Tables))
	for _, run := range nextSpec.plan(c.Provider) {
		if run.Table != "" {
			kept[run.Table] = struct{}{}
		}
	}
	configured := make(map[string]connectorTableRun, len(prevSpec.Tables))
	removed := make([]string, 0, len(prevSpec.Tables))
	for _, run := range prevSpec.plan(c.Provider) {
		// A v1 binding plans a single run with no table name: it has no list to shrink,
		// and its own "publish a different table" edit belongs to the re-key gate
		// (§11.2 keeps v1 byte-for-byte).
		if run.Table == "" {
			continue
		}
		configured[run.Table] = run
		if _, ok := kept[run.Table]; !ok {
			removed = append(removed, run.Table)
		}
	}
	if len(removed) == 0 {
		return nil, nil
	}
	// The live-key read keys off the connector's dataset, so a binding that is also
	// changing datasets is counted where its documents are.
	probe := *c
	probe.TargetDatasetID = datasetID
	live, _, lerr := s.connectorTableLiveKeys(ctx, &probe, configured)
	if lerr != nil {
		return nil, lerr
	}
	sort.Strings(removed)
	out := make([]connectorTableRemoval, 0, len(removed))
	for _, name := range removed {
		if n := len(live[name]); n > 0 {
			out = append(out, connectorTableRemoval{Table: name, Documents: n})
		}
	}
	return out, nil
}

// connectorTableShrinkDetail is the refusal's body: which tables, how many documents
// each still owns, and the endpoint that removes them properly. The table count comes
// first because it is what the operator acts on; the remedy is one sentence at the
// end so a log line stays readable.
func connectorTableShrinkDetail(connectorID string, removals []connectorTableRemoval) string {
	parts := make([]string, 0, len(removals))
	for _, row := range removals {
		parts = append(parts, fmt.Sprintf("%s (%d live document(s))", row.Table, row.Documents))
	}
	return strings.Join(parts, ", ") + "; POST /api/v1/connectors/" + connectorID + "/tables/retire"
}

// connectorRetireTargets resolves the request's table names against the binding.
// Every name must be one the binding publishes from: retiring a table it never had
// would be a no-op reported as an act, and the audit line would then name a decision
// nobody made.
func (s *Service) connectorRetireTargets(ctx context.Context, c *model.Connector, tables []string) (map[string]connectorTableRun, map[string]bool, []string, error) {
	if !isDatabaseProvider(c.Provider) {
		return nil, nil, nil, httperr.BadRequest(40333, errConnectorDiscoveryUnsup)
	}
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return nil, nil, nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	cs, cerr := parseConnSpec(c.Provider, spec)
	if cerr != nil {
		return nil, nil, nil, cerr
	}
	if !cs.multiTable() {
		return nil, nil, nil, httperr.BadRequest(40341, errConnectorTableRetireV1)
	}
	configured := make(map[string]connectorTableRun, len(cs.Tables))
	for _, run := range cs.plan(c.Provider) {
		if run.Table != "" {
			configured[run.Table] = run
		}
	}
	seen := make(map[string]struct{}, len(tables))
	names := make([]string, 0, len(tables))
	for _, name := range tables {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, nil, nil, httperr.BadRequest(40341, errConnectorTableNotFound)
		}
		if _, ok := configured[name]; !ok {
			return nil, nil, nil, httperr.BadRequest(40341, errConnectorTableNotConfigured+": "+name)
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, nil, nil, httperr.BadRequest(40341, errConnectorTableNotFound)
	}
	// Whether the source still has a table only changes the sentence the dialog shows;
	// a table the source lost is exactly the one an operator retires.
	missing := make(map[string]bool, len(names))
	present := s.connectorPresentForTables(ctx, c, cs)
	for _, name := range names {
		if present == nil {
			continue
		}
		if _, found := present[name]; !found {
			missing[name] = true
		}
	}
	sort.Strings(names)
	return configured, missing, names, nil
}

// connectorPresentForTables is the discovery read behind "does the source still have
// these tables", for the two endpoints that describe a retirement. An unreachable
// source answers nil — the caller then reports no table as missing rather than
// claiming one is gone on the strength of a failed read.
func (s *Service) connectorPresentForTables(ctx context.Context, c *model.Connector, cs connSpec) map[string]struct{} {
	p := s.connectorProviders().New(c.Provider)
	if p == nil {
		return nil
	}
	defer connectorpkg.CloseProvider(p)
	cred, cerr := s.connectorCredential(ctx, c)
	if cerr != nil {
		return nil
	}
	return s.connectorPresentTables(ctx, p, cs, cred)
}

// connectorTableLiveKeys groups the binding's live documents by the table that owns
// them, and returns the dataset's live document count for the guard's denominator.
//
// Newest row per source key, exactly like the table view: a key whose newest row is
// tombstoned is not live, and counting ledger rows instead would make the preview
// promise a number the retirement then contradicts.
func (s *Service) connectorTableLiveKeys(ctx context.Context, c *model.Connector, configured map[string]connectorTableRun) (map[string][]string, int, error) {
	rows, err := s.Store.ListIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID)
	if err != nil {
		return nil, 0, err
	}
	newest := make(map[string]model.IncrementalLedger, len(rows))
	for _, row := range rows {
		if prev, seen := newest[row.SourceKey]; seen && prev.Revision >= row.Revision {
			continue
		}
		newest[row.SourceKey] = row
	}
	namespace := "connector:" + c.ID + ":"
	out := make(map[string][]string, len(configured))
	total := 0
	for sourceKey, row := range newest {
		if !connectorLedgerLive(row.State) {
			continue
		}
		total++
		key := strings.TrimPrefix(sourceKey, namespace)
		if key == sourceKey {
			continue
		}
		table, ok := connectorTableOfKey(configured, key)
		if !ok {
			continue
		}
		out[table] = append(out[table], key)
	}
	for table := range out {
		sort.Strings(out[table])
	}
	return out, total, nil
}

// retireConnectorTableSources tombstones the live documents of the tables being
// retired, in pages, with the same events a scan's deletions queue (doc/306 §8.6):
// whoever publishes must learn the source is gone rather than infer it.
//
// `reason` is what the ledger row records as why the source left, so a reader can tell a
// retired table from a deleted connector without consulting the run history.
func (s *Service) retireConnectorTableSources(ctx context.Context, c *model.Connector, live map[string][]string, dropping map[string]struct{}, reason string) (int, error) {
	keys := make([]string, 0, len(live))
	for name := range dropping {
		keys = append(keys, live[name]...)
	}
	if len(keys) == 0 {
		return 0, nil
	}
	sort.Strings(keys)
	cursors := newConnectorCursors(parseConnectorCursor(c.CursorJSON), c.CursorJSON)
	scanID := id.New()
	tombstoned := 0
	var pending []repository.AppendChangeEventRequest
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		if cerr := s.commitScanPage(ctx, c, cursors, &pending); cerr != nil {
			return cerr
		}
		return nil
	}
	for _, key := range keys {
		if cerr := ctx.Err(); cerr != nil {
			return tombstoned, cerr
		}
		sourceKey := connectorSourceKey(c, key)
		row, terr := s.TombstoneIncrementalSource(ctx, c.TenantID, c.TargetDatasetID, sourceKey, reason)
		if terr != nil {
			return tombstoned, fmt.Errorf("connector table retire tombstone %s: %w", key, terr)
		}
		var ledgerRevision *int64
		if row != nil {
			revision := row.Revision
			ledgerRevision = &revision
		}
		event, eerr := s.connectorChangeEventForSource(ctx, c, scanID, sourceKey, model.ChangeOpDelete, cursors.getRevision(key), ledgerRevision, time.Now().UTC())
		if eerr != nil {
			return tombstoned, fmt.Errorf("connector table retire event %s: %w", key, eerr)
		}
		pending = append(pending, event)
		cursors.remove(key)
		tombstoned++
		if len(pending) >= connectorTableRetireBatch {
			if ferr := flush(); ferr != nil {
				return tombstoned, ferr
			}
		}
	}
	if ferr := flush(); ferr != nil {
		return tombstoned, ferr
	}
	return tombstoned, nil
}
