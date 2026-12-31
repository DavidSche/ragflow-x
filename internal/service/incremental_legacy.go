package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Adopting pre-ledger revisions (doc/develop/419 row 19).
//
// A dataset that predates the ledger can hold several engine documents for one source
// name and a single ledger row pointing at the newest of them: `易用性验收-PostgreSQL` had
// six (`name.md`, `name(1).md` … `name(5).md`) with one row on the newest. The name rule
// (incremental_names.go) can only name documents the ledger has a row for, so the served
// revision's canonical name stayed held by a document nothing here could move —
// `canonicalNameHolder` reported it and refused, forever, because refusing is the only
// honest answer to "rename this document onto a name another document wears".
//
// Two ways out exist. Deleting the duplicates is the engine's business, not this product's
// — they are the data owner's bytes, and nothing here has weighed them. The other is to
// record them: a document whose bytes are byte-identical to a revision this source already
// recorded is that revision's *content*, kept under another name. Adopting it as a `legacy`
// ledger row is what makes the name rule total again: the row is a retired revision, the
// rule archives it as `name (legacy).ext`, and the served revision gets the canonical name
// on the same pass.
//
// The evidence is the content hash and nothing weaker. A name that looks like a duplicate
// is a suggestion (`legacyNameStem`), a matching engine `size` is a cheap filter, and the
// verdict is `sha256(downloaded bytes) == row.content_sha256`. Name similarity alone would
// adopt a *different* document that happens to be called like a source — and then the
// ledger would claim content it never saw, while the archive rename would move a document
// whose bytes nobody checked.
//
// What adoption deliberately does not do: delete, disable, or re-parse the engine document.
// Its chunks stay searchable exactly as they were (the row says `replaced`, not
// `deleted`), so a dataset that adopts keeps the duplicate hits it already had. Turning
// those off is a different decision with a different observable consequence (an answer
// stops being findable), and it is not made here.
const (
	// legacyAdoptionDownloadBudget bounds how many documents one dataset may download in
	// one pass. The cost of a candidate that *fails* is paid every pass, so the budget is
	// what keeps a dataset full of near-miss names from turning a five-minute window into a
	// file transfer loop. Candidates are visited in name order, so the front of the queue is
	// stable and every adoption removes one from it: a dataset beyond the budget adopts over
	// the next windows instead of starving behind whichever name sorts first.
	legacyAdoptionDownloadBudget = 64

	legacyVerdictAdopted  = "adopted"
	legacyVerdictWouldAct = "would-adopt"
	legacyVerdictRefused  = "no-evidence"
)

// LegacyRevisionAdoption is one engine document with no ledger row, the evidence found (or
// not), and what was done about it. It is the report *and* the record: the CLI prints it,
// the audit counts it, and a test asserts on it instead of on a log line.
type LegacyRevisionAdoption struct {
	TenantID         string
	DatasetID        string
	SourceKey        string
	EngineDocumentID string
	EngineName       string
	EngineSize       int64
	// Revision is the ledger revision the row was (or would be) written at: negative, so
	// it sorts before every revision this source produced through ingestion.
	Revision int64
	// MatchedRevision is the ledger row whose `content_sha256` the engine document's bytes
	// reproduce — the whole evidence for the adoption.
	MatchedRevision int64
	ContentSHA256   string
	// Name is the ledger name the adopted row carries: the source's own name, not the
	// engine's `name(3).md`.
	Name    string
	Verdict string
	Reason  string
}

// legacyAdoptionReport is one dataset's pass.
type legacyAdoptionReport struct {
	candidates int
	adopted    int
	refused    int
	downloads  int
	// added are the rows this pass wrote, so the caller's reconcile sees them without
	// re-reading the ledger.
	added  []*model.IncrementalLedger
	rows   []LegacyRevisionAdoption
	errors []error
}

