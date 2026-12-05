package model

import "testing"

// TestTheMovingStagesAreTheOnesAWorkerAdvances pins the set the console polls on
// (doc/383). Three properties carry weight:
//
//   - every stage in the closed set is classified exactly once: moving or not. A stage
//     added to `DocumentStages()` and forgotten here would be silently immobile, and
//     the symptom is a queue row that never refreshes — invisible in every panel test,
//     because the row it does not refresh is the one that is correct.
//   - the three stages a person settles (`ready`, `needs_review`, `failed`) are not
//     moving. Polling them is a request loop with no possible answer.
//   - an empty stage is not moving, and neither is a stage this build has never heard
//     of. That is the difference between "nothing will change" and "we do not know":
//     the first is a reason to stop watching, the second would be a reason to keep
//     watching forever, and a revision from an older release must not cost requests.
func TestTheMovingStagesAreTheOnesAWorkerAdvances(t *testing.T) {
	settledByAPerson := map[string]bool{
		DocumentStageReady:       true,
		DocumentStageNeedsReview: true,
		DocumentStageFailed:      true,
	}
	moving := map[string]bool{
		DocumentStageStaged:     true,
		DocumentStageParsing:    true,
		DocumentStageParsed:     true,
		DocumentStageVerifying:  true,
		DocumentStageVerified:   true,
		DocumentStageEvaluating: true,
		DocumentStageEvaluated:  true,
		DocumentStagePublishing: true,
	}

	stages := DocumentStages()
	if len(stages) != len(moving)+len(settledByAPerson) {
		t.Fatalf("closed set has %d members but %d are classified: %v", len(stages), len(moving)+len(settledByAPerson), stages)
	}
	for _, stage := range stages {
		if !IsDocumentStage(stage) {
			t.Fatalf("%q is in DocumentStages() but not recognised by IsDocumentStage", stage)
		}
		wantMoving, classified := moving[stage]
		_, classifiedSettled := settledByAPerson[stage]
		if !classified && !classifiedSettled {
			t.Fatalf("%q is in the closed set but the test does not classify it — decide whether a worker advances it", stage)
		}
		if got := DocumentStageIsMoving(stage); got != wantMoving {
			t.Fatalf("DocumentStageIsMoving(%q) = %v, want %v", stage, got, wantMoving)
		}
	}

	// The negative half has to be real, or "moving" degrades into "not settled".
	for _, stage := range []string{"", "published", "staged ", "STAGED", "parsing\n"} {
		if DocumentStageIsMoving(stage) {
			t.Fatalf("%q must not count as moving", stage)
		}
	}
}
