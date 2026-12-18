package model

import (
	"strings"
	"time"
)

// Sensitivity routing policy (doc/develop/419 row 11, G8 in doc/412).
//
// The grading vocabulary is the dataset sensitivity level and only that: it is
// the one scale in this product that fails closed (see
// service/retrieval_pushdown.go#normalizeSensitivity) and the one already
// consumed by the retrieval pushdown and the answer projection. A second
// vocabulary — document governance levels — exists but has its own consumer and
// is not consulted here.
//
// A policy row answers exactly one question: *given this dataset sensitivity,
// which model alias may answer, and how deep may the retrieval go?* No row means
// "no routing", which is not the same as "routed to the default": the evidence
// records the absence with its own reason so nobody can mistake one for the
// other.
const (
	// SensitivityRoutingPolicyVersion identifies the evidence shape written to
	// rgx_answer_authorization_projection and the routing reason set.
	SensitivityRoutingPolicyVersion = "sensitivity-routing.v1"

	// Sensitivity levels on the scale, ordered. public < internal < restricted <
	// confidential; anything unknown sorts with confidential (fail-closed).
	SensitivityPublic       = "public"
	SensitivityInternal     = "internal"
	SensitivityRestricted   = "restricted"
	SensitivityConfidential = "confidential"
)

// Egress classes for a model provider. Empty on the row reads as external
// (fail-closed): an operator who has not said "this model stays in the
// deployment" has not said it does.
const (
	EgressClassLocal    = "local"
	EgressClassExternal = "external"
)

// SensitivityRoutingReason is the closed set of reasons an answer was routed the
// way it was. Readable by a caller: it is the "降级要有可读的理由" half of the
// row's judging criterion.
const (
	RoutingReasonRoutedBySensitivity = "routed_by_sensitivity"
	RoutingReasonNoPolicy            = "no_policy_for_sensitivity"
	RoutingReasonPolicyLookupFailed  = "policy_lookup_failed"
	RoutingReasonPolicyDisabled      = "policy_disabled"
	RoutingReasonCapApplied          = "cap_applied"
	RoutingReasonEgressBlocked       = "egress_blocked"
	RoutingReasonNoDatasets          = "no_datasets"
	RoutingReasonModelAliasInvalid   = "model_alias_invalid"
)

// SensitivityRank maps a sensitivity string onto its numeric rank. Unknown
// values rank with confidential: the same direction as normalizeSensitivity,
// which is the authority this copy follows.
func SensitivityRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case SensitivityPublic:
		return 0
	case SensitivityInternal, "":
		return 1
	case SensitivityRestricted:
		return 2
	case SensitivityConfidential:
		return 3
	default:
		return 3
	}
}

// NormalizeEgressClass reads a provider's egress class fail-closed: anything
// that is not explicitly `local` is `external`.
func NormalizeEgressClass(class string) string {
	if strings.EqualFold(strings.TrimSpace(class), EgressClassLocal) {
		return EgressClassLocal
	}
	return EgressClassExternal
}

// SensitivityRoutingPolicy is one tenant's rule for one sensitivity level.
// A tenant has at most one row per sensitivity (unique index on tenant +
// sensitivity): the router reads the single applicable row and never has to
// resolve precedence between two rules that both claim `confidential`.
type SensitivityRoutingPolicy struct {
	ID       string `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID string `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_sensitivity_routing,priority:1" json:"tenant_id"`
	// Sensitivity is the grading level this rule applies to. Stored lower-cased
	// and trimmed by the write path; a row with an unknown value is treated as
	// confidential on read via SensitivityRank.
	Sensitivity string `gorm:"column:sensitivity;size:32;not null;uniqueIndex:uk_sensitivity_routing,priority:2" json:"sensitivity"`
	// ModelAlias is the model alias the gateway resolves. Empty means "do not
	// change the model"; the depth caps below may still apply.
	ModelAlias string `gorm:"column:model_alias;size:128;not null;default:''" json:"model_alias"`
	// MaxTopK/MaxTopN cap the retrieval depth for this level. 0 means no cap.
	MaxTopK int `gorm:"column:max_top_k;not null;default:0" json:"max_top_k"`
	MaxTopN int `gorm:"column:max_top_n;not null;default:0" json:"max_top_n"`
	// MinSimilarityThreshold raises the similarity floor for this level. 0 means
	// no floor was promised.
	MinSimilarityThreshold float64   `gorm:"column:min_similarity_threshold;not null;default:0" json:"min_similarity_threshold"`
	Enabled                bool      `gorm:"column:enabled;not null;default:true" json:"enabled"`
	CreatedBy              string    `gorm:"column:created_by;size:32" json:"created_by"`
	CreatedAt              time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt              time.Time `gorm:"column:updated_at" json:"updated_at"`
}

// TableName is the physical table name.
func (SensitivityRoutingPolicy) TableName() string { return "rgx_sensitivity_routing_policy" }
