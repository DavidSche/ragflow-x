package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// recordCitationReferences persists a best-effort audit snapshot when the engine
// provides document/chunk identifiers. Missing identifiers are ignored rather
// than inventing references.
func (s *Service) recordCitationReferences(ctx context.Context, tenantID, chatID, sessionID, requestID string, citations []map[string]interface{}) {
	datasetIDs := s.datasetIDsForChat(ctx, tenantID, chatID)
	_, _ = s.recordCitationReferencesForDatasets(ctx, tenantID, chatID, sessionID, requestID, datasetIDs, citations)
}

// recordCitationReferencesForDatasets persists citation references against an
// explicit authorized dataset-link set and returns the cited dataset-link ids
// plus their attribution completeness. A reference that names a document/chunk
// but cannot be mapped to an authorized dataset stays unresolved and downgrades
// completeness to partial/unknown instead of being silently treated as complete.
func (s *Service) recordCitationReferencesForDatasets(
	ctx context.Context, tenantID, chatID, sessionID, requestID string,
	chatDatasetIDs []string, citations []map[string]interface{},
) ([]string, string) {
	if requestID == "" {
		return nil, model.AttributionCompletenessUnknown
	}
	if len(citations) == 0 {
		return nil, model.AttributionCompletenessComplete
	}
	now := time.Now().UTC()
	cited := make([]string, 0, 4)
	authorizedDatasetIDs := make(map[string]*model.DatasetLink, len(chatDatasetIDs)*2)
	authorizedDatasetLinks := make([]*model.DatasetLink, 0, len(chatDatasetIDs))
	for _, datasetID := range chatDatasetIDs {
		link, err := s.Store.GetRAGFlowDatasetLinkForScope(ctx, false, []string{tenantID}, datasetID)
		if err != nil {
			logger.Warn("citation dataset lookup failed", "dataset_id", datasetID, "error", err)
			continue
		}
		if link == nil {
			link, err = s.Store.GetDatasetLink(ctx, tenantID, datasetID)
			if err != nil {
				logger.Warn("citation dataset lookup failed", "dataset_id", datasetID, "error", err)
				continue
			}
		}
		if link == nil {
			continue
		}
		authorizedDatasetIDs[link.RAGFlowDatasetID] = link
		authorizedDatasetIDs[link.ID] = link
		authorizedDatasetLinks = append(authorizedDatasetLinks, link)
	}
	attempted, unresolved := 0, 0
	for index, citation := range citations {
		documentID := stringFromAny(citation["document_id"])
		if documentID == "" {
			documentID = stringFromAny(citation["doc_id"])
		}
		chunkID := stringFromAny(citation["chunk_id"])
		if chunkID == "" {
			chunkID = stringFromAny(citation["id"])
		}
		if documentID == "" || chunkID == "" {
			continue
		}
		attempted++
		datasetID := stringFromAny(citation["dataset_id"])
		if datasetID == "" {
			datasetID = stringFromAny(citation["dataset"])
		}
		var dataset *model.DatasetLink
		if datasetID != "" {
			dataset = authorizedDatasetIDs[datasetID]
		} else if len(authorizedDatasetLinks) == 1 {
			dataset = authorizedDatasetLinks[0]
		}
		if dataset == nil {
			unresolved++
			continue
		}
		datasetID = dataset.ID
		revision := s.citationRevision(ctx, tenantID, citation, documentID, dataset.ID)
		if revision < 0 {
			// The engine document belongs to a different dataset in this tenant. Dropping
			// the row keeps the audit list from naming a source the chat could not have
			// read (the same rule the ledger check enforced before).
			unresolved++
			continue
		}
		cited = append(cited, datasetID)
		content := stringFromAny(citation["content"])
		keywords := rawKeywords(citation)
		reference := &model.CitationReference{
			ID: id.New(), TenantID: tenantID, ChatID: chatID, SessionID: sessionID,
			RequestID: requestID, DatasetID: datasetID, DocumentID: documentID,
			ChunkID: chunkID, Revision: revision, Content: content,
			Keywords: keywords, Index: index, Positions: citationPositionsJSON(citation), RetrievedAt: now,
		}
		if err := s.Store.CreateCitationReference(ctx, reference); err != nil {
			logger.Warn("citation reference persistence failed", "request_id", requestID, "chunk_id", chunkID, "error", err)
		}
	}
	cited = normalizeKnowledgeDatasetIDs(cited)
	if unresolved == 0 && attempted > 0 {
		return cited, model.AttributionCompletenessComplete
	}
	if len(cited) > 0 {
		return cited, model.AttributionCompletenessPartial
	}
	return cited, model.AttributionCompletenessUnknown
}

