package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// DocumentVersionFilter narrows logical document reads without weakening the
// mandatory tenant boundary.
type DocumentVersionFilter struct {
	DatasetID string
	// DatasetIDs narrows the list to these datasets, and only when
	// RestrictToDatasets is set: an empty set then means "nothing is visible",
	// a state a nil slice cannot express.
	DatasetIDs         []string
	RestrictToDatasets bool
}

// DocumentVersionRepo persists stable logical identities and their immutable
// business versions.
type DocumentVersionRepo interface {
	CreateLogicalDocument(ctx context.Context, document *model.LogicalDocument) error
	GetLogicalDocument(ctx context.Context, tenantID, id string) (*model.LogicalDocument, error)
	ListLogicalDocuments(ctx context.Context, tenantID string, filter DocumentVersionFilter, page, pageSize int) ([]model.LogicalDocument, int64, error)
	// ListLogicalDocumentsByIDs is the label read behind the staging queue: one
	// query for the names of the documents whose revisions are waiting, instead of
	// one query per row.
	ListLogicalDocumentsByIDs(ctx context.Context, tenantID string, ids []string) ([]model.LogicalDocument, error)
	UpdateLogicalDocument(ctx context.Context, document *model.LogicalDocument) error
	DeleteLogicalDocument(ctx context.Context, tenantID, id string) error
	// DeleteLogicalDocumentsByDataset removes the dataset's logical documents
	// together with their revision rows and publish attempts, in one transaction.
	//
	// Deleting a dataset used to leave `rgx_logical_document` rows behind: 845 of
	// 1 261 rows on 151 (2026-12-16) still pointed at a dataset link that no longer
	// existed, and `GET /logical-documents/{id}` kept answering 200 for them. A
	// document has no standalone meaning without its dataset — every revision
	// belongs to a dataset-scoped engine id and every read route resolves that
	// dataset — so the delete is a cascade, not a one-table write. Returns how many
	// of each row kind were removed (for the caller's audit detail).
	DeleteLogicalDocumentsByDataset(ctx context.Context, tenantID, datasetID string) (int64, int64, int64, error)
	// DeleteIngestionRowsByDataset removes the dataset's ledger, source snapshots,
	// source identities and source event heads in one transaction — the ingestion
	// plane's half of the same cascade (doc/419 row 17's second lesson; see
	// dataset_ingestion_cascade.go for why each of the four is unreadable once the
	// dataset link is gone).
	DeleteIngestionRowsByDataset(ctx context.Context, tenantID, datasetID string) (DatasetIngestionCascade, error)
	// DeleteLogicalDocumentWithVersions is the same cascade for one document, and it
	// exists for the same reason: once ingestion registers a revision per ingested
	// revision (doc/419 row 26), a single-document delete that removed only the
	// identity row would orphan every revision the document ever had. The source
	// identities that point at the document go with it (doc/419 row 17's second
	// lesson — see dataset_ingestion_cascade.go): leaving them makes the next scan
	// believe the source is still registered and hand revisions to a document that is
	// gone.
	DeleteLogicalDocumentWithVersions(ctx context.Context, tenantID, id string) (DeletedDocumentRows, error)
	// ListOrphanLogicalDocumentGroups reports the rows that removal paths could not
	// reach before the cascade existed: logical documents whose dataset link is gone.
	// It is a report, never a delete — 845 of 1 261 rows on 151 (2026-12-16) are
	// orphans, and the product decision is to count them first and clean up on a
	// human's explicit word (doc/419 row 17).
	ListOrphanLogicalDocumentGroups(ctx context.Context, tenantID string) ([]OrphanLogicalDocumentGroup, error)
	// CountOrphanLogicalDocumentRevisions counts the revisions and publish attempts
	// hanging off the orphan groups above. Both are what makes a forced cleanup a
	// decision rather than housekeeping, so the report states them.
	CountOrphanLogicalDocumentRevisions(ctx context.Context, tenantID string) (versions, attempts int64, err error)
	// The same two questions for the ingestion and compilation planes, which the
	// dataset cascade also could not reach before 2026-12-17 (see
	// dataset_ingestion_cascade.go). `cmd/orphan-ingestion` is their only caller: the
	// product keeps closed change events and compilation output on purpose, so removing
	// them is a human's explicit word rather than something a delete path does.
	ListOrphanIngestionGroups(ctx context.Context, tenantID string) ([]OrphanIngestionGroup, error)
	ListDanglingSourceIdentities(ctx context.Context, tenantID string) ([]DanglingSourceIdentity, error)
	DeleteSourceIdentities(ctx context.Context, ids []string) (int64, error)
	PurgeOrphanIngestionRemainders(ctx context.Context, tenantID, datasetID string) (OrphanIngestionRemainders, error)

	CreateDocumentVersion(ctx context.Context, version *model.DocumentVersion) error
	GetDocumentVersion(ctx context.Context, tenantID, id string) (*model.DocumentVersion, error)
	// GetDocumentVersionByRAGFlowDocument resolves the engine document id back to the
	// revision that owns it. doc/306 P0a needs this direction: the incremental ledger
	// is keyed by source, and the pilot rows that actually failed have no logical
	// document at all, so a document-first scan would hide exactly the defect the
	// projection exists to expose.
	GetDocumentVersionByRAGFlowDocument(ctx context.Context, tenantID, ragflowDocumentID string) (*model.DocumentVersion, error)
	// ListLatestVersionPublishAttempts returns the newest attempt per logical
	// document in one query. The dataset projection must not run one attempt query
	// per source: that would make a summary endpoint's cost grow with the dataset.
	ListLatestVersionPublishAttempts(ctx context.Context, tenantID string, logicalDocumentIDs []string) (map[string]model.VersionPublishAttempt, error)
	ListDocumentVersions(ctx context.Context, tenantID, logicalDocumentID string, page, pageSize int) ([]model.DocumentVersion, int64, error)
	FindDocumentVersionByContentHash(ctx context.Context, tenantID, logicalDocumentID, contentHash string) (*model.DocumentVersion, error)
	CountDocumentVersions(ctx context.Context, tenantID, logicalDocumentID string) (int64, error)
	// CountDocumentVersionsByStatus is what a delete is allowed to ask: "is any
	// revision of this document online". A plain count used to answer it, which was
	// indistinguishable from "this document has history" — fine while revisions were
	// hand-seeded, wrong the moment ingestion registers one per revision
	// (doc/419 row 26).
	CountDocumentVersionsByStatus(ctx context.Context, tenantID, logicalDocumentID string, statuses []string) (int64, error)
	// CountVersionPublishAttempts answers "has a person published this revision". The
	// publication path is the only writer that ever reaches `active` (see
	// `documentVersionTransitionAllowed`), and it always leaves an attempt row behind, so
	// presence is the structural form of that fact — doc/419 row 26 needs it to know
	// whether the ingestion chain may retire a live revision or must leave it for the
	// person who put it online.
	CountVersionPublishAttempts(ctx context.Context, tenantID, versionID string) (int64, error)
	// CountDocumentVersionsByContentHashInStatuses counts, across logical documents, the
	// revisions of one tenant that share a byte sequence *and* could still ask for those
	// bytes. A content snapshot is addressed by hash (doc/376), so this is the reference
	// count that decides whether the file may be removed — a draft of one document and an
	// archived revision of another can be the same bytes. The status filter is the caller's:
	// a retired revision is history and does not keep a published copy alive, which is why
	// the count cannot be a bare `content_hash = ?`.
	CountDocumentVersionsByContentHashInStatuses(ctx context.Context, tenantID, contentHash string, statuses []string) (int64, error)
	NextDocumentVersionNo(ctx context.Context, tenantID, logicalDocumentID string) (int64, error)
	ListGovernanceDocumentVersions(ctx context.Context, tenantID, logicalDocumentID string) ([]model.DocumentVersion, error)
	// ListDocumentVersionsByDataset answers one question for a whole dataset: which
	// engine document ids are governed, and which of them are the active revision.
	// The default retrieval path needs that answer once per query, not once per chunk
	// (doc/306 P1a: "召回 → Active → ACL → Rerank → 上下文 → LLM"). Every status is
	// returned on purpose: a draft revision that already has an engine id must be
	// recognized as governed so the filter can drop it, not mistaken for legacy content.
	ListDocumentVersionsByDataset(ctx context.Context, tenantID, datasetID string) ([]model.DocumentVersion, error)
	// ListDraftDocumentVersionsByDataset is the staging queue (doc/306 §11.4 P1b):
	// "what is waiting to publish here". Only `draft` rows — `publishing` is in
	// flight, `active` is online, `superseded`/`archived` are neither. Filtering in
	// SQL keeps the gate's cost proportional to the queue instead of to the
	// dataset's revision history.
	ListDraftDocumentVersionsByDataset(ctx context.Context, tenantID, datasetID string) ([]model.DocumentVersion, error)
	// ListOpenVersionPublishAttempts returns the open (or blocked) attempts for a
	// set of logical documents in one query, so the queue can say "this revision
	// already has a recorded intent" without an N+1 read.
	ListOpenVersionPublishAttempts(ctx context.Context, tenantID string, logicalDocumentIDs []string) (map[string]model.VersionPublishAttempt, error)
	// ListOpenVersionPublishAttemptsByDataset is the evidence read behind the
	// publish-attempt panel (doc/306 §11.4): every attempt in this dataset that the
	// worker will not close by itself. It returns *all* open states, `blocked`
	// included, so the caller can bucket them with one predicate instead of
	// re-deriving "who is stuck" in SQL as a second truth. The set is bounded by
	// the dataset's logical documents, which is why it can be filtered and paged in
	// the service rather than in the query.
	ListOpenVersionPublishAttemptsByDataset(ctx context.Context, tenantID, datasetID string) ([]model.VersionPublishAttempt, error)
	UpdateDocumentVersion(ctx context.Context, version *model.DocumentVersion) error
	UpdateDocumentVersionStatus(ctx context.Context, tenantID, id, from, to string) (bool, error)

	GetVersionFilterPolicy(ctx context.Context, tenantID string) (*model.VersionFilterPolicy, error)
	UpsertVersionFilterPolicy(ctx context.Context, policy *model.VersionFilterPolicy) error
	GetActiveDocumentVersion(ctx context.Context, tenantID, logicalDocumentID string) (*model.DocumentVersion, error)
	CreateVersionPublishAttempt(ctx context.Context, attempt *model.VersionPublishAttempt) error
	GetVersionPublishAttempt(ctx context.Context, tenantID, id string) (*model.VersionPublishAttempt, error)
	GetOpenVersionPublishAttempt(ctx context.Context, tenantID, logicalDocumentID string) (*model.VersionPublishAttempt, error)
	UpdateVersionPublishAttempt(ctx context.Context, attempt *model.VersionPublishAttempt) error
	ListVersionPublishAttempts(ctx context.Context, tenantID, logicalDocumentID string, page, pageSize int) ([]model.VersionPublishAttempt, int64, error)
	// ListDocumentVersionsByIDs is the label read behind the publish-attempt list:
	// an attempt names revisions by id, and a panel that shows "revision 7 waits on
	// revision 6" needs one query rather than one per row.
	ListDocumentVersionsByIDs(ctx context.Context, tenantID string, ids []string) ([]model.DocumentVersion, error)
	// ListDocumentVersionsByRAGFlowDocuments resolves engine document ids back to the
	// revisions that published them, in one query. It is what lets the incremental
	// debt sweep ask the release table "is this document retired?" once per scan
	// instead of once per sibling (doc/366).
	ListDocumentVersionsByRAGFlowDocuments(ctx context.Context, tenantID string, documentIDs []string) ([]model.DocumentVersion, error)
	// ListVersionPublishAttemptsByEnginePhase is the post-commit cleanup read
	// (doc/306 §8.5 step 5). It deliberately does NOT take a tenant: the debt is a
	// property of the engine, and a publish that stopped halfway belongs to the
	// reconciler whichever tenant wrote it. The caller scopes what it does with the
	// rows (each one re-reads its own logical document and dataset).
	ListVersionPublishAttemptsByEnginePhase(ctx context.Context, enginePhase string, limit int) ([]model.VersionPublishAttempt, error)
	ClaimDueVersionPublishAttempts(ctx context.Context, limit int, now time.Time, idleFor, leaseDuration time.Duration) ([]model.VersionPublishAttempt, error)
	RetryVersionPublishAttempt(ctx context.Context, id string, attempts int, lastError string, now time.Time) error

	CreateOutboxEvent(ctx context.Context, event *model.OutboxEvent) error
	GetMemoryDispatchOutboxEvent(ctx context.Context, tenantID, id string) (*model.OutboxEvent, error)
	ListOutboxEvents(ctx context.Context, tenantID string, filter OutboxEventFilter, page, pageSize int) ([]OutboxEventView, int64, error)
	GetOutboxEvent(ctx context.Context, tenantID, id string) (*OutboxEventView, error)
	RetryOutboxEventForTenant(ctx context.Context, tenantID, id string, now time.Time) (*OutboxEventView, bool, error)
	ClaimOutboxEvents(ctx context.Context, limit int, now time.Time, leaseDuration time.Duration) ([]model.OutboxEvent, error)
	MarkOutboxEventPublished(ctx context.Context, id string, now time.Time, result string) (bool, error)
	MarkDocumentVersionImpact(
		ctx context.Context, tenantID, eventID, logicalDocumentID string, now time.Time,
		buildResult func(affected int64) (string, error),
	) (int64, bool, error)
	RetryOutboxEvent(ctx context.Context, id string, attempts int, nextRetryAt time.Time, lastError string) error

	// Source identity mapping (doc/306 §11.7). Lookup is by hash, never by name.
	CreateSourceIdentityMap(ctx context.Context, row *model.SourceIdentityMap) error
	GetSourceIdentityMap(ctx context.Context, tenantID, id string) (*model.SourceIdentityMap, error)
	GetSourceIdentityMapByKey(ctx context.Context, tenantID, datasetID, sourceKeyHash string) (*model.SourceIdentityMap, error)
	ListSourceIdentityMaps(ctx context.Context, tenantID, datasetID string, filter SourceIdentityFilter, page, pageSize int) ([]model.SourceIdentityMap, int64, error)
	UpdateSourceIdentityMap(ctx context.Context, row *model.SourceIdentityMap) error

	// Source ACL projection and its per-binding policy (doc/306 §11.8). The
	// projection is the fast channel: it can block a retrieval without a revision.
	GetConnectorACLPolicy(ctx context.Context, tenantID, connectorID string) (*model.ConnectorACLPolicy, error)
	UpsertConnectorACLPolicy(ctx context.Context, row *model.ConnectorACLPolicy) error
	ListConnectorACLPolicyByDataset(ctx context.Context, tenantID string, datasetIDs []string) ([]model.ConnectorACLPolicy, error)
	GetSourceACLProjection(ctx context.Context, tenantID, datasetID, ragflowDocumentID string) (*model.SourceACLProjection, error)
	ListSourceACLProjections(ctx context.Context, tenantID, datasetID string) ([]model.SourceACLProjection, error)
	UpsertSourceACLProjection(ctx context.Context, row *model.SourceACLProjection) error
	DeleteSourceACLProjection(ctx context.Context, tenantID, datasetID, ragflowDocumentID string) error
}

