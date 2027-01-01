// Package repository abstracts the operational (shadow) store access.
package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RawDBProvider is implemented by the production gorm-backed store so the
// service layer can reach the underlying *sql.DB pool — e.g. for the platform
// default-model advisory lock (doc/269 §4.2). Tests backed by a fake store
// simply don't implement it; callers degrade to the in-process path.
type RawDBProvider interface {
	RawDB() *sql.DB
}

// Store groups the repository interfaces used by services.
type Store interface {
	TenantRepo
	UserRepo
	OIDCRepo
	DatasetRepo
	ModelDefaultRepo
	Close() error
	WithinTransaction(ctx context.Context, operation func(tx Store) error) error
	RoleRepo
	ModelProviderRepo
	ModelRouteRepo
	APIKeyRepo
	AuditRepo
	DataScopeRepo
	AttachmentTicketRepo
	TaskRepo
	JobRepo
	QuotaRepo
	TeamRepo
	UserTeamRepo
	ProjectRepo
	RefreshTokenRepo
	TeamProjectRepo
	ChatShadowRepo
	FeedbackRepo
	KnowledgeOpsRepo
	// ChatCitationAuditRepo is QA-2's weekly sample (doc/301 T19). It rides the
	// knowledge-ops domain, but it is its own interface so the queue repository
	// cannot grow a second, unrelated aggregate surface.
	ChatCitationAuditRepo
	// GatewayBillingReconcileRepo is the daily four-ledger check (doc/301 T21).
	// It reads the gateway's own ledgers and writes only its own two tables, which
	// is what keeps it honest: a reconciliation that could edit the books it audits
	// would be able to make itself agree.
	GatewayBillingReconcileRepo
	SearchAppShadowRepo
	MemoryShadowRepo
	AgentShadowRepo
	AssistantCatalogRepo
	ConversationRouteRepo
	RetentionRepo
	ApprovalRepo
	ActingContextRepo
	ApprovalOperationRepo
	AlertRepo
	AuditAnchorRepo
	GovernanceRepo
	KnowledgeGovernanceRepo
	KnowledgeLifecycleRepo
	KnowledgeQualityRepo
	QualityOpsRepo
	ReleaseGovernanceRepo
	AssistantReleaseRepo
	EnterpriseConnectionRepo
	ModelRoutePinRepo
	ResourceSyncRepo
	SettingRevisionRepo
	AnswerDeliveryRepo
	ReportRepo
	ReportAssuranceRepo
	KnowledgeImpactRepo
	KnowledgeAssetRepo
	DocumentGovernanceRepo
	GovernanceDictionaryRepo
	GovernanceSchemaRepo
	ParserPolicyRepo
	ParseQualityRepo
	DocumentVersionRepo
	ToolRegistryRepo
	SourceRoutingRuleRepo
	DBConnectionRepo
	QueryTemplateRepo
	KnowledgeStrategyRepo
	KnowledgeCompilationRepo
	MemoryPolicyRepo
	ConversationContextRepo
	ReleaseGateRuntimeEvidenceRepo
	// ChangeEventRepo is doc/306 P0b's event ledger (doc/develop/340). It is its own
	// interface because the head row is a serialization point, not a CRUD table: a
	// repository that could read the head without allocating from it would be a way
	// around the sequence discipline.
	ChangeEventRepo
	// IncrementalScanRepo is doc/340 S4's transaction boundary: a scan's events
	// and its checkpoint commit together or not at all. It is its own interface
	// because a commit path that could move the checkpoint without the events
	// (or the reverse) would be a way around the one invariant it enforces.
	IncrementalScanRepo
	FactGuardRepo
	ConnectorRepo
	// SourceSnapshotRepo is doc/306 §11.6's completeness proof. It is separate
	// from ConnectorRepo because a snapshot is evidence about one scan, not state
	// of the binding: the connector's own row must stay small and stable while the
	// evidence grows one row per run.
	SourceSnapshotRepo
	// SourceMappingRepo owns the versioned field mapping of a structured source
	// (doc/306 §11.3). It is separate from ConnectorRepo because a binding may map
	// several objects, and a mapping row is versioned and previewed independently of
	// the binding's schedule and credential.
	SourceMappingRepo
	// FreshnessPolicyRepo owns the workspace's freshness promise and its per-dataset
	// overrides (doc/306 §11.5, G4 in doc/412). It is its own interface because
	// precedence between the two scopes is decided one level up, in the service that
	// reads both rows — a repository that resolved would be a second place the rule
	// is written down.
	FreshnessPolicyRepo
	// SensitivityRoutingPolicyRepo is the grading → routing rule store
	// (doc/develop/419 row 11, G8 in doc/412). One rule per sensitivity level; the
	// decision chain itself lives in the service, this only reads and writes rows.
	SensitivityRoutingPolicyRepo
	// NotificationRepo is the user-level notification centre (doc/develop/419 row
	// 6, G13 in doc/412): inbox rows, per-user switches, digest tokens.
	NotificationRepo
	TrialRunRepo
	KnowledgeTagRepo
	ConversationOpsRepo
}

