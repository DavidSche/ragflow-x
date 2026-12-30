package service

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// doc/306 P0a, second slice: dataset-level and tenant-level freshness.
//
// This file does not define a second set of rules. Every state it prints comes
// from the same three pure evaluators as the per-document projection
// (document_status.go), fed with the same inputs, and a test asserts that the two
// surfaces agree for the same source. A dataset summary that re-derived
// "publication is fine" from `ledger.state` would be a fourth opinion about
// freshness, and the first time the two disagreed the reader would have no way to
// tell which one was lying.
//
// Two things are deliberately absent from the payload:
//
//   - No single `freshness_state`/`score`. doc/306 §9.2 forbids it: the three
//     dimensions answer three different questions, and a caller that can sort by
//     one number will sort by it.
//   - No invented SLA. Now that a policy table exists (§11.5, migration 212), the
//     policy block reports what was actually saved and every field it leaves blank
//     stays null. A hardcoded `sync_sla_minutes: 60` would turn a product promise
//     nobody made into a red light nobody can fix — so an unconfigured workspace
//     still reads `configured: false`, with `unmeasured` on every due time rather
//     than a made-up deadline.

// freshnessSourceLimit bounds how many sources one projection reads. The limit is
// reported as `scanned`/`total`/`truncated` rather than silently applied: a
// summary that quietly covers 200 of 5 000 sources is a lying summary, while one
// that says "200 of 5 000, truncated" is a usable partial reading.
const freshnessSourceLimit = 200

// freshnessDatasetLimit bounds the tenant overview the same way.
const freshnessDatasetLimit = 200

// FreshnessPolicyView is the effective policy the three dimensions were judged
// against: the dataset override on top of the workspace default, field by field.
// `source` names the scope that answered at least one field, so a reader can tell
// "my dataset is special" from "everyone inherits this"; `unconfigured` means no
// threshold is compared at all, which is a real answer and not an error.
type FreshnessPolicyView struct {
	Configured           bool       `json:"configured"`
	Source               string     `json:"source"`
	SyncSLAMinutes       *int       `json:"sync_sla_minutes"`
	PublishSLAMinutes    *int       `json:"publish_sla_minutes"`
	CheckIntervalMinutes *int       `json:"check_interval_minutes"`
	ContentReviewDays    *int       `json:"content_review_days"`
	UpdatedBy            string     `json:"updated_by,omitempty"`
	UpdatedAt            *time.Time `json:"updated_at,omitempty"`
	Basis                string     `json:"basis"`
}

// SyncHealthCounts counts one dimension over the scanned sources. `Observed` is
// `Total - Unknown`: coverage says how much of the picture is measured, so a page
// of all-`unknown` reads as "nothing measured" (coverage 0) rather than "all
// good" (zero failures).
type SyncHealthCounts struct {
	Healthy     int     `json:"healthy"`
	Delayed     int     `json:"delayed"`
	Failed      int     `json:"failed"`
	Unknown     int     `json:"unknown"`
	Total       int     `json:"total"`
	Observed    int     `json:"observed"`
	CoveragePct float64 `json:"coverage_pct"`
}

type PublicationCounts struct {
	UpToDate    int     `json:"up_to_date"`
	Pending     int     `json:"pending"`
	Blocked     int     `json:"blocked"`
	Failed      int     `json:"failed"`
	Unknown     int     `json:"unknown"`
	Total       int     `json:"total"`
	Observed    int     `json:"observed"`
	CoveragePct float64 `json:"coverage_pct"`
}

type ValidityCounts struct {
	Valid       int     `json:"valid"`
	ReviewDue   int     `json:"review_due"`
	Expired     int     `json:"expired"`
	Unknown     int     `json:"unknown"`
	Total       int     `json:"total"`
	Observed    int     `json:"observed"`
	CoveragePct float64 `json:"coverage_pct"`
}

func coveragePct(observed, total int) float64 {
	if total <= 0 {
		return 0
	}
	return math.Round(float64(observed)/float64(total)*1000) / 10
}

