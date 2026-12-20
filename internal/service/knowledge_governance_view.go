package service

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// governanceRiskOrder is the frozen 12-item risk order (435 §3.4).
var governanceRiskOrder = []string{
	"governance_state_unavailable",
	"owner_missing",
	"owner_reassignment",
	"owner_unconfirmed",
	"sensitivity_unclassified",
	"sensitivity_unconfirmed",
	"sensitivity_invalid",
	"business_domain_unconfirmed",
	"validity_unconfirmed",
	"validity_invalid_config",
	"validity_expired",
	"review_overdue",
}

// Frozen response shapes (doc/develop/435 §3.3-§3.8).

type DefaultsView struct {
	TenantID                  string     `json:"tenant_id"`
	PolicyVersion             int64      `json:"policy_version"`
	DefaultOwnerTeamID        *string    `json:"default_owner_team_id"`
	DefaultSensitivity        *string    `json:"default_sensitivity"`
	DefaultBusinessDomain     *string    `json:"default_business_domain"`
	DefaultValidityMode       *string    `json:"default_validity_mode"`
	DefaultValidityDays       *int       `json:"default_validity_days"`
	DefaultReviewIntervalDays *int       `json:"default_review_interval_days"`
	UpdatedBy                 *string    `json:"updated_by"`
	UpdatedAt                 *time.Time `json:"updated_at"`
}

type CompletenessView struct {
	RequiredFields  []string `json:"required_fields"`
	ConfirmedFields []string `json:"confirmed_fields"`
	MissingFields   []string `json:"missing_fields"`
	ConfirmedCount  int      `json:"confirmed_count"`
	Total           int      `json:"total"`
	Complete        bool     `json:"complete"`
}

type FieldView struct {
	Field         string         `json:"field"`
	State         string         `json:"state"`
	Source        *string        `json:"source"`
	PolicyVersion *int64         `json:"policy_version"`
	Value         any            `json:"value"`
	Runtime       string         `json:"runtime"`
	RuntimeDetail map[string]any `json:"runtime_detail"`
	ConfirmedBy   *string        `json:"confirmed_by"`
	ConfirmedAt   *time.Time     `json:"confirmed_at"`
	ConfirmReason *string        `json:"confirm_reason"`
}

type RiskView struct {
	RiskType     string   `json:"risk_type"`
	Field        any      `json:"field"`
	Priority     string   `json:"priority"`
	CurrentState string   `json:"current_state"`
	TodoKeys     []string `json:"todo_keys"`
}

type TodosSummaryView struct {
	OpenCount         int            `json:"open_count"`
	ByPriority        map[string]int `json:"by_priority"`
	OpenTodoKeys      []string       `json:"open_todo_keys"`
	GeneratedTodoKeys []string       `json:"generated_todo_keys"`
	ClosedTodoKeys    []string       `json:"closed_todo_keys"`
}

type DatasetGovernanceView struct {
	TenantID          string               `json:"tenant_id"`
	AssetType         string               `json:"asset_type"`
	AssetID           string               `json:"asset_id"`
	AssetName         string               `json:"asset_name"`
	ProjectID         *string              `json:"project_id"`
	GovernanceVersion int64                `json:"governance_version"`
	Completeness      CompletenessView     `json:"completeness"`
	Fields            map[string]FieldView `json:"fields"`
	Risks             []RiskView           `json:"risks"`
	TodosSummary      TodosSummaryView     `json:"todos_summary"`
}

type GovernanceTodoView struct {
	TodoKey           string    `json:"todo_key"`
	AssetType         string    `json:"asset_type"`
	AssetID           string    `json:"asset_id"`
	AssetName         string    `json:"asset_name"`
	ProjectID         *string   `json:"project_id"`
	Field             string    `json:"field"`
	TodoType          string    `json:"todo_type"`
	Priority          string    `json:"priority"`
	CurrentState      string    `json:"current_state"`
	RecommendedAction string    `json:"recommended_action"`
	PolicyVersion     int64     `json:"policy_version"`
	AsOf              time.Time `json:"as_of"`
	GeneratedAt       time.Time `json:"generated_at"`
}

