package service

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// P1c slice 1: computing and storing the diff (doc/306 §8.3, §8.4).
//
// The gate in P1b answers "may this revision go online". This file answers the
// question the approver asks next: "what changed". It runs on the same revision,
// stores its answer on the same row, and — this is the part that costs something —
// lets the approval path refuse when the answer is `unavailable`.
//
// Three cost/ honesty trade-offs are made here on purpose:
//
//   - A publish *request* never fails because the engine could not be read. The
//     gate's job is to record what the caller asked for; turning an unreadable
//     engine into a 502 on the request would lose the request. The failure is
//     stored as `diff.unavailable` and it is the *approval* that refuses, because
//     that is the moment a human would otherwise act blind.
//   - Both sides must be read completely. A short read cannot be turned into
//     counts: every chunk we did not see would be counted as removed.
//   - Chunk ids are not used for alignment (RAGFlow regenerates them on re-parse);
//     content is. See `model.ComputeDocumentChunkDiff`.

const (
	// documentDiffChunkPageSize is the provider's maximum page (http.go clamps to
	// 100). Asking for less would double the round trips for no benefit.
	documentDiffChunkPageSize = 100
	// documentDiffMaxChunks bounds one side of a comparison. It is not a silent
	// truncation: exceeding it makes the diff `unavailable`, because a partial side
	// would report the unread remainder as deletions.
	documentDiffMaxChunks = 2000
)

var (
	errDocumentDiffIncomplete = fmt.Errorf("chunk listing ended before every chunk was read")
	errDocumentDiffTooLarge   = fmt.Errorf("chunk listing exceeded %d chunks", documentDiffMaxChunks)
)

// documentDiffReasonLimit keeps `reason` readable in a queue row. The engine error
// itself is logged by the provider; the stored reason only has to say which side
// failed and why in one line.
const documentDiffReasonLimit = 300

// documentDiffBaseline returns the revision this publish would replace, i.e. the
// document's currently active revision. Excluding the revision itself matters for
// the restore path, where the target *is* the active row after a transition.
func (s *Service) documentDiffBaseline(ctx context.Context, tenantID, logicalDocumentID, currentVersionID string) (*model.DocumentVersion, error) {
	active, err := s.Store.GetActiveDocumentVersion(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, err
	}
	if active != nil && active.ID == currentVersionID {
		return nil, nil
	}
	return active, nil
}

// documentChunkSnapshots reads one document's *complete* chunk set.
//
// The provider contract is per-document (`GET /datasets/{d}/documents/{doc}/chunks`),
// but the in-memory mock pages the dataset and filters afterwards, so a page can
// legitimately come back shorter than `total` while more pages exist. The loop
// therefore stops on an empty page or on a page shorter than the page size, and
// compares what it collected with the provider's total to prove completeness.
func (s *Service) documentChunkSnapshots(ctx context.Context, engineDatasetID, documentID string) ([]model.DocumentChunk, error) {
	chunks := make([]model.DocumentChunk, 0)
	var seen int64
	for page := 1; ; page++ {
		items, total, err := s.RAGFlow.ListDocumentChunks(ctx, engineDatasetID, documentID, page, documentDiffChunkPageSize)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			break
		}
		for _, item := range items {
			// Empty DocumentID is the legacy envelope (no field); those rows belong to
			// the document the URL named.
			if item.DocumentID != "" && item.DocumentID != documentID {
				continue
			}
			content := item.Content
			if content == "" {
				content = item.ContentWithWeight
			}
			chunks = append(chunks, model.DocumentChunk{
				ID:         firstNonEmpty(item.ID, item.ChunkID),
				Content:    content,
				HasLocator: item.HasLocator(),
			})
			if len(chunks) > documentDiffMaxChunks {
				return nil, errDocumentDiffTooLarge
			}
		}
		seen = total
		if len(items) < documentDiffChunkPageSize {
			break
		}
		if seen > 0 && int64(page)*documentDiffChunkPageSize >= seen {
			break
		}
	}
	if seen > 0 && int64(len(chunks)) < seen {
		// The provider said there are more chunks than the pages produced. Reporting
		// counts from this side would classify every unread chunk as deleted.
		return nil, fmt.Errorf("%w: read %d of %d", errDocumentDiffIncomplete, len(chunks), seen)
	}
	return chunks, nil
}

