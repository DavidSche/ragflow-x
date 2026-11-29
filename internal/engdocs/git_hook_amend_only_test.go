package engdocs

// The pre-commit hook has exactly one exception: `git commit --amend` that stages nothing.
// The rule it bends is `secret-scan.sh`'s "an empty input set is never clean", and that rule
// is correct — a commit whose content was never scanned must not look scanned. The exception
// exists because the alternative was `--no-verify`, i.e. the rule pushing the maintainer to
// switch the rule off (this repository did that once, 2026-11-29, and recorded it).
//
// Manual controls were run when the branch was written. They are not enough: an exception
// that only stays narrow while someone remembers to re-check it is the failure mode the rest
// of this package exists to catch. The judgement therefore lives in
// `scripts/git-hooks/amend-only.sh`, which takes three plain words, so all eight combinations
// can be enumerated here — and the hook itself keeps only the job of asking git for those
// three words.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func runAmendOnly(t *testing.T, root string, args ...string) int {
	t.Helper()
	cmd := exec.Command("sh", append([]string{filepath.FromSlash("scripts/git-hooks/amend-only.sh")}, args...)...)
	cmd.Dir = root
	cmd.Env = os.Environ()
	err := cmd.Run()
	if err == nil {
		return 0
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode()
	}
	t.Skipf("cannot run the hook judgement on this machine: %v", err)
	return -1
}

func TestAmendOnlyAllowsExactlyOneCombination(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}
	if _, lookErr := exec.LookPath("sh"); lookErr != nil {
		t.Skipf("sh is required to run the hook judgement: %v", lookErr)
	}

	// Enumerated, not sampled: 2 (reflog action) × 2 (has HEAD) × 2 (index equals HEAD).
	actions := []struct {
		reflog string
		amend  bool
	}{
		{"commit (amend)", true},
		{"commit", false},
		{"", false},
	}
	allowed := 0
	for _, action := range actions {
		for _, hasHead := range []string{"0", "1"} {
			for _, indexClean := range []string{"0", "1"} {
				got := runAmendOnly(t, root, action.reflog, hasHead, indexClean)
				wantExit := 1
				if action.amend && hasHead == "1" && indexClean == "1" {
					wantExit = 0
				}
				if got != wantExit {
					t.Fatalf("amend-only %q head=%s index==head=%s: exit %d, want %d — "+
						"the exception must fire only for an amend over an unchanged tree, "+
						"and must fire for nothing else", action.reflog, hasHead, indexClean, got, wantExit)
				}
				if wantExit == 0 {
					allowed++
				}
			}
		}
	}
	if allowed != 1 {
		t.Fatalf("%d of the enumerated combinations were allowed; the hook has to have exactly one way through", allowed)
	}
}

// TestAmendOnlyRefusesAFabricatedArgumentCount keeps the shell's own guard honest: a caller
// that forgets an argument must not be read as "amend" or as "scan normally" by accident.
func TestAmendOnlyRefusesAFabricatedArgumentCount(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}
	if _, lookErr := exec.LookPath("sh"); lookErr != nil {
		t.Skipf("sh is required to run the hook judgement: %v", lookErr)
	}
	for _, args := range [][]string{nil, {"commit (amend)"}, {"commit (amend)", "1"}, {"commit (amend)", "1", "1", "extra"}} {
		if got := runAmendOnly(t, root, args...); got != 2 {
			t.Fatalf("amend-only %v: exit %d, want 2 (a usage error must not be mistaken for a verdict)", args, got)
		}
	}
}