// ConversationAgentListFilter is kept beside the repository aggregate to avoid
// service-layer knowledge of provider pagination fields.
func ConversationAgentListFilter(page, pageSize int) ragflow.ListAgentsFilter {
	return ragflow.ListAgentsFilter{Page: page, PageSize: pageSize}
}

// TenantRepo persists tenants.
type TenantRepo interface {
	CreateTenant(ctx context.Context, t *model.Tenant) error
	GetTenant(ctx context.Context, id string) (*model.Tenant, error)
	GetTenantByName(ctx context.Context, name string) (*model.Tenant, error)
	ListTenants(ctx context.Context, page, pageSize int, filter TenantFilter) ([]model.Tenant, int64, error)
	ListTenantsForScope(ctx context.Context, scopeAll bool, tenantIDs []string, page, pageSize int, filter TenantFilter) ([]model.Tenant, int64, error)
	UpdateTenant(ctx context.Context, t *model.Tenant) error
	CountTenants(ctx context.Context) (int64, error)
	ListAllTenants(ctx context.Context) ([]model.Tenant, error)
	DeleteTenant(ctx context.Context, tenantID string) error
}

// UserRepo persists users.
type UserRepo interface {
	CreateUser(ctx context.Context, u *model.User) error
	GetUserByUsername(ctx context.Context, username string) (*model.User, error)
	GetUserByEmail(ctx context.Context, email string) (*model.User, error)
	GetUser(ctx context.Context, id string) (*model.User, error)
	ListUsers(ctx context.Context, page, pageSize int, filter UserFilter) ([]model.User, int64, error)
	ListUsersByTenant(ctx context.Context, tenantID string, page, pageSize int, filter UserFilter) ([]model.User, int64, error)
	CountActiveUsersByTenantAndRole(ctx context.Context, tenantID, role string) (int64, error)
	UpdateUser(ctx context.Context, u *model.User) error
	CountUsers(ctx context.Context) (int64, error)
	CountUsersByTenant(ctx context.Context, tenantID string) (int64, error)
	DeleteUser(ctx context.Context, userID string) error
}

