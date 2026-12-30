package service

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// doc/306 P0a: "让现状可见". This file is the read-only projection behind
// `GET /api/v1/logical-documents/:id/status`. It deliberately writes nothing and
// invalidates nothing — a projection that could publish would be a second
// publish path (doc/306 §5.3, "必须复用，不另造一套 publish/rollback").
//
// The projection has one rule the tests enforce: **a dimension we cannot compute
// is `unknown` with a reason, never a healthy default.** The plan's own finding
// (§1.4) is that silent expiry already happened on 151 with green runs: three
// pilot rows sat `failed` with zero chunks while every surface said "synced".
// Returning `valid`/`up_to_date` because a column is empty would reproduce that
// defect in the very surface built to expose it.

// DocumentStatusTimeline carries the six timestamps of doc/306 §2.6 in
// fetch→publish order. Every field is nullable, and null means "this stage has no
// recorded time", not "zero seconds". A derived lag is null whenever either end
// is null — an unmeasured lag is not a fast one.
type DocumentStatusTimeline struct {
	SourceUpdatedAt *time.Time `json:"source_updated_at"`
	ObservedAt      *time.Time `json:"observed_at"`
	StagedAt        *time.Time `json:"staged_at"`
	IndexedAt       *time.Time `json:"indexed_at"`
	VerifiedAt      *time.Time `json:"verified_at"`
	PublishedAt     *time.Time `json:"published_at"`

	DetectLagSeconds   *int64 `json:"detect_lag_seconds"`
	StageLagSeconds    *int64 `json:"stage_lag_seconds"`
	IndexLagSeconds    *int64 `json:"index_lag_seconds"`
	VerifyLagSeconds   *int64 `json:"verify_lag_seconds"`
	PublishLagSeconds  *int64 `json:"publish_lag_seconds"`
	EndToEndLagSeconds *int64 `json:"end_to_end_lag_seconds"`
	ContentAgeDays     *int   `json:"content_age_days"`
}

// DocumentStatusDimension is one freshness dimension: the state, the sentence
// that explains it, and (where a policy exists) when it became overdue. Three
// dimensions are always present; none of them is optional.
type DocumentStatusDimension struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	// DueAt is set only for dimensions that have a policy bound to them, so the
	// caller can say "overdue since" without recomputing the policy.
	DueAt *time.Time `json:"due_at,omitempty"`
	// SLA is the promise reading beside the state, never folded into it: "state is
	// `failed`" and "the deadline has not passed yet" are both true at once. Nil
	// means this surface does not judge the dimension against a policy at all
	// (the per-document projection has no dataset policy in hand), which is not the
	// same answer as `within`.
	SLA *FreshnessSLAVerdict `json:"sla,omitempty"`
}

// FreshnessSLAVerdict is one dimension's reading of the configured threshold:
// `within`, `overdue` (with how far past the deadline), or `unmeasured` (no
// threshold, no anchor, or an `unknown` state). It is a bypass judgment on one
// dimension — doc/306 §11.5 — and never a fourth freshness dimension.
type FreshnessSLAVerdict struct {
	State          string `json:"state"`
	OverdueMinutes *int   `json:"overdue_minutes,omitempty"`
}

// DocumentStatusRuns keeps the scan side separate from the publication side
// (doc/306 §0.7 item 5: run success is not "event landed"). The two are siblings
// on purpose — a run that says "uploaded 12" and a publication that says
// "pending" must not be averaged into one verdict.
type DocumentStatusRuns struct {
	Bindings        []DocumentStatusBinding `json:"bindings"`
	LastRunID       string                  `json:"last_run_id"`
	LastRunStatus   string                  `json:"last_run_status"`
	LastRunAt       *time.Time              `json:"last_run_at"`
	LastRunFinished *time.Time              `json:"last_run_finished_at"`
}

// DocumentStatusBinding is one connector feeding the dataset this document lives
// in. It is per binding because the same dataset can be fed by more than one
// source, and "healthy" has to mean all of them.
type DocumentStatusBinding struct {
	ConnectorID   string     `json:"connector_id"`
	Provider      string     `json:"provider"`
	Enabled       bool       `json:"enabled"`
	Status        string     `json:"status"`
	LastRunAt     *time.Time `json:"last_run_at"`
	LastRunStatus string     `json:"last_run_status"`
	NextDueAt     *time.Time `json:"next_due_at"`
}

