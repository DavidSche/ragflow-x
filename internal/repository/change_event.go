package repository

// The write path for doc/306 P0b's change events: one observed change in, one event
// with a sequence the source head assigned out.
//
// Everything here exists to make three sentences true, because each of them is a
// defect doc/306 names in the current incremental scan:
//
//  1. "the newest intent for one source key has the highest sequence" — so the Worker
//     never publishes an older observation after a newer one. Timestamps cannot do
//     that (§5.2 constraint 10: `observed_at`, `created_at` and commit order all
//     disagree under load), so the number comes from the head row, allocated inside
//     the same transaction that writes the event.
//  2. "one source key has at most one unfinished change per stream" — so a scan that
//     runs twice does not queue two publications for one edit. The migration's partial
//     unique index is the hard stop; this file must not be the only thing holding the
//     line.
//  3. "a change that looks like history is still a new change" — A→B→A's third A has
//     the same fingerprint as the first, and must still be published (§5.2 constraint
//     9). That is why the permanent unique key is the *idempotency* key (one delivery)
//     and the coalescing key is cleared the moment an event goes terminal.
//
// Locking follows the doctrine already written down for report jobs
// (`report.go::TouchReportJob`): take the row with an UPDATE, not with `SELECT … FOR
// UPDATE`, because the same code has to run on PostgreSQL (row lock) and SQLite (write
// lock). The `latest_event_seq` CAS below is therefore a *witness*, not the lock: if
// it ever reports zero rows, some other writer reached the head without taking it, and
// the honest answer is to retry rather than to overwrite.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// Errors a caller has to be able to tell apart. They are sentinels rather than codes:
// the knowledge band 46000-46999 stays reserved until a *client* can reach a refusal
// (doc/develop/340 §S2), and an internal allocation conflict is not yet a client's
// business — the scan retries, and the retry is the whole recovery story.
var (
	// ErrChangeEventInvalid: the request cannot be recorded as a change (unknown
	// operation, no source identity, no delivery key).
	ErrChangeEventInvalid = errors.New("repository: change event request is invalid")
	// ErrSourceHeadContended: the source head could not be taken after every attempt.
	// Transient by construction — the caller retries the observation.
	ErrSourceHeadContended = errors.New("repository: source event head contended")
)

// changeEventAppendAttempts bounds the retry loop. Each attempt is one transaction, so
// the number also bounds the work a contended source key can cost a scan. Three is
// enough for the only case that can contend (a supersede CAS losing to a concurrent
// writer that also took the head), and small enough that a genuinely stuck source
// surfaces as an error instead of a stall.
const changeEventAppendAttempts = 3

// AppendChangeEventRequest is one observed change, as the scanner sees it.
type AppendChangeEventRequest struct {
	TenantID  string
	DatasetID string
	BindingID string

	// SourceKey is the human-readable identity (path, URL, table row id). It is
	// stored for the operator; SourceKeyHash is the identity everything is keyed by.
	SourceKey     string
	SourceKeyHash string

	// Op is one of model.ChangeOps(). `move` is recorded here like any other
	// operation: recording that the source moved a document is legitimate even while
	// applying it is not yet supported (that refusal belongs to the service, not to
	// the ledger).
	Op string

	// ScanID identifies the scan that observed it, so two scans covering one source
	// can be told apart after the fact.
	ScanID string
	// SourceChangeID is the source's own change token (etag, revision, updated_at),
	// kept verbatim for forensics.
	SourceChangeID string
	// IdempotencyKey identifies this delivery. The same key twice is one event, not
	// two: a scanner that retries after a timeout must not double-queue.
	IdempotencyKey string
	// OpenDedupeKey names the *unfinished logical change* this observation belongs
	// to. Two observations with the same key while the first is still open are
	// coalesced (observation_count++, no new sequence).
	//
	// Empty means "this delivery is its own logical change": the key defaults to
	// IdempotencyKey, so coalescing never happens but the row still carries a key.
	// That default is not cosmetic — `open_dedupe_key IS NOT NULL` is the *definition*
	// of "open" in this table (the migration's per-stream partial unique indexes are
	// built on it), so an open event without a key would be invisible to the index,
	// invisible to the supersede CAS, and would wedge its source key forever.
	OpenDedupeKey string
	// SourceFingerprint is the content fingerprint the source reported. It is what
	// makes "the source went back to what is already published" answerable later
	// without re-reading the source.
	SourceFingerprint string

	// LedgerRevision is the `rgx_incremental_ledger` revision this observation
	// produced, when the producer still holds that row (the connector scan does: it
	// reads the ledger back to decide whether the upload published anything). Nil is
	// the honest value for an observation with no revision of its own — a delete of a
	// key that was never uploaded, or an ACL envelope that creates no revision at all —
	// and the Worker treats nil as "unassociated" rather than filling it in at settle
	// time (model.ChangeEvent.LedgerRevision).
	LedgerRevision *int64

	// ObservedAt is when the source said the change happened; Now is when we recorded
	// it. Both are kept because they differ, and the sequence — not either clock — is
	// the order (see the file comment).
	ObservedAt time.Time
	Now        time.Time
}

