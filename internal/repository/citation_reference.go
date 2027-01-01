package repository

import (
	"context"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func (s *store) CreateCitationReference(ctx context.Context, reference *model.CitationReference) error {
	return s.WithContext(ctx).Create(reference).Error
}

func (s *store) ListCitationReferences(ctx context.Context, tenantID, requestID string) ([]model.CitationReference, error) {
	rows := make([]model.CitationReference, 0)
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND request_id = ?", tenantID, requestID,
	).Order("created_at ASC").Find(&rows).Error
	return rows, err
}

// ListCitationReferenceDocumentIDs returns the distinct cited document ids for a
// dataset, capped and ordered. The impact precheck uses it as the last fallback
// target list when neither the operator nor an affected eval case names one.
func (s *store) ListCitationReferenceDocumentIDs(ctx context.Context, tenantID, datasetID string, limit int) ([]string, error) {
	rows := make([]string, 0)
	if limit <= 0 {
		limit = 20
	}
	err := s.WithContext(ctx).Raw(
		"SELECT DISTINCT document_id FROM rgx_citation_reference "+
			"WHERE tenant_id = ? AND dataset_id = ? AND document_id <> '' "+
			"ORDER BY document_id ASC LIMIT ?",
		tenantID, datasetID, limit,
	).Scan(&rows).Error
	return rows, err
}

// ListChatCitationReferences returns the citation evidence for a chat turn,
// optionally narrowed to a session. Entries are ordered by their reference
// index (answer-side [n] marker order) and then by retrieval time so the
// drawer renders the citations in the same order the user saw them.
func (s *store) ListChatCitationReferences(ctx context.Context, tenantID, chatID, sessionID string) ([]model.CitationReference, error) {
	rows := make([]model.CitationReference, 0)
	q := s.WithContext(ctx).Where("tenant_id = ? AND chat_id = ?", tenantID, chatID)
	if sessionID != "" {
		q = q.Where("session_id = ?", sessionID)
	}
	err := q.Order("ref_index ASC, created_at ASC").Find(&rows).Error
	return rows, err
}

// citationAggregateRow is the raw shape of the impact aggregates.
//
// The timestamp is `any` and the rows are scanned by hand through `database/sql`, for two
// reasons that both come from aggregates: an aggregate loses the column type (Postgres
// hands back `time.Time`, SQLite -- whose datetime columns are text -- hands back a
// string), and GORM's struct `Scan` does not fill an `interface{}` field at all, so the
// value would silently arrive as nil. `parseAggregateTime` is the one place the dialect
// difference is resolved.
type citationAggregateRow struct {
	RAGFlowDocumentID string
	ChatID            string
	Citations         int64
	Chats             int64
	Sessions          int64
	LastRetrievedAt   any
}

func (row citationAggregateRow) citedAt() *time.Time {
	if at, ok := parseAggregateTime(row.LastRetrievedAt); ok {
		return &at
	}
	return nil
}