// DocumentStatusPublication is the publication side: which revision is active,
// what is stuck, and the fingerprints the freshness verdict was computed from.
type DocumentStatusPublication struct {
	ProductStatus          string `json:"product_status"`
	ActiveRevision         *int64 `json:"active_revision"`
	ActiveRAGFlowDocument  string `json:"active_ragflow_document_id"`
	ActiveFingerprint      string `json:"active_fingerprint"`
	ObservedFingerprint    string `json:"latest_observed_fingerprint"`
	NewestRevision         *int64 `json:"newest_revision"`
	NewestRevisionStatus   string `json:"newest_revision_status"`
	OpenAttemptID          string `json:"open_publish_attempt_id"`
	OpenAttemptState       string `json:"open_publish_attempt_state"`
	OpenAttemptEnginePhase string `json:"open_publish_attempt_engine_phase"`
	LastAttemptState       string `json:"last_publish_attempt_state"`
	LastAttemptError       string `json:"last_publish_attempt_error"`
	// BlockedReason carries the gate's closed-set reason when the open attempt is a
	// recorded refusal. It is the field the operator's decision screen reads to know
	// whether an approval is the cure or just a detour (P1b, doc/360 §3).
	BlockedReason string `json:"blocked_reason,omitempty"`
	BlockedDetail string `json:"blocked_detail,omitempty"`
	// RequestedBy names who asked for the blocked publish, so the queue is not
	// anonymous: an intent nobody can attribute is an intent nobody can approve.
	RequestedBy string `json:"publish_intent_requested_by,omitempty"`
}

// DocumentStatus is the P0a read-only projection. It has no aggregate field and
// no score field: `TestDocumentStatusHasNoCollapsedFreshnessField` exists so that
// adding one is a test change, not a quiet API change.
type DocumentStatus struct {
	LogicalDocumentID string                    `json:"logical_document_id"`
	DatasetID         string                    `json:"dataset_id"`
	Name              string                    `json:"name"`
	Timeline          DocumentStatusTimeline    `json:"timeline"`
	SyncHealth        DocumentStatusDimension   `json:"sync_health"`
	PublicationState  DocumentStatusDimension   `json:"publication_freshness"`
	Validity          DocumentStatusDimension   `json:"content_validity"`
	Runs              DocumentStatusRuns        `json:"runs"`
	Publication       DocumentStatusPublication `json:"publication"`
	// LedgerState/LedgerFailureReason surface the existing incremental ledger row
	// verbatim. doc/306 §1.4: the failure reason is already stored and is shown
	// to operators instead of staying in logs.
	LedgerState         string `json:"ledger_state"`
	LedgerFailureReason string `json:"ledger_failure_reason"`
	// Unavailable names the stages this tenancy cannot answer yet, so the reader
	// does not have to infer "null means empty" from a field list.
	Unavailable []string `json:"unavailable_stages"`
}

// --- pure evaluators -------------------------------------------------------
//
// The evaluators take data, never a store. That keeps the negative cases
// ordinary table-driven tests (doc/319 §8.9 stage 1: a rule proven by a test that
// can be made red) instead of a temporary edit to the repository that nobody
// runs twice.

type syncHealthBindingInput struct {
	Enabled       bool
	Status        string
	LastRunAt     *time.Time
	LastRunStatus string
	NextDueAt     *time.Time
}

type syncHealthInput struct {
	Bindings []syncHealthBindingInput
	Now      time.Time
}

// nextDueOrNil turns the scheduler's answer into "there is a next check".
//
// The resolver answers the zero time for a connector that is not scheduled
// (`schedule_kind = manual`), which is the honest answer to "when is it due" and a
// dishonest value for "when is it due *next*": taking the zero value as a pointer made
// every manually-synced connector permanently `delayed`, because `now.After(0001-01-01)`
// is always true. The drill found this the loud way — five freshly scanned sources, all
// reporting "past its next scheduled check". A manual connector is never overdue; it is
// only ever "as fresh as its last run", which is what this nil says.
func nextDueOrNil(due time.Time) *time.Time {
	if due.IsZero() {
		return nil
	}
	return &due
}

