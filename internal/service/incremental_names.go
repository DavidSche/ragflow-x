package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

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
// one name: the active revision keeps the canonical name, and every other revision is
// archived as `name (rev N).ext`. Archiving the whole history rather than only the
// document that currently blocks the name is what makes the invariant checkable ("the
// names of a source are exactly these") and what lets a rollback — which re-enables an
// archived revision — converge on the next scan instead of needing its own naming path.
//
// And it is dataset-wide, not per source: the engine's name space is one flat list per
// dataset, while the ledger's uniqueness key carries the source (a connector instance,
// `connector:<id>:<provider key>`), so two sources may legitimately want the same name
// and only one of them can have it — datasetNameSpace decides which, and what the other
// wears instead.
//
// Failures are the caller's to report, not to fail the scan with: the content is
// already committed, a rename is a debt like the settle's disable, and a permanently
// red scan because a cosmetic rename hit a name owned by something else would hide
// the runs that do work. The caller logs them; the next scan retries.
//
// The outcome says what happened rather than what was attempted, because callers report
// it (incremental_name_audit.go#auditIncrementalRevisionNames): "the canonical name is
// held by another document, so this source's names were left alone" is not a restore.
// Measured on 151 the two are wildly different numbers for the same drift — 66 drifted
// sources, 1 rename — and a summary line that adds them up teaches the reader that the
// audit fixes things it never touched.
func (s *Service) reconcileIncrementalRevisionNames(
	ctx context.Context, dataset *model.DatasetLink,
	rows []*model.IncrementalLedger, current *model.IncrementalLedger,
	docByID map[string]ragflow.Document,
) (nameReconcileOutcome, error) {
	var outcome nameReconcileOutcome
	if current == nil {
		return outcome, nil
	}
	// The whole dataset's rows, not this source's, because the canonical name is decided
	// above the source: another source in the same dataset may claim it too
	// (datasetNameSpace).
	group := ledgerRowsOfSource(rows, current)
	space := newDatasetNameSpace(rows)
	canonical := space.canonicalName(current.SourceKey, current.Name)
	plan := incrementalRevisionNamePlan(canonical, current, group)
	if len(plan) == 0 {
		return outcome, nil
	}
	ledgerDocumentIDs := map[string]bool{}
	for _, row := range group {
		if row != nil && row.RAGFlowDocumentID != "" {
			ledgerDocumentIDs[row.RAGFlowDocumentID] = true
		}
	}
	// A canonical name held by another source's ledger row is transient when that source's
	// own canonical name differs: the reconcile that moves the holder frees the name. It is
	// not stamped as checked here, so the dataset stays in the converge scope and the next
	// scan retries once the holder has moved; only an outside-ledger holder (adoption debt,
	// duplicate claim that cannot move) is stamped and reported once.
	allLedgerDocumentIDs := make(map[string]*model.IncrementalLedger, len(rows))
	for _, row := range rows {
		if row != nil && row.RAGFlowDocumentID != "" {
			allLedgerDocumentIDs[row.RAGFlowDocumentID] = row
		}
	}

	var failures []error
	holdByMovingSource := false
	for _, assignment := range plan {
		document, known := docByID[assignment.documentID]
		if !known {
			// The engine no longer has it (deleted by purge or by the removal path);
			// settle has already said so, and there is nothing to rename.
			continue
		}
		if document.Name == assignment.name {
			continue
		}
		if !assignment.canonical {
			if err := s.RAGFlow.RenameDocument(ctx, dataset.RAGFlowDatasetID, assignment.documentID, assignment.name); err != nil {
				failures = append(failures, fmt.Errorf("archive revision %d of %q failed: %w", assignment.revision, canonical, err))
				continue
			}
			outcome.renamed++
			document.Name = assignment.name
			docByID[assignment.documentID] = document
			continue
		}
		if holder, held := canonicalNameHolder(docByID, assignment.name, ledgerDocumentIDs); held {
			outcome.refused = true
			if holderRow, inLedger := allLedgerDocumentIDs[holder]; inLedger && holderRow.SourceKey != current.SourceKey &&
				space.canonicalName(holderRow.SourceKey, holderRow.Name) != assignment.name {
				holdByMovingSource = true
			}
			// The name is held by a document that is not this source's served revision
			// and not one of its retired revisions either. Two kinds of document wear a
			// name like that on 151 (reportCanonicalNameHeld): a document the ledger has
			// no row for — `易用性验收-PostgreSQL` has six documents for one source
			// (`name.md`, `name(1).md` … `name(5).md`) and one ledger row, pointing at
			// the newest — and, before the discriminator existed, another source's served
			// revision (doc/develop/419 row 25).
			//
			// Asking the engine for the name anyway answers `102 duplicated document
			// name`, every scan, forever (19,975 warnings in four hours), because no
			// code path here will ever move that holder: this function only renames the
			// revisions of one source. So it is reported and left alone rather than
			// retried. Retrying cannot converge, and a warning that will never clear
			// trains the reader to ignore the ones that will. The first kind is closed by
			// adopting those documents into the ledger (incremental_legacy.go, doc/develop/419
			// row 19), which turns every one of them into an archived sibling this function can
			// move; what is reported here is what survived adoption.
			reportCanonicalNameHeld(dataset.ID, current.SourceKey, canonical, holder)
		} else if err := s.RAGFlow.RenameDocument(ctx, dataset.RAGFlowDatasetID, assignment.documentID, assignment.name); err != nil {
			failures = append(failures, fmt.Errorf("restore canonical name %q failed: %w", canonical, err))
		} else {
			outcome.renamed++
			document.Name = assignment.name
			docByID[assignment.documentID] = document
		}
	}
	// The attempt is over, whatever came of it: stamping it is what takes a settled
	// dataset back out of the converge scope (doc/develop/419 row 20). Stamped after
	// the renames, not before, so a crash mid-reconcile leaves the debt visible; and
	// stamped even when a rename failed, because "we tried and the engine said no"
	// is the periodic full sweep's retry, not a reason to re-list this dataset on
	// every pass. A source whose canonical name is held outside the ledger is stamped
	// here too: retrying it cannot converge (see the report above).
	if current.ID != "" && !holdByMovingSource {
		// A row without an id was never written (a caller assembling the group in
		// memory); there is nothing to stamp and nothing it could hide from the scope.
		if stampErr := s.Store.TouchIncrementalLedgerNameChecked(ctx, current.ID, time.Now().UTC()); stampErr != nil {
			// Reported, not failed: the names themselves are already reconciled, and a
			// stamp that did not land only costs one extra walk of this dataset next pass.
			failures = append(failures, fmt.Errorf("stamp name check for %q failed: %w", canonical, stampErr))
		}
	}
	return outcome, errors.Join(failures...)
}

