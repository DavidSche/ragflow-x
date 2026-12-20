package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Frozen request shapes for the governance write paths (doc/develop/435 §3.2-§3.6).

type GovernanceDefaultsPutInput struct {
	ExpectedPolicyVersion     *int64
	DefaultOwnerTeamID        *string
	DefaultSensitivity        *string
	DefaultBusinessDomain     *string
	DefaultValidityMode       *string
	DefaultValidityDays       *int
	DefaultReviewIntervalDays *int
	Reason                    *string
}

type DefaultsPutView struct {
	Defaults              DefaultsView `json:"defaults"`
	RefreshedDatasetCount int          `json:"refreshed_dataset_count"`
	RefreshedFieldCount   int          `json:"refreshed_field_count"`
}

type OwnerConfirmInput struct {
	OwnerID     *string
	OwnerTeamID *string
}

type ConfirmFieldInput struct {
	Owner          *OwnerConfirmInput
	Value          *string
	Reason         *string
	Mode           *string
	ExpiresAt      *string
	IntervalDays   *int
	InheritDefault *bool
}

type GovernanceConfirmInput struct {
	ExpectedGovernanceVersion *int64
	Fields                    map[string]ConfirmFieldInput
}

type OptionalString struct {
	Set   bool
	Value *string
}

type GovernanceClaimInput struct {
	ExpectedGovernanceVersion *int64
	OwnerTeamID               OptionalString
	Reason                    *string
}

type governanceRequestIDKey struct{}

// WithGovernanceRequestID attaches the request trace id to the context used by
// the governance write paths, so their audit rows carry it without the client
// ever supplying request_id in a payload.
func WithGovernanceRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, governanceRequestIDKey{}, requestID)
}

func governanceRequestID(ctx context.Context) string {
	v, _ := ctx.Value(governanceRequestIDKey{}).(string)
	return v
}

func governanceInternal(err error) error {
	if err == nil {
		return nil
	}
	var he *httperr.Error
	if errors.As(err, &he) {
		return err
	}
	return httperr.New(500, 50000, "internal server error")
}

func (s *Service) activeGovernanceActor(ctx context.Context, st repository.Store, tenantID, actorID string) (*model.User, error) {
	actor, err := st.GetUser(ctx, actorID)
	if err != nil {
		return nil, governanceInternal(err)
	}
	if actor == nil || actor.TenantID != tenantID || actor.Status != model.UserStatusActive {
		return nil, httperr.Forbidden("insufficient permission")
	}
	return actor, nil
}

type governanceActorRoles struct {
	tenantAdmin bool
	teamAdmin   bool
	operator    bool
}

func (s *Service) governanceRoles(ctx context.Context, st repository.Store, actorID string) (governanceActorRoles, error) {
	var out governanceActorRoles
	roles, err := st.ListRolesByUser(ctx, actorID)
	if err != nil {
		return out, governanceInternal(err)
	}
	for _, r := range roles {
		switch r.ID {
		case model.RoleTenantAdmin:
			out.tenantAdmin = true
		case model.RoleTeamAdmin:
			out.teamAdmin = true
		case model.RoleOperator:
			out.operator = true
		}
	}
	return out, nil
}

func (s *Service) governanceUserBelongsToTeam(ctx context.Context, st repository.Store, tenantID, teamID, userID string) (bool, error) {
	ok, err := st.UserBelongsToTeam(ctx, tenantID, teamID, userID)
	if err != nil {
		return false, governanceInternal(err)
	}
	return ok, nil
}

