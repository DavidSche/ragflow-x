package engdocs

// ScenarioID: SC-CI-001
//
// `ci.yml`'s `go-build` job used to carry a three-entry matrix with `macos-latest`
// hardcoded. macOS is the slowest runner in that matrix, and a push to `main` is the
// most frequent event, so the leg ran on every push even though the branch it lands on
// was already covered by the pull request that produced it. The choice is now data:
// a `go-build-matrix` job emits the matrix `include` and `go-build` consumes it.
//
// A comment cannot hold that decision. If someone pastes `- os: macos-latest` back into
// `go-build`, the cost returns silently — nothing fails, the pipeline just takes longer.
// These assertions are the counterexample: they name the two conditions the decision
// depends on (event `push` *and* ref `refs/heads/main`) and require macOS to sit on the
// other side of them.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lineOffsets splits text into lines, keyed by the byte offset each line starts at, so
// an assertion can name a line and still slice the original text.
func lineOffsets(text string) map[int]string {
	out := map[int]string{}
	on := 0
	for _, line := range strings.Split(text, "\n") {
		out[on] = line
		on += len(line) + 1
	}
	return out
}

func readCIWorkflow(t *testing.T) string {
	t.Helper()
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read .github/workflows/ci.yml: %v", err)
	}
	// A checkout is not part of the contract. These assertions compare a line to
	// `"  go-build:"` exactly, so a CRLF working tree (Git for Windows defaults to
	// `core.autocrlf=true`) matches nothing and reports "job not found" — which is
	// what the Windows runner did on 2026-12-06 while the same commit was green on
	// Linux and on this workstation (LF clone). `.gitattributes` now pins `*.yml`
	// to LF, but a test that can only be green on one EOL setting is a test that
	// depends on the machine; normalize here as well.
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}

// jobBody returns the YAML text of one top-level job, from its `  <id>:` line up to the
// next line that starts a new top-level job (`  <id>:` at two-space indent) or EOF.
func jobBody(t *testing.T, workflow, id string) string {
	t.Helper()
	lines := strings.Split(workflow, "\n")
	start := -1
	for i, line := range lines {
		if line == "  "+id+":" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("job %q not found in ci.yml: the matrix is not computed by the job these "+
			"assertions describe", id)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") &&
			strings.HasSuffix(strings.TrimSpace(line), ":") && !strings.HasPrefix(line, "    ") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

// TestGoBuildMatrixIsComputedRatherThanHardcoded pins the shape: the expensive leg must
// not be a literal in the job that runs it.
func TestGoBuildMatrixIsComputedRatherThanHardcoded(t *testing.T) {
	workflow := readCIWorkflow(t)
	body := jobBody(t, workflow, "go-build")

	if strings.Contains(body, "- os: macos-latest") {
		t.Fatalf("go-build hardcodes `- os: macos-latest`:\n%s\n\n"+
			"The matrix must come from the `go-build-matrix` job, or the macOS leg runs on "+
			"every push to main again (see the comment above `go-build-matrix`).", body)
	}
	if !strings.Contains(body, "fromJSON(needs.go-build-matrix.outputs.include)") {
		t.Fatalf("go-build does not consume the computed matrix:\n%s\n\n"+
			"Without this, the condition that skips macOS on main pushes is decoration.", body)
	}

	producer := jobBody(t, workflow, "go-build-matrix")
	for _, want := range []string{"outputs:", "include: ${{ steps.pick.outputs.include }}"} {
		if !strings.Contains(producer, want) {
			t.Fatalf("go-build-matrix does not publish %q", want)
		}
	}
}

// TestGoBuildSkipsMacOSOnlyOnMainPushes pins the *condition*, not just the mechanism.
// Both halves matter: `push` alone would drop macOS on tag pushes (release builds), and
// `refs/heads/main` alone would drop it on PRs whose base branch is evaluated the same
// way. The rule is the conjunction.
func TestGoBuildSkipsMacOSOnlyOnMainPushes(t *testing.T) {
	workflow := readCIWorkflow(t)
	producer := jobBody(t, workflow, "go-build-matrix")

	ifAt := strings.Index(producer, "if [")
	thenAt := strings.Index(producer, "; then")
	elseAt := -1
	for offset, line := range lineOffsets(producer) {
		if strings.TrimSpace(line) == "else" && offset > thenAt {
			elseAt = offset
			break
		}
	}
	if ifAt < 0 || thenAt < 0 || elseAt < 0 || thenAt < ifAt || elseAt < thenAt {
		t.Fatalf("the matrix picker has no `if …; then … else …` shape:\n%s", producer)
	}
	condition := producer[ifAt:thenAt]
	for _, want := range []string{"github.event_name", "push", "github.ref", "refs/heads/main"} {
		if !strings.Contains(condition, want) {
			t.Fatalf("the skip condition does not name %q:\n%s", want, condition)
		}
	}
	if strings.Contains(condition, "macos") {
		t.Fatalf("macOS appears in the `then` branch, so it is included exactly when it "+
			"was meant to be skipped:\n%s", condition)
	}
	if !strings.Contains(producer[thenAt:elseAt], "windows") {
		t.Fatalf("the `then` branch should keep the cheap legs (ubuntu + windows):\n%s",
			producer[thenAt:elseAt])
	}
	if !strings.Contains(producer[elseAt:], "macos") {
		t.Fatalf("macOS is missing from the `else` branch, so pull requests and tags lose "+
			"the coverage this change was supposed to preserve:\n%s", producer[elseAt:])
	}
}