func evaluateSyncHealth(in syncHealthInput) (string, string) {
	enabled := make([]syncHealthBindingInput, 0, len(in.Bindings))
	for _, b := range in.Bindings {
		if b.Enabled && b.Status != "disabled" {
			enabled = append(enabled, b)
		}
	}
	if len(enabled) == 0 {
		return model.SyncHealthUnknown,
			"no enabled connector feeds this dataset, so there is no pipeline to judge; uploads are manual"
	}
	for _, b := range enabled {
		if b.Status == "degraded" || b.LastRunStatus == "failed" {
			// A single failed binding is enough: the dataset is missing that
			// source's changes, and averaging five healthy sources with one dead
			// one is exactly the green light this projection exists to remove.
			return model.SyncHealthFailed, "a connector feeding this dataset failed its last run"
		}
	}
	for _, b := range enabled {
		if b.NextDueAt != nil && in.Now.After(*b.NextDueAt) {
			return model.SyncHealthDelayed, "a connector feeding this dataset is past its next scheduled check"
		}
	}
	for _, b := range enabled {
		if b.LastRunAt != nil {
			return model.SyncHealthHealthy, "every connector feeding this dataset ran when it was due"
		}
	}
	return model.SyncHealthUnknown, "the connectors feeding this dataset have no recorded run yet"
}

type publicationInput struct {
	HasObservation      bool
	ObservedFingerprint string
	ActiveFingerprint   string
	ActiveExists        bool
	SourceDeleted       bool
	TombstoneEffective  bool
	RevisionInFlight    bool
	PublishFailed       bool
	PublishFailureKind  string
}

func evaluatePublicationFreshness(in publicationInput) (string, string) {
	if in.PublishFailed {
		reason := "the last publish of this document failed"
		if in.PublishFailureKind != "" {
			reason += " (" + in.PublishFailureKind + ")"
		}
		return model.PublicationFreshnessFailed, reason
	}
	if in.SourceDeleted {
		// doc/306 §5.4 B: a tombstoned source has nothing left to publish, so the
		// publication dimension is up to date — the product status is what must
		// show the deletion. Until the tombstone is effective the deletion is
		// half-done, and calling that `pending` would describe it as progress.
		if in.TombstoneEffective {
			return model.PublicationFreshnessUpToDate,
				"the source was deleted and the deletion is effective; product status carries the removal"
		}
		return model.PublicationFreshnessBlocked, "the source was deleted but the deletion has not completed"
	}
	if !in.HasObservation {
		return model.PublicationFreshnessUnknown, "nothing has observed this document yet, so there is no change to compare"
	}
	if in.RevisionInFlight {
		return model.PublicationFreshnessBlocked,
			"a revision exists but is still being parsed, verified, evaluated, or approved"
	}
	if !in.ActiveExists {
		return model.PublicationFreshnessPending, "a observation exists but no revision has been published"
	}
	if in.ObservedFingerprint == "" || in.ActiveFingerprint == "" {
		return model.PublicationFreshnessUnknown,
			"the fingerprints are not comparable (one side is empty), so freshness cannot be decided"
	}
	if in.ObservedFingerprint == in.ActiveFingerprint {
		return model.PublicationFreshnessUpToDate, "the last observed fingerprint is the published one"
	}
	return model.PublicationFreshnessPending, "a newer fingerprint has been observed and has no published revision yet"
}

type validityInput struct {
	ValidFrom      *time.Time
	ValidUntil     *time.Time
	ReviewDueAt    *time.Time
	BusinessVoided bool
	Now            time.Time
}

func evaluateContentValidity(in validityInput) (string, string) {
	if in.BusinessVoided {
		return model.ContentValidityExpired, "the content was marked withdrawn by a reviewer"
	}
	if in.ValidUntil != nil && in.Now.After(*in.ValidUntil) {
		return model.ContentValidityExpired, "the validity window has ended"
	}
	if in.ReviewDueAt != nil && !in.Now.Before(*in.ReviewDueAt) {
		return model.ContentValidityReviewDue, "the review date has arrived; the content is not withdrawn automatically"
	}
	if in.ValidFrom != nil && in.Now.Before(*in.ValidFrom) {
		return model.ContentValidityUnknown, "the validity window has not started yet"
	}
	if in.ValidFrom == nil && in.ValidUntil == nil && in.ReviewDueAt == nil {
		// doc/306 line 2009: never invent a validity window from created_at or
		// source_updated_at. Empty means unknown, and unknown is a real answer.
		return model.ContentValidityUnknown, "no validity window or review date is recorded for this revision"
	}
	if in.ValidFrom == nil && in.ValidUntil == nil {
		// Only the review clock is configured. Saying "inside the validity window"
		// here would claim a window nobody set.
		return model.ContentValidityValid, "no validity window is recorded and the review date has not arrived"
	}
	return model.ContentValidityValid, "now is inside the validity window and before the review date"
}

// --- assembly --------------------------------------------------------------

