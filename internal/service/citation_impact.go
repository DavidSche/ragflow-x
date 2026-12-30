package service

// B-6: the citation half of doc/306 §8.7's impact analysis (doc/374).
//
// §8.7 sketches an impact graph — Source key → LogicalDocument → Revision → {Dataset
// binding, AssistantCatalog, CitationReference} — and asks four questions of it. This file
// answers the one the schema can answer exactly: **which saved answers cited a revision
// that is no longer online**. The other three (golden questions, permissions narrowed
// after the fact, notification fan-out) need data the platform does not record yet and are
// named as not done in §8.7's own terms rather than approximated here.
//
// The shape of the answer follows the rules every read in this codebase follows:
//
//   - **Alignment by stable identity.** Citations are grouped by the engine document id
//     they carried, then mapped to revisions through `ragflow_document_id`. The `revision`
//     column of `rgx_citation_reference` is not used: it is filled by a different writer at
//     answer time and is 0 whenever the ledger row was missing, so a count built on it
//     would silently answer "revision 0" for real revisions (doc/306 §8.3's first rung).
//   - **A survey covers everything or admits it did not.** Revisions are read in one page;
//     if the document has more revisions than one page holds, the answer is
//     `unavailable`/`revision_history_too_long` and every count is zero. Half a survey
//     printed as a whole one is the defect this slice exists to avoid.
//   - **`is_active` is asked of the publish path's own question.** It calls
//     `GetActiveDocumentVersion` — the call the publish and restore paths make — instead of
//     re-deriving `status == "active"`; doc/371 is the standing example of what a second
//     derivation does to two readers of the same table.
//   - **Totals are read, not summed.** The document-level citation/chat/session counts come
//     from one aggregate over the whole id set. Adding the per-revision rows would be
//     wrong for the distinct counters (one session may have cited two revisions) and right
//     for citations, which is exactly the kind of half-correct arithmetic a reader cannot
//     audit. The panel prints `sum(revisions.citations) == totals.citations` as a
//     checkable line instead of asking for trust.
//
// The numbers are counts of citation rows, not of answers: one answer that cited four
// chunks of the same revision is four citations and one session. The panel says so in
// words, because "4 条引用" and "4 个回答" are different facts.

