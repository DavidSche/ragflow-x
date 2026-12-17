package service

// Name drift: the ledger already knows what every source's documents should be called
// (incremental_names.go), and `name_checked_at` says when that was last checked. What
// neither of those can see is a name that *was* right and then changed behind the
// ledger's back — someone renaming a document in the engine's own UI, or a second
// client uploading the same file and letting the engine append `(1)`. That row is
// settled, stamped, and invisible to all four converge signals: the only thing that
// would ever notice is the fifteen-minute full sweep (doc/develop/419 row 20 fixes the
// other half — "never checked at all").
//
// The audit closes it with the cheapest evidence there is: the engine's own listing,
// one call per dataset, compared against the naming rule the reconcile already uses.
// Two properties keep it from becoming the cost the narrowed pass was introduced to
// remove (doc/409 T25):
//
//   - **one window per tenant, and a full pass counts as an audit.** A full sweep walks
//     every dataset and reconciles every settled source's names, so it restarts the
//     audit's window: auditing a dataset that was just walked would be the same listing
//     twice. The window is per tenant for the reason the full sweep's is
//     (tasks.go#convergeFullSweepDue): a shared stamp makes it a prize one tenant wins.
//   - **every dataset, once per window.** There is deliberately no per-window budget: a
//     budget turns "how long may a drift live" into ⌈datasets/budget⌉ windows, which is
//     the same prize arithmetic the full sweep's shared stamp produced — and on the test
//     bench (44 datasets, budget 20) it would have made the audit's bound three windows,
//     i.e. the fifteen minutes it exists to beat. The knob that bounds this cost is the
//     window, and the cost it bounds is statable: one listing per dataset per window.
//
// The audit never writes a name itself: it hands a drifted source to
// reconcileIncrementalRevisionNames, so there is exactly one rename path in the code
// base. It *does* stamp: the column means "when this pass last looked at the names", and
// the audit looked.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

const (
	// convergeNameAuditDefaultWindow is how often a tenant's names are re-read from the
	// engine. Five minutes is the compromise between "a rename is visible in the next
	// operations review" and "one listing per dataset per pass", which is exactly what
	// doc/409 T25 removed: a dataset whose names were changed outside the system is a
	// cosmetic defect, not a data one, and one window of staleness is far below the
	// period at which an operator would notice and report it anyway.
	convergeNameAuditDefaultWindow = 5 * time.Minute
)

// servedRevision is the revision a source serves and whether the engine still wears the
// names the rule gives it.
type servedRevision struct {
	row     *model.IncrementalLedger
	drifted bool
}

// incrementalServedRevisions groups a dataset's ledger rows by source and answers, for
// every served revision, whether the engine's names still match the naming rule.
//
// The comparison is the *plan* (incrementalRevisionNamePlan) rather than the ledger rows
// one by one: archived names are derived, so a rule with two implementations would drift
// — the audit would call a name correct that the reconcile is about to change. The
// canonical name comes from the dataset's name space (datasetNameSpace) for the same
// reason: whether this source wears a discriminator is a fact about the whole dataset, not
// about this source's rows.
//
// Sources that have to qualify their name come first, so a name that has to be freed is
// freed before the source that wants it asks for it — otherwise the bare-name claimant is
// refused once per window instead of converging in the pass that moved the other.
//
// Documents the engine no longer has are skipped here as they are there: their absence is
// the settle's finding, not a name.
func incrementalServedRevisions(rows []model.IncrementalLedger, docByID map[string]ragflow.Document) []servedRevision {
	if len(rows) == 0 {
		return nil
	}
	pointers := make([]*model.IncrementalLedger, 0, len(rows))
	bySource := make(map[string][]*model.IncrementalLedger, len(rows))
	order := make([]string, 0, len(rows))
	for index := range rows {
		row := &rows[index]
		pointers = append(pointers, row)
		if _, grouped := bySource[row.SourceKey]; !grouped {
			order = append(order, row.SourceKey)
		}
		bySource[row.SourceKey] = append(bySource[row.SourceKey], row)
	}
	space := newDatasetNameSpace(pointers)
	// servedName is the ledger name of the revision this source serves, blank when it serves
	// none — the name space only needs it to answer "who else claims this".
	servedName := func(sourceKey string) string {
		for _, row := range bySource[sourceKey] {
			if row.State == model.IncrementalStateActive {
				return row.Name
			}
		}
		return ""
	}
	sort.SliceStable(order, func(i, j int) bool {
		return space.suffixed(order[i], servedName(order[i])) && !space.suffixed(order[j], servedName(order[j]))
	})
	out := make([]servedRevision, 0, len(order))
	for _, sourceKey := range order {
		group := bySource[sourceKey]
		canonical := space.canonicalName(sourceKey, servedName(sourceKey))
		for _, row := range group {
			if row.State != model.IncrementalStateActive {
				// A revision in flight is not served and is deliberately unnamed by the
				// rule (a newer revision keeps its engine name until it is published), so
				// there is no name to compare it against.
				continue
			}
			drifted := false
			for _, assignment := range incrementalRevisionNamePlan(canonical, row, group) {
				document, known := docByID[assignment.documentID]
				if !known {
					continue
				}
				if document.Name != assignment.name {
					drifted = true
					break
				}
			}
			out = append(out, servedRevision{row: row, drifted: drifted})
		}
	}
	return out
}

