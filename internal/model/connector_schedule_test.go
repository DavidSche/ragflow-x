package model

// The lag alert compares a binding's proof age against its own cadence, so the cadence
// mapping is the alert's actual threshold: getting `daily` wrong by a factor of 60 (treating
// the minute-of-day as minutes) would mute every daily source, and mapping `manual` to a
// number would make every on-demand source perpetually late.

import (
	"testing"
	"time"
)

func TestConnectorScheduleCadence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  string
		value int
		want  time.Duration
		ok    bool
	}{
		{"interval is minutes", ConnectorScheduleInterval, 5, 5 * time.Minute, true},
		{"interval honours the value", ConnectorScheduleInterval, 180, 3 * time.Hour, true},
		{"daily is a day, not a minute-of-day", ConnectorScheduleDaily, 1439, 24 * time.Hour, true},
		{"manual has no cadence", ConnectorScheduleManual, 0, 0, false},
		{"an interval of zero has no cadence", ConnectorScheduleInterval, 0, 0, false},
		{"an unknown kind has no cadence", "on_demand", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ConnectorScheduleCadence(tc.kind, tc.value)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("ConnectorScheduleCadence(%q, %d) = %s/%v, want %s/%v", tc.kind, tc.value, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestSnapshotStatusesCoversEveryStatusTheScanWrites keeps the closed set honest from the
// other side: a status the scan can produce but the metric does not publish would let a
// binding whose newest run failed read as a binding with no newest run.
func TestSnapshotStatusesCoversEveryStatusTheScanWrites(t *testing.T) {
	statuses := SnapshotStatuses()
	if len(statuses) != 4 {
		t.Fatalf("SnapshotStatuses() = %v, want the four closed states", statuses)
	}
	seen := map[string]bool{}
	for _, status := range statuses {
		if seen[status] {
			t.Fatalf("duplicate status %q in %v", status, statuses)
		}
		seen[status] = true
	}
	for _, want := range []string{SnapshotStatusRunning, SnapshotStatusComplete, SnapshotStatusFailed, SnapshotStatusAborted} {
		if !seen[want] {
			t.Fatalf("%q missing from SnapshotStatuses(): %v", want, statuses)
		}
	}
}