// citationAggregate scans one aggregate query whose SELECT list is always
// `<document or chat id>, citations, chats, sessions, last_retrieved_at` — one arity for
// both the grouped and the document-level query, so there is one scan to keep correct.
func (s *store) citationAggregate(ctx context.Context, query string, args ...any) ([]citationAggregateRow, error) {
	rows, err := s.WithContext(ctx).Raw(query, args...).Rows()
	if err != nil {
		return nil, err
	}
	// The error is not actionable here: the query has already run and the caller is
	// about to receive whatever was scanned. What *is* actionable is the exit, so the
	// close stays a defer and the discard stays explicit (errcheck).
	defer func() { _ = rows.Close() }()
	scanned := make([]citationAggregateRow, 0)
	for rows.Next() {
		var row citationAggregateRow
		if err := rows.Scan(
			&row.RAGFlowDocumentID, &row.Citations, &row.Chats, &row.Sessions, &row.LastRetrievedAt,
		); err != nil {
			return nil, err
		}
		scanned = append(scanned, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return scanned, nil
}

func citationInList(count int) string {
	if count < 1 {
		return ""
	}
	placeholders := make([]string, count)
	for index := range placeholders {
		placeholders[index] = "?"
	}
	return strings.Join(placeholders, ",")
}

// SumCitationImpactByDocument aggregates the citation evidence of a set of engine
// documents, one row per document (doc/374). The caller passes the engine ids of a single
// logical document's revisions, which is why the result is per-revision rather than
// per-document: one row here is one revision's line in the survey.
//
// `COUNT(DISTINCT NULLIF(session_id, ”))` rather than `COUNT(DISTINCT session_id)`: a
// citation recorded outside a session has an empty id, and counting that empty string as
// one session would add a session that does not exist. Per-document counters are exact
// (not estimates), so a caller may print them as totals.
func (s *store) SumCitationImpactByDocument(ctx context.Context, tenantID string, documentIDs []string) ([]model.CitationImpactByDocument, error) {
	rows := make([]model.CitationImpactByDocument, 0, len(documentIDs))
	if tenantID == "" || len(documentIDs) == 0 {
		return rows, nil
	}
	args := make([]any, 0, len(documentIDs)+1)
	args = append(args, tenantID)
	for _, documentID := range documentIDs {
		args = append(args, documentID)
	}
	raw, err := s.citationAggregate(ctx,
		"SELECT document_id AS rag_flow_document_id, COUNT(*) AS citations, "+
			"COUNT(DISTINCT chat_id) AS chats, COUNT(DISTINCT NULLIF(session_id, '')) AS sessions, "+
			"MAX(retrieved_at) AS last_retrieved_at FROM rgx_citation_reference "+
			"WHERE tenant_id = ? AND document_id IN ("+citationInList(len(documentIDs))+") "+
			"GROUP BY document_id",
		args...,
	)
	if err != nil {
		return nil, err
	}
	for _, row := range raw {
		rows = append(rows, model.CitationImpactByDocument{
			RAGFlowDocumentID: row.RAGFlowDocumentID,
			Citations:         row.Citations,
			Chats:             row.Chats,
			Sessions:          row.Sessions,
			LastRetrievedAt:   row.citedAt(),
		})
	}
	return rows, nil
}

// SumCitationImpactTotals is the document-level figure: distinct chats and sessions over
// the whole id set, plus the citation count (doc/374). It exists as its own query because
// distinct counters cannot be added up across revisions — one session may have cited two
// revisions of the same document, and a reader who sums the per-revision lines gets a
// number nobody can check. `Citations` here equals the sum of the per-document rows, which
// is what lets the panel print that equality instead of asking for trust.
func (s *store) SumCitationImpactTotals(ctx context.Context, tenantID string, documentIDs []string) (model.CitationImpactByDocument, error) {
	if tenantID == "" || len(documentIDs) == 0 {
		return model.CitationImpactByDocument{}, nil
	}
	args := make([]any, 0, len(documentIDs)+1)
	args = append(args, tenantID)
	for _, documentID := range documentIDs {
		args = append(args, documentID)
	}
	raw, err := s.citationAggregate(ctx,
		"SELECT '' AS rag_flow_document_id, COUNT(*) AS citations, "+
			"COUNT(DISTINCT chat_id) AS chats, COUNT(DISTINCT NULLIF(session_id, '')) AS sessions, "+
			"MAX(retrieved_at) AS last_retrieved_at FROM rgx_citation_reference "+
			"WHERE tenant_id = ? AND document_id IN ("+citationInList(len(documentIDs))+")",
		args...,
	)
	if err != nil {
		return model.CitationImpactByDocument{}, err
	}
	if len(raw) == 0 {
		return model.CitationImpactByDocument{}, nil
	}
	return model.CitationImpactByDocument{
		Citations:       raw[0].Citations,
		Chats:           raw[0].Chats,
		Sessions:        raw[0].Sessions,
		LastRetrievedAt: raw[0].citedAt(),
	}, nil
}

// SumCitationImpactByChat answers "who", where the per-document aggregate answers "how
// many" (doc/374). It is bounded by `limit` on purpose — a document cited by thousands of
// chats must not turn a page load into a full scan — and ordered so the bound keeps the
// chats with the most citations. The totals of the answer come from the document-level
// aggregate, never from this list: a truncated list must not be able to make a count lie.
func (s *store) SumCitationImpactByChat(ctx context.Context, tenantID string, documentIDs []string, limit int) ([]model.CitationImpactByChat, error) {
	rows := make([]model.CitationImpactByChat, 0)
	if tenantID == "" || len(documentIDs) == 0 || limit < 1 {
		return rows, nil
	}
	args := make([]any, 0, len(documentIDs)+2)
	args = append(args, tenantID)
	for _, documentID := range documentIDs {
		args = append(args, documentID)
	}
	args = append(args, limit)
	raw, err := s.citationAggregate(ctx,
		"SELECT chat_id AS rag_flow_document_id, COUNT(*) AS citations, "+
			"0 AS chats, COUNT(DISTINCT NULLIF(session_id, '')) AS sessions, "+
			"MAX(retrieved_at) AS last_retrieved_at FROM rgx_citation_reference "+
			"WHERE tenant_id = ? AND document_id IN ("+citationInList(len(documentIDs))+") "+
			"GROUP BY chat_id ORDER BY citations DESC, last_retrieved_at DESC LIMIT ?",
		args...,
	)
	if err != nil {
		return nil, err
	}
	for _, row := range raw {
		rows = append(rows, model.CitationImpactByChat{
			ChatID:          row.RAGFlowDocumentID,
			Citations:       row.Citations,
			Sessions:        row.Sessions,
			LastRetrievedAt: row.citedAt(),
		})
	}
	return rows, nil
}
