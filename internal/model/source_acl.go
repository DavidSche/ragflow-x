package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// Source ACL projection (doc/306 §11.8, P1a).
//
// The projection is a *fast channel*: an ACL tightening must be able to block
// retrieval without waiting for a content revision to be parsed, evaluated and
// published. That is why it is its own table with its own `policy_version`, and
// why `op=acl_update` never creates a revision.
//
// Three modes, and they are not interchangeable (doc/306 §11.8):
//
//	inherit    the source ACL was read and projected; retrieval decides per
//	           principal. If it cannot be read, the answer is "no" — a fixed
//	           server-side invariant, not a configurable switch.
//	public     the source *said* this object is public and someone recorded the
//	           evidence. No evidence, no public: "we could not read the ACL" must
//	           never be interpreted as "everyone may read it".
//	restricted the source has no usable ACL, or only dataset-level isolation is
//	           wanted. Members of the dataset may read; everyone else may not.
//	           This is an explicit downgrade with its own audit, and calling it
//	           `public` would be a lie.
//
// `none` is deliberately absent: an ACL mode whose meaning is "ignore the ACL"
// cannot be distinguished from "we failed to read the ACL", and that ambiguity is
// exactly how a permission bug looks like a feature.
const (
	ACLModeInherit    = "inherit"
	ACLModePublic     = "public"
	ACLModeRestricted = "restricted"

	ACLStatusActive      = "active"
	ACLStatusOutdated    = "outdated"
	ACLStatusUnavailable = "unavailable"
	ACLStatusFailed      = "failed"
)

// ACLModes is the closed set accepted by the API. The order is also the
// documentation order: strongest claim first.
func ACLModes() []string {
	return []string{ACLModeInherit, ACLModePublic, ACLModeRestricted}
}

// ACLStatuses is the closed set of projection health values. `outdated` is not
// `unavailable`: outdated means we have a projection but it is older than the
// binding's max stale window, unavailable means the source did not answer.
func ACLStatuses() []string {
	return []string{ACLStatusActive, ACLStatusOutdated, ACLStatusUnavailable, ACLStatusFailed}
}

// IsACLMode reports membership in the closed set.
func IsACLMode(mode string) bool {
	for _, candidate := range ACLModes() {
		if candidate == mode {
			return true
		}
	}
	return false
}