// adoptLegacyRevisions records the engine documents of one dataset that the ledger has no
// row for, when their bytes reproduce a revision it already has.
//
// `apply` is false for a report: the same evidence is gathered (the download and the hash
// are the evidence, so a report that skipped them would be an opinion), and nothing is
// written.
func (s *Service) adoptLegacyRevisions(
	ctx context.Context, link *model.DatasetLink, rows []*model.IncrementalLedger,
	documents []ragflow.Document, apply bool,
) legacyAdoptionReport {
	var report legacyAdoptionReport
	if link == nil || len(documents) == 0 || len(rows) == 0 {
		// No ledger rows at all means the dataset predates the ledger entirely: there is
		// no source name and no content hash to adopt *into*, and inventing a source key
		// for it would be this product describing a dataset it never ingested.
		return report
	}
	docByID := make(map[string]ragflow.Document, len(documents))
	for _, document := range documents {
		docByID[document.ID] = document
	}
	recorded := make(map[string]bool, len(rows))
	rowsOfSource := make(map[string][]*model.IncrementalLedger, len(rows))
	nameOwners := make(map[string][]string, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		recorded[row.RAGFlowDocumentID] = true
		rowsOfSource[row.SourceKey] = append(rowsOfSource[row.SourceKey], row)
		stem := legacyNameStem(row.Name)
		if stem == "" {
			continue
		}
		if owners := nameOwners[stem]; !containsString(owners, row.SourceKey) {
			nameOwners[stem] = append(owners, row.SourceKey)
		}
	}
	candidates := make([]ragflow.Document, 0, len(documents))
	for _, document := range documents {
		if document.ID == "" || recorded[document.ID] {
			continue
		}
		if len(nameOwners[legacyNameStem(document.Name)]) == 0 {
			// The name is not one the ledger knows. That is not a near miss to be
			// widened later: adoption has to know *which* source the document belongs
			// to, and the source's name is the only thing the engine tells us.
			continue
		}
		candidates = append(candidates, document)
	}
	report.candidates = len(candidates)
	if len(candidates) == 0 {
		return report
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Name != candidates[j].Name {
			return candidates[i].Name < candidates[j].Name
		}
		return candidates[i].ID < candidates[j].ID
	})
	for _, document := range candidates {
		if report.downloads >= legacyAdoptionDownloadBudget {
			break
		}
		sources := append([]string(nil), nameOwners[legacyNameStem(document.Name)]...)
		sort.Strings(sources)
		plausible := false
		for _, sourceKey := range sources {
			if legacySizeCouldMatch(document, rowsOfSource[sourceKey], docByID) {
				plausible = true
				break
			}
		}
		if !plausible {
			report.refused++
			report.rows = append(report.rows, LegacyRevisionAdoption{
				TenantID: link.TenantID, DatasetID: link.ID, EngineDocumentID: document.ID,
				EngineName: document.Name, EngineSize: document.Size,
				Verdict: legacyVerdictRefused,
				Reason:  "no recorded revision of this source has this size",
			})
			continue
		}
		content, err := s.RAGFlow.DownloadDocument(ctx, link.RAGFlowDatasetID, document.ID)
		report.downloads++
		if err != nil {
			report.errors = append(report.errors, fmt.Errorf(
				"legacy adoption: download %s (%q) failed: %w", document.ID, document.Name, err))
			continue
		}
		sum := sha256.Sum256(content)
		contentHash := hex.EncodeToString(sum[:])
		evidence, sourceKey := legacyEvidence(contentHash, sources, rowsOfSource)
		if evidence == nil {
			report.refused++
			report.rows = append(report.rows, LegacyRevisionAdoption{
				TenantID: link.TenantID, DatasetID: link.ID, EngineDocumentID: document.ID,
				EngineName: document.Name, EngineSize: document.Size,
				ContentSHA256: contentHash,
				Verdict:       legacyVerdictRefused,
				Reason:        "the bytes match no revision this source recorded",
			})
			continue
		}
		revision := legacyNextRevision(rowsOfSource[sourceKey])
		adoption := LegacyRevisionAdoption{
			TenantID: link.TenantID, DatasetID: link.ID, SourceKey: sourceKey,
			EngineDocumentID: document.ID, EngineName: document.Name, EngineSize: document.Size,
			Revision: revision, MatchedRevision: evidence.Revision,
			ContentSHA256: contentHash, Name: evidence.Name,
		}
		if !apply {
			adoption.Verdict = legacyVerdictWouldAct
			report.rows = append(report.rows, adoption)
			report.adopted++
			continue
		}
		ledger := &model.IncrementalLedger{
			ID: id.New(), TenantID: link.TenantID, DatasetID: link.ID, SourceKey: sourceKey,
			Revision: revision, Name: evidence.Name, ContentSHA256: evidence.ContentSHA256,
			// The parse policy, embedding and mapping tag are the ones the matching
			// revision was rendered under: the bytes are identical, so this is the only
			// statement available, and it is descriptive rather than load-bearing —
			// `isUnchangedRevision` compares an *upload* against the newest row of the
			// source, which is never a legacy row (they sit at negative revisions).
			ParserPolicyHash:  evidence.ParserPolicyHash,
			EmbeddingRef:      evidence.EmbeddingRef,
			MappingTag:        evidence.MappingTag,
			RAGFlowDocumentID: document.ID,
			State:             model.IncrementalStateReplaced,
			Legacy:            true,
		}
		now := time.Now().UTC()
		ledger.LastSeenAt = &now
		if err := s.Store.CreateIncrementalLedger(ctx, ledger); err != nil {
			// A concurrent pass adopting the same document is the expected conflict, and
			// the next pass reads it back as `recorded`. Reported, not failed: the rest of
			// the dataset's candidates still have their evidence.
			report.errors = append(report.errors, fmt.Errorf(
				"legacy adoption: record %s for source %q failed: %w", document.ID, sourceKey, err))
			continue
		}
		adoption.Verdict = legacyVerdictAdopted
		report.rows = append(report.rows, adoption)
		report.adopted++
		report.added = append(report.added, ledger)
		rowsOfSource[sourceKey] = append(rowsOfSource[sourceKey], ledger)
		recorded[document.ID] = true
	}
	return report
}