// GetDocumentStatus builds the P0a projection from data that already exists.
// Nothing here writes, and nothing here guesses: every stage we cannot answer is
// reported as null plus an entry in Unavailable, with the reason it cannot be
// answered yet.
func (s *Service) GetDocumentStatus(ctx context.Context, tenantID, logicalDocumentID string, actorIDs ...string) (*DocumentStatus, error) {
	document, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID, actorIDs...)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()

	versions, err := s.Store.ListGovernanceDocumentVersions(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, err
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].Version > versions[j].Version })
	active, _ := s.Store.GetActiveDocumentVersion(ctx, tenantID, logicalDocumentID)

	status := &DocumentStatus{
		LogicalDocumentID: document.ID,
		DatasetID:         document.DatasetID,
		Name:              document.Name,
		Runs:              DocumentStatusRuns{Bindings: []DocumentStatusBinding{}},
	}
	status.Unavailable = []string{}
	addUnavailable := func(stage string) { status.Unavailable = append(status.Unavailable, stage) }

	// Newest revision decides which ledger row describes "what we last saw".
	var newest *model.DocumentVersion
	if len(versions) > 0 {
		newest = &versions[0]
		status.Publication.NewestRevision = &newest.Version
		status.Publication.NewestRevisionStatus = newest.Status
	}
	if active != nil {
		status.Publication.ActiveRevision = &active.Version
		status.Publication.ActiveRAGFlowDocument = active.RAGFlowDocumentID
		status.Publication.ActiveFingerprint = active.ContentHash
		status.Publication.ProductStatus = active.Status
		status.Timeline.PublishedAt = publishedAtOf(active)
	} else if newest != nil {
		status.Publication.ProductStatus = newest.Status
	} else {
		status.Publication.ProductStatus = "none"
	}

	// Ledger row: prefer the active document, fall back to the newest revision so
	// a document that never published still shows why.
	ledgerDocumentID := ""
	if active != nil {
		ledgerDocumentID = active.RAGFlowDocumentID
	} else if newest != nil {
		ledgerDocumentID = newest.RAGFlowDocumentID
	}
	var ledger *model.IncrementalLedger
	if ledgerDocumentID != "" {
		ledger, err = s.Store.GetIncrementalLedgerByDocument(ctx, tenantID, ledgerDocumentID)
		if err != nil {
			return nil, err
		}
	}
	// A logical document with no revision has no engine id to read the ledger by, and
	// that is the ordinary state of a source the sync observes but has never published.
	// The identity map (`rgx_source_identity_map`, written by the scan since B1) is the
	// only key→document link such a document has, so the page resolves the newest
	// ledger row of that source key instead of answering "no observation".
	identity, err := s.identityForLogicalDocument(ctx, tenantID, document.DatasetID, document.ID)
	if err != nil {
		return nil, err
	}
	if ledger == nil && identity != nil {
		ledger, err = s.Store.GetIncrementalLedger(ctx, tenantID, document.DatasetID, identity.SourceKey)
		if err != nil {
			return nil, err
		}
	}
	if ledger != nil {
		status.LedgerState = ledger.State
		status.LedgerFailureReason = trimReason(ledger.FailureReason)
		status.Publication.ObservedFingerprint = ledger.ContentSHA256
		if ledger.LastSeenAt != nil {
			status.Timeline.ObservedAt = ledger.LastSeenAt
		} else {
			observed := ledger.CreatedAt
			status.Timeline.ObservedAt = &observed
		}
		staged := ledger.CreatedAt
		status.Timeline.StagedAt = &staged
		status.Timeline.VerifiedAt = ledger.VerifiedAt
	} else if ledgerDocumentID != "" {
		addUnavailable("observation")
	}

	// Publication attempts: the open one is the reason a publish is blocked.
	attempts, _, err := s.Store.ListVersionPublishAttempts(ctx, tenantID, logicalDocumentID, 1, 5)
	if err != nil {
		return nil, err
	}
	blockedVersionID := ""
	if len(attempts) > 0 {
		status.Publication.LastAttemptState = attempts[0].State
		status.Publication.LastAttemptError = trimReason(attempts[0].LastError)
		for i := range attempts {
			if !model.IsOpenVersionPublishState(attempts[i].State) {
				continue
			}
			status.Publication.OpenAttemptID = attempts[i].ID
			status.Publication.OpenAttemptState = attempts[i].State
			// Derived, not asserted: `preparing` means the crash window between the
			// first metadata write and the state update is still open, so the page says
			// `unknown` rather than claiming the engine holds this revision.
			status.Publication.OpenAttemptEnginePhase = model.VersionPublishEnginePhase(attempts[i].State)
			// One derivation, two readers: the same function the version timeline uses
			// decides whether this attempt is a gate refusal and which revision it is
			// about. `state == blocked` is not re-tested here.
			if versionID, reason := publishBlockVersion(&attempts[i]); versionID != "" {
				blockedVersionID = versionID
				status.Publication.BlockedReason = reason
				status.Publication.BlockedDetail = trimReason(attempts[i].BlockedDetail)
				status.Publication.RequestedBy = attempts[i].RequestedBy
			}
			break
		}
	}

	// The product word is recomputed here, after the attempts read, because `blocked`
	// is an attempt-derived fact the earlier assignment could not see. Both this
	// endpoint and the version timeline now project through the same function, so the
	// status page and the timeline cannot name the same revision differently; the raw
	// lifecycle value stays visible in `active_revision`/`newest_revision_status`.
	blockedIntent := blockedVersionID != ""
	switch {
	case blockedIntent:
		// The refused revision is often a `draft` one, and
		// `ListGovernanceDocumentVersions` deliberately excludes drafts (they are not
		// part of the published history). Projecting `blocked` from the intent rather
		// than from a revision row is what keeps this page from answering "none" for a
		// document whose publish an operator is waiting on.
		status.Publication.ProductStatus = model.ProductStatusBlocked
	case newest != nil:
		status.Publication.ProductStatus = newest.ProjectProductStatus(false)
	case active != nil:
		status.Publication.ProductStatus = active.ProjectProductStatus(false)
	}

	// Scan side: connectors bound to the dataset. Their next due time comes from
	// the scheduler's own resolver so this projection cannot drift from it.
	bindings, err := s.Store.ListConnectorsForDataset(ctx, tenantID, document.DatasetID)
	if err != nil {
		return nil, err
	}
	syncInput := syncHealthInput{Now: now}
	for i := range bindings {
		binding := bindings[i]
		status.Runs.Bindings = append(status.Runs.Bindings, DocumentStatusBinding{
			ConnectorID:   binding.ID,
			Provider:      binding.Provider,
			Enabled:       binding.Enabled,
			Status:        binding.Status,
			LastRunAt:     binding.LastRunAt,
			LastRunStatus: binding.LastRunStatus,
		})
		in := syncHealthBindingInput{
			Enabled:       binding.Enabled,
			Status:        binding.Status,
			LastRunAt:     binding.LastRunAt,
			LastRunStatus: binding.LastRunStatus,
		}
		if binding.Enabled && binding.LastRunAt != nil {
			if due, err := s.Store.ConnectorScheduleRunAfter(ctx, &binding, *binding.LastRunAt); err == nil {
				in.NextDueAt = nextDueOrNil(due)
				status.Runs.Bindings[len(status.Runs.Bindings)-1].NextDueAt = in.NextDueAt
			}
		}
		syncInput.Bindings = append(syncInput.Bindings, in)

		runs, _, err := s.Store.ListConnectorRunsForScope(ctx, false, []string{tenantID}, binding.ID, 1, 1)
		if err != nil {
			return nil, err
		}
		if len(runs) > 0 && (status.Runs.LastRunAt == nil || runs[0].CreatedAt.After(*status.Runs.LastRunAt)) {
			status.Runs.LastRunID = runs[0].ID
			status.Runs.LastRunStatus = runs[0].Status
			created := runs[0].CreatedAt
			status.Runs.LastRunAt = &created
			status.Runs.LastRunFinished = runs[0].FinishedAt
		}
	}

	syncState, syncReason := evaluateSyncHealth(syncInput)
	status.SyncHealth = DocumentStatusDimension{State: syncState, Reason: syncReason}

	publicationState, publicationReason := evaluatePublicationFreshness(publicationInputOf(status, ledger, active != nil, now))
	status.PublicationState = DocumentStatusDimension{State: publicationState, Reason: publicationReason}

	validityState, validityReason := evaluateContentValidity(validityInputOf(now))
	status.Validity = DocumentStatusDimension{State: validityState, Reason: validityReason}

	status.Timeline.ContentAgeDays = daysSince(status.Timeline.VerifiedAt, status.Timeline.ObservedAt, now)
	fillLags(&status.Timeline)

	if ledger == nil {
		status.Unavailable = append(status.Unavailable, "ledger")
	}
	// The stages the current schema cannot answer at all. Naming them here keeps
	// "null" from being read as "zero" (doc/306 §2.6, P0b adds the columns).
	status.Unavailable = append(status.Unavailable,
		"source_updated_at: the source timestamp is not captured until P0b's source adapter lands",
		"indexed_at: the ledger records verification, not the engine's parse completion",
	)
	if identity == nil {
		status.Unavailable = append(status.Unavailable,
			"binding_to_document_identity: no source_key↔logical_document mapping yet (P1a), so Sync Health is judged per dataset")
	}
	return status, nil
}