const (
	OutboxEventStatusPending   = "pending"
	OutboxEventStatusPublished = "published"
	OutboxEventStatusRetrying  = "retrying"
)

type OutboxEventFilter struct {
	EventType     string
	AggregateType string
	Status        string
}

// OutboxEventView intentionally excludes the domain payload and raw error text.
type OutboxEventView struct {
	ID             string                 `json:"id"`
	EventType      string                 `json:"event_type"`
	AggregateType  string                 `json:"aggregate_type"`
	AggregateID    string                 `json:"aggregate_id"`
	OccurredAt     time.Time              `json:"occurred_at"`
	PublishedAt    *time.Time             `json:"published_at"`
	Attempts       int                    `json:"attempts"`
	NextRetryAt    *time.Time             `json:"next_retry_at"`
	ClaimedAt      *time.Time             `json:"claimed_at"`
	ClaimExpiresAt *time.Time             `json:"claim_expires_at"`
	Status         string                 `json:"status"`
	Result         map[string]interface{} `json:"result,omitempty"`
}

func outboxEventView(event *model.OutboxEvent) *OutboxEventView {
	status := OutboxEventStatusPending
	if event.PublishedAt != nil {
		status = OutboxEventStatusPublished
	} else if event.Attempts > 0 {
		status = OutboxEventStatusRetrying
	}
	view := &OutboxEventView{
		ID: event.ID, EventType: event.EventType, AggregateType: event.AggregateType,
		AggregateID: event.AggregateID, OccurredAt: event.OccurredAt,
		PublishedAt: event.PublishedAt, Attempts: event.Attempts,
		NextRetryAt: event.NextRetryAt, ClaimedAt: event.ClaimedAt,
		ClaimExpiresAt: event.ClaimExpiresAt, Status: status,
	}
	if event.Result != "" {
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(event.Result), &result); err == nil {
			view.Result = sanitizeOutboxResult(result)
		}
	}
	return view
}