// auditIncrementalRevisionNames re-reads one tenant's engine names and restores any that
// drifted away from the ledger. `walked` is the set of dataset ids this pass scanned:
// their names were just reconciled, so auditing them would be the same work twice.
//
// Failures are reported, not returned as one: a listing that fails costs this dataset one
// window, and the next window retries it.
func (s *Service) auditIncrementalRevisionNames(
	ctx context.Context, tenantID string, links []model.DatasetLink, walked map[string]struct{},
) (nameAuditReport, error) {
	now := time.Now().UTC()
	if !s.convergeNameAuditDue(now, tenantID) {
		return nameAuditReport{}, nil
	}
	candidates := make([]model.DatasetLink, 0, len(links))
	for _, link := range links {
		if _, seen := walked[link.ID]; seen {
			continue
		}
		if strings.TrimSpace(link.RAGFlowDatasetID) == "" {
			// A link whose engine dataset is not resolved yet is the upload path's debt,
			// not a name: there is nothing to list.
			continue
		}
		candidates = append(candidates, link)
	}
	audited, driftedDatasets, driftedSources := 0, 0, 0
	restoredRenames, refusedSources, restoreFailures := 0, 0, 0
	adoptedRows, legacyRefused := 0, 0
	report := nameAuditReport{linkedDatasets: len(links), candidates: len(candidates)}
	var failures []error
	for index := range candidates {
		link := &candidates[index]
		documents, err := s.RAGFlow.ListDocuments(ctx, link.RAGFlowDatasetID)
		if err != nil {
			err = fmt.Errorf("name audit: list documents for dataset %s: %w", link.RAGFlowDatasetID, err)
			logger.Warn("name audit: listing the engine failed", "dataset_id", link.ID, "error", err)
			failures = append(failures, err)
			continue
		}
		rows, err := s.Store.ListIncrementalLedger(ctx, link.TenantID, link.ID)
		if err != nil {
			err = fmt.Errorf("name audit: read ledger for dataset %s: %w", link.ID, err)
			logger.Warn("name audit: reading the ledger failed", "dataset_id", link.ID, "error", err)
			failures = append(failures, err)
			continue
		}
		audited++
		rowPointers := make([]*model.IncrementalLedger, 0, len(rows))
		for rowIndex := range rows {
			rowPointers = append(rowPointers, &rows[rowIndex])
		}
		docByID := make(map[string]ragflow.Document, len(documents))
		for _, document := range documents {
			docByID[document.ID] = document
		}
		// Pre-ledger documents are adopted *before* the drift test, so this same pass both
		// records them and frees the canonical names they were holding: the drift the audit
		// is about to read is the state that adoption just changed, and reading it first
		// would spend a whole window reporting a name that is about to converge
		// (incremental_legacy.go, doc/develop/419 row 19).
		adoption := s.adoptLegacyRevisions(ctx, link, rowPointers, documents, true)
		adoptedRows += adoption.adopted
		legacyRefused += adoption.refused
		failures = append(failures, adoption.errors...)
		// The adopted documents are already in `docByID` (they were candidates *because*
		// no row pointed at them), so only the ledger slice grows: the naming rule reads
		// rows to decide who is archived, and the engine listing it renames through.
		for _, added := range adoption.added {
			rows = append(rows, *added)
			rowPointers = append(rowPointers, added)
		}
		datasetDrifted := 0
		for _, served := range incrementalServedRevisions(rows, docByID) {
			if served.row.ID == "" {
				// A row that was never written cannot be stamped or reconciled.
				continue
			}
			if served.drifted {
				datasetDrifted++
				outcome, nameErr := s.reconcileIncrementalRevisionNames(ctx, link, rowPointers, served.row, docByID)
				// Counted from the outcome, not from "it did not fail": a canonical name held by
				// another document returns no error and changes nothing, and calling that a
				// restore is how a summary line ends up claiming 66 fixes where the engine
				// saw one rename (151, 2026-12-16).
				restoredRenames += outcome.renamed
				if outcome.refused {
					refusedSources++
				}
				if nameErr != nil {
					restoreFailures++
					logger.Warn("name audit: restoring a drifted name failed",
						"dataset_id", link.ID, "source_key", served.row.SourceKey, "error", nameErr)
					failures = append(failures, nameErr)
				}
				continue
			}
			// The audit looked and the engine agrees with the rule: that is a check, so it
			// advances the stamp. Leaving it alone would make `name_checked_at` mean "the
			// scan looked", while this pass also looked — and the column is read by the
			// converge scope as the answer to "has anybody looked lately".
			if stampErr := s.Store.TouchIncrementalLedgerNameChecked(ctx, served.row.ID, now); stampErr != nil {
				failures = append(failures, fmt.Errorf("name audit: stamp %q failed: %w", served.row.Name, stampErr))
			}
		}
		if datasetDrifted > 0 {
			driftedDatasets++
			driftedSources += datasetDrifted
			logger.Info("name audit: the engine's names no longer match the ledger",
				"dataset_id", link.ID, "drifted_sources", datasetDrifted)
		}
	}
	// One line per window, at Info and not Debug: its whole purpose is to make "the names
	// did not converge" and "the audit never ran" different readings in a production log,
	// and production runs at Info. One line per tenant per window is the volume of a
	// heartbeat, not of a leak.
	report.auditedDatasets = audited
	report.driftedDatasets = driftedDatasets
	report.driftedSources = driftedSources
	report.restoredRenames = restoredRenames
	report.refusedSources = refusedSources
	report.restoreFailures = restoreFailures
	report.adoptedLegacy = adoptedRows
	report.refusedLegacy = legacyRefused
	logger.Info("converge name audit", "tenant_id", tenantID,
		"linked_datasets", report.linkedDatasets, "candidates", report.candidates,
		"audited_datasets", report.auditedDatasets,
		"drifted_datasets", report.driftedDatasets, "drifted_sources", report.driftedSources,
		"restored_renames", report.restoredRenames, "refused_sources", report.refusedSources,
		"restore_failures", report.restoreFailures,
		"adopted_legacy", report.adoptedLegacy, "refused_legacy", report.refusedLegacy)
	return report, errors.Join(failures...)
}

