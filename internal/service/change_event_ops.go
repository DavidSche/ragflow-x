package service

// The operator's side of doc/306 P0b's change-event queue: what is stuck, and how to
// hand one dead letter back.
//
// Everything here is reachable by a person through the API, which is why it is a
// separate file from the Worker: the Worker's refusals are sentinels (no client can see
// them), while a requeue that is not allowed has to answer with a code the console can
// translate (46002, internal/pkg/httperr/knowledge.go). Mixing the two would put the
// "reserved band" reasoning and the "reachable refusal" reasoning in one place and make
// both harder to check.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// changeEventListingLimit bounds one page of the queue read. The caller asks for its own
// page size; this is the ceiling that keeps a single request from walking a dataset whose
// source key churned for a month.
const changeEventListingLimit = 200

// changeEventRequestLimit bounds `last_error` in a listing response. The column already
// bounds what a Worker may write (1000 runes), and a page of two hundred verbatim error
// bodies is a response nobody can read. Truncation is reported by the `…` and never by
// silently dropping the field: an empty sentence would read as "no error".
const changeEventRequestLimit = 240

// ChangeEventSummary is one row of the queue as an operator reads it: the change, how
// far it got, and whether *this* release can do anything about it.
//
// `can_requeue` and `can_dismiss` are computed from model.ChangeEvent.CanBeRequeued /
// CanBeDismissed, not from the status string: the console must not offer an action the
// write path would refuse (doc/339 §4 N-04's "actions only list entries that exist"), and
// the two definitions of "requeueable" must be one function rather than two agreeing
// sentences. They are two fields rather than one because the row carries two different
// presses ("try again" next to "stop for good"), and a console that read one boolean for
// both would keep offering the wrong one on the day they diverge.
type ChangeEventSummary struct {
	ID               string     `json:"id"`
	SourceKey        string     `json:"source_key"`
	Op               string     `json:"op"`
	Status           string     `json:"status"`
	SourceEventSeq   int64      `json:"source_event_seq"`
	Attempts         int        `json:"attempts"`
	ObservationCount int        `json:"observation_count"`
	LedgerRevision   *int64     `json:"ledger_revision"`
	IgnoredReason    *string    `json:"ignored_reason"`
	LastError        string     `json:"last_error"`
	ObservedAt       time.Time  `json:"observed_at"`
	LastSeenAt       time.Time  `json:"last_seen_at"`
	NextRetryAt      *time.Time `json:"next_retry_at"`
	CanRequeue       bool       `json:"can_requeue"`
	CanDismiss       bool       `json:"can_dismiss"`
}

// ChangeEventListing is a page of the queue. `truncated` is the honest alternative to a
// silent cap: the caller asked for 50 and there were 51, so the answer says so instead of
// looking like the whole dataset.
type ChangeEventListing struct {
	Items     []ChangeEventSummary `json:"items"`
	Status    string               `json:"status"`
	Truncated bool                 `json:"truncated"`
}

func changeEventSummary(event model.ChangeEvent) ChangeEventSummary {
	lastError := event.LastError
	if runes := []rune(lastError); len(runes) > changeEventRequestLimit {
		lastError = string(runes[:changeEventRequestLimit-1]) + "…"
	}
	return ChangeEventSummary{
		ID:               event.ID,
		SourceKey:        event.SourceKey,
		Op:               event.Op,
		Status:           event.Status,
		SourceEventSeq:   event.SourceEventSeq,
		Attempts:         event.Attempts,
		ObservationCount: event.ObservationCount,
		LedgerRevision:   event.LedgerRevision,
		IgnoredReason:    event.IgnoredReason,
		LastError:        lastError,
		ObservedAt:       event.ObservedAt,
		LastSeenAt:       event.LastSeenAt,
		NextRetryAt:      event.NextRetryAt,
		CanRequeue:       event.CanBeRequeued(),
		CanDismiss:       event.CanBeDismissed(),
	}
}

