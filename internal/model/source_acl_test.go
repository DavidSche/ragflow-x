package model

// ScenarioID: SC-306-P1A
//
// doc/306 §5.3 and §11.7/§11.8: the two new closed sets and the one derived word.
// These are table tests because every mistake here is a wrong *word* on a screen,
// which no compiler catches and no integration test notices.

import (
	"testing"
	"time"
)

func TestDocumentStagesExcludePublished(t *testing.T) {
	for _, stage := range DocumentStages() {
		if stage == "published" {
			t.Fatal("`published` must not be a processing stage: `status=active` is the only online fact")
		}
		if !IsDocumentStage(stage) {
			t.Fatalf("DocumentStages() named %q but IsDocumentStage rejects it", stage)
		}
	}
	if IsDocumentStage("published") {
		t.Fatal("IsDocumentStage accepted `published`")
	}
	if IsDocumentStage("") {
		t.Fatal("empty string is not a stage")
	}
}

func TestProjectProductStatusReadsLifecycleBeforeStage(t *testing.T) {
	cases := []struct {
		name    string
		version DocumentVersion
		blocked bool
		want    string
	}{
		{"active", DocumentVersion{Status: DocumentVersionActive, ProcessingStage: DocumentStageNeedsReview}, false, ProductStatusPublished},
		{"superseded", DocumentVersion{Status: DocumentVersionSuperseded}, false, ProductStatusSuperseded},
		{"archived", DocumentVersion{Status: DocumentVersionArchived}, false, ProductStatusArchived},
		{"failed", DocumentVersion{Status: DocumentVersionFailed}, false, ProductStatusFailed},
		{"publishing", DocumentVersion{Status: DocumentVersionPublishing}, false, ProductStatusPublishing},
		{"draft no stage", DocumentVersion{Status: DocumentVersionDraft}, false, ProductStatusUnpublished},
		{"staged", DocumentVersion{Status: DocumentVersionDraft, ProcessingStage: DocumentStageStaged}, false, ProductStatusStaging},
		{"parsing", DocumentVersion{Status: DocumentVersionDraft, ProcessingStage: DocumentStageParsing}, false, ProductStatusStaging},
		{"verifying", DocumentVersion{Status: DocumentVersionDraft, ProcessingStage: DocumentStageVerifying}, false, ProductStatusVerifying},
		{"evaluated", DocumentVersion{Status: DocumentVersionDraft, ProcessingStage: DocumentStageEvaluated}, false, ProductStatusVerifying},
		{"needs review", DocumentVersion{Status: DocumentVersionDraft, ProcessingStage: DocumentStageNeedsReview}, false, ProductStatusReview},
		// The gate's word wins over the stage word: `review` is what the stage says
		// with no intent behind it, and a blocked row must not read as one that is
		// merely waiting for the pipeline.
		{"blocked without a stage", DocumentVersion{Status: DocumentVersionDraft}, true, ProductStatusBlocked},
		{"blocked on ready", DocumentVersion{Status: DocumentVersionDraft, ProcessingStage: DocumentStageReady}, true, ProductStatusBlocked},
		{"blocked on needs_review", DocumentVersion{Status: DocumentVersionDraft, ProcessingStage: DocumentStageNeedsReview}, true, ProductStatusBlocked},
		// Lifecycle still outranks both: an active revision is published whatever a
		// stale flag says.
		{"blocked but active", DocumentVersion{Status: DocumentVersionActive, ProcessingStage: DocumentStageReady}, true, ProductStatusPublished},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.version.ProjectProductStatus(tc.blocked); got != tc.want {
				t.Fatalf("ProjectProductStatus() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestACLModesHaveNoNone(t *testing.T) {
	for _, mode := range ACLModes() {
		if mode == "none" {
			t.Fatal("`none` cannot exist: it is indistinguishable from an unreadable ACL")
		}
		if !IsACLMode(mode) {
			t.Fatalf("ACLModes() named %q but IsACLMode rejects it", mode)
		}
	}
	if ACLModeInherit == ACLModePublic || ACLModePublic == ACLModeRestricted {
		t.Fatal("ACL modes must be distinct")
	}
}

func TestConnectorACLPolicyDefaultsToRestricted(t *testing.T) {
	if got := (&ConnectorACLPolicy{}).EffectiveMode(); got != ACLModeRestricted {
		t.Fatalf("zero policy effective mode = %q, want restricted", got)
	}
	// An unknown stored value is surfaced unchanged so the retrieval gate can deny it;
	// folding it into `restricted` would make a corrupt row read as the ordinary case.
	if got := (&ConnectorACLPolicy{Mode: "everything"}).EffectiveMode(); got != "everything" {
		t.Fatalf("unknown mode = %q, want it surfaced unchanged", got)
	}
}

func TestSourceACLProjectionStaleness(t *testing.T) {
	now := time.Now().UTC()
	row := SourceACLProjection{ACLObservedAt: now.Add(-30 * time.Minute)}
	if row.IsStale(now, time.Hour) {
		t.Fatal("30 minutes old with a 1h window is not stale")
	}
	if !row.IsStale(now, 10*time.Minute) {
		t.Fatal("30 minutes old with a 10m window is stale")
	}
	// Never observed is stale, not fresh: `zero` is not a fact.
	never := SourceACLProjection{}
	if !never.IsStale(now, time.Hour) {
		t.Fatal("a projection with no observation must read as stale")
	}
}