// legacyEvidence finds the ledger row whose recorded content hash the downloaded bytes
// reproduce. Newest first, so a source whose revisions converged on the same bytes is
// attributed to the latest one it produced.
func legacyEvidence(
	contentHash string, sources []string, rowsOfSource map[string][]*model.IncrementalLedger,
) (*model.IncrementalLedger, string) {
	for _, sourceKey := range sources {
		candidates := make([]*model.IncrementalLedger, 0, len(rowsOfSource[sourceKey]))
		for _, row := range rowsOfSource[sourceKey] {
			if row == nil || row.Revision < 1 || strings.TrimSpace(row.ContentSHA256) == "" {
				// A revision below 1 was not produced by ingestion (it is another
				// adoption, or nothing), so it cannot be the evidence a document's
				// content reproduces — pointing one legacy row at another would make
				// the second's hash a copy of a copy.
				continue
			}
			candidates = append(candidates, row)
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			return candidates[i].Revision > candidates[j].Revision
		})
		for _, row := range candidates {
			if strings.EqualFold(row.ContentSHA256, contentHash) {
				return row, sourceKey
			}
		}
	}
	return nil, ""
}

// legacySizeCouldMatch is the cheap half of the evidence: two documents with the same bytes
// have the same length, so a length that matches none of the source's recorded engine
// documents cannot be one of them. When the recorded engine documents are gone (purged) the
// sizes are unknown and the document is worth the download.
func legacySizeCouldMatch(
	document ragflow.Document, rows []*model.IncrementalLedger, docByID map[string]ragflow.Document,
) bool {
	known := false
	for _, row := range rows {
		if row == nil || row.Revision < 1 {
			continue
		}
		if served, ok := docByID[row.RAGFlowDocumentID]; ok {
			known = true
			if served.Size == document.Size {
				return true
			}
		}
	}
	return !known
}

