package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// doc/306 P0a's three freshness dimensions are decision rules, not formatting.
// Each test below is paired with the state it could be confused with, because a
// rule that only has a positive case cannot fail: `unknown` returning `unknown`
// for every input would pass a table of unknowns.

func at(hour int) *time.Time {
	value := time.Date(2026, 3, 1, hour, 0, 0, 0, time.UTC)
	return &value
}

var freshnessNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func TestSyncHealthCoversItsClosedSet(t *testing.T) {
	cases := []struct {
		name  string
		input syncHealthInput
		want  string
	}{
		{
			name:  "no binding at all is unknown, not healthy",
			input: syncHealthInput{Now: freshnessNow},
			want:  model.SyncHealthUnknown,
		},
		{
			name: "disabled binding is not a pipeline",
			input: syncHealthInput{Now: freshnessNow, Bindings: []syncHealthBindingInput{
				{Enabled: false, Status: "idle", LastRunAt: at(6)},
			}},
			want: model.SyncHealthUnknown,
		},
		{
			name: "enabled binding that never ran is unknown",
			input: syncHealthInput{Now: freshnessNow, Bindings: []syncHealthBindingInput{
				{Enabled: true, Status: "idle"},
			}},
			want: model.SyncHealthUnknown,
		},
		{
			name: "ran when due is healthy",
			input: syncHealthInput{Now: freshnessNow, Bindings: []syncHealthBindingInput{
				{Enabled: true, Status: "idle", LastRunAt: at(6), LastRunStatus: "succeeded", NextDueAt: at(18)},
			}},
			want: model.SyncHealthHealthy,
		},
		{
			name: "past the next due time is delayed",
			input: syncHealthInput{Now: freshnessNow, Bindings: []syncHealthBindingInput{
				{Enabled: true, Status: "idle", LastRunAt: at(1), LastRunStatus: "succeeded", NextDueAt: at(6)},
			}},
			want: model.SyncHealthDelayed,
		},
		{
			name: "a degraded binding is failed even if it is not overdue",
			input: syncHealthInput{Now: freshnessNow, Bindings: []syncHealthBindingInput{
				{Enabled: true, Status: "degraded", LastRunAt: at(11), LastRunStatus: "failed", NextDueAt: at(20)},
			}},
			want: model.SyncHealthFailed,
		},
		{
			name: "one dead source outranks four healthy ones",
			input: syncHealthInput{Now: freshnessNow, Bindings: []syncHealthBindingInput{
				{Enabled: true, Status: "idle", LastRunAt: at(11), LastRunStatus: "succeeded", NextDueAt: at(20)},
				{Enabled: true, Status: "idle", LastRunAt: at(11), LastRunStatus: "succeeded", NextDueAt: at(20)},
				{Enabled: true, Status: "idle", LastRunAt: at(11), LastRunStatus: "succeeded", NextDueAt: at(20)},
				{Enabled: true, Status: "idle", LastRunAt: at(11), LastRunStatus: "failed", NextDueAt: at(20)},
			}},
			want: model.SyncHealthFailed,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := evaluateSyncHealth(tc.input)
			if got != tc.want {
				t.Fatalf("state = %q, want %q (reason: %s)", got, tc.want, reason)
			}
			if strings.TrimSpace(reason) == "" {
				t.Fatal("every state must carry the sentence that explains it")
			}
		})
	}
}

// A connector with no schedule has no next due time, and "no next due time" must not be
// spelled as the zero time in a pointer.
//
// The drill reported all five freshly scanned pg sources as `delayed`, and this is why:
// `ConnectorScheduleRunAfter` answers the zero time for `schedule_kind=manual` (there is
// no next run to name), the caller stored `&due`, and `now.After(0001-01-01)` is true for
// every clock. A manual connector can be stale — `last_run_at` says how stale — but it can
// never be *overdue*, because nothing was ever scheduled.
func TestManualConnectorIsNotOverdue(t *testing.T) {
	manual := nextDueOrNil(time.Time{})
	if manual != nil {
		t.Fatalf("a manual connector's next due time = %v, want nil", *manual)
	}
	// The control keeps the helper from being "always nil": a scheduled connector's
	// due time has to survive as a pointer, or every interval connector reads healthy
	// forever and the delayed state becomes unreachable.
	scheduled := nextDueOrNil(freshnessNow)
	if scheduled == nil || !scheduled.Equal(freshnessNow) {
		t.Fatalf("a scheduled connector's due time was dropped: %v", scheduled)
	}
	// And the two states the evaluator must still be able to tell apart.
	ran := syncHealthBindingInput{Enabled: true, Status: "idle", LastRunAt: at(6),
		LastRunStatus: "succeeded", NextDueAt: nextDueOrNil(time.Time{})}
	if state, reason := evaluateSyncHealth(syncHealthInput{Now: freshnessNow,
		Bindings: []syncHealthBindingInput{ran}}); state != model.SyncHealthHealthy {
		t.Fatalf("manual connector after a run = %q, want healthy (%s)", state, reason)
	}
}

