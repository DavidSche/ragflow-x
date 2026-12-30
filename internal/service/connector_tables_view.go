package service

// The connector detail page's table view (doc/410 §8.4, §9.4).
//
// One endpoint answers the three questions an operator has about a binding that
// manages a database: which tables does it publish from (configured), which tables
// does the source have that it does not publish from (pending_new), and which tables
// does it publish from that the source no longer has (missing). The middle question
// is the one that costs money — a new table in a production schema is data nobody can
// find — and the last one is the one that costs trust, because the documents of a
// dropped table are still in the dataset and nobody was told.
//
// Nothing here acts. `pending_new` is not "will be synced next run" and `missing` is
// not "will be deleted": a removed table freezes, and adopting a new one is an
// explicit edit (doc/410 §3.4). The counts exist so an operator can see the drift
// before deciding; the decision is a separate, audited act.

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

const (
	// connectorTableDriftNone is a table the binding publishes from and the source
	// still has. A table the source lost is not an `items` row at all: it moves to the
	// overview's `missing` list, so there is no second drift value to name here.
	connectorTableDriftNone = "none"
)

// ConnectorTableEntry is one table of a binding's source with the binding-side facts
// folded in (doc/410 §8.4). The discovery fields are the provider's answer; the rest
// are the service's, which is why the two are composed here rather than in the
// provider.
type ConnectorTableEntry struct {
	Name          string                    `json:"name"`
	Kind          string                    `json:"kind"`
	EstimatedRows int64                     `json:"estimated_rows,omitempty"`
	PrimaryKey    []string                  `json:"primary_key,omitempty"`
	UniqueKeys    [][]string                `json:"unique_keys,omitempty"`
	Columns       []connectorpkg.ColumnInfo `json:"columns"`
	// Configured means the binding's spec publishes from this table.
	Configured bool `json:"configured"`
	// Drift is `none` or `table_missing` (doc/410 §8.4). Structural drift is not
	// reported here: it is one fingerprint for the whole binding this release, so a
	// per-table `schema_changed` would have to guess which table moved.
	Drift string `json:"drift"`
	// Docs is how many live documents this table currently owns. It is the number the
	// "offline this table" confirmation will show, so it is read from the ledger and
	// not estimated.
	Docs int `json:"docs"`
	// LastRun is this table's row from the binding's latest run, absent when no run
	// has reported on it yet.
	LastRun *connectorTableRunStats `json:"last_run,omitempty"`
}

// ConnectorTableGone is a configured table the source no longer has (doc/410 §3.4).
type ConnectorTableGone struct {
	Table   string                  `json:"table"`
	Docs    int                     `json:"docs"`
	LastRun *connectorTableRunStats `json:"last_run,omitempty"`
}

// ConnectorTableOverview is the payload of GET /api/v1/connectors/{id}/tables.
type ConnectorTableOverview struct {
	// Items keeps its name from the pre-multi-table endpoint (doc/409 T06): the
	// fields are additive and an existing reader keeps working (doc/410 §8.4).
	Items []ConnectorTableEntry `json:"items"`
	// Missing lists the configured tables the source does not have. Their documents
	// stay; nothing is scanned, and no deletion is inferred from the absence.
	Missing []ConnectorTableGone `json:"missing"`
	// PendingNew names the source's tables the binding does not publish from.
	PendingNew []string `json:"pending_new"`
}

// ConnectorTablesOverview composes the three lists (doc/410 §8.4). Discovery failure
// keeps the endpoint's existing contract: an unreachable source is a 502, an
// undiscoverable provider a 400 — this is a read of the source, so it fails the same
// way the wizard's list does.
func (s *Service) ConnectorTablesOverview(ctx context.Context, scopeAll bool, tenantIDs []string, id string, actorIDs ...string) (*ConnectorTableOverview, error) {
	c, err := s.GetConnectorForScope(ctx, scopeAll, tenantIDs, id, actorIDs...)
	if err != nil {
		return nil, err
	}
	tables, err := s.connectorListTables(ctx, c)
	if err != nil {
		return nil, err
	}
	out := &ConnectorTableOverview{
		Items:      make([]ConnectorTableEntry, 0, len(tables)),
		Missing:    []ConnectorTableGone{},
		PendingNew: []string{},
	}
	// A provider without table identity (REST, filesystem) has exactly one source and
	// no notion of "a table it does not publish from": every table it reports is what
	// the binding reads. That keeps this endpoint's answer honest for them instead of
	// marking their single source `pending_new`.
	database := isDatabaseProvider(c.Provider)
	spec, serr := parseConnectorSpec(c.SpecJSON)
	if serr != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+serr.Error())
	}
	configured := map[string]connectorTableRun{}
	if database {
		cs, cerr := parseConnSpec(c.Provider, spec)
		if cerr != nil {
			return nil, cerr
		}
		if cs.multiTable() {
			for _, run := range cs.plan(c.Provider) {
				if run.Table != "" {
					configured[run.Table] = run
				}
			}
		} else if table := strings.TrimSpace(specStringValue(spec, "table")); table != "" {
			// A v1 binding publishes one table under keys that carry no table segment, so
			// its prefix is empty: it owns every key of the binding. Reported that way
			// rather than as "no configured tables", which would read as a binding that
			// publishes from nowhere.
			configured[table] = connectorTableRun{Table: table}
		}
	}
	docs, derr := s.connectorTableDocCounts(ctx, c, configured)
	if derr != nil {
		return nil, derr
	}
	lastRun := s.connectorLastRunTables(ctx, c)
	seen := make(map[string]struct{}, len(tables))
	for _, table := range tables {
		seen[table.Name] = struct{}{}
		_, isConfigured := configured[table.Name]
		if !database {
			isConfigured = true
		}
		entry := ConnectorTableEntry{
			Name:          table.Name,
			Kind:          table.Kind,
			EstimatedRows: table.EstimatedRows,
			PrimaryKey:    table.PrimaryKey,
			UniqueKeys:    table.UniqueKeys,
			Columns:       table.Columns,
			Configured:    isConfigured,
			Drift:         connectorTableDriftNone,
			Docs:          docs[table.Name],
			LastRun:       lastRun[table.Name],
		}
		out.Items = append(out.Items, entry)
		if database && !isConfigured {
			out.PendingNew = append(out.PendingNew, table.Name)
		}
	}
	// A configured table discovery did not return is gone. Reported with its document
	// count because that is the cost of taking it offline, and with its last run so the
	// panel can say when it was last read (doc/410 §3.4).
	for _, run := range sortedTableRuns(configured) {
		if _, found := seen[run.Table]; found {
			continue
		}
		out.Missing = append(out.Missing, ConnectorTableGone{
			Table:   run.Table,
			Docs:    docs[run.Table],
			LastRun: lastRun[run.Table],
		})
	}
	return out, nil
}