func sanitizeOutboxResult(result map[string]interface{}) map[string]interface{} {
	sanitized := make(map[string]interface{}, 2)
	if status, ok := result["status"].(string); ok {
		sanitized["status"] = status
	}
	if affected, ok := result["affected_eval_case_dependencies"].(float64); ok {
		sanitized["affected_eval_case_dependencies"] = affected
	}
	return sanitized
}

func (s *store) CreateLogicalDocument(ctx context.Context, document *model.LogicalDocument) error {
	return s.WithContext(ctx).Create(document).Error
}

func (s *store) GetLogicalDocument(ctx context.Context, tenantID, id string) (*model.LogicalDocument, error) {
	var document model.LogicalDocument
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&document).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &document, nil
}

func (s *store) ListLogicalDocuments(ctx context.Context, tenantID string, filter DocumentVersionFilter, page, pageSize int) ([]model.LogicalDocument, int64, error) {
	query := "tenant_id = ?"
	args := []interface{}{tenantID}
	if filter.DatasetID != "" {
		query += " AND dataset_id = ?"
		args = append(args, filter.DatasetID)
	}
	if filter.RestrictToDatasets {
		if len(filter.DatasetIDs) == 0 {
			query += " AND 1 = 0"
		} else {
			query += " AND dataset_id IN ?"
			args = append(args, filter.DatasetIDs)
		}
	}
	return listTenantPage(ctx, s.DB, &[]model.LogicalDocument{}, query, "created_at DESC, id DESC", page, pageSize, args...)
}

