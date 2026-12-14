package repository

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm"
)

// TestCreateTeamWithOwnerRoleIsAtomic locks the third doc/414 review leftover:
// CreateTeam wrote the team row and the owner's team_admin grant as two separate
// writes, so a failure between them persisted a team nobody can manage ("团队
// 存在但没人能管它"). A sqlite trigger aborts the second write here, which is the
// only way to observe the gap without pulling the process down mid-call.
func TestCreateTeamWithOwnerRoleIsAtomic(t *testing.T) {
	ctx := context.Background()
	store := newTeamProjectStore(t)

	now := time.Now().UTC()
	if err := store.CreateUser(ctx, &model.User{
		ID: "team_owner", TenantID: "t1", Username: "team_owner", Role: model.RoleOperator,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Fault injection: the role grant fails, the team insert succeeds first.
	if err := rawDB(store).Exec(
		`CREATE TRIGGER refuse_team_admin BEFORE INSERT ON rgx_user_role ` +
			`BEGIN SELECT RAISE(ABORT, 'injected: role grant refused'); END;`,
	).Error; err != nil {
		t.Fatal(err)
	}

	team := &model.Team{ID: "team_atomic", TenantID: "t1", Name: "Atomic Team", OwnerID: "team_owner"}
	if err := store.CreateTeamWithOwnerRole(ctx, team, model.RoleTeamAdmin); err == nil {
		t.Fatal("the role grant was refused, so the create must fail")
	}
	if left, err := store.GetTeam(ctx, "t1", "team_atomic"); err != nil {
		t.Fatal(err)
	} else if left != nil {
		t.Fatalf("a refused create left a team behind that nobody can manage: %+v", left)
	}

	// The two writes still land together on the happy path.
	if err := rawDB(store).Exec(`DROP TRIGGER refuse_team_admin`).Error; err != nil {
		t.Fatal(err)
	}
	ok := &model.Team{ID: "team_ok", TenantID: "t1", Name: "Good Team", OwnerID: "team_owner"}
	if err := store.CreateTeamWithOwnerRole(ctx, ok, model.RoleTeamAdmin); err != nil {
		t.Fatal(err)
	}
	if stored, err := store.GetTeam(ctx, "t1", "team_ok"); err != nil {
		t.Fatal(err)
	} else if stored == nil {
		t.Fatal("the team row is missing after a successful create")
	}
	var grants int64
	if err := rawDB(store).Model(&model.UserRole{}).
		Where("user_id = ? AND role_id = ?", "team_owner", model.RoleTeamAdmin).
		Count(&grants).Error; err != nil {
		t.Fatal(err)
	}
	if grants != 1 {
		t.Fatalf("the owner's team_admin grants = %d, want 1", grants)
	}
}

// rawDB reaches the gorm handle of a Store for fault injection and for counting
// rows the interface does not expose.
func rawDB(s Store) *gorm.DB { return s.(*store).DB }
