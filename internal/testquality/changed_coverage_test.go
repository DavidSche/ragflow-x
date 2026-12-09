package testquality

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestChangedCoverageParsesProfiles(t *testing.T) {
	goReport := parseGoCoverage([]string{
		"mode: set",
		"internal/service/example.go:10.0,12.0 2 1",
		"internal/service/example.go:20.0,21.0 1 0",
	})
	if _, covered := goReport.covered["internal/service/example.go"][11]; !covered {
		t.Fatal("expected line 11 to be covered")
	}
	if _, covered := goReport.covered["internal/service/example.go"][20]; covered {
		t.Fatal("expected line 20 to be uncovered")
	}

	viteReport, err := parseViteCoverage([]byte(`{"web/src/example.ts":{"lines":{"hits":{"10":1,"11":0}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, covered := viteReport.covered["web/src/example.ts"][10]; !covered {
		t.Fatal("expected Vite line 10 to be covered")
	}
	if _, covered := viteReport.covered["web/src/example.ts"][11]; covered {
		t.Fatal("expected Vite line 11 to be uncovered")
	}

	viteIstanbul, err := parseViteCoverage([]byte(`{
		"web/src/example.ts": {
			"statementMap": {
				"0": {"start":{"line":10},"end":{"line":12}},
				"1": {"start":{"line":20},"end":{"line":20}}
			},
			"s": {"0":1,"1":0}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, covered := viteIstanbul.covered["web/src/example.ts"][11]; !covered {
		t.Fatal("expected Istanbul line 11 to be covered")
	}
	if _, covered := viteIstanbul.covered["web/src/example.ts"][20]; covered {
		t.Fatal("expected Istanbul line 20 to be uncovered")
	}

	relative, relativeErr := repositoryRelativePath("../..", modulePathFromRepository("../..")+"/internal/service/example.go")
	if relativeErr != nil || relative != "internal/service/example.go" {
		t.Fatalf("expected Go module path to map to repository-relative path, got %q, %v", relative, relativeErr)
	}
}

func TestChangedCoverageParsesDiffLineNumbers(t *testing.T) {
	changed := parseGitDiffLines([]byte(`diff --git a/internal/service/example.go b/internal/service/example.go
--- a/internal/service/example.go
+++ b/internal/service/example.go
@@ -10,0 +11,2 @@
+first
+second
@@ -20,0 +21 @@
+third
`))
	lines := changed["internal/service/example.go"]
	if _, exists := lines[11]; !exists {
		t.Fatal("expected line 11 in changed lines")
	}
	if _, exists := lines[12]; !exists {
		t.Fatal("expected line 12 in changed lines")
	}
	if _, exists := lines[21]; !exists {
		t.Fatal("expected line 21 in changed lines")
	}
	if len(lines) != 3 {
		t.Fatalf("expected 3 changed lines, got %d", len(lines))
	}
}

func TestChangedCoverageFiltersNonExecutableLines(t *testing.T) {
	nonExecutableGo := []string{
		"",
		"package service",
		"// ScenarioID: SC-TEST-001",
		"/* block comment */",
		"import \"errors\"",
		"import (",
		"\"errors\"",
	}
	for _, line := range nonExecutableGo {
		if isExecutableChangedLine("internal/service/example.go", line) {
			t.Fatalf("expected non-executable Go line %q to be filtered", line)
		}
	}
	if !isExecutableChangedLine("internal/service/example.go", "return true") {
		t.Fatal("expected executable Go line to be retained")
	}

	nonExecutableTS := []string{
		"",
		"// comment",
		"import { useEffect } from \"react\"",
		"import type { Foo } from \"./foo\"",
		"export type Result = string",
		"export interface Props {}",
	}
	for _, line := range nonExecutableTS {
		if isExecutableChangedLine("web/src/example.tsx", line) {
			t.Fatalf("expected non-executable TypeScript line %q to be filtered", line)
		}
	}
	if !isExecutableChangedLine("web/src/example.tsx", "return 42") {
		t.Fatal("expected executable TypeScript line to be retained")
	}
}

func TestChangedCoverageExcludesTestAssetsFromExecutableDenominator(t *testing.T) {
	changed := map[string]map[int]string{
		"internal/service/example.go":           {10: "return true"},
		"internal/service/example_test.go":      {10: "if got != want {"},
		"web/src/resources/example.tsx":         {10: "return <div />"},
		"web/src/resources/example.test.tsx":    {10: "expect(screen).toBeInTheDocument()"},
		"web/e2e/governance-navigation.spec.ts": {10: "await page.goto('/alerts/deliveries')"},
	}
	covered := map[string]map[int]struct{}{
		"internal/service/example.go": {10: {}},
	}

	files := buildChangedCoverageFiles(".", changed, coverageProfile{covered: covered})
	if len(files) != 2 {
		t.Fatalf("expected only production files, got %d: %+v", len(files), files)
	}
	for _, file := range files {
		if file.Path != "internal/service/example.go" && file.Path != "web/src/resources/example.tsx" {
			t.Fatalf("unexpected file %q", file.Path)
		}
	}
}

func TestChangedCoverageSkipsLinesTheProfileCouldNotMeasure(t *testing.T) {
	profile := parseGoCoverage([]string{
		"mode: set",
		"internal/service/example.go:9.0,10.0 1 1",
		"internal/service/example.go:11.0,11.10 1 0",
	})
	changed := map[string]map[int]string{
		"internal/service/example.go": {
			9:  "{",
			10: "return true",
			11: "if err != nil {",
			12: "Name string `yaml:\"name\"`",
		},
		// No block at all: the profiles never imported this file, so nothing
		// here may be excused — the gate has to fail it as uncovered.
		"internal/service/untested.go": {5: "return false"},
	}

	files := buildChangedCoverageFiles(".", changed, profile)
	byPath := map[string]ChangedCoverageFile{}
	for _, file := range files {
		byPath[file.Path] = file
	}

	instrumented := byPath["internal/service/example.go"]
	// Line 12 is a struct field declaration: no profile can carry a block for
	// it, so it leaves the denominator instead of counting as a miss. Line 11 is
	// instrumented with zero hits, so it stays and is reported uncovered.
	if instrumented.ChangedLines != 2 || instrumented.CoveredLines != 1 {
		t.Fatalf("expected 2 measured lines with 1 covered, got %d/%d", instrumented.CoveredLines, instrumented.ChangedLines)
	}
	if len(instrumented.UncoveredLines) != 1 || instrumented.UncoveredLines[0] != 11 {
		t.Fatalf("expected only the zero-hit block to be uncovered, got %v", instrumented.UncoveredLines)
	}

	untested := byPath["internal/service/untested.go"]
	if untested.ChangedLines != 1 || untested.CoveredLines != 0 {
		t.Fatalf("expected an uninstrumented file to stay fully in the denominator, got %d/%d", untested.CoveredLines, untested.ChangedLines)
	}
}

func TestChangedCoverageIncludesUntrackedSourceLines(t *testing.T) {
	repositoryDir := t.TempDir()
	if output, err := exec.Command("git", "-C", repositoryDir, "init").CombinedOutput(); err != nil {
		t.Fatalf("init git repository: %v: %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(repositoryDir, "service.go"), []byte("func run() {\n\treturn\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repositoryDir, "service_test.go"), []byte("func TestRun() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repositoryDir, "asset.bin"), []byte{0, 1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	changed := map[string]map[int]string{}
	if err := appendUntrackedChangedLines(repositoryDir, changed); err != nil {
		t.Fatal(err)
	}
	if len(changed["service.go"]) != 3 {
		t.Fatalf("expected all source lines, got %+v", changed["service.go"])
	}
	if _, exists := changed["service_test.go"]; exists {
		t.Fatal("test asset must not enter changed production denominator")
	}
	if _, exists := changed["asset.bin"]; exists {
		t.Fatal("binary asset must not be parsed as source")
	}
}

func TestChangedCoverageRiskAttributionPrefersP0(t *testing.T) {
	catalogue := ScenarioCatalogue{Scenarios: []Scenario{
		{ID: "SC-TEST-001", Risk: coverageRiskP0, MappedFiles: []string{"internal/service/shared.go"}},
		{ID: "SC-TEST-002", Risk: coverageRiskP1, MappedFiles: []string{"internal/service/shared.go"}},
		{ID: "SC-TEST-003", Risk: coverageRiskP1, MappedFiles: []string{"internal/service/other.go"}},
	}}
	files := []ChangedCoverageFile{
		{Path: "internal/service/shared.go"},
		{Path: "internal/service/other.go"},
	}
	assignChangedCoverageRisk(files, catalogue.RiskCountByFile(), catalogue.ScenarioIDsByFile(), map[string]bool{coverageRiskP0: true, coverageRiskP1: true})
	if files[0].Risk != coverageRiskP0 {
		t.Fatalf("expected shared file to stay P0, got %s", files[0].Risk)
	}
	if files[1].Risk != coverageRiskP1 {
		t.Fatalf("expected other file to be P1, got %s", files[1].Risk)
	}
}

func TestChangedCoverageEmptyDiffIsVacuouslyCompliant(t *testing.T) {
	if got := ChangedCoverageFailures(ChangedCoverageReport{}); got != nil {
		t.Fatalf("expected no failures for empty diff (merge to main), got %v", got)
	}

	failing := ChangedCoverageReport{
		Total: ChangedCoverageSummary{ChangedLines: 4, CoveredLines: 1},
		ByRisk: map[string]ChangedCoverageRisk{
			coverageRiskP0: {ChangedLines: 4, CoveredLines: 1, Coverage: 25, Threshold: 85},
		},
	}
	got := ChangedCoverageFailures(failing)
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 P0 failure for below-threshold coverage, got %v", got)
	}
	if !strings.Contains(got[0], "P0 Changed Lines Coverage 25.00% is below 85.00%") {
		t.Fatalf("unexpected failure text: %q", got[0])
	}

	passing := ChangedCoverageReport{
		Total: ChangedCoverageSummary{ChangedLines: 4, CoveredLines: 4},
		ByRisk: map[string]ChangedCoverageRisk{
			coverageRiskP0: {ChangedLines: 4, CoveredLines: 4, Coverage: 100, Threshold: 85, Passed: true},
		},
	}
	if got := ChangedCoverageFailures(passing); got != nil {
		t.Fatalf("expected no failures for passing coverage, got %v", got)
	}
}