// ChangeEventRepo is the change-event ledger's write path and its head.
type ChangeEventRepo interface {
	// AppendChangeEvent records one observed change and returns the event that now
	// represents it — either the new row (with its sequence) or, for a replayed
	// delivery / coalesced observation, the row that already represents it.
	AppendChangeEvent(ctx context.Context, request AppendChangeEventRequest) (*model.ChangeEvent, error)
	GetChangeEvent(ctx context.Context, tenantID, eventID string) (*model.ChangeEvent, error)
	GetSourceEventHead(ctx context.Context, tenantID, datasetID, sourceKeyHash string) (*model.SourceEventHead, error)
	ListOpenChangeEvents(ctx context.Context, tenantID, datasetID, sourceKeyHash string) ([]model.ChangeEvent, error)

	// The queue side (change_event_queue.go): lease, publish, retry, dead letter. Every
	// terminal transition is fenced on the `ClaimedAt` value the claim returned; a
	// transition without that fence is the S28 "old Worker comes back" defect.
	ClaimChangeEvents(ctx context.Context, limit int, now time.Time, leaseDuration time.Duration) ([]model.ChangeEvent, error)
	AckChangeEvent(ctx context.Context, tenantID, eventID string, claimAt, now time.Time) (*model.ChangeEvent, error)
	RetryChangeEvent(ctx context.Context, tenantID, eventID string, claimAt, now time.Time, delay time.Duration, cause string) (*model.ChangeEvent, bool, error)
	DeadLetterChangeEvent(ctx context.Context, tenantID, eventID string, claimAt, now time.Time, cause string) (*model.ChangeEvent, error)
	// IgnoreOpenChangeEvent closes a change that became moot (the source reverted to
	// what is already published) and releases its stream slot. No lease fence: the
	// scan, not a Worker, is the one saying the work item is no longer a change.
	IgnoreOpenChangeEvent(ctx context.Context, tenantID, eventID, reason string, now time.Time) (*model.ChangeEvent, error)
	// ListChangeEventsByStatus and ListOpenChangeEventsByTenant are the reconciler's two
	// paged reads (S6): both questions ("a settled event claims a state nothing
	// corroborates", "a slot is held by an event the head no longer names") are about the
	// tenant as a whole, so neither can be asked per source key.
	ListChangeEventsByStatus(ctx context.Context, tenantID, status string, limit int, datasetIDs ...string) ([]model.ChangeEvent, error)
	ListOpenChangeEventsByTenant(ctx context.Context, tenantID string, limit int, datasetIDs ...string) ([]model.ChangeEvent, error)
	// ListChangeEvents is the operator's dataset-scoped read (newest first), and
	// RequeueChangeEvent is the one transition no Worker may make: a person handing a
	// dead letter back to the queue (`failed → pending`). Both exist because a dead
	// letter is otherwise a state whose only exit is a database console.
	ListChangeEvents(ctx context.Context, tenantID, datasetID string, statuses []string, limit int) ([]model.ChangeEvent, error)
	RequeueChangeEvent(ctx context.Context, tenantID, eventID string, now time.Time) (*model.ChangeEvent, error)

	// ListTenantChangeEvents and CountChangeEventsByDataset are the same operator read
	// without the dataset predicate (doc/develop/344): the workspace surface asks "who is
	// waiting", which is a question about the tenant, and it has to answer it with two
	// different things at once — one page of rows to look at, and exact counts per dataset
	// so a truncated page cannot be mistaken for the whole backlog.
	ListTenantChangeEvents(ctx context.Context, tenantID string, statuses []string, limit int, datasetIDs ...string) ([]model.ChangeEvent, error)
	CountChangeEventsByDataset(ctx context.Context, tenantID string, statuses []string, datasetIDs ...string) ([]ChangeEventDatasetCount, error)

	// ChangeEventQueueSnapshot is the same aggregate without the dataset predicate or the
	// tenant predicate: the metrics refresher asks the whole instance "how deep, and how
	// old", which no per-tenant call can answer without N round trips (doc/develop/347).
	ChangeEventQueueSnapshot(ctx context.Context, statuses []string) ([]ChangeEventTenantCount, error)
}

