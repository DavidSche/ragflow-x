package service

// Closing the unfinished change events of a dataset that is going away.
//
// The envelope is durable on purpose (doc/306 §5.2): an event records "the source said
// something changed" and survives long after the publication it intended. Deleting a
// dataset is the one case where that intent becomes moot for *every* open event at once —
// there is no library left to publish into, so a row that stays `pending`/`staged`/`failed`
// can never be requeued and can never be read as anything but a work item.
//
// It is also the row an operator sees first: the workspace queue is ordered newest first
// and `GET /api/v1/change-events` only lists open events, so a single survivor here makes
// `GET /api/v1/datasets/{id}/change-events` answer `404 dataset not found` for a row the
// queue just handed out. That is how it was found — on 151 on 2026-12-08, read as an engine
// problem for two rounds because the 404 looked like the upstream refusing the id.
//
// So the two paths that drop a dataset link close its open events first. Both, not one:
// the dataset route and the external-resource reconciler each delete links, and "we fixed
// it in the other one" is how the second copy survives.

import (
	"context"
	"log/slog"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const (
	// datasetDismissBatch is the page size used to walk a dataset's open events. One
	// dataset normally holds a handful; the bound exists for the scan that discovered a
	// few hundred at once, not because the queue is expected to be long.
	datasetDismissBatch = 200
	// datasetDismissMaxPages caps the walk at 5 000 events per dataset. Reaching the cap
	// is logged rather than silently accepted: at that point "the delete left work items
	// behind" is a fact an operator should see, even though the delete itself succeeded.
	datasetDismissMaxPages = 25
	// orphanDismissSweepLimit bounds the tenant-wide read the reconciler's sweep starts
	// from. It is one page on purpose: the sweep is a repair for a handful of survivors,
	// and a tenant with more open events than this has them answered by the queue itself.
	orphanDismissSweepLimit = 500
)

// dismissChangeEventsOfDatasetsWithoutLinks closes open events whose dataset has no local
// shadow left at all.
//
// The two delete paths above are the ones that happen *now*; this is the sweep for the rows
// an earlier round left behind — a link dropped before the dismissal existed, or by a
// deployment that wronged the engine (the 2026-12-08 repo→v1.1.0 repoint, where 33 links
// pointed at an engine that had never heard of them). Without it those rows are permanent:
// nothing lists a row with no dataset to scope it to, no worker can publish into a dataset
// that is gone, and `GET /api/v1/change-events` keeps handing out the id it truncates every
// per-dataset read to `404 dataset not found`.
//
// Runs from the reconciler, which is the only caller allowed to decide that a dataset has
// left. It never invents a dismissal for a dataset that has a link: those events are work.
func (s *Service) dismissChangeEventsOfDatasetsWithoutLinks(ctx context.Context, tenantID string) error {
	if tenantID == "" {
		return nil
	}
	events, err := s.Store.ListOpenChangeEventsByTenant(ctx, tenantID, orphanDismissSweepLimit)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}
	// One query for the whole page: asking per event would turn a repair into N round
	// trips, and a page of open events is a handful of distinct datasets at most.
	datasetIDs := make([]string, 0, len(events))
	seen := make(map[string]struct{}, len(events))
	for _, event := range events {
		if event.DatasetID == "" {
			continue
		}
		if _, done := seen[event.DatasetID]; done {
			continue
		}
		seen[event.DatasetID] = struct{}{}
		datasetIDs = append(datasetIDs, event.DatasetID)
	}
	if len(datasetIDs) == 0 {
		return nil
	}
	links, err := s.Store.ListDatasetLinksByIDs(ctx, tenantID, datasetIDs)
	if err != nil {
		return err
	}
	live := make(map[string]struct{}, len(links))
	for _, link := range links {
		live[link.ID] = struct{}{}
	}
	for _, datasetID := range datasetIDs {
		if _, found := live[datasetID]; found {
			continue
		}
		slog.Info("closing change events of a dataset with no shadow left",
			"tenant_id", tenantID, "dataset_id", datasetID)
		if err := s.dismissDatasetChangeEvents(ctx, tenantID, datasetID); err != nil {
			return err
		}
	}
	return nil
}

// dismissDatasetChangeEvents closes every unfinished change event of one dataset,
// recording `dismissed` as the reason (the closed set's word for "an operator closed it").
//
// The events are closed, never deleted: the audit trail of what the source said is not a
// side effect of removing the library. A terminal row holds no dedupe key and no stream
// slot, so nothing downstream can pick it up again.
//
// Idempotent, and deliberately tolerant of a row that refuses to move: `IgnoreOpenChangeEvent`
// is a CAS on "still open", so a concurrent worker finishing the same event wins or loses
// without an error here, and a broken row that stays open is reported instead of being
// retried forever.
func (s *Service) dismissDatasetChangeEvents(ctx context.Context, tenantID, datasetID string) error {
	return s.dismissDatasetChangeEventsWithStore(ctx, s.Store, tenantID, datasetID)
}

// dismissDatasetChangeEventsWithStore is the transaction-aware variant used by
// dataset deletion: closing the open events commits or rolls back with the
// link removal and the DataScope generation bump.
func (s *Service) dismissDatasetChangeEventsWithStore(ctx context.Context, st repository.Store, tenantID, datasetID string) error {
	if tenantID == "" || datasetID == "" {
		return nil
	}
	now := time.Now().UTC()
	if s.dataScopeNow != nil {
		now = s.dataScopeNow().UTC()
	}
	seen := make(map[string]struct{}, datasetDismissBatch)
	for page := 0; page < datasetDismissMaxPages; page++ {
		events, err := st.ListChangeEvents(ctx, tenantID, datasetID, model.ChangeEventOpenStatuses(), datasetDismissBatch)
		if err != nil {
			return err
		}
		closed := 0
		for _, event := range events {
			if _, done := seen[event.ID]; done {
				continue
			}
			seen[event.ID] = struct{}{}
			if _, err := st.IgnoreOpenChangeEvent(ctx, tenantID, event.ID, model.ChangeIgnoredDismissed, now); err != nil {
				return err
			}
			closed++
		}
		if len(events) < datasetDismissBatch || closed == 0 {
			return nil
		}
	}
	slog.Warn("dataset change events still open after the dismissal cap",
		"tenant_id", tenantID, "dataset_id", datasetID, "closed", len(seen), "cap", datasetDismissMaxPages*datasetDismissBatch)
	return nil
}