// citationRevision answers "which revision of which document did this chunk come
// from" — the column doc/374 found written as `0` for citations that plainly had a
// revision, so the impact survey counted real revisions as "revision 0" and the
// per-revision drill-down had a bucket nobody could name.
//
// The cause is an ordering mistake, not a missing field: the only authority the old
// writer asked was the *incremental ledger*, and that table only has rows for
// documents that arrived through a connector. A document uploaded by hand — the
// ordinary path — has a revision row and no ledger row, so every citation of it was
// recorded as "unversioned". Ninety-nine citations with a revision and one without
// is a fact about the sources; the `0` was a fact about the reader.
//
// Three authorities, in order of durability, and each one asks a different question:
//
//  1. the revision row that names this engine document. Every revision gets its own
//     engine document, so this row is "what this document is": id-keyed, written when
//     the revision was created, and the exact identity doc/374 groups the impact
//     survey by. `DocumentVersion` names a logical document rather than a dataset, so
//     the dataset cross-check below costs one more read on this branch;
//  2. the incremental ledger row: the governance plane's own record, and the writer
//     the publish path advances. It is preferred over the engine's stamp below
//     because a row in our database outranks metadata we pushed into the engine —
//     when the two disagree, the disagreement is logged and the row wins;
//  3. the engine's stamp on the chunk (`rgx_version`, written by the publish path's
//     metadata pushdown). Nothing in this build emits it back through retrieval yet,
//     but a citation that carries it is naming a revision itself, and ignoring that
//     would be choosing to be blind.
//
// Returns -1 when the row must be dropped: the engine document belongs to another
// dataset in this tenant, so the chat could not have read it — recording it would
// put a source into the audit list that the retrieval filter excluded.
//
// The remaining answer is 0, and 0 is the honest one: `revision` is a NOT NULL
// column, the read path already treats `0` as "no revision" (doc/374 §2), and
// inventing the *current* revision would be worse than 0 — it would attribute an
// old chunk to a revision that has never been served. A warning records the case so
// "how often can we not name it" is answerable from the log instead of from a guess.
func (s *Service) citationRevision(ctx context.Context, tenantID string, citation map[string]interface{}, documentID, datasetID string) int64 {
	version, err := s.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, documentID)
	if err != nil {
		logger.Warn("citation revision lookup failed", "document_id", documentID, "error", err)
	} else if version != nil {
		logical, err := s.Store.GetLogicalDocument(ctx, tenantID, version.LogicalDocumentID)
		if err != nil {
			logger.Warn("citation dataset lookup failed", "logical_document_id", version.LogicalDocumentID, "error", err)
		}
		if logical != nil && logical.DatasetID != datasetID {
			return -1
		}
		return version.Version
	}
	stamped, stampedKnown := citationRevisionValue(citation["rgx_version"])
	if ledger, err := s.Store.GetIncrementalLedgerByDocument(ctx, tenantID, documentID); err != nil {
		logger.Warn("citation revision lookup failed", "document_id", documentID, "error", err)
	} else if ledger != nil {
		if ledger.DatasetID != datasetID {
			return -1
		}
		if stampedKnown && stamped != ledger.Revision {
			// Two writers, two numbers, one document. The row wins because it is the one our
			// own publish path advanced; the warning exists so the disagreement can be found
			// instead of silently changing which bucket the *next* citation lands in.
			logger.Warn("citation revision disagrees with the stamped chunk metadata",
				"document_id", documentID, "revision", ledger.Revision, "stamped", stamped)
		}
		return ledger.Revision
	}
	if stampedKnown {
		return stamped
	}
	logger.Warn("citation revision is unknown: the engine document maps to no revision row", "document_id", documentID)
	return 0
}