// AppendChangeEvent is the only writer of rgx_change_event and rgx_source_event_head.
func (s *store) AppendChangeEvent(ctx context.Context, request AppendChangeEventRequest) (*model.ChangeEvent, error) {
	req, err := normalizeAppendRequest(request)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 1; attempt <= changeEventAppendAttempts; attempt++ {
		event, err := s.appendChangeEventOnce(ctx, req)
		if err == nil {
			return event, nil
		}
		if !errors.Is(err, ErrSourceHeadContended) {
			return nil, err
		}
		lastErr = err
	}
	return nil, fmt.Errorf("%w (%d attempts): %v", ErrSourceHeadContended, changeEventAppendAttempts, lastErr)
}

func normalizeAppendRequest(request AppendChangeEventRequest) (AppendChangeEventRequest, error) {
	req := request
	if req.Now.IsZero() {
		req.Now = time.Now().UTC()
	} else {
		req.Now = req.Now.UTC()
	}
	if req.ObservedAt.IsZero() {
		req.ObservedAt = req.Now
	} else {
		req.ObservedAt = req.ObservedAt.UTC()
	}
	switch {
	case req.TenantID == "":
		return req, fmt.Errorf("%w: tenant is required", ErrChangeEventInvalid)
	case req.DatasetID == "":
		return req, fmt.Errorf("%w: dataset is required", ErrChangeEventInvalid)
	case req.SourceKeyHash == "":
		return req, fmt.Errorf("%w: source key hash is required (the head is keyed by it)", ErrChangeEventInvalid)
	case req.ScanID == "":
		return req, fmt.Errorf("%w: scan id is required (it is how two scans are told apart)", ErrChangeEventInvalid)
	case req.IdempotencyKey == "":
		return req, fmt.Errorf("%w: idempotency key is required (a delivery that cannot be recognised cannot be de-duplicated)", ErrChangeEventInvalid)
	}
	if req.OpenDedupeKey == "" {
		// See AppendChangeEventRequest.OpenDedupeKey: an unnamed change is its own
		// change. The key must never be empty on an open row.
		req.OpenDedupeKey = req.IdempotencyKey
	}
	for _, op := range model.ChangeOps() {
		if op == req.Op {
			return req, nil
		}
	}
	return req, fmt.Errorf("%w: operation %q is outside the closed set", ErrChangeEventInvalid, req.Op)
}