// OrphanLogicalDocumentGroup is one dataset id that logical documents still point
// at while no `rgx_dataset_link` row carries it.
type OrphanLogicalDocumentGroup struct {
	TenantID  string
	DatasetID string
	Documents int64
}

// orphanLogicalDocumentGate is the single definition of "orphan": the document's
// dataset id has no link in its own tenant. Both the report and the cleanup read it
// from here, so the two can never disagree about which rows are in scope.
const orphanLogicalDocumentGate = `
	FROM rgx_logical_document AS ld
	LEFT JOIN rgx_dataset_link AS l
		ON l.tenant_id = ld.tenant_id AND l.id = ld.dataset_id
	WHERE l.id IS NULL`

// orphanRevisionsGate joins a child table to the orphan documents above, so a row is
// counted only while its document is unreachable — not merely because its own
// tenant lost some link.
func orphanRevisionsGate(from string) string {
	return `
	FROM ` + from + ` AS child
	JOIN rgx_logical_document AS ld
		ON ld.tenant_id = child.tenant_id AND ld.id = child.logical_document_id
	LEFT JOIN rgx_dataset_link AS l
		ON l.tenant_id = ld.tenant_id AND l.id = ld.dataset_id
	WHERE l.id IS NULL`
}

func (s *store) ListOrphanLogicalDocumentGroups(ctx context.Context, tenantID string) ([]OrphanLogicalDocumentGroup, error) {
	query := `SELECT ld.tenant_id, ld.dataset_id, COUNT(*) AS documents ` + orphanLogicalDocumentGate
	args := []any{}
	if tenantID != "" {
		query += ` AND ld.tenant_id = ?`
		args = append(args, tenantID)
	}
	query += ` GROUP BY ld.tenant_id, ld.dataset_id ORDER BY COUNT(*) DESC, ld.dataset_id`
	rows := make([]OrphanLogicalDocumentGroup, 0)
	if err := s.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *store) CountOrphanLogicalDocumentRevisions(ctx context.Context, tenantID string) (int64, int64, error) {
	tenantGate := ""
	args := []any{}
	if tenantID != "" {
		tenantGate = ` AND ld.tenant_id = ?`
		args = append(args, tenantID)
	}
	var versions, attempts int64
	if err := s.WithContext(ctx).
		Raw(`SELECT COUNT(*) `+orphanRevisionsGate("rgx_document_version")+tenantGate, args...).
		Scan(&versions).Error; err != nil {
		return 0, 0, err
	}
	if err := s.WithContext(ctx).
		Raw(`SELECT COUNT(*) `+orphanRevisionsGate("rgx_version_publish_attempt")+tenantGate, args...).
		Scan(&attempts).Error; err != nil {
		return 0, 0, err
	}
	return versions, attempts, nil
}

func (s *store) ListLogicalDocumentsByIDs(ctx context.Context, tenantID string, ids []string) ([]model.LogicalDocument, error) {
	rows := make([]model.LogicalDocument, 0, len(ids))
	if len(ids) == 0 {
		return rows, nil
	}
	err := s.WithContext(ctx).Where("tenant_id = ? AND id IN ?", tenantID, ids).Find(&rows).Error
	return rows, err
}

func (s *store) UpdateLogicalDocument(ctx context.Context, document *model.LogicalDocument) error {
	return s.WithContext(ctx).Save(document).Error
}

func (s *store) DeleteLogicalDocument(ctx context.Context, tenantID, id string) error {
	return s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).Delete(&model.LogicalDocument{}).Error
}

func (s *store) DeleteLogicalDocumentsByDataset(ctx context.Context, tenantID, datasetID string) (int64, int64, int64, error) {
	if tenantID == "" || datasetID == "" {
		return 0, 0, 0, nil
	}
	var documents, versions, attempts int64
	err := s.WithinTransaction(ctx, func(tx Store) error {
		// tx is the same *store type on a transaction-bound DB (see
		// WithinTransaction), so a type assertion is not needed.
		txStore, ok := tx.(*store)
		if !ok {
			return fmt.Errorf("repository: unexpected transaction store %T", tx)
		}
		// One id list, read once: the revision/attempt predicates are by
		// logical_document_id, and the rows that own them are about to be gone.
		var ids []string
		if err := txStore.WithContext(ctx).Model(&model.LogicalDocument{}).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		attemptsResult := txStore.WithContext(ctx).
			Where("tenant_id = ? AND logical_document_id IN ?", tenantID, ids).
			Delete(&model.VersionPublishAttempt{})
		if attemptsResult.Error != nil {
			return attemptsResult.Error
		}
		attempts = attemptsResult.RowsAffected
		versionsResult := txStore.WithContext(ctx).
			Where("tenant_id = ? AND logical_document_id IN ?", tenantID, ids).
			Delete(&model.DocumentVersion{})
		if versionsResult.Error != nil {
			return versionsResult.Error
		}
		versions = versionsResult.RowsAffected
		docsResult := txStore.WithContext(ctx).
			Where("tenant_id = ? AND id IN ?", tenantID, ids).
			Delete(&model.LogicalDocument{})
		if docsResult.Error != nil {
			return docsResult.Error
		}
		documents = docsResult.RowsAffected
		return nil
	})
	return documents, versions, attempts, err
}

