package service

// The change-event reconciler: a read-only sweep that answers "does anything in the tables
// disagree with anything else".
//
// doc/306 §1473 puts reconciliation in P0b on purpose, and pairs it with a rule that is
// easy to get wrong: **report, do not repair.** The repair for each orphan below is a real
// decision — re-publish, re-stage, delete the engine document, ask a person — and the
// information needed to make it (whether the source still has the object, what the reader
// is entitled to see) lives in P1b's Intent, which this release does not have. A reconciler
// that guessed would turn a *reading* into a *second writer* competing with the worker for
// the same rows, and the first thing it would hide is the defect that produced the orphan.
//
// Two shapes, both of which mean "a row claims a state the rest of the schema does not
// corroborate":
//
//	published_without_active_revision  a settled content event says the change is live, and
//	                                   nothing the ledger holds corroborates it
//	open_without_head                  an event holds its stream's only slot, and the head
//	                                   no longer points at it — nothing will ever settle it,
//	                                   and the source key cannot accept its next change
//
// doc/340's plan named the second one "staged but no staging record". That shape needs the
// staging table, which is P1a's; the shape this release *can* observe is the one above, and
// it is the same defect one state earlier: an event whose completing record is gone. Both
// are recorded here rather than a placeholder query that could only ever return zero.
//
// Dead letters are counted, not listed. They are not orphans — they hold their slot on
// purpose so the next observation of the same key coalesces into the same dead letter
// instead of queueing a second one (S43) — but they are the one class of row in this schema
// that needs a person, and in this release the reconcile log line is the only surface that
// says so. The freshness panel reads the ledger, not the queue; a dead letter is invisible
// there.

import (
	"context"
	"fmt"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
)

// Orphan kinds. Closed set, because these strings end up in a log line an operator greps.
const (
	// ChangeOrphanPublishedWithoutRevision: a `published` event whose source key has no
	// active revision. Either the revision was replaced and the event was never settled
	// again, or the ledger lost the row the event is pointing at. The reader is being
	// served something the queue says was never published.
	ChangeOrphanPublishedWithoutRevision = "published_without_active_revision"
	// ChangeOrphanOpenWithoutHead: an open event that its head does not point at. The slot
	// it holds is the per-stream unique index, so this source key cannot take another
	// content change until a person clears it.
	ChangeOrphanOpenWithoutHead = "open_without_head"
)

// Orphan reasons. A closed set, for the same reason the kinds are: the console has to say
// these sentences in its own language, and a free-text `detail` cannot be translated without
// turning into a guess about which sentence the log happened to build today.
const (
	// ChangeOrphanReasonNoActiveRevision: the source key has no revision at all — the ledger
	// row the event points at is gone.
	ChangeOrphanReasonNoActiveRevision = "no_active_revision"
	// ChangeOrphanReasonNewestNotActive: the ledger holds a newest row, and it is not active
	// (failed / needs_review / replaced / parsing). ReasonState names which.
	ChangeOrphanReasonNewestNotActive = "newest_not_active"
	// ChangeOrphanReasonNoHeadRow: the source key has no head row.
	ChangeOrphanReasonNoHeadRow = "no_head_row"
	// ChangeOrphanReasonSlotVacant: the head exists and no event holds this stream's slot.
	ChangeOrphanReasonSlotVacant = "slot_vacant"
	// ChangeOrphanReasonSlotHeldByOther: another event holds the slot; HolderEventID names it.
	ChangeOrphanReasonSlotHeldByOther = "slot_held_by_other"
)

// ChangeEventOrphanReasons is the closed set, in the order the console lists them.
func ChangeEventOrphanReasons() []string {
	return []string{
		ChangeOrphanReasonNoActiveRevision,
		ChangeOrphanReasonNewestNotActive,
		ChangeOrphanReasonNoHeadRow,
		ChangeOrphanReasonSlotVacant,
		ChangeOrphanReasonSlotHeldByOther,
	}
}

// ChangeEventOrphanKinds is the closed set of findings, for the same reason the statuses
// have one: a kind that is spelled by hand in two places drifts in the third.
func ChangeEventOrphanKinds() []string {
	return []string{ChangeOrphanPublishedWithoutRevision, ChangeOrphanOpenWithoutHead}
}

