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
//
// The second half of the decision arrived on 2026-12-15/16, and it replaced a rule this
// file used to state (macOS on every trigger except a push). Three readings were
// identical — `v0.7.6`'s tag CI, its re-run, and a `workflow_dispatch` probe pinned to
// `macos-14` — each cancelled after exactly 15m01s with an empty `runner_name` and zero
// steps. A job GitHub never hands a machine to is *cancelled*, and a cancelled job
// reddens its whole workflow, so "macOS on pull requests" meant "every PR red for a
// machine nobody was handing out". The rule is now: **no workflow whose green is
// required carries a macOS leg**. The native check lives alone in
// `macos-native.yml`, where its cancellation costs one job.
//
// These assertions are the counterexample to each way that could silently come back: a
// macOS literal in ci.yml, a macOS job in nightly.yml, an isolated check that drifts to
// `-latest` or onto a push/PR trigger (which would put the cancel back in front of every
// change), or an isolated check that quietly loses its step list.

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

// readWorkflow reads one workflow file with its EOL normalized. A checkout is not part
// of the contract: these assertions compare whole lines, so a CRLF working tree (Git for
// Windows defaults to `core.autocrlf=true`) matches nothing and reports "job not found" —
// which is what the Windows runner did on 2026-12-06 while the same commit was green on
// Linux and on this workstation (LF clone). `.gitattributes` pins `*.yml` to LF, but a
// test that can only be green on one EOL setting is a test that depends on the machine.
func readWorkflow(t *testing.T, name string) string {
	t.Helper()
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", name))
	if err != nil {
		t.Fatalf("read .github/workflows/%s: %v", name, err)
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}

func readCIWorkflow(t *testing.T) string {
	t.Helper()
	return readWorkflow(t, "ci.yml")
}

// withoutComments drops whole-line `#` comments. A comment explaining *why* macOS is
// gone must not read as macOS still being there: these assertions are about what the
// workflow asks for, and the reasoning lives in the comments beside it.
func withoutComments(text string) string {
	kept := make([]string, 0, strings.Count(text, "\n")+1)
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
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
		t.Fatalf("job %q not found in the workflow: the matrix is not computed by the job these "+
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
			"The matrix must come from the `go-build-matrix` job (see the comment above it).", body)
	}
	if !strings.Contains(body, "fromJSON(needs.go-build-matrix.outputs.include)") {
		t.Fatalf("go-build does not consume the computed matrix:\n%s\n\n"+
			"Without this, the matrix the picker emits is decoration.", body)
	}

	producer := jobBody(t, workflow, "go-build-matrix")
	for _, want := range []string{"outputs:", "include: ${{ steps.pick.outputs.include }}"} {
		if !strings.Contains(producer, want) {
			t.Fatalf("go-build-matrix does not publish %q", want)
		}
	}
}

// TestCIMatrixCarriesNoMacOSLeg pins that ci.yml — the workflow every push, tag, PR and
// dispatch runs, and whose conclusion gates a release — asks for ubuntu and windows only.
// A macOS entry here is not "extra coverage": on this account it is a job that is
// cancelled for want of a machine, which reddens the run it sits in.
func TestCIMatrixCarriesNoMacOSLeg(t *testing.T) {
	workflow := readCIWorkflow(t)
	producer := jobBody(t, workflow, "go-build-matrix")

	for _, want := range []string{"ubuntu-latest", "windows-latest"} {
		if !strings.Contains(producer, want) {
			t.Fatalf("the matrix picker no longer carries %q:\n%s\n\n"+
				"The two legs that stay are the two classes release.yml itself compiles on.", want, producer)
		}
	}
	if strings.Contains(withoutComments(producer), "macos") {
		t.Fatalf("ci.yml's matrix asks for a macOS runner again:\n%s\n\n"+
			"On 2026-12-15/16 this account was not handed one — three runs, each cancelled "+
			"after 15m01s with an empty runner_name and zero steps — and a cancelled job "+
			"reddens the whole run. The native check belongs in macos-native.yml.", producer)
	}
	if strings.Contains(producer, "if [") {
		t.Fatalf("the matrix picker branches on the event again:\n%s\n\n"+
			"With no macOS leg left there is nothing to skip, and an unconditional list is "+
			"the only version whose green describes every trigger.", producer)
	}
}

// TestNightlyCarriesNoMacOSJob pins the same rule for nightly.yml: the nightly run's
// conclusion is watched as a quality signal, and a macOS leg there would make one
// unassignable machine turn that signal red every night.
func TestNightlyCarriesNoMacOSJob(t *testing.T) {
	workflow := readWorkflow(t, "nightly.yml")
	if strings.Contains(withoutComments(workflow), "macos") {
		t.Fatalf("nightly.yml mentions a macOS runner:\n%s\n\n"+
			"A runner this account cannot be given would redden the nightly every night; the "+
			"check lives in macos-native.yml, whose cancellation costs one job.", workflow)
	}
}

// TestMacOSCheckIsIsolated asserts the isolated workflow still *is* the check: pinned
// image (not `-latest`, which moves under a green run), nightly + manual triggers only
// (so a cancellation never stands in front of a change), and the step list that makes a
// green mean something.
func TestMacOSCheckIsIsolated(t *testing.T) {
	workflow := readWorkflow(t, "macos-native.yml")

	if strings.Contains(withoutComments(workflow), "macos-latest") {
		t.Fatalf("macos-native.yml runs on `macos-latest`:\n%s\n\n"+
			"Pin the image: a green run on a moving image does not describe what it ran on.", workflow)
	}
	if !strings.Contains(workflow, "runs-on: macos-14\n") {
		t.Fatalf("macos-native.yml does not pin `runs-on: macos-14`:\n%s", workflow)
	}
	for _, trigger := range []string{"schedule:", "workflow_dispatch:"} {
		if !strings.Contains(workflow, trigger) {
			t.Fatalf("macos-native.yml lost its %q trigger:\n%s", trigger, workflow)
		}
	}
	for _, forbidden := range []string{"pull_request:", "push:"} {
		if strings.Contains(withoutComments(workflow), forbidden) {
			t.Fatalf("macos-native.yml is triggered by %q:\n%s\n\n"+
				"A cancelled macOS job on a change would be the very red run this split removed.",
				forbidden, workflow)
		}
	}
	for _, want := range []string{"go build ./...", "go vet ./...", "go run ./cmd/gormguard ./internal",
		"/internal/db", "actions/upload-artifact@v7"} {
		if !strings.Contains(workflow, want) {
			t.Fatalf("macos-native.yml no longer runs %q:\n%s\n\n"+
				"An isolated job that lost its steps is a green that checks nothing.", want, workflow)
		}
	}
}
