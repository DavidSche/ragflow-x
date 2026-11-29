package model

// doc/306 §5.4 splits freshness into three dimensions and forbids collapsing
// them into one state. The reason is in the plan, and it is a real failure the
// v0.4 draft had: a regulation that has not changed in five years was reported
// `stale` while a product document last synced three days ago was reported
// `fresh` — one enum cannot answer "is the pipeline healthy", "has what we
// already saw been published", and "should this content still be used".
//
// These are storage/transport values, not sentences. They are also the closed
// set the API is allowed to return: an unknown dimension returns `unknown` and
// never borrows a healthy word (doc/319 §8, the `evidence_expired` lesson).

const (
	// SyncHealth* answers: is the source pipeline working (doc/306 §5.4 A).
	SyncHealthHealthy = "healthy"
	SyncHealthDelayed = "delayed"
	SyncHealthFailed  = "failed"
	SyncHealthUnknown = "unknown"

	// PublicationFreshness* answers: has what we already observed reached the
	// reader (doc/306 §5.4 B). It is not a publish decision.
	PublicationFreshnessUpToDate = "up_to_date"
	PublicationFreshnessPending  = "pending"
	PublicationFreshnessBlocked  = "blocked"
	PublicationFreshnessFailed   = "failed"
	PublicationFreshnessUnknown  = "unknown"

	// ContentValidity* answers: should this content still be used on its own
	// merits (doc/306 §5.4 C). `content_age` is not part of this answer.
	ContentValidityValid     = "valid"
	ContentValidityReviewDue = "review_due"
	ContentValidityExpired   = "expired"
	ContentValidityUnknown   = "unknown"
)

// SyncHealthStates returns the closed set, healthiest first.
func SyncHealthStates() []string {
	return []string{SyncHealthHealthy, SyncHealthDelayed, SyncHealthFailed, SyncHealthUnknown}
}

// PublicationFreshnessStates returns the closed set, most settled first.
func PublicationFreshnessStates() []string {
	return []string{
		PublicationFreshnessUpToDate,
		PublicationFreshnessPending,
		PublicationFreshnessBlocked,
		PublicationFreshnessFailed,
		PublicationFreshnessUnknown,
	}
}

// ContentValidityStates returns the closed set, most usable first.
func ContentValidityStates() []string {
	return []string{ContentValidityValid, ContentValidityReviewDue, ContentValidityExpired, ContentValidityUnknown}
}