// FreshnessSourceItem is one source row. It reuses DocumentStatusDimension so the
// reason stays attached to the dimension it explains; doc/306 §9.2's draft has a
// single `reason` field, which cannot be honest about three dimensions and is
// therefore split here (recorded as a contract deviation in doc/develop/331).
type FreshnessSourceItem struct {
	SourceKey string `json:"source_key"`
	Name      string `json:"name"`
	// Table is the source table this document came from, empty when the key carries
	// no table identity: a v1 binding published `postgresql:<db>:<pk>.md` and a REST
	// source has no tables at all. Read from the key rather than joined from the
	// binding's spec so a row keeps saying which table it belongs to after the spec
	// changes (doc/410 §8.5).
	Table               string                  `json:"table"`
	LogicalDocumentID   string                  `json:"logical_document_id"`
	BindingID           string                  `json:"binding_id"`
	Provider            string                  `json:"provider"`
	LedgerState         string                  `json:"ledger_state"`
	LedgerFailureReason string                  `json:"ledger_failure_reason"`
	Timeline            DocumentStatusTimeline  `json:"timeline"`
	SyncHealth          DocumentStatusDimension `json:"sync_health"`
	PublicationState    DocumentStatusDimension `json:"publication_freshness"`
	Validity            DocumentStatusDimension `json:"content_validity"`
	ActiveRevision      *int64                  `json:"active_revision"`
	ObservedFingerprint string                  `json:"latest_observed_fingerprint"`
	ActiveFingerprint   string                  `json:"active_fingerprint"`
	SyncSLADueAt        *time.Time              `json:"sync_sla_due_at"`
	PublishSLADueAt     *time.Time              `json:"publish_sla_due_at"`
	LastRunID           string                  `json:"last_run_id"`
	ACLStatus           string                  `json:"acl_status"`
	Actions             []string                `json:"actions"`
}

// Advertised freshness actions. An action exists only if a route serves it — see
// FreshnessActionRoutes.
const (
	// FreshnessActionViewStatus opens the logical document's three-dimension status.
	FreshnessActionViewStatus = "view_status"
)

// FreshnessActionRoutes maps every action this service may advertise to the route that
// serves it. It is the single source of truth for `actions`: the item builder appends only
// these constants, and TestFreshnessAdvertisedActionsResolveToRoutes (internal/router)
// checks each Method+Path against the registered router table. Adding an action without its
// route therefore turns the build red, instead of turning a click into a 404 — the N-04
// defect in doc/339 (an advertised `rescan_dataset` that no route served).
func FreshnessActionRoutes() map[string]string {
	return map[string]string{
		FreshnessActionViewStatus: "GET /api/v1/logical-documents/:id/status",
	}
}

// FreshnessSLACounts counts one dimension's promise readings. `Measured` is the
// denominator of any "N overdue" sentence: a workspace with no policy has zero
// measured rows, and printing "0 of 0 overdue" as a green light is exactly the
// reading this struct exists to prevent.
type FreshnessSLACounts struct {
	Measured   int `json:"measured"`
	Within     int `json:"within"`
	Overdue    int `json:"overdue"`
	Unmeasured int `json:"unmeasured"`
}

// FreshnessSLASummary keeps the three readings apart, like everything else here.
type FreshnessSLASummary struct {
	SyncHealth  FreshnessSLACounts `json:"sync_health"`
	Publication FreshnessSLACounts `json:"publication"`
	Validity    FreshnessSLACounts `json:"validity"`
}

// DatasetFreshnessSummary is the three counters side by side, never merged, plus
// the per-dimension promise readings for the same rows.
type DatasetFreshnessSummary struct {
	TotalSources int                 `json:"total_sources"`
	Scanned      int                 `json:"scanned"`
	Truncated    bool                `json:"truncated"`
	SyncHealth   SyncHealthCounts    `json:"sync_health"`
	Publication  PublicationCounts   `json:"publication"`
	Validity     ValidityCounts      `json:"validity"`
	SLA          FreshnessSLASummary `json:"sla"`
}

// WorstFreshness is the worst state present per dimension, kept per dimension for
// the same reason as above: "worst" across three axes is not a state.
type WorstFreshness struct {
	SyncHealth  string `json:"sync_health"`
	Publication string `json:"publication"`
	Validity    string `json:"validity"`
}

// NeedsAttention is the "silent expiry" list doc/306 §1.4 asks for: sources whose
// state is already failed or blocked, worst first. It is defined by state alone —
// "pending for too long" needs a policy, and inventing one here would flag healthy
// work as stale.
type DatasetFreshness struct {
	DatasetID      string                  `json:"dataset_id"`
	Name           string                  `json:"name"`
	Policy         FreshnessPolicyView     `json:"policy"`
	Summary        DatasetFreshnessSummary `json:"summary"`
	Worst          WorstFreshness          `json:"worst_sources"`
	LastCheckedAt  *time.Time              `json:"last_checked_at"`
	NeedsAttention []FreshnessSourceItem   `json:"needs_attention"`
	Unavailable    []string                `json:"unavailable_stages"`
}

