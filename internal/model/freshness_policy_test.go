package model

import "testing"

// G4 (doc/412) reads as a product promise, so the two ways it can quietly become
// a false reading are pinned here rather than in the service:
//
//   - `unmeasured` must never be spelled `within`. An empty policy that reported
//     "every row within SLA" would be the loudest possible version of "no policy".
//   - a threshold of zero must be refused, because `publish_sla_minutes: 0`
//     means "instant" and there is no way to tell it apart from a field nobody
//     filled in once it is stored as an integer.
func TestSLAStatesKeepUnmeasuredApartFromWithin(t *testing.T) {
	states := SLAStates()
	if len(states) != 3 {
		t.Fatalf("SLA states = %v, want exactly three", states)
	}
	for _, want := range []string{SLAWithin, SLAOverdue, SLAUnmeasured} {
		if !IsSLAState(want) {
			t.Fatalf("%q is not in the closed set %v", want, states)
		}
	}
	if IsSLAState("") || IsSLAState("ok") || IsSLAState("fresh") {
		t.Fatalf("an unknown state was accepted: %v", states)
	}
	if states[0] != SLAWithin || states[len(states)-1] != SLAUnmeasured {
		t.Fatalf("state order = %v, want within first and unmeasured last (the docs print this order)", states)
	}
}

func TestFreshnessThresholdsRejectZeroAndAbsurdValues(t *testing.T) {
	zero, negative, big, ok := 0, -5, 600000, 60
	cases := []struct {
		name    string
		sync    *int
		publish *int
		check   *int
		days    *int
		wantErr bool
	}{
		{name: "all null is allowed because it means nothing is compared"},
		{name: "one minute is allowed", sync: &ok},
		{name: "zero is refused", sync: &zero, wantErr: true},
		{name: "negative is refused", publish: &negative, wantErr: true},
		{name: "a year is the ceiling", check: &big, wantErr: true},
		{name: "review days of zero is refused", days: &zero, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateFreshnessThresholds(tc.sync, tc.publish, tc.check, tc.days)
			if tc.wantErr && err == nil {
				t.Fatal("expected a rejection")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected rejection: %v", err)
			}
			if tc.wantErr {
				if fieldErr, ok := err.(*FreshnessPolicyFieldError); !ok || fieldErr.Field == "" {
					t.Fatalf("error must name the field, got %v", err)
				}
			}
		})
	}
}

func TestAnEmptyPolicyIsNotAConfiguredPolicy(t *testing.T) {
	if !(FreshnessPolicy{}).IsEmpty() {
		t.Fatal("a row with no threshold must count as empty so the write path deletes it")
	}
	minutes := 30
	if (FreshnessPolicy{ContentReviewDays: &minutes}).IsEmpty() {
		t.Fatal("a row with a review window is not empty")
	}
}

func TestFreshnessScopeTypesAreClosed(t *testing.T) {
	if !IsFreshnessScopeType(FreshnessScopeTenant) || !IsFreshnessScopeType(FreshnessScopeDataset) {
		t.Fatal("both declared scopes must be accepted")
	}
	if IsFreshnessScopeType("dataset_class") {
		t.Fatal("dataset_class is deliberately not a scope yet; accepting it would store rows nothing resolves")
	}
}