// citationRevisionValue reads the engine's stamped `rgx_version`. The engine's
// envelopes carry numbers as JSON numbers and (through the retrieval projection)
// sometimes as strings, so both are accepted; anything else is "not stamped".
func citationRevisionValue(value interface{}) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		if typed < 0 || typed != float64(int64(typed)) {
			return 0, false
		}
		return int64(typed), true
	case int64:
		return typed, typed >= 0
	case int:
		return int64(typed), typed >= 0
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil || parsed < 0 {
			return 0, false
		}
		return parsed, true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		if err != nil || parsed < 0 {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

func (s *Service) datasetIDsForChat(ctx context.Context, tenantID, chatID string) []string {
	if chatID == "" {
		return nil
	}
	chat, err := s.Store.GetChatShadow(ctx, tenantID, chatID, false)
	if err != nil || chat == nil {
		return nil
	}
	values := make([]string, 0, 8)
	start := 0
	for index, char := range chat.DatasetIDs {
		if char != ',' {
			continue
		}
		if value := trimSpace(chat.DatasetIDs[start:index]); value != "" {
			values = append(values, value)
		}
		start = index + 1
	}
	if value := trimSpace(chat.DatasetIDs[start:]); value != "" {
		values = append(values, value)
	}
	return values
}

func rawKeywords(citation map[string]interface{}) string {
	value, ok := citation["keywords"].([]interface{})
	if !ok {
		return ""
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

// citationPositionsJSON preserves the engine-provided in-document locator keys
// (positions/bbox/page/offset/paragraph/line_*...) verbatim so the forward UI
// can highlight the cited span inside the source document. Unknown or absent
// locators yield an empty string rather than an invented location. The key set
// is a whitelist because the engine envelope is dynamic and open-ended.
func citationPositionsJSON(citation map[string]interface{}) string {
	collected := make(map[string]interface{})
	for _, key := range []string{
		"positions", "bbox", "page", "page_number", "offset",
		"paragraph", "line_start", "line_end", "line", "rects", "location",
	} {
		if value, ok := citation[key]; ok && value != nil {
			collected[key] = value
		}
	}
	if len(collected) == 0 {
		return ""
	}
	data, err := json.Marshal(collected)
	if err != nil {
		return ""
	}
	return string(data)
}

// ListChatReferences returns the citation evidence (with in-document locator
// positions) for a chat turn so the forward UI can render the citation drawer
// and highlight the cited span (P2 citation experience, report §13.5.1). The
// chat must be owned by the tenant or the call is rejected before any row is
// read.
func (s *Service) ListChatReferences(ctx context.Context, tenantID, actorID, chatID, sessionID string) ([]model.CitationReference, error) {
	chat, err := s.getOwnedChat(ctx, tenantID, chatID, false)
	if err != nil {
		return nil, err
	}
	if chat == nil {
		return nil, httperr.NotFound("chat not found")
	}
	if _, err := s.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", chatID); err != nil {
		return nil, err
	}
	refs, err := s.Store.ListChatCitationReferences(ctx, tenantID, chatID, sessionID)
	if err != nil {
		return nil, err
	}
	// Historical citations may point at a dataset no longer bound to the chat;
	// re-check each cited dataset under the current policy (DS-24).
	seen := map[string]bool{}
	for _, ref := range refs {
		if ref.DatasetID == "" || seen[ref.DatasetID] {
			continue
		}
		seen[ref.DatasetID] = true
		if err := s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{ref.DatasetID}); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

func stringFromAny(value interface{}) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func trimSpace(value string) string {
	return strings.TrimSpace(value)
}