// ConnectorACLPolicy is the per-binding ACL contract: which mode the binding
// promises, how long a projection may be believed, and — for `public` — the
// evidence that makes the claim reviewable.
type ConnectorACLPolicy struct {
	ID          string `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID    string `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_connector_acl_policy_connector" json:"tenant_id"`
	ConnectorID string `gorm:"column:connector_id;size:64;not null;uniqueIndex:uk_rgx_connector_acl_policy_connector" json:"connector_id"`
	// Mode defaults to `restricted`. A binding that never had an ACL source keeps
	// behaving exactly as it does today (dataset members only); defaulting to
	// `inherit` would fail closed on every existing dataset and read as an outage.
	Mode string `gorm:"column:mode;size:16;not null;default:restricted" json:"mode"`
	// MaxStaleSeconds is measured from `acl_observed_at` — the last *successful
	// read* — not from the source's own modification time (doc/306 §11.8). A
	// source that never changes its ACL still needs a fresh observation, otherwise
	// a healthy document is judged stale forever.
	MaxStaleSeconds int `gorm:"column:max_stale_seconds;not null;default:86400" json:"max_stale_seconds"`
	// PublicEvidence is required for `mode=public`: an API field name, a policy id
	// or an approval ticket. Empty evidence cannot be read as "public".
	PublicEvidence string `gorm:"column:public_evidence;size:256" json:"public_evidence,omitempty"`
	// PolicyVersion is the ACL generation a cache key must include. Bumping it on
	// every policy change is what makes a cached answer uncacheable after a
	// tightening.
	PolicyVersion int       `gorm:"column:policy_version;not null;default:1" json:"policy_version"`
	UpdatedBy     string    `gorm:"column:updated_by;size:32" json:"updated_by,omitempty"`
	CreatedAt     time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt     time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (ConnectorACLPolicy) TableName() string { return "rgx_connector_acl_policy" }

// EffectiveMode is the mode retrieval must use for a binding. A missing row is
// `restricted`, and an empty stored mode is `restricted` too: an older row must
// not be able to mean "inherit everything".
func (p *ConnectorACLPolicy) EffectiveMode() string {
	if p == nil || p.Mode == "" {
		return ACLModeRestricted
	}
	// An unknown stored value is returned as-is rather than folded into a valid mode:
	// the retrieval gate must be able to see that the row is not trustworthy and deny
	// (see `knowledgeACLScope.allows`). Folding "garbage" into `restricted` would make
	// a corrupted row read as the ordinary, permissive-by-membership case.
	return p.Mode
}

type SourceACLProjection struct {
	ID string `gorm:"column:id;primaryKey;size:32" json:"id"`
	// TenantID and DatasetID are in the unique key together with the engine
	// document id: the same engine document id can only live in one dataset, but
	// the tenant boundary must still be explicit so no read can cross it.
	TenantID          string `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_source_acl_projection_document" json:"tenant_id"`
	DatasetID         string `gorm:"column:dataset_id;size:32;not null;uniqueIndex:uk_rgx_source_acl_projection_document" json:"dataset_id"`
	RAGFlowDocumentID string `gorm:"column:ragflow_document_id;size:64;not null;uniqueIndex:uk_rgx_source_acl_projection_document" json:"ragflow_document_id"`
	LogicalDocumentID string `gorm:"column:logical_document_id;size:32;index" json:"logical_document_id,omitempty"`
	// ACLHash is the normalized snapshot hash of the source ACL. `acl_update`
	// events carry the same hash as `source_fingerprint`, which is how a
	// projection write can be proven to belong to the event that caused it.
	ACLHash string `gorm:"column:acl_hash;size:64" json:"acl_hash,omitempty"`
	Mode    string `gorm:"column:mode;size:16;not null" json:"mode"`
	// Allow/Deny are JSON arrays of principal ids. Deny wins over allow, and both
	// only *narrow* the dataset-level answer: an ACL projection can never grant a
	// principal who is not a member of the dataset.
	AllowPrincipalsJSON string   `gorm:"column:allow_principals_json;type:text" json:"-"`
	DenyPrincipalsJSON  string   `gorm:"column:deny_principals_json;type:text" json:"-"`
	AllowPrincipals     []string `gorm:"-" json:"allow_principals"`
	DenyPrincipals      []string `gorm:"-" json:"deny_principals"`
	// Four timestamps with a required order:
	//   acl_source_updated_at <= acl_observed_at <= acl_projected_at <= acl_effective_at
	// The source time may be absent (source does not provide it); the other three
	// are stamped by us and must never be inferred from each other.
	ACLSourceUpdatedAt *time.Time `gorm:"column:acl_source_updated_at" json:"acl_source_updated_at,omitempty"`
	ACLObservedAt      time.Time  `gorm:"column:acl_observed_at" json:"acl_observed_at"`
	ACLProjectedAt     time.Time  `gorm:"column:acl_projected_at" json:"acl_projected_at"`
	ACLEffectiveAt     time.Time  `gorm:"column:acl_effective_at" json:"acl_effective_at"`
	ACLStatus          string     `gorm:"column:acl_status;size:16;not null;index" json:"acl_status"`
	// PublicEvidence is copied from the binding policy at projection time. A
	// copy, not a join: the evidence that justified *this* projection must not
	// change retroactively when the policy is edited.
	PublicEvidence string `gorm:"column:public_evidence;size:256" json:"public_evidence,omitempty"`
	// PolicyVersion is the generation that was in force when this row was written.
	PolicyVersion int       `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
	UpdatedAt     time.Time `gorm:"column:updated_at" json:"updated_at"`
	// Reason records why a projection was written by hand or why it is failed.
	Reason string `gorm:"column:reason;size:512" json:"reason,omitempty"`
}

func (SourceACLProjection) TableName() string { return "rgx_source_acl_projection" }

// NormalizeACLPrincipals is the one canonical form of a principal snapshot.
//
// It exists because the snapshot is hashed, and a hash of "the same permission
// set in a different order" would be a *different* ACL as far as an
// `acl_update` event is concerned: the source would appear to have changed while
// nothing about who may read the document had. Trimming, dropping empties,
// de-duplicating and sorting is therefore not cosmetic housekeeping — it is what
// makes "the ACL did not change" answerable, and it is why neither the write path
// nor the Worker may hash the raw payload.
func NormalizeACLPrincipals(values []string) []string {
	cleaned := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		cleaned = append(cleaned, value)
	}
	sort.Strings(cleaned)
	return cleaned
}

// ACLPrincipalSnapshotHash is the identity of a normalized principal snapshot.
//
// It travels as the `source_fingerprint` of an `acl_update` event and as
// `acl_hash` on the projection the event caused, which is what lets the Worker
// prove "the projection readers get is the one this event announced" instead of
// "some projection exists". Hashing the *normalized* list (not the payload) keeps
// a redelivery of the same permission set from reading as a new change.
//
// An empty snapshot hashes to the hash of `[]`, not to the empty string: "nobody"
// is a permission decision and must be distinguishable from "never observed".
func ACLPrincipalSnapshotHash(values []string) string {
	encoded, err := json.Marshal(NormalizeACLPrincipals(values))
	if err != nil {
		// json.Marshal of []string cannot fail; a panic would be a lie about
		// reachability, so return the empty digest and let the caller's comparison
		// fail closed against a real projection hash.
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// IsStale reports whether the last successful observation is older than the
// binding's window. Callers must pass `now`, never `time.Now()`, so a test can
// pin the clock and a batch can use one instant for every row.
func (p *SourceACLProjection) IsStale(now time.Time, maxStale time.Duration) bool {
	if maxStale <= 0 {
		return false
	}
	return now.Sub(p.ACLObservedAt) > maxStale
}