// freshnessIndex is the shared read used by all three P0a endpoints.
type freshnessIndex struct {
	datasetID     string
	name          string
	sources       []FreshnessSourceItem
	total         int
	truncated     bool
	lastCheckedAt *time.Time
	lastRunID     string
	lastRunAt     *time.Time
	syncState     string
	syncReason    string
}

// FreshnessSourceFilter narrows a listing by the dimension the caller named. Each
// filter matches exactly one dimension; a filter never stands in for the others.
type FreshnessSourceFilter struct {
	SyncHealth  string
	Publication string
	Validity    string
	Page        int
	PageSize    int
}

// GetDatasetFreshness is `GET /api/v1/datasets/:id/freshness`.
func (s *Service) GetDatasetFreshness(ctx context.Context, tenantID, datasetID string, actorIDs ...string) (*DatasetFreshness, error) {
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), datasetID); err != nil {
		return nil, err
	}
	policy, err := s.freshnessPolicyForDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	index, err := s.buildFreshnessIndex(ctx, tenantID, datasetID, freshnessSourceLimit, policy)
	if err != nil {
		return nil, err
	}
	out := &DatasetFreshness{
		DatasetID:      index.datasetID,
		Name:           index.name,
		Policy:         policy,
		Worst:          WorstFreshness{},
		LastCheckedAt:  index.lastCheckedAt,
		NeedsAttention: []FreshnessSourceItem{},
		Unavailable: []string{
			"source_updated_at: the source timestamp is not captured until P0b's source adapter lands",
			"indexed_at: the ledger records verification, not the engine's parse completion",
			"binding_to_document_identity: no source_key↔logical_document mapping yet (P1a), so Sync Health is judged per dataset",
			"publish_attempts: joined per logical document, so a source with no logical document shows the ledger verdict only",
		},
	}
	out.Summary.TotalSources = index.total
	out.Summary.Scanned = len(index.sources)
	out.Summary.Truncated = index.truncated
	for i := range index.sources {
		item := index.sources[i]
		countSource(&out.Summary, item)
		out.Worst.SyncHealth = worseState("sync_health", out.Worst.SyncHealth, item.SyncHealth.State)
		out.Worst.Publication = worseState("publication", out.Worst.Publication, item.PublicationState.State)
		out.Worst.Validity = worseState("validity", out.Worst.Validity, item.Validity.State)
	}
	if out.Worst.SyncHealth == "" {
		// With no sources at all the dataset still has a sync verdict: its
		// connectors either run or they do not.
		out.Worst.SyncHealth = index.syncState
	}
	finalizeSyncCounts(&out.Summary.SyncHealth)
	finalizePublicationCounts(&out.Summary.Publication)
	finalizeValidityCounts(&out.Summary.Validity)
	for i := range index.sources {
		if freshnessRank(index.sources[i]) > rankBlocked {
			continue
		}
		out.NeedsAttention = append(out.NeedsAttention, index.sources[i])
		if len(out.NeedsAttention) >= 20 {
			break
		}
	}
	return out, nil
}

// ListDatasetFreshnessSources is `GET /api/v1/datasets/:id/freshness/sources`.
func (s *Service) ListDatasetFreshnessSources(ctx context.Context, tenantID, datasetID string, filter FreshnessSourceFilter, actorIDs ...string) ([]FreshnessSourceItem, int64, error) {
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), datasetID); err != nil {
		return nil, 0, err
	}
	policy, err := s.freshnessPolicyForDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, 0, err
	}
	index, err := s.buildFreshnessIndex(ctx, tenantID, datasetID, freshnessSourceLimit, policy)
	if err != nil {
		return nil, 0, err
	}
	matched := make([]FreshnessSourceItem, 0, len(index.sources))
	for _, item := range index.sources {
		if filter.SyncHealth != "" && item.SyncHealth.State != filter.SyncHealth {
			continue
		}
		if filter.Publication != "" && item.PublicationState.State != filter.Publication {
			continue
		}
		if filter.Validity != "" && item.Validity.State != filter.Validity {
			continue
		}
		matched = append(matched, item)
	}
	page, pageSize := filter.Page, filter.PageSize
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	total := int64(len(matched))
	start := (page - 1) * pageSize
	if start >= len(matched) {
		return []FreshnessSourceItem{}, total, nil
	}
	end := start + pageSize
	if end > len(matched) {
		end = len(matched)
	}
	return matched[start:end], total, nil
}

