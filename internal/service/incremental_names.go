package service

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// Revision names: the canonical name belongs to the revision being served (doc/411
// T13, doc/408 §6).
//
// The engine refuses two documents with the same name in one dataset, so the
// uploader's second revision of a source cannot keep the source's name: RAGFlow
// answers `name(1).ext`, the third `name(2).ext`, and the source's name stays on
// the oldest revision forever. Two things break when nobody fixes it:
//
//   - **The name stops being the identity it claims to be.** doc/306 says a
//     document is `postgresql:<db>:id=42.md`; what the engine lists is
//     `...id=42(5).md`, so any operational action that finds a document by name
//     finds an obsolete revision. Measured on 151: 85 of 102 documents in
//     `易用性验收-PostgreSQL` carry a suffix, up to `(5)`.
//   - **Retrieval smells the old names.** A chunk carries `docnm_kwd`/`title_tks`,
//     and the engine rewrites those only on rename, never on re-upload. Left
//     alone, the index answers to both the old and the new spelling of a document
//     that was renamed twice.
//
// The fix is deliberately not "rename at upload time": the target name is held by
// the previous revision until the new one is verified and the old one settled
// (doc/366's release table decides both). So it runs where that has already
// happened — once per source on every scan, next to the settle that retires the
// older revisions — and it is idempotent: a group already wearing its final names
// costs one listing, no engine call.
//
// The naming rule is total, not minimal. Every ledger row of a source gets exactly
// one name: the active revision keeps the canonical name recorded in the ledger,
// and every other revision is archived as `name (rev N).ext`. Archiving the whole
// history rather than only the document that currently blocks the name is what
// makes the invariant checkable ("the names of a source are exactly these") and
// what lets a rollback — which re-enables an archived revision — converge on the
// next scan instead of needing its own naming path.
//
// Failures are the caller's to report, not to fail the scan with: the content is
// already committed, a rename is a debt like the settle's disable, and a permanently
// red scan because a cosmetic rename hit a name owned by something else would hide
// the runs that do work. The caller logs them; the next scan retries.
func (s *Service) reconcileIncrementalRevisionNames(
	ctx context.Context, dataset *model.DatasetLink,
	siblings []*model.IncrementalLedger, current *model.IncrementalLedger,
	docByID map[string]ragflow.Document,
) error {
	if current == nil {
		return nil
	}
	canonical := strings.TrimSpace(current.Name)
	if canonical == "" {
		// A ledger row without a name is a row from before the column was written;
		// there is no name to restore and inventing one would rename a document to
		// something the source never called it.
		return nil
	}
	retired := make([]*model.IncrementalLedger, 0, len(siblings))
	seen := map[string]bool{current.RAGFlowDocumentID: true}
	ledgerDocumentIDs := map[string]bool{}
	for _, row := range append([]*model.IncrementalLedger{current}, siblings...) {
		if row != nil && row.RAGFlowDocumentID != "" {
			ledgerDocumentIDs[row.RAGFlowDocumentID] = true
		}
	}
	for _, sibling := range siblings {
		if sibling.ID == current.ID || seen[sibling.RAGFlowDocumentID] {
			// Two ledger rows can point at one engine document (a resumed upload, a
			// hand-repaired row). Renaming it twice would hand the second row's
			// archive name to a document the first row already named.
			continue
		}
		if sibling.Revision >= current.Revision {
			// A newer ledger row is a revision *in flight*: it is parsing, waiting for
			// review, or failed, and the release table has not decided anything about it
			// yet (doc/366). Archiving it would give a document that is about to be
			// published the name of a retired one; the scan that publishes it renames it
			// to the canonical name instead. The release table is deliberately not
			// consulted for an *older* revision: renaming does not change whether a
			// document is served (its enabled flag does), so this rule is free to be the
			// ledger's alone — which is also what lets a dataset that predates the
			// release table converge on its next scan.
			continue
		}
		seen[sibling.RAGFlowDocumentID] = true
		retired = append(retired, sibling)
	}
	// Oldest first: the document holding the canonical name is normally revision 1,
	// and freeing it must happen before phase 2 asks for it. Ascending order also
	// makes the sequence stable across scans, so a half-finished sweep resumes
	// where it stopped instead of renaming the same documents back and forth.
	sort.SliceStable(retired, func(i, j int) bool { return retired[i].Revision < retired[j].Revision })

	var failures []error
	for _, sibling := range retired {
		document, known := docByID[sibling.RAGFlowDocumentID]
		if !known {
			// The engine no longer has it (deleted by purge or by the removal path);
			// settle has already said so, and there is nothing to rename.
			continue
		}
		wanted := archivedIncrementalRevisionName(canonical, sibling.Revision)
		if document.Name == wanted {
			continue
		}
		if err := s.RAGFlow.RenameDocument(ctx, dataset.RAGFlowDatasetID, sibling.RAGFlowDocumentID, wanted); err != nil {
			failures = append(failures, fmt.Errorf("archive revision %d of %q failed: %w", sibling.Revision, canonical, err))
			continue
		}
		document.Name = wanted
		docByID[sibling.RAGFlowDocumentID] = document
	}
	if document, known := docByID[current.RAGFlowDocumentID]; known && document.Name != canonical {
		if holder, held := canonicalNameHolder(docByID, canonical, ledgerDocumentIDs); held {
			// The name is held by a document that is not this source's served revision
			// and not one of its retired revisions either: a document the ledger has no
			// row for. It exists on 151 in every dataset that predates the ledger —
			// `易用性验收-PostgreSQL` has six documents for one source (`name.md`,
			// `name(1).md` … `name(5).md`) and one ledger row, pointing at the newest.
			// Asking the engine for the name anyway answers `102 duplicated document
			// name`, every scan, forever (19,975 warnings in four hours), because no
			// code path will ever move that holder: phase 1 only renames ledger rows.
			//
			// So it is reported and left alone rather than retried. Retrying cannot
			// converge, and a warning that will never clear trains the reader to ignore
			// the ones that will. Converging this needs the legacy revisions adopted into
			// the ledger — a decision about history, not a rename (doc/develop/419).
			reportOutsideLedgerHolder(dataset.ID, current.SourceKey, canonical, holder)
		} else if err := s.RAGFlow.RenameDocument(ctx, dataset.RAGFlowDatasetID, current.RAGFlowDocumentID, canonical); err != nil {
			failures = append(failures, fmt.Errorf("restore canonical name %q failed: %w", canonical, err))
		}
	}
	return errors.Join(failures...)
}