// DatasetRepo persists RAGFlow dataset links.
type DatasetRepo interface {
	CreateDatasetLink(ctx context.Context, d *model.DatasetLink) error
	GetDatasetLink(ctx context.Context, tenantID, id string) (*model.DatasetLink, error)
	GetDatasetLinkByEngineID(ctx context.Context, tenantID, engineID string) (*model.DatasetLink, error)
	// ListDatasetLinksByIDs resolves a known set of ids in one read. It exists because a
	// surface that has to name N datasets (the queue feed, doc/develop/344) must not turn
	// naming them into N queries; ids with no row are simply absent from the result, which
	// is how the caller learns a dataset is gone.
	ListDatasetLinksByIDs(ctx context.Context, tenantID string, ids []string) ([]model.DatasetLink, error)
	GetDatasetLinkByName(ctx context.Context, tenantID, name, excludeID string) (*model.DatasetLink, error)
	GetDatasetLinkForScope(ctx context.Context, scopeAll bool, tenantIDs []string, id string) (*model.DatasetLink, error)
	GetRAGFlowDatasetLinkForScope(ctx context.Context, scopeAll bool, tenantIDs []string, ragflowID string) (*model.DatasetLink, error)
	ListByTenant(ctx context.Context, tenantID string, filter DatasetFilter) ([]model.DatasetLink, error)
	ListDatasetLinksForScope(ctx context.Context, scopeAll bool, tenantIDs []string, filter DatasetFilter) ([]model.DatasetLink, error)
	ListDatasetLinksForScopePage(ctx context.Context, scopeAll bool, tenantIDs []string, filter DatasetFilter, page, pageSize int) ([]model.DatasetLink, int64, error)
	// ListDatasetLinkSelectorsForScope and ListAllDatasetLinkSelectors load only
	// the identity/project columns needed to evaluate DataScope before the
	// authoritative list query is narrowed by the visible dataset ids.
	ListDatasetLinkSelectorsForScope(ctx context.Context, scopeAll bool, tenantIDs []string) ([]model.DatasetLink, error)
	ListAllDatasetLinkSelectors(ctx context.Context) ([]model.DatasetLink, error)
	// ListClaimedRAGFlowDatasetIDs returns the engine dataset ids already
	// linked by a tenant other than excludeTenantID. It replaces scanning the
	// whole link table merely to build the Search App picker's claimed set.
	ListClaimedRAGFlowDatasetIDs(ctx context.Context, ragflowDatasetIDs []string, excludeTenantID string) ([]string, error)
	DeleteDatasetLink(ctx context.Context, id string) error
	ListAllDatasetLinks(ctx context.Context, filter DatasetFilter) ([]model.DatasetLink, error)
	// ListUnsettledDatasetIDs returns the tenant's datasets that still have work
	// the converge pass can move (open parse task / ledger parsing / unsettled
	// change event / a source whose revision names were never reconciled). See
	// converge_scope.go for why the pass narrows to these and why a full sweep
	// still has to run periodically.
	ListUnsettledDatasetIDs(ctx context.Context, tenantID string) ([]string, error)
	// CountDatasetSharedUsage reports which chats/search apps/releases already
	// consume a dataset, so a capability check can warn before a repair.
	CountDatasetSharedUsage(ctx context.Context, tenantID, datasetID string) (DatasetUsage, error)
	// SetDatasetPushdownEnabled is the only writer of the local pushdown policy.
	SetDatasetPushdownEnabled(ctx context.Context, tenantID, datasetID string, enabled bool) error
	DeleteDatasetLinkByTenant(ctx context.Context, tenantID, id string) error
	SetDatasetProject(ctx context.Context, tenantID, id, projectID string) error
	UpdateDatasetLinkName(ctx context.Context, tenantID, id, name string) error
	UpdateDatasetLinkCompilationBudget(ctx context.Context, tenantID, id string, budget int64) error
	UpsertDatasetLink(ctx context.Context, d *model.DatasetLink) error
	CreateDocumentOwnership(ctx context.Context, ownership *model.DocumentOwnershipLink) error
	ListDocumentOwners(ctx context.Context, tenantID, datasetID string, documentIDs []string) ([]model.DocumentOwnershipLink, error)
	CountDocumentOwnership(ctx context.Context, tenantID, datasetID, uploaderID string, documentIDs []string) (int64, error)
	DeleteDocumentOwnership(ctx context.Context, tenantID, datasetID string, documentIDs []string) error
	DeleteDocumentOwnershipByDataset(ctx context.Context, tenantID, datasetID string) error
	GetIncrementalLedger(ctx context.Context, tenantID, datasetID, sourceKey string) (*model.IncrementalLedger, error)
	// FindActiveIncrementalLedger is "what do readers currently get for this source",
	// which is not the newest row once an attempt has failed (doc/306 §0.5's revert).
	FindActiveIncrementalLedger(ctx context.Context, tenantID, datasetID, sourceKey string) (*model.IncrementalLedger, error)
	ListIncrementalLedger(ctx context.Context, tenantID, datasetID string) ([]model.IncrementalLedger, error)
	// DeleteIncrementalLedgerBySourceKeyPrefix drops every revision under one identity
	// namespace (`connector:<id>:`). It exists for the one event that makes the namespace
	// permanently unreachable: the connector owning it is deleted (see the store impl).
	DeleteIncrementalLedgerBySourceKeyPrefix(ctx context.Context, tenantID, datasetID, prefix string) (int64, error)
	CreateIncrementalLedger(ctx context.Context, ledger *model.IncrementalLedger) error
	UpdateIncrementalLedger(ctx context.Context, ledger *model.IncrementalLedger) error
	// TouchIncrementalLedgerNameChecked records that the revision-name
	// reconciliation ran to completion for one ledger row, which is what takes the
	// dataset back out of the converge scope (see IncrementalLedger.NameCheckedAt).
	// A targeted update, not UpdateIncrementalLedger: the scan wrote its observation
	// of this row earlier in the pass, and this stamp must not replay that copy — or
	// bump `version` and make a concurrent settle's optimistic lock fail.
	TouchIncrementalLedgerNameChecked(ctx context.Context, id string, at time.Time) error
	GetIncrementalLedgerByDocument(ctx context.Context, tenantID, ragflowDocumentID string) (*model.IncrementalLedger, error)
	// CountLiveIncrementalLedgerByContentHash counts the sources of one tenant that still
	// own a given byte sequence. It exists so a content snapshot (doc/376) can be removed
	// only when the last owner is gone: `deleted` rows are excluded because a tombstone is a
	// record of what *was* here, and keeping the bytes of a purged source is exactly the copy
	// the purge was supposed to remove.
	CountLiveIncrementalLedgerByContentHash(ctx context.Context, tenantID, contentHash string) (int64, error)
	// CreateDocumentRowSnapshot and GetDocumentRowSnapshotByContentHash are the row
	// plane (doc/381). The key is `(tenant_id, content_hash)` and not a revision id:
	// the writer runs at upload, where the bytes exist and the revision row does not
	// yet (the engine creates it when it parses). Same bytes, same plane, one record.
	CreateDocumentRowSnapshot(ctx context.Context, row *model.DocumentRowSnapshot) error
	// GetDocumentRowSnapshotByContentHash returns nil when no plane was written for
	// these bytes. That nil is a real answer — "this source is not a table" — and the
	// diff reports it as `not_tabular` rather than as a table with no rows.
	GetDocumentRowSnapshotByContentHash(ctx context.Context, tenantID, contentHash string) (*model.DocumentRowSnapshot, error)
	CreateCitationReference(ctx context.Context, reference *model.CitationReference) error
	ListCitationReferences(ctx context.Context, tenantID, requestID string) ([]model.CitationReference, error)
	// ListCitationReferenceDocumentIDs returns the distinct cited document ids for a
	// dataset, capped and ordered, so an impact precheck can fall back to documents
	// that production traffic actually cited when no eval case names a target.
	ListCitationReferenceDocumentIDs(ctx context.Context, tenantID, datasetID string, limit int) ([]string, error)
	// ListChatCitationReferences returns a chat turn's citation evidence,
	// optionally narrowed by session, ordered by reference index then retrieval
	// time (P2 citation drawer).
	ListChatCitationReferences(ctx context.Context, tenantID, chatID, sessionID string) ([]model.CitationReference, error)
	// SumCitationImpactByDocument and SumCitationImpactByChat are the two aggregates behind
	// the citation-impact survey (doc/374, doc/306 §8.7). Both take the engine document ids
	// of one logical document's revisions: the citation row carries the engine id, so
	// alignment uses the stable identity §8.3 ranks first rather than the `revision` column.
	SumCitationImpactByDocument(ctx context.Context, tenantID string, documentIDs []string) ([]model.CitationImpactByDocument, error)
	// SumCitationImpactTotals is the same aggregate without the GROUP BY: distinct chat and
	// session counts for the whole id set, which cannot be recovered by summing the per-document
	// rows (one session may have cited two revisions).
	SumCitationImpactTotals(ctx context.Context, tenantID string, documentIDs []string) (model.CitationImpactByDocument, error)
	SumCitationImpactByChat(ctx context.Context, tenantID string, documentIDs []string, limit int) ([]model.CitationImpactByChat, error)
	CreateKnowledgeTask(ctx context.Context, task *model.KnowledgeTask) error
	GetKnowledgeTask(ctx context.Context, tenantID, taskID string, scopeAll bool) (*model.KnowledgeTask, error)
	ListKnowledgeTasks(ctx context.Context, tenantID string, scopeAll bool, page, pageSize int, filter KnowledgeTaskFilter) ([]model.KnowledgeTask, int64, error)
	UpdateKnowledgeTask(ctx context.Context, tenantID, taskID string, scopeAll bool, updates map[string]interface{}) (bool, error)
	KnowledgeTaskSummary(ctx context.Context, tenantID string, scopeAll bool) (*model.KnowledgeTaskSummary, error)
	UpsertTraceRun(ctx context.Context, run *model.TraceRun) error
	GetTraceRunByTraceID(ctx context.Context, tenantID, traceID string, scopeAll bool, scopes ...KnowledgeOpsDataScope) (*model.TraceRun, error)
	ListTraceRuns(ctx context.Context, tenantID string, scopeAll bool, page, pageSize int, filter TraceRunFilter, scopes ...KnowledgeOpsDataScope) ([]model.TraceRun, int64, error)
}

