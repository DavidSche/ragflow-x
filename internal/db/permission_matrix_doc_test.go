package db

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestPermissionMatrixDocSync guards that the user-facing permission matrices
// (doc/user/zh-CN/permission-matrix.md §3 and doc/user/en/permission-matrix.md
// "Detailed permission matrix") stay accurate against BuiltinPermissionMatrix(),
// the single source of truth for built-in grants (see migrate.go:3952). Every
// resource exposed by the matrix must appear in each document, every
// (role, resource) cell must match the built-in action set, and the summary
// sentence's row / resource counts must equal the matrix's. New governance /
// memory / compilation resources added to the matrix must be mirrored in both
// the Chinese and the English documentation, or this test fails.
//
// Both languages are checked on purpose: a parser that only reads the Chinese
// file reports "in sync" forever while the English matrix rots.
func TestPermissionMatrixDocSync(t *testing.T) {
	cases := []struct {
		lang   string
		path   string
		counts *regexp.Regexp // "N rows across M resources" / "共 N 行 / M 个资源"
	}{
		{
			lang:   "zh-CN",
			path:   filepath.Join("..", "..", "doc", "user", "zh-CN", "permission-matrix.md"),
			counts: regexp.MustCompile(`\*\*(\d+) 行 / (\d+) 个资源`),
		},
		{
			lang:   "en",
			path:   filepath.Join("..", "..", "doc", "user", "en", "permission-matrix.md"),
			counts: regexp.MustCompile(`\*\*(\d+) rows across (\d+) resources`),
		},
	}
	for _, c := range cases {
		c := c
		t.Run(c.lang, func(t *testing.T) {
			checkPermissionMatrixDoc(t, c.path, c.counts)
		})
	}
}

