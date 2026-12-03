package model

import (
	"testing"
	"time"
)

// TestRestoreBlockerNamesTheThreeRefusals pins the closed set: a client renders one
// sentence per value, so an empty string has to mean "go ahead" and nothing else.
func TestRestoreBlockerNamesTheThreeRefusals(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Second)
	future := now.Add(time.Second)
	cases := []struct {
		name  string
		state string
		purge *time.Time
		want  string
	}{
		{"tombstone inside its window can be restored", IncrementalStateTombstone, &future, ""},
		{"tombstone whose window closed cannot", IncrementalStateTombstone, &past, IncrementalRestoreBlockedWindowClosed},
		{"tombstone exactly at its deadline counts as closed", IncrementalStateTombstone, &now, IncrementalRestoreBlockedWindowClosed},
		{"tombstone with no deadline can be restored", IncrementalStateTombstone, nil, ""},
		{"deleted is terminal, not a tombstone", IncrementalStateDeleted, nil, IncrementalRestoreBlockedPurged},
		{"deteled still reports purged even with a deadline", IncrementalStateDeleted, &future, IncrementalRestoreBlockedPurged},
		{"active has nothing to restore", IncrementalStateActive, nil, IncrementalRestoreBlockedNotTombstone},
		{"parsing has nothing to restore", IncrementalStateParsing, nil, IncrementalRestoreBlockedNotTombstone},
		{"needs_review is live, not removed", IncrementalStateNeedsReview, nil, IncrementalRestoreBlockedNotTombstone},
		{"replaced belongs to an older revision", IncrementalStateReplaced, nil, IncrementalRestoreBlockedNotTombstone},
		{"failed was never online", IncrementalStateFailed, nil, IncrementalRestoreBlockedNotTombstone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := IncrementalLedger{State: tc.state, PurgeAfterAt: tc.purge}
			if got := row.RestoreBlocker(now); got != tc.want {
				t.Fatalf("RestoreBlocker(%s, purge=%v) = %q, want %q", tc.state, tc.purge, got, tc.want)
			}
		})
	}
}