// DeletedDocumentRows is what one single-document deletion transaction removed, named
// rather than returned as a four-tuple: the call site records these numbers in the
// audit line, and `(int64, int64, int64, int64, error)` reads as an invitation to
// swap two of them.
type DeletedDocumentRows struct {
	Documents  int64
	Versions   int64
	Attempts   int64
	Identities int64
}

// DeleteLogicalDocumentWithVersions removes the document and its history in one
// transaction, for the same reason `DeleteLogicalDocumentsByDataset` does (doc/419
// row 17): a document that is gone while its revisions survive is exactly the orphan
// shape that row existed to remove.
func (s *store) DeleteLogicalDocumentWithVersions(ctx context.Context, tenantID, id string) (DeletedDocumentRows, error) {
	var rows DeletedDocumentRows
	if tenantID == "" || id == "" {
		return rows, nil
	}
	err := s.WithinTransaction(ctx, func(tx Store) error {
		txStore, ok := tx.(*store)
		if !ok {
			return fmt.Errorf("repository: unexpected transaction store %T", tx)
		}
		attemptsResult := txStore.WithContext(ctx).
			Where("tenant_id = ? AND logical_document_id = ?", tenantID, id).
			Delete(&model.VersionPublishAttempt{})
		if attemptsResult.Error != nil {
			return attemptsResult.Error
		}
		rows.Attempts = attemptsResult.RowsAffected
		versionsResult := txStore.WithContext(ctx).
			Where("tenant_id = ? AND logical_document_id = ?", tenantID, id).
			Delete(&model.DocumentVersion{})
		if versionsResult.Error != nil {
			return versionsResult.Error
		}
		rows.Versions = versionsResult.RowsAffected
		identitiesResult := txStore.WithContext(ctx).
			Where("tenant_id = ? AND logical_document_id = ?", tenantID, id).
			Delete(&model.SourceIdentityMap{})
		if identitiesResult.Error != nil {
			return identitiesResult.Error
		}
		rows.Identities = identitiesResult.RowsAffected
		docsResult := txStore.WithContext(ctx).
			Where("tenant_id = ? AND id = ?", tenantID, id).
			Delete(&model.LogicalDocument{})
		if docsResult.Error != nil {
			return docsResult.Error
		}
		rows.Documents = docsResult.RowsAffected
		return nil
	})
	return rows, err
}

func (s *store) CreateDocumentVersion(ctx context.Context, version *model.DocumentVersion) error {
	return s.WithContext(ctx).Create(version).Error
}

func (s *store) GetDocumentVersion(ctx context.Context, tenantID, id string) (*model.DocumentVersion, error) {
	var version model.DocumentVersion
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&version).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &version, nil
}

func (s *store) ListDocumentVersions(ctx context.Context, tenantID, logicalDocumentID string, page, pageSize int) ([]model.DocumentVersion, int64, error) {
	return listTenantPage(ctx, s.DB, &[]model.DocumentVersion{}, "tenant_id = ? AND logical_document_id = ?", "version ASC", page, pageSize, tenantID, logicalDocumentID)
}

func (s *store) FindDocumentVersionByContentHash(ctx context.Context, tenantID, logicalDocumentID, contentHash string) (*model.DocumentVersion, error) {
	var version model.DocumentVersion
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND logical_document_id = ? AND content_hash = ?", tenantID, logicalDocumentID, contentHash,
	).First(&version).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &version, nil
}

func (s *store) CountDocumentVersions(ctx context.Context, tenantID, logicalDocumentID string) (int64, error) {
	var count int64
	err := s.WithContext(ctx).Model(&model.DocumentVersion{}).
		Where("tenant_id = ? AND logical_document_id = ?", tenantID, logicalDocumentID).
		Count(&count).Error
	return count, err
}

func (s *store) CountVersionPublishAttempts(ctx context.Context, tenantID, versionID string) (int64, error) {
	if tenantID == "" || versionID == "" {
		return 0, nil
	}
	var count int64
	err := s.WithContext(ctx).Model(&model.VersionPublishAttempt{}).
		Where("tenant_id = ? AND new_version_id = ?", tenantID, versionID).
		Count(&count).Error
	return count, err
}

func (s *store) CountDocumentVersionsByStatus(ctx context.Context, tenantID, logicalDocumentID string, statuses []string) (int64, error) {
	if len(statuses) == 0 {
		return 0, nil
	}
	var count int64
	err := s.WithContext(ctx).Model(&model.DocumentVersion{}).
		Where("tenant_id = ? AND logical_document_id = ? AND status IN ?", tenantID, logicalDocumentID, statuses).
		Count(&count).Error
	return count, err
}

func (s *store) CountDocumentVersionsByContentHashInStatuses(ctx context.Context, tenantID, contentHash string, statuses []string) (int64, error) {
	if len(statuses) == 0 {
		return 0, nil
	}
	var count int64
	query := s.WithContext(ctx).Model(&model.DocumentVersion{}).
		Where("tenant_id = ? AND content_hash = ?", tenantID, contentHash)
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}
	err := query.Count(&count).Error
	return count, err
}

func (s *store) NextDocumentVersionNo(ctx context.Context, tenantID, logicalDocumentID string) (int64, error) {
	var versionNo int64
	err := s.WithContext(ctx).Model(&model.DocumentVersion{}).
		Where("tenant_id = ? AND logical_document_id = ?", tenantID, logicalDocumentID).
		Select("COALESCE(MAX(version), 0)").Scan(&versionNo).Error
	return versionNo + 1, err
}

func (s *store) GetDocumentVersionByRAGFlowDocument(ctx context.Context, tenantID, ragflowDocumentID string) (*model.DocumentVersion, error) {
	if ragflowDocumentID == "" {
		return nil, nil
	}
	var version model.DocumentVersion
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND ragflow_document_id = ?", tenantID, ragflowDocumentID,
	).Order("version DESC").First(&version).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &version, nil
}