// DatasetFreshnessRow is one dataset line of the overview.
type DatasetFreshnessRow struct {
	DatasetID              string                  `json:"dataset_id"`
	Name                   string                  `json:"name"`
	TotalSources           int                     `json:"total_sources"`
	Scanned                int                     `json:"scanned"`
	Truncated              bool                    `json:"truncated"`
	SyncHealthCoveragePct  float64                 `json:"sync_health_coverage_pct"`
	PublicationCoveragePct float64                 `json:"publication_coverage_pct"`
	ValidityCoveragePct    float64                 `json:"validity_coverage_pct"`
	Failed                 int                     `json:"failed"`
	Pending                int                     `json:"pending"`
	ReviewDue              int                     `json:"review_due"`
	Expired                int                     `json:"expired"`
	OldestContentDays      *int                    `json:"oldest_content_days"`
	Policy                 FreshnessPolicyView     `json:"policy"`
	Summary                DatasetFreshnessSummary `json:"summary"`
}

type FreshnessTotals struct {
	Datasets          int                 `json:"datasets"`
	TotalSources      int                 `json:"total_sources"`
	Scanned           int                 `json:"scanned"`
	Truncated         bool                `json:"truncated"`
	SyncHealth        SyncHealthCounts    `json:"sync_health"`
	Publication       PublicationCounts   `json:"publication"`
	Validity          ValidityCounts      `json:"validity"`
	SLA               FreshnessSLASummary `json:"sla"`
	OldestContentDays *int                `json:"oldest_content_days"`
}

// KnowledgeFreshnessOverview is `GET /api/v1/knowledge-freshness/overview`.
type KnowledgeFreshnessOverview struct {
	Datasets    []DatasetFreshnessRow `json:"datasets"`
	Totals      FreshnessTotals       `json:"totals"`
	Unavailable []string              `json:"unavailable_stages"`
}