func checkPermissionMatrixDoc(t *testing.T, docPath string, countsRe *regexp.Regexp) {
	t.Helper()

	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read doc: %v", err)
	}
	doc := string(raw)

	// Column order in the docs matches:
	//   platform_admin tenant_admin operator business_user viewer team_admin
	roles := []struct {
		docCol  string
		grantID string
	}{
		{"`platform_admin`", model.RolePlatformAdmin},
		{"`tenant_admin`", model.RoleTenantAdmin},
		{"`operator`", model.RoleOperator},
		{"`business_user`", model.RoleBusinessUser},
		{"`viewer`", model.RoleViewer},
		{"`team_admin`", model.RoleTeamAdmin},
	}

	abbr := map[string]string{
		"read": "R", "manage": "M", "execute": "E", "append": "A",
		"delete:own": "D", "confirm:own": "C", "session:create": "S", "test": "T",
		"read-content": "V",
	}

	// Resource rows whose displayed name is an alias of the underlying
	// "tenant" resource (governance.* / tenant.* actions vs plain read/manage).
	// The row names are language-neutral, so both documents share them.
	aliases := map[string]struct {
		resource string
		exact    map[string]bool // nil means filter by these prefixes; loose tolerates compounds
		prefixes []string
		loose    bool // compound governance actions live in prose, not per-cell abbreviations
	}{
		"tenant / workspace": {resource: "tenant", exact: map[string]bool{"read": true, "manage": true}},
		"governance-tenant": {
			resource: "tenant",
			prefixes: []string{"governance.", "tenant."},
			loose:    true,
		},
	}

	// expectedRaw[roleID][resource] = set of raw action strings from the matrix.
	expectedRaw := map[string]map[string]map[string]bool{}
	// Every resource the matrix mentions, not just the ones platform_admin holds:
	// a resource granted to no platform admin would otherwise never be required
	// in the document.
	resources := map[string]bool{}
	for _, g := range BuiltinPermissionMatrix() {
		if expectedRaw[g.Role] == nil {
			expectedRaw[g.Role] = map[string]map[string]bool{}
		}
		if expectedRaw[g.Role][g.Resource] == nil {
			expectedRaw[g.Role][g.Resource] = map[string]bool{}
		}
		expectedRaw[g.Role][g.Resource][g.Action] = true
		resources[g.Resource] = true
	}

	// Parse the markdown table rows (after the matrix header + separator).
	type rowMap map[string]string // docCol -> cell text
	rows := map[string]rowMap{}
	for _, line := range strings.Split(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		cells := strings.Split(trimmed, "|")
		if len(cells) != len(roles)+3 { // leading/trailing empty + resource col + role cols
			continue
		}
		resource := strings.TrimSpace(cells[1])
		if resource == "" || strings.HasPrefix(resource, ">") || strings.HasPrefix(resource, "-") || strings.Contains(trimmed, "platform_admin") {
			continue
		}
		rm := rowMap{}
		for i, r := range roles {
			rm[r.docCol] = strings.TrimSpace(cells[i+2])
		}
		rows[resource] = rm
	}

	// Every non-tenant resource in the matrix must have a document row.
	var missing []string
	for res := range resources {
		if res == "tenant" {
			continue // covered by the two alias rows
		}
		if _, ok := rows[res]; !ok {
			missing = append(missing, res)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("matrix document has no row for built-in resource(s): %s (the resource × role grid is required in every language)", strings.Join(missing, ", "))
	}

	// The two alias rows must exist.
	for _, alias := range []string{"tenant / workspace", "governance-tenant"} {
		if _, ok := rows[alias]; !ok {
			t.Errorf("matrix document is missing alias row %q", alias)
		}
	}

	for rowName, rm := range rows {
		var resource string
		var exact map[string]bool
		var prefixes []string
		var loose bool
		if a, ok := aliases[rowName]; ok {
			resource, exact, prefixes, loose = a.resource, a.exact, a.prefixes, a.loose
		} else {
			resource = rowName
		}
		for _, r := range roles {
			cell := rm[r.docCol]
			// "(own)" is written full-width in Chinese and half-width in English.
			cell = strings.ReplaceAll(cell, "（own）", "")
			cell = strings.ReplaceAll(cell, "(own)", "")
			cell = strings.ReplaceAll(cell, " ", "")
			if loose {
				// Compound governance actions (governance.*, tenant.*) are
				// described in prose, not as per-cell abbreviations — verify
				// that a role holding any such grant has a non-empty cell.
				for a := range expectedRaw[r.grantID][resource] {
					if strings.HasPrefix(a, "governance.") || strings.HasPrefix(a, "tenant.") {
						if cell == "-" {
							t.Errorf("row %q role %s: doc cell %q but builtin %q granted", rowName, r.grantID, cell, a)
						}
						break
					}
				}
				continue
			}
			var docActs map[string]bool
			if cell != "-" {
				docActs = map[string]bool{}
				for _, c := range cell {
					docActs[string(c)] = true
				}
			}
			got := map[string]bool{}
			for a := range expectedRaw[r.grantID][resource] {
				if exact != nil && !exact[a] {
					continue
				}
				if prefixes != nil {
					matched := false
					for _, p := range prefixes {
						if strings.HasPrefix(a, p) {
							matched = true
							break
						}
					}
					if !matched {
						continue
					}
				}
				if ab, ok := abbr[a]; ok {
					got[ab] = true
				}
			}
			if len(docActs) != len(got) {
				t.Errorf("row %q role %s: doc cell %q != builtin %v", rowName, r.grantID, cell, keys(got))
				continue
			}
			for a := range got {
				if !docActs[a] {
					t.Errorf("row %q role %s: doc cell %q != builtin %v", rowName, r.grantID, cell, keys(got))
					break
				}
			}
		}
	}

	// The summary sentence must state the matrix's real size: the grid is
	// checked cell by cell, but a stale "429 rows across 61 resources" reads as
	// authoritative and no cell check can catch it.
	rowsWant := len(BuiltinPermissionMatrix())
	resWant := len(resources)
	m := countsRe.FindStringSubmatch(doc)
	if m == nil {
		t.Fatalf("could not find the summary sentence stating the matrix size (want %q with %d rows / %d resources)", countsRe.String(), rowsWant, resWant)
	}
	rowsGot, _ := strconv.Atoi(m[1])
	resGot, _ := strconv.Atoi(m[2])
	if rowsGot != rowsWant || resGot != resWant {
		t.Errorf("summary sentence states %d rows / %d resources, BuiltinPermissionMatrix() has %d / %d", rowsGot, resGot, rowsWant, resWant)
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
