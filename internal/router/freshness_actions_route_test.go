package router

import (
	"sort"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/handler"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/pkg/ratelimit"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// TestFreshnessAdvertisedActionsResolveToRoutes closes the half of the N-04 defect that no
// other check could see.
//
// `actions` in the freshness payload is a list of entry points the *product* may offer. It is
// not a wish list, and it is not covered by the usual route guards: TestAccessRulesMatchRegisteredRoutes
// starts from the permission table, so an advertised action that never got a route and never
// got a permission rule is invisible to it, and the service test can only prove the action is
// in service.FreshnessActionRoutes — a table that would happily name a route that does not
// exist.
//
// So this test joins the two ends: every action the service maps is looked up in the router's
// own route table. The shipped defect (doc/339 §4): `rescan_dataset` was advertised for a
// whole release while no route rescan a dataset, and the frontend was one commit away from
// rendering it as a button.
func TestFreshnessAdvertisedActionsResolveToRoutes(t *testing.T) {
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "freshness-actions.db")})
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
	svc := service.New(repository.NewStore(gdb), ragflow.NewMock(), jwt.NewManager("freshness-actions", 1), "freshness-actions")
	engine := New(config.Config{
		Server:   config.Server{Mode: "test"},
		Approval: config.Approval{Enabled: true},
	}, handler.New(svc), ratelimit.NewMemory())

	registered := make(map[string]struct{}, len(engine.Routes()))
	for _, route := range engine.Routes() {
		registered[route.Method+" "+route.Path] = struct{}{}
	}

	routes := service.FreshnessActionRoutes()
	if len(routes) == 0 {
		t.Fatal("FreshnessActionRoutes is empty — an empty table makes every advertised action unservable")
	}

	actions := make([]string, 0, len(routes))
	for action := range routes {
		actions = append(actions, action)
	}
	sort.Strings(actions)

	missing := 0
	for _, action := range actions {
		route := routes[action]
		if _, ok := registered[route]; !ok {
			missing++
			t.Errorf("freshness action %q maps to %q, which no route serves — either register the route or stop advertising the action", action, route)
		}
	}
	// The reading and the verdict have to agree: a red run must not print "all served".
	if missing == 0 {
		t.Logf("freshness actions=%d all served by registered routes", len(routes))
	} else {
		t.Logf("freshness actions=%d, %d unserved", len(routes), missing)
	}
}
