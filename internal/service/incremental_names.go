package service

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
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
		if err := s.RAGFlow.RenameDocument(ctx, dataset.RAGFlowDatasetID, current.RAGFlowDocumentID, canonical); err != nil {
			failures = append(failures, fmt.Errorf("restore canonical name %q failed: %w", canonical, err))
		}
	}
	return errors.Join(failures...)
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