func (s *Service) governanceManagesTeam(ctx context.Context, st repository.Store, tenantID, actorID, teamID string) (bool, error) {
	ids, err := st.ListTeamIDsOwnedBy(ctx, actorID)
	if err != nil {
		return false, governanceInternal(err)
	}
	for _, idv := range ids {
		if idv == teamID {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) governanceTeamInDataDomain(ctx context.Context, st repository.Store, tenantID, actorID, teamID string) (bool, error) {
	projects, err := s.projectScopeIDs(ctx, tenantID, actorID)
	if err != nil {
		return false, governanceInternal(err)
	}
	for _, projectID := range projects {
		ids, err := st.ListTeamIDsByProject(ctx, projectID)
		if err != nil {
			return false, governanceInternal(err)
		}
		for _, idv := range ids {
			if idv == teamID {
				return true, nil
			}
		}
	}
	return false, nil
}

// validateAssignableTeam enforces the frozen team eligibility rules of
// doc/develop/435 §4.3 for a team supplied in a confirm/claim payload.
func (s *Service) validateAssignableTeam(ctx context.Context, st repository.Store, tenantID, actorID string, roles governanceActorRoles, teamID string) error {
	if teamID == "" {
		return nil
	}
	team, err := st.GetTeam(ctx, tenantID, teamID)
	if err != nil {
		return governanceInternal(err)
	}
	if team == nil {
		return governanceBadRequest("owner_team_id does not exist")
	}
	if roles.tenantAdmin {
		return nil
	}
	if roles.teamAdmin {
		managed, err := s.governanceManagesTeam(ctx, st, tenantID, actorID, teamID)
		if err != nil {
			return err
		}
		if managed {
			return nil
		}
		inDomain, err := s.governanceTeamInDataDomain(ctx, st, tenantID, actorID, teamID)
		if err != nil {
			return err
		}
		if inDomain {
			return nil
		}
	}
	if roles.operator {
		member, err := s.governanceUserBelongsToTeam(ctx, st, tenantID, teamID, actorID)
		if err != nil {
			return err
		}
		if member {
			return nil
		}
	}
	return httperr.Forbidden("insufficient permission")
}

func (s *Service) governanceDatasetVisible(ctx context.Context, st repository.Store, tenantID, actorID string, roles governanceActorRoles, link *model.DatasetLink) (bool, error) {
	if roles.tenantAdmin {
		return true, nil
	}
	if link.ProjectID == "" {
		return true, nil
	}
	ok, err := s.projectAccessible(ctx, tenantID, actorID, link.ProjectID)
	if err != nil {
		return false, governanceInternal(err)
	}
	return ok, nil
}

func decodeGovernanceStringPointer(raw *string, trim bool) *string {
	if raw == nil {
		return nil
	}
	v := *raw
	if trim {
		v = strings.TrimSpace(v)
	}
	if v == "" {
		return nil
	}
	return &v
}

func mapJSON(data map[string]any) string {
	b, err := json.Marshal(data)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func appendGovernanceAudit(ctx context.Context, st repository.Store, log *model.AuditLog, detail map[string]any) error {
	log.ID = id.New()
	if log.At.IsZero() {
		log.At = time.Now().UTC()
	}
	if log.ActorTenantID == "" {
		log.ActorTenantID = log.TenantID
	}
	if log.TargetTenantID == "" {
		log.TargetTenantID = log.TenantID
	}
	if log.Result == "" {
		log.Result = "SUCCESS"
	}
	if log.AuthorizationDecision == "" {
		log.AuthorizationDecision = "ALLOW"
	}
	if log.AuthorizationPolicyVersion == "" {
		log.AuthorizationPolicyVersion = "explicit-rbac-v1"
	}
	if log.TraceID == "" {
		log.TraceID = governanceRequestID(ctx)
	}
	raw := mapJSON(detail)
	if len(raw) > 2048 {
		return httperr.New(500, 50000, "audit detail exceeds limit")
	}
	log.DetailJSON = redactAuditSecrets(raw)
	if err := st.CreateAuditInTx(ctx, log); err != nil {
		return governanceInternal(err)
	}
	return nil
}

func defaultsFieldValues(field string, link *model.DatasetLink) any {
	switch field {
	case model.GovernanceFieldOwner:
		return map[string]any{"owner_id": nullableStr(link.OwnerID), "owner_team_id": nullableStr(link.OwnerTeamID)}
	case model.GovernanceFieldSensitivity:
		if strings.TrimSpace(link.Sensitivity) == "" {
			return nil
		}
		v := link.Sensitivity
		return v
	case model.GovernanceFieldBusinessDomain:
		if strings.TrimSpace(link.BusinessDomain) == "" {
			return nil
		}
		v := link.BusinessDomain
		return v
	case model.GovernanceFieldValidity:
		mode := link.ValidityMode
		if mode == "" {
			mode = "unset"
		}
		return map[string]any{"mode": mode, "expires_at": utcTimePtr(link.ExpiresAt)}
	case model.GovernanceFieldReview:
		if link.ReviewIntervalDays == nil {
			return nil
		}
		return *link.ReviewIntervalDays
	}
	return nil
}

func defaultsSnapshot(row *model.TenantGovernanceDefault) map[string]any {
	out := map[string]any{
		"default_owner_team_id":        nil,
		"default_sensitivity":          nil,
		"default_business_domain":      nil,
		"default_validity_mode":        nil,
		"default_validity_days":        nil,
		"default_review_interval_days": nil,
	}
	if row == nil {
		return out
	}
	out["default_owner_team_id"] = row.DefaultOwnerTeamID
	out["default_sensitivity"] = row.DefaultSensitivity
	out["default_business_domain"] = row.DefaultBusinessDomain
	out["default_validity_mode"] = row.DefaultValidityMode
	out["default_validity_days"] = row.DefaultValidityDays
	out["default_review_interval_days"] = row.DefaultReviewIntervalDays
	return out
}

// PutGovernanceDefaults updates one tenant's governance defaults, refreshes
// every still-suggested tenant_default origin in the same transaction and
// writes both kinds of audit rows atomically.
func (s *Service) PutGovernanceDefaults(ctx context.Context, tenantID, actorID string, in GovernanceDefaultsPutInput) (*DefaultsPutView, error) {
	if _, err := s.activeGovernanceActor(ctx, s.Store, tenantID, actorID); err != nil {
		return nil, err
	}
	if in.ExpectedPolicyVersion == nil || *in.ExpectedPolicyVersion < 0 {
		return nil, governanceBadRequest("expected_policy_version is required and must be a non-negative integer")
	}
	reason, err := trimGovernanceReason(governanceDerefString(in.Reason), true, "reason")
	if err != nil {
		return nil, err
	}
	if in.DefaultSensitivity == nil || strings.TrimSpace(*in.DefaultSensitivity) == "" {
		return nil, governanceBadRequest("default_sensitivity is required")
	}
	sens, _, ok := canonicalSensitivityValue(*in.DefaultSensitivity)
	if !ok {
		return nil, governanceBadRequest("default_sensitivity is invalid")
	}

	var ownerTeamID *string
	if in.DefaultOwnerTeamID != nil {
		v := strings.TrimSpace(*in.DefaultOwnerTeamID)
		if v == "" {
			return nil, governanceBadRequest("default_owner_team_id must not be empty")
		}
		team, err := s.Store.GetTeam(ctx, tenantID, v)
		if err != nil {
			return nil, governanceInternal(err)
		}
		if team == nil {
			return nil, governanceBadRequest("default_owner_team_id does not exist")
		}
		ownerTeamID = &v
	}

	var businessDomain *string
	if in.DefaultBusinessDomain != nil {
		v := strings.TrimSpace(*in.DefaultBusinessDomain)
		if v == "" || utf8.RuneCountInString(v) > 64 {
			return nil, governanceBadRequest("default_business_domain must be 1-64 characters")
		}
		businessDomain = &v
	}

	var validityMode *string
	var validityDays *int
	if in.DefaultValidityMode != nil {
		mode := strings.TrimSpace(*in.DefaultValidityMode)
		switch mode {
		case "expires":
			if in.DefaultValidityDays == nil || *in.DefaultValidityDays <= 0 {
				return nil, governanceBadRequest("default_validity_days must be a positive integer when mode is expires")
			}
			d := *in.DefaultValidityDays
			validityMode = &mode
			validityDays = &d
		case "indefinite":
			if in.DefaultValidityDays != nil {
				return nil, governanceBadRequest("default_validity_days must be null when mode is indefinite")
			}
			validityMode = &mode
		default:
			return nil, governanceBadRequest("default_validity_mode must be null, expires or indefinite")
		}
	} else if in.DefaultValidityDays != nil {
		return nil, governanceBadRequest("default_validity_days must be null when default_validity_mode is null")
	}
	if in.DefaultReviewIntervalDays != nil && *in.DefaultReviewIntervalDays <= 0 {
		return nil, governanceBadRequest("default_review_interval_days must be a positive integer")
	}

	var result *DefaultsPutView
	var conflict error
	var createErr error
	var refreshedLinks []string
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		now := time.Now().UTC()
		current, err := tx.GetTenantGovernanceDefault(ctx, tenantID)
		if err != nil {
			return governanceInternal(err)
		}
		currentVersion := int64(0)
		if current != nil {
			currentVersion = current.PolicyVersion
		}
		if currentVersion != *in.ExpectedPolicyVersion {
			conflict = conflictErr(defaultsView(tenantID, current))
			return conflict
		}
		oldSnap := defaultsSnapshot(current)
		var row *model.TenantGovernanceDefault
		if current == nil {
			row = &model.TenantGovernanceDefault{
				ID:                        id.New(),
				TenantID:                  tenantID,
				PolicyVersion:             1,
				DefaultOwnerTeamID:        ownerTeamID,
				DefaultSensitivity:        &sens,
				DefaultBusinessDomain:     businessDomain,
				DefaultValidityMode:       validityMode,
				DefaultValidityDays:       validityDays,
				DefaultReviewIntervalDays: in.DefaultReviewIntervalDays,
				UpdatedBy:                 actorID,
				CreatedAt:                 now,
				UpdatedAt:                 now,
			}
			if err := tx.CreateTenantGovernanceDefault(ctx, row); err != nil {
				createErr = err
				return err
			}
		} else {
			oldVersion := current.PolicyVersion
			row = &model.TenantGovernanceDefault{
				ID:                        current.ID,
				TenantID:                  tenantID,
				PolicyVersion:             oldVersion + 1,
				DefaultOwnerTeamID:        ownerTeamID,
				DefaultSensitivity:        &sens,
				DefaultBusinessDomain:     businessDomain,
				DefaultValidityMode:       validityMode,
				DefaultValidityDays:       validityDays,
				DefaultReviewIntervalDays: in.DefaultReviewIntervalDays,
				UpdatedBy:                 actorID,
				CreatedAt:                 current.CreatedAt,
				UpdatedAt:                 now,
			}
			ok, err := tx.UpdateTenantGovernanceDefault(ctx, row, oldVersion)
			if err != nil {
				return governanceInternal(err)
			}
			if !ok {
				latest, lerr := tx.GetTenantGovernanceDefault(ctx, tenantID)
				if lerr != nil {
					return governanceInternal(lerr)
				}
				conflict = conflictErr(defaultsView(tenantID, latest))
				return conflict
			}
		}
		newVersion := row.PolicyVersion

		links, err := tx.ListByTenant(ctx, tenantID, repository.DatasetFilter{})
		if err != nil {
			return governanceInternal(err)
		}
		origins, err := tx.ListAllAssetGovernanceOrigins(ctx, tenantID)
		if err != nil {
			return governanceInternal(err)
		}
		byAsset := map[string]map[string]*model.AssetGovernanceOrigin{}
		for i := range origins {
			o := &origins[i]
			if o.AssetType != model.GovernanceAssetTypeDataset {
				continue
			}
			m := byAsset[o.AssetID]
			if m == nil {
				m = map[string]*model.AssetGovernanceOrigin{}
				byAsset[o.AssetID] = m
			}
			cp := *o
			m[o.Field] = &cp
		}
		refreshedDatasets := 0
		refreshedFields := 0
		for i := range links {
			link := links[i]
			om := byAsset[link.ID]
			if len(om) == 0 {
				continue
			}
			touched := false
			expectedVersion := link.GovernanceVersion
			fieldAudits := make([]map[string]any, 0, len(governanceAllFields))
			for _, field := range governanceAllFields {
				o := om[field]
				if o == nil || o.ConfirmationState != model.GovernanceStateSuggested || o.Source == nil || *o.Source != model.OriginGovernanceSourceTenantDefault {
					continue
				}
				oldValue := defaultsFieldValues(field, &link)
				changed := false
				switch field {
				case model.GovernanceFieldOwner:
					if ownerTeamID == nil {
						continue
					}
					link.OwnerTeamID = *ownerTeamID
					link.OwnerID = ""
					changed = true
				case model.GovernanceFieldSensitivity:
					link.Sensitivity = sens
					changed = true
				case model.GovernanceFieldBusinessDomain:
					if businessDomain == nil {
						continue
					}
					link.BusinessDomain = *businessDomain
					changed = true
				case model.GovernanceFieldValidity:
					if validityMode == nil {
						continue
					}
					link.ValidityMode = *validityMode
					if *validityMode == "expires" && validityDays != nil {
						exp := link.CreatedAt.UTC().AddDate(0, 0, *validityDays)
						link.ExpiresAt = &exp
					} else {
						link.ExpiresAt = nil
					}
					changed = true
				case model.GovernanceFieldReview:
					if in.DefaultReviewIntervalDays == nil {
						continue
					}
					// The business column stays NULL (inherit default); only the
					// origin policy version advances with the tenant policy.
					changed = true
				}
				if !changed {
					continue
				}
				newValue := defaultsFieldValues(field, &link)
				oldState := o.ConfirmationState
				oldSource := o.Source
				oldPolicy := o.PolicyVersion
				o.PolicyVersion = &newVersion
				o.UpdatedBy = actorID
				o.UpdatedAt = now
				if err := tx.UpdateAssetGovernanceOrigin(ctx, o); err != nil {
					return governanceInternal(err)
				}
				if !touched {
					link.GovernanceVersion = expectedVersion + 1
				}
				touched = true
				refreshedFields++
				fieldAudits = append(fieldAudits, map[string]any{
					"field":              field,
					"old_value":          oldValue,
					"new_value":          newValue,
					"old_state":          oldState,
					"new_state":          o.ConfirmationState,
					"old_source":         oldSource,
					"new_source":         o.Source,
					"old_policy_version": oldPolicy,
					"new_policy_version": newVersion,
				})
			}
			if touched {
				ok, err := tx.UpdateDatasetGovernance(ctx, &link, expectedVersion)
				if err != nil {
					return governanceInternal(err)
				}
				if !ok {
					latest, lerr := tx.GetTenantGovernanceDefault(ctx, tenantID)
					if lerr != nil {
						return governanceInternal(lerr)
					}
					conflict = conflictErr(defaultsView(tenantID, latest))
					return conflict
				}
				if len(fieldAudits) > 0 {
					detail := map[string]any{
						"tenant_id":          tenantID,
						"asset_type":         model.GovernanceAssetTypeDataset,
						"asset_id":           link.ID,
						"source":             model.OriginGovernanceSourceTenantDefault,
						"trigger":            "governance_default.update",
						"policy_version":     newVersion,
						"fields":             fieldAudits,
						"governance_version": link.GovernanceVersion,
						"trigger_reason":     *reason,
						"request_id":         governanceRequestID(ctx),
					}
					if err := appendGovernanceAudit(ctx, tx, &model.AuditLog{
						TenantID:   tenantID,
						UserID:     actorID,
						Action:     "dataset.governance.sync",
						Resource:   "knowledge-lifecycle",
						ResourceID: link.ID,
						At:         now,
						Scope:      "tenant",
					}, detail); err != nil {
						return err
					}
				}
				refreshedDatasets++
				refreshedLinks = append(refreshedLinks, link.ID)
			}
		}
		if err := appendGovernanceAudit(ctx, tx, &model.AuditLog{
			TenantID:   tenantID,
			UserID:     actorID,
			Action:     "governance_default.update",
			Resource:   "knowledge-lifecycle",
			ResourceID: tenantID,
			At:         now,
			Scope:      "tenant",
		}, map[string]any{
			"tenant_id":               tenantID,
			"old_policy_version":      currentVersion,
			"new_policy_version":      newVersion,
			"old_defaults":            oldSnap,
			"new_defaults":            defaultsSnapshot(row),
			"reason":                  *reason,
			"refreshed_dataset_count": refreshedDatasets,
			"refreshed_field_count":   refreshedFields,
			"request_id":              governanceRequestID(ctx),
		}); err != nil {
			return err
		}
		result = &DefaultsPutView{
			Defaults:              defaultsView(tenantID, row),
			RefreshedDatasetCount: refreshedDatasets,
			RefreshedFieldCount:   refreshedFields,
		}
		return nil
	})
	if err != nil {
		if createErr != nil {
			latest, lerr := s.Store.GetTenantGovernanceDefault(ctx, tenantID)
			if lerr == nil && latest != nil {
				return nil, conflictErr(defaultsView(tenantID, latest))
			}
			return nil, governanceInternal(createErr)
		}
		if conflict != nil {
			return nil, conflict
		}
		return nil, err
	}
	_ = refreshedLinks
	s.invalidateDatasets()
	return result, nil
}

func governanceDerefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func (s *Service) latestDatasetGovernanceView(ctx context.Context, tenantID, datasetID string) (*DatasetGovernanceView, error) {
	link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return nil, governanceInternal(err)
	}
	if link == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	view, err := s.loadDatasetGovernanceView(ctx, s.Store, tenantID, link, time.Now().UTC())
	if err != nil {
		return nil, governanceInternal(err)
	}
	return view, nil
}