// ChangeEventOrphan is one finding. It carries the coordinates an operator needs to act —
// and deliberately not a suggested repair, because inventing one here is the decision this
// function refuses to make.
type ChangeEventOrphan struct {
	Kind       string    `json:"kind"`
	EventID    string    `json:"event_id"`
	TenantID   string    `json:"tenant_id"`
	DatasetID  string    `json:"dataset_id"`
	SourceKey  string    `json:"source_key"`
	Op         string    `json:"op"`
	Status     string    `json:"status"`
	ObservedAt time.Time `json:"observed_at"`
	// Reason is the closed-set answer to "what exactly disagrees"; ReasonState and
	// HolderEventID are its arguments, empty when the reason has none. The console prints
	// a localized sentence from these three and never has to parse `detail`.
	Reason        string `json:"reason"`
	ReasonState   string `json:"reason_state,omitempty"`
	HolderEventID string `json:"holder_event_id,omitempty"`
	// Detail is the corroborating read: the ledger state that contradicts the event, or the
	// event id the head points at instead. Without it the report says "this row is odd"
	// and the operator has to redo the query by hand. It is the log's sentence, kept for
	// the log: the console reads Reason.
	Detail string `json:"detail"`
}

// ChangeEventReconcileReport is the sweep's reading.
type ChangeEventReconcileReport struct {
	Tenants          int
	ScannedPublished int
	ScannedOpen      int
	// Truncated means at least one class hit the page limit, so the counts describe a
	// prefix of the tenant's rows. A truncated sweep that does not say so reads like "the
	// rest are fine", which is the one thing it did not check.
	//
	// It is the OR of the two per-class flags below. The log line wants one word; a reader
	// that has to *decide something* wants to know which class ran out (doc/344 §2.1's
	// lesson, arriving again in the same slice of the schema).
	Truncated          bool
	TruncatedPublished bool
	TruncatedOpen      bool
	DeadLetters        int
	Orphans            []ChangeEventOrphan
}

// ReconcileTenantChangeEvents sweeps one tenant's change queue. It performs no writes;
// a caller cannot ask it to repair, because there is nothing to pass that would.
func (s *Service) ReconcileTenantChangeEvents(ctx context.Context, tenantID string, limit int) (ChangeEventReconcileReport, error) {
	return s.reconcileTenantChangeEvents(ctx, tenantID, limit, nil)
}

// reconcileTenantChangeEvents is the shared tenant sweep. A nil datasetIDs means
// an unrestricted tenant read; a non-nil slice restricts every repository read to
// those dataset links (an empty restricted slice returns an empty report).
func (s *Service) reconcileTenantChangeEvents(ctx context.Context, tenantID string, limit int, datasetIDs []string) (ChangeEventReconcileReport, error) {
	report := ChangeEventReconcileReport{}
	if limit <= 0 {
		limit = 200
	}
	if datasetIDs != nil && len(datasetIDs) == 0 {
		return report, nil
	}

	published, err := s.Store.ListChangeEventsByStatus(ctx, tenantID, model.ChangeEventPublished, limit, datasetIDs...)
	if err != nil {
		return report, fmt.Errorf("list published change events: %w", err)
	}
	report.ScannedPublished = len(published)
	report.TruncatedPublished = len(published) == limit
	report.Truncated = report.Truncated || report.TruncatedPublished
	for i := range published {
		event := &published[i]
		// A published `delete` announces absence, and absence has no active revision. Asking
		// for one would flag every successful deletion as an orphan — the reconciler would
		// then be wrong about the most common terminal state, and an operator would learn to
		// ignore it.
		if event.Op == model.ChangeOpDelete {
			continue
		}
		newest, err := s.Store.GetIncrementalLedger(ctx, event.TenantID, event.DatasetID, event.SourceKey)
		if err != nil {
			return report, fmt.Errorf("read newest revision for %s: %w", event.SourceKey, err)
		}
		// Three states corroborate a published content event, and the third one is the
		// subtle half: a *deletion* after publication is a later, deliberate fact, so a
		// `tombstone` newest row is not a contradiction — the event was true when it was
		// written and a subsequent change superseded it. Only "the ledger cannot name any
		// state the reader is being served" is the orphan.
		if newest != nil && newest.State == model.IncrementalStateTombstone {
			continue
		}
		active, err := s.Store.FindActiveIncrementalLedger(ctx, event.TenantID, event.DatasetID, event.SourceKey)
		if err != nil {
			return report, fmt.Errorf("read active revision for %s: %w", event.SourceKey, err)
		}
		if active != nil {
			continue
		}
		stranded := ChangeEventOrphan{
			Kind: ChangeOrphanPublishedWithoutRevision, EventID: event.ID, TenantID: event.TenantID,
			DatasetID: event.DatasetID, SourceKey: event.SourceKey, Op: event.Op,
			Status: event.Status, ObservedAt: event.ObservedAt,
		}
		if newest == nil {
			stranded.Reason = ChangeOrphanReasonNoActiveRevision
			stranded.Detail = "the source key has no revision at all"
		} else {
			stranded.Reason = ChangeOrphanReasonNewestNotActive
			stranded.ReasonState = newest.State
			stranded.Detail = "no active revision; the newest one is " + newest.State
		}
		report.Orphans = append(report.Orphans, stranded)
	}

	open, err := s.Store.ListOpenChangeEventsByTenant(ctx, tenantID, limit, datasetIDs...)
	if err != nil {
		return report, fmt.Errorf("list open change events: %w", err)
	}
	report.ScannedOpen = len(open)
	report.TruncatedOpen = len(open) == limit
	report.Truncated = report.Truncated || report.TruncatedOpen
	for i := range open {
		event := &open[i]
		if event.Status == model.ChangeEventFailed {
			report.DeadLetters++
		}
		head, err := s.Store.GetSourceEventHead(ctx, event.TenantID, event.DatasetID, event.SourceKeyHash)
		if err != nil {
			return report, fmt.Errorf("read source event head for %s: %w", event.SourceKey, err)
		}
		detail := ""
		reason := ""
		holder := ""
		switch {
		case head == nil:
			reason = ChangeOrphanReasonNoHeadRow
			detail = "the source key has no head row"
		case head.OpenEventID(event.Stream()) == nil:
			reason = ChangeOrphanReasonSlotVacant
			detail = "the " + event.Stream() + " slot is not held by any event"
		case *head.OpenEventID(event.Stream()) != event.ID:
			reason = ChangeOrphanReasonSlotHeldByOther
			holder = *head.OpenEventID(event.Stream())
			detail = "the " + event.Stream() + " slot is held by event " + holder
		default:
			continue
		}
		report.Orphans = append(report.Orphans, ChangeEventOrphan{
			Kind: ChangeOrphanOpenWithoutHead, EventID: event.ID, TenantID: event.TenantID,
			DatasetID: event.DatasetID, SourceKey: event.SourceKey, Op: event.Op,
			Status: event.Status, ObservedAt: event.ObservedAt,
			Reason: reason, HolderEventID: holder, Detail: detail,
		})
	}
	return report, nil
}