type store struct {
	*gorm.DB
	// auditLocks serializes hash-chain appends per tenant within this
	// process. Cross-process safety comes from the (tenant_id, seq) unique
	// index plus the retry loop in CreateAudit.
	auditLocks sync.Map // map[tenantID]*sync.Mutex
}

func (s *store) WithinTransaction(ctx context.Context, operation func(tx Store) error) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return operation(&store{DB: tx})
	})
}

const (
	defaultPageSize = 20
	maxPageSize     = 200
)

// paginate clamps page/pageSize defensively (defense in depth below the
// service layer) and returns the SQL offset and limit.
func paginate(page, pageSize int) (offset, limit int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = defaultPageSize
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}
	return (page - 1) * pageSize, pageSize
}

// NewStore builds a Store backed by the given GORM connection.
func NewStore(db *gorm.DB) Store { return &store{DB: db} }

// RawDB exposes the underlying database/sql pool. Calling it surfaces the
// driver name too (pgx | sqlite | mysql), which the service layer uses to pick
// the advisory-lock strategy (doc/269 §4.2, 评审 P0-1/P0-2: postgres-only).
func (s *store) RawDB() *sql.DB {
	raw, err := s.DB.DB()
	if err != nil {
		return nil
	}
	return raw
}

// lockTenant returns the unlock func for the tenant's audit-append mutex.
func (s *store) lockTenant(tenantID string) func() {
	v, _ := s.auditLocks.LoadOrStore(tenantID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *store) Close() error {
	raw, err := s.DB.DB()
	if err != nil {
		return err
	}
	return raw.Close()
}

func (s *store) CreateTenant(ctx context.Context, t *model.Tenant) error {
	return s.WithContext(ctx).Create(t).Error
}

func (s *store) GetTenant(ctx context.Context, id string) (*model.Tenant, error) {
	var t model.Tenant
	err := s.WithContext(ctx).Where("id = ?", id).First(&t).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &t, err
}

func (s *store) GetTenantByName(ctx context.Context, name string) (*model.Tenant, error) {
	var t model.Tenant
	err := s.WithContext(ctx).Where("LOWER(name) = LOWER(?)", name).First(&t).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &t, err
}

func (s *store) ListTenants(ctx context.Context, page, pageSize int, filter TenantFilter) ([]model.Tenant, int64, error) {
	var tenants []model.Tenant
	var total int64
	q := s.WithContext(ctx).Model(&model.Tenant{})
	if filter.Type == "" {
		q = q.Where("type <> ?", model.TenantTypePlatform)
	} else {
		q = q.Where("type = ?", filter.Type)
	}
	if filter.Name != "" {
		q = q.Where("name LIKE ? ESCAPE '\\'", likePattern(filter.Name))
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if t, ok := parseFilterDate(filter.CreatedFrom); ok {
		q = q.Where("created_at >= ?", t)
	}
	if t, ok := parseFilterDate(filter.CreatedTo); ok {
		// created_to is exclusive: shift to end of day for date-only input
		if filter.CreatedTo != t.Format(time.RFC3339) {
			t = t.AddDate(0, 0, 1)
		}
		q = q.Where("created_at < ?", t)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.
		Order("created_at DESC").
		Offset(offset).
		Limit(limit).
		Find(&tenants).Error
	return tenants, total, err
}

func (s *store) ListTenantsForScope(ctx context.Context, scopeAll bool, tenantIDs []string, page, pageSize int, filter TenantFilter) ([]model.Tenant, int64, error) {
	var tenants []model.Tenant
	var total int64
	q := s.WithContext(ctx).Model(&model.Tenant{}).Where("type <> ?", model.TenantTypePlatform)
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return tenants, 0, nil
		}
		q = q.Where("id IN ?", tenantIDs)
	}
	if filter.Name != "" {
		q = q.Where("name LIKE ? ESCAPE '\\'", likePattern(filter.Name))
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if t, ok := parseFilterDate(filter.CreatedFrom); ok {
		q = q.Where("created_at >= ?", t)
	}
	if t, ok := parseFilterDate(filter.CreatedTo); ok {
		if filter.CreatedTo != t.Format(time.RFC3339) {
			t = t.AddDate(0, 0, 1)
		}
		q = q.Where("created_at < ?", t)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.Order("created_at DESC").Offset(offset).Limit(limit).Find(&tenants).Error
	return tenants, total, err
}

func (s *store) UpdateTenant(ctx context.Context, t *model.Tenant) error {
	return s.WithContext(ctx).Save(t).Error
}

func (s *store) CreateUser(ctx context.Context, u *model.User) error {
	return s.WithContext(ctx).Create(u).Error
}

func (s *store) GetUserByUsername(ctx context.Context, username string) (*model.User, error) {
	var u model.User
	err := s.WithContext(ctx).Where("LOWER(username) = LOWER(?)", username).First(&u).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &u, err
}

func (s *store) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	var u model.User
	err := s.WithContext(ctx).Where("LOWER(email) = LOWER(?)", email).First(&u).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &u, err
}

func (s *store) GetUser(ctx context.Context, id string) (*model.User, error) {
	var u model.User
	err := s.WithContext(ctx).Where("id = ?", id).First(&u).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &u, err
}

func (s *store) ListUsers(ctx context.Context, page, pageSize int, filter UserFilter) ([]model.User, int64, error) {
	var users []model.User
	var total int64
	q := s.WithContext(ctx).Model(&model.User{})
	if filter.TenantID != "" {
		q = q.Where("tenant_id = ?", filter.TenantID)
	}
	if filter.Username != "" {
		q = q.Where("username LIKE ? ESCAPE '\\'", likePattern(filter.Username))
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if filter.Role != "" {
		q = q.Where("role = ?", filter.Role)
	}
	if t, ok := parseFilterDate(filter.CreatedFrom); ok {
		q = q.Where("created_at >= ?", t)
	}
	if t, ok := parseFilterDate(filter.CreatedTo); ok {
		if filter.CreatedTo != t.Format(time.RFC3339) {
			t = t.AddDate(0, 0, 1)
		}
		q = q.Where("created_at < ?", t)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.
		Order("created_at DESC").
		Offset(offset).
		Limit(limit).
		Find(&users).Error
	return users, total, err
}

func (s *store) CreateDatasetLink(ctx context.Context, d *model.DatasetLink) error {
	return s.WithContext(ctx).Create(d).Error
}

func (s *store) GetDatasetLinkByName(ctx context.Context, tenantID, name, excludeID string) (*model.DatasetLink, error) {
	var d model.DatasetLink
	q := s.WithContext(ctx).Where("tenant_id = ? AND LOWER(name) = LOWER(?)", tenantID, name)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err := q.First(&d).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &d, err
}

func (s *store) GetDatasetLink(ctx context.Context, tenantID, id string) (*model.DatasetLink, error) {
	var d model.DatasetLink
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&d).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &d, err
}

// GetDatasetLinkByEngineID resolves a tenant-linked dataset by the shared engine id.
func (s *store) GetDatasetLinkByEngineID(ctx context.Context, tenantID, engineID string) (*model.DatasetLink, error) {
	var d model.DatasetLink
	err := s.WithContext(ctx).Where("tenant_id = ? AND ragflow_dataset_id = ?", tenantID, engineID).First(&d).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &d, err
}

// ListDatasetLinksByIDs is GetDatasetLink for a set, in one query. An empty id list returns
// an empty slice rather than every link in the tenant: "nothing to resolve" and "everything"
// must never be the same request.
func (s *store) ListDatasetLinksByIDs(ctx context.Context, tenantID string, ids []string) ([]model.DatasetLink, error) {
	links := make([]model.DatasetLink, 0, len(ids))
	if len(ids) == 0 {
		return links, nil
	}
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Find(&links).Error
	if err != nil {
		return nil, err
	}
	return links, nil
}

func (s *store) GetDatasetLinkForScope(ctx context.Context, scopeAll bool, tenantIDs []string, id string) (*model.DatasetLink, error) {
	var d model.DatasetLink
	q := s.WithContext(ctx).Where("id = ?", id)
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return nil, nil
		}
		q = q.Where("tenant_id IN ?", tenantIDs)
	}
	if err := q.First(&d).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &d, nil
}
func (s *store) GetRAGFlowDatasetLinkForScope(
	ctx context.Context, scopeAll bool, tenantIDs []string, ragflowID string,
) (*model.DatasetLink, error) {
	var d model.DatasetLink
	q := s.WithContext(ctx).Where("ragflow_dataset_id = ?", ragflowID)
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return nil, nil
		}
		q = q.Where("tenant_id IN ?", tenantIDs)
	}
	err := q.Order("tenant_id ASC").First(&d).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &d, err
}