func (s *store) appendChangeEventOnce(ctx context.Context, req AppendChangeEventRequest) (*model.ChangeEvent, error) {
	var result model.ChangeEvent
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		event, err := appendChangeEventTx(tx, req)
		if err != nil {
			return err
		}
		result = *event
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// appendChangeEventTx is the transaction-scoped body of AppendChangeEvent, shared
// with CommitScanBatch (incremental_scan_txn.go) so a scan can append its events
// in the same transaction that moves its checkpoint. It never opens a
// transaction of its own and it never retries: the caller owns both.
func appendChangeEventTx(tx *gorm.DB, req AppendChangeEventRequest) (*model.ChangeEvent, error) {
	var result model.ChangeEvent
	head, err := ensureSourceEventHead(tx, req)
	if err != nil {
		return nil, err
	}
	if err := lockSourceEventHead(tx, head, req.Now); err != nil {
		return nil, err
	}
	// Re-read under the lock: the row we locked is the row we must allocate from.
	if err := tx.Where("id = ?", head.ID).First(head).Error; err != nil {
		return nil, err
	}

	// 1. A replayed delivery is the same event. It allocates nothing, supersedes
	// nothing, and does not even refresh `last_seen_at`: a retry is not a new
	// observation of the source.
	existing, err := findChangeEventByIdempotencyKey(tx, req)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		result = *existing
		return &result, nil
	}

	stream := model.ChangeStreamOf(req.Op)

	// 2. The same unfinished change, seen again. Coalesce instead of queueing a
	// second publication for one edit; the count is how an operator sees that the
	// source kept moving while the event waited.
	openID := head.OpenEventID(stream)
	if openID != nil && *openID != "" {
		open, err := findOpenChangeEvent(tx, req.TenantID, *openID)
		if err != nil {
			return nil, err
		}
		if open != nil && open.OpenDedupeKey != nil && *open.OpenDedupeKey == req.OpenDedupeKey {
			if err := touchChangeEvent(tx, open, req); err != nil {
				return nil, err
			}
			result = *open
			return &result, nil
		}
	}

	// 3. A new intent. It gets the next sequence and takes the stream's open slot,
	// which means the previous occupant must go terminal in the same transaction —
	// the partial unique index leaves no other option, and "superseded" is the
	// honest reason.
	seq := head.LatestEventSeq + 1
	event := &model.ChangeEvent{
		ID:                id.New(),
		TenantID:          req.TenantID,
		DatasetID:         req.DatasetID,
		BindingID:         req.BindingID,
		SourceKey:         req.SourceKey,
		Op:                req.Op,
		SourceKeyHash:     req.SourceKeyHash,
		SourceChangeID:    req.SourceChangeID,
		IdempotencyKey:    req.IdempotencyKey,
		OpenDedupeKey:     nil,
		SourceFingerprint: req.SourceFingerprint,
		ScanID:            req.ScanID,
		SourceEventSeq:    seq,
		LedgerRevision:    req.LedgerRevision,
		Status:            model.ChangeEventPending,
		ObservedAt:        req.ObservedAt,
		LastSeenAt:        req.Now,
		ObservationCount:  1,
		CreatedAt:         req.Now,
		UpdatedAt:         req.Now,
	}
	openKey := req.OpenDedupeKey
	event.OpenDedupeKey = &openKey

	previousID := head.OpenEventID(stream)
	if previousID != nil && *previousID != "" {
		if err := supersedeChangeEvent(tx, req.TenantID, *previousID, event.ID, req.Now); err != nil {
			return nil, err
		}
	}

	if err := tx.Create(event).Error; err != nil {
		return nil, err
	}

	if err := advanceSourceEventHead(tx, head, event, req); err != nil {
		return nil, err
	}
	result = *event
	return &result, nil
}