type GovernanceTodoPage struct {
	Items    []GovernanceTodoView `json:"items"`
	Total    int                  `json:"total"`
	Page     int                  `json:"page"`
	PageSize int                  `json:"page_size"`
	AsOf     time.Time            `json:"as_of"`
}

type Asset360Section struct {
	Status string `json:"status"`
	Data   any    `json:"data" swaggertype:"object"`
	Note   string `json:"note"`
}

type Asset360View struct {
	AssetType string                     `json:"asset_type"`
	AssetID   string                     `json:"asset_id"`
	AsOf      time.Time                  `json:"as_of"`
	Sections  map[string]Asset360Section `json:"sections"`
}

var governanceRequiredFields = []string{
	model.GovernanceFieldOwner,
	model.GovernanceFieldSensitivity,
	model.GovernanceFieldBusinessDomain,
	model.GovernanceFieldValidity,
}

var governanceAllFields = []string{
	model.GovernanceFieldOwner,
	model.GovernanceFieldSensitivity,
	model.GovernanceFieldBusinessDomain,
	model.GovernanceFieldValidity,
	model.GovernanceFieldReview,
}

func canonicalSensitivityValue(raw string) (string, int, bool) {
	rank, ok := model.CanonicalSensitivityRank(raw)
	if !ok {
		return "", 0, false
	}
	return strings.ToLower(strings.TrimSpace(raw)), rank, true
}

func governanceBadRequest(msg string) error { return httperr.BadRequest(40000, msg) }

func trimGovernanceReason(raw string, required bool, field string) (*string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		if required {
			return nil, governanceBadRequest(field + " is required")
		}
		return nil, nil
	}
	if utf8.RuneCountInString(v) > 128 {
		return nil, governanceBadRequest(field + " must be at most 128 characters")
	}
	return &v, nil
}

func strPtr(v string) *string { return &v }

func nullableStr(v string) *string {
	if v == "" {
		return nil
	}
	return strPtr(v)
}

func utcTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

func defaultsView(tenantID string, row *model.TenantGovernanceDefault) DefaultsView {
	view := DefaultsView{TenantID: tenantID}
	if row == nil {
		return view
	}
	view.PolicyVersion = row.PolicyVersion
	view.DefaultOwnerTeamID = row.DefaultOwnerTeamID
	view.DefaultSensitivity = row.DefaultSensitivity
	view.DefaultBusinessDomain = row.DefaultBusinessDomain
	view.DefaultValidityMode = row.DefaultValidityMode
	view.DefaultValidityDays = row.DefaultValidityDays
	view.DefaultReviewIntervalDays = row.DefaultReviewIntervalDays
	if row.UpdatedBy != "" {
		u := row.UpdatedBy
		view.UpdatedBy = &u
	}
	t := row.UpdatedAt.UTC()
	view.UpdatedAt = &t
	return view
}

func conflictErr(view any) error {
	return httperr.New(409, httperr.CodeGovernanceVersionConflict, "governance version conflict").WithData(view)
}

func (s *Service) GetGovernanceDefaults(ctx context.Context, tenantID string) (DefaultsView, error) {
	row, err := s.Store.GetTenantGovernanceDefault(ctx, tenantID)
	if err != nil {
		return DefaultsView{}, err
	}
	return defaultsView(tenantID, row), nil
}

