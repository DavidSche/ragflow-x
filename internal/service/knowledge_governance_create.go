package service

import (
	"context"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// initialDatasetGovernance writes the five initial origin rows for a newly
// created dataset in the same transaction, following 434 F1/F2/F5-04: tenant
// defaults become suggested/tenant_default, otherwise owner falls back to the
// creator suggestion and remaining fields stay unclassified.
func (s *Service) writeInitialDatasetGovernance(
	ctx context.Context,
	tx repository.Store,
	tenantID, actorID string,
	link *model.DatasetLink,
	now time.Time,
	scenarioDefaults *ScenarioPackGovernance,
) error {
	var defaults *model.TenantGovernanceDefault
	if d, derr := tx.GetTenantGovernanceDefault(ctx, tenantID); derr != nil {
		return derr
	} else {
		defaults = d
	}
	var policyVersion *int64
	if defaults != nil && defaults.PolicyVersion > 0 {
		v := defaults.PolicyVersion
		policyVersion = &v
	}
	createdBy := "system"
	if strings.TrimSpace(actorID) != "" {
		createdBy = actorID
	}
	origins := make([]*model.AssetGovernanceOrigin, 0, 5)
	newOrigin := func(field string) *model.AssetGovernanceOrigin {
		o := &model.AssetGovernanceOrigin{
			ID:                id.New(),
			TenantID:          tenantID,
			AssetType:         model.GovernanceAssetTypeDataset,
			AssetID:           link.ID,
			Field:             field,
			ConfirmationState: model.GovernanceStateUnclassified,
			CreatedBy:         createdBy,
			UpdatedBy:         createdBy,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		origins = append(origins, o)
		return o
	}
	markSuggested := func(o *model.AssetGovernanceOrigin, source string, pv *int64) {
		o.ConfirmationState = model.GovernanceStateSuggested
		src := source
		o.Source = &src
		o.PolicyVersion = pv
	}

	// owner
	ownerOrigin := newOrigin(model.GovernanceFieldOwner)
	if defaults != nil && defaults.DefaultOwnerTeamID != nil && strings.TrimSpace(*defaults.DefaultOwnerTeamID) != "" {
		link.OwnerTeamID = strings.TrimSpace(*defaults.DefaultOwnerTeamID)
		markSuggested(ownerOrigin, model.OriginGovernanceSourceTenantDefault, policyVersion)
	} else if strings.TrimSpace(actorID) != "" {
		link.OwnerID = strings.TrimSpace(actorID)
		markSuggested(ownerOrigin, model.OriginGovernanceSourceCreator, nil)
	}

	// sensitivity
	sensitivityOrigin := newOrigin(model.GovernanceFieldSensitivity)
	if defaults != nil && defaults.DefaultSensitivity != nil {
		if canon, _, ok := canonicalSensitivityValue(*defaults.DefaultSensitivity); ok {
			link.Sensitivity = canon
			markSuggested(sensitivityOrigin, model.OriginGovernanceSourceTenantDefault, policyVersion)
		}
	} else if scenarioDefaults != nil && strings.TrimSpace(actorID) != "" && scenarioDefaults.Sensitivity != "" {
		if canon, _, ok := canonicalSensitivityValue(scenarioDefaults.Sensitivity); ok {
			link.Sensitivity = canon
			markSuggested(sensitivityOrigin, model.OriginGovernanceSourceCreator, nil)
		}
	}

	// business_domain
	domainOrigin := newOrigin(model.GovernanceFieldBusinessDomain)
	if defaults != nil && defaults.DefaultBusinessDomain != nil && strings.TrimSpace(*defaults.DefaultBusinessDomain) != "" {
		link.BusinessDomain = strings.TrimSpace(*defaults.DefaultBusinessDomain)
		markSuggested(domainOrigin, model.OriginGovernanceSourceTenantDefault, policyVersion)
	} else if scenarioDefaults != nil && strings.TrimSpace(actorID) != "" && strings.TrimSpace(scenarioDefaults.BusinessDomain) != "" {
		link.BusinessDomain = strings.TrimSpace(scenarioDefaults.BusinessDomain)
		markSuggested(domainOrigin, model.OriginGovernanceSourceCreator, nil)
	}

	// validity
	validityOrigin := newOrigin(model.GovernanceFieldValidity)
	link.ValidityMode = model.ValidityModeUnset
	if defaults != nil && defaults.DefaultValidityMode != nil {
		switch strings.TrimSpace(*defaults.DefaultValidityMode) {
		case model.ValidityModeIndefinite:
			link.ValidityMode = model.ValidityModeIndefinite
			link.ExpiresAt = nil
			markSuggested(validityOrigin, model.OriginGovernanceSourceTenantDefault, policyVersion)
		case model.ValidityModeExpires:
			if defaults.DefaultValidityDays != nil && *defaults.DefaultValidityDays > 0 {
				link.ValidityMode = model.ValidityModeExpires
				exp := link.CreatedAt.UTC().AddDate(0, 0, *defaults.DefaultValidityDays)
				link.ExpiresAt = &exp
				markSuggested(validityOrigin, model.OriginGovernanceSourceTenantDefault, policyVersion)
			}
		}
	} else if scenarioDefaults != nil && strings.TrimSpace(actorID) != "" && scenarioDefaults.ValidityDays > 0 {
		link.ValidityMode = model.ValidityModeExpires
		exp := link.CreatedAt.UTC().AddDate(0, 0, scenarioDefaults.ValidityDays)
		link.ExpiresAt = &exp
		markSuggested(validityOrigin, model.OriginGovernanceSourceCreator, nil)
	}

	// review (inherits tenant default through NULL interval)
	reviewOrigin := newOrigin(model.GovernanceFieldReview)
	if defaults != nil && defaults.DefaultReviewIntervalDays != nil && *defaults.DefaultReviewIntervalDays > 0 {
		link.ReviewIntervalDays = nil
		markSuggested(reviewOrigin, model.OriginGovernanceSourceTenantDefault, policyVersion)
	} else if scenarioDefaults != nil && strings.TrimSpace(actorID) != "" && scenarioDefaults.ReviewIntervalDays > 0 {
		days := scenarioDefaults.ReviewIntervalDays
		link.ReviewIntervalDays = &days
		markSuggested(reviewOrigin, model.OriginGovernanceSourceCreator, nil)
	}

	link.GovernanceVersion = 1
	if err := tx.CreateDatasetLink(ctx, link); err != nil {
		return err
	}
	fieldAudits := make([]map[string]any, 0, len(origins))
	for _, o := range origins {
		if err := tx.CreateAssetGovernanceOrigin(ctx, o); err != nil {
			return err
		}
		if o.ConfirmationState != model.GovernanceStateSuggested {
			continue
		}
		fieldAudits = append(fieldAudits, map[string]any{
			"field":              o.Field,
			"old_value":          initialFieldValue(o.Field, nil),
			"new_value":          initialFieldValue(o.Field, link),
			"old_state":          model.GovernanceStateUnclassified,
			"new_state":          o.ConfirmationState,
			"old_source":         nil,
			"new_source":         sourceForOrigin(o),
			"old_policy_version": nil,
			"new_policy_version": policyVersionForOrigin(o),
		})
	}
	if len(fieldAudits) > 0 {
		detail := map[string]any{
			"tenant_id":          tenantID,
			"asset_type":         model.GovernanceAssetTypeDataset,
			"asset_id":           link.ID,
			"source":             model.OriginGovernanceSourceSystemSync,
			"trigger":            "system_sync",
			"policy_version":     nil,
			"fields":             fieldAudits,
			"governance_version": link.GovernanceVersion,
			"trigger_reason":     "initial governance suggestion",
			"request_id":         governanceRequestID(ctx),
		}
		if err := appendGovernanceAudit(ctx, tx, &model.AuditLog{
			TenantID:   tenantID,
			UserID:     createdBy,
			Action:     "dataset.governance.sync",
			Resource:   "knowledge-lifecycle",
			ResourceID: link.ID,
			At:         now,
			Scope:      "tenant",
		}, detail); err != nil {
			return err
		}
	}
	return nil
}

func initialFieldValue(field string, link *model.DatasetLink) any {
	if link == nil {
		return nil
	}
	switch field {
	case model.GovernanceFieldOwner:
		return map[string]any{"owner_id": nullableStr(link.OwnerID), "owner_team_id": nullableStr(link.OwnerTeamID)}
	case model.GovernanceFieldSensitivity:
		return nullableStr(link.Sensitivity)
	case model.GovernanceFieldBusinessDomain:
		return nullableStr(link.BusinessDomain)
	case model.GovernanceFieldValidity:
		return map[string]any{"mode": link.ValidityMode, "expires_at": utcTimePtr(link.ExpiresAt)}
	case model.GovernanceFieldReview:
		if link.ReviewIntervalDays == nil {
			return nil
		}
		return *link.ReviewIntervalDays
	}
	return nil
}

func policyVersionForOrigin(o *model.AssetGovernanceOrigin) *int64 {
	if o.PolicyVersion == nil {
		return nil
	}
	v := *o.PolicyVersion
	return &v
}

func sourceForOrigin(o *model.AssetGovernanceOrigin) *string {
	if o.Source == nil {
		return nil
	}
	s := *o.Source
	return &s
}
