package model

// Attribution provenance for per-user usage and call records (doc/445 C-19,
// doc/448 DS-21). `user_id` on an attribution record is only trustworthy when
// the source says it is the real acting caller. Records written before the
// actor-attribution fix (search app and agent events/metering used the resource
// owner id) cannot be backfilled to the real caller, so they carry
// `owner_legacy` and are excluded from per-user metrics instead of being
// silently mixed into actor attribution.
const (
	AttributionSourceActor       = "actor"
	AttributionSourceOwnerLegacy = "owner_legacy"
)

// NormalizeAttributionSource fails closed: an unmarked record is treated as
// legacy owner attribution, never silently promoted to actor attribution.
func NormalizeAttributionSource(source string) string {
	if source == AttributionSourceActor {
		return AttributionSourceActor
	}
	return AttributionSourceOwnerLegacy
}