// changeEventStatusesForFilter turns the request's `status` into the statuses to read.
//
// Three shapes, and the default is the one an operator asks without typing anything:
//
//	""      the open set — "what is this dataset still working on"
//	"open"  the same, spelled out, so a console can pass the value it displays
//	<status> one status from the closed set ("failed" is the dead-letter view)
func changeEventStatusesForFilter(status string) ([]string, error) {
	switch status {
	case "", "open":
		return model.ChangeEventOpenStatuses(), nil
	}
	for _, known := range model.ChangeEventStatuses() {
		if known == status {
			return []string{status}, nil
		}
	}
	return nil, httperr.BadRequest(40025, fmt.Sprintf(
		"invalid status %q: want one of %v, or empty / open for the unfinished queue",
		status, model.ChangeEventStatuses()))
}

// ListDatasetChangeEvents reads one page of a dataset's change events, newest first.
//
// Dataset scope is not decoration: the visibility rule of this surface is the dataset's
// (doc/339 §4), so resolving the dataset first is what turns "another workspace's event
// id" into a 404 rather than into a row.
func (s *Service) ListDatasetChangeEvents(
	ctx context.Context, tenantID, datasetID, status string, limit int, actorIDs ...string,
) (*ChangeEventListing, error) {
	statuses, err := changeEventStatusesForFilter(status)
	if err != nil {
		return nil, err
	}
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), dataset.ID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > changeEventListingLimit {
		limit = changeEventListingLimit
	}
	events, err := s.Store.ListChangeEvents(ctx, tenantID, datasetID, statuses, limit+1)
	if err != nil {
		return nil, err
	}
	listing := &ChangeEventListing{Items: make([]ChangeEventSummary, 0, len(events)), Status: status}
	if len(events) > limit {
		listing.Truncated = true
		events = events[:limit]
	}
	for _, event := range events {
		listing.Items = append(listing.Items, changeEventSummary(event))
	}
	return listing, nil
}

// RequeueDatasetChangeEvent hands one dead letter back to the Worker.
//
// `reason` is required, and it is the only field the request carries. A requeue without a
// stated reason is indistinguishable in the audit log from a blind retry loop, and the
// distinction is the whole point of routing the retry through a person: the Worker already
// retries five times on its own, so a sixth attempt that a human ordered has to say what
// the human knows that the Worker did not.
//
// The three checks before the write are each a different refusal:
//
//	404        the dataset is not visible to this caller, or the event is not its
//	           (the second is deliberately not a 403: an event id from another dataset
//	           must not be confirmable by trying to act on it)
//	409/46002  the event exists but is not `failed` — there is nothing to restart
//	409/46002  the event was requeued (or published) by someone else between the read
//	           and the write; the CAS in the repository is what makes this race an
//	           answer rather than a lost update
//
// The audit row is written only when the CAS succeeded, and it carries the source key and
// the sequence — "who restarted which change" is a governance fact, and a decision with no
// record is a decision that will be re-litigated.
func (s *Service) RequeueDatasetChangeEvent(
	ctx context.Context, tenantID, datasetID, userID, eventID, reason string,
) (*ChangeEventSummary, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, httperr.BadRequest(40000, "reason is required: say what changed before restarting this event")
	}
	if _, err := s.resolveDataset(ctx, tenantID, datasetID); err != nil {
		return nil, err
	}
	event, err := s.Store.GetChangeEvent(ctx, tenantID, eventID)
	if err != nil {
		return nil, err
	}
	if event == nil || event.DatasetID != datasetID {
		return nil, httperr.NotFound("change event not found in this dataset")
	}
	if !event.CanBeRequeued() {
		return nil, httperr.New(409, httperr.CodeChangeEventNotRequeueable, fmt.Sprintf(
			"change event is %s: only failed events can be requeued", event.Status))
	}
	requeued, err := s.Store.RequeueChangeEvent(ctx, tenantID, eventID, time.Now().UTC())
	if err != nil {
		if errors.Is(err, repository.ErrChangeEventNotRequeueable) {
			return nil, httperr.New(409, httperr.CodeChangeEventNotRequeueable, "change event is no longer failed: it moved while this request was in flight")
		}
		return nil, err
	}
	if requeued == nil {
		return nil, httperr.NotFound("change event not found in this dataset")
	}
	// "system" is not the actor here: a person did this, and the audit row must be able to
	// name them (the incremental scan's rows use "system" because no person is involved).
	// The reason travels with the row — it is the half of the decision the event table does
	// not store, and the audit log is where "who restarted what, and why" has to live.
	s.recordIncrementalAuditWithDetail(ctx, tenantID, userID, "dataset.change_event.requeued", datasetID,
		requeued.SourceKey, requeued.SourceEventSeq,
		map[string]interface{}{"reason": reason, "change_event_id": requeued.ID})
	summary := changeEventSummary(*requeued)
	return &summary, nil
}