func TestSyncHealthPrefersFailureOverDelay(t *testing.T) {
	// Control pair: the same two bindings, differing only in whether one of them
	// failed. If the ordering were reversed (delay checked first) the first case
	// would answer `delayed` and the whole point of "one dead source" is lost.
	overdue := syncHealthBindingInput{Enabled: true, Status: "idle", LastRunAt: at(1), LastRunStatus: "succeeded", NextDueAt: at(6)}
	failed := syncHealthBindingInput{Enabled: true, Status: "degraded", LastRunAt: at(11), LastRunStatus: "failed", NextDueAt: at(20)}
	if state, _ := evaluateSyncHealth(syncHealthInput{Now: freshnessNow, Bindings: []syncHealthBindingInput{overdue}}); state != model.SyncHealthDelayed {
		t.Fatalf("control: overdue only = %q, want delayed", state)
	}
	if state, _ := evaluateSyncHealth(syncHealthInput{Now: freshnessNow, Bindings: []syncHealthBindingInput{overdue, failed}}); state != model.SyncHealthFailed {
		t.Fatalf("overdue + failed = %q, want failed", state)
	}
}

func TestPublicationFreshnessCoversItsClosedSet(t *testing.T) {
	cases := []struct {
		name  string
		input publicationInput
		want  string
	}{
		{
			name:  "no observation is unknown",
			input: publicationInput{},
			want:  model.PublicationFreshnessUnknown,
		},
		{
			name: "equal fingerprints are up to date",
			input: publicationInput{
				HasObservation: true, ActiveExists: true,
				ObservedFingerprint: "aaaa", ActiveFingerprint: "aaaa",
			},
			want: model.PublicationFreshnessUpToDate,
		},
		{
			name: "a newer fingerprint with no revision is pending",
			input: publicationInput{
				HasObservation: true, ActiveExists: true,
				ObservedFingerprint: "bbbb", ActiveFingerprint: "aaaa",
			},
			want: model.PublicationFreshnessPending,
		},
		{
			name: "an observed change with no active revision is pending, not up to date",
			input: publicationInput{
				HasObservation: true, ActiveExists: false, ObservedFingerprint: "bbbb",
			},
			want: model.PublicationFreshnessPending,
		},
		{
			name: "a revision still in flight is blocked",
			input: publicationInput{
				HasObservation: true, ActiveExists: true, RevisionInFlight: true,
				ObservedFingerprint: "bbbb", ActiveFingerprint: "aaaa",
			},
			want: model.PublicationFreshnessBlocked,
		},
		{
			name: "a publish failure is failed",
			input: publicationInput{
				HasObservation: true, ActiveExists: true, PublishFailed: true,
				ObservedFingerprint: "bbbb", ActiveFingerprint: "aaaa",
			},
			want: model.PublicationFreshnessFailed,
		},
		{
			name: "incomparable fingerprints are unknown, not pending",
			input: publicationInput{
				HasObservation: true, ActiveExists: true, ObservedFingerprint: "",
			},
			want: model.PublicationFreshnessUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := evaluatePublicationFreshness(tc.input)
			if got != tc.want {
				t.Fatalf("state = %q, want %q (reason: %s)", got, tc.want, reason)
			}
			if strings.TrimSpace(reason) == "" {
				t.Fatal("every state must carry the sentence that explains it")
			}
		})
	}
}