// publishedAtOf answers "when did this revision go online" from the row itself.
//
// It prefers `published_at`, which the publish commit stamps (doc/306 §11.4), and
// falls back to `updated_at` for revisions published before that column had a
// writer. The fallback is a migration, not a rule: `updated_at` moves on any later
// touch — archiving, a reconciled commit fixing up metadata, a restore — so a lag
// computed from it silently re-measures work that finished weeks ago. Rows written
// from now on carry the real instant and never consult the fallback.
//
// One helper for both readers (`document_status.go` and `freshness_overview.go`)
// because a second copy of this rule is how the timeline and the freshness panel end
// up disagreeing about the same revision's age.
func publishedAtOf(version *model.DocumentVersion) *time.Time {
	if version == nil {
		return nil
	}
	if version.PublishedAt != nil && !version.PublishedAt.IsZero() {
		published := *version.PublishedAt
		return &published
	}
	if version.UpdatedAt.IsZero() {
		return nil
	}
	published := version.UpdatedAt
	return &published
}

func publicationInputOf(status *DocumentStatus, ledger *model.IncrementalLedger, activeExists bool, now time.Time) publicationInput {
	in := publicationInput{
		HasObservation:      ledger != nil,
		ObservedFingerprint: status.Publication.ObservedFingerprint,
		ActiveFingerprint:   status.Publication.ActiveFingerprint,
		ActiveExists:        activeExists,
	}
	if ledger != nil {
		if ledger.State == model.IncrementalStateParsing || ledger.State == model.IncrementalStateNeedsReview {
			in.RevisionInFlight = true
		}
		if ledger.State == model.IncrementalStateFailed {
			in.PublishFailed = true
			in.PublishFailureKind = "ledger " + ledger.State
		}
		if ledger.TombstonedAt != nil {
			in.SourceDeleted = true
			in.TombstoneEffective = ledger.PurgeAfterAt != nil && !ledger.TombstonedAt.IsZero()
		}
	}
	switch status.Publication.LastAttemptState {
	case model.VersionPublishFailed, model.VersionPublishManualReview:
		in.PublishFailed = true
		in.PublishFailureKind = "publish attempt " + status.Publication.LastAttemptState
	}
	return in
}

