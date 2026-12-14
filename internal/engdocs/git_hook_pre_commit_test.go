package engdocs

// The pre-commit hook has one exception: a commit whose index equals HEAD's tree — there is
// nothing staged for the scan to read. The judgement lives in `amend-only.sh` and is
// enumerated below; this file is the other half, the part that was missing.
//
// `git_hook_amend_only_test.go` feeds the judgement three words. That tests the branch, not
// the seam where git is supposed to hand the words over — and the seam was broken: the first
// version required `GIT_REFLOG_ACTION == "commit (amend)"`, which git 2.52 does not deliver
// to a `pre-commit` hook, so the exception never fired and fixing a commit message cost a
// `--no-verify`. A test that runs the real hook in a real repository would have caught it,
// because it asks the same question a maintainer asks: "does this command go through?"
//
// Two directions, both mandatory: the amend must go through, and a staged token must still
// be blocked (an exception that widens until it swallows the rule is the failure this whole
// package exists to catch).

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// hookRepo builds a throwaway repository that carries this repository's hook and scanner, so
// the run exercises the shipped files rather than a copy written for the test.
func hookRepo(t *testing.T) string {
	t.Helper()
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}
	for _, bin := range []string{"git", "bash", "sh"} {
		if _, lookErr := exec.LookPath(bin); lookErr != nil {
			t.Skipf("%s is required to run the hook for real: %v", bin, lookErr)
		}
	}

	dir := t.TempDir()
	if out, err := gitIn(t, dir, "init", "-q", "."); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	// The hook reads `scripts/git-hooks/amend-only.sh` and `scripts/secret-scan.sh` from the
	// working tree, so the temp repository needs those exact paths.
	for _, rel := range []string{
		"scripts/secret-scan.sh",
		"scripts/git-hooks/pre-commit",
		"scripts/git-hooks/amend-only.sh",
		"scripts/release-gate/develop-index.sh",
	} {
		src := filepath.Join(root, filepath.FromSlash(rel))
		raw, readErr := os.ReadFile(src)
		if readErr != nil {
			t.Fatalf("read %s: %v", rel, readErr)
		}
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o755); mkErr != nil {
			t.Fatalf("mkdir for %s: %v", rel, mkErr)
		}
		if writeErr := os.WriteFile(dst, raw, 0o755); writeErr != nil {
			t.Fatalf("write %s: %v", rel, writeErr)
		}
	}
	if out, err := gitIn(t, dir, "config", "core.hooksPath", "scripts/git-hooks"); err != nil {
		t.Fatalf("set core.hooksPath: %v\n%s", err, out)
	}
	return dir
}

func gitIn(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	full := append([]string{
		"-c", "user.email=hooktest@example.invalid",
		"-c", "user.name=hooktest",
		"-c", "commit.gpgsign=false",
	}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestPreCommitLetsAMessageOnlyAmendThrough(t *testing.T) {
	dir := hookRepo(t)

	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("clean content\n"), 0o644); err != nil {
		t.Fatalf("write notes.md: %v", err)
	}
	if out, err := gitIn(t, dir, "add", "notes.md"); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := gitIn(t, dir, "commit", "-q", "-m", "first"); err != nil {
		t.Fatalf("the first commit must go through (nothing suspicious is staged): %v\n%s", err, out)
	}

	// The case that used to need `--no-verify`.
	out, err := gitIn(t, dir, "commit", "--amend", "-q", "-m", "first, message fixed")
	if err != nil {
		t.Fatalf("a message-only amend was blocked:\n%s\n\nThis is the failure the exception "+
			"exists to prevent: the maintainer's only remaining route is `--no-verify`, which "+
			"switches the rule off entirely.", out)
	}
	if !strings.Contains(out, "nothing staged relative to HEAD") && out != "" {
		t.Logf("amend output (the hook is silent on success unless it explains itself):\n%s", out)
	}

	logOut, err := gitIn(t, dir, "log", "-1", "--format=%s")
	if err != nil {
		t.Fatalf("git log: %v\n%s", err, logOut)
	}
	if got := strings.TrimSpace(logOut); got != "first, message fixed" {
		t.Fatalf("the amend did not rewrite the message: %q", got)
	}
}

func TestPreCommitStillBlocksAStagedToken(t *testing.T) {
	dir := hookRepo(t)

	// Assembled at runtime: this file is not exempt from the scanner (only secret-scan.sh and
	// the hook are), so a literal token here would make the repository itself dirty.
	token := "ghp_" + strings.Repeat("SyntheticNotReal", 3) + "0"
	if err := os.WriteFile(filepath.Join(dir, "leak.txt"), []byte("token = "+token+"\n"), 0o644); err != nil {
		t.Fatalf("write leak.txt: %v", err)
	}
	if out, err := gitIn(t, dir, "add", "leak.txt"); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}

	out, err := gitIn(t, dir, "commit", "-q", "-m", "this must not land")
	if err == nil {
		t.Fatalf("a staged credential was committed:\n%s\n\nThe exception must let through an "+
			"unchanged tree only; a commit that stages content still gets scanned.", out)
	}
	if !strings.Contains(out, "secret-scan blocked the commit") {
		t.Fatalf("the commit was refused, but not by the scanner:\n%s", out)
	}
	if _, statErr := gitIn(t, dir, "rev-parse", "--verify", "-q", "HEAD"); statErr == nil {
		t.Fatalf("HEAD exists after a blocked commit, so something was recorded anyway")
	}
}

