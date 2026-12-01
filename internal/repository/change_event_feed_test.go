package repository

// The workspace queue read's two halves (doc/develop/344): the exact per-dataset counts and
// the dataset-less page. What is pinned here is that a count cannot be truncated and that
// the oldest timestamp survives the aggregate — the second one is a dialect trap, not a
// style choice: `MIN(observed_at)` has no declared type, so Postgres returns a time.Time and
// SQLite a string.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func (scope changeEventScope) forDataset(datasetID string) changeEventScope {
	scope.dataset = datasetID
	return scope
}

func TestCountChangeEventsByDatasetKeepsTheOldestOnEachRow(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	scope := newChangeEventScope()

	newer := newChangeEventScope().request(model.ChangeOpUpsert, "sha-newer", "logical-newer")
	newer.ObservedAt = base.Add(2 * time.Hour)
	newer.Now = newer.ObservedAt
	if _, err := s.AppendChangeEvent(ctx, newer); err != nil {
		t.Fatalf("append newer: %v", err)
	}
	older := newChangeEventScope().request(model.ChangeOpUpsert, "sha-older", "logical-older")
	older.ObservedAt = base
	older.Now = base
	if _, err := s.AppendChangeEvent(ctx, older); err != nil {
		t.Fatalf("append older: %v", err)
	}
	sibling := newChangeEventScope().forDataset("dataset-2").request(model.ChangeOpUpsert, "sha-sibling", "logical-sibling")
	sibling.ObservedAt = base.Add(time.Hour)
	sibling.Now = sibling.ObservedAt
	if _, err := s.AppendChangeEvent(ctx, sibling); err != nil {
		t.Fatalf("append sibling: %v", err)
	}

	counts, err := s.CountChangeEventsByDataset(ctx, scope.tenant, model.ChangeEventOpenStatuses())
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if len(counts) != 2 {
		t.Fatalf("counts = %+v, want one row per (dataset, status)", counts)
	}
	for _, count := range counts {
		if count.Count != 2 && count.DatasetID == scope.dataset {
			t.Fatalf("dataset-1 count = %d, want 2", count.Count)
		}
		if count.OldestObservedAt == nil {
			t.Fatalf("count %+v carries no oldest timestamp: the aggregate lost its type", count)
		}
		switch count.DatasetID {
		case scope.dataset:
			if !count.OldestObservedAt.Equal(base) {
				t.Fatalf("dataset-1 oldest = %v, want the older of the two observations (%v)", *count.OldestObservedAt, base)
			}
		case "dataset-2":
			if !count.OldestObservedAt.Equal(base.Add(time.Hour)) {
				t.Fatalf("dataset-2 oldest = %v, want %v", *count.OldestObservedAt, base.Add(time.Hour))
			}
		}
	}
}

// TestParseAggregateTimeAcceptsBothDriverShapes is the dialect half of the test above: the
// SQLite path is exercised by the store test, the Postgres path can only be exercised here
// because CI runs this suite without a Postgres instance.
func TestParseAggregateTimeAcceptsBothDriverShapes(t *testing.T) {
	want := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		value any
		ok    bool
	}{
		{"postgres returns the column type", want, true},
		{"sqlite text with offset", "2026-12-01 10:00:00+00:00", true},
		{"sqlite text with sub-second digits", "2026-12-01 10:00:00.123456+00:00", true},
		{"rfc3339", "2026-12-01T10:00:00Z", true},
		{"driver []byte", []byte("2026-12-01 10:00:00+00:00"), true},
		{"null group", nil, false},
		{"unrecognised text is refused, not guessed", "yesterday", false},
	}
	for _, tc := range cases {
		parsed, ok := parseAggregateTime(tc.value)
		if ok != tc.ok {
			t.Fatalf("%s: ok = %v, want %v", tc.name, ok, tc.ok)
		}
		if !tc.ok {
			continue
		}
		if parsed.Location() != time.UTC {
			t.Fatalf("%s: location = %v, want UTC (a duration computed from a local time is wrong twice a year)", tc.name, parsed.Location())
		}
		if !parsed.Truncate(time.Second).Equal(want) {
			t.Fatalf("%s: parsed = %v, want %v", tc.name, parsed, want)
		}
	}
}

func TestListTenantChangeEventsSkipsTheDatasetPredicate(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	for _, datasetID := range []string{"dataset-1", "dataset-2"} {
		if _, err := s.AppendChangeEvent(ctx, scope.forDataset(datasetID).request(model.ChangeOpUpsert, "sha-"+datasetID, "logical-"+datasetID)); err != nil {
			t.Fatalf("append %s: %v", datasetID, err)
		}
	}

	all, err := s.ListTenantChangeEvents(ctx, scope.tenant, nil, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("tenant read = %d events, want both datasets' events", len(all))
	}
	open, err := s.ListTenantChangeEvents(ctx, scope.tenant, []string{model.ChangeEventFailed}, 10)
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if len(open) != 0 {
		t.Fatalf("failed read = %d events, want none (both rows are pending)", len(open))
	}
	other, err := s.ListTenantChangeEvents(ctx, "tenant-other", nil, 10)
	if err != nil {
		t.Fatalf("list other tenant: %v", err)
	}
	if len(other) != 0 {
		t.Fatalf("other tenant read = %d events, want none", len(other))
	}
}

func TestListDatasetLinksByIDsIsOneReadAndTreatsEmptyAsNothing(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	for _, id := range []string{"dataset-1", "dataset-2"} {
		if err := s.CreateDatasetLink(ctx, &model.DatasetLink{
			ID: id, TenantID: "tenant-1", RAGFlowDatasetID: "engine-" + id, Name: "name-" + id,
		}); err != nil {
			t.Fatalf("seed link %s: %v", id, err)
		}
	}

	links, err := s.ListDatasetLinksByIDs(ctx, "tenant-1", []string{"dataset-1", "dataset-gone"})
	if err != nil {
		t.Fatalf("links: %v", err)
	}
	if len(links) != 1 || links[0].Name != "name-dataset-1" {
		t.Fatalf("links = %+v, want only the one that exists (a missing id is absent, not an error)", links)
	}

	empty, err := s.ListDatasetLinksByIDs(ctx, "tenant-1", nil)
	if err != nil {
		t.Fatalf("empty ids: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty id list = %+v, want nothing: \"nothing to resolve\" must never mean \"everything\"", empty)
	}
}
