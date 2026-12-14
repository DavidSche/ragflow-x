package service

import (
	"context"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// AuthorizeABAC is the unified authorizer: it first enforces RBAC (role ->
// permissions with deny-override and inheritance), then applies attribute-based
// checks on resource ownership (tenant/project) and owner==current_user.
func (s *Service) AuthorizeABAC(ctx context.Context, actorID, action, resource string, objectTenantID, projectID, ownerID string) error {
	if err := s.Authorize(ctx, actorID, action, resource); err != nil {
		return err
	}
	ac, err := s.authz(ctx, actorID)
	if err != nil {
		return err
	}
	if ac.user.TenantID != objectTenantID {
		if s.canAccessAcrossTenant(ac, action) {
			return nil
		}
		return ErrForbidden
	}
	if projectID != "" && ac.user.TenantID == objectTenantID {
		if ac.user.Role != model.RoleTenantAdmin {
			// One project scope for every resource and every route class: direct
			// membership, membership in a bound team, or administration of a bound
			// team. The role used to decide the answer (team_admin only saw owned
			// teams), so a project could be listed, then refused on open, and a
			// member who happened to administer a team was locked out (doc/414 §3.4).
			accessible, err := s.projectAccessible(ctx, objectTenantID, actorID, projectID)
			if err != nil {
				return err
			}
			if !accessible && ownerID != actorID {
				return ErrForbidden
			}
		}
	}
	if ownerID != "" && ownerID == actorID {
		return nil
	}
	return nil
}

// canAccessAcrossTenant grants explicit governance permissions a fail-closed
// cross-tenant override. It intentionally never grants read access from
// governance.manage or write access from governance.read.
func (s *Service) canAccessAcrossTenant(ac *authzContext, action string) bool {
	if !ac.platform {
		return false
	}
	switch action {
	case "read", "test":
		return ac.evaluate("governance.read", "tenant") == nil
	case "manage", "execute":
		return ac.evaluate("governance.manage", "tenant") == nil
	default:
		return false
	}
}