func applyDatasetFilter(q *gorm.DB, filter DatasetFilter) (*gorm.DB, bool) {
	if filter.RestrictDatasetIDs {
		if len(filter.DatasetIDs) == 0 {
			return q, true
		}
		q = q.Where("id IN ?", filter.DatasetIDs)
	}
	if filter.Name != "" {
		q = q.Where("name LIKE ? ESCAPE '\\'", likePattern(filter.Name))
	}
	if filter.TagID != "" {
		q = q.Where("EXISTS (SELECT 1 FROM rgx_dataset_tag dt WHERE dt.dataset_id = rgx_dataset_link.id AND dt.tenant_id = rgx_dataset_link.tenant_id AND dt.tag_id = ?)", filter.TagID)
	}
	if t, ok := parseFilterDate(filter.CreatedFrom); ok {
		q = q.Where("created_at >= ?", t)
	}
	if t, ok := parseFilterDate(filter.CreatedTo); ok {
		if filter.CreatedTo != t.Format(time.RFC3339) {
			t = t.AddDate(0, 0, 1)
		}
		q = q.Where("created_at < ?", t)
	}
	return q, false
}

func (s *store) ListByTenant(ctx context.Context, tenantID string, filter DatasetFilter) ([]model.DatasetLink, error) {
	var links []model.DatasetLink
	q := s.WithContext(ctx).Where("tenant_id = ?", tenantID)
	q, empty := applyDatasetFilter(q, filter)
	if empty {
		return links, nil
	}
	err := q.Find(&links).Error
	return links, err
}