// ensureSourceEventHead returns the head row for the source key, creating it on first
// contact. The insert is `ON CONFLICT DO NOTHING` + re-read because two scans can
// start on the same brand-new source at once: whoever loses the insert must use the
// winner's row, not its own copy (a second head row would be a second counter).
func ensureSourceEventHead(tx *gorm.DB, req AppendChangeEventRequest) (*model.SourceEventHead, error) {
	find := func() (*model.SourceEventHead, error) {
		var head model.SourceEventHead
		err := tx.Where("tenant_id = ? AND dataset_id = ? AND source_key_hash = ?",
			req.TenantID, req.DatasetID, req.SourceKeyHash).First(&head).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &head, nil
	}
	head, err := find()
	if err != nil {
		return nil, err
	}
	if head != nil {
		return head, nil
	}
	candidate := &model.SourceEventHead{
		ID:            id.New(),
		TenantID:      req.TenantID,
		DatasetID:     req.DatasetID,
		SourceKeyHash: req.SourceKeyHash,
		CreatedAt:     req.Now,
		UpdatedAt:     req.Now,
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(candidate).Error; err != nil {
		return nil, err
	}
	head, err = find()
	if err != nil {
		return nil, err
	}
	if head == nil {
		return nil, fmt.Errorf("%w: head row for source key %s disappeared after insert", ErrSourceHeadContended, req.SourceKeyHash)
	}
	return head, nil
}

// lockSourceEventHead takes the per-source write lock. See the file comment: an UPDATE
// is the portable form of `SELECT … FOR UPDATE` in this codebase, and the new
// `updated_at` is a true statement (this source key was just touched).
func lockSourceEventHead(tx *gorm.DB, head *model.SourceEventHead, now time.Time) error {
	locked := tx.Model(&model.SourceEventHead{}).
		Where("id = ?", head.ID).
		Update("updated_at", now)
	if locked.Error != nil {
		return locked.Error
	}
	if locked.RowsAffected != 1 {
		return fmt.Errorf("%w: head row %s could not be locked", ErrSourceHeadContended, head.ID)
	}
	return nil
}

func findChangeEventByIdempotencyKey(tx *gorm.DB, req AppendChangeEventRequest) (*model.ChangeEvent, error) {
	var eventChange model.ChangeEvent
	err := tx.Where("tenant_id = ? AND dataset_id = ? AND source_key_hash = ? AND idempotency_key = ?",
		req.TenantID, req.DatasetID, req.SourceKeyHash, req.IdempotencyKey).First(&eventChange).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &eventChange, nil
}

// findOpenChangeEvent reads an event that is supposed to still hold its stream's open
// slot. A nil result means the pointer in the head is stale — it names an event that
// is already terminal — which the caller treats as contention (retry re-reads the
// head), never as "nothing is open".
func findOpenChangeEvent(tx *gorm.DB, tenantID, eventID string) (*model.ChangeEvent, error) {
	var eventChange model.ChangeEvent
	err := tx.Where("tenant_id = ? AND id = ? AND open_dedupe_key IS NOT NULL", tenantID, eventID).
		First(&eventChange).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &eventChange, nil
}

// touchChangeEvent records that an already-open change was observed again.
func touchChangeEvent(tx *gorm.DB, eventChange *model.ChangeEvent, req AppendChangeEventRequest) error {
	updates := map[string]interface{}{
		"observation_count": gorm.Expr("observation_count + 1"),
		"last_seen_at":      req.Now,
		"updated_at":        req.Now,
	}
	// A coalesced observation may have produced a *newer* revision for the same logical
	// change (the earlier attempt's parse failed, so the same content was handed over
	// again and the ledger minted revision+1). The event still publishes once — it is
	// one change — but it must publish when the revision it now describes is active, not
	// the abandoned one: without this the association would point at a row that will
	// never be live again and the change would dead-letter against a false "not yet".
	// COALESCE keeps an association that this observation cannot improve (a delete of a
	// key that was never uploaded has no revision to name).
	if req.LedgerRevision != nil {
		updates["ledger_revision"] = *req.LedgerRevision
	}
	touched := tx.Model(&model.ChangeEvent{}).
		Where("tenant_id = ? AND id = ? AND open_dedupe_key IS NOT NULL", req.TenantID, eventChange.ID).
		Updates(updates)
	if touched.Error != nil {
		return touched.Error
	}
	if touched.RowsAffected != 1 {
		return fmt.Errorf("%w: open event %s went terminal while coalescing", ErrSourceHeadContended, eventChange.ID)
	}
	eventChange.ObservationCount++
	eventChange.LastSeenAt = req.Now
	eventChange.UpdatedAt = req.Now
	if req.LedgerRevision != nil {
		revision := *req.LedgerRevision
		eventChange.LedgerRevision = &revision
	}
	return nil
}

// supersedeChangeEvent closes the previous occupant of a stream's open slot. The CAS
// on `open_dedupe_key IS NOT NULL` is what makes it a CAS: an event that already went
// terminal cannot be superseded twice, because a terminal event carries no open key.
func supersedeChangeEvent(tx *gorm.DB, tenantID, previousID, newEventID string, now time.Time) error {
	superseded := tx.Model(&model.ChangeEvent{}).
		Where("tenant_id = ? AND id = ? AND open_dedupe_key IS NOT NULL", tenantID, previousID).
		Updates(map[string]interface{}{
			"status":                 model.ChangeEventIgnored,
			"ignored_reason":         model.ChangeIgnoredSuperseded,
			"superseded_by_event_id": newEventID,
			"open_dedupe_key":        nil,
			"claimed_at":             nil,
			"claim_expires_at":       nil,
			"updated_at":             now,
		})
	if superseded.Error != nil {
		return superseded.Error
	}
	if superseded.RowsAffected != 1 {
		return fmt.Errorf("%w: open event %s was already closed elsewhere", ErrSourceHeadContended, previousID)
	}
	return nil
}

// advanceSourceEventHead publishes the new sequence and moves the stream's open
// pointer. The `latest_event_seq = ?` predicate is the witness described in the file
// comment: zero rows means the head moved without taking its lock.
func advanceSourceEventHead(tx *gorm.DB, head *model.SourceEventHead, eventChange *model.ChangeEvent, req AppendChangeEventRequest) error {
	updates := map[string]interface{}{
		"latest_event_seq": eventChange.SourceEventSeq,
		"latest_event_id":  eventChange.ID,
		"updated_at":       req.Now,
	}
	switch eventChange.Stream() {
	case model.ChangeStreamACL:
		updates["open_acl_event_id"] = eventChange.ID
		updates["open_acl_event_seq"] = eventChange.SourceEventSeq
	default:
		updates["open_content_event_id"] = eventChange.ID
		updates["open_content_event_seq"] = eventChange.SourceEventSeq
		// The fingerprint of the newest observed *content* is what lets a later scan
		// answer "the source went back to the publication we already have" without
		// replaying history. ACL updates never move it: permissions are not content.
		if req.SourceFingerprint != "" {
			updates["latest_content_fingerprint"] = req.SourceFingerprint
		}
	}
	advanced := tx.Model(&model.SourceEventHead{}).
		Where("id = ? AND latest_event_seq = ?", head.ID, head.LatestEventSeq).
		Updates(updates)
	if advanced.Error != nil {
		return advanced.Error
	}
	if advanced.RowsAffected != 1 {
		return fmt.Errorf("%w: head %s advanced from %d without its lock",
			ErrSourceHeadContended, head.ID, head.LatestEventSeq)
	}
	return nil
}

// GetChangeEvent reads one event inside its tenant.
func (s *store) GetChangeEvent(ctx context.Context, tenantID, eventID string) (*model.ChangeEvent, error) {
	var eventChange model.ChangeEvent
	err := s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, eventID).First(&eventChange).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &eventChange, nil
}