func (s *store) ListLatestVersionPublishAttempts(ctx context.Context, tenantID string, logicalDocumentIDs []string) (map[string]model.VersionPublishAttempt, error) {
	latest := make(map[string]model.VersionPublishAttempt, len(logicalDocumentIDs))
	if len(logicalDocumentIDs) == 0 {
		return latest, nil
	}
	rows := make([]model.VersionPublishAttempt, 0, len(logicalDocumentIDs))
	if err := s.WithContext(ctx).Where(
		"tenant_id = ? AND logical_document_id IN ?", tenantID, logicalDocumentIDs,
	).Order("created_at DESC, id DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		if _, seen := latest[row.LogicalDocumentID]; !seen {
			latest[row.LogicalDocumentID] = row
		}
	}
	return latest, nil
}

func (s *store) ListGovernanceDocumentVersions(ctx context.Context, tenantID, logicalDocumentID string) ([]model.DocumentVersion, error) {
	versions := make([]model.DocumentVersion, 0)
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND logical_document_id = ? AND status IN (?)",
		tenantID, logicalDocumentID,
		[]string{model.DocumentVersionPublishing, model.DocumentVersionActive, model.DocumentVersionSuperseded},
	).Find(&versions).Error
	return versions, err
}

func (s *store) ListDocumentVersionsByDataset(ctx context.Context, tenantID, datasetID string) ([]model.DocumentVersion, error) {
	versions := make([]model.DocumentVersion, 0)
	err := s.WithContext(ctx).
		Table("rgx_document_version AS v").
		Select("v.*").
		Joins("JOIN rgx_logical_document AS d ON d.id = v.logical_document_id AND d.tenant_id = v.tenant_id").
		Where("v.tenant_id = ? AND d.dataset_id = ?", tenantID, datasetID).
		Order("v.logical_document_id, v.version").
		Find(&versions).Error
	return versions, err
}

func (s *store) ListOpenVersionPublishAttempts(ctx context.Context, tenantID string, logicalDocumentIDs []string) (map[string]model.VersionPublishAttempt, error) {
	open := make(map[string]model.VersionPublishAttempt, len(logicalDocumentIDs))
	if len(logicalDocumentIDs) == 0 {
		return open, nil
	}
	rows := make([]model.VersionPublishAttempt, 0, len(logicalDocumentIDs))
	if err := s.WithContext(ctx).Where(
		"tenant_id = ? AND logical_document_id IN ? AND state IN (?)",
		tenantID, logicalDocumentIDs, model.OpenVersionPublishStates(),
	).Order("created_at DESC, id DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		if _, seen := open[row.LogicalDocumentID]; !seen {
			open[row.LogicalDocumentID] = row
		}
	}
	return open, nil
}

func (s *store) ListOpenVersionPublishAttemptsByDataset(ctx context.Context, tenantID, datasetID string) ([]model.VersionPublishAttempt, error) {
	attempts := make([]model.VersionPublishAttempt, 0)
	err := s.WithContext(ctx).
		Table("rgx_version_publish_attempt AS a").
		Select("a.*").
		Joins("JOIN rgx_logical_document AS d ON d.id = a.logical_document_id AND d.tenant_id = a.tenant_id").
		Where("a.tenant_id = ? AND d.dataset_id = ? AND a.state IN (?)", tenantID, datasetID, model.OpenVersionPublishStates()).
		Order("a.updated_at ASC, a.id ASC").
		Find(&attempts).Error
	return attempts, err
}

func (s *store) ListDraftDocumentVersionsByDataset(ctx context.Context, tenantID, datasetID string) ([]model.DocumentVersion, error) {
	versions := make([]model.DocumentVersion, 0)
	err := s.WithContext(ctx).
		Table("rgx_document_version AS v").
		Select("v.*").
		Joins("JOIN rgx_logical_document AS d ON d.id = v.logical_document_id AND d.tenant_id = v.tenant_id").
		Where("v.tenant_id = ? AND d.dataset_id = ? AND v.status = ?", tenantID, datasetID, model.DocumentVersionDraft).
		Order("v.created_at ASC, v.id ASC").
		Find(&versions).Error
	return versions, err
}

func (s *store) UpdateDocumentVersion(ctx context.Context, version *model.DocumentVersion) error {
	return s.WithContext(ctx).Save(version).Error
}

func (s *store) UpdateDocumentVersionStatus(ctx context.Context, tenantID, id, from, to string) (bool, error) {
	result := s.WithContext(ctx).Model(&model.DocumentVersion{}).
		Where("tenant_id = ? AND id = ? AND status = ?", tenantID, id, from).
		Update("status", to)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

func (s *store) GetVersionFilterPolicy(ctx context.Context, tenantID string) (*model.VersionFilterPolicy, error) {
	var policy model.VersionFilterPolicy
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).First(&policy).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &policy, nil
}

func (s *store) UpsertVersionFilterPolicy(ctx context.Context, policy *model.VersionFilterPolicy) error {
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"max_pushdown_ids":  policy.MaxPushdownIDs,
			"max_request_bytes": policy.MaxRequestBytes,
			"updated_at":        policy.UpdatedAt,
		}),
	}).Create(policy).Error
}

func (s *store) GetActiveDocumentVersion(ctx context.Context, tenantID, logicalDocumentID string) (*model.DocumentVersion, error) {
	var version model.DocumentVersion
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND logical_document_id = ? AND status = ?",
		tenantID, logicalDocumentID, model.DocumentVersionActive,
	).First(&version).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &version, nil
}

func (s *store) CreateVersionPublishAttempt(ctx context.Context, attempt *model.VersionPublishAttempt) error {
	return s.WithContext(ctx).Create(attempt).Error
}

func (s *store) GetVersionPublishAttempt(ctx context.Context, tenantID, id string) (*model.VersionPublishAttempt, error) {
	var attempt model.VersionPublishAttempt
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&attempt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &attempt, nil
}

func (s *store) GetOpenVersionPublishAttempt(ctx context.Context, tenantID, logicalDocumentID string) (*model.VersionPublishAttempt, error) {
	var attempt model.VersionPublishAttempt
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND logical_document_id = ? AND state IN (?)",
		tenantID, logicalDocumentID, model.OpenVersionPublishStates(),
	).First(&attempt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &attempt, nil
}

