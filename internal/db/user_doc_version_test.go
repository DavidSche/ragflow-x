package db

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestUserDocVersionHeadings pins the two operator SOPs — and their audit
// companions — to the release and schema they actually describe.
//
// Both runbooks open with a line an operator reads *before* installing:
// "适用版本：RAGFlow-X vX.Y.Z（迁移 vNNN 起）" / "Applies to: RAGFlow-X vX.Y.Z
// (schema migration vNNN and later)", and restate the expected schema right
// after the upgrade step. Those three lines had drifted to v0.5.3 / migration 166
// long after the code moved on, and nothing said so: the permission matrix has a
// doc-sync test, the runbooks had none. A stale "applies to" line is worse than
// no line — it tells an operator a runbook does not cover their release, or (with
// an old expected schema) that a correct upgrade failed.
//
// The truth comes from the same two places the release uses: the newest released
// heading in CHANGELOG.md and LatestMigrationVersion(). A rephrased sentence fails
// this test rather than silently escaping it, so the phrasing is a contract.
func TestUserDocVersionHeadings(t *testing.T) {
	version, migration := currentRelease(t)

	// Group 1 is the product version, group 2 the schema migration.
	zhHeader := regexp.MustCompile(`适用版本：RAGFlow-X v(\d+\.\d+\.\d+)（迁移 v(\d+) 起`)
	zhExpected := regexp.MustCompile(`确认迁移版本与预期一致：v(\d+\.\d+\.\d+) 应为 \*\*(\d+)\*\*`)
	enHeader := regexp.MustCompile(`Applies to: RAGFlow-X v(\d+\.\d+\.\d+) \(schema migration v(\d+) and later\)`)
	enExpected := regexp.MustCompile(`v(\d+\.\d+\.\d+) brings the schema to\s+\*\*(\d+)\*\*`)

	cases := []struct {
		doc  string
		what string
		res  []*regexp.Regexp
	}{
		{
			doc:  filepath.Join("..", "..", "doc", "user", "zh-CN", "operations-runbook-and-failure-drill-sop.md"),
			what: "zh ops runbook",
			res:  []*regexp.Regexp{zhHeader, zhExpected},
		},
		{
			doc:  filepath.Join("..", "..", "doc", "user", "en", "operations-runbook-and-failure-drill-sop.md"),
			what: "en ops runbook",
			res:  []*regexp.Regexp{enHeader, enExpected},
		},
		{
			doc:  filepath.Join("..", "..", "doc", "user", "zh-CN", "audit-chain-backup-and-repair-sop.md"),
			what: "zh audit SOP",
			res:  []*regexp.Regexp{zhHeader},
		},
		{
			doc:  filepath.Join("..", "..", "doc", "user", "en", "audit-chain-backup-and-repair-sop.md"),
			what: "en audit SOP",
			res:  []*regexp.Regexp{enHeader},
		},
		{
			doc:  filepath.Join("..", "..", "doc", "user", "zh-CN", "backup-restore-and-upgrade-rollback-sop.md"),
			what: "zh backup/rollback SOP",
			res:  []*regexp.Regexp{zhHeader},
		},
		{
			doc:  filepath.Join("..", "..", "doc", "user", "en", "backup-restore-and-upgrade-rollback-sop.md"),
			what: "en backup/rollback SOP",
			res:  []*regexp.Regexp{enHeader},
		},
	}

	for _, c := range cases {
		raw, err := os.ReadFile(c.doc)
		if err != nil {
			t.Fatalf("%s: read: %v", c.what, err)
		}
		doc := string(raw)
		for _, re := range c.res {
			found := re.FindAllStringSubmatch(doc, -1)
			if len(found) == 0 {
				t.Errorf("%s: no line matching %q — the SOP must state the version and schema it describes", c.what, re.String())
				continue
			}
			for _, m := range found {
				if m[1] != version {
					t.Errorf("%s: states version v%s, the newest released version is v%s (%q)", c.what, m[1], version, strings.TrimSpace(m[0]))
				}
				if m[2] != migration {
					t.Errorf("%s: states schema migration v%s, LatestMigrationVersion() is v%s (%q)", c.what, m[2], migration, strings.TrimSpace(m[0]))
				}
			}
		}
	}

	// The install step used to claim "本版本不提供容器镜像 / no container image is
	// published" while release.yml builds and pushes a multi-arch image by default
	// (PUSH_IMAGE != "false"). An operator reading that would set up a container
	// deployment believing no image exists. Keep the claim out of both runbooks.
	forbidden := []string{"不提供容器镜像", "no container image is published"}
	for _, c := range cases[:2] {
		raw, err := os.ReadFile(c.doc)
		if err != nil {
			t.Fatalf("%s: read: %v", c.what, err)
		}
		// Wrapped prose splits the phrase across lines in the English runbook.
		flat := strings.Join(strings.Fields(string(raw)), " ")
		for _, f := range forbidden {
			if strings.Contains(flat, f) {
				t.Errorf("%s: says %q, but a release publishes a multi-arch image unless PUSH_IMAGE=false", c.what, f)
			}
		}
	}
}

// currentRelease reads the newest released section heading from CHANGELOG.md —
// "## [0.7.4] - 2026-12-08" — skipping "## [Unreleased]". It is the single source
// of truth for the product version (README badges, swagger.json and the SOP
// headers are copies of it).
func currentRelease(t *testing.T) (version string, migration string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatalf("read CHANGELOG.md: %v", err)
	}
	re := regexp.MustCompile(`(?m)^## \[(\d+\.\d+\.\d+)\]`)
	m := re.FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatalf("CHANGELOG.md has no released version heading (## [x.y.z])")
	}
	return m[1], strconv.FormatInt(LatestMigrationVersion(), 10)
}
