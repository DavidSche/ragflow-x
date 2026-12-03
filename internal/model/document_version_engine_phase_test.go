package model

import "testing"

// TestVersionPublishStepsAreAClosedSet pins the set the writers and the cleanup
// sweep share. Two properties carry weight:
//
//   - `compensation_required` is a member. It is the one value that says "the engine
//     may or may not hold the revision", and a set without it forces that state into
//     `new_enabled` (which claims a successful write) or into a foreign `state`.
//   - nothing else is. `IsVersionPublishStep` is what stops a typo from becoming a
//     debt row nobody sweeps, so the negative case has to be real: an attempt state
//     (`committed`) must not pass as an engine phase.
func TestVersionPublishStepsAreAClosedSet(t *testing.T) {
	want := map[string]bool{
		VersionPublishStepNewEnabled:           false,
		VersionPublishStepActiveCommitted:      false,
		VersionPublishStepOldDisabled:          false,
		VersionPublishStepOldCleanupPending:    false,
		VersionPublishStepCompensationRequired: false,
	}
	steps := VersionPublishSteps()
	if len(steps) != len(want) {
		t.Fatalf("closed set has %d members, want %d: %v", len(steps), len(want), steps)
	}
	for _, step := range steps {
		if _, ok := want[step]; !ok {
			t.Fatalf("%q is in the closed set but not in the expectation", step)
		}
		if want[step] {
			t.Fatalf("%q is listed twice", step)
		}
		want[step] = true
		if !IsVersionPublishStep(step) {
			t.Fatalf("%q is listed but not recognised by IsVersionPublishStep", step)
		}
	}
	for step, seen := range want {
		if !seen {
			t.Fatalf("%q is documented as a step but missing from VersionPublishSteps()", step)
		}
	}
	for _, notAStep := range []string{"", VersionPublishCommitted, VersionPublishPreparing, "old_cleanup", "OLD_DISABLED"} {
		if IsVersionPublishStep(notAStep) {
			t.Fatalf("%q must not pass as an engine step", notAStep)
		}
	}
}
