package model

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The closed set is declared in two places for one reason: a Go constant cannot be
// derived from a table, so the constants stay and the table names them. What can be
// checked mechanically is that nobody added a constant and forgot the table — the
// failure mode doc/383 §8(4) named, where a new stage is simply never classified and
// a row silently stops refreshing (which looks exactly like a row with nothing to
// refresh).
//
// The guard reads the source rather than a variable list, because a variable list
// would be a third copy of the same fact: it would have to be maintained in lockstep
// with the table, and the day somebody forgets it the guard agrees with them. The
// constant name is derived from the stage value instead (`needs_review` →
// `DocumentStageNeedsReview`), so the table is the only list.
func TestEveryStageConstantIsInTheTable(t *testing.T) {
	source, err := os.ReadFile("document_version.go")
	if err != nil {
		t.Fatalf("read source: %v", err)
	}
	constant := regexp.MustCompile(`(?m)^\s*(DocumentStage[A-Za-z]+)\s*=\s*"([^"]*)"`)
	declared := map[string]string{}
	for _, match := range constant.FindAllStringSubmatch(string(source), -1) {
		declared[match[1]] = match[2]
	}

	inTable := map[string]bool{}
	for _, fact := range documentStageFacts {
		if inTable[fact.stage] {
			t.Fatalf("stage %q appears twice in documentStageFacts", fact.stage)
		}
		inTable[fact.stage] = true
	}

	if len(declared) != len(inTable) {
		t.Errorf("the source declares %d stage constants and the table has %d rows: they are the same closed set, so the "+
			"difference is either a new stage nobody classified or a removed one nobody deleted", len(declared), len(inTable))
	}

	missing := []string{}
	for name, value := range declared {
		// The constant's name is the value in CamelCase; anything else is a naming
		// drift this guard should not paper over.
		expected := "DocumentStage" + camelStage(value)
		if expected != name {
			missing = append(missing, name+` = "`+value+`" (expected constant name `+expected+`)`)
			continue
		}
		if !inTable[value] {
			missing = append(missing, name+` = "`+value+`"`)
		}
	}
	sort.Strings(missing)
	for _, entry := range missing {
		t.Errorf("stage constant %s is not in documentStageFacts: add it with an explicit moving flag — a forgotten "+
			"stage is never polled, and nothing on screen would say so", entry)
	}
}

// camelStage turns a stage value into the CamelCase part of its constant name.
func camelStage(value string) string {
	parts := strings.Split(value, "_")
	for index, part := range parts {
		if part == "" {
			continue
		}
		parts[index] = strings.ToUpper(part[:1]) + part[1:]
	}
	return strings.Join(parts, "")
}

// TestTheTableIsTheOnlyThingTheDerivedAnswersRead is the second half of the same
// discipline: the three exported functions must agree with the table for every row,
// which is what fails if somebody re-adds a hand-written switch beside it.
func TestTheTableIsTheOnlyThingTheDerivedAnswersRead(t *testing.T) {
	for _, fact := range documentStageFacts {
		if !IsDocumentStage(fact.stage) {
			t.Fatalf("stage %q is in the table but IsDocumentStage says no", fact.stage)
		}
		if got := DocumentStageIsMoving(fact.stage); got != fact.moving {
			t.Fatalf("DocumentStageIsMoving(%q) = %v, table says %v", fact.stage, got, fact.moving)
		}
	}
	stages := DocumentStages()
	if len(stages) != len(documentStageFacts) {
		t.Fatalf("DocumentStages() returned %d stages, table has %d", len(stages), len(documentStageFacts))
	}
	for index, fact := range documentStageFacts {
		if stages[index] != fact.stage {
			t.Fatalf("DocumentStages()[%d] = %q, table says %q: the closed set is ordered by the table", index, stages[index], fact.stage)
		}
	}
}
