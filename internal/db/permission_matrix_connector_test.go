package db

import (
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestConnectorRoleGrants pins the G1 minimum: operators own the ingestion
// path (read+manage, doc/225 §3.1), business_user and team_admin read the
// source bindings behind a dataset, and viewer keeps no connector grant.
func TestConnectorRoleGrants(t *testing.T) {
	granted := map[string]map[string]bool{}
	for _, grant := range BuiltinPermissionMatrix() {
		if grant.Resource != "connector" {
			continue
		}
		if granted[grant.Role] == nil {
			granted[grant.Role] = map[string]bool{}
		}
		granted[grant.Role][grant.Action] = true
	}
	want := map[string]map[string]bool{
		model.RolePlatformAdmin: {"read": true, "manage": true},
		model.RoleTenantAdmin:   {"read": true, "manage": true},
		model.RoleOperator:      {"read": true, "manage": true},
		model.RoleBusinessUser:  {"read": true},
		model.RoleTeamAdmin:     {"read": true},
	}
	for role, actions := range want {
		got := granted[role]
		if len(got) != len(actions) {
			t.Fatalf("%s connector actions = %v, want %v", role, got, actions)
		}
		for action := range actions {
			if !got[action] {
				t.Fatalf("%s connector missing %s: got %v", role, action, got)
			}
		}
	}
	if len(granted[model.RoleViewer]) != 0 {
		t.Fatalf("viewer connector grants = %v, want none", granted[model.RoleViewer])
	}
}
