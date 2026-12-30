package service

// The workspace-wide queue read (doc/develop/344, doc/306 P0b).
//
// doc/343 gave the operator a hand and put it on the dataset page. That answers "what is
// this dataset still working on" while the operator is already there; it does not answer
// the question that comes first: *which* dataset should I open. Today the honest answer is
// "grep the reconciliation log", and the freshness board — the one workspace surface that
// exists — knows about publish state but nothing about a state that waits for a person.
//
// Three decisions shape this payload:
//
//  1. **Counts and rows are two different reads, and both are reported.** A page can
//     truncate; a count cannot. A single "items" list with a `truncated` flag would let a
//     screen print "1 dead letter" while three were waiting, which is the same lie as a
//     silent cap. So `totals` and per-dataset counts come from a GROUP BY over the whole
//     tenant, and the row list says separately whether *it* truncated.
//  2. **The default filter is `failed`, and that is the opposite of the dataset panel.**
//     On one dataset, "unfinished" is a small, readable set and the panel shows all of it.
//     Across a workspace, `pending`/`staged` are the Worker's in-flight work: they are
//     transient by construction, nobody can requeue them, and a list of them changes under
//     the reader's finger. `failed` is the only status where a person is the missing
//     ingredient — which is exactly what this surface is for. The filter is echoed back, so
//     a caller that wanted the in-flight view can ask for it and see that it got it.
//  3. **`totals` always describes the unfinished queue, whatever `status` asked for.** It is
//     the headline ("3 datasets have something waiting"), not a count of the current filter.
//     A headline that changed meaning when the filter changed would be the same class of
//     bug as a merged freshness score: the number would be right and the question wrong.
//
// Deliberately absent: requeue. The write path stays on the dataset route (doc/342), where
// the dataset scope is resolved and the event's membership in it is checked. A second write
// surface would need a second copy of that check and would let a workspace-level click
// restart a change in a dataset the caller cannot see.