func (s *Service) checkDatasetGovernanceOwnership(ctx context.Context, st repository.Store, tenantID string, link *model.DatasetLink, actorID string, roles governanceActorRoles) error {
	if !roles.tenantAdmin && !roles.teamAdmin && !roles.operator {
		return httperr.Forbidden("insufficient permission")
	}
	if roles.tenantAdmin || (roles.operator && link.OwnerID != "" && link.OwnerID == actorID) {
		return nil
	}
	if roles.teamAdmin {
		if link.OwnerTeamID != "" {
			managed, err := s.governanceManagesTeam(ctx, st, tenantID, actorID, link.OwnerTeamID)
			if err != nil {
				return err
			}
			if managed {
				return nil
			}
		}
		if link.ProjectID != "" {
			accessible, err := s.projectAccessible(ctx, tenantID, actorID, link.ProjectID)
			if err != nil {
				return governanceInternal(err)
			}
			if accessible {
				return nil
			}
		}
	}
	if roles.operator && link.OwnerID == "" {
		if link.OwnerTeamID == "" {
			return nil
		}
		member, err := s.governanceUserBelongsToTeam(ctx, st, tenantID, link.OwnerTeamID, actorID)
		if err != nil {
			return err
		}
		if member {
			return nil
		}
	}
	return httperr.Forbidden("insufficient permission")
}

