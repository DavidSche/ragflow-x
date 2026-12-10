package service

import (
	"encoding/json"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/keygen"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// This file is doc/340 S4's service side: how one scan turns what it observed into
// the batch it commits, and how the run reports what happened to each object.
//
// The scan does not have its own notion of "success". doc/306 §75 splits a run's
// objects into uploaded / parsing / verified / failed, because "1 success" hides
// the only question an operator has after a run: *how far did each document get?*

// connectorPipelineStats is the four-way split of doc/306 §75.
//
// The four buckets are disjoint and, on purpose, provenance-based rather than
// stage-based: rgx_incremental_ledger cannot tell "parse queued" from "parse
// running", so naming a bucket after an engine state we do not have would be
// inventing a reading. What we do know exactly is who handed the bytes over:
//
//	Uploaded  this run handed a revision to the engine and the ledger still says parsing
//	Parsing   an earlier attempt already handed this exact revision over; this run
//	          declined to re-upload it and will re-examine it next run
//	Verified  the ledger says the revision is active (parsed, chunks verified)
//	Failed    the run could not hand the revision over, or the ledger says the
//	          accepted revision failed to parse
//
// `Uploaded + Parsing + Verified + Failed` covers every object the run attempted
// that was neither unchanged nor an oversize skip (those keep their own counters).
type connectorPipelineStats struct {
	Uploaded int `json:"uploaded"`
	Parsing  int `json:"parsing"`
	Verified int `json:"verified"`
	Failed   int `json:"failed"`
}

// connectorSourceKeyHash is the identity the event head is keyed by. The domain
// prefix keeps a connector source key from ever hashing to the same value as an
// unrelated caller's key.
func connectorSourceKeyHash(sourceKey string) string {
	return keygen.Hash("connector-source:" + sourceKey)
}

// connectorDeliveryKey makes one scan's observation of one revision of one source
// a single delivery, replayable inside that scan and distinct from every other.
//
// ScanID is part of the key on purpose. Doc/306 §④ (the A→B→A defect) is what
// happens when identity is keyed by (source, revision) alone: a source that returns
// to a revision it already had looks like a replay of an already-published event and
// disappears. Keying by delivery keeps "the same delivery, retried" (same scan) apart
// from "the same revision, observed again" (a later scan), which is S5's decision to
// make with knowledge of what was published in between.
func connectorDeliveryKey(scanID, op, sourceKey, revision string) string {
	return keygen.Hash("connector-delivery:" + scanID + "\x00" + op + "\x00" + sourceKey + "\x00" + revision)
}

// connectorChangeEvent builds the event for one observed revision. It never
// decides whether the change is publishable — the ledger does that.
func (s *Service) connectorChangeEvent(
	c *model.Connector, scanID, sourceKey, op, revision string, ledgerRevision *int64, observedAt time.Time,
) repository.AppendChangeEventRequest {
	return repository.AppendChangeEventRequest{
		TenantID:          c.TenantID,
		DatasetID:         c.TargetDatasetID,
		BindingID:         c.SourceOwnershipKey,
		SourceKey:         sourceKey,
		SourceKeyHash:     connectorSourceKeyHash(sourceKey),
		Op:                op,
		ScanID:            scanID,
		SourceChangeID:    revision,
		IdempotencyKey:    connectorDeliveryKey(scanID, op, sourceKey, revision),
		SourceFingerprint: revision,
		LedgerRevision:    ledgerRevision,
		ObservedAt:        observedAt,
		Now:               time.Now().UTC(),
	}
}

// connectorRunDetail is the run row's detail_json. The four pipeline numbers are
// machine-readable and always present: a run with nothing to report still says
// `"verified":0`, which is a fact, rather than omitting the key, which is a gap.
func connectorRunDetail(stats *connectorRunStats) string {
	detail := map[string]any{
		"failures":          stats.Failures,
		"skipped":           stats.SkippedItems,
		"skipped_unchanged": stats.Unchanged,
		"pipeline": map[string]int{
			"uploaded": stats.Pipeline.Uploaded,
			"parsing":  stats.Pipeline.Parsing,
			"verified": stats.Pipeline.Verified,
			"failed":   stats.Pipeline.Failed,
		},
		// The scan block answers "what did this run cost, and did it see the
		// source it claims to have checked". It is always present (a local-folder
		// scan reports pages and rows too), so a panel can read `scan.rows == 0`
		// as "the source was empty" rather than as "this provider forgot".
		"scan": map[string]any{
			"pages":        stats.Scan.Pages,
			"rows":         stats.Scan.Rows,
			"requests":     stats.Scan.Requests,
			"query_ms":     stats.Scan.QueryMillis,
			"throttle_ms":  stats.Scan.ThrottleMillis,
			"soft_deleted": stats.Scan.SoftDeleted,
		},
		// The snapshot verdict is separate from the scan numbers on purpose: the same
		// six numbers describe a run that proved completeness and one that did not, and
		// only this field says which. `""` means the run never reached the gate (it
		// errored earlier), which must not read as `complete`.
		"snapshot_status": stats.SnapshotStatus,
		// The per-table list is empty for a run that never reached a table (it errored
		// on the connection, say) and has exactly one entry for a v1 connector, so a
		// reader can always tell "one table, healthy" from "nothing was scanned".
		"tables": stats.Tables,
	}
	// The re-key block is present only on a run that migrated an identity. Absent is
	// the stronger statement: "this run had no old keys to retire", which a reader can
	// rely on without checking a counter, whereas `null` would be a value that could
	// also be written by a run that failed before the retirement started.
	if stats.Rekey != nil {
		detail["rekey"] = stats.Rekey
	}
	// How wide this run scanned (doc/410 §5.7), written only when it ran wider than
	// one table: a `parallel` block on every run would make the default look like a
	// decision someone took, and its absence then reads as "serial", which is exactly
	// what an absent budget block reads as "nothing was deferred".
	if stats.ParallelTables > 1 {
		detail["parallel"] = map[string]any{"tables": stats.ParallelTables}
	}
	// Why a run is short, when it is short for a reason nobody chose (doc/410 §5.6).
	// Written only when a table was actually deferred: a `budget` block on every run
	// would suggest a limit was hit when nothing was.
	if n := connectorTablesWithStatus(stats.Tables, connectorTableDeferred); n > 0 {
		detail["budget"] = map[string]any{
			"max_docs_per_run": stats.Budget,
			"published":        stats.Added + stats.Changed,
			"deferred_tables":  n,
		}
	}
	encoded, err := json.Marshal(detail)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}