// ReconcileChangeEvents sweeps every tenant. It exists so the loop in cmd/server has one
// call and no tenant list of its own: a sweep that iterates the tenants it was handed can
// silently skip the one that was created a second ago.
func (s *Service) ReconcileChangeEvents(ctx context.Context, limit int) (ChangeEventReconcileReport, error) {
	report, err := s.reconcileChangeEvents(ctx, limit)
	s.publishReconcileReport(report, err)
	return report, err
}

// publishReconcileReport mirrors one sweep onto /metrics.
//
// The orphan counters are added per *kind* and only for the sweeps that completed: a sweep
// that failed halfway through has looked at some tenants and not others, so its findings are
// a lower bound the caller cannot distinguish from a clean sweep. Recording them anyway
// would put a number on a graph that no one can act on; the failed-run counter is the honest
// reading for that case, and the runbook's answer is to look again.
func (s *Service) publishReconcileReport(report ChangeEventReconcileReport, err error) {
	o := obs.Get()
	if err != nil {
		o.AddChangeEventReconcile("error")
		return
	}
	byKind := make(map[string]int, 2)
	for _, orphan := range report.Orphans {
		byKind[orphan.Kind]++
	}
	o.AddChangeEventOrphans(ChangeOrphanPublishedWithoutRevision, byKind[ChangeOrphanPublishedWithoutRevision])
	o.AddChangeEventOrphans(ChangeOrphanOpenWithoutHead, byKind[ChangeOrphanOpenWithoutHead])
	o.AddChangeEventReconcile("ok")
	o.SetChangeEventReconcileLastSuccess(float64(time.Now().UTC().Unix()))
}

func (s *Service) reconcileChangeEvents(ctx context.Context, limit int) (ChangeEventReconcileReport, error) {
	tenants, err := s.Store.ListAllTenants(ctx)
	if err != nil {
		return ChangeEventReconcileReport{}, fmt.Errorf("list tenants for reconciliation: %w", err)
	}
	report := ChangeEventReconcileReport{Tenants: len(tenants)}
	for _, tenant := range tenants {
		one, err := s.ReconcileTenantChangeEvents(ctx, tenant.ID, limit)
		if err != nil {
			return report, err
		}
		report.ScannedPublished += one.ScannedPublished
		report.ScannedOpen += one.ScannedOpen
		report.DeadLetters += one.DeadLetters
		report.Truncated = report.Truncated || one.Truncated
		report.TruncatedPublished = report.TruncatedPublished || one.TruncatedPublished
		report.TruncatedOpen = report.TruncatedOpen || one.TruncatedOpen
		report.Orphans = append(report.Orphans, one.Orphans...)
	}
	return report, nil
}