// The hook's second guard: doc/develop/README.md §5. No CI row can read that table — /doc/develop/
// is gitignored, so a clean checkout has no table and s37.develop-index can only answer N/A there.
// A stale row is therefore invisible until the release run that overlays doc/ onto a clone, which is
// how the doc/develop/414 document shipped with no row. These are the guard's whole claim, and they
// are tested by running the shipped hook in a real repository, the same way the amend exception is.
func TestPreCommitRefusesAStaleDevelopIndex(t *testing.T) {
	dir := hookRepo(t)
	requirePython(t)

	base := time.Now()
	twoRows := "| 编号 | 文档 | 类型 |\n|---|---|---|\n" +
		"| 300 | [plan](./300-plan.md) | 方案稿 |\n" +
		"| 301 | [plan](./301-plan.md) | 方案稿 |\n"

	writeTimedFile(t, dir, "doc/develop/300-plan.md", "plan\n", base.Add(-time.Hour))
	writeTimedFile(t, dir, "doc/develop/301-plan.md", "plan\n", base.Add(-time.Hour))
	writeTimedFile(t, dir, "doc/develop/README.md", twoRows, base.Add(-30*time.Minute))

	commit := func(msg string) (string, error) {
		t.Helper()
		if out, err := gitIn(t, dir, "add", "-A"); err != nil {
			t.Fatalf("git add: %v\n%s", err, out)
		}
		return gitIn(t, dir, "commit", "-q", "-m", msg)
	}

	// ① in sync: a commit goes through and the guard says nothing at all. It runs on the success
	// path of every commit, so an update that announced itself here would be switched off.
	writeTimedFile(t, dir, "code.txt", "first\n", base)
	out, err := commit("in sync")
	if err != nil {
		t.Fatalf("a commit with a fresh index was blocked:\n%s", out)
	}
	if strings.Contains(out, "develop index") {
		t.Fatalf("the guard printed something while the index was in sync:\n%s", out)
	}

	// ② a document newer than the table with no row — the defect this guard exists for. The hook
	// repeats the check's own sentence, so the rule still lives in one file.
	writeTimedFile(t, dir, "doc/develop/302-review.md", "review\n", base.Add(3*time.Minute))
	out, err = commit("a document with no row")
	if err == nil {
		t.Fatalf("a document newer than §5 was committed with no row:\n%s", out)
	}
	if !strings.Contains(out, "302 在 disk 上有文档，表里没有行") {
		t.Fatalf("the commit was refused, but not by the index check:\n%s", out)
	}
	if !strings.Contains(out, "§5 is stale") {
		t.Fatalf("the hook refused without saying how to fix it:\n%s", out)
	}

	// ③ the row is there but points at a file that is gone: same refusal, one layer later. The
	// table is written *older* than the document, which is the ordinary case (the doc is edited last).
	writeTimedFile(t, dir, "doc/develop/README.md",
		twoRows+"| 302 | [review](./302-review-renamed.md) | 评审意见 |\n", base.Add(time.Minute))
	out, err = commit("a row pointing at nothing")
	if err == nil || !strings.Contains(out, "302 的行指向一个不存在的文件") {
		t.Fatalf("a row with a dangling link was not refused:\n%s", out)
	}

	// ④ the link fixed: the commit goes through. A reminder that cannot be satisfied is a rule
	// people route around, so the satisfied direction is part of the test.
	writeTimedFile(t, dir, "doc/develop/README.md",
		twoRows+"| 302 | [review](./302-review.md) | 评审意见 |\n", base.Add(2*time.Minute))
	if out, err = commit("the link fixed"); err != nil {
		t.Fatalf("a repaired index was still refused:\n%s", out)
	}
}

func requirePython(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"python3", "python", "py"} {
		if _, err := exec.LookPath(bin); err == nil {
			return
		}
	}
	t.Skip("develop-index.sh needs python on PATH to read the table")
}

func writeTimedFile(t *testing.T, repo, rel, body string, mtime time.Time) {
	t.Helper()
	path := filepath.Join(repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("set mtime of %s: %v", rel, err)
	}
}
