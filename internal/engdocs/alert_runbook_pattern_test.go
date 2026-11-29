package engdocs

// ScenarioID: SC-DOC-003 (second form)
//
// The runbook gate exists because a reference to something absent looks exactly like a
// reference to something fine. Its first version had that defect one level down: it matched
// only the double-quoted YAML scalar, so a `runbook:` value retyped unquoted or single-quoted
// simply disappeared from the scan — the same "a scanner that can be blind is worse than no
// scanner" shape doc/321 §4 records for the secret scan, and the reason `secret-scan.sh` grew
// a `--selftest` of its own.
//
// This is that control experiment for the annotation pattern: every legal scalar form must be
// seen, and the pattern must not invent targets out of neighbouring annotations.

import (
	"sort"
	"strings"
	"testing"
)

func TestAlertRunbookPatternSeesEveryYAMLScalarForm(t *testing.T) {
	body := strings.Join([]string{
		"groups:",
		"  - name: rgx.gateway",
		"    rules:",
		"      - alert: A",
		"        annotations:",
		`          runbook: "doc/operations/runbooks/GatewayPerformanceRunbook.md"`,
		"      - alert: B",
		"        annotations:",
		"          runbook: 'doc/operations/runbooks/ConnectorSyncRunbook.md'",
		"      - alert: C",
		"        annotations:",
		"          runbook: doc/operations/runbooks/ReportAssuranceRunbook.md",
		"      - alert: D",
		"        annotations:",
		"          # runbook: doc/operations/runbooks/GovernanceMetricsRunbook.md",
		"      - alert: E",
		"        annotations:",
		"          runbook:   doc/architecture/08_部署运维与可观测性.md   ",
		"          dashboard: https://grafana.example/d/abc",
	}, "\n")

	var got []string
	for _, match := range alertRunbookTarget.FindAllStringSubmatch(body, -1) {
		if path := alertRunbookTargetPath(match); path != "" {
			got = append(got, path)
		}
	}
	sort.Strings(got)

	want := []string{
		"doc/architecture/08_部署运维与可观测性.md",
		"doc/operations/runbooks/ConnectorSyncRunbook.md",
		"doc/operations/runbooks/GatewayPerformanceRunbook.md",
		"doc/operations/runbooks/GovernanceMetricsRunbook.md",
		"doc/operations/runbooks/ReportAssuranceRunbook.md",
	}
	if len(got) != len(want) {
		t.Fatalf("pattern saw %d target(s) %v, want %d — a scalar form is invisible again, so an annotation can ship unread:\n  want %v",
			len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("target %d is %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	// Controls: the neighbouring `dashboard:` URL is not a runbook target, and a target with no
	// value at all contributes nothing rather than an empty string.
	for _, control := range []string{
		"          dashboard: https://grafana.example/d/abc",
		"          runbook:",
		"          runbookUrl: doc/operations/runbooks/NotThisOne.md",
	} {
		if matches := alertRunbookTarget.FindAllStringSubmatch(control, -1); len(matches) != 0 {
			t.Fatalf("%q was read as a runbook target: %v", control, matches)
		}
	}
}
