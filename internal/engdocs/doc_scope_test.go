package engdocs

// doc/develop/** 是本地实现档案：decision record、证据、调试笔记。2026-11-28 的
// 政策把它留在作者机器上，只有 doc/specification/** 与 doc/user/** 进发布仓库
// （见 .gitignore 的 /doc/develop/ 与 doc/specification/00 §6）。
//
// 2026-12-02 出了两次同类事故：写文档时用 `git add -f` 绕过 ignore，把 353、354 与
// doc/develop/README.md 一起推上了 main。`git add -f` 是设计上允许的动作，所以义务
// 不在「记得别加」，而在「加了会当场红」。
//
// 这条断言只问一件事：索引里有没有 doc/develop 下的路径。它不看工作区——本地有这些
// 文件是正常的，正是它们的用途。

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEngineeringDocTreeStaysOutOfTheIndex(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}
	// A source archive has no index; the question is unanswerable there, and
	// answering it "no files" would be a green that means nothing.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git is not installed, so the index cannot be inspected: %v", err)
	}
	if err := exec.Command("git", "-C", root, "rev-parse", "--git-dir").Run(); err != nil {
		t.Skipf("this tree has no git index (source archive / exported tarball): %v", err)
	}

	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--", "doc/develop")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files doc/develop: %v", err)
	}
	tracked := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	if len(tracked) == 1 && tracked[0] == "" {
		return // empty: the intended state
	}

	// Name the files, and name the fix. A red that only says "1 violation" makes the
	// next person guess whether the rule is about directories, extensions or owners.
	var b strings.Builder
	b.WriteString("doc/develop/** is a local archive, not part of the published repository (2026-11-28 policy), ")
	b.WriteString("yet the index tracks:\n")
	for _, path := range tracked {
		b.WriteString("  " + filepath.ToSlash(path) + "\n")
	}
	b.WriteString("`git add -f` can override .gitignore, so this is caught here instead. ")
	b.WriteString("Fix: git rm --cached <path> (the working copy stays), then commit the removal.")
	t.Fatal(b.String())
}