func (s *store) ListDatasetLinksForScope(ctx context.Context, scopeAll bool, tenantIDs []string, filter DatasetFilter) ([]model.DatasetLink, error) {
	var links []model.DatasetLink
	q := s.WithContext(ctx).Model(&model.DatasetLink{})
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return links, nil
		}
		q = q.Where("tenant_id IN ?", tenantIDs)
	}
	if filter.TenantID != "" {
		q = q.Where("tenant_id = ?", filter.TenantID)
	}
	q, empty := applyDatasetFilter(q, filter)
	if empty {
		return links, nil
	}
	err := q.Find(&links).Error
	return links, err
}

func (s *store) ListDatasetLinkSelectorsForScope(ctx context.Context, scopeAll bool, tenantIDs []string) ([]model.DatasetLink, error) {
	var links []model.DatasetLink
	q := s.WithContext(ctx).Model(&model.DatasetLink{}).Select("id", "tenant_id", "project_id")
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return links, nil
		}
		q = q.Where("tenant_id IN ?", tenantIDs)
	}
	err := q.Find(&links).Error
	return links, err
}

func (s *store) ListAllDatasetLinkSelectors(ctx context.Context) ([]model.DatasetLink, error) {
	var links []model.DatasetLink
	err := s.WithContext(ctx).Model(&model.DatasetLink{}).Select("id", "tenant_id", "project_id").Find(&links).Error
	return links, err
}

