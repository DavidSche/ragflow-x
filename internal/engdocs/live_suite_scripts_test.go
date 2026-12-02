package engdocs

// 发布门禁的 live 层是一份清单：「哪七件事必须在真实部署上绿」。清单的三列写着脚本路径，
// 而 2026-11-29 给 v0.6.6 跑 `--tier all` 时发现：这七条路径全部指向 `tmp/` 与
// `localenv/probes/` 两个被 gitignore 的目录。
//
//   - 干净工作树上四行直接 MISSING（脚本不存在），其余三行能跑只是因为本机恰好有文件；
//   - pre-push 只接受 `releasable=true`，而 releasable 要求全部 required 行 PASS；
//   - 于是「releasable」这句话只在作者本机成立，任何别的机器、包括 CI，都复现不出来。
//
// 这不是「脚本还没写完」，是**清单点名了一个只存在于一台机器上的输入**。同一个缺陷在
// doc/322 R-04 与 334 的 s36 上已经出现过两次（「一个只在人记得时才存在的检查等于注释」），
// 这次的形式是「一个只在本机存在的输入让门禁的绿无法被第二个人验证」。
//
// 修它需要把那七个脚本搬进仓库——它们写死了演练主机与口令变量，搬之前要脱敏，属于单独一轮。
// 所以本轮做两件可以立刻做对的事：
//
//   1. 把「哪些路径是未跟踪的」变成一份**只许缩小的债表**（live_suite_scripts_debt.json）：
//      新出现一个未跟踪路径立刻红；债表里的路径一旦被提交进仓库，也必须立刻从表里删掉
//      ——否则这张表在说谎，而一张会说谎的债表和没有债表没区别。
//   2. 行数带地板：清单被改名 / 被清空 / 解析不到行时，不许读成「没有未跟踪路径」。

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	liveSuiteManifest = "scripts/release-gate/suites.tsv"
	liveSuiteDebtFile = "internal/engdocs/live_suite_scripts_debt.json"
	// The floor only ever grows: it is the guard against "the manifest lost rows and now
	// reports the same green as a manifest whose scripts are all tracked". 12 is the
	// current row count after the five tmp/localenv rows moved into the repository
	// (2026-12-02); a new suite must raise it, not leave it behind.
	liveSuiteScriptFloor = 12
)

type liveSuiteRow struct {
	ID      string
	Profile string
	Script  string
	Desc    string
	Cmd     string
}

type liveSuiteDebt struct {
	Why       string   `json:"why"`
	Untracked []string `json:"untracked"`
}

// parseLiveSuiteManifest reads the manifest as tab-separated rows. A row with fewer than
// five fields is returned as malformed instead of being skipped: a manifest that lost its
// columns would otherwise parse to zero rows and the floor below is the only thing left
// between that and a green.
func parseLiveSuiteManifest(text string) (rows []liveSuiteRow, malformed []string) {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 5 {
			malformed = append(malformed, trimmed)
			continue
		}
		rows = append(rows, liveSuiteRow{
			ID:      strings.TrimSpace(fields[0]),
			Profile: strings.TrimSpace(fields[1]),
			Script:  strings.TrimSpace(fields[2]),
			Desc:    strings.TrimSpace(fields[3]),
			Cmd:     strings.TrimSpace(fields[4]),
		})
	}
	return rows, malformed
}

// liveSuiteScriptProblems is the whole judgement, kept pure so the control case below can
// feed it rows that this repository does not contain.
func liveSuiteScriptProblems(rows []liveSuiteRow, malformed []string, tracked map[string]bool, debt []string) []string {
	var problems []string
	for _, bad := range malformed {
		problems = append(problems, "manifest row has fewer than five tab-separated fields: "+bad)
	}
	if len(rows) < liveSuiteScriptFloor {
		problems = append(problems, fmt.Sprintf("the manifest names %d live suite(s), fewer than the floor of %d",
			len(rows), liveSuiteScriptFloor)+
			" — a manifest that lost rows reports the same green as one whose scripts are all tracked")
	}
	debtSet := make(map[string]bool, len(debt))
	for _, path := range debt {
		debtSet[path] = true
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		seen[row.Script] = true
		if !tracked[row.Script] && !debtSet[row.Script] {
			problems = append(problems, row.ID+" names "+row.Script+
				", which is not tracked by git and not declared in "+liveSuiteDebtFile+
				" — a suite script that only exists on one machine makes 'releasable' a claim about that machine")
		}
	}
	for _, path := range debt {
		if tracked[path] {
			problems = append(problems, path+" is tracked now: remove it from "+liveSuiteDebtFile+
				" — a debt list that keeps a paid debt is telling the next reader the hole is still open")
		}
		if !seen[path] {
			problems = append(problems, path+" is declared in "+liveSuiteDebtFile+
				" but no manifest row names it: the debt list is describing a manifest that no longer exists")
		}
	}
	return problems
}