func (s *Service) loadDatasetGovernanceView(ctx context.Context, st repository.Store, tenantID string, link *model.DatasetLink, now time.Time) (*DatasetGovernanceView, error) {
	if link == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	origins, err := st.ListAssetGovernanceOrigins(ctx, tenantID, model.GovernanceAssetTypeDataset, link.ID)
	if err != nil {
		return nil, err
	}
	omap := map[string]*model.AssetGovernanceOrigin{}
	for i := range origins {
		omap[origins[i].Field] = &origins[i]
	}
	defaults, err := st.GetTenantGovernanceDefault(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return buildDatasetGovernanceView(ctx, st, tenantID, link, omap, defaults, now)
}

func fallbackOrigin(field string, link *model.DatasetLink) *model.AssetGovernanceOrigin {
	nonEmpty := false
	switch field {
	case model.GovernanceFieldOwner:
		nonEmpty = strings.TrimSpace(link.OwnerID) != "" || strings.TrimSpace(link.OwnerTeamID) != ""
	case model.GovernanceFieldSensitivity:
		nonEmpty = strings.TrimSpace(link.Sensitivity) != ""
	case model.GovernanceFieldBusinessDomain:
		nonEmpty = strings.TrimSpace(link.BusinessDomain) != ""
	case model.GovernanceFieldValidity:
		nonEmpty = link.ExpiresAt != nil
	case model.GovernanceFieldReview:
		nonEmpty = false
	}
	if !nonEmpty {
		return &model.AssetGovernanceOrigin{ConfirmationState: model.GovernanceStateUnclassified}
	}
	src := model.OriginGovernanceSourceSystemSync
	return &model.AssetGovernanceOrigin{ConfirmationState: model.GovernanceStatePendingConfirmation, Source: &src}
}

func stateOf(omap map[string]*model.AssetGovernanceOrigin, field string, link *model.DatasetLink) *model.AssetGovernanceOrigin {
	if o := omap[field]; o != nil {
		return o
	}
	return fallbackOrigin(field, link)
}

// reviewRuntimeState is the single F1-03 runtime calculation for the review
// field. It is computed on read, never persisted, and never falls back to the
// legacy review_status column or a hard-coded 90-day interval.
//
// Returned states are the old-interface vocabulary (unconfirmed/current/
// overdue/invalid_config); the frozen DatasetGovernanceView maps current to
// valid (435 §3.4).
func reviewRuntimeState(link *model.DatasetLink, origin *model.AssetGovernanceOrigin, now time.Time) (string, *time.Time) {
	if origin == nil || origin.ConfirmationState != model.GovernanceStateConfirmed {
		return "unconfirmed", nil
	}
	if link.ReviewIntervalDays == nil || *link.ReviewIntervalDays <= 0 {
		return "invalid_config", nil
	}
	base := link.LastReviewedAt
	if base == nil {
		base = origin.ConfirmedAt
	}
	if base == nil {
		return "invalid_config", nil
	}
	due := base.UTC().AddDate(0, 0, *link.ReviewIntervalDays)
	if now.UTC().After(due) {
		return "overdue", &due
	}
	return "current", &due
}

func effectiveSensitivityFor(link *model.DatasetLink, origin *model.AssetGovernanceOrigin) (string, string) {
	state := origin.ConfirmationState
	if state == model.GovernanceStateConfirmed {
		if v, _, ok := canonicalSensitivityValue(link.Sensitivity); ok {
			return v, "confirmed"
		}
		return model.SensitivityTopSecret, "invalid_value_fallback"
	}
	raw := strings.TrimSpace(link.Sensitivity)
	if raw == "" {
		return model.SensitivityConfidential, "unclassified_fallback"
	}
	v, _, ok := canonicalSensitivityValue(raw)
	if !ok {
		return model.SensitivityTopSecret, "invalid_value_fallback"
	}
	return pendingSensitivityEscalation(v), "unconfirmed_escalation"
}

// pendingSensitivityEscalation is the frozen F3-05 mapping for any unconfirmed
// canonical sensitivity value.
func pendingSensitivityEscalation(canonical string) string {
	switch canonical {
	case model.SensitivityPublic:
		return model.SensitivityInternal
	case model.SensitivityInternal, model.SensitivityRestricted:
		return model.SensitivityConfidential
	default:
		return model.SensitivityTopSecret
	}
}

func buildDatasetGovernanceView(ctx context.Context, st repository.Store, tenantID string, link *model.DatasetLink, omap map[string]*model.AssetGovernanceOrigin, defaults *model.TenantGovernanceDefault, now time.Time) (*DatasetGovernanceView, error) {
	fields := map[string]FieldView{}
	for _, field := range governanceAllFields {
		o := stateOf(omap, field, link)
		fv := FieldView{
			Field: field, State: o.ConfirmationState, Source: o.Source,
			ConfirmedBy: o.ConfirmedBy, ConfirmedAt: utcTimePtr(o.ConfirmedAt), ConfirmReason: o.ConfirmReason,
			RuntimeDetail: map[string]any{},
		}
		if o.Source != nil && *o.Source == model.OriginGovernanceSourceTenantDefault {
			fv.PolicyVersion = o.PolicyVersion
		}
		if o.ConfirmationState != model.GovernanceStateConfirmed {
			fv.ConfirmedBy, fv.ConfirmedAt, fv.ConfirmReason = nil, nil, nil
		}
		confirmed := o.ConfirmationState == model.GovernanceStateConfirmed
		switch field {
		case model.GovernanceFieldOwner:
			fv.Value = map[string]any{"owner_id": nullableStr(link.OwnerID), "owner_team_id": nullableStr(link.OwnerTeamID)}
			invalid := []map[string]string{}
			ownerValidity := "valid"
			personal := "unclaimed"
			readFailed := false
			if link.OwnerID == "" && link.OwnerTeamID == "" {
				ownerValidity = "unassigned"
			} else {
				if link.OwnerID != "" {
					u, err := st.GetUser(ctx, link.OwnerID)
					if err != nil {
						readFailed = true
					} else if u == nil || u.TenantID != tenantID || u.Status != model.UserStatusActive {
						invalid = append(invalid, map[string]string{"principal_type": "user", "principal_id": link.OwnerID})
						personal = "needs_reassignment"
					} else {
						personal = "valid"
					}
				}
				if !readFailed && link.OwnerTeamID != "" {
					t, err := st.GetTeam(ctx, tenantID, link.OwnerTeamID)
					if err != nil {
						readFailed = true
					} else if t == nil {
						invalid = append(invalid, map[string]string{"principal_type": "team", "principal_id": link.OwnerTeamID})
					} else if link.OwnerID != "" && personal == "valid" {
						// F5-05/B-04: when both a personal and a team owner are
						// specified, the personal owner must still have a valid
						// relationship with that team (membership row or team
						// ownership). Removal from the team makes the owner pair
						// needs_reassignment even though the team row survives.
						member := t.OwnerID == link.OwnerID
						if !member {
							var merr error
							member, merr = st.UserBelongsToTeam(ctx, tenantID, link.OwnerTeamID, link.OwnerID)
							if merr != nil {
								readFailed = true
							}
						}
						if !readFailed && !member {
							invalid = append(invalid, map[string]string{"principal_type": "user", "principal_id": link.OwnerID})
							personal = "needs_reassignment"
						}
					}
				}
				if readFailed {
					ownerValidity = "unknown"
					personal = "unknown"
					invalid = []map[string]string{}
				} else if len(invalid) > 0 {
					ownerValidity = "needs_reassignment"
				}
			}
			if !confirmed {
				fv.Runtime = "unconfirmed"
			} else if ownerValidity == "unknown" {
				fv.Runtime = "unknown"
			} else if ownerValidity == "unassigned" || ownerValidity == "needs_reassignment" {
				fv.Runtime = "needs_reassignment"
			} else {
				fv.Runtime = "valid"
			}
			fv.RuntimeDetail = map[string]any{
				"owner_validity": ownerValidity, "personal_owner": personal, "invalid_principals": invalid,
			}
		case model.GovernanceFieldSensitivity:
			raw := strings.TrimSpace(link.Sensitivity)
			if raw == "" {
				fv.Value = nil
			} else if canon, _, ok := canonicalSensitivityValue(raw); ok {
				fv.Value = canon
			} else {
				fv.Value = link.Sensitivity
			}
			eff, reason := effectiveSensitivityFor(link, o)
			fv.RuntimeDetail = map[string]any{"effective_sensitivity": eff, "effective_reason": reason}
			if !confirmed {
				fv.Runtime = "unconfirmed"
			} else if reason != "confirmed" {
				fv.Runtime = "invalid_config"
			} else {
				fv.Runtime = "valid"
			}
		case model.GovernanceFieldBusinessDomain:
			if strings.TrimSpace(link.BusinessDomain) == "" {
				fv.Value = nil
			} else {
				fv.Value = link.BusinessDomain
			}
			if !confirmed {
				fv.Runtime = "unconfirmed"
			} else {
				v := strings.TrimSpace(link.BusinessDomain)
				if v == "" || utf8.RuneCountInString(v) > 64 {
					fv.Runtime = "invalid_config"
				} else {
					fv.Runtime = "valid"
				}
			}
		case model.GovernanceFieldValidity:
			mode := link.ValidityMode
			if mode == "" {
				mode = model.ValidityModeUnset
			}
			fv.Value = map[string]any{"mode": mode, "expires_at": utcTimePtr(link.ExpiresAt)}
			if !confirmed {
				fv.Runtime = "unconfirmed"
			} else if mode == model.ValidityModeIndefinite {
				fv.Runtime = "valid"
			} else if mode == model.ValidityModeExpires && link.ExpiresAt != nil {
				if now.After(*link.ExpiresAt) {
					fv.Runtime = "expired"
				} else {
					fv.Runtime = "valid"
				}
			} else {
				fv.Runtime = "invalid_config"
			}
		case model.GovernanceFieldReview:
			var effective *int
			if confirmed && link.ReviewIntervalDays != nil && *link.ReviewIntervalDays > 0 {
				v := *link.ReviewIntervalDays
				effective = &v
			} else if !confirmed && o.ConfirmationState == model.GovernanceStateSuggested && o.Source != nil && *o.Source == model.OriginGovernanceSourceTenantDefault && defaults != nil && defaults.DefaultReviewIntervalDays != nil {
				v := *defaults.DefaultReviewIntervalDays
				effective = &v
			}
			fv.Value = map[string]any{"interval_days": link.ReviewIntervalDays, "effective_interval_days": effective}
			runtime, nextDue := reviewRuntimeState(link, o, now)
			var baseline *time.Time
			if confirmed {
				base := link.LastReviewedAt
				if base == nil {
					base = o.ConfirmedAt
				}
				if base != nil {
					v := base.UTC()
					baseline = &v
				}
			}
			var lastReviewed *time.Time
			if link.LastReviewedAt != nil {
				lastReviewed = utcTimePtr(link.LastReviewedAt)
			}
			fv.RuntimeDetail = map[string]any{"next_review_due": nextDue, "last_reviewed_at": lastReviewed, "baseline_at": baseline}
			switch runtime {
			case "current":
				fv.Runtime = "valid"
			default:
				fv.Runtime = runtime
			}
		}
		fields[field] = fv
	}
	completeness := CompletenessView{
		RequiredFields:  governanceRequiredFields,
		ConfirmedFields: []string{},
		MissingFields:   []string{},
		Total:           4,
	}
	for _, field := range governanceRequiredFields {
		if fields[field].State == model.GovernanceStateConfirmed {
			completeness.ConfirmedFields = append(completeness.ConfirmedFields, field)
		} else {
			completeness.MissingFields = append(completeness.MissingFields, field)
		}
	}
	completeness.ConfirmedCount = len(completeness.ConfirmedFields)
	completeness.Complete = completeness.ConfirmedCount == 4
	todos := deriveGovernanceTodos(link, fields, omap, now)
	risks := deriveGovernanceRisks(fields, todos)
	projectID := nullableStr(link.ProjectID)
	view := &DatasetGovernanceView{
		TenantID: tenantID, AssetType: model.GovernanceAssetTypeDataset, AssetID: link.ID, AssetName: link.Name,
		ProjectID: projectID, GovernanceVersion: link.GovernanceVersion,
		Completeness: completeness, Fields: fields, Risks: risks,
		TodosSummary: summarizeTodos(todos, nil, nil),
	}
	return view, nil
}

func summarizeTodos(todos []GovernanceTodoView, generated, closed []string) TodosSummaryView {
	keys := make([]string, 0, len(todos))
	by := map[string]int{"P0": 0, "P1": 0, "P2": 0}
	for _, t := range todos {
		keys = append(keys, t.TodoKey)
		by[t.Priority]++
	}
	if generated == nil {
		generated = []string{}
	}
	if closed == nil {
		closed = []string{}
	}
	return TodosSummaryView{OpenCount: len(todos), ByPriority: by, OpenTodoKeys: keys, GeneratedTodoKeys: generated, ClosedTodoKeys: closed}
}

func todoKey(assetID, todoType, field string, pv int64) string {
	return model.GovernanceAssetTypeDataset + ":" + assetID + ":" + todoType + ":" + field + ":" + itoa64(pv)
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	buf := [24]byte{}
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func deriveGovernanceTodos(link *model.DatasetLink, fields map[string]FieldView, omap map[string]*model.AssetGovernanceOrigin, now time.Time) []GovernanceTodoView {
	now = now.UTC()
	out := []GovernanceTodoView{}
	add := func(todoType, field, priority, currentState, action string) {
		pv := int64(0)
		if o := omap[field]; o != nil && o.PolicyVersion != nil {
			pv = *o.PolicyVersion
		}
		out = append(out, GovernanceTodoView{
			TodoKey: todoKey(link.ID, todoType, field, pv), AssetType: model.GovernanceAssetTypeDataset,
			AssetID: link.ID, AssetName: link.Name, ProjectID: nullableStr(link.ProjectID), Field: field, TodoType: todoType,
			Priority: priority, CurrentState: currentState, RecommendedAction: action, PolicyVersion: pv,
			AsOf: now, GeneratedAt: now,
		})
	}
	owner := fields[model.GovernanceFieldOwner]
	ownerValidity, _ := owner.RuntimeDetail["owner_validity"].(string)
	if ownerValidity == "unassigned" {
		add("owner_missing", model.GovernanceFieldOwner, "P0", "unassigned", "assign_owner")
	} else if ownerValidity == "needs_reassignment" {
		add("owner_reassignment", model.GovernanceFieldOwner, "P0", "needs_reassignment", "reassign_owner")
	} else if ownerValidity == "valid" && owner.State != model.GovernanceStateConfirmed {
		add("owner_unconfirmed", model.GovernanceFieldOwner, "P1", owner.State, "confirm_owner")
	}
	sens := fields[model.GovernanceFieldSensitivity]
	reason, _ := sens.RuntimeDetail["effective_reason"].(string)
	if reason == "unclassified_fallback" {
		add("sensitivity_unclassified", model.GovernanceFieldSensitivity, "P0", "unclassified", "confirm_sensitivity")
	} else if reason == "unconfirmed_escalation" && sens.State != model.GovernanceStateConfirmed {
		add("sensitivity_unconfirmed", model.GovernanceFieldSensitivity, "P0", sens.State, "confirm_sensitivity")
	} else if reason == "invalid_value_fallback" {
		add("sensitivity_invalid", model.GovernanceFieldSensitivity, "P0", "invalid_value_fallback", "confirm_sensitivity")
	}
	bd := fields[model.GovernanceFieldBusinessDomain]
	if bd.State != model.GovernanceStateConfirmed {
		add("business_domain_unconfirmed", model.GovernanceFieldBusinessDomain, "P1", bd.State, "confirm_business_domain")
	}
	val := fields[model.GovernanceFieldValidity]
	if val.State != model.GovernanceStateConfirmed {
		add("validity_unconfirmed", model.GovernanceFieldValidity, "P1", "unconfirmed", "confirm_validity")
	} else if val.Runtime == "invalid_config" {
		add("validity_invalid_config", model.GovernanceFieldValidity, "P1", "invalid_config", "confirm_validity")
	} else if val.Runtime == "expired" {
		add("validity_expired", model.GovernanceFieldValidity, "P2", "expired", "confirm_validity")
	}
	rev := fields[model.GovernanceFieldReview]
	if rev.State != model.GovernanceStateConfirmed {
		add("review_unconfirmed", model.GovernanceFieldReview, "P2", "unconfirmed", "confirm_review")
	} else if rev.Runtime == "overdue" {
		add("review_overdue", model.GovernanceFieldReview, "P2", "overdue", "execute_review")
	}
	sortGovernanceTodos(out)
	return out
}

func priorityRank(p string) int {
	switch p {
	case "P0":
		return 0
	case "P1":
		return 1
	default:
		return 2
	}
}

func fieldRank(f string) int {
	for i, v := range governanceAllFields {
		if v == f {
			return i
		}
	}
	return 9
}

func sortGovernanceTodos(list []GovernanceTodoView) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if priorityRank(a.Priority) != priorityRank(b.Priority) {
			return priorityRank(a.Priority) < priorityRank(b.Priority)
		}
		if a.AssetID != b.AssetID {
			return a.AssetID < b.AssetID
		}
		if fieldRank(a.Field) != fieldRank(b.Field) {
			return fieldRank(a.Field) < fieldRank(b.Field)
		}
		return a.TodoType < b.TodoType
	})
}