func (s *store) UpdateVersionPublishAttempt(ctx context.Context, attempt *model.VersionPublishAttempt) error {
	return s.WithContext(ctx).Save(attempt).Error
}

func (s *store) ListDocumentVersionsByRAGFlowDocuments(ctx context.Context, tenantID string, documentIDs []string) ([]model.DocumentVersion, error) {
	versions := make([]model.DocumentVersion, 0, len(documentIDs))
	if len(documentIDs) == 0 {
		return versions, nil
	}
	if err := s.WithContext(ctx).Where(
		"tenant_id = ? AND ragflow_document_id IN ?", tenantID, documentIDs,
	).Find(&versions).Error; err != nil {
		return nil, err
	}
	return versions, nil
}

func (s *store) ListDocumentVersionsByIDs(ctx context.Context, tenantID string, ids []string) ([]model.DocumentVersion, error) {
	versions := make([]model.DocumentVersion, 0, len(ids))
	if len(ids) == 0 {
		return versions, nil
	}
	if err := s.WithContext(ctx).Where("tenant_id = ? AND id IN ?", tenantID, ids).Find(&versions).Error; err != nil {
		return nil, err
	}
	return versions, nil
}

func (s *store) ListVersionPublishAttempts(ctx context.Context, tenantID, logicalDocumentID string, page, pageSize int) ([]model.VersionPublishAttempt, int64, error) {
	return listTenantPage(
		ctx, s.DB, &[]model.VersionPublishAttempt{},
		"tenant_id = ? AND logical_document_id = ?", "created_at DESC, id DESC",
		page, pageSize, tenantID, logicalDocumentID,
	)
}

func (s *store) ListVersionPublishAttemptsByEnginePhase(ctx context.Context, enginePhase string, limit int) ([]model.VersionPublishAttempt, error) {
	if !model.IsVersionPublishStep(enginePhase) {
		// An unknown phase is a caller bug, not an empty page: returning nothing would
		// make a typo look like "no cleanup debt", which is the one answer a sweep
		// must never invent.
		return nil, fmt.Errorf("unknown version publish engine phase %q", enginePhase)
	}
	if limit <= 0 {
		limit = 1
	}
	attempts := make([]model.VersionPublishAttempt, 0, limit)
	err := s.WithContext(ctx).
		Where("engine_phase = ?", enginePhase).
		Order("updated_at ASC, id ASC").
		Limit(limit).
		Find(&attempts).Error
	return attempts, err
}

func (s *store) ClaimDueVersionPublishAttempts(ctx context.Context, limit int, now time.Time, idleFor, leaseDuration time.Duration) ([]model.VersionPublishAttempt, error) {
	if limit <= 0 {
		limit = 1
	}
	if idleFor < 0 {
		idleFor = 0
	}
	if leaseDuration <= 0 {
		leaseDuration = time.Minute
	}
	attempts := make([]model.VersionPublishAttempt, 0, limit)
	err := s.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Model(&model.VersionPublishAttempt{}).
			Where("state IN (?) AND blocked_reason = '' AND (claim_expires_at IS NULL OR claim_expires_at <= ?) AND updated_at <= ?",
				[]string{model.VersionPublishPreparing, model.VersionPublishRAGFlowUpdate},
				now, now.Add(-idleFor),
			).
			Order("updated_at ASC, id ASC").
			Limit(limit).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		expiresAt := now.Add(leaseDuration)
		claimedIDs := make([]string, 0, len(ids))
		for _, attemptID := range ids {
			result := tx.Model(&model.VersionPublishAttempt{}).
				Where("id = ? AND state IN (?) AND blocked_reason = '' AND (claim_expires_at IS NULL OR claim_expires_at <= ?)",
					attemptID,
					[]string{model.VersionPublishPreparing, model.VersionPublishRAGFlowUpdate},
					now,
				).
				Updates(map[string]interface{}{
					"claimed_at":       now,
					"claim_expires_at": expiresAt,
					"updated_at":       now,
				})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 1 {
				claimedIDs = append(claimedIDs, attemptID)
			}
		}
		if len(claimedIDs) == 0 {
			return nil
		}
		return tx.Where("id IN ?", claimedIDs).Order("updated_at ASC, id ASC").Find(&attempts).Error
	})
	if err != nil {
		return nil, err
	}
	return attempts, nil
}

func (s *store) RetryVersionPublishAttempt(ctx context.Context, id string, attempts int, lastError string, now time.Time) error {
	return s.WithContext(ctx).Model(&model.VersionPublishAttempt{}).
		Where("id = ? AND state IN (?)", id,
			[]string{model.VersionPublishPreparing, model.VersionPublishRAGFlowUpdate},
		).
		Updates(map[string]interface{}{
			"attempts":         attempts,
			"last_error":       lastError,
			"claimed_at":       nil,
			"claim_expires_at": nil,
			"updated_at":       now,
		}).Error
}

func (s *store) CreateOutboxEvent(ctx context.Context, event *model.OutboxEvent) error {
	return s.WithContext(ctx).Create(event).Error
}

func (s *store) GetMemoryDispatchOutboxEvent(
	ctx context.Context, tenantID, id string,
) (*model.OutboxEvent, error) {
	var event model.OutboxEvent
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND id = ? AND event_type = ? AND aggregate_type = ?",
			tenantID, id, model.EventTypeMemoryOperationDispatch, model.AggregateTypeMemoryOperation).
		First(&event).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &event, nil
}