// legacyNextRevision is the revision an adopted row takes: one below the lowest this source
// already has, which starts at -1.
//
// Negative rather than 0 because a source can hold several legacy duplicates of one name
// (`name.md`, `name(1).md`, …) and (tenant, dataset, source_key, revision) is unique — the
// second adoption would collide. Below every ingested revision also keeps two readers
// right without teaching them about `legacy`: `MAX(revision)` still answers "the served
// revision", and `NextIncrementalRevision` still counts upward.
func legacyNextRevision(rows []*model.IncrementalLedger) int64 {
	next := int64(-1)
	for _, row := range rows {
		if row != nil && row.Revision <= next {
			next = row.Revision - 1
		}
	}
	return next
}

// legacyNameStem reduces a name to what the engine's duplicate suffix does not change:
// the name without its extension, without trailing `(N)` copies and without the `(src …)`
// discriminator this product itself adds to a qualified canonical name (datasetNameSpace).
//
// It is a *suggestion* — which source to ask about — never the evidence (see the file
// comment). Stripping the discriminator is what lets an archive name match: the served
// revision is `name (src 5ed1068f).md` (or the path-aware `name (src <conn8>-<hash8>).md`)
// while its pre-ledger duplicates are `name(1).md`.
var legacyDuplicateSuffix = regexp.MustCompile(`(?i)(?:\s*\(\d+\)|\s*\(src [0-9a-f]{1,64}(?:-[0-9a-f]{1,64})?\))$`)

func legacyNameStem(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	stem := strings.TrimSuffix(name, path.Ext(name))
	for {
		trimmed := legacyDuplicateSuffix.ReplaceAllString(stem, "")
		if trimmed == "" || trimmed == stem {
			break
		}
		stem = trimmed
	}
	return stem
}

// AdoptLegacyRevisions gathers (and, with apply, records) the pre-ledger revisions of the
// named datasets, or of every linked dataset when the list is empty. It is the operator's
// side of this file: one dataset's pass is what the converge audit runs.
func (s *Service) AdoptLegacyRevisions(
	ctx context.Context, tenantID string, datasetIDs []string, apply bool,
) ([]LegacyRevisionAdoption, error) {
	links, err := s.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenantID})
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]bool, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		if trimmed := strings.TrimSpace(datasetID); trimmed != "" {
			wanted[trimmed] = true
		}
	}
	var out []LegacyRevisionAdoption
	var failures []error
	matched := 0
	for index := range links {
		link := &links[index]
		if len(wanted) > 0 && !wanted[link.ID] {
			continue
		}
		if strings.TrimSpace(link.RAGFlowDatasetID) == "" {
			continue
		}
		matched++
		documents, err := s.RAGFlow.ListDocuments(ctx, link.RAGFlowDatasetID)
		if err != nil {
			failures = append(failures, fmt.Errorf("legacy adoption: list %s: %w", link.ID, err))
			continue
		}
		rows, err := s.Store.ListIncrementalLedger(ctx, link.TenantID, link.ID)
		if err != nil {
			failures = append(failures, fmt.Errorf("legacy adoption: read ledger of %s: %w", link.ID, err))
			continue
		}
		rowPointers := make([]*model.IncrementalLedger, 0, len(rows))
		for rowIndex := range rows {
			rowPointers = append(rowPointers, &rows[rowIndex])
		}
		report := s.adoptLegacyRevisions(ctx, link, rowPointers, documents, apply)
		out = append(out, report.rows...)
		failures = append(failures, report.errors...)
		if report.candidates > 0 {
			logger.Info("legacy revision adoption", "dataset_id", link.ID, "tenant_id", link.TenantID,
				"candidates", report.candidates, "adopted", report.adopted,
				"refused", report.refused, "downloads", report.downloads)
		}
	}
	if len(wanted) > 0 && matched == 0 {
		return out, fmt.Errorf("legacy adoption: none of the given dataset ids is a linked dataset of this workspace")
	}
	return out, joinErrors(failures)
}

// joinErrors keeps the report usable when several datasets failed: the caller prints what
// it got and the error names the rest, instead of the first failure hiding every reading.
func joinErrors(failures []error) error {
	switch len(failures) {
	case 0:
		return nil
	case 1:
		return failures[0]
	}
	return fmt.Errorf("%w (and %d more)", failures[0], len(failures)-1)
}