// GetSourceEventHead reads a source key's sequence anchor, or nil when the source has
// never produced a change.
func (s *store) GetSourceEventHead(ctx context.Context, tenantID, datasetID, sourceKeyHash string) (*model.SourceEventHead, error) {
	var head model.SourceEventHead
	err := s.DB.WithContext(ctx).
		Where("tenant_id = ? AND dataset_id = ? AND source_key_hash = ?", tenantID, datasetID, sourceKeyHash).
		First(&head).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &head, nil
}

// ListChangeEventsByStatus returns one page of a tenant's events in a status, oldest
// first. It exists for the reconciler (S6), which asks "which settled events claim a
// state the rest of the schema does not corroborate" — a question that has to cross
// source keys, so the per-key reads above cannot answer it.
//
// The limit is the caller's, and so is the meaning of a full page: the reconciler reports
// a truncated sweep rather than pretending the first page is the population.
func (s *store) ListChangeEventsByStatus(ctx context.Context, tenantID, status string, limit int, datasetIDs ...string) ([]model.ChangeEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	events := make([]model.ChangeEvent, 0, limit)
	query := s.DB.WithContext(ctx).Where("tenant_id = ? AND status = ?", tenantID, status)
	if len(datasetIDs) > 0 {
		query = query.Where("dataset_id IN ?", datasetIDs)
	}
	err := query.Order("observed_at ASC, id ASC").Limit(limit).Find(&events).Error
	if err != nil {
		return nil, err
	}
	return events, nil
}

