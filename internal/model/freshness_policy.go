package model

import "time"

// Freshness policy storage (doc/306 §11.5, G4 in doc/412).
//
// The freshness surface could already say three things about a source — is the
// pipeline working, did what we observed reach a reader, is the content still
// usable — and nothing about what the workspace *promised*. `FreshnessPolicyView`
// therefore reported `configured: false` and four null thresholds, and each row
// carried `sync_sla_due_at` / `publish_sla_due_at` as permanent nils. This table is
// where the promise lives.
//
// Two scope types, and only two:
//
//	tenant   one row per workspace (scope_id = ''). The default every dataset
//	         inherits.
//	dataset  an override for one dataset. A field left null inherits the tenant
//	         value for that field; a field set null on both levels means "not
//	         compared", which is a different answer from "compared and met".
//
// `dataset_class` (doc/306 §11.5) is deliberately absent: it would introduce a
// third level whose precedence nobody consumes yet, and the first question it
// would raise — "which of the three is the policy?" — is the question this table
// exists to answer, not to ask.
//
// Null is not zero. `sync_sla_minutes = 0` would mean "must be observed
// continuously", and a policy field nobody filled in must never be read as that
// promise (the same reasoning as `FreshnessPolicyView`'s comment: a hardcoded
// default turns a promise nobody made into a red light nobody can fix).
type FreshnessPolicy struct {
	ID       string `gorm:"primaryKey;size:64" json:"id"`
	TenantID string `gorm:"size:64;not null;uniqueIndex:idx_rgx_freshness_policy_scope,priority:1" json:"tenant_id"`
	// ScopeType is `tenant` or `dataset`; ScopeID is '' for a tenant row.
	ScopeType string `gorm:"size:16;not null;uniqueIndex:idx_rgx_freshness_policy_scope,priority:2" json:"scope_type"`
	ScopeID   string `gorm:"size:64;not null;default:'';uniqueIndex:idx_rgx_freshness_policy_scope,priority:3" json:"scope_id"`

	// Minutes / days. Each nil means "this dimension is not compared".
	SyncSLAMinutes       *int `gorm:"column:sync_sla_minutes" json:"sync_sla_minutes"`
	PublishSLAMinutes    *int `gorm:"column:publish_sla_minutes" json:"publish_sla_minutes"`
	CheckIntervalMinutes *int `gorm:"column:check_interval_minutes" json:"check_interval_minutes"`
	ContentReviewDays    *int `gorm:"column:content_review_days" json:"content_review_days"`

	UpdatedBy string    `gorm:"size:64" json:"updated_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (FreshnessPolicy) TableName() string { return "rgx_freshness_policy" }

const (
	FreshnessScopeTenant  = "tenant"
	FreshnessScopeDataset = "dataset"
)

// FreshnessScopeTypes is the closed set accepted by the API. The order is the
// resolution order: the narrower scope is listed first so a reader who prints the
// slice prints "what overrides what".
func FreshnessScopeTypes() []string {
	return []string{FreshnessScopeDataset, FreshnessScopeTenant}
}

func IsFreshnessScopeType(scope string) bool {
	for _, candidate := range FreshnessScopeTypes() {
		if candidate == scope {
			return true
		}
	}
	return false
}

// SLA verdicts. These live *beside* a dimension's state, never instead of it
// (doc/306 §5.4 / `internal/model/document_freshness.go`): a source can be
// `up_to_date` and `overdue` at once, and collapsing the two would recreate the
// single-enum failure the three dimensions were introduced to fix.
const (
	SLAWithin     = "within"
	SLAOverdue    = "overdue"
	SLAUnmeasured = "unmeasured"
)

// SLAStates is the closed set. `unmeasured` is listed last on purpose: it is the
// answer when there is no promise or no anchor, and it is never a synonym for
// `within` — an empty policy is not a met policy.
func SLAStates() []string {
	return []string{SLAWithin, SLAOverdue, SLAUnmeasured}
}

func IsSLAState(state string) bool {
	for _, candidate := range SLAStates() {
		if candidate == state {
			return true
		}
	}
	return false
}

// FreshnessPolicyBounds are the accepted ranges. A zero or negative threshold is
// rejected rather than stored: `publish_sla_minutes: 0` reads as "must be
// published instantly", and the honest way to say "do not compare this" is null.
const (
	FreshnessSLAMinutesMin = 1
	FreshnessSLAMinutesMax = 525600 // one year
	FreshnessReviewDaysMin = 1
	FreshnessReviewDaysMax = 3650 // ten years
)

// ValidateFreshnessThresholds checks the four nullable fields and returns the
// first problem it finds. Callers pass the values they are about to store, so an
// out-of-range number is refused before it can be read as a promise.
func ValidateFreshnessThresholds(syncSLA, publishSLA, checkInterval, reviewDays *int) error {
	minutes := []struct {
		name  string
		value *int
	}{
		{"sync_sla_minutes", syncSLA},
		{"publish_sla_minutes", publishSLA},
		{"check_interval_minutes", checkInterval},
	}
	for _, field := range minutes {
		if field.value == nil {
			continue
		}
		if *field.value < FreshnessSLAMinutesMin || *field.value > FreshnessSLAMinutesMax {
			return &FreshnessPolicyFieldError{Field: field.name, Reason: "must be between 1 and 525600 minutes, or null to not compare it"}
		}
	}
	if reviewDays != nil && (*reviewDays < FreshnessReviewDaysMin || *reviewDays > FreshnessReviewDaysMax) {
		return &FreshnessPolicyFieldError{Field: "content_review_days", Reason: "must be between 1 and 3650 days, or null to not compare it"}
	}
	return nil
}

// FreshnessPolicyFieldError names the offending field so the handler can answer
// 400 with the field instead of a sentence the caller has to parse.
type FreshnessPolicyFieldError struct {
	Field  string
	Reason string
}

func (e *FreshnessPolicyFieldError) Error() string {
	return "freshness policy: " + e.Field + " " + e.Reason
}

// IsEmpty reports that no threshold is set. Such a row stores nothing, so the
// write path treats it as a delete instead of creating a policy whose every
// comparison is "not compared" — a `configured: true` that compares nothing is
// exactly the false reading this table was added to remove.
func (p FreshnessPolicy) IsEmpty() bool {
	return p.SyncSLAMinutes == nil && p.PublishSLAMinutes == nil &&
		p.CheckIntervalMinutes == nil && p.ContentReviewDays == nil
}