// nameReconcileOutcome is what a reconcile did, in the two kinds that mean different
// things to a reader: a rename that happened, and a canonical name that could not even be
// asked for because another document wears it (see canonicalNameHolder). Both leave the
// dataset drifted, but only the first is evidence that the ledger is winning.
type nameReconcileOutcome struct {
	// renamed counts engine renames that succeeded: archive moves and canonical restores
	// alike, because both are the ledger's name winning over the engine's.
	renamed int
	// refused reports that the served revision's canonical name was held by a document
	// this source's revisions do not include, so the restore was not attempted.
	refused bool
}

// revisionNameAssignment is one document's place in the naming rule: which engine
// document wears which name, and whether that name is the source's canonical one.
type revisionNameAssignment struct {
	documentID string
	name       string
	// revision is the ledger revision the assignment belongs to; carried so a failed
	// rename can say which revision it was trying to archive.
	revision int64
	// canonical marks the one assignment that must be freed last and whose name may
	// be held by a document the ledger has no row for (canonicalNameHolder).
	canonical bool
}

// incrementalRevisionNamePlan applies the naming rule to one source and returns it as
// data instead of as a sequence of renames.
//
// Two readers need this rule — the reconcile that executes it, and the audit that
// compares the engine against it (incremental_name_audit.go) — and a rule with two
// implementations drifts: the audit would call a name correct that the reconcile is
// about to change, or the other way round. Returning a plan also pins the order the
// reconcile needs: oldest revision first, the served revision last, so phase 1 frees
// the canonical name before phase 2 asks for it. Ascending order also makes the
// sequence stable across scans, so a half-finished sweep resumes where it stopped
// instead of renaming the same documents back and forth.
//
// The canonical name is passed in rather than read off the row, because the ledger's name
// is only the *start* of the name: within one dataset another source may hold the same one
// (datasetNameSpace), and then this source's served revision wears a discriminator.
//
// An empty plan means "nothing to say": no current revision, or one whose ledger name
// is blank (a row written before the column existed — inventing a name would rename a
// document to something the source never called it).
func incrementalRevisionNamePlan(canonical string, current *model.IncrementalLedger, siblings []*model.IncrementalLedger) []revisionNameAssignment {
	if current == nil {
		return nil
	}
	canonical = strings.TrimSpace(canonical)
	if canonical == "" {
		return nil
	}
	retired := make([]*model.IncrementalLedger, 0, len(siblings))
	seen := map[string]bool{current.RAGFlowDocumentID: true}
	for _, sibling := range siblings {
		if sibling == nil || sibling.ID == current.ID || seen[sibling.RAGFlowDocumentID] {
			// Two ledger rows can point at one engine document (a resumed upload, a
			// hand-repaired row). Naming it twice would hand the second row's archive
			// name to a document the first row already named.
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
	sort.SliceStable(retired, func(i, j int) bool { return retired[i].Revision < retired[j].Revision })
	plan := make([]revisionNameAssignment, 0, len(retired)+1)
	for _, sibling := range retired {
		plan = append(plan, revisionNameAssignment{
			documentID: sibling.RAGFlowDocumentID,
			name:       archivedIncrementalRevisionName(canonical, sibling.Revision),
			revision:   sibling.Revision,
		})
	}
	return append(plan, revisionNameAssignment{
		documentID: current.RAGFlowDocumentID,
		name:       canonical,
		revision:   current.Revision,
		canonical:  true,
	})
}

// datasetNameSpace decides who in a dataset wears a ledger name bare and who has to
// qualify it.
//
// The engine's name space is one flat list per dataset: the second document that asks for
// a name it already has is refused (`102 duplicated document name`), and the uploader
// keeps whatever the engine invented instead (`name(1).ext`). The ledger's uniqueness key
// is (tenant, dataset, source_key) with the connector instance inside the source key, so
// one dataset can hold several connections to the same table, each with its own
// `mysql:rgx_src:id=1` — a supported configuration (a dataset collecting several
// connections), and the reason 65 sources across 9 datasets on 151 were refused their
// canonical name on every window instead of being renamed (doc/develop/419 row 25).
//
// Two properties make this a rule rather than a patch:
//
//   - **Derivable from the ledger alone.** The claimant with the oldest
//     (created_at, source_key) keeps the name verbatim; every other claimant wears
//     `<stem> (src <discriminator>)<ext>`. Both the reconcile and the audit compute it the
//     same way, and neither depends on which row it happened to read first.
//   - **Stable.** A source that is already qualified keeps that name when a third claimant
//     appears, so admitting a new connection does not rename the ones already there. Only
//     losing the bare-name holder renames anything, and then it is one document.
//
// The discriminator is the connector instance id, because that is the thing that actually
// differs; a source that is not a connector has no instance, so it gets the first 8 hex of
// its key's digest. Two claimants whose discriminators collide fall back to where this
// started: the served revision asks for a name another document holds, canonicalNameHolder
// sees it, and it is reported rather than retried.
type datasetNameSpace struct {
	// winner maps a trimmed ledger name to the source_key that may wear it bare.
	winner map[string]string
}

// newDatasetNameSpace reads the claims out of one dataset's ledger rows. A served
// revision claims a name, and so does a revision in flight or waiting for review: its
// engine document already exists and will be served once settled, so deciding the
// winner from active rows alone would depend on the order a scan happened to settle
// them. A retired, failed or removed revision does not claim a name: a retired one is
// archived as `name (rev N).ext`, and the others are not served.
func newDatasetNameSpace(rows []*model.IncrementalLedger) datasetNameSpace {
	type claim struct {
		sourceKey string
		createdAt time.Time
	}
	claims := make(map[string]claim, len(rows))
	for _, row := range rows {
		if row == nil || !incrementalStateClaimsName(row.State) {
			continue
		}
		name := strings.TrimSpace(row.Name)
		if name == "" {
			continue
		}
		held, seen := claims[name]
		if !seen || row.CreatedAt.Before(held.createdAt) ||
			(row.CreatedAt.Equal(held.createdAt) && row.SourceKey < held.sourceKey) {
			claims[name] = claim{sourceKey: row.SourceKey, createdAt: row.CreatedAt}
		}
	}
	space := datasetNameSpace{winner: make(map[string]string, len(claims))}
	for name, held := range claims {
		space.winner[name] = held.sourceKey
	}
	return space
}

// incrementalStateClaimsName reports whether a ledger row still holds a place in its
// dataset's flat name space. `parsing` and `needs_review` rows point at an engine
// document that exists and is expected to be served, so they contend for the name;
// retired, failed and removed rows do not.
func incrementalStateClaimsName(state string) bool {
	switch state {
	case model.IncrementalStateActive, model.IncrementalStateParsing, model.IncrementalStateNeedsReview:
		return true
	default:
		return false
	}
}

// suffixed reports whether this source has to qualify its canonical name, which means
// another claimant of the same ledger name is older.
func (space datasetNameSpace) suffixed(sourceKey, name string) bool {
	winner, claimed := space.winner[strings.TrimSpace(name)]
	return claimed && winner != sourceKey
}

// canonicalName is the name this source's served revision wears: the ledger's name
// verbatim, or the ledger's name qualified with the source's discriminator.
func (space datasetNameSpace) canonicalName(sourceKey, name string) string {
	name = strings.TrimSpace(name)
	if name == "" || !space.suffixed(sourceKey, name) {
		return name
	}
	ext := path.Ext(name)
	return fmt.Sprintf("%s (src %s)%s", strings.TrimSuffix(name, ext), sourceDiscriminator(sourceKey), ext)
}

// sourceDiscriminator is the shortest stable thing that tells two claimants of one ledger
// name apart: the connector instance, since that is what differs when one dataset holds two
// connections to the same table. A source that is not a connector has no instance id, so it
// gets the first 8 hex of its key's digest — stable, and never dependent on load order.
func sourceDiscriminator(sourceKey string) string {
	if rest, isConnector := strings.CutPrefix(sourceKey, "connector:"); isConnector {
		if id, _, found := strings.Cut(rest, ":"); found && id != "" {
			if len(id) > 8 {
				return id[:8]
			}
			return id
		}
	}
	sum := sha256.Sum256([]byte(sourceKey))
	return hex.EncodeToString(sum[:])[:8]
}

// ledgerRowsOfSource is one source's rows out of a dataset's, and always includes the
// current row even when the caller's slice came from somewhere else.
func ledgerRowsOfSource(rows []*model.IncrementalLedger, current *model.IncrementalLedger) []*model.IncrementalLedger {
	out := make([]*model.IncrementalLedger, 0, len(rows))
	included := false
	for _, row := range rows {
		if row == nil || row.SourceKey != current.SourceKey {
			continue
		}
		if row == current || (row.ID != "" && row.ID == current.ID) {
			included = true
		}
		out = append(out, row)
	}
	if !included {
		out = append(out, current)
	}
	return out
}

// A source whose canonical name is held by another document keeps that state until
// somebody moves the holder, so saying it once per scan is the same defect as the warning
// it replaced: 255 lines per pass on 151, 15,000 an hour. It is said once per source per
// holder instead. The map is bounded by the number of (source, holder) pairs the process
// has seen — a fact about the data, not about how long it runs.
//
// Two kinds of holder exist on 151, and the message does not pretend to tell them apart
// because the reconcile only knows this source's rows: a document with no ledger row at
// all (pre-ledger history — doc/develop/419 row 19), and another *source's* served
// revision. The second kind used to be a hole in the naming rule — two sources of one
// dataset claiming `01-travel-policy.md` — and is now handled by giving the later claimant
// a discriminator (datasetNameSpace); what is left here is the case where even that did not
// settle it: the holder's own row was deleted out from under it, or two claimants whose
// discriminators collide. It is still worth saying once, once per (source, holder).
var (
	canonicalNameHeldMu   sync.Mutex
	canonicalNameHeldSeen = map[string]bool{}
)

// reportCanonicalNameHeld logs the diagnosis the first time this process sees a given
// source held by a given document, and returns whether it logged.
func reportCanonicalNameHeld(datasetID, sourceKey, canonical, holderID string) bool {
	key := datasetID + "\x00" + sourceKey + "\x00" + holderID
	canonicalNameHeldMu.Lock()
	defer canonicalNameHeldMu.Unlock()
	if canonicalNameHeldSeen[key] {
		return false
	}
	canonicalNameHeldSeen[key] = true
	logger.Info("canonical name is held by a document outside this source's revisions; leaving its names as they are",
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
//
// A pre-ledger revision (doc/develop/419 row 19) has no version number to print: nobody
// counted it, it is a document that existed before the ledger did. Its place in the archive
// is the adoption ordinal, which is its negative revision with the sign flipped — `(legacy)`
// for the first, `(legacy 2)` for the next — so the name still says which document it is
// while it stops pretending to be a revision this source produced.
func archivedIncrementalRevisionName(canonical string, revision int64) string {
	ext := path.Ext(canonical)
	stem := strings.TrimSuffix(canonical, ext)
	if revision <= 0 {
		ordinal := -revision
		if ordinal <= 1 {
			return stem + " (legacy)" + ext
		}
		return fmt.Sprintf("%s (legacy %d)%s", stem, ordinal, ext)
	}
	return fmt.Sprintf("%s (rev %d)%s", stem, revision, ext)
}