// ListOpenChangeEventsByTenant returns one page of a tenant's unfinished events, oldest
// first. Same reason as ListChangeEventsByStatus: the master slot is the per-stream
// unique index, and a leaked slot is only visible across source keys.
func (s *store) ListOpenChangeEventsByTenant(ctx context.Context, tenantID string, limit int, datasetIDs ...string) ([]model.ChangeEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	events := make([]model.ChangeEvent, 0, limit)
	query := s.DB.WithContext(ctx).Where("tenant_id = ? AND open_dedupe_key IS NOT NULL", tenantID)
	if len(datasetIDs) > 0 {
		query = query.Where("dataset_id IN ?", datasetIDs)
	}
	err := query.Order("observed_at ASC, id ASC").Limit(limit).Find(&events).Error
	if err != nil {
		return nil, err
	}
	return events, nil
}

// ListChangeEvents returns one page of a dataset's events filtered by status, newest
// first.
//
// It is the operator's read (doc/306 P0b: "what is stuck in this dataset right now"),
// so it is dataset-scoped and ordered the opposite way from the reconciler's two reads:
// a person looking at a queue wants what just happened at the top, while a sweep wants
// to walk history forwards without skipping a row.
//
// An empty status list means "every status", which is the honest default for a reader:
// filtering to the open set silently would hide the dead letters, and the dead letters
// are the reason this read exists. `limit` is the caller's page size; the caller asks
// for one extra row to learn whether it truncated.
func (s *store) ListChangeEvents(ctx context.Context, tenantID, datasetID string, statuses []string, limit int) ([]model.ChangeEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	events := make([]model.ChangeEvent, 0, limit)
	query := s.DB.WithContext(ctx).Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID)
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}
	err := query.
		Order("observed_at DESC, id DESC").
		Limit(limit).
		Find(&events).Error
	if err != nil {
		return nil, err
	}
	return events, nil
}

// ListTenantChangeEvents is ListChangeEvents without the dataset predicate: one page of a
// tenant's events in the given statuses, newest first.
//
// It exists because the workspace surface (doc/develop/344) asks a different question from
// the dataset panel: not "what is stuck here" but "where is somebody waiting". Answering it
// by looping over datasets would be N+1 reads and would also have to decide what to do about
// a dataset whose link is gone — this read simply returns its rows, and the service reports
// them as belonging to a dataset that no longer exists.
//
// `tenant_id` is indexed but `(tenant_id, observed_at)` is not, so a tenant with a long
// history sorts a tenant-sized slice. That is the right trade for P0b: the alternative is a
// covering index on a table whose insert path is a scan, and the counts below already cap how
// much of this table any surface may look at.
func (s *store) ListTenantChangeEvents(ctx context.Context, tenantID string, statuses []string, limit int, datasetIDs ...string) ([]model.ChangeEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	events := make([]model.ChangeEvent, 0, limit)
	query := s.DB.WithContext(ctx).Where("tenant_id = ?", tenantID)
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}
	if len(datasetIDs) > 0 {
		query = query.Where("dataset_id IN ?", datasetIDs)
	}
	err := query.
		Order("observed_at DESC, id DESC").
		Limit(limit).
		Find(&events).Error
	if err != nil {
		return nil, err
	}
	return events, nil
}

// ChangeEventDatasetCount is one cell of "how much is waiting, per dataset and status".
//
// It is a count, not a page: the reason this read is separate from the listing is exactly
// that a listing can truncate and a count cannot. A surface that showed "1 row" because its
// page was cut, while three dead letters were waiting, would be lying by truncation.
type ChangeEventDatasetCount struct {
	DatasetID        string
	Status           string
	Count            int
	OldestObservedAt *time.Time
}