// GetDatasetGovernance renders the live governance view for one dataset.
func (s *Service) GetDatasetGovernance(ctx context.Context, tenantID, actorID, datasetID string) (*DatasetGovernanceView, error) {
	if _, err := s.activeGovernanceActor(ctx, s.Store, tenantID, actorID); err != nil {
		return nil, err
	}
	roles, err := s.governanceRoles(ctx, s.Store, actorID)
	if err != nil {
		return nil, err
	}
	link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return nil, governanceInternal(err)
	}
	if link == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	visible, err := s.governanceDatasetVisible(ctx, s.Store, tenantID, actorID, roles, link)
	if err != nil {
		return nil, err
	}
	if !visible {
		return nil, httperr.NotFound("dataset not found")
	}
	view, err := s.loadDatasetGovernanceView(ctx, s.Store, tenantID, link, time.Now().UTC())
	if err != nil {
		return nil, governanceInternal(err)
	}
	return view, nil
}

type validatedConfirmField struct {
	field        string
	ownerID      string
	ownerTeamID  string
	stringValue  string
	validityMode string
	expiresAt    *time.Time
	intervalDays *int
	reason       *string
}

func validateConfirmFields(in map[string]ConfirmFieldInput) ([]validatedConfirmField, error) {
	if len(in) == 0 {
		return nil, governanceBadRequest("fields must contain at least one field")
	}
	for field := range in {
		found := false
		for _, allowed := range governanceAllFields {
			if field == allowed {
				found = true
				break
			}
		}
		if !found {
			return nil, governanceBadRequest("unsupported governance field")
		}
	}
	out := make([]validatedConfirmField, 0, len(in))
	for _, field := range governanceAllFields {
		fi, ok := in[field]
		if !ok {
			continue
		}
		v := validatedConfirmField{field: field}
		switch field {
		case model.GovernanceFieldOwner:
			if fi.Owner == nil {
				return nil, governanceBadRequest("owner payload is required")
			}
			ownerID := strings.TrimSpace(governanceDerefString(fi.Owner.OwnerID))
			teamID := strings.TrimSpace(governanceDerefString(fi.Owner.OwnerTeamID))
			if ownerID == "" && teamID == "" {
				return nil, governanceBadRequest("owner_id or owner_team_id must be provided")
			}
			v.ownerID = ownerID
			v.ownerTeamID = teamID
			reason, err := trimGovernanceReason(governanceDerefString(fi.Reason), false, "reason")
			if err != nil {
				return nil, err
			}
			v.reason = reason
		case model.GovernanceFieldSensitivity:
			if fi.Value == nil {
				return nil, governanceBadRequest("sensitivity value is required")
			}
			sens, _, ok := canonicalSensitivityValue(*fi.Value)
			if !ok {
				return nil, governanceBadRequest("sensitivity value is invalid")
			}
			v.stringValue = sens
			reason, err := trimGovernanceReason(governanceDerefString(fi.Reason), true, "reason")
			if err != nil {
				return nil, err
			}
			v.reason = reason
		case model.GovernanceFieldBusinessDomain:
			if fi.Value == nil {
				return nil, governanceBadRequest("business_domain value is required")
			}
			val := strings.TrimSpace(*fi.Value)
			if val == "" || utf8.RuneCountInString(val) > 64 {
				return nil, governanceBadRequest("business_domain value must be 1-64 characters")
			}
			v.stringValue = val
			reason, err := trimGovernanceReason(governanceDerefString(fi.Reason), false, "reason")
			if err != nil {
				return nil, err
			}
			v.reason = reason
		case model.GovernanceFieldValidity:
			if fi.Mode == nil {
				return nil, governanceBadRequest("validity mode is required")
			}
			mode := strings.TrimSpace(*fi.Mode)
			if mode != "expires" && mode != "indefinite" {
				return nil, governanceBadRequest("validity mode must be expires or indefinite")
			}
			v.validityMode = mode
			if mode == "expires" {
				if fi.ExpiresAt == nil || strings.TrimSpace(*fi.ExpiresAt) == "" {
					return nil, governanceBadRequest("expires_at is required when mode is expires")
				}
				t, err := time.Parse(time.RFC3339, strings.TrimSpace(*fi.ExpiresAt))
				if err != nil {
					return nil, governanceBadRequest("expires_at must be an RFC3339 timestamp")
				}
				t = t.UTC()
				v.expiresAt = &t
			} else if fi.ExpiresAt != nil {
				return nil, governanceBadRequest("expires_at must be omitted or null when mode is indefinite")
			}
			reason, err := trimGovernanceReason(governanceDerefString(fi.Reason), true, "reason")
			if err != nil {
				return nil, err
			}
			v.reason = reason
		case model.GovernanceFieldReview:
			inherit := fi.InheritDefault != nil && *fi.InheritDefault
			if inherit {
				if fi.IntervalDays != nil {
					return nil, governanceBadRequest("interval_days and inherit_default are mutually exclusive")
				}
			} else {
				if fi.IntervalDays == nil || *fi.IntervalDays <= 0 {
					return nil, governanceBadRequest("interval_days must be a positive integer or inherit_default must be true")
				}
				d := *fi.IntervalDays
				v.intervalDays = &d
			}
			reason, err := trimGovernanceReason(governanceDerefString(fi.Reason), false, "reason")
			if err != nil {
				return nil, err
			}
			v.reason = reason
		}
		out = append(out, v)
	}
	return out, nil
}

