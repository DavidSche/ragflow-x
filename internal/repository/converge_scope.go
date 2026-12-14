package repository

// The converge pass (`service.SyncTaskProgress`) is the only thing that moves a
// source from "the engine is still parsing" to a settled ledger state, and it
// used to walk every dataset of the tenant on every pass: one engine listing per
// dataset, plus a chunk sample per completed document. At 75 datasets that is
// minutes of work per pass, and the queue only holds one pass at a time, so
// `POST /tasks/sync` answered "nothing to do" while the tenant's newest upload
// waited behind datasets that had nothing left to move.
//
// This file answers the narrowing question in one place: for a tenant, which
// datasets still have work this pass can move? Three signals, because no single
// table holds the answer (doc/409 T25, `.thinkrail/context/TASK-t25-converge-pass.md`):
//
//   - an open parse task — the upload path and the manual re-parse path both
//     create one, and the manual one never touches the ledger;
//   - a ledger row in a state the pass can still move (`parsing`, and
//     `needs_review` — which only a later successful verification clears);
//   - an unsettled change event — the verdict pass exists to close these.
//
// Everything else is the full-sweep path's business, which is why the caller
// still runs a full pass periodically: a superseded revision left to settle only
// becomes visible after its edit was published, when all three signals above are
// already quiet.

import (
	"context"
	"sort"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// ListUnsettledDatasetIDs returns the ids of the tenant's datasets that still
// have something the converge pass can move, sorted for a stable log line.
//
// Three small distinct queries rather than one UNION: each one is a different
// table with its own indexes, and a single raw statement would have to spell the
// status sets twice — a second copy of `OpenTaskStatuses()` /
// `ChangeEventOpenStatuses()` / `IncrementalUnsettledStates()` that could drift
// from the writers.
func (s *store) ListUnsettledDatasetIDs(ctx context.Context, tenantID string) ([]string, error) {
	seen := make(map[string]struct{})
	collect := func(dest interface{}, where string, args ...interface{}) error {
		var ids []string
		if err := s.WithContext(ctx).Model(dest).
			Where(where, args...).
			Where("dataset_id <> ''").
			Distinct().
			Pluck("dataset_id", &ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			seen[id] = struct{}{}
		}
		return nil
	}
	if err := collect(&model.Task{},
		"tenant_id = ? AND task_type = ? AND status IN ?",
		tenantID, model.TaskTypeParse, model.OpenTaskStatuses()); err != nil {
		return nil, err
	}
	if err := collect(&model.IncrementalLedger{},
		"tenant_id = ? AND state IN ?",
		tenantID, model.IncrementalUnsettledStates()); err != nil {
		return nil, err
	}
	if err := collect(&model.ChangeEvent{},
		"tenant_id = ? AND status IN ?",
		tenantID, model.ChangeEventOpenStatuses()); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}