func TestPublicationFreshnessDoesNotCallAnUnfinishedDeletionPending(t *testing.T) {
	// doc/306 §5.4 B: a deleted source with an effective tombstone is up to date
	// — there is nothing left to publish. A deletion that has not completed is
	// `blocked`; describing it as `pending` would read as "work in progress" for
	// a document that is still searchable.
	half := publicationInput{HasObservation: true, SourceDeleted: true, ActiveExists: true}
	if state, _ := evaluatePublicationFreshness(half); state != model.PublicationFreshnessBlocked {
		t.Fatalf("unfinished deletion = %q, want blocked", state)
	}
	done := publicationInput{HasObservation: true, SourceDeleted: true, TombstoneEffective: true, ActiveExists: true}
	if state, _ := evaluatePublicationFreshness(done); state != model.PublicationFreshnessUpToDate {
		t.Fatalf("effective deletion = %q, want up_to_date", state)
	}
	// The product status, not the freshness dimension, must carry the removal.
	// This assertion is a reminder, not a rule: the dimension cannot see it.
	if done.TombstoneEffective && !done.SourceDeleted {
		t.Fatal("unreachable")
	}
}

func TestContentValidityCoversItsClosedSetAndNeverInventsAWindow(t *testing.T) {
	cases := []struct {
		name  string
		input validityInput
		want  string
	}{
		{
			name:  "no window and no review date is unknown",
			input: validityInput{Now: freshnessNow},
			want:  model.ContentValidityUnknown,
		},
		{
			name:  "inside the window is valid",
			input: validityInput{Now: freshnessNow, ValidFrom: at(0), ValidUntil: at(23)},
			want:  model.ContentValidityValid,
		},
		{
			name:  "the review date arrived",
			input: validityInput{Now: freshnessNow, ReviewDueAt: at(9)},
			want:  model.ContentValidityReviewDue,
		},
		{
			name:  "the review date is still ahead",
			input: validityInput{Now: freshnessNow, ReviewDueAt: at(18)},
			want:  model.ContentValidityValid,
		},
		{
			name:  "past valid_until is expired",
			input: validityInput{Now: freshnessNow, ValidUntil: at(6)},
			want:  model.ContentValidityExpired,
		},
		{
			name:  "withdrawn content is expired even before valid_until",
			input: validityInput{Now: freshnessNow, ValidUntil: at(23), BusinessVoided: true},
			want:  model.ContentValidityExpired,
		},
		{
			name:  "a window that has not started is unknown, not valid",
			input: validityInput{Now: freshnessNow, ValidFrom: at(18)},
			want:  model.ContentValidityUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := evaluateContentValidity(tc.input)
			if got != tc.want {
				t.Fatalf("state = %q, want %q (reason: %s)", got, tc.want, reason)
			}
			if strings.TrimSpace(reason) == "" {
				t.Fatal("every state must carry the sentence that explains it")
			}
		})
	}
}

func TestContentValidityOrdering(t *testing.T) {
	// Expiry outranks the review reminder: a document that is both past
	// valid_until and past review_due_at is expired, and saying "review due"
	// would understate it. Withdrawal outranks both.
	both := validityInput{Now: freshnessNow, ValidUntil: at(6), ReviewDueAt: at(6)}
	if state, _ := evaluateContentValidity(both); state != model.ContentValidityExpired {
		t.Fatalf("past valid_until and review = %q, want expired", state)
	}
	reviewOnly := validityInput{Now: freshnessNow, ReviewDueAt: at(6)}
	if state, _ := evaluateContentValidity(reviewOnly); state != model.ContentValidityReviewDue {
		t.Fatalf("control: review only = %q, want review_due", state)
	}
}