type datasetGovernanceWriteResult struct {
	view     *DatasetGovernanceView
	conflict error
}

func (s *Service) writeDatasetGovernance(
	ctx context.Context,
	tenantID, actorID, datasetID string,
	expected *int64,
	lockOwner bool,
	validate func(tx repository.Store, link *model.DatasetLink, roles governanceActorRoles) error,
	apply func(tx repository.Store, now time.Time, link *model.DatasetLink, roles governanceActorRoles, omap map[string]*model.AssetGovernanceOrigin, before *DatasetGovernanceView) error,
) (*DatasetGovernanceView, error) {
	actor, err := s.activeGovernanceActor(ctx, s.Store, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	roles, err := s.governanceRoles(ctx, s.Store, actorID)
	if err != nil {
		return nil, err
	}

	var result *DatasetGovernanceView
	var conflict error
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		now := time.Now().UTC()
		link, err := tx.GetDatasetLink(ctx, tenantID, datasetID)
		if err != nil {
			return governanceInternal(err)
		}
		if link == nil {
			return httperr.NotFound("dataset not found")
		}
		if lockOwner {
			if err := s.checkDatasetGovernanceOwnership(ctx, tx, tenantID, link, actor.ID, roles); err != nil {
				return err
			}
		} else {
			visible, err := s.governanceDatasetVisible(ctx, tx, tenantID, actorID, roles, link)
			if err != nil {
				return err
			}
			if !visible {
				return httperr.NotFound("dataset not found")
			}
		}
		if expected == nil || *expected < 0 {
			return governanceBadRequest("expected_governance_version is required and must be a non-negative integer")
		}
		if validate != nil {
			if err := validate(tx, link, roles); err != nil {
				return err
			}
		}
		origins, err := tx.ListAssetGovernanceOrigins(ctx, tenantID, model.GovernanceAssetTypeDataset, link.ID)
		if err != nil {
			return governanceInternal(err)
		}
		omap := map[string]*model.AssetGovernanceOrigin{}
		for i := range origins {
			cp := origins[i]
			omap[origins[i].Field] = &cp
		}
		defaults, err := tx.GetTenantGovernanceDefault(ctx, tenantID)
		if err != nil {
			return governanceInternal(err)
		}
		before, err := buildDatasetGovernanceView(ctx, tx, tenantID, link, omap, defaults, now)
		if err != nil {
			return governanceInternal(err)
		}
		oldVersion := link.GovernanceVersion
		if oldVersion != *expected {
			conflict = conflictErr(before)
			return conflict
		}
		if err := apply(tx, now, link, roles, omap, before); err != nil {
			return err
		}
		link.GovernanceVersion = oldVersion + 1
		ok, err := tx.UpdateDatasetGovernance(ctx, link, oldVersion)
		if err != nil {
			return governanceInternal(err)
		}
		if !ok {
			latest, lerr := tx.GetDatasetLink(ctx, tenantID, datasetID)
			if lerr != nil {
				return governanceInternal(lerr)
			}
			view, verr := s.loadDatasetGovernanceView(ctx, tx, tenantID, latest, now)
			if verr != nil {
				return governanceInternal(verr)
			}
			conflict = conflictErr(view)
			return conflict
		}
		afterOrigins, err := tx.ListAssetGovernanceOrigins(ctx, tenantID, model.GovernanceAssetTypeDataset, link.ID)
		if err != nil {
			return governanceInternal(err)
		}
		afterMap := map[string]*model.AssetGovernanceOrigin{}
		for i := range afterOrigins {
			cp := afterOrigins[i]
			afterMap[afterOrigins[i].Field] = &cp
		}
		after, err := buildDatasetGovernanceView(ctx, tx, tenantID, link, afterMap, defaults, now)
		if err != nil {
			return governanceInternal(err)
		}
		after.TodosSummary.GeneratedTodoKeys = todoKeyDifference(after.TodosSummary.OpenTodoKeys, before.TodosSummary.OpenTodoKeys)
		after.TodosSummary.ClosedTodoKeys = todoKeyDifference(before.TodosSummary.OpenTodoKeys, after.TodosSummary.OpenTodoKeys)
		result = after
		return nil
	})
	if err != nil {
		if conflict != nil {
			return nil, conflict
		}
		return nil, err
	}
	s.invalidateDatasets()
	return result, nil
}