import (
	"context"
	"sort"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const (
	// changeEventFeedDefaultLimit is the row budget of the workspace read. It is smaller
	// than the dataset panel's 50 because the board already prints per-dataset counts: a
	// hundred rows of dead letters is not a screen, it is a report, and a report with no
	// per-dataset section is a report nobody can act on.
	changeEventFeedDefaultLimit = 20
	// changeEventFeedDatasetLimit bounds the per-dataset section. A tenant with more
	// datasets than this has a backlog problem that one screen cannot solve, so the
	// section says it truncated instead of pretending to be complete.
	changeEventFeedDatasetLimit = 200
)

// ChangeEventQueueTotals is the workspace headline: how much is unfinished, per status.
// `datasets` counts the datasets with at least one unfinished event, not every dataset.
type ChangeEventQueueTotals struct {
	Pending  int `json:"pending"`
	Staged   int `json:"staged"`
	Failed   int `json:"failed"`
	Datasets int `json:"datasets"`
}

// ChangeEventDatasetQueue is one dataset line: what is waiting there, and for how long.
//
// `oldest_waiting_seconds` is computed here rather than in the console for the same reason
// the freshness board's `oldest_content_days` is: "one week" is a reading of a timestamp
// against a clock, and a browser with a wrong clock would turn a forgotten dead letter into
// a fresh one.
type ChangeEventDatasetQueue struct {
	DatasetID            string     `json:"dataset_id"`
	DatasetName          string     `json:"dataset_name"`
	DatasetDeleted       bool       `json:"dataset_deleted"`
	Pending              int        `json:"pending"`
	Staged               int        `json:"staged"`
	Failed               int        `json:"failed"`
	OldestObservedAt     *time.Time `json:"oldest_observed_at"`
	OldestWaitingSeconds *int64     `json:"oldest_waiting_seconds"`
}

// TenantChangeEventItem is one row plus the dataset that owns it. The row is the same
// ChangeEventSummary the dataset panel prints — one builder, so the workspace view cannot
// disagree with the dataset view about `can_requeue` or about a nil `ledger_revision`.
type TenantChangeEventItem struct {
	ChangeEventSummary
	DatasetID   string `json:"dataset_id"`
	DatasetName string `json:"dataset_name"`
}

// TenantChangeEventFeed is the payload of `GET /api/v1/change-events`.
type TenantChangeEventFeed struct {
	// Status is the request's filter, echoed verbatim — including `""`, which is *read* as
	// `failed`. Echoing the applied set instead would erase the difference between "I sent
	// nothing and got this surface's default" and "I asked for the dead letters", and the
	// two surfaces must answer the same word the same way (doc/344 §2.1).
	Status   string                    `json:"status"`
	Totals   ChangeEventQueueTotals    `json:"totals"`
	Datasets []ChangeEventDatasetQueue `json:"datasets"`
	Items    []TenantChangeEventItem   `json:"items"`
	// Truncated is about `items`, DatasetsTruncated is about `datasets`: they bound
	// different things and one boolean for both would be unable to say which one ran out.
	Truncated         bool `json:"truncated"`
	DatasetsTruncated bool `json:"datasets_truncated"`
}

// tenantChangeEventStatusesForFilter resolves the filter for the workspace read.
//
// The empty case is `failed` — see the file header. `open` stays available because it is the
// dataset panel's spelling of "nothing is finished here", and a console that shows both
// surfaces must be able to ask the same word in both places and get the set it named.
func tenantChangeEventStatusesForFilter(status string) ([]string, error) {
	if status == "" {
		return []string{model.ChangeEventFailed}, nil
	}
	return changeEventStatusesForFilter(status)
}

// GetTenantChangeEventFeed is `GET /api/v1/change-events`.
//
// Read-only and tenant-scoped: there is no dataset to resolve, because the tenant *is* the
// scope (every row carries it) and a caller cannot be shown another tenant's queue by
// construction rather than by a check.
func (s *Service) GetTenantChangeEventFeed(
	ctx context.Context, tenantID, status string, limit int, actorIDs ...string,
) (*TenantChangeEventFeed, error) {
	statuses, err := tenantChangeEventStatusesForFilter(status)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = changeEventFeedDefaultLimit
	}
	if limit > changeEventListingLimit {
		limit = changeEventListingLimit
	}
	actorID := knowledgeOpsActorID(actorIDs)
	visible := []string(nil)
	restricted := false
	if actorID != "" && !s.KnowledgeOpsScopeAll(ctx, actorID) {
		visible, restricted, err = s.visibleBusinessDatasetIDs(ctx, tenantID, actorID)
		if err != nil {
			return nil, err
		}
	}
	feed := &TenantChangeEventFeed{
		Status:   status,
		Datasets: make([]ChangeEventDatasetQueue, 0),
		Items:    make([]TenantChangeEventItem, 0, limit),
	}
	if restricted && len(visible) == 0 {
		return feed, nil
	}

	// Exact counts first: they are the part that must not be able to truncate.
	var counts []repository.ChangeEventDatasetCount
	if restricted {
		counts, err = s.Store.CountChangeEventsByDataset(ctx, tenantID, model.ChangeEventOpenStatuses(), visible...)
	} else {
		counts, err = s.Store.CountChangeEventsByDataset(ctx, tenantID, model.ChangeEventOpenStatuses())
	}
	if err != nil {
		return nil, err
	}
	feed.Datasets = make([]ChangeEventDatasetQueue, 0, len(counts))
	now := time.Now().UTC()
	byDataset := make(map[string]*ChangeEventDatasetQueue, len(counts))
	for _, count := range counts {
		row := byDataset[count.DatasetID]
		if row == nil {
			row = &ChangeEventDatasetQueue{DatasetID: count.DatasetID}
			byDataset[count.DatasetID] = row
		}
		switch count.Status {
		case model.ChangeEventPending:
			row.Pending += count.Count
			feed.Totals.Pending += count.Count
		case model.ChangeEventStaged:
			row.Staged += count.Count
			feed.Totals.Staged += count.Count
		case model.ChangeEventFailed:
			row.Failed += count.Count
			feed.Totals.Failed += count.Count
		}
		if count.OldestObservedAt != nil {
			oldest := *count.OldestObservedAt
			if row.OldestObservedAt == nil || oldest.Before(*row.OldestObservedAt) {
				row.OldestObservedAt = &oldest
			}
		}
	}

	var events []model.ChangeEvent
	if restricted {
		events, err = s.Store.ListTenantChangeEvents(ctx, tenantID, statuses, limit+1, visible...)
	} else {
		events, err = s.Store.ListTenantChangeEvents(ctx, tenantID, statuses, limit+1)
	}
	if err != nil {
		return nil, err
	}
	if len(events) > limit {
		feed.Truncated = true
		events = events[:limit]
	}
	// Every dataset this response names, in one read: the count rows and the event rows
	// overlap, and resolving them one at a time would make the cost of the screen grow with
	// the size of the backlog.
	ids := make([]string, 0, len(byDataset)+len(events))
	seen := make(map[string]bool, len(byDataset)+len(events))
	addID := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for id := range byDataset {
		addID(id)
	}
	for _, event := range events {
		addID(event.DatasetID)
	}
	links, err := s.Store.ListDatasetLinksByIDs(ctx, tenantID, ids)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(links))
	for _, link := range links {
		names[link.ID] = link.Name
	}

	for _, event := range events {
		item := TenantChangeEventItem{
			ChangeEventSummary: changeEventSummary(event),
			DatasetID:          event.DatasetID,
			DatasetName:        names[event.DatasetID],
		}
		feed.Items = append(feed.Items, item)
	}

	for id, row := range byDataset {
		if name, ok := names[id]; ok {
			row.DatasetName = name
		} else {
			// The dataset link is gone but its events are not: nothing cascades an event
			// when a dataset is deleted. Saying so is better than printing an empty name —
			// an operator who sees a nameless row will look for a naming bug, while an
			// operator who sees 「数据集已删除」 knows the dead letter has nowhere to be
			// applied and that deleting it is a P1a decision (doc/342 §3).
			row.DatasetDeleted = true
		}
		if row.OldestObservedAt != nil {
			seconds := int64(now.Sub(*row.OldestObservedAt).Seconds())
			if seconds < 0 {
				seconds = 0
			}
			row.OldestWaitingSeconds = &seconds
		}
		feed.Datasets = append(feed.Datasets, *row)
	}
	feed.Totals.Datasets = len(feed.Datasets)
	// Worst first: dead letters before in-flight work, more before fewer, and older before
	// newer. The last key is the tiebreak that makes the order stable across two calls, so a
	// screen that refreshes does not shuffle rows that did not change.
	sort.SliceStable(feed.Datasets, func(i, j int) bool {
		a, b := feed.Datasets[i], feed.Datasets[j]
		if a.Failed != b.Failed {
			return a.Failed > b.Failed
		}
		if a.Pending+a.Staged != b.Pending+b.Staged {
			return a.Pending+a.Staged > b.Pending+b.Staged
		}
		if a.OldestWaitingSeconds != nil && b.OldestWaitingSeconds != nil && *a.OldestWaitingSeconds != *b.OldestWaitingSeconds {
			return *a.OldestWaitingSeconds > *b.OldestWaitingSeconds
		}
		return a.DatasetID < b.DatasetID
	})
	if len(feed.Datasets) > changeEventFeedDatasetLimit {
		feed.Datasets = feed.Datasets[:changeEventFeedDatasetLimit]
		feed.DatasetsTruncated = true
	}
	return feed, nil
}