// A source whose canonical name is held outside the ledger keeps that state until its
// legacy revisions are adopted, so saying it once per scan is the same defect as the
// warning it replaced: 255 lines per pass on 151, 15,000 an hour. It is said once per
// source per holder instead. The map is bounded by the number of (source, holder) pairs
// the process has seen — a fact about the data, not about how long it runs.
var (
	outsideLedgerHolderMu   sync.Mutex
	outsideLedgerHolderSeen = map[string]bool{}
)

// reportOutsideLedgerHolder logs the diagnosis the first time this process sees a given
// source held by a given document, and returns whether it logged.
func reportOutsideLedgerHolder(datasetID, sourceKey, canonical, holderID string) bool {
	key := datasetID + "\x00" + sourceKey + "\x00" + holderID
	outsideLedgerHolderMu.Lock()
	defer outsideLedgerHolderMu.Unlock()
	if outsideLedgerHolderSeen[key] {
		return false
	}
	outsideLedgerHolderSeen[key] = true
	logger.Info("canonical name is held by a document outside the ledger; leaving this source's names as they are",
		"dataset_id", datasetID, "source_key", sourceKey, "canonical", canonical,
		"holder_document_id", holderID)
	return true
}

// canonicalNameHolder answers whether a document that is *not* one of this source's ledger
// rows already wears the canonical name, and which one. Ledger rows are excluded on
// purpose: a sibling that still holds the name is a rename this function may retry (the
// engine arbitrates), while a document no row points at is a holder nothing here can move.
func canonicalNameHolder(docByID map[string]ragflow.Document, canonical string, ledgerDocumentIDs map[string]bool) (string, bool) {
	for id, document := range docByID {
		if ledgerDocumentIDs[id] || document.Name != canonical {
			continue
		}
		return id, true
	}
	return "", false
}

// archivedIncrementalRevisionName is the one name a retired revision wears.
//
// The revision number is in the name because "which version is this" is the only
// question anybody asks of an archived document, and the extension is preserved
// because the engine refuses a rename that changes it. The suffix is stable for a
// given revision, which is what makes the reconcile idempotent and a re-enabled
// revision converge without a second rule.
func archivedIncrementalRevisionName(canonical string, revision int64) string {
	ext := path.Ext(canonical)
	return fmt.Sprintf("%s (rev %d)%s", strings.TrimSuffix(canonical, ext), revision, ext)
}