// sortedTableRuns gives the missing list a stable order: the spec's own, so the panel
// does not reshuffle between two reads of the same state.
func sortedTableRuns(configured map[string]connectorTableRun) []connectorTableRun {
	names := make([]string, 0, len(configured))
	for name := range configured {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]connectorTableRun, 0, len(names))
	for _, name := range names {
		out = append(out, configured[name])
	}
	return out
}

// connectorTableDocCounts answers "how many live documents does each table own",
// from one ledger read (doc/410 §8.4). The newest revision per key decides, exactly
// as the retirement and the freshness view decide it: a key whose newest revision is
// retired owns nothing, whatever older rows say.
func (s *Service) connectorTableDocCounts(ctx context.Context, c *model.Connector, configured map[string]connectorTableRun) (map[string]int, error) {
	out := make(map[string]int, len(configured))
	if len(configured) == 0 {
		return out, nil
	}
	rows, err := s.Store.ListIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID)
	if err != nil {
		return nil, err
	}
	newest := make(map[string]model.IncrementalLedger, len(rows))
	for _, row := range rows {
		if prev, seen := newest[row.SourceKey]; seen && prev.Revision >= row.Revision {
			continue
		}
		newest[row.SourceKey] = row
	}
	namespace := "connector:" + c.ID + ":"
	for sourceKey, row := range newest {
		if !connectorLedgerLive(row.State) {
			continue
		}
		key := strings.TrimPrefix(sourceKey, namespace)
		if key == sourceKey {
			// Another binding's row in the same dataset: not this table's document.
			continue
		}
		table, ok := connectorTableOfKey(configured, key)
		if !ok {
			continue
		}
		out[table]++
	}
	return out, nil
}

// connectorTableOfKey attributes one provider key to the table whose prefix owns it.
// The longest matching prefix wins, which is what makes `public.orders` win over a
// `public` table of the same name; a v1 binding has the empty prefix and owns
// everything, which is the truth about keys that carry no table.
func connectorTableOfKey(configured map[string]connectorTableRun, key string) (string, bool) {
	best, bestPrefix := "", ""
	for name, run := range configured {
		prefix := run.Prefix
		if prefix != "" && !strings.HasPrefix(key, prefix) {
			continue
		}
		if prefix == "" {
			continue
		}
		if len(prefix) > len(bestPrefix) {
			best, bestPrefix = name, prefix
		}
	}
	if best != "" {
		return best, true
	}
	// No table-scoped prefix matched: a v1 key (or a key of a table this spec no longer
	// has). Attribute it to the binding's only table when there is exactly one, and to
	// nothing when the answer would be a guess.
	for name, run := range configured {
		if run.Prefix == "" {
			return name, true
		}
	}
	return "", false
}

// connectorLastRunTables is the per-table block of the binding's latest run that
// reported one (doc/410 §4.7). Absent for a binding that never ran; a table missing
// from the map is a table the last run did not mention.
func (s *Service) connectorLastRunTables(ctx context.Context, c *model.Connector) map[string]*connectorTableRunStats {
	runs, _, err := s.Store.ListConnectorRunsForScope(ctx, false, []string{c.TenantID}, c.ID, 1, 5)
	if err != nil {
		return nil
	}
	for _, run := range runs {
		if run.DetailJSON == "" || run.DetailJSON == "{}" {
			continue
		}
		var detail struct {
			Tables []connectorTableRunStats `json:"tables"`
		}
		if json.Unmarshal([]byte(run.DetailJSON), &detail) != nil || len(detail.Tables) == 0 {
			continue
		}
		out := make(map[string]*connectorTableRunStats, len(detail.Tables))
		for i := range detail.Tables {
			row := detail.Tables[i]
			if row.Table == "" {
				continue
			}
			out[row.Table] = &row
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}