// GetKnowledgeFreshnessOverview aggregates per dataset. It reads the local dataset
// links on purpose: asking the engine for the dataset list would make the
// freshness page fail exactly when the engine is the thing that is stale.
func (s *Service) GetKnowledgeFreshnessOverview(ctx context.Context, tenantID string, actorIDs ...string) (*KnowledgeFreshnessOverview, error) {
	actorID := knowledgeOpsActorID(actorIDs)
	datasetFilter := repository.DatasetFilter{}
	if actorID != "" && !s.KnowledgeOpsScopeAll(ctx, actorID) {
		var err error
		datasetFilter, err = s.restrictCurrentDatasetFilterForActor(ctx, tenantID, actorID, datasetFilter)
		if err != nil {
			return nil, err
		}
	}
	links, err := s.Store.ListByTenant(ctx, tenantID, datasetFilter)
	if err != nil {
		return nil, err
	}
	out := &KnowledgeFreshnessOverview{
		Datasets: []DatasetFreshnessRow{},
		Unavailable: []string{
			"binding_to_document_identity: Sync Health is judged per dataset until P1a's source identity map lands",
		},
	}
	policyResolver, err := s.freshnessPolicyResolverFor(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	truncated := false
	if len(links) > freshnessDatasetLimit {
		links = links[:freshnessDatasetLimit]
		truncated = true
	}
	out.Totals.Truncated = truncated
	for _, link := range links {
		policy := policyResolver.viewFor(link.ID)
		index, err := s.buildFreshnessIndex(ctx, tenantID, link.ID, freshnessSourceLimit, policy)
		if err != nil {
			return nil, err
		}
		row := DatasetFreshnessRow{
			DatasetID:    index.datasetID,
			Name:         index.name,
			TotalSources: index.total,
			Scanned:      len(index.sources),
			Truncated:    index.truncated,
			Policy:       policy,
		}
		for i := range index.sources {
			countSource(&row.Summary, index.sources[i])
			if days := index.sources[i].Timeline.ContentAgeDays; days != nil {
				if row.OldestContentDays == nil || *days > *row.OldestContentDays {
					row.OldestContentDays = days
				}
			}
		}
		finalizeSyncCounts(&row.Summary.SyncHealth)
		finalizePublicationCounts(&row.Summary.Publication)
		finalizeValidityCounts(&row.Summary.Validity)
		row.SyncHealthCoveragePct = row.Summary.SyncHealth.CoveragePct
		row.PublicationCoveragePct = row.Summary.Publication.CoveragePct
		row.ValidityCoveragePct = row.Summary.Validity.CoveragePct
		row.Failed = row.Summary.Publication.Failed + row.Summary.SyncHealth.Failed
		row.Pending = row.Summary.Publication.Pending
		row.ReviewDue = row.Summary.Validity.ReviewDue
		row.Expired = row.Summary.Validity.Expired
		out.Datasets = append(out.Datasets, row)

		out.Totals.Datasets++
		out.Totals.TotalSources += row.TotalSources
		out.Totals.Scanned += row.Scanned
		if row.OldestContentDays != nil {
			if out.Totals.OldestContentDays == nil || *row.OldestContentDays > *out.Totals.OldestContentDays {
				out.Totals.OldestContentDays = row.OldestContentDays
			}
		}
		out.Totals.SyncHealth.Healthy += row.Summary.SyncHealth.Healthy
		out.Totals.SyncHealth.Delayed += row.Summary.SyncHealth.Delayed
		out.Totals.SyncHealth.Failed += row.Summary.SyncHealth.Failed
		out.Totals.SyncHealth.Unknown += row.Summary.SyncHealth.Unknown
		out.Totals.Publication.UpToDate += row.Summary.Publication.UpToDate
		out.Totals.Publication.Pending += row.Summary.Publication.Pending
		out.Totals.Publication.Blocked += row.Summary.Publication.Blocked
		out.Totals.Publication.Failed += row.Summary.Publication.Failed
		out.Totals.Publication.Unknown += row.Summary.Publication.Unknown
		out.Totals.Validity.Valid += row.Summary.Validity.Valid
		out.Totals.Validity.ReviewDue += row.Summary.Validity.ReviewDue
		out.Totals.Validity.Expired += row.Summary.Validity.Expired
		out.Totals.Validity.Unknown += row.Summary.Validity.Unknown
		out.Totals.SyncHealth.Total += row.Summary.SyncHealth.Total
		out.Totals.Publication.Total += row.Summary.Publication.Total
		out.Totals.Validity.Total += row.Summary.Validity.Total
		out.Totals.SLA.SyncHealth.Measured += row.Summary.SLA.SyncHealth.Measured
		out.Totals.SLA.SyncHealth.Within += row.Summary.SLA.SyncHealth.Within
		out.Totals.SLA.SyncHealth.Overdue += row.Summary.SLA.SyncHealth.Overdue
		out.Totals.SLA.SyncHealth.Unmeasured += row.Summary.SLA.SyncHealth.Unmeasured
		out.Totals.SLA.Publication.Measured += row.Summary.SLA.Publication.Measured
		out.Totals.SLA.Publication.Within += row.Summary.SLA.Publication.Within
		out.Totals.SLA.Publication.Overdue += row.Summary.SLA.Publication.Overdue
		out.Totals.SLA.Publication.Unmeasured += row.Summary.SLA.Publication.Unmeasured
		out.Totals.SLA.Validity.Measured += row.Summary.SLA.Validity.Measured
		out.Totals.SLA.Validity.Within += row.Summary.SLA.Validity.Within
		out.Totals.SLA.Validity.Overdue += row.Summary.SLA.Validity.Overdue
		out.Totals.SLA.Validity.Unmeasured += row.Summary.SLA.Validity.Unmeasured
	}
	finalizeSyncCounts(&out.Totals.SyncHealth)
	finalizePublicationCounts(&out.Totals.Publication)
	finalizeValidityCounts(&out.Totals.Validity)
	return out, nil
}

// buildFreshnessIndex reads one dataset's sources. `limit` is a parameter rather
// than the constant so the truncation rule itself can be tested with two rows.
func (s *Service) buildFreshnessIndex(ctx context.Context, tenantID, datasetID string, limit int, policy FreshnessPolicyView) (*freshnessIndex, error) {
	link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if link == nil {
		// A dataset the caller cannot read is a 404, same as everywhere else: a 403
		// here would confirm the dataset exists in another tenant.
		return nil, httperr.NotFound("dataset not found")
	}
	now := time.Now().UTC()
	index := &freshnessIndex{datasetID: link.ID, name: link.Name}

	// Scan side first: the sync verdict is a dataset-level fact in P0a because no
	// source_key↔logical_document mapping exists yet.
	bindings, err := s.Store.ListConnectorsForDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	syncInput := syncHealthInput{Now: now}
	for i := range bindings {
		binding := bindings[i]
		in := syncHealthBindingInput{
			Enabled:       binding.Enabled,
			Status:        binding.Status,
			LastRunAt:     binding.LastRunAt,
			LastRunStatus: binding.LastRunStatus,
		}
		if binding.Enabled && binding.LastRunAt != nil {
			if due, err := s.Store.ConnectorScheduleRunAfter(ctx, &binding, *binding.LastRunAt); err == nil {
				in.NextDueAt = nextDueOrNil(due)
			}
		}
		syncInput.Bindings = append(syncInput.Bindings, in)
		runs, _, err := s.Store.ListConnectorRunsForScope(ctx, false, []string{tenantID}, binding.ID, 1, 1)
		if err != nil {
			return nil, err
		}
		if len(runs) > 0 {
			created := runs[0].CreatedAt
			if index.lastRunAt == nil || created.After(*index.lastRunAt) {
				index.lastRunID = runs[0].ID
				index.lastRunAt = &created
			}
		}
	}
	index.syncState, index.syncReason = evaluateSyncHealth(syncInput)

	rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	// One source, one row: the ledger keeps a row per revision, and the newest
	// revision is the current observation.
	latestByKey := map[string]model.IncrementalLedger{}
	keys := make([]string, 0, len(latestByKey))
	for _, row := range rows {
		prev, seen := latestByKey[row.SourceKey]
		if !seen {
			keys = append(keys, row.SourceKey)
		}
		if !seen || row.Revision > prev.Revision {
			latestByKey[row.SourceKey] = row
		}
	}
	sort.Strings(keys)
	index.total = len(keys)
	if limit > 0 && len(keys) > limit {
		keys = keys[:limit]
		index.truncated = true
	}

	// Resolve every page's logical document, then fetch attempts in one query.
	versions := make(map[string]*model.DocumentVersion, len(keys))
	logicalIDs := make([]string, 0, len(keys))
	for _, key := range keys {
		ledger := latestByKey[key]
		version, err := s.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, ledger.RAGFlowDocumentID)
		if err != nil {
			return nil, err
		}
		if version != nil {
			versions[key] = version
			logicalIDs = append(logicalIDs, version.LogicalDocumentID)
		}
	}
	attempts, err := s.Store.ListLatestVersionPublishAttempts(ctx, tenantID, logicalIDs)
	if err != nil {
		return nil, err
	}

	for _, key := range keys {
		ledger := latestByKey[key]
		index.sources = append(index.sources, s.freshnessSourceItem(ledger, versions[key], attempts, index, policy, now))
	}
	sort.SliceStable(index.sources, func(i, j int) bool {
		ri, rj := freshnessRank(index.sources[i]), freshnessRank(index.sources[j])
		if ri != rj {
			return ri < rj
		}
		return index.sources[i].SourceKey < index.sources[j].SourceKey
	})
	// Last checked = the newest evidence anyone has: a source observation or a
	// connector run. Both are "we looked", and neither is a publish time.
	for i := range index.sources {
		if at := index.sources[i].Timeline.ObservedAt; at != nil {
			if index.lastCheckedAt == nil || at.After(*index.lastCheckedAt) {
				index.lastCheckedAt = at
			}
		}
	}
	if index.lastRunAt != nil && (index.lastCheckedAt == nil || index.lastRunAt.After(*index.lastCheckedAt)) {
		index.lastCheckedAt = index.lastRunAt
	}
	return index, nil
}

