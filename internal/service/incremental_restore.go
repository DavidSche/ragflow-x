package service

// B-2: the read side of "a source was removed" (doc/371 §2).
//
// `POST /datasets/{id}/incremental/restore` has existed since doc/363, and until now the
// only way to call it was `curl`: no console listed the sources a scan had tombstoned, so
// the operator who noticed a vanished document had to know its `source_key` from the
// engine and hand-write a reason. The panel that fixes that needs one thing from the
// server and must not derive it itself: **may this row be restored, and if not, why not**.
//
// That verdict already exists in two halves, and this file is the one place they meet:
//
//   - the ledger's half is `model.RestoreBlocker` — is the row a tombstone at all, is the
//     observation window still open, was the document already purged;
//   - the release table's half is the revision behind the row — a restore re-publishes a
//     `superseded` revision (the publish gate runs again, doc/363 §4), repairs the engine
//     switch of an `active` one, and has nothing to do for `draft`/`publishing`/`failed`/
//     `archived`.
//
// Two readers ask the same question: the write endpoint (which must answer with one code
// per remedy) and the list endpoint (which must decide whether to offer a button). If the
// panel re-derived it from `state == "tombstone"`, the button would be offered for rows the
// write endpoint refuses with 41174/41176 — a control that exists only to produce an error
// is worse than no control, because it teaches the operator that the screen lies. So
// `planIncrementalRestore` is the single derivation and both readers call it, exactly as
// `PublishAttemptResolveRefusal` does for the publish-attempt release (doc/366 §5).
//
// The words below travel to the client because the panel prints them: `restore_refusal` is
// a closed set, `restore_action` says which of the two repairs a restore performs, and
// `restore_detail` is the sentence an operator would otherwise have had to be given by the
// 409. Nothing here decides *whether the engine can do it* — the write endpoint still
// re-reads the engine inside the publish path (a list is a snapshot, and a snapshot of a
// live engine is always a little old).