func (s *store) ListClaimedRAGFlowDatasetIDs(ctx context.Context, ragflowDatasetIDs []string, excludeTenantID string) ([]string, error) {
	claimed := make([]string, 0)
	if len(ragflowDatasetIDs) == 0 {
		return claimed, nil
	}
	q := s.WithContext(ctx).Model(&model.DatasetLink{}).
		Where("ragflow_dataset_id IN ? AND ragflow_dataset_id <> ''", ragflowDatasetIDs)
	if excludeTenantID = strings.TrimSpace(excludeTenantID); excludeTenantID != "" {
		q = q.Where("tenant_id <> ?", excludeTenantID)
	}
	err := q.Distinct("ragflow_dataset_id").Pluck("ragflow_dataset_id", &claimed).Error
	return claimed, err
}

func (s *store) ListDatasetLinksForScopePage(ctx context.Context, scopeAll bool, tenantIDs []string, filter DatasetFilter, page, pageSize int) ([]model.DatasetLink, int64, error) {
	var links []model.DatasetLink
	var total int64
	q := s.WithContext(ctx).Model(&model.DatasetLink{})
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return links, 0, nil
		}
		q = q.Where("tenant_id IN ?", tenantIDs)
	}
	if filter.TenantID != "" {
		q = q.Where("tenant_id = ?", filter.TenantID)
	}
	q, empty := applyDatasetFilter(q, filter)
	if empty {
		return links, 0, nil
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.Order("created_at DESC").Offset(offset).Limit(limit).Find(&links).Error
	return links, total, err
}