// nameAuditReport is the audit's own account, returned as well as logged so a test can
// assert the numbers instead of reading a log line — and so the one number that used to
// lie (a refused restore counted as a restore) is a field with a test on it rather than a
// formatting choice inside a logger call.
type nameAuditReport struct {
	linkedDatasets  int
	candidates      int
	auditedDatasets int
	driftedDatasets int
	driftedSources  int
	restoredRenames int
	refusedSources  int
	restoreFailures int
	// adoptedLegacy counts engine documents this pass recorded as pre-ledger revisions
	// (incremental_legacy.go). It is not a rename, and not a repair of a drift either:
	// it is the ledger growing to describe what the dataset already held.
	adoptedLegacy int
	// refusedLegacy counts documents that looked like a legacy revision and whose bytes
	// did not reproduce any recorded one. Reported separately because it is the number an
	// operator asking "did adoption finish" needs: non-zero means every window will look
	// at those documents again.
	refusedLegacy int
}

// convergeNameAuditDue reports whether this tenant's names are due for a re-read, and
// claims the window when they are.
func (s *Service) convergeNameAuditDue(now time.Time, tenantID string) bool {
	window := s.convergeNameAuditWindow
	if window <= 0 {
		window = convergeNameAuditDefaultWindow
	}
	s.convergeNameAuditMu.Lock()
	defer s.convergeNameAuditMu.Unlock()
	if s.convergeNameAuditedAt == nil {
		s.convergeNameAuditedAt = make(map[string]time.Time)
	}
	if last, ok := s.convergeNameAuditedAt[tenantID]; ok && now.Sub(last) < window {
		return false
	}
	s.convergeNameAuditedAt[tenantID] = now
	return true
}

// claimConvergeNameAudit starts this tenant's audit window without auditing. A full pass
// calls it because walking every dataset already reconciled every settled source's names
// (dataset_incremental.go#syncIncrementalLedgerForDataset): the audit's evidence is that
// same listing, so a dataset walked a second ago must not be listed again for it.
func (s *Service) claimConvergeNameAudit(now time.Time, tenantID string) {
	s.convergeNameAuditMu.Lock()
	defer s.convergeNameAuditMu.Unlock()
	if s.convergeNameAuditedAt == nil {
		s.convergeNameAuditedAt = make(map[string]time.Time)
	}
	s.convergeNameAuditedAt[tenantID] = now
}