func validityInputOf(now time.Time) validityInput {
	// doc/306 line 2009: existing revisions have no validity columns yet, so the
	// window is unknown rather than derived from effective_from/effective_to,
	// which are governance intervals and not content validity.
	return validityInput{Now: now}
}

func daysSince(primary, fallback *time.Time, now time.Time) *int {
	anchor := primary
	if anchor == nil {
		anchor = fallback
	}
	if anchor == nil {
		return nil
	}
	days := int(now.Sub(*anchor).Hours() / 24)
	return &days
}

func fillLags(timeline *DocumentStatusTimeline) {
	seconds := func(from, to *time.Time) *int64 {
		if from == nil || to == nil {
			return nil
		}
		value := int64(to.Sub(*from) / time.Second)
		return &value
	}
	timeline.DetectLagSeconds = seconds(timeline.SourceUpdatedAt, timeline.ObservedAt)
	timeline.StageLagSeconds = seconds(timeline.ObservedAt, timeline.StagedAt)
	timeline.IndexLagSeconds = seconds(timeline.StagedAt, timeline.IndexedAt)
	timeline.VerifyLagSeconds = seconds(nonNil(timeline.IndexedAt, timeline.StagedAt), timeline.VerifiedAt)
	timeline.PublishLagSeconds = seconds(nonNil(timeline.VerifiedAt, timeline.ObservedAt), timeline.PublishedAt)
	timeline.EndToEndLagSeconds = seconds(timeline.ObservedAt, timeline.PublishedAt)
}

func nonNil(primary, fallback *time.Time) *time.Time {
	if primary != nil {
		return primary
	}
	return fallback
}

// trimReason keeps the JSON sentence stable when an upstream error string is
// long: the projection explains, it does not become a log viewer.
func trimReason(s string) string {
	const limit = 320
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}