// DismissDatasetChangeEvent closes one dead letter for good (`failed → ignored`,
// `ignored_reason = dismissed`). doc/411 T28.
//
// Why the queue needs a second verdict: `failed` is deliberately open (it keeps the
// dedupe key so the same observed change does not enqueue a second event), which means a
// dead letter whose cause never clears — `the revision is still parsing` after the
// document was deleted, a source that was pointed at the wrong database — has no exit at
// all. Requeue is the wrong one of the two available answers for it: the Worker already
// tried five times, and a sixth attempt that a person ordered would fail in exactly the
// same sentence. Dismiss is the other answer, and it is the only one that ends the row.
//
// The write is `IgnoreOpenChangeEvent`, not a new CAS in the repository. That function is
// already the terminal transition (it clears the open dedupe key, releases the stream slot,
// clears the lease and `next_retry_at`), and a second writer of "close this row" is how the
// slot release gets forgotten — a terminal event still holding its stream slot makes every
// later change for that source key fail its CAS (`TestAckReleasesTheSlotSoTheNextChangeSucceeds`
// is that defect, older than this endpoint).
//
// One consequence of sharing that function, disclosed rather than hidden: it clears
// `last_error`, so the operator's sentence does not land on the row. It lands where a
// decision is auditable — the audit row's `reason` — and `ignored_reason = dismissed` on the
// row says a person closed it. Keeping `last_error` for dismiss only would make the row's
// `failed` sentence outlive the verdict that overruled it, which is the more confusing of the
// two.
func (s *Service) DismissDatasetChangeEvent(
	ctx context.Context, tenantID, datasetID, userID, eventID, reason string,
) (*ChangeEventSummary, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, httperr.BadRequest(40000, "reason is required: say why this change will never be published")
	}
	if _, err := s.resolveDataset(ctx, tenantID, datasetID); err != nil {
		return nil, err
	}
	event, err := s.Store.GetChangeEvent(ctx, tenantID, eventID)
	if err != nil {
		return nil, err
	}
	if event == nil || event.DatasetID != datasetID {
		return nil, httperr.NotFound("change event not found in this dataset")
	}
	if !event.CanBeDismissed() {
		return nil, httperr.New(409, httperr.CodeChangeEventNotDismissable, fmt.Sprintf(
			"change event is %s: only failed events can be dismissed", event.Status))
	}
	closed, err := s.Store.IgnoreOpenChangeEvent(ctx, tenantID, eventID, model.ChangeIgnoredDismissed, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if closed == nil {
		return nil, httperr.NotFound("change event not found in this dataset")
	}
	// IgnoreOpenChangeEvent is idempotent on "still open", so a row that somebody else closed
	// between the read and the write comes back describing *their* reason, not ours. Answering
	// 200 with it would report a dismissal this request did not perform; overwriting it would
	// replace a decision (the scan's `reverted`, a newer event's `superseded`) with an older
	// one. Both are worse than a refusal the console can explain.
	if closed.IgnoredReason == nil || *closed.IgnoredReason != model.ChangeIgnoredDismissed {
		return nil, httperr.New(409, httperr.CodeChangeEventNotDismissable, fmt.Sprintf(
			"change event is %s: it moved while this request was in flight", closed.Status))
	}
	// The reason is the half of the decision the event table cannot store (see the function
	// comment), and a dismissal with no record of who and why is a row that will be
	// re-litigated. Same shape as the requeue's audit row, on purpose: two verdicts about one
	// row should be comparable in the log.
	s.recordIncrementalAuditWithDetail(ctx, tenantID, userID, "dataset.change_event.dismissed", datasetID,
		closed.SourceKey, closed.SourceEventSeq,
		map[string]interface{}{"reason": reason, "change_event_id": closed.ID})
	summary := changeEventSummary(*closed)
	return &summary, nil
}
