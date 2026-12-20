package db

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestUserDocCapabilitySync guards the zh/en user manuals for the capabilities
// shipped in v0.7.7 (E1 governance fields/egress gate, E2 change workbench,
// E3 quality layers/feedback closure, notifications, backup/upgrade SOP).
// It is deliberately narrower than prose review: it pins the version header,
// the required UI/API entry points in both languages, and the twin-document
// symmetry that keeps zh-CN and en discoverable.
func TestUserDocCapabilitySync(t *testing.T) {
	version, migration := currentRelease(t)
	read := func(rel string) string {
		t.Helper()
		path := filepath.Join("..", "..", "doc", "user", rel)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data)
	}
	requireAll := func(name, body string, needles ...string) {
		t.Helper()
		for _, needle := range needles {
			if !strings.Contains(body, needle) {
				t.Errorf("%s is missing %q", name, needle)
			}
		}
	}
	forbidAll := func(name, body string, needles ...string) {
		t.Helper()
		for _, needle := range needles {
			if strings.Contains(body, needle) {
				t.Errorf("%s still contains stale text %q", name, needle)
			}
		}
	}

	readme := read("README.md")
	requireAll("doc/user/README.md", readme,
		fmt.Sprintf("> Applies to RAGFlow-X v%s (schema migration v%s and later) | Updated:", version, migration),
		fmt.Sprintf("> 适用版本：RAGFlow-X v%s（迁移 v%s 起）｜ 更新日期：", version, migration),
		"zh-CN/backup-restore-and-upgrade-rollback-sop.md",
		"en/backup-restore-and-upgrade-rollback-sop.md",
	)
	forbidAll("doc/user/README.md", readme, "v0.7.4", "v211")

	guides := map[string]string{
		"zh-CN/user-guide.md": read("zh-CN/user-guide.md"),
		"en/user-guide.md":    read("en/user-guide.md"),
	}
	for name, guide := range guides {
		requireAll(name, guide,
			"> "+map[bool]string{true: "适用版本：", false: "Applies to: "}[strings.HasPrefix(name, "zh-CN")]+fmt.Sprintf("RAGFlow-X v%s", version),
			"/api/v1/knowledge-lifecycle/governance-defaults",
			"409 / 41180",
			"403 / 42262",
			"403 / 42263",
			"/notifications",
			"backup-restore/rgx_backup.py",
			"rpo_seconds_at_backup",
			"rto_seconds",
			"backup-restore-and-upgrade-rollback-sop.md",
		)
		forbidAll(name, guide, "v0.7.4", "schema migration v211")
	}
	zhGuide := guides["zh-CN/user-guide.md"]
	requireAll("zh-CN/user-guide.md", zhGuide,
		"治理字段", "知识健康", "知识变更工作台", "知识质量三层指标", "质量门禁", "无法判定",
		"待确认退役", "确认用例", "通知中心与订阅", "通知订阅")
	enGuide := guides["en/user-guide.md"]
	requireAll("en/user-guide.md", enGuide,
		"Governance fields", "Knowledge health", "Knowledge change workbench",
		"Knowledge quality layers", "Quality gates", "Indeterminate",
		"Pending retirement confirmation", "Confirm case", "Notification centre and subscriptions",
		"Notification subscriptions")

	scenarioDocs := map[string]string{
		"zh-CN/scenario-template-best-practices.md": read("zh-CN/scenario-template-best-practices.md"),
		"en/scenario-template-best-practices.md":    read("en/scenario-template-best-practices.md"),
	}
	// The scenario guide is UI-facing and does not mention the API path; verify
	// the pending/suggestion contract instead of inventing an API reference.
	for name, body := range scenarioDocs {
		requireAll(name, body, fmt.Sprintf("RAGFlow-X v%s", version), "policy-compliance", "quality-system", "365")
		if name == "zh-CN/scenario-template-best-practices.md" {
			requireAll(name, body, "只是建议", "不会自动标成已确认", "工作区默认策略优先")
		} else {
			requireAll(name, body, "suggestions only", "never as already confirmed", "Workspace default policy wins")
		}
		forbidAll(name, body, "v0.6.1", "适用版本：RAGFlow-X v0.6.1")
	}

	matrixDocs := map[string]string{
		"zh-CN/permission-matrix.md": read("zh-CN/permission-matrix.md"),
		"en/permission-matrix.md":    read("en/permission-matrix.md"),
	}
	for name, body := range matrixDocs {
		requireAll(name, body, "v1.20", "2026-12-20", "knowledge-lifecycle", "eval-judge")
		forbidAll(name, body, "2026-12-12", "v1.19")
	}
	forbidAll("zh-CN/permission-matrix.md", matrixDocs["zh-CN/permission-matrix.md"], "迁移 219 口径")
	forbidAll("en/permission-matrix.md", matrixDocs["en/permission-matrix.md"], "schema 219")

	opsDocs := map[string]string{
		"zh-CN/operations-runbook-and-failure-drill-sop.md": read("zh-CN/operations-runbook-and-failure-drill-sop.md"),
		"en/operations-runbook-and-failure-drill-sop.md":    read("en/operations-runbook-and-failure-drill-sop.md"),
	}
	for name, body := range opsDocs {
		requireAll(name, body,
			"backup-restore-and-upgrade-rollback-sop.md",
			"/api/v1/quality/layers",
			"/api/v1/eval-cases/:id/confirm",
			"indeterminate", "skipped", "validation_eval_set_id")
	}
	forbidAll("en/operations-runbook-and-failure-drill-sop.md", opsDocs["en/operations-runbook-and-failure-drill-sop.md"], "through migration 219")
}