func (s *store) ListOutboxEvents(
	ctx context.Context, tenantID string, filter OutboxEventFilter, page, pageSize int,
) ([]OutboxEventView, int64, error) {
	query := s.WithContext(ctx).Model(&model.OutboxEvent{}).Where("tenant_id = ?", tenantID)
	if filter.EventType != "" {
		query = query.Where("event_type = ?", filter.EventType)
	}
	if filter.AggregateType != "" {
		query = query.Where("aggregate_type = ?", filter.AggregateType)
	}
	switch filter.Status {
	case OutboxEventStatusPublished:
		query = query.Where("published_at IS NOT NULL")
	case OutboxEventStatusPending:
		query = query.Where("published_at IS NULL AND attempts <= 0")
	case OutboxEventStatusRetrying:
		query = query.Where("published_at IS NULL AND attempts > 0")
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	events := make([]model.OutboxEvent, 0, limit)
	if err := query.Order("occurred_at DESC, id DESC").Offset(offset).Limit(limit).Find(&events).Error; err != nil {
		return nil, 0, err
	}
	views := make([]OutboxEventView, 0, len(events))
	for index := range events {
		views = append(views, *outboxEventView(&events[index]))
	}
	return views, total, nil
}

func (s *store) GetOutboxEvent(ctx context.Context, tenantID, id string) (*OutboxEventView, error) {
	event := &model.OutboxEvent{}
	if err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(event).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return outboxEventView(event), nil
}

func (s *store) RetryOutboxEventForTenant(ctx context.Context, tenantID, id string, now time.Time) (*OutboxEventView, bool, error) {
	updateResult := s.WithContext(ctx).Model(&model.OutboxEvent{}).
		Where("tenant_id = ? AND id = ? AND published_at IS NULL", tenantID, id).
		Updates(map[string]interface{}{
			"next_retry_at":    now,
			"claimed_at":       nil,
			"claim_expires_at": nil,
			"updated_at":       now,
		})
	if updateResult.Error != nil {
		return nil, false, updateResult.Error
	}
	if updateResult.RowsAffected == 1 {
		view, err := s.GetOutboxEvent(ctx, tenantID, id)
		if err != nil || view == nil {
			return nil, false, err
		}
		return view, true, nil
	}
	return nil, false, nil
}

func (s *store) ClaimOutboxEvents(ctx context.Context, limit int, now time.Time, leaseDuration time.Duration) ([]model.OutboxEvent, error) {
	if limit <= 0 {
		limit = 1
	}
	if leaseDuration <= 0 {
		leaseDuration = time.Minute
	}
	events := make([]model.OutboxEvent, 0, limit)
	err := s.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Model(&model.OutboxEvent{}).
			Where("published_at IS NULL AND (next_retry_at IS NULL OR next_retry_at <= ?) AND (claim_expires_at IS NULL OR claim_expires_at <= ?)", now, now).
			Order("occurred_at ASC, id ASC").
			Limit(limit).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		expiresAt := now.Add(leaseDuration)
		claimedIDs := make([]string, 0, len(ids))
		for _, eventID := range ids {
			result := tx.Model(&model.OutboxEvent{}).
				Where("id = ? AND published_at IS NULL AND (claim_expires_at IS NULL OR claim_expires_at <= ?)", eventID, now).
				Updates(map[string]interface{}{
					"claimed_at":       now,
					"claim_expires_at": expiresAt,
					"updated_at":       now,
				})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 1 {
				claimedIDs = append(claimedIDs, eventID)
			}
		}
		if len(claimedIDs) == 0 {
			return nil
		}
		return tx.Where("id IN ?", claimedIDs).Order("occurred_at ASC, id ASC").Find(&events).Error
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

func (s *store) MarkOutboxEventPublished(ctx context.Context, id string, now time.Time, result string) (bool, error) {
	dbResult := s.WithContext(ctx).Model(&model.OutboxEvent{}).
		Where("id = ? AND published_at IS NULL", id).
		Updates(map[string]interface{}{
			"published_at":     now,
			"result":           result,
			"claimed_at":       nil,
			"claim_expires_at": nil,
			"updated_at":       now,
		})
	if dbResult.Error != nil {
		return false, dbResult.Error
	}
	return dbResult.RowsAffected == 1, nil
}

// MarkDocumentVersionImpact is shared by the published and ingested-activation
// outbox consumers: both mean "the bytes behind this logical document changed",
// so every evaluation dependency on it becomes stale, and both settle the event
// in the same transaction as the evidence update.
func (s *store) MarkDocumentVersionImpact(
	ctx context.Context, tenantID, eventID, logicalDocumentID string, now time.Time,
	buildResult func(affected int64) (string, error),
) (int64, bool, error) {
	var affected int64
	var published bool
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		dependencyEvidence := tx.Model(&model.EvalCaseDependency{}).
			Select("eval_case_evidence_id").
			Where("tenant_id = ? AND logical_document_id = ?", tenantID, logicalDocumentID)
		updateResult := tx.Model(&model.EvalCaseEvidence{}).
			Where("tenant_id = ? AND id IN (?)", tenantID, dependencyEvidence).
			Updates(map[string]interface{}{
				"stale_status":      model.EvidenceStatusStale,
				"stale_detected_at": now,
			})
		if updateResult.Error != nil {
			return updateResult.Error
		}
		affected = updateResult.RowsAffected

		result, encodeErr := buildResult(affected)
		if encodeErr != nil {
			return encodeErr
		}

		markResult := tx.Model(&model.OutboxEvent{}).
			Where("id = ? AND tenant_id = ? AND published_at IS NULL", eventID, tenantID).
			Updates(map[string]interface{}{
				"published_at":     now,
				"result":           result,
				"claimed_at":       nil,
				"claim_expires_at": nil,
				"updated_at":       now,
			})
		if markResult.Error != nil {
			return markResult.Error
		}
		published = markResult.RowsAffected == 1
		if !published {
			return fmt.Errorf("outbox event %s was not claimable for tenant %s", eventID, tenantID)
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return affected, published, nil
}

func (s *store) RetryOutboxEvent(ctx context.Context, id string, attempts int, nextRetryAt time.Time, lastError string) error {
	return s.WithContext(ctx).Model(&model.OutboxEvent{}).
		Where("id = ? AND published_at IS NULL", id).
		Updates(map[string]interface{}{
			"attempts":         attempts,
			"next_retry_at":    nextRetryAt,
			"claimed_at":       nil,
			"claim_expires_at": nil,
			"last_error":       lastError,
			"updated_at":       time.Now().UTC(),
		}).Error
}