import (
	"context"
	"sort"
	"strconv"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// The two repairs a restore can perform. They are different writes with different
// evidence, which is why they are named rather than folded into a bool: `republish` runs
// the whole publish gate over a superseded revision, `reenable` only flips the engine
// document back on because the previous call already published it and failed afterwards.
const (
	RestoreActionRepublish = "republish"
	RestoreActionReenable  = "reenable"
)

// The refusals the release table is responsible for. `model.IncrementalRestoreBlocked*`
// covers the ledger's half; these two are the half only the revision row can answer, and
// both are answered by the same remedy — re-scan the source.
const (
	IncrementalRestoreNoRevision           = "revision_missing"
	IncrementalRestoreRevisionUnrestorable = "revision_not_restorable"
)

// incrementalRestorePlan is the verdict for one removed source: a refusal word and its
// sentence, or the action a restore would perform and the revision it would use.
type incrementalRestorePlan struct {
	refusal string
	detail  string
	action  string
	version *model.DocumentVersion
}

// canRestore is the one predicate the list endpoint reads. The write endpoint reads
// `refusal` instead, because it has to answer with a status and a code.
func (p incrementalRestorePlan) canRestore() bool { return p.refusal == "" }

// restorableVersion is the revision number a restore would re-publish, or 0 when the
// restore only repairs the switch. It is not `version.Version` minus one: the client shows
// "restore re-publishes revision N", and N has to be the number the revision timeline uses.
func (p incrementalRestorePlan) restorableVersion() int64 {
	if p.action != RestoreActionRepublish || p.version == nil {
		return 0
	}
	return p.version.Version
}

// planIncrementalRestore is the single derivation. `now` is a parameter because a caller
// that lists a page must judge every row against the same instant — two rows judged a
// second apart can disagree about a window boundary, and the operator reads the page as one
// answer.
func planIncrementalRestore(
	ledger *model.IncrementalLedger, revision *model.DocumentVersion, now time.Time,
) incrementalRestorePlan {
	if refusal := ledger.RestoreBlocker(now); refusal != "" {
		return incrementalRestorePlan{refusal: refusal, detail: restoreRefusalDetail(refusal, ledger)}
	}
	if revision == nil {
		return incrementalRestorePlan{
			refusal: IncrementalRestoreNoRevision,
			detail:  "the removed source has no document revision to restore; re-scan the source instead",
		}
	}
	switch revision.Status {
	case model.DocumentVersionSuperseded:
		return incrementalRestorePlan{action: RestoreActionRepublish, version: revision}
	case model.DocumentVersionActive:
		// The previous attempt published the revision and then failed to switch the engine
		// document back on (doc/363 §4 write order). The repair is idempotent, which is what
		// makes retrying this endpoint safe.
		return incrementalRestorePlan{action: RestoreActionReenable, version: revision}
	default:
		return incrementalRestorePlan{
			refusal: IncrementalRestoreRevisionUnrestorable,
			detail: "revision " + strconv.FormatInt(revision.Version, 10) + " is " + revision.Status +
				": only a superseded revision (re-publish) or an active one (re-enable) can go back online",
		}
	}
}

// restoreRefusalDetail is the sentence for the ledger's half of the verdict. The window
// case names the deadline: "the window has closed" is not actionable, "it closed at T" is.
func restoreRefusalDetail(refusal string, ledger *model.IncrementalLedger) string {
	switch refusal {
	case model.IncrementalRestoreBlockedPurged:
		return "this source's document was already deleted; re-scan the source to create a new revision"
	case model.IncrementalRestoreBlockedWindowClosed:
		return "the observation window for this removed source has closed; re-scan the source instead of restoring it"
	default:
		return "only a removed source can be restored (state " + ledger.State + ")"
	}
}

// restoreRefusalError maps the plan's refusal word onto one status and one code. Two
// codes, not one: 41174 means "the window closed or the document is gone", whose only
// remedy is a re-scan, while 41176 means "this row is not a removed source, or its
// revision cannot go back online", which is a different sentence about a different row.
func restoreRefusalError(plan incrementalRestorePlan) error {
	switch plan.refusal {
	case model.IncrementalRestoreBlockedPurged, model.IncrementalRestoreBlockedWindowClosed:
		return httperr.New(409, httperr.CodeIncrementalRestoreRefused, plan.detail)
	default:
		return httperr.New(409, httperr.CodeIncrementalRestoreNotApplicable, plan.detail)
	}
}

// RemovedSourceSummary is one row of the removed-sources list: what the scan recorded, and
// the verdict an operator needs before pressing anything.
type RemovedSourceSummary struct {
	SourceKey         string     `json:"source_key"`
	Name              string     `json:"name"`
	State             string     `json:"state"`
	Revision          int64      `json:"revision"`
	RAGFlowDocumentID string     `json:"ragflow_document_id"`
	TombstonedAt      *time.Time `json:"tombstoned_at"`
	PurgeAfterAt      *time.Time `json:"purge_after_at"`
	CanRestore        bool       `json:"can_restore"`
	// RestoreRefusal is empty exactly when CanRestore is true. It is a closed set
	// (`model.IncrementalRestoreBlocked*` + this file's two), so the client may branch on
	// it; the human-readable half is RestoreDetail.
	RestoreRefusal    string `json:"restore_refusal"`
	RestoreDetail     string `json:"restore_detail"`
	RestoreAction     string `json:"restore_action"`
	RestorableVersion int64  `json:"restorable_version"`
}

// RemovedSourceTotals counts the whole dataset before any client-side filtering, like the
// publish queue's buckets (doc/366 §6). `expired` is the number of rows whose only remedy
// is a re-scan, which is the one number that tells an operator "this list will not grow a
// button no matter how long you look".
type RemovedSourceTotals struct {
	Removed    int `json:"removed"`
	Restorable int `json:"restorable"`
	Expired    int `json:"expired"`
}

// RemovedSourceList is the payload of GET /datasets/{id}/incremental/removed.
type RemovedSourceList struct {
	Items  []RemovedSourceSummary `json:"items"`
	Totals RemovedSourceTotals    `json:"totals"`
}

// ListRemovedIncrementalSources answers "which sources did a scan remove, and which of them
// can still be switched back on".
//
// Only `tombstone` and `deleted` rows are listed. `replaced` is not a removal — it is the
// source moving forward, and the row still describes live content — and listing it would
// offer a restore for something that is already serving. `deleted` is included because it
// is the state the operator most often means by "it disappeared", even though its remedy is
// the same re-scan (it is terminal, and the row says so rather than hiding).
//
// The list is not paginated. A tombstone is bounded twice over — by the observation window
// (`purge_after_at`, after which maintenance deletes the document) and by the fact that a
// scan re-tombstoning the same key updates the same row — so the page size is a function of
// how many sources were removed in the last seven days, not of how many documents the
// dataset has. If that ever stops being true, the fix is a cursor, not a client-side cap.
func (s *Service) ListRemovedIncrementalSources(
	ctx context.Context, tenantID, datasetID string,
) (*RemovedSourceList, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, d.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	removed := make([]model.IncrementalLedger, 0, len(rows))
	documentIDs := make([]string, 0, len(rows))
	for index := range rows {
		switch rows[index].State {
		case model.IncrementalStateTombstone, model.IncrementalStateDeleted:
			removed = append(removed, rows[index])
			if rows[index].RAGFlowDocumentID != "" {
				documentIDs = append(documentIDs, rows[index].RAGFlowDocumentID)
			}
		}
	}
	// One query for the whole page, not one per row: the verdict needs the revision, and a
	// dataset with two hundred removed sources must not cost two hundred round trips.
	revisions := map[string]*model.DocumentVersion{}
	if len(documentIDs) > 0 {
		versions, err := s.Store.ListDocumentVersionsByRAGFlowDocuments(ctx, tenantID, documentIDs)
		if err != nil {
			return nil, err
		}
		for index := range versions {
			version := &versions[index]
			if version.RAGFlowDocumentID != "" {
				revisions[version.RAGFlowDocumentID] = version
			}
		}
	}
	list := &RemovedSourceList{Items: make([]RemovedSourceSummary, 0, len(removed))}
	for index := range removed {
		row := &removed[index]
		plan := planIncrementalRestore(row, revisions[row.RAGFlowDocumentID], now)
		summary := RemovedSourceSummary{
			SourceKey:         row.SourceKey,
			Name:              row.Name,
			State:             row.State,
			Revision:          row.Revision,
			RAGFlowDocumentID: row.RAGFlowDocumentID,
			TombstonedAt:      row.TombstonedAt,
			PurgeAfterAt:      row.PurgeAfterAt,
			CanRestore:        plan.canRestore(),
			RestoreRefusal:    plan.refusal,
			RestoreDetail:     plan.detail,
			RestoreAction:     plan.action,
			RestorableVersion: plan.restorableVersion(),
		}
		list.Items = append(list.Items, summary)
		list.Totals.Removed++
		if plan.canRestore() {
			list.Totals.Restorable++
		} else {
			list.Totals.Expired++
		}
	}
	// Newest removal first, then the source key: the row an operator is looking for is the
	// one that just vanished, and a stable tiebreak keeps two identical reads identical.
	sort.SliceStable(list.Items, func(i, j int) bool {
		left, right := list.Items[i].TombstonedAt, list.Items[j].TombstonedAt
		switch {
		case left == nil && right == nil:
			return list.Items[i].SourceKey < list.Items[j].SourceKey
		case left == nil:
			return false
		case right == nil:
			return true
		case left.Equal(*right):
			return list.Items[i].SourceKey < list.Items[j].SourceKey
		}
		return left.After(*right)
	})
	return list, nil
}