// CountChangeEventsByDataset groups a tenant's events by (dataset, status).
//
// MIN(observed_at) travels with the count because "how many" and "for how long" are the two
// halves of "is this urgent": ten events that arrived a second ago are a burst, one event
// from last week is a forgotten dead letter, and only the pair distinguishes them.
//
// The timestamp is read as `any` through a plain `*sql.Rows` and parsed by
// parseAggregateTime: an aggregate has no declared type, so Postgres hands back a
// time.Time and SQLite a string, and the obvious `*time.Time` target would work on exactly
// one of the two. It goes through `Rows()` rather than GORM's `Scan` into a struct because
// GORM hands an `interface{}` field its own pointer instead of the driver's value.
func (s *store) CountChangeEventsByDataset(ctx context.Context, tenantID string, statuses []string, datasetIDs ...string) ([]ChangeEventDatasetCount, error) {
	query := s.DB.WithContext(ctx).Model(&model.ChangeEvent{}).
		Select("dataset_id, status, COUNT(*) AS count, MIN(observed_at) AS oldest_observed_at").
		Where("tenant_id = ?", tenantID)
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}
	if len(datasetIDs) > 0 {
		query = query.Where("dataset_id IN ?", datasetIDs)
	}
	rows, err := query.Group("dataset_id, status").Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	counts := make([]ChangeEventDatasetCount, 0, 16)
	for rows.Next() {
		var (
			count  ChangeEventDatasetCount
			oldest any
		)
		if err := rows.Scan(&count.DatasetID, &count.Status, &count.Count, &oldest); err != nil {
			return nil, err
		}
		if parsed, ok := parseAggregateTime(oldest); ok {
			count.OldestObservedAt = &parsed
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}

// ChangeEventTenantCount is one cell of the instance-wide queue picture: how many events
// one tenant has in one status, and (for open statuses) how old the oldest of them is.
//
// `OldestObservedAt` is a pointer because `MIN(observed_at)` over zero rows is NULL, and a
// zero time would claim "waiting since the epoch". It is parsed through `parseAggregateTime`
// for the reason doc/344 records: the aggregate's type is the dialect's choice (Postgres
// hands back `time.Time`, SQLite a string), and scanning it straight into `*time.Time` works
// on exactly one of them.
type ChangeEventTenantCount struct {
	TenantID         string
	Status           string
	Count            int
	OldestObservedAt *time.Time
}

// ChangeEventQueueSnapshot groups every tenant's events by (tenant, status).
//
// One query, two gauges: `queue_depth{tenant,status}` is this count, and
// `oldest_waiting_seconds{tenant}` is the earliest `oldest` across the open statuses. Doing
// it in one read is deliberate — two reads could disagree with each other, and a depth that
// says "3 waiting" next to an age that says "nothing waiting" is worse than either alone.
//
// `statuses` empty means every status (the dashboard wants the settled ones too); the
// refresher passes the open set when it derives the age. No tenant filter: this is the
// process-wide scrape, not a request, and it is bounded by the number of tenants rather than
// by the number of events because the grouping columns are indexed.
func (s *store) ChangeEventQueueSnapshot(ctx context.Context, statuses []string) ([]ChangeEventTenantCount, error) {
	query := s.DB.WithContext(ctx).Model(&model.ChangeEvent{}).
		Select("tenant_id, status, COUNT(*) AS count, MIN(observed_at) AS oldest_observed_at")
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}
	rows, err := query.Group("tenant_id, status").Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	counts := make([]ChangeEventTenantCount, 0, 16)
	for rows.Next() {
		var (
			count  ChangeEventTenantCount
			oldest any
		)
		if err := rows.Scan(&count.TenantID, &count.Status, &count.Count, &oldest); err != nil {
			return nil, err
		}
		if parsed, ok := parseAggregateTime(oldest); ok {
			count.OldestObservedAt = &parsed
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}

// ListOpenChangeEvents returns the unfinished events of one source key, oldest first.
// Two rows is the normal maximum (one content, one ACL); the migration enforces it.
func (s *store) ListOpenChangeEvents(ctx context.Context, tenantID, datasetID, sourceKeyHash string) ([]model.ChangeEvent, error) {
	events := make([]model.ChangeEvent, 0, 2)
	err := s.DB.WithContext(ctx).
		Where("tenant_id = ? AND dataset_id = ? AND source_key_hash = ? AND open_dedupe_key IS NOT NULL",
			tenantID, datasetID, sourceKeyHash).
		Order("source_event_seq ASC").
		Find(&events).Error
	if err != nil {
		return nil, err
	}
	return events, nil
}
