package main

// ScenarioID: SC-API-001
//
// `-audit-hand` answers a question the ratchet cannot: does each hand-written contract name
// only codes its handler can actually return? doc/310 §22.5 recorded the defect (P-310-13) and
// the repair was a manual grep — a ritual, not a check, which is why the same drift came back
// in v1.4.
//
// Turning the ritual into a gate exposes the second failure mode, the one that is worse than a
// wrong answer: **a green run that measured nothing**. The audit prints `lies == 0` both when
// every code set was checked and when no code set was readable, so the number that has to be
// floored is the *comparison* count, not the operation count. These cases pin the judgement
// (pure arithmetic, no fixture tree) and the annotation parser's own blindness boundary.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestHandAuditJudgesAZeroMeasurementAsFailure(t *testing.T) {
	healthy := handAuditCounts{Documented: 32, Audited: 23, Vacuous: 7, NoCodes: 0, Underivable: 2, Lies: 0, Gaps: 4}

	cases := []struct {
		name    string
		counts  handAuditCounts
		wantSub string // "" means: must be clean
	}{
		{name: "healthy run with gaps only", counts: healthy},
		{
			// Gaps are incomplete documentation, not a lie, and forcing every `@Failure` row
			// to grow with the call graph is how a document stops being read (doc/310 §22.5).
			name:   "a gap is not a failure",
			counts: handAuditCounts{Documented: 32, Audited: 25, Vacuous: 6, NoCodes: 0, Underivable: 1, Gaps: 9},
		},
		{
			name:    "no @Router line was read",
			counts:  handAuditCounts{Documented: 0, Audited: 0},
			wantSub: "measuring nothing",
		},
		{
			name:    "every block lost its @Failure rows",
			counts:  handAuditCounts{Documented: 32, Audited: 0, NoCodes: 32},
			wantSub: "floor is 23",
		},
		{
			name:    "one comparison short of the floor",
			counts:  handAuditCounts{Documented: 32, Audited: 22, Vacuous: 7, Underivable: 3},
			wantSub: "only 22 of 32",
		},
		{
			name:    "the buckets do not add up",
			counts:  handAuditCounts{Documented: 32, Audited: 23, Vacuous: 0, Underivable: 2},
			wantSub: "counters disagree",
		},
		{
			name:    "an annotation names an unreachable code",
			counts:  handAuditCounts{Documented: 32, Audited: 23, Vacuous: 7, Underivable: 2, Lies: 2},
			wantSub: "cannot return",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			problems := judgeHandAudit(testCase.counts)
			joined := strings.Join(problems, "\n")
			if testCase.wantSub == "" {
				if len(problems) > 0 {
					t.Fatalf("a healthy run must not fail, got: %s", joined)
				}
				return
			}
			if len(problems) == 0 {
				t.Fatalf("expected a failure mentioning %q, got a clean run", testCase.wantSub)
			}
			if !strings.Contains(joined, testCase.wantSub) {
				t.Fatalf("failure %q does not mention %q", joined, testCase.wantSub)
			}
		})
	}

	// A vacuous comparison is not a comparison. These three operations name no code and can
	// return none, so the empty-versus-empty result must be excluded from the floor rather
	// than counted as evidence: the floor is 23, not 30, precisely because of them.
	vacuousOnly := handAuditCounts{Documented: 32, Audited: 0, Vacuous: 3, Underivable: 2}
	if problems := judgeHandAudit(vacuousOnly); len(problems) == 0 || !strings.Contains(strings.Join(problems, " | "), "floor is 23") {
		t.Fatalf("a run that only compared empty sets must be refused, got: %v", problems)
	}

	// Control: the floor is what makes the "skipped everything" case red. Raising the run
	// count above the floor with the same shapes must clear it, otherwise the previous case
	// would be passing for a reason other than the floor.
	if problems := judgeHandAudit(handAuditCounts{Documented: 40, Audited: handAuditFloor, NoCodes: 14, Vacuous: 3}); len(problems) > 0 {
		t.Fatalf("a run at the floor must pass, got: %s", strings.Join(problems, "\n"))
	}
}

// TestHandAnnotationsReadsOnlyTheAnnotationForm is the parser's own control experiment. The
// audit compares the codes an annotation *names*, so a line that merely talks about a code
// must not enter the set: if prose counted, an annotation could pass by mentioning the code it
// needs to mention — the "gate satisfied by its own prose" shape, second form.
func TestHandAnnotationsReadsOnlyTheAnnotationForm(t *testing.T) {
	body := `package handler

// contractCreateThingEnvelope documents POST /api/v1/things.
//
// @Summary Create Thing
// @Failure 400 {object} docs.Envelope "错误码 40001 / 40002"
// @Failure 409 {object} docs.Envelope "错误码 40033"
// @Router /api/v1/things [post]
func contractCreateThingEnvelope() {}

// contractUpdateThingEnvelope documents PUT /api/v1/things/{id}.
//
// @Failure 400 {object} docs.Envelope "错误码 40001"
// @Router /api/v1/things/{id} [put]
func contractUpdateThingEnvelope() {}

// A prose line that mentions a code inside an annotation block: it is not a failure row.
// @Failure 400 is documented below in the swag form only.
// NOTE: @Failure 400 {object} docs.Envelope "错误码 40009"
// @Router /api/v1/prose [get]
func contractProseEnvelope() {}

// contractDisabled documents GET /api/v1/disabled, with its failure row commented out twice.
//// @Failure 400 {object} docs.Envelope "错误码 40077"
// @Router /api/v1/disabled [get]
func contractDisabledEnvelope() {}
`
	path := filepath.Join(t.TempDir(), "contracts.go")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	blocks, err := handAnnotations(path)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(blocks) != 4 {
		t.Fatalf("parsed %d block(s), want 4: the block boundary or the @Router reader went blind", len(blocks))
	}
	got := map[string][]int{}
	for _, block := range blocks {
		got[block.Method+" "+block.Path] = block.Codes
	}

	want := map[string][]int{
		"POST /api/v1/things":     {40001, 40002, 40033},
		"PUT /api/v1/things/{id}": {40001},
		"GET /api/v1/prose":       nil,
		"GET /api/v1/disabled":    nil,
	}
	for key, expected := range want {
		codes, ok := got[key]
		if !ok {
			t.Fatalf("block for %q was not parsed; got keys %v", key, sortedKeysInt(got))
		}
		if len(codes) != len(expected) {
			t.Fatalf("%s: parsed codes %v, want %v", key, codes, expected)
		}
		for i := range expected {
			if codes[i] != expected[i] {
				t.Fatalf("%s: parsed codes %v, want %v", key, codes, expected)
			}
		}
	}
	if len(got) != len(want) {
		t.Fatalf("parsed %d block(s) with a route, want %d: %v", len(got), len(want), sortedKeysInt(got))
	}
}

func sortedKeysInt(m map[string][]int) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