import (
	"context"
	"fmt"
	"sort"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// citationImpactChatLimit bounds the "who cited it" list. The totals never come from this
// list, so the bound cannot make a count wrong — it only decides how many names are shown.
const citationImpactChatLimit = 20

// citationImpactRevisionPage is the page size that makes "one page" mean "the whole
// revision list". It is the repository's own maximum: the pager clamps silently, so asking
// for more would return 200 rows and a larger total, which the check below turns into a
// refusal instead of a truncated survey.
const citationImpactRevisionPage = 200

// InspectLogicalDocumentCitationImpact answers the citation half of §8.7 for one logical
// document. A read failure is an error, not an empty answer: "we could not look" and
// "nothing cited it" must not render the same way.
func (s *Service) InspectLogicalDocumentCitationImpact(
	ctx context.Context, tenantID, logicalDocumentID string,
	actorIDs ...string,
) (*model.CitationImpact, error) {
	document, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID, actorIDs...)
	if err != nil {
		return nil, err
	}
	versions, total, err := s.Store.ListDocumentVersions(ctx, tenantID, document.ID, 1, citationImpactRevisionPage)
	if err != nil {
		return nil, err
	}
	impact := &model.CitationImpact{
		LogicalDocumentID: document.ID,
		DatasetID:         document.DatasetID,
		Status:            model.CitationImpactComputed,
		Revisions:         make([]model.RevisionCitationImpact, 0, len(versions)),
		Chats:             make([]model.ChatCitationImpact, 0),
	}
	if total > int64(len(versions)) {
		impact.Status = model.CitationImpactUnavailable
		impact.Reason = model.CitationImpactReasonRevisionHistoryTooLong
		return impact, nil
	}

	active, err := s.Store.GetActiveDocumentVersion(ctx, tenantID, document.ID)
	if err != nil {
		return nil, err
	}

	engineIDs := make([]string, 0, len(versions))
	for index := range versions {
		if versions[index].RAGFlowDocumentID != "" {
			engineIDs = append(engineIDs, versions[index].RAGFlowDocumentID)
		}
	}
	byDocument := map[string]model.CitationImpactByDocument{}
	if len(engineIDs) > 0 {
		rows, err := s.Store.SumCitationImpactByDocument(ctx, tenantID, engineIDs)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			byDocument[row.RAGFlowDocumentID] = row
		}
		totals, err := s.Store.SumCitationImpactTotals(ctx, tenantID, engineIDs)
		if err != nil {
			return nil, err
		}
		impact.Totals = model.CitationImpactTotals{
			Citations: totals.Citations,
			Chats:     totals.Chats,
			Sessions:  totals.Sessions,
		}
	}

	// Newest revision first, matching the revision timeline the same page renders.
	sort.Slice(versions, func(i, j int) bool { return versions[i].Version > versions[j].Version })
	for index := range versions {
		version := &versions[index]
		row := byDocument[version.RAGFlowDocumentID]
		isActive := active != nil && active.ID == version.ID
		line := model.RevisionCitationImpact{
			VersionID:   version.ID,
			Version:     version.Version,
			Status:      version.Status,
			IsActive:    isActive,
			Citations:   row.Citations,
			Chats:       row.Chats,
			Sessions:    row.Sessions,
			LastCitedAt: row.LastRetrievedAt,
		}
		impact.Revisions = append(impact.Revisions, line)
		// The offline bucket is the finding: citations of a revision that is not the one
		// online now. An answer given last month legitimately cites last month's revision,
		// so this is a count with a name, never a `stale: true` flag.
		if !isActive {
			impact.Offline.Citations += line.Citations
			if line.Citations > 0 {
				impact.Offline.Revisions++
			}
		}
	}

	if len(engineIDs) > 0 {
		// One extra row on purpose: a full page of `limit` cannot tell "exactly 20 chats"
		// from "20 of 300", and saying "truncated" when it is not is its own small lie.
		chats, err := s.Store.SumCitationImpactByChat(ctx, tenantID, engineIDs, citationImpactChatLimit+1)
		if err != nil {
			return nil, err
		}
		if len(chats) > citationImpactChatLimit {
			impact.ChatsTruncated = true
			chats = chats[:citationImpactChatLimit]
		}
		for _, row := range chats {
			if row.ChatID == "" {
				// Citations without a chat are evidence of a request, not of an assistant.
				// They stay in the totals and are deliberately not a row here: a nameless
				// row would be read as "an assistant whose name is empty".
				continue
			}
			impact.Chats = append(impact.Chats, model.ChatCitationImpact{
				ChatID:      row.ChatID,
				Name:        s.chatNameForImpact(ctx, tenantID, row.ChatID),
				Citations:   row.Citations,
				Sessions:    row.Sessions,
				LastCitedAt: row.LastRetrievedAt,
			})
		}
	}
	return impact, nil
}

// chatNameForImpact resolves the assistant's name for the list. A missing shadow is not an
// error: citation evidence outlives the chat it came from (that is why it is kept), so the
// caller renders the id. A read error is also not fatal here — losing a label must not turn
// a readable survey into a 500.
func (s *Service) chatNameForImpact(ctx context.Context, tenantID, chatID string) string {
	chat, err := s.Store.GetChatShadow(ctx, tenantID, chatID, false)
	if err != nil || chat == nil {
		return ""
	}
	return chat.Name
}

// revisionCitationCount is the single-revision reading the rollback gate re-takes
// (M1 / N-02): how many saved citations point at the engine document this revision was
// published under.
//
// It counts the same way `InspectLogicalDocumentCitationImpact` counts — by
// `ragflow_document_id`, not by the ledger's `revision` column — because the dialog that
// asks the operator to confirm a number and the gate that refuses on it must be reading
// the same number. Two bases would make a confirmed rollback refuse on a document whose
// ledger had gaps, and the operator would be told to confirm a figure they just confirmed.
//
// A revision that never reached the engine (no `ragflow_document_id`) has no citations:
// nothing could have cited it, so the answer is zero rather than an error.
func (s *Service) revisionCitationCount(ctx context.Context, tenantID string, version *model.DocumentVersion) (int64, error) {
	if version.RAGFlowDocumentID == "" {
		return 0, nil
	}
	rows, err := s.Store.SumCitationImpactByDocument(ctx, tenantID, []string{version.RAGFlowDocumentID})
	if err != nil {
		return 0, fmt.Errorf("count citations of revision %d: %w", version.Version, err)
	}
	var citations int64
	for _, row := range rows {
		citations += row.Citations
	}
	return citations, nil
}
