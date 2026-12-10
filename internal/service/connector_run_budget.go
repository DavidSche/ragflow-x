package service

import (
	"context"
	"encoding/json"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// Budget and fairness for a multi-table run (doc/410 §5.6).
//
// The budget is a *publish* budget, not a read budget: it counts the documents this
// run put into the dataset (`added` + `changed`, a re-publish after a re-key
// included) and not the rows it looked at. A table of ten million rows that changed
// nothing costs nothing, which is what makes "scan the whole database every hour"
// affordable; a table whose every row is new costs its own size, which is what makes
// an unbounded run dangerous.
//
// When the budget is spent, the tables that have not started are marked `deferred`
// and the run `partial`. The alternative — cutting the current table in half — would
// need a resume token stored in the cursor, and the cursor is a key set: a token in
// it would sit in the deletion difference as a phantom document and withhold every
// deletion for that table (doc/410 §4.5). A table boundary is the only safe place to
// stop, so one very large table overshoots the budget and the run reports it.

// connectorRunBudget resolves the upload budget for one run. The zero case is
// handled where every other connector knob's is (SetConnectorConfig falls back to
// the 50000 default), so "unset" stays unset rather than becoming an unbounded run.
func (s *Service) connectorRunBudget() int {
	cfg, _ := s.connectorSettings()
	return cfg.MaxDocsPerRun
}

// connectorBacklogTables is the set of tables the previous run left unfinished —
// `deferred` (budget) or `missing` (gone from the source) — read from its
// detail_json. Those come first in this run, so a database that never fits one run
// still gets read end to end over several runs instead of re-reading the same head
// forever (doc/410 §5.6).
//
// It reads at most a few run rows and returns an empty set for every failure: the
// ordering is an optimization, and a run that cannot find the previous one must
// still scan.
func (s *Service) connectorBacklogTables(ctx context.Context, c *model.Connector) map[string]struct{} {
	out := map[string]struct{}{}
	runs, _, err := s.Store.ListConnectorRunsForScope(ctx, false, []string{c.TenantID}, c.ID, 1, 5)
	if err != nil {
		return out
	}
	for _, run := range runs {
		switch run.Status {
		case model.ConnectorRunStatusSucceeded, model.ConnectorRunStatusPartial, model.ConnectorRunStatusFailed:
		default:
			continue
		}
		if run.DetailJSON == "" || run.DetailJSON == "{}" {
			continue
		}
		var detail struct {
			Tables []connectorTableRunStats `json:"tables"`
		}
		if json.Unmarshal([]byte(run.DetailJSON), &detail) != nil {
			return out
		}
		for _, row := range detail.Tables {
			if row.Table == "" {
				continue
			}
			if row.Status == connectorTableDeferred || row.Status == connectorTableMissing {
				out[row.Table] = struct{}{}
			}
		}
		return out
	}
	return out
}

// connectorRunTableOrder is the plan's schedule order: tables the previous run did
// not finish first, everything else in the spec's own order (doc/410 §10.2 — the
// spec order is the schedule, and sorting by name would make "which table got the
// budget" a question about spelling).
//
// Pure on purpose: the fairness rule is the part that decides what a run can reach,
// so it is testable without a database, a provider or a clock.
func connectorRunTableOrder(plan []connectorTableRun, backlog map[string]struct{}) []connectorTableRun {
	if len(backlog) == 0 || len(plan) < 2 {
		return plan
	}
	out := make([]connectorTableRun, 0, len(plan))
	for _, run := range plan {
		if _, behind := backlog[run.Table]; behind {
			out = append(out, run)
		}
	}
	for _, run := range plan {
		if _, behind := backlog[run.Table]; !behind {
			out = append(out, run)
		}
	}
	return out
}

// connectorTablesWithStatus counts the tables a run reported as `status`, so the
// detail can say why the run is short (`deferred`) or why it read nothing at all
// (`missing`) without the reader diffing two lists.
func connectorTablesWithStatus(rows []connectorTableRunStats, status string) int {
	n := 0
	for _, row := range rows {
		if row.Status == status {
			n++
		}
	}
	return n
}