func todoKeyDifference(a, b []string) []string {
	seen := map[string]bool{}
	for _, k := range b {
		seen[k] = true
	}
	out := []string{}
	for _, k := range a {
		if !seen[k] {
			out = append(out, k)
		}
	}
	return out
}

// ConfirmDatasetGovernance applies partial confirmations to the allowed origin
// fields and the legacy shadow columns in one transaction.
func (s *Service) ConfirmDatasetGovernance(ctx context.Context, tenantID, actorID, datasetID string, in GovernanceConfirmInput) (*DatasetGovernanceView, error) {
	var validated []validatedConfirmField
	return s.writeDatasetGovernance(ctx, tenantID, actorID, datasetID, in.ExpectedGovernanceVersion, true,
		func(tx repository.Store, link *model.DatasetLink, roles governanceActorRoles) error {
			v, err := validateConfirmFields(in.Fields)
			if err != nil {
				return err
			}
			for i := range v {
				f := &v[i]
				switch f.field {
				case model.GovernanceFieldOwner:
					if f.ownerID != "" {
						u, err := tx.GetUser(ctx, f.ownerID)
						if err != nil {
							return governanceInternal(err)
						}
						if u == nil || u.TenantID != tenantID || u.Status != model.UserStatusActive {
							return governanceBadRequest("owner_id must be an active user in the current tenant")
						}
					}
					if err := s.validateAssignableTeam(ctx, tx, tenantID, actorID, roles, f.ownerTeamID); err != nil {
						return err
					}
				case model.GovernanceFieldReview:
					if f.intervalDays == nil {
						defaults, err := tx.GetTenantGovernanceDefault(ctx, tenantID)
						if err != nil {
							return governanceInternal(err)
						}
						if defaults == nil || defaults.DefaultReviewIntervalDays == nil || *defaults.DefaultReviewIntervalDays <= 0 {
							return governanceBadRequest("tenant default review interval is not configured")
						}
						d := *defaults.DefaultReviewIntervalDays
						f.intervalDays = &d
					}
				}
			}
			validated = v
			return nil
		},
		func(tx repository.Store, now time.Time, link *model.DatasetLink, roles governanceActorRoles, omap map[string]*model.AssetGovernanceOrigin, before *DatasetGovernanceView) error {
			for i := range validated {
				v := &validated[i]
				oldField := before.Fields[v.field]
				oldValue := oldField.Value
				oldOrigin := omap[v.field]
				oldState := oldField.State
				oldSource := oldField.Source
				oldPolicy := oldField.PolicyVersion
				var newValue any
				switch v.field {
				case model.GovernanceFieldOwner:
					link.OwnerID = v.ownerID
					link.OwnerTeamID = v.ownerTeamID
					newValue = map[string]any{"owner_id": nullableStr(link.OwnerID), "owner_team_id": nullableStr(link.OwnerTeamID)}
				case model.GovernanceFieldSensitivity:
					link.Sensitivity = v.stringValue
					newValue = v.stringValue
				case model.GovernanceFieldBusinessDomain:
					link.BusinessDomain = v.stringValue
					newValue = v.stringValue
				case model.GovernanceFieldValidity:
					oldMode := link.ValidityMode
					oldExpired := link.ExpiresAt != nil
					link.ValidityMode = v.validityMode
					link.ExpiresAt = v.expiresAt
					if v.validityMode == "indefinite" && oldExpired && oldMode == "expires" {
						_ = oldMode
					}
					newValue = map[string]any{"mode": link.ValidityMode, "expires_at": utcTimePtr(link.ExpiresAt)}
				case model.GovernanceFieldReview:
					link.ReviewIntervalDays = v.intervalDays
					newValue = nil
					if v.intervalDays != nil {
						newValue = *v.intervalDays
					}
				}
				source := model.OriginGovernanceSourceManual
				confirmedBy := actorID
				confirmedAt := now
				origin := oldOrigin
				if origin == nil {
					origin = &model.AssetGovernanceOrigin{
						ID:        id.New(),
						TenantID:  tenantID,
						AssetType: model.GovernanceAssetTypeDataset,
						AssetID:   link.ID,
						Field:     v.field,
						CreatedBy: actorID,
						CreatedAt: now,
					}
				}
				origin.ConfirmationState = model.GovernanceStateConfirmed
				origin.Source = &source
				origin.ConfirmedBy = &confirmedBy
				origin.ConfirmedAt = &confirmedAt
				origin.ConfirmReason = v.reason
				origin.PolicyVersion = nil
				origin.UpdatedBy = actorID
				origin.UpdatedAt = now
				if oldOrigin == nil {
					if err := tx.CreateAssetGovernanceOrigin(ctx, origin); err != nil {
						return governanceInternal(err)
					}
				} else {
					if err := tx.UpdateAssetGovernanceOrigin(ctx, origin); err != nil {
						return governanceInternal(err)
					}
				}
				detail := map[string]any{
					"tenant_id":          tenantID,
					"asset_type":         model.GovernanceAssetTypeDataset,
					"asset_id":           link.ID,
					"field":              v.field,
					"old_value":          oldValue,
					"new_value":          newValue,
					"old_state":          oldState,
					"new_state":          model.GovernanceStateConfirmed,
					"old_source":         oldSource,
					"new_source":         source,
					"old_policy_version": oldPolicy,
					"new_policy_version": nil,
					"confirmed_by":       confirmedBy,
					"confirmed_at":       confirmedAt,
					"reason":             nil,
					"governance_version": link.GovernanceVersion + 1,
					"request_id":         governanceRequestID(ctx),
				}
				if v.reason != nil {
					detail["reason"] = *v.reason
				}
				if err := appendGovernanceAudit(ctx, tx, &model.AuditLog{
					TenantID:   tenantID,
					UserID:     actorID,
					Action:     "dataset.governance.confirm",
					Resource:   "knowledge-lifecycle",
					ResourceID: link.ID,
					At:         now,
					Scope:      "tenant",
				}, detail); err != nil {
					return err
				}
			}
			return nil
		})
}

