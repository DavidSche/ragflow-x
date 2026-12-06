package engdocs

// The pre-commit hook has exactly one exception: a commit whose index equals HEAD's tree, so
// the staged scan has nothing to read. The rule it bends is `secret-scan.sh`'s "an empty input
// set is never clean", and that rule is correct — a commit whose content was never scanned
// must not look scanned. The exception exists because the alternative was `--no-verify`, i.e.
// the rule pushing the maintainer to switch the rule off (this repository did that twice, and
// recorded both).
//
// The judgement lives in `scripts/git-hooks/amend-only.sh`, which takes three plain words, so
// every combination can be enumerated here — and the hook itself keeps only the job of
// reading the two facts it can read for itself.
//
// 2026-12-06: the first version gated on `GIT_REFLOG_ACTION == "commit (amend)"`, a word git
// 2.52 does not hand to a `pre-commit` hook. The exception was therefore dead — the enum
// below passed because it *supplied* the word, which is testing the branch and not the seam.
// The word is still passed and printed as context, and no longer decides anything;
// `git_hook_pre_commit_test.go` runs the real hook in a throwaway repository to keep that
// seam under test (message-only amend goes through, staged token still blocked).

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

func TestAmendOnlyAllowsNothingButAnUnchangedTree(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}
	if _, lookErr := exec.LookPath("sh"); lookErr != nil {
		t.Skipf("sh is required to run the hook judgement: %v", lookErr)
	}

	// Enumerated, not sampled: 3 (reflog action, recorded but not decisive) × 2 (has HEAD) ×
	// 2 (index equals HEAD). The reflog word must not change the answer — a condition on a
	// fact git does not deliver is a condition that is always false, which reads as "narrow"
	// while meaning "switched off".
	actions := []string{"commit (amend)", "commit", ""}
	allowed, denied := 0, 0
	for _, action := range actions {
		for _, hasHead := range []string{"0", "1"} {
			for _, indexEqualsHead := range []string{"0", "1"} {
				got := runAmendOnly(t, root, action, hasHead, indexEqualsHead)
				// One way through: HEAD exists and the index equals its tree — in that case
				// there is nothing staged to scan, whatever the command was called.
				wantExit := 1
				if hasHead == "1" && indexEqualsHead == "1" {
					wantExit = 0
				}
				if got != wantExit {
					t.Fatalf("amend-only %q head=%s index==head=%s: exit %d, want %d — "+
						"the exception is 'nothing staged relative to HEAD' and must fire "+
						"for nothing else (a fresh repository has no HEAD to compare with, so "+
						"it must still be scanned)", action, hasHead, indexEqualsHead, got, wantExit)
				}
				if wantExit == 0 {
					allowed++
				} else {
					denied++
				}
			}
		}
	}
	if allowed != 3 || denied != 9 {
		t.Fatalf("%d allowed / %d denied of the enumerated combinations; the exception must be "+
			"exactly 'HEAD exists and the index equals it' (3 of 12), and the reflog word must "+
			"not move that line", allowed, denied)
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
