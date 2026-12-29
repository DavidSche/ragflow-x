package db

import (
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// applyAttributionSourceMigration adds the attribution provenance marker to the
// per-user usage/call ledgers and marks the pre-DS-21 stock (doc/445 C-19 /
// doc/448 DS-21).
//
// Before the actor-attribution fix, search-app and agent events, metering and
// answer projections used the resource owner id as `user_id` / `principal_id`.
// Those rows cannot be backfilled to the real caller, so they are marked
// `owner_legacy` and excluded from per-user metrics instead of being silently
// mixed into actor attribution. Paths that always wrote the acting caller
// (chat / gateway / memory / compilation / retrieval-test, and quota rows keyed
// by an API key) are classified `actor` at the row level; everything unknown
// keeps the column default `owner_legacy` (fail closed). The migration is
// additive and idempotent: it only adds missing columns and only classifies rows
// still carrying the default, never overriding an explicit marker written by a
// running instance after the upgrade.
func applyAttributionSourceMigration(tx *gorm.DB) error {
	additions := []struct {
		model any
		field string
		table string
	}{
		{&model.KnowledgeOpsEvent{}, "AttributionSource", "rgx_knowledge_ops_event"},
		{&model.CostMetric{}, "AttributionSource", "rgx_cost_metric"},
		{&model.QuotaUsage{}, "AttributionSource", "rgx_quota_usage"},
		{&model.MeteringIntent{}, "AttributionSource", "rgx_metering_intent"},
		{&model.AuthorizationProjection{}, "AttributionSource", "rgx_answer_authorization_projection"},
	}
	present := map[string]bool{}
	for _, addition := range additions {
		if !tx.Migrator().HasTable(addition.table) {
			continue
		}
		present[addition.table] = true
		if tx.Migrator().HasColumn(addition.model, addition.field) {
			continue
		}
		if err := tx.Migrator().AddColumn(addition.model, addition.field); err != nil {
			return err
		}
	}

	// Rows that already carry an explicit marker (a live instance wrote them
	// after the schema change, before this migration recorded itself complete)
	// are left untouched: only the default `owner_legacy` or an empty value is
	// reclassified.
	statements := []struct {
		table string
		sql   string
	}{
		// chat and retrieval-test events always recorded the acting caller; the
		// pre-fix search and agent paths recorded the resource owner.
		{"rgx_knowledge_ops_event", `UPDATE rgx_knowledge_ops_event SET attribution_source = 'actor'
			WHERE (attribution_source IS NULL OR attribution_source = '' OR attribution_source = 'owner_legacy')
			AND app_type NOT IN ('search', 'agent')`},
		// search and agent metering used the owner id; chat, the gateway model
		// route, memory dispatch and compilation cost rows used the caller.
		{"rgx_cost_metric", `UPDATE rgx_cost_metric SET attribution_source = 'actor'
			WHERE (attribution_source IS NULL OR attribution_source = '' OR attribution_source = 'owner_legacy')
			AND (scenario IS NULL OR scenario NOT IN ('search', 'agent'))`},
		{"rgx_metering_intent", `UPDATE rgx_metering_intent SET attribution_source = 'actor'
			WHERE (attribution_source IS NULL OR attribution_source = '' OR attribution_source = 'owner_legacy')
			AND (scenario IS NULL OR scenario NOT IN ('search', 'agent'))`},
		// Daily usage aggregates keyed by an API key come from chat / gateway
		// calls (key.UserID). Pre-fix search and agent intents carried no key id.
		{"rgx_quota_usage", `UPDATE rgx_quota_usage SET attribution_source = 'actor'
			WHERE (attribution_source IS NULL OR attribution_source = '' OR attribution_source = 'owner_legacy')
			AND key_id IS NOT NULL AND key_id <> ''`},
	}
	for _, statement := range statements {
		if !present[statement.table] {
			continue
		}
		if err := tx.Exec(statement.sql).Error; err != nil {
			return err
		}
	}
	// rgx_answer_authorization_projection is intentionally left on the default
	// `owner_legacy`: the historical rows cannot be distinguished per path and
	// projections are immutable evidence, so they are marked rather than
	// rewritten.
	return nil
}