func deriveGovernanceRisks(fields map[string]FieldView, todos []GovernanceTodoView) []RiskView {
	out := []RiskView{}
	keysFor := func(field, todoType string) []string {
		keys := []string{}
		for _, t := range todos {
			if t.Field == field && t.TodoType == todoType {
				keys = append(keys, t.TodoKey)
			}
		}
		return keys
	}
	add := func(rt string, field any, priority, state, todoType, fieldName string) {
		out = append(out, RiskView{RiskType: rt, Field: field, Priority: priority, CurrentState: state, TodoKeys: keysFor(fieldName, todoType)})
	}
	owner := fields[model.GovernanceFieldOwner]
	ov, _ := owner.RuntimeDetail["owner_validity"].(string)
	if ov == "unassigned" {
		add("owner_missing", model.GovernanceFieldOwner, "P0", "unassigned", "owner_missing", model.GovernanceFieldOwner)
	}
	if ov == "needs_reassignment" {
		add("owner_reassignment", model.GovernanceFieldOwner, "P0", "needs_reassignment", "owner_reassignment", model.GovernanceFieldOwner)
	}
	if ov == "valid" && owner.State != model.GovernanceStateConfirmed {
		add("owner_unconfirmed", model.GovernanceFieldOwner, "P1", owner.State, "owner_unconfirmed", model.GovernanceFieldOwner)
	}
	sens := fields[model.GovernanceFieldSensitivity]
	sr, _ := sens.RuntimeDetail["effective_reason"].(string)
	if sr == "unclassified_fallback" {
		add("sensitivity_unclassified", model.GovernanceFieldSensitivity, "P0", "unclassified", "sensitivity_unclassified", model.GovernanceFieldSensitivity)
	}
	if sr == "unconfirmed_escalation" && sens.State != model.GovernanceStateConfirmed {
		add("sensitivity_unconfirmed", model.GovernanceFieldSensitivity, "P0", sens.State, "sensitivity_unconfirmed", model.GovernanceFieldSensitivity)
	}
	if sr == "invalid_value_fallback" {
		add("sensitivity_invalid", model.GovernanceFieldSensitivity, "P0", "invalid_value_fallback", "sensitivity_invalid", model.GovernanceFieldSensitivity)
	}
	bd := fields[model.GovernanceFieldBusinessDomain]
	if bd.State != model.GovernanceStateConfirmed {
		add("business_domain_unconfirmed", model.GovernanceFieldBusinessDomain, "P1", bd.State, "business_domain_unconfirmed", model.GovernanceFieldBusinessDomain)
	}
	val := fields[model.GovernanceFieldValidity]
	if val.State != model.GovernanceStateConfirmed {
		add("validity_unconfirmed", model.GovernanceFieldValidity, "P1", val.Runtime, "validity_unconfirmed", model.GovernanceFieldValidity)
	}
	if val.Runtime == "invalid_config" {
		add("validity_invalid_config", model.GovernanceFieldValidity, "P1", "invalid_config", "validity_invalid_config", model.GovernanceFieldValidity)
	}
	if val.Runtime == "expired" {
		add("validity_expired", model.GovernanceFieldValidity, "P2", "expired", "validity_expired", model.GovernanceFieldValidity)
	}
	rev := fields[model.GovernanceFieldReview]
	if rev.State == model.GovernanceStateConfirmed && rev.Runtime == "overdue" {
		add("review_overdue", model.GovernanceFieldReview, "P2", "overdue", "review_overdue", model.GovernanceFieldReview)
	}
	return out
}