func (s *store) DeleteDatasetLink(ctx context.Context, id string) error {
	return s.WithContext(ctx).Where("id = ?", id).Delete(&model.DatasetLink{}).Error
}

func (s *store) ListAllDatasetLinks(ctx context.Context, filter DatasetFilter) ([]model.DatasetLink, error) {
	var list []model.DatasetLink
	q := s.WithContext(ctx).Model(&model.DatasetLink{})
	if filter.TenantID != "" {
		q = q.Where("tenant_id = ?", filter.TenantID)
	}
	q, empty := applyDatasetFilter(q, filter)
	if empty {
		return list, nil
	}
	err := q.Find(&list).Error
	return list, err
}

func (s *store) DeleteDatasetLinkByTenant(ctx context.Context, tenantID, id string) error {
	return s.WithContext(ctx).Where("id = ? AND tenant_id = ?", id, tenantID).Delete(&model.DatasetLink{}).Error
}

func (s *store) SetDatasetProject(ctx context.Context, tenantID, id, projectID string) error {
	return s.WithContext(ctx).Model(&model.DatasetLink{}).
		Where("id = ? AND tenant_id = ?", id, tenantID).Update("project_id", projectID).Error
}

func (s *store) UpdateDatasetLinkName(ctx context.Context, tenantID, id, name string) error {
	return s.WithContext(ctx).Model(&model.DatasetLink{}).
		Where("id = ? AND tenant_id = ?", id, tenantID).Update("name", name).Error
}

func (s *store) UpdateDatasetLinkCompilationBudget(ctx context.Context, tenantID, id string, budget int64) error {
	if budget < 0 {
		return fmt.Errorf("compilation token budget must not be negative")
	}
	return s.WithContext(ctx).Model(&model.DatasetLink{}).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		Update("compilation_token_budget", budget).Error
}

func (s *store) UpsertDatasetLink(ctx context.Context, d *model.DatasetLink) error {
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"tenant_id":          d.TenantID,
			"ragflow_dataset_id": d.RAGFlowDatasetID,
			"name":               d.Name,
			"document_count":     d.DocumentCount,
			"updated_at":         d.UpdatedAt,
		}),
	}).Create(d).Error
}

func (s *store) CreateDocumentOwnership(ctx context.Context, ownership *model.DocumentOwnershipLink) error {
	return s.WithContext(ctx).Create(ownership).Error
}

func (s *store) ListDocumentOwners(ctx context.Context, tenantID, datasetID string, documentIDs []string) ([]model.DocumentOwnershipLink, error) {
	if len(documentIDs) == 0 {
		return nil, nil
	}
	owners := make([]model.DocumentOwnershipLink, 0, len(documentIDs))
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ? AND document_id IN ?",
		tenantID, datasetID, documentIDs,
	).Find(&owners).Error
	return owners, err
}

func (s *store) CountDocumentOwnership(ctx context.Context, tenantID, datasetID, uploaderID string, documentIDs []string) (int64, error) {
	if len(documentIDs) == 0 {
		return 0, nil
	}
	var count int64
	err := s.WithContext(ctx).Model(&model.DocumentOwnershipLink{}).Where(
		"tenant_id = ? AND dataset_id = ? AND uploader_id = ? AND document_id IN ?",
		tenantID, datasetID, uploaderID, documentIDs,
	).Count(&count).Error
	return count, err
}

func (s *store) DeleteDocumentOwnership(ctx context.Context, tenantID, datasetID string, documentIDs []string) error {
	if len(documentIDs) == 0 {
		return nil
	}
	return s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ? AND document_id IN ?",
		tenantID, datasetID, documentIDs,
	).Delete(&model.DocumentOwnershipLink{}).Error
}

func (s *store) DeleteDocumentOwnershipByDataset(ctx context.Context, tenantID, datasetID string) error {
	return s.WithContext(ctx).Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
		Delete(&model.DocumentOwnershipLink{}).Error
}