// TestFreshnessEvaluatorsEmitOnlyTheDeclaredStates is the bidirectional guard:
// no evaluator may return a word that is not in its closed set (the API would
// then ship a value no client knows), and no declared word may be unreachable
// (a declared state nobody can produce is a promise, not a state).
func TestFreshnessEvaluatorsEmitOnlyTheDeclaredStates(t *testing.T) {
	syncInputs := []syncHealthInput{
		{Now: freshnessNow},
		{Now: freshnessNow, Bindings: []syncHealthBindingInput{{Enabled: true}}},
		{Now: freshnessNow, Bindings: []syncHealthBindingInput{{Enabled: true, LastRunAt: at(6), NextDueAt: at(18)}}},
		{Now: freshnessNow, Bindings: []syncHealthBindingInput{{Enabled: true, LastRunAt: at(1), NextDueAt: at(6)}}},
		{Now: freshnessNow, Bindings: []syncHealthBindingInput{{Enabled: true, Status: "degraded", LastRunAt: at(11)}}},
	}
	syncEmitted := map[string]bool{}
	for _, in := range syncInputs {
		state, _ := evaluateSyncHealth(in)
		syncEmitted[state] = true
	}
	assertClosedSet(t, "sync_health", model.SyncHealthStates(), syncEmitted)

	publicationInputs := []publicationInput{
		{},
		{HasObservation: true, ActiveExists: true, ObservedFingerprint: "a", ActiveFingerprint: "a"},
		{HasObservation: true, ActiveExists: true, ObservedFingerprint: "b", ActiveFingerprint: "a"},
		{HasObservation: true, ActiveExists: true, RevisionInFlight: true, ObservedFingerprint: "b", ActiveFingerprint: "a"},
		{HasObservation: true, ActiveExists: true, PublishFailed: true},
	}
	publicationEmitted := map[string]bool{}
	for _, in := range publicationInputs {
		state, _ := evaluatePublicationFreshness(in)
		publicationEmitted[state] = true
	}
	assertClosedSet(t, "publication_freshness", model.PublicationFreshnessStates(), publicationEmitted)

	validityInputs := []validityInput{
		{Now: freshnessNow},
		{Now: freshnessNow, ValidFrom: at(0), ValidUntil: at(23)},
		{Now: freshnessNow, ReviewDueAt: at(6)},
		{Now: freshnessNow, ValidUntil: at(6)},
	}
	validityEmitted := map[string]bool{}
	for _, in := range validityInputs {
		state, _ := evaluateContentValidity(in)
		validityEmitted[state] = true
	}
	assertClosedSet(t, "content_validity", model.ContentValidityStates(), validityEmitted)
}

func assertClosedSet(t *testing.T, dimension string, declared []string, emitted map[string]bool) {
	t.Helper()
	declaredSet := map[string]bool{}
	for _, value := range declared {
		declaredSet[value] = true
		if !emitted[value] {
			t.Fatalf("%s: declared state %q is emitted by no input; a state nothing can produce is a promise", dimension, value)
		}
	}
	for value := range emitted {
		if !declaredSet[value] {
			t.Fatalf("%s: emitted state %q is not declared in the closed set", dimension, value)
		}
	}
}

func TestDocumentStatusHasNoCollapsedFreshnessField(t *testing.T) {
	// doc/306 §5.4 forbids one enum for all three dimensions, and §6.1's API
	// sketch forbids a single `freshness_state` field. Encoding the rule as a
	// key check means adding one is a deliberate test edit.
	encoded, err := json.Marshal(DocumentStatus{})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"freshness", "freshness_state", "score", "coverage_pct", "is_fresh", "stale"} {
		if _, exists := decoded[forbidden]; exists {
			t.Fatalf("the projection must not carry %q: the three dimensions are reported separately", forbidden)
		}
	}
	for _, required := range []string{"sync_health", "publication_freshness", "content_validity"} {
		if _, exists := decoded[required]; !exists {
			t.Fatalf("the projection lost the %q dimension", required)
		}
	}
}

func TestLagIsNullWhenAnEndIsMissing(t *testing.T) {
	// "Zero measurement is not a pass": a lag whose start or end is unknown is
	// null, because 0 seconds would read as "instantaneous".
	empty := DocumentStatusTimeline{ObservedAt: at(6)}
	fillLags(&empty)
	if empty.DetectLagSeconds != nil {
		t.Fatalf("detect lag without source_updated_at = %v, want null", *empty.DetectLagSeconds)
	}
	if empty.IndexLagSeconds != nil {
		t.Fatalf("index lag without indexed_at = %v, want null", *empty.IndexLagSeconds)
	}

	measured := DocumentStatusTimeline{ObservedAt: at(6), StagedAt: at(7)}
	fillLags(&measured)
	if measured.StageLagSeconds == nil || *measured.StageLagSeconds != 3600 {
		t.Fatalf("stage lag = %v, want 3600", measured.StageLagSeconds)
	}
	if measured.EndToEndLagSeconds != nil {
		t.Fatalf("end-to-end lag without published_at = %v, want null", *measured.EndToEndLagSeconds)
	}

	if age := daysSince(nil, nil, freshnessNow); age != nil {
		t.Fatalf("content age with no anchor = %v, want null", *age)
	}
	if age := daysSince(at(12), nil, freshnessNow); age == nil || *age != 0 {
		t.Fatalf("content age from verified_at = %v, want 0", age)
	}
}