// buildDocumentDiffSummary reads both revisions and returns the summary that will
// be stored. Engine failures become `unavailable` — never an empty `computed`.
func (s *Service) buildDocumentDiffSummary(
	ctx context.Context,
	engineDatasetID string,
	previous, version *model.DocumentVersion,
	now time.Time,
) *model.DocumentDiffSummary {
	summary := &model.DocumentDiffSummary{
		Status:       model.DocumentDiffNoPrevious,
		NewVersionID: version.ID,
		NewVersion:   version.Version,
		ComputedAt:   now.UTC().Format(time.RFC3339),
	}
	if previous != nil {
		summary.PreviousVersionID = previous.ID
		summary.PreviousVersion = previous.Version
		previousChunks, err := s.documentChunkSnapshots(ctx, engineDatasetID, previous.RAGFlowDocumentID)
		if err != nil {
			return unavailableDocumentDiff(summary, "previous revision", err)
		}
		currentChunks, err := s.documentChunkSnapshots(ctx, engineDatasetID, version.RAGFlowDocumentID)
		if err != nil {
			return unavailableDocumentDiff(summary, "this revision", err)
		}
		summary.Status = model.DocumentDiffComputed
		summary.Chunks = model.ComputeDocumentChunkDiff(previousChunks, currentChunks)
		// §8.3's third layer: the fields the two rows recorded differently. It is
		// computed from the rows, not from the engine, so it is available on every
		// `computed` diff — including the ones whose chunk read happened to fail,
		// except that a failed read makes the whole summary `unavailable` and the
		// fields are dropped with it. That is deliberate: a field diff published
		// beside "the content could not be compared" would be read as evidence that
		// the content *was* compared.
		summary.Fields = model.ComputeDocumentFieldDiff(previous, version)
		// §8.3's row layer + §8.4's structured/schema checks: read the two stored row
		// planes by content hash. It runs after the chunk comparison because it is
		// independent of it — a chunk read that fails still leaves a table's row counts
		// knowable — but it lives inside the `computed` branch because that is the only
		// branch with two revisions to compare.
		s.documentDiffRowLayers(ctx, summary, previous, version)
		return summary
	}
	// The first revision of a document has nothing to compare against. Reporting
	// `no_previous` instead of "0 added" keeps "there was nothing" apart from "the
	// content is empty", which is a parse failure (§8.4 解析完整性).
	currentChunks, err := s.documentChunkSnapshots(ctx, engineDatasetID, version.RAGFlowDocumentID)
	if err != nil {
		return unavailableDocumentDiff(summary, "this revision", err)
	}
	summary.Chunks.Current = len(currentChunks)
	// Counted on this path too: the gate's 「无空 chunk」 check reads the same
	// field, and leaving it at zero would let a first revision full of blank
	// chunks pass as clean.
	summary.Chunks.Empty = model.CountEmptyChunks(currentChunks)
	// Same reason, for the two checks that slice 3 added: `Locatable/Unlocatable`
	// answer 引用完整性 and `Injections` answers 提示注入. A first revision is not a
	// revision without evidence — it is a revision with nothing on the other side of
	// the comparison — so the current side is counted here exactly as
	// `ComputeDocumentChunkDiff` counts it.
	summary.Chunks.Locatable, summary.Chunks.Unlocatable = model.CountLocators(currentChunks)
	summary.Chunks.Injections, summary.Chunks.InjectionMarker = model.CountInstructionOverrides(currentChunks)
	// The current side's row plane on a first revision: `structured_integrity` is
	// measurable (ragged rows are a property of one table), `schema_compat` is not (there
	// is no earlier column set). Both rows are still filled in, so the gate can say which
	// of the two it looked at.
	s.documentDiffRowLayers(ctx, summary, nil, version)
	return summary
}