func (s *Service) freshnessSourceItem(
	ledger model.IncrementalLedger,
	version *model.DocumentVersion,
	attempts map[string]model.VersionPublishAttempt,
	index *freshnessIndex,
	policy FreshnessPolicyView,
	now time.Time,
) FreshnessSourceItem {
	item := FreshnessSourceItem{
		SourceKey:           ledger.SourceKey,
		Name:                ledger.Name,
		Table:               connectorKeyTable(ledger.SourceKey),
		LedgerState:         ledger.State,
		LedgerFailureReason: trimReason(ledger.FailureReason),
		ObservedFingerprint: ledger.ContentSHA256,
		Actions:             []string{},
		SyncHealth:          DocumentStatusDimension{State: index.syncState, Reason: index.syncReason},
	}
	if ledger.LastSeenAt != nil {
		item.Timeline.ObservedAt = ledger.LastSeenAt
	} else {
		observed := ledger.CreatedAt
		item.Timeline.ObservedAt = &observed
	}
	staged := ledger.CreatedAt
	item.Timeline.StagedAt = &staged
	item.Timeline.VerifiedAt = ledger.VerifiedAt

	activeExists := version != nil && version.Status == model.DocumentVersionActive
	if version != nil {
		item.LogicalDocumentID = version.LogicalDocumentID
		item.ActiveFingerprint = version.ContentHash
		if activeExists {
			item.ActiveRevision = &version.Version
			item.Timeline.PublishedAt = publishedAtOf(version)
		}
	}

	// Publication is decided by the same rule as the document projection, with the
	// same inputs: ledger + active revision + newest attempt.
	shim := &DocumentStatus{}
	shim.Publication.ObservedFingerprint = ledger.ContentSHA256
	shim.Publication.ActiveFingerprint = item.ActiveFingerprint
	if attempt, ok := attempts[item.LogicalDocumentID]; ok {
		shim.Publication.LastAttemptState = attempt.State
	}
	item.PublicationState.State, item.PublicationState.Reason = evaluatePublicationFreshness(
		publicationInputOf(shim, &ledger, activeExists, now),
	)
	// The review clock is the one validity input a policy can supply: "review this
	// copy every N days" starts when the revision reached a reader. Without a window
	// the evaluator still answers `unknown` rather than inventing one, and the SLA
	// reading below says `unmeasured` for the same reason.
	reviewDueAt := dueAtFromDays(item.Timeline.PublishedAt, policy.ContentReviewDays)
	item.Validity.State, item.Validity.Reason = evaluateContentValidity(validityInput{
		ReviewDueAt: reviewDueAt,
		Now:         now,
	})
	applyFreshnessSLA(&item, policy, now)

	item.Timeline.ContentAgeDays = daysSince(item.Timeline.VerifiedAt, item.Timeline.ObservedAt, now)
	fillLags(&item.Timeline)

	// Only entry points that exist may be advertised: an action that resolves to no
	// route is the same defect as a documented endpoint that does not exist. Every
	// value appended here must be a key of FreshnessActionRoutes.
	//
	// `rescan_dataset` used to be advertised for a failed ledger and was exactly that
	// defect (doc/339 §4 N-04): no route rescans a dataset, and the nearest one
	// (POST /datasets/:id/incremental/scan) takes a source-event batch, which is the P0b
	// adapter's write path. A failed source therefore offers no action at all; what it
	// offers is the reason, already carried in ledger_failure_reason and in the
	// sync_health reason of this row. A retry arrives with P0b, together with its route.
	if item.LogicalDocumentID != "" {
		item.Actions = append(item.Actions, FreshnessActionViewStatus)
	}
	return item
}