func TestLiveSuiteScriptsAreEitherTrackedOrDeclaredDebt(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(liveSuiteManifest)))
	if err != nil {
		t.Fatalf("read %s: %v — the live tier cannot be run at all without its manifest", liveSuiteManifest, err)
	}
	rows, malformed := parseLiveSuiteManifest(string(manifestBytes))

	debtBytes, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(liveSuiteDebtFile)))
	if err != nil {
		t.Fatalf("read %s: %v — every untracked suite script must be named there, so an unreadable "+
			"debt list is the same failure as an undeclared one", liveSuiteDebtFile, err)
	}
	var debt liveSuiteDebt
	if err := json.Unmarshal(debtBytes, &debt); err != nil {
		t.Fatalf("parse %s: %v", liveSuiteDebtFile, err)
	}
	if strings.TrimSpace(debt.Why) == "" {
		t.Fatalf("%s has no `why` field: a debt list without its reason is read as an oversight, "+
			"and the next reader deletes it", liveSuiteDebtFile)
	}

	// Resolve trackedness for the manifest rows *and* the debt entries: the "this debt is
	// paid" half has to look at the debt path itself, not at whichever paths the manifest
	// happens to name. (Before this, a debt entry naming a tracked file that no row names
	// was reported only as "no manifest row names it" — two problems collapsed into one.)
	paths := make([]string, 0, len(rows)+len(debt.Untracked))
	for _, row := range rows {
		paths = append(paths, row.Script)
	}
	paths = append(paths, debt.Untracked...)
	tracked := make(map[string]bool, len(paths))
	for _, path := range paths {
		if _, ok := tracked[path]; ok {
			continue
		}
		cmd := exec.Command("git", "-C", root, "ls-files", "--error-unmatch", path)
		cmd.Stdout = nil
		cmd.Stderr = nil
		if err := cmd.Run(); err == nil {
			tracked[path] = true
			continue
		}
		if _, lookErr := exec.LookPath("git"); lookErr != nil {
			t.Skipf("git is required to tell a tracked script from a machine-local one: %v", lookErr)
		}
		tracked[path] = false
	}

	if problems := liveSuiteScriptProblems(rows, malformed, tracked, debt.Untracked); len(problems) > 0 {
		t.Fatalf("%s", strings.Join(problems, "\n"))
	}
}

// TestLiveSuiteScriptDebtBites is the control: the judgement above has to reject a row whose
// script exists nowhere, accept the same row once it is declared, and reject the declaration
// once the script is tracked. Without this, a green over the real manifest proves only that
// the real manifest happens to match whatever the code does.
func TestLiveSuiteScriptDebtBites(t *testing.T) {
	rows := []liveSuiteRow{{ID: "live.api.demo", Profile: "release", Script: "tmp/demo_probe.py"}}
	rows = append(rows, liveSuiteRow{ID: "live.api.tracked", Profile: "always", Script: "scripts/demo.py"})
	for i := len(rows); i < liveSuiteScriptFloor; i++ {
		rows = append(rows, liveSuiteRow{ID: "live.api.filler" + string(rune('a'+i)), Profile: "always", Script: "scripts/demo.py"})
	}
	tracked := map[string]bool{"scripts/demo.py": true}

	if problems := liveSuiteScriptProblems(rows, nil, tracked, nil); len(problems) != 1 ||
		!strings.Contains(problems[0], "tmp/demo_probe.py") {
		t.Fatalf("an undeclared untracked script must be exactly one problem naming it, got %v", problems)
	}
	if problems := liveSuiteScriptProblems(rows, nil, tracked, []string{"tmp/demo_probe.py"}); len(problems) != 0 {
		t.Fatalf("declaring the script settles the debt, got %v", problems)
	}
	if problems := liveSuiteScriptProblems(rows, nil, tracked, []string{"tmp/demo_probe.py", "scripts/demo.py"}); len(problems) != 1 ||
		!strings.Contains(problems[0], "is tracked now") {
		t.Fatalf("a paid debt must be reported as stale, got %v", problems)
	}
	if problems := liveSuiteScriptProblems(rows, nil, tracked, []string{"tmp/demo_probe.py", "tmp/gone_probe.py"}); len(problems) != 1 ||
		!strings.Contains(problems[0], "no manifest row names it") {
		t.Fatalf("a debt entry the manifest no longer names must be reported, got %v", problems)
	}
	if problems := liveSuiteScriptProblems(rows[:2], nil, tracked, []string{"tmp/demo_probe.py"}); len(problems) != 1 ||
		!strings.Contains(problems[0], "fewer than the floor") {
		t.Fatalf("a shrunk manifest must be reported, got %v", problems)
	}
	if problems := liveSuiteScriptProblems(rows, []string{"broken row"}, tracked, []string{"tmp/demo_probe.py"}); len(problems) != 1 ||
		!strings.Contains(problems[0], "fewer than five") {
		t.Fatalf("a malformed row must be reported instead of skipped, got %v", problems)
	}
}
