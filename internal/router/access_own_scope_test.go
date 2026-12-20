package router

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// ownScopeEnforcement declares, for every resource the user-facing matrix marks
// `（own）`, HOW "own" is actually enforced. The matrix is a promise; this table
// is the answer to "where".
//
// It exists because the promise is not centralized (review F3/F6): 641 access
// rules carried a resolver in 97 of them, and nothing turned red when a route
// for an `（own）` resource was added without one — the document subtree under a
// dataset was readable by anyone holding `document:read`, in any project. From
// here on a new `（own）` row, or a new route for one, has to name its mechanism.
type ownScopeMechanism struct {
	kind  string // "resolver" (the route table resolves a scope) or "handler"
	where string
}

const (
	ownByResolver = "resolver"
	ownByHandler  = "handler"
)

var ownScopeEnforcement = map[string]ownScopeMechanism{
	// Project-scoped resources: the route rule resolves the object's project and
	// AuthorizeABAC answers with one project scope for every resource (abac.go).
	"project":            {ownByResolver, "resolveProjectScope"},
	"dataset":            {ownByResolver, "resolveDatasetScope"},
	"document":           {ownByResolver, "resolveDatasetScope"},
	"logical-document":   {ownByResolver, "resolveDatasetScope"},
	"knowledge-strategy": {ownByResolver, "resolveDatasetScope"},
	// team's own-ness is team ownership, not a project: the handler asks
	// AuthorizeTeamRead / AuthorizeTeamManage before it touches the row.
	"team": {ownByHandler, "service.AuthorizeTeamRead / AuthorizeTeamManage (internal/handler/team.go)"},
	// report's own-ness is the owner column, enforced in the service: another
	// user's report answers 404/44109, never 403 (no existence oracle).
	"report": {ownByHandler, "owner_user_id inside the report service (404 / 44109)"},
	// knowledge-lifecycle's confirm:own (confirm/claim) is enforced in the
	// service before any write: tenant filter, actor role, owner/team/project
	// eligibility and target-team qualification (doc/develop/435 §4.3).
	"knowledge-lifecycle": {ownByHandler, "service.ConfirmDatasetGovernance / ClaimDatasetGovernance ownership checks (internal/service/knowledge_governance_write.go)"},
}

// guardService builds the Service the rule table is closed over. The resolvers
// only capture the service, so a migrated empty SQLite database is enough.
func guardService(t *testing.T) *service.Service {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "own-scope-guard.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if raw, dbErr := gdb.DB(); dbErr == nil {
			_ = raw.Close()
		}
	})
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	return service.New(repository.NewStore(gdb), ragflow.NewMock(), jwt.NewManager("own-scope-guard", 1), "own-scope-guard")
}

// TestOwnResourcesDeclareHowOwnIsEnforced keeps the matrix's `（own）` promise and
// the code in one place. Three failures it can raise:
//   - a resource gained `（own）` without anyone deciding how it is enforced;
//   - a declared resolver-charged resource gained a `:id` route with no resolver
//     (the F3 shape: the dataset's own routes were scoped, its document subtree
//     was not);
//   - a table entry outlived its matrix row.
func TestOwnResourcesDeclareHowOwnIsEnforced(t *testing.T) {
	own := matrixOwnResources(t)
	if len(own) == 0 {
		t.Fatal("parsed no `（own）` rows from the permission matrix — the parser or the doc moved")
	}

	svc := guardService(t)
	rules := accessRules(svc)
	byResource := map[string]int{}
	resolvedOnIDs := map[string]bool{}
	for _, rule := range rules {
		byResource[rule.Resource]++
		if !strings.Contains(rule.Path, ":") {
			continue
		}
		if rule.Resolve == nil {
			continue
		}
		resolvedOnIDs[rule.Resource] = true
	}

	var undeclared []string
	for resource := range own {
		entry, ok := ownScopeEnforcement[resource]
		if !ok {
			undeclared = append(undeclared, resource)
			continue
		}
		if byResource[resource] == 0 {
			t.Errorf("%q is marked `（own）` and declared %q, but no access rule uses that resource name", resource, entry.kind)
			continue
		}
		if entry.kind != ownByResolver {
			continue
		}
		if !resolvedOnIDs[resource] {
			t.Errorf("%q is enforced by %s but no `:id` route of it carries a Resolve", resource, entry.where)
			continue
		}
		for _, rule := range rules {
			if rule.Resource != resource || !strings.Contains(rule.Path, ":") || rule.Resolve != nil {
				continue
			}
			t.Errorf("%s %s promises `（own）` for %q and resolves nothing — add Resolve: %s",
				rule.Method, rule.Path, resource, entry.where)
		}
	}
	sort.Strings(undeclared)
	for _, resource := range undeclared {
		t.Errorf("matrix marks %q as `（own）` but ownScopeEnforcement does not say how: "+
			"add a resolver to its `:id` routes (ownByResolver) or name the handler guard (ownByHandler)", resource)
	}

	for resource := range ownScopeEnforcement {
		if !own[resource] {
			t.Errorf("ownScopeEnforcement lists %q but the matrix no longer marks it `（own）` — drop the entry", resource)
		}
	}
}

// matrixOwnResources reads the resources the Chinese matrix marks `（own）`. The
// Chinese file is the canonical one: permission_matrix_doc_test.go holds the two
// languages to the same action sets, so a mismatch here surfaces there.
func matrixOwnResources(t *testing.T) map[string]bool {
	t.Helper()
	path := filepath.Join("..", "..", "doc", "user", "zh-CN", "permission-matrix.md")
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open permission matrix: %v", err)
	}
	defer func() { _ = f.Close() }()

	own := map[string]bool{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 2 {
			continue
		}
		resource := strings.TrimSpace(cells[1])
		if resource == "" || resource == "资源" || strings.HasPrefix(resource, "---") {
			continue
		}
		if strings.Contains(line, "（own）") {
			own[resource] = true
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read permission matrix: %v", err)
	}
	return own
}