func unavailableDocumentDiff(summary *model.DocumentDiffSummary, side string, err error) *model.DocumentDiffSummary {
	reason := fmt.Sprintf("could not read %s chunks: %v", side, err)
	if len(reason) > documentDiffReasonLimit {
		reason = reason[:documentDiffReasonLimit]
	}
	return &model.DocumentDiffSummary{
		Status:            model.DocumentDiffUnavailable,
		Reason:            reason,
		PreviousVersionID: summary.PreviousVersionID,
		PreviousVersion:   summary.PreviousVersion,
		NewVersionID:      summary.NewVersionID,
		NewVersion:        summary.NewVersion,
		ComputedAt:        summary.ComputedAt,
	}
}

// recordDocumentDiff stores the summary on the revision row.
//
// It writes through `UpdateDocumentVersion`, which persists the whole row. That is
// the same writer the publish commit uses, so a diff cannot be stored against a
// revision row that moved: the later write wins, and both carry the same identity
// (`NewVersionID`) that the approval path checks before trusting the summary.
func (s *Service) recordDocumentDiff(ctx context.Context, version *model.DocumentVersion, summary *model.DocumentDiffSummary) error {
	encoded, err := json.Marshal(summary)
	if err != nil {
		return fmt.Errorf("encode document diff: %w", err)
	}
	version.DiffSummaryJSON = string(encoded)
	version.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpdateDocumentVersion(ctx, version); err != nil {
		return fmt.Errorf("store document diff: %w", err)
	}
	return nil
}

// refreshDocumentDiff computes and stores the diff, returning it. A database error
// is returned; an engine error is not (it is encoded in the summary).
func (s *Service) refreshDocumentDiff(
	ctx context.Context,
	engineDatasetID string,
	previous, version *model.DocumentVersion,
	now time.Time,
) (*model.DocumentDiffSummary, error) {
	summary := s.buildDocumentDiffSummary(ctx, engineDatasetID, previous, version, now)
	if err := s.recordDocumentDiff(ctx, version, summary); err != nil {
		return nil, err
	}
	return summary, nil
}

// approvalDocumentDiff recomputes the diff at the moment of the decision.
//
// It deliberately does not reuse the summary stored by the publish request, and the
// reason is worth writing down: a RAGFlow document can be re-parsed (or re-uploaded)
// under the same version id, so a summary computed minutes ago may describe chunk
// content that no longer exists. The stored summary is a *preview* for the panel;
// the decision needs evidence about the content that is there now. Two chunk reads
// are cheap next to an approval granted against stale evidence, and the fresh
// summary overwrites the preview, so the active revision ends up carrying the diff
// the approver actually acted on.
func (s *Service) approvalDocumentDiff(
	ctx context.Context,
	engineDatasetID string,
	previous, version *model.DocumentVersion,
	now time.Time,
) (*model.DocumentDiffSummary, error) {
	return s.refreshDocumentDiff(ctx, engineDatasetID, previous, version, now)
}

// refuseApprovalWithoutDiff is the message used when the chunk sets cannot be
// compared. It reuses `CodePublishIntentNotOpen` (41195) because the caller's only
// honest next action is the same one that code already names — get a fresh row —
// and because inventing a fourth publish code for "evidence missing" would put a
// business code in the contract that no other reader understands.
func refuseApprovalWithoutDiff(summary *model.DocumentDiffSummary) error {
	reason := "the revision's diff could not be computed"
	if summary != nil && summary.Reason != "" {
		reason = summary.Reason
	}
	return httperr.New(409, httperr.CodePublishIntentNotOpen,
		"cannot approve without a diff of what changed: "+reason+"; fix the engine read and request the publish again")
}