// ClaimDatasetGovernance assigns the current user as owner and records the
// explicit claim confirmation.
func (s *Service) ClaimDatasetGovernance(ctx context.Context, tenantID, actorID, datasetID string, in GovernanceClaimInput) (*DatasetGovernanceView, error) {
	var reason *string
	var requestedTeam string
	return s.writeDatasetGovernance(ctx, tenantID, actorID, datasetID, in.ExpectedGovernanceVersion, true,
		func(tx repository.Store, link *model.DatasetLink, roles governanceActorRoles) error {
			if in.Reason != nil {
				r, err := trimGovernanceReason(*in.Reason, false, "reason")
				if err != nil {
					return err
				}
				reason = r
			}
			if in.OwnerTeamID.Set {
				if in.OwnerTeamID.Value == nil {
					requestedTeam = ""
				} else {
					requestedTeam = strings.TrimSpace(*in.OwnerTeamID.Value)
				}
				if err := s.validateAssignableTeam(ctx, tx, tenantID, actorID, roles, requestedTeam); err != nil {
					return err
				}
			}
			return nil
		},
		func(tx repository.Store, now time.Time, link *model.DatasetLink, roles governanceActorRoles, omap map[string]*model.AssetGovernanceOrigin, before *DatasetGovernanceView) error {
			teamID := link.OwnerTeamID
			if in.OwnerTeamID.Set {
				teamID = requestedTeam
			}
			oldField := before.Fields[model.GovernanceFieldOwner]
			oldValue := oldField.Value
			oldOrigin := omap[model.GovernanceFieldOwner]
			oldState := oldField.State
			oldSource := oldField.Source
			oldPolicy := oldField.PolicyVersion
			link.OwnerID = actorID
			link.OwnerTeamID = teamID
			newValue := map[string]any{"owner_id": actorID, "owner_team_id": nullableStr(teamID)}
			source := model.OriginGovernanceSourceManual
			confirmedBy := actorID
			confirmedAt := now
			origin := oldOrigin
			if origin == nil {
				origin = &model.AssetGovernanceOrigin{
					ID:        id.New(),
					TenantID:  tenantID,
					AssetType: model.GovernanceAssetTypeDataset,
					AssetID:   link.ID,
					Field:     model.GovernanceFieldOwner,
					CreatedBy: actorID,
					CreatedAt: now,
				}
			}
			origin.ConfirmationState = model.GovernanceStateConfirmed
			origin.Source = &source
			origin.ConfirmedBy = &confirmedBy
			origin.ConfirmedAt = &confirmedAt
			origin.ConfirmReason = reason
			origin.PolicyVersion = nil
			origin.UpdatedBy = actorID
			origin.UpdatedAt = now
			if oldOrigin == nil {
				if err := tx.CreateAssetGovernanceOrigin(ctx, origin); err != nil {
					return governanceInternal(err)
				}
			} else {
				if err := tx.UpdateAssetGovernanceOrigin(ctx, origin); err != nil {
					return governanceInternal(err)
				}
			}
			detail := map[string]any{
				"tenant_id":          tenantID,
				"asset_type":         model.GovernanceAssetTypeDataset,
				"asset_id":           link.ID,
				"field":              model.GovernanceFieldOwner,
				"old_value":          oldValue,
				"new_value":          newValue,
				"old_state":          oldState,
				"new_state":          model.GovernanceStateConfirmed,
				"old_source":         oldSource,
				"new_source":         source,
				"old_policy_version": oldPolicy,
				"new_policy_version": nil,
				"confirmed_by":       confirmedBy,
				"confirmed_at":       confirmedAt,
				"reason":             nil,
				"governance_version": link.GovernanceVersion + 1,
				"request_id":         governanceRequestID(ctx),
			}
			if reason != nil {
				detail["reason"] = *reason
			}
			return appendGovernanceAudit(ctx, tx, &model.AuditLog{
				TenantID:   tenantID,
				UserID:     actorID,
				Action:     "dataset.governance.claim",
				Resource:   "knowledge-lifecycle",
				ResourceID: link.ID,
				At:         now,
				Scope:      "tenant",
			}, detail)
		})
}