func countSource(summary *DatasetFreshnessSummary, item FreshnessSourceItem) {
	switch item.SyncHealth.State {
	case model.SyncHealthHealthy:
		summary.SyncHealth.Healthy++
	case model.SyncHealthDelayed:
		summary.SyncHealth.Delayed++
	case model.SyncHealthFailed:
		summary.SyncHealth.Failed++
	default:
		summary.SyncHealth.Unknown++
	}
	switch item.PublicationState.State {
	case model.PublicationFreshnessUpToDate:
		summary.Publication.UpToDate++
	case model.PublicationFreshnessPending:
		summary.Publication.Pending++
	case model.PublicationFreshnessBlocked:
		summary.Publication.Blocked++
	case model.PublicationFreshnessFailed:
		summary.Publication.Failed++
	default:
		summary.Publication.Unknown++
	}
	switch item.Validity.State {
	case model.ContentValidityValid:
		summary.Validity.Valid++
	case model.ContentValidityReviewDue:
		summary.Validity.ReviewDue++
	case model.ContentValidityExpired:
		summary.Validity.Expired++
	default:
		summary.Validity.Unknown++
	}
	countSLA(&summary.SLA, item)
}

func finalizeSyncCounts(c *SyncHealthCounts) {
	if c.Total == 0 {
		c.Total = c.Healthy + c.Delayed + c.Failed + c.Unknown
	}
	c.Observed = c.Total - c.Unknown
	c.CoveragePct = coveragePct(c.Observed, c.Total)
}

func finalizePublicationCounts(c *PublicationCounts) {
	if c.Total == 0 {
		c.Total = c.UpToDate + c.Pending + c.Blocked + c.Failed + c.Unknown
	}
	c.Observed = c.Total - c.Unknown
	c.CoveragePct = coveragePct(c.Observed, c.Total)
}

func finalizeValidityCounts(c *ValidityCounts) {
	if c.Total == 0 {
		c.Total = c.Valid + c.ReviewDue + c.Expired + c.Unknown
	}
	c.Observed = c.Total - c.Unknown
	c.CoveragePct = coveragePct(c.Observed, c.Total)
}

// Ranks order the twelve states by how much they deserve attention. The scale is
// shared across dimensions so a listing can sort sources, but the ranks are never
// added up: `freshnessRank` takes the worst single dimension, which is a
// selection, not a score.
const (
	rankFailed = iota
	rankBlocked
	rankPending
	rankUnknown
	rankHealthy
)

// freshnessStateRank is keyed by dimension as well as by state: the same word
// means different things in different dimensions ("failed" is a dead connector in
// Sync Health and a failed publish in Publication), and one flat string table
// would silently conflate them.
var freshnessStateRank = map[string]map[string]int{
	"sync_health": {
		model.SyncHealthFailed:  rankFailed,
		model.SyncHealthDelayed: rankPending,
		model.SyncHealthUnknown: rankUnknown,
		model.SyncHealthHealthy: rankHealthy,
	},
	"publication": {
		model.PublicationFreshnessFailed:   rankFailed,
		model.PublicationFreshnessBlocked:  rankBlocked,
		model.PublicationFreshnessPending:  rankPending,
		model.PublicationFreshnessUnknown:  rankUnknown,
		model.PublicationFreshnessUpToDate: rankHealthy,
	},
	"validity": {
		model.ContentValidityExpired:   rankFailed,
		model.ContentValidityReviewDue: rankPending,
		model.ContentValidityUnknown:   rankUnknown,
		model.ContentValidityValid:     rankHealthy,
	},
}

func freshnessRank(item FreshnessSourceItem) int {
	rank := rankHealthy
	for dimension, state := range map[string]string{
		"sync_health": item.SyncHealth.State,
		"publication": item.PublicationState.State,
		"validity":    item.Validity.State,
	} {
		if value, ok := freshnessStateRank[dimension][state]; ok && value < rank {
			rank = value
		}
	}
	return rank
}

// worseState keeps the more attention-worthy of two states. An unknown state is
// worse than a healthy one because it is an unanswered question, but it is not
// worse than a known failure.
func worseState(dimension, current, next string) string {
	if current == "" {
		return next
	}
	if next == "" {
		return current
	}
	if freshnessStateRank[dimension][next] < freshnessStateRank[dimension][current] {
		return next
	}
	return current
}

// connectorKeyTable reads the table out of a connector source key (doc/410 §8.5).
//
// The key is the only per-document record of where a document came from, and it is
// self-describing: `<provider>:<database>:<scope>:<table>__<pk>.md`, where `scope` is
// `<schema>.<table>` on PostgreSQL and `<table>` on MySQL. The leaf is checked against
// the table name instead of trusting the segment count, because the two things this
// must not do are invent a table for a key that has none and read a REST key's path
// segments as a table. Empty is the honest answer in both cases.
func connectorKeyTable(sourceKey string) string {
	const namespace = "connector:"
	if !strings.HasPrefix(sourceKey, namespace) {
		return ""
	}
	rest := sourceKey[len(namespace):]
	if i := strings.Index(rest, ":"); i >= 0 {
		rest = rest[i+1:]
	} else {
		return ""
	}
	segments := strings.Split(rest, ":")
	if len(segments) < 4 {
		// `<provider>:<database>:<pk>.md` is the v1 identity: no table, no prefix.
		return ""
	}
	table := segments[2]
	if i := strings.LastIndex(table, "."); i >= 0 {
		table = table[i+1:]
	}
	if table == "" || !strings.HasPrefix(segments[len(segments)-1], table+"__") {
		return ""
	}
	return table
}
