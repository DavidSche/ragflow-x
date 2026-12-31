package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// DatasetSummary is the API-facing representation of a dataset bound to a tenant.
type DatasetSummary struct {
	ID               string `json:"id"`
	TenantID         string `json:"tenant_id"`
	Name             string `json:"name"`
	RAGFlowDatasetID string `json:"ragflow_dataset_id"`
	DocumentCount    int64  `json:"document_count"`
	TenantName       string `json:"tenant_name,omitempty"`
}

// CreateDataset creates the dataset in RAGFlow and records the mapping link.
func (s *Service) CreateDataset(ctx context.Context, tenantID, name string) (*DatasetSummary, error) {
	return s.CreateDatasetWithActor(ctx, tenantID, "", name, nil)
}

// CreateDatasetWithActor creates the dataset in RAGFlow with the authenticated
// creator used for the initial owner suggestion (434 F5-04). It is the HTTP
// entry point, so the implementation lives here rather than behind a wrapper:
// the API contract generator walks three calls deep from the handler.
func (s *Service) CreateDatasetWithActor(ctx context.Context, tenantID, actorID, name string, scenarioDefaults ...*ScenarioPackGovernance) (*DatasetSummary, error) {
	var defaults *ScenarioPackGovernance
	if len(scenarioDefaults) > 0 {
		defaults = scenarioDefaults[0]
	}
	name, err := normalizeDisplayName(name, "dataset name is required", 40010)
	if err != nil {
		return nil, err
	}
	existing, err := s.Store.GetDatasetLinkByName(ctx, tenantID, name, "")
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, displayNameConflict("dataset")
	}
	// RAGFlow v1.0.0 substitutes the literal "0" when embedding_model is absent
	// and then fails with "model configuration unavailable". Fail here instead,
	// where the answer is actionable (live drill 2026-11-13: the 4.151 engine has
	// chat models only).
	embeddingModel := s.defaultEmbeddingModel(ctx)
	if embeddingModel == "" {
		return nil, httperr.BadRequest(httperr.CodeEmbeddingModelMissing,
			"no embedding model is registered in the engine; add one before creating a dataset")
	}
	ds, err := s.RAGFlow.CreateDataset(ctx, ragflow.CreateDatasetRequest{
		Name: name, ParseType: 1, ParserID: "naive",
		EmbeddingModel: embeddingModel,
	})
	if err != nil {
		// An engine-side model misconfiguration (no embedding model registered)
		// answers HTTP 200 + code 500; surfacing it as 502/50200 would hide the one
		// sentence that explains how to fix it.
		return nil, upstreamWriteFailure(err, "dataset creation", 50200)
	}
	now := time.Now().UTC()
	link := &model.DatasetLink{
		ID:               id.New(),
		TenantID:         tenantID,
		RAGFlowDatasetID: ds.ID,
		Name:             name,
		ReviewStatus:     model.KnowledgeReviewNone,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		return s.writeInitialDatasetGovernance(ctx, tx, tenantID, actorID, link, now, defaults)
	}); err != nil {
		if deleteErr := s.RAGFlow.DeleteDataset(ctx, ds.ID); deleteErr != nil {
			logger.Warn("failed to roll back external dataset after local persistence failure",
				"ragflow_dataset_id", ds.ID, "error", deleteErr)
		}
		return nil, err
	}
	s.invalidateDatasets()
	return &DatasetSummary{
		ID: link.ID, TenantID: tenantID, Name: name,
		RAGFlowDatasetID: ds.ID,
	}, nil
}

// defaultEmbeddingModelTTL bounds how long a resolved engine default embedding
// model is reused before re-resolving, so a tenant that switches its default
// model mid-run is picked up without a service restart.
const defaultEmbeddingModelTTL = 5 * time.Minute

// defaultEmbeddingModel resolves the engine embedding model new datasets should
// bind. RAGFlow v1.0.0 rejects dataset creation without an explicit
// embedding_model ("model configuration unavailable: model \"0\" has no saved
// model row"), whereas 0.27.x defaulted it engine-side, so the platform must
// supply one. Resolution is best-effort: when the model list is unavailable (or
// the engine is too old to expose it) the field stays empty and the engine keeps
// its own default.
func (s *Service) defaultEmbeddingModel(ctx context.Context) string {
	s.embeddingMu.Lock()
	defer s.embeddingMu.Unlock()
	if s.embeddingModel != "" && time.Since(s.embeddingResolvedAt) < defaultEmbeddingModelTTL {
		return s.embeddingModel
	}
	if s.RAGFlow == nil {
		return ""
	}
	resolved := ""
	if defaults, err := s.RAGFlow.ListDefaultModels(ctx); err == nil {
		for _, candidate := range defaults {
			if candidate.Type == "embedding" && strings.TrimSpace(candidate.ModelID) != "" {
				resolved = candidate.ModelID
				break
			}
		}
	}
	if resolved == "" {
		if models, err := s.RAGFlow.ListModels(ctx, "embedding"); err == nil {
			for _, candidate := range models {
				if strings.TrimSpace(candidate.ModelID) != "" {
					resolved = candidate.ModelID
					break
				}
			}
		}
	}
	if resolved == "" {
		return ""
	}
	s.embeddingModel = resolved
	s.embeddingResolvedAt = time.Now()
	return resolved
}

// ListDatasets returns all datasets bound to a tenant, joined with live
// document counts where available.
// ListDatasets results are memoized briefly so hot paths do not hit RAGFlow.
func (s *Service) ListDatasets(ctx context.Context, tenantID string, filter repository.DatasetFilter, actorIDs ...string) ([]DatasetSummary, error) {
	if actorID := knowledgeOpsActorID(actorIDs); actorID != "" {
		restrictedFilter, err := s.restrictCurrentDatasetFilterForActor(ctx, tenantID, actorID, filter)
		if err != nil {
			return nil, err
		}
		filter = restrictedFilter
	}
	load := func(ctx context.Context) ([]DatasetSummary, error) {
		links, err := s.Store.ListByTenant(ctx, tenantID, filter)
		if err != nil {
			return nil, err
		}
		return composeDatasetSummaries(links, nil, s.datasetCounts(ctx)), nil
	}
	// Filtered requests must not share the unfiltered cache entry: one user's
	// filter would otherwise be served to every later caller within the TTL.
	if filter.IsActive() {
		return load(ctx)
	}
	key := "t:" + tenantID
	if state, stateErr := s.dataScopeBusinessActive(ctx, tenantID); stateErr == nil && state != nil {
		key += ":ds-v" + strconv.FormatInt(state.PolicyVersion, 10) + ":" + state.PolicySchemaVersion
	}
	return s.cacheDatasets(ctx, key, load)
}

// ListDatasetsForScope is the Resolver-backed governance read path. Unlike the
// current-workspace cache, governance results are loaded per request so filters
// and explicit tenant boundaries cannot leak across callers.
func (s *Service) ListDatasetsForScope(ctx context.Context, scope TenantScope, filter repository.DatasetFilter, actorIDs ...string) ([]DatasetSummary, error) {
	if actorID := knowledgeOpsActorID(actorIDs); actorID != "" {
		restrictedFilter, err := s.restrictDatasetScopeFilterForActor(ctx, scope, actorID, filter)
		if err != nil {
			return nil, err
		}
		filter = restrictedFilter
	}
	links, err := s.Store.ListDatasetLinksForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), filter)
	if err != nil {
		return nil, err
	}
	tenantName := map[string]string{}
	if tenants, err := s.Store.ListAllTenants(ctx); err == nil {
		for _, tenant := range tenants {
			tenantName[tenant.ID] = tenant.Name
		}
	}
	return composeDatasetSummaries(links, tenantName, s.datasetCounts(ctx)), nil
}

// resolveDataset loads a dataset link scoped to a tenant.
func (s *Service) resolveDataset(ctx context.Context, tenantID, datasetID string) (*model.DatasetLink, error) {
	d, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	return d, nil
}

// GetDataset returns a single dataset bound to a tenant, with its live document count.
func (s *Service) GetDataset(ctx context.Context, tenantID, datasetID string) (*DatasetSummary, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	count := int64(0)
	if live, err := s.RAGFlow.ListDatasets(ctx); err == nil {
		for _, ds := range live {
			if ds.ID == d.RAGFlowDatasetID {
				count = ds.DocumentCount
				break
			}
		}
	}
	return &DatasetSummary{
		ID:               d.ID,
		TenantID:         d.TenantID,
		Name:             d.Name,
		RAGFlowDatasetID: d.RAGFlowDatasetID,
		DocumentCount:    count,
	}, nil
}

// GetDatasetForScope reads a dataset only when its owning tenant is authorized
// by the resolved governance scope. Current-tenant reads additionally enforce
// the actor's dataset DataScope, so a direct id lookup cannot bypass the
// filtered dataset list.
func (s *Service) GetDatasetForScope(ctx context.Context, scope TenantScope, actorID, datasetID string) (*DatasetSummary, error) {
	found, err := s.Store.GetDatasetLinkForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), datasetID)
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	if scope.Kind == TenantScopeCurrent {
		if err := s.enforceBusinessDatasetDataScope(ctx, found.TenantID, actorID, []string{found.ID}); err != nil {
			return nil, err
		}
	}
	tenantName := ""
	if tenants, err := s.Store.ListAllTenants(ctx); err == nil {
		for _, tenant := range tenants {
			if tenant.ID == found.TenantID {
				tenantName = tenant.Name
				break
			}
		}
	}
	count := int64(0)
	if live, err := s.RAGFlow.ListDatasets(ctx); err == nil {
		for _, ds := range live {
			if ds.ID == found.RAGFlowDatasetID {
				count = ds.DocumentCount
				break
			}
		}
	}
	return &DatasetSummary{
		ID:               found.ID,
		TenantID:         found.TenantID,
		Name:             found.Name,
		RAGFlowDatasetID: found.RAGFlowDatasetID,
		DocumentCount:    count,
		TenantName:       tenantName,
	}, nil
}

// UpdateDataset renames a dataset link within a tenant.
// UpdateDataset renames a dataset, or — when name is empty — returns its current
// summary untouched so that pushdown/budget-only updates can reuse this endpoint
// without inventing a second rename path (drill defect 2026-11-13).
func (s *Service) UpdateDataset(ctx context.Context, tenantID, datasetID, name string) (*DatasetSummary, error) {
	name = strings.TrimSpace(name)
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if name == "" {
		return &DatasetSummary{
			ID: d.ID, TenantID: tenantID, Name: d.Name, RAGFlowDatasetID: d.RAGFlowDatasetID,
		}, nil
	}
	name, err = normalizeDisplayName(name, "dataset name is required", 40010)
	if err != nil {
		return nil, err
	}
	existing, err := s.Store.GetDatasetLinkByName(ctx, tenantID, name, datasetID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, displayNameConflict("dataset")
	}
	if err := s.Store.UpdateDatasetLinkName(ctx, tenantID, datasetID, name); err != nil {
		return nil, err
	}
	s.invalidateDatasets()
	return &DatasetSummary{
		ID: d.ID, TenantID: tenantID, Name: name, RAGFlowDatasetID: d.RAGFlowDatasetID,
	}, nil
}

func (s *Service) UpdateDatasetCompilationBudget(
	ctx context.Context, tenantID, datasetID string, budget int64,
) error {
	if budget < 0 {
		return httperr.BadRequest(40147, "compilation_token_budget must not be negative")
	}
	dataset, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if dataset == nil {
		return httperr.NotFound("dataset not found")
	}
	return s.Store.UpdateDatasetLinkCompilationBudget(ctx, tenantID, datasetID, budget)
}

// DatasetDeleteOutcome records how the engine answered the delete, so the caller can put it
// in the audit trail. Same contract as AgentDeleteOutcome (service/agent.go): a row removed
// while the engine had already lost the dataset is a drift between the two systems, and the
// row is gone afterwards, so this is the only place the evidence can live.
type DatasetDeleteOutcome struct {
	DatasetID string
	// EngineRefused is true when the engine answered "not yours / not there" and the local
	// rows were removed without it.
	EngineRefused bool
	// EngineMessage is the engine's own sentence, kept verbatim for the audit.
	EngineMessage string
	// LogicalDocuments / DocumentVersions / PublishAttempts count the rows the
	// cascade removed with the dataset (doc/419 row 17). Zero means the dataset
	// had no governed document.
	LogicalDocuments int64
	DocumentVersions int64
	PublishAttempts  int64
	// Ingestion is the ingestion plane's half of the same cascade (doc/419 row 17's
	// second lesson): ledger rows, source snapshots, source identities and source
	// event heads. They are not history anyone can read once the link is gone.
	Ingestion repository.DatasetIngestionCascade
}

// DeleteDataset removes the dataset from RAGFlow and drops its link.
//
// An engine that answers "this id is not in your tenant" is not a failed delete: the
// deployment may have been repointed at another engine, or an operator removed the library
// in RAGFlow. The local shadow still has to go — otherwise the row is un-deletable (every
// retry hits the same engine refusal) while the freshness panel keeps reporting it and every
// document list for it answers 502. That is exactly the state 151 was left in after the
// v1.1.0 switch (doc/409 T20): 33 of 44 datasets addressed the old engine and none of them
// could be deleted. A genuine refusal or outage is still 502/50207 and still leaves the row
// alone — only an *answer* proves the dataset is gone (ragflow.ErrResourceGone).
func (s *Service) DeleteDataset(ctx context.Context, tenantID, datasetID string, actorIDs ...string) (DatasetDeleteOutcome, error) {
	outcome := DatasetDeleteOutcome{DatasetID: datasetID}
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return outcome, err
	}
	if err := s.RAGFlow.DeleteDataset(ctx, d.RAGFlowDatasetID); err != nil {
		if !errors.Is(err, ragflow.ErrResourceGone) {
			return outcome, httperr.New(502, 50207, "ragflow delete dataset failed")
		}
		outcome.EngineRefused = true
		outcome.EngineMessage = err.Error()
		logger.Warn("engine dataset was already gone; removing the local shadow",
			"dataset_id", datasetID, "ragflow_dataset_id", d.RAGFlowDatasetID, "error", err)
	}
	actorID := dataScopeLifecycleActor(actorIDs)
	// The local cascade and the DataScope generation bump belong to one
	// transaction (doc/develop/448 §2.2): a half-applied delete must not leave
	// cached projections or assistant relations valid for a dataset that is gone.
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if err := tx.DeleteDocumentOwnershipByDataset(ctx, tenantID, datasetID); err != nil {
			return httperr.Internal("delete document ownership failed")
		}
		if err := tx.DeleteKnowledgeTagLinksForDataset(ctx, tenantID, datasetID); err != nil {
			return httperr.Internal("delete dataset tags failed")
		}
		// The dataset's logical documents go with it: a logical document has no
		// meaning without its dataset — every revision points at a dataset-scoped
		// engine id and every read route resolves the dataset — and leaving them
		// behind made `GET /logical-documents/{id}` answer 200 with a dataset_id that
		// is a 404 (845 of 1 261 rows on 151, 2026-12-16; doc/419 row 17).
		if documents, versions, attempts, err := tx.DeleteLogicalDocumentsByDataset(ctx, tenantID, datasetID); err != nil {
			return httperr.Internal("delete logical documents failed")
		} else if documents > 0 {
			outcome.LogicalDocuments = documents
			outcome.DocumentVersions = versions
			outcome.PublishAttempts = attempts
		}
		// The ingestion plane goes with it too, and it is the same sentence one table
		// further out: a ledger row is read as "this source still has work" by the
		// converge scope, a source snapshot pins bytes nothing can prune, a source
		// identity row answers "which document is this key" for a document that is
		// about to be gone. 151 held 1 450 / 890 / 666 / 381 of them over 182 vanished
		// datasets (2026-12-17). Change events are **not** here: they are closed rather
		// than deleted, so the record that a source change arrived and never published
		// survives its dataset.
		if ingestion, err := tx.DeleteIngestionRowsByDataset(ctx, tenantID, datasetID); err != nil {
			return httperr.Internal("delete ingestion rows failed")
		} else if ingestion.Any() {
			outcome.Ingestion = ingestion
		}
		if err := tx.DeleteDatasetLinkByTenant(ctx, tenantID, datasetID); err != nil {
			return err
		}
		if err := s.invalidateDatasetDeletionTx(ctx, tx, tenantID, datasetID, d.RAGFlowDatasetID, actorID,
			"dataset deleted; cached projections and assistant relations invalidated"); err != nil {
			return err
		}
		// The link is gone, so every unfinished change event for it is now unrequeueable.
		// Close them in the same transaction rather than leaving rows the workspace queue
		// keeps handing out (see change_event_dataset_lifecycle.go).
		return s.dismissDatasetChangeEventsWithStore(ctx, tx, tenantID, datasetID)
	})
	if err != nil {
		return outcome, err
	}
	s.invalidateDatasets()
	return outcome, nil
}

// ListAllDatasets returns all datasets across tenants, used by platform admins.
func (s *Service) ListAllDatasets(ctx context.Context, filter repository.DatasetFilter, actorIDs ...string) ([]DatasetSummary, error) {
	if actorID := knowledgeOpsActorID(actorIDs); actorID != "" {
		restrictedFilter, err := s.restrictAllDatasetFilterForActor(ctx, actorID, filter)
		if err != nil {
			return nil, err
		}
		filter = restrictedFilter
	}
	load := func(ctx context.Context) ([]DatasetSummary, error) {
		links, err := s.Store.ListAllDatasetLinks(ctx, filter)
		if err != nil {
			return nil, err
		}
		tenantName := map[string]string{}
		if tenants, err := s.Store.ListAllTenants(ctx); err == nil {
			for _, t := range tenants {
				tenantName[t.ID] = t.Name
			}
		}
		return composeDatasetSummaries(links, tenantName, s.datasetCounts(ctx)), nil
	}
	// Filtered cross-tenant requests must not be served from the unfiltered
	// "all" cache entry, which would leak one filter's rows to every caller.
	if filter.IsActive() {
		return load(ctx)
	}
	// The cross-tenant cache key must move with every tenant's DataScope policy
	// version too (C-09): a policy change anywhere changes how the handler
	// filters the shared rows, and reusing the previous entry would serve a
	// pre-change snapshot under the new policy. A state read failure bypasses
	// the cache rather than falling back to an unversioned key.
	key := "all"
	states, stateErr := s.Store.ListDataScopeStates(ctx)
	if stateErr != nil {
		return load(ctx)
	}
	if len(states) > 0 {
		parts := make([]string, 0, len(states))
		for _, state := range states {
			parts = append(parts, state.TenantID+"="+strconv.FormatInt(state.PolicyVersion, 10)+":"+state.PolicySchemaVersion)
		}
		sort.Strings(parts)
		key += ":ds-" + strings.Join(parts, ",")
	}
	return s.cacheDatasets(ctx, key, load)
}

// DeleteDatasets deletes multiple datasets for a tenant.
//
// It stops at the first real failure and returns what it did manage, so a batch never lies
// about how much of it happened. An engine-refused delete is not a failure (see
// DeleteDataset) and is reported in the outcome for the audit trail.
func (s *Service) DeleteDatasets(ctx context.Context, tenantID string, ids []string, actorIDs ...string) ([]DatasetDeleteOutcome, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, httperr.BadRequest(40011, "dataset ids must be between 1 and 100")
	}
	seen := map[string]bool{}
	outcomes := make([]DatasetDeleteOutcome, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			return nil, httperr.BadRequest(40011, "dataset ids must be unique and non-empty")
		}
		seen[id] = true
		outcome, err := s.DeleteDataset(ctx, tenantID, id, actorIDs...)
		if err != nil {
			return outcomes, err
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, nil
}

const datasetExportLimit = 10000

// ExportDatasets renders the dataset list as CSV.
func (s *Service) ExportDatasets(ctx context.Context, tenantID string, scopeAll bool, actorIDs ...string) ([]byte, error) {
	actorID := knowledgeOpsActorID(actorIDs)
	var list []DatasetSummary
	var err error
	if scopeAll {
		list, err = s.ListAllDatasets(ctx, repository.DatasetFilter{}, actorID)
	} else {
		list, err = s.ListDatasets(ctx, tenantID, repository.DatasetFilter{}, actorID)
	}
	if err != nil {
		return nil, err
	}
	if int64(len(list)) > datasetExportLimit {
		return nil, httperr.BadRequest(40104, "导出结果超过 10,000 行，请缩小筛选范围")
	}
	return datasetCSV(list)
}

// ExportDatasetsForScope renders only datasets visible through the resolved
// governance scope.
func (s *Service) ExportDatasetsForScope(ctx context.Context, scope TenantScope, actorIDs ...string) (int64, []byte, error) {
	return s.exportDatasetsForScope(ctx, scope, knowledgeOpsActorID(actorIDs))
}

// ExportDatasetsForActor renders the governance-visible datasets that the
// caller is also authorized to read through the DataScope layer (DS-02). A
// dataset list export is a content read: without this filter an actor could
// download ids and names of datasets hidden from the interactive list.
func (s *Service) ExportDatasetsForActor(ctx context.Context, scope TenantScope, actorID string) (int64, []byte, error) {
	return s.exportDatasetsForScope(ctx, scope, actorID)
}

func (s *Service) exportDatasetsForScope(ctx context.Context, scope TenantScope, actorID string) (int64, []byte, error) {
	filter, err := s.restrictDatasetScopeFilterForActor(ctx, scope, actorID, repository.DatasetFilter{})
	if err != nil {
		return 0, nil, err
	}
	links, total, err := s.Store.ListDatasetLinksForScopePage(
		ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), filter, 1, datasetExportLimit,
	)
	if err != nil {
		return 0, nil, err
	}
	if total > datasetExportLimit {
		return 0, nil, httperr.BadRequest(40104, "导出结果超过 10,000 行，请缩小筛选范围")
	}
	tenantName := map[string]string{}
	if tenants, err := s.Store.ListAllTenants(ctx); err == nil {
		for _, tenant := range tenants {
			tenantName[tenant.ID] = tenant.Name
		}
	}
	list := composeDatasetSummaries(links, tenantName, s.datasetCounts(ctx))
	data, err := datasetCSV(list)
	if err != nil {
		return 0, nil, err
	}
	return int64(len(list)), data, nil
}

func datasetCSV(list []DatasetSummary) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"id", "tenant", "name", "ragflow_dataset_id", "document_count"})
	for _, dataset := range list {
		_ = w.Write([]string{
			sanitizeCSVCell(dataset.ID),
			sanitizeCSVCell(dataset.TenantName),
			sanitizeCSVCell(dataset.Name),
			sanitizeCSVCell(dataset.RAGFlowDatasetID),
			strconv.FormatInt(dataset.DocumentCount, 10),
		})
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

// DocumentSummary is the API-facing representation of a document.
type DocumentSummary struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Status      string                 `json:"status"`
	Enabled     bool                   `json:"enabled"`
	ChunkCount  int64                  `json:"chunk_count"`
	TokenCount  int64                  `json:"token_count"`
	Progress    float64                `json:"progress"`
	ProgressMsg string                 `json:"progress_msg"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	CreatedAt   int64                  `json:"created_at"`
	UpdatedAt   int64                  `json:"updated_at"`
	Size        int64                  `json:"size"`
	OwnedByMe   bool                   `json:"owned_by_me,omitempty"`
	ParseTaskID string                 `json:"parse_task_id,omitempty"`
}

func summaryFromRAGDoc(doc ragflow.Document) DocumentSummary {
	return DocumentSummary{
		ID:          doc.ID,
		Name:        doc.Name,
		Status:      doc.Status,
		Enabled:     doc.Enabled == "1",
		ChunkCount:  doc.ChunkCount,
		TokenCount:  doc.TokenCount,
		Progress:    doc.Progress,
		ProgressMsg: doc.ProgressMsg,
		Metadata:    doc.Metadata,
		CreatedAt:   doc.CreateTime,
		UpdatedAt:   doc.UpdateTime,
		Size:        doc.Size,
	}
}

// UploadDocument uploads a document into a tenant's dataset.
func (s *Service) UploadDocument(ctx context.Context, tenantID, datasetID, uploaderID, name string, content []byte) (*DocumentSummary, error) {
	return s.UploadDocumentWithSourceKey(ctx, tenantID, datasetID, uploaderID, name, "", content)
}

// ListDocuments lists documents of a tenant's dataset.
func (s *Service) ListDocuments(ctx context.Context, tenantID, datasetID string) ([]DocumentSummary, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	docs, err := s.RAGFlow.ListDocuments(ctx, d.RAGFlowDatasetID)
	if err != nil {
		return nil, httperr.New(502, 50202, "ragflow list documents failed")
	}
	out := make([]DocumentSummary, 0, len(docs))
	for _, doc := range docs {
		out = append(out, summaryFromRAGDoc(doc))
	}
	return out, nil
}

// ListDocumentsForUser lists documents and marks the documents uploaded by the
// caller so clients can expose contribution-scoped deletion safely.
func (s *Service) ListDocumentsForUser(ctx context.Context, tenantID, datasetID, userID string) ([]DocumentSummary, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetDataScope(ctx, tenantID, userID, []string{d.ID}); err != nil {
		return nil, err
	}
	docs, err := s.RAGFlow.ListDocuments(ctx, d.RAGFlowDatasetID)
	if err != nil {
		return nil, httperr.New(502, 50202, "ragflow list documents failed")
	}
	documentIDs := make([]string, 0, len(docs))
	for _, doc := range docs {
		if doc.ID != "" {
			documentIDs = append(documentIDs, doc.ID)
		}
	}
	owners, err := s.Store.ListDocumentOwners(ctx, tenantID, d.ID, documentIDs)
	if err != nil {
		return nil, httperr.Internal("list document ownership failed")
	}
	uploadedBy := make(map[string]string, len(owners))
	for _, owner := range owners {
		uploadedBy[owner.DocumentID] = owner.UploaderID
	}
	out := make([]DocumentSummary, 0, len(docs))
	for _, doc := range docs {
		summary := summaryFromRAGDoc(doc)
		summary.OwnedByMe = uploadedBy[doc.ID] == userID
		out = append(out, summary)
	}
	return out, nil
}

// ListDocumentsForScope lists a dataset's documents for governance reads.
func (s *Service) ListDocumentsForScope(ctx context.Context, scope TenantScope, actorID, datasetID string) ([]DocumentSummary, error) {
	dataset, err := s.GetDatasetForScope(ctx, scope, actorID, datasetID)
	if err != nil {
		return nil, err
	}
	docs, err := s.RAGFlow.ListDocuments(ctx, dataset.RAGFlowDatasetID)
	if err != nil {
		return nil, httperr.New(502, 50202, "ragflow list documents failed")
	}
	out := make([]DocumentSummary, 0, len(docs))
	for _, doc := range docs {
		out = append(out, summaryFromRAGDoc(doc))
	}
	return out, nil
}

// ListDocumentChunksForScope returns parsed chunks for a governed dataset read.
func (s *Service) ListDocumentChunksForScope(ctx context.Context, scope TenantScope, actorID, datasetID, documentID string, page, pageSize int) ([]ChunkSummary, int64, error) {
	dataset, err := s.GetDatasetForScope(ctx, scope, actorID, datasetID)
	if err != nil {
		return nil, 0, err
	}
	chunks, total, err := s.RAGFlow.ListDocumentChunks(ctx, dataset.RAGFlowDatasetID, documentID, page, pageSize)
	if err != nil {
		return nil, 0, httperr.New(502, 50210, "ragflow list document chunks failed")
	}
	out := make([]ChunkSummary, 0, len(chunks))
	for _, chunk := range chunks {
		out = append(out, ChunkSummary{ID: chunk.ID, Content: chunk.Content, DocName: chunk.DocName, Keywords: chunk.Keywords, Questions: chunk.Questions})
	}
	return out, total, nil
}

// GetDocumentContentForScope returns document bytes for a governed read.
func (s *Service) GetDocumentContentForScope(ctx context.Context, scope TenantScope, actorID, datasetID, documentID string) ([]byte, string, error) {
	if _, err := s.GetDatasetForScope(ctx, scope, actorID, datasetID); err != nil {
		return nil, "", err
	}
	return s.RAGFlow.GetDocumentContent(ctx, documentID)
}

// ParseDocuments triggers parsing for the given documents of a dataset.
func (s *Service) ParseDocuments(ctx context.Context, tenantID, datasetID string, docIDs []string) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if err := s.prepareDatasetParseReadiness(ctx, d); err != nil {
		return err
	}
	if err := s.RAGFlow.ParseDocuments(ctx, d.RAGFlowDatasetID, docIDs); err != nil {
		return httperr.New(502, 50203, "ragflow parse documents failed")
	}
	for _, docID := range docIDs {
		_ = s.CreateTask(ctx, &model.Task{TenantID: tenantID, DatasetID: d.ID, DocID: docID, TaskType: model.TaskTypeParse, Status: model.TaskStatusRunning})
	}
	return nil
}

// StopDocuments stops parsing for the given documents of a dataset.
func (s *Service) StopDocuments(ctx context.Context, tenantID, datasetID string, docIDs []string) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if err := s.RAGFlow.StopDocuments(ctx, d.RAGFlowDatasetID, docIDs); err != nil {
		return httperr.New(502, 50205, "ragflow stop documents failed")
	}
	_ = s.CreateTask(ctx, &model.Task{TenantID: tenantID, DatasetID: d.ID, TaskType: model.TaskTypeStop, Status: model.TaskStatusDone, Detail: fmt.Sprintf("%d documents", len(docIDs))})
	return nil
}

// DeleteDocuments removes the given documents from a tenant's dataset. A source
// whose tombstone has expired is reported as *DueTombstoneError instead: the
// handler offers the governance approval path (or allows it when the tenant has
// no delete policy at all).
func (s *Service) DeleteDocuments(ctx context.Context, tenantID, datasetID string, docIDs []string) error {
	return s.deleteDocuments(ctx, tenantID, datasetID, docIDs, false)
}

// DeleteApprovedDocuments is the delete entry point of the approval executor:
// expired tombstones become deletable once the workflow has recorded requester,
// approver and snapshot evidence. A source still inside its observation window
// stays protected even here.
func (s *Service) DeleteApprovedDocuments(ctx context.Context, tenantID, datasetID string, docIDs []string) error {
	return s.deleteDocuments(ctx, tenantID, datasetID, docIDs, true)
}

// DeleteExpiredTombstonesWithoutPolicy is the allow-and-audit branch of the
// v0.8 expired-tombstone decision: when the workspace has *no* delete approval
// policy, there is nobody to ask, so refusing forever would make the document
// undeletable. The deletion is recorded as an explicit audit event naming the
// reason, so "we allowed it" is visible afterwards and can be governed later.
func (s *Service) DeleteExpiredTombstonesWithoutPolicy(ctx context.Context, tenantID, datasetID, actorID string, docIDs []string) error {
	if err := s.deleteDocuments(ctx, tenantID, datasetID, docIDs, true); err != nil {
		return err
	}
	s.recordIncrementalAudit(ctx, tenantID, actorID, "dataset.document.delete.expired_tombstone.no_policy", datasetID, strings.Join(docIDs, ","), 0)
	return nil
}

func (s *Service) deleteDocuments(ctx context.Context, tenantID, datasetID string, docIDs []string, allowDueTombstone bool) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	gate := s.incrementalDeleteGate(ctx, tenantID, d.ID, docIDs)
	if len(gate.ObservationBlocked) > 0 {
		return httperr.New(409, 40294, "removed source is still in its observation period")
	}
	if len(gate.DueBlocked) > 0 && !allowDueTombstone {
		return &DueTombstoneError{DatasetID: d.ID, DocumentIDs: gate.DueBlocked}
	}
	return s.deleteDocumentsConfirmed(ctx, tenantID, d, docIDs)
}

// deleteDocumentsConfirmed performs the upstream delete and then asks the engine
// whether the documents are really gone. An engine that answers 200 while the
// documents are still listed is a failure of the delete, not a success to be
// written into the ledger: the previous code recorded that 200 as "deletion
// completed", which is how a document could be deleted, still listed, and
// permanently blocked from a retry by its own tombstone.
func (s *Service) deleteDocumentsConfirmed(ctx context.Context, tenantID string, d *model.DatasetLink, docIDs []string) error {
	if err := s.RAGFlow.DeleteDocuments(ctx, d.RAGFlowDatasetID, docIDs); err != nil {
		return httperr.New(502, 50206, "ragflow delete documents failed")
	}
	gone, still, err := s.verifyDocumentsGone(ctx, d, docIDs)
	if err != nil {
		return httperr.New(502, 50206, "ragflow accepted the delete but the result could not be verified")
	}
	if len(gone) > 0 {
		s.markIncrementalLedgerDeleted(ctx, tenantID, d.ID, gone)
		// doc/306 §11.8: the projection is keyed by engine document id, so a row that
		// outlives the engine document can hand a recycled id someone else's grants.
		// Deleting it here is part of finishing the delete, not housekeeping: the
		// engine already said the document is gone.
		for _, documentID := range gone {
			if err := s.Store.DeleteSourceACLProjection(ctx, tenantID, d.ID, documentID); err != nil {
				return httperr.New(502, 50206, "documents were deleted but their ACL projections could not be cleared")
			}
		}
	}
	_ = s.CreateTask(ctx, &model.Task{TenantID: tenantID, DatasetID: d.ID, TaskType: model.TaskTypeDelete, Status: model.TaskStatusDone, Detail: fmt.Sprintf("%d documents", len(gone))})
	s.invalidateDatasets()
	if len(still) > 0 {
		return httperr.New(502, 50206, fmt.Sprintf(
			"engine accepted the delete but %d of %d document(s) are still listed; they keep their ledger and ownership rows",
			len(still), len(docIDs)))
	}
	return nil
}

// verifyDocumentsGone partitions the requested ids into the ones the engine no
// longer lists and the ones it still does. A listing failure is returned as an
// error so the caller can refuse to claim success.
func (s *Service) verifyDocumentsGone(ctx context.Context, d *model.DatasetLink, docIDs []string) (gone, still []string, err error) {
	docs, err := s.RAGFlow.ListDocuments(ctx, d.RAGFlowDatasetID)
	if err != nil {
		return nil, nil, err
	}
	present := make(map[string]struct{}, len(docs))
	for _, doc := range docs {
		present[doc.ID] = struct{}{}
	}
	for _, docID := range docIDs {
		if _, exists := present[docID]; exists {
			still = append(still, docID)
			continue
		}
		gone = append(gone, docID)
	}
	return gone, still, nil
}

// DeleteOwnedDocuments removes only documents uploaded by the caller. It is
// used by roles with contribution rights but without dataset governance.
func (s *Service) DeleteOwnedDocuments(ctx context.Context, tenantID, datasetID, uploaderID string, rawDocIDs []string) error {
	documentIDs := uniqueDocumentIDs(rawDocIDs)
	if len(documentIDs) == 0 {
		return httperr.BadRequest(40012, "document_ids is required")
	}
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	ownedCount, err := s.Store.CountDocumentOwnership(ctx, tenantID, d.ID, uploaderID, documentIDs)
	if err != nil {
		return httperr.Internal("verify document ownership failed")
	}
	if ownedCount != int64(len(documentIDs)) {
		return httperr.Forbidden("users can only delete documents they uploaded")
	}
	gate := s.incrementalDeleteGate(ctx, tenantID, d.ID, documentIDs)
	if len(gate.ObservationBlocked) > 0 {
		return httperr.New(409, 40294, "removed source is still in its observation period")
	}
	if len(gate.DueBlocked) > 0 {
		return &DueTombstoneError{DatasetID: d.ID, DocumentIDs: gate.DueBlocked}
	}
	if err := s.RAGFlow.DeleteDocuments(ctx, d.RAGFlowDatasetID, documentIDs); err != nil {
		return httperr.New(502, 50206, "ragflow delete documents failed")
	}
	gone, still, err := s.verifyDocumentsGone(ctx, d, documentIDs)
	if err != nil {
		return httperr.New(502, 50206, "ragflow accepted the delete but the result could not be verified")
	}
	if len(gone) > 0 {
		if err := s.Store.DeleteDocumentOwnership(ctx, tenantID, d.ID, gone); err != nil {
			return httperr.Internal("delete document ownership failed")
		}
		s.markIncrementalLedgerDeleted(ctx, tenantID, d.ID, gone)
	}
	_ = s.CreateTask(ctx, &model.Task{TenantID: tenantID, DatasetID: d.ID, TaskType: model.TaskTypeDelete, Status: model.TaskStatusDone, Detail: fmt.Sprintf("%d documents", len(gone))})
	s.invalidateDatasets()
	if len(still) > 0 {
		return httperr.New(502, 50206, fmt.Sprintf(
			"engine accepted the delete but %d of %d document(s) are still listed; they keep their ledger and ownership rows",
			len(still), len(documentIDs)))
	}
	return nil
}

func uniqueDocumentIDs(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// SetDocumentsStatus enables or disables documents in a tenant's dataset.
func (s *Service) SetDocumentsStatus(ctx context.Context, tenantID, datasetID string, documentIDs []string, enabled bool) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if err := s.RAGFlow.SetDocumentsStatus(ctx, d.RAGFlowDatasetID, documentIDs, enabled); err != nil {
		return httperr.New(502, 50208, "ragflow set document status failed")
	}
	return nil
}

// UpdateDocumentMetadata replaces a document's metadata configuration.
func (s *Service) UpdateDocumentMetadata(ctx context.Context, tenantID, datasetID, documentID string, metadata map[string]interface{}) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if err := s.RAGFlow.UpdateDocumentMetadata(ctx, d.RAGFlowDatasetID, documentID, metadata); err != nil {
		return httperr.New(502, 50209, "ragflow update document metadata failed")
	}
	return nil
}

// ChunkSummary is the API-facing representation of a parsed chunk.
type ChunkSummary struct {
	ID        string   `json:"id"`
	Content   string   `json:"content"`
	DocName   string   `json:"doc_name"`
	Keywords  []string `json:"keywords"`
	Questions []string `json:"questions"`
}

// ListDocumentChunks returns a document's parsed chunks, confirming whether
// parsing actually completed even when the progress field is unreliable.
func (s *Service) ListDocumentChunks(ctx context.Context, tenantID, datasetID, documentID string, page, pageSize int) ([]ChunkSummary, int64, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, 0, err
	}
	chunks, total, err := s.RAGFlow.ListDocumentChunks(ctx, d.RAGFlowDatasetID, documentID, page, pageSize)
	if err != nil {
		return nil, 0, httperr.New(502, 50210, "ragflow list document chunks failed")
	}
	out := make([]ChunkSummary, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, ChunkSummary{ID: c.ID, Content: c.Content, DocName: c.DocName, Keywords: c.Keywords, Questions: c.Questions})
	}
	return out, total, nil
}

// GetDocumentContent returns a document's raw file bytes and content type.
func (s *Service) GetDocumentContent(ctx context.Context, tenantID, datasetID, documentID string) ([]byte, string, error) {
	_, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, "", err
	}
	return s.RAGFlow.GetDocumentContent(ctx, documentID)
}

// DeleteChunks removes the given chunks of a document.
func (s *Service) DeleteChunks(ctx context.Context, tenantID, datasetID, documentID string, chunkIDs []string) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	return s.RAGFlow.DeleteChunks(ctx, d.RAGFlowDatasetID, documentID, chunkIDs)
}

// SetChunksAvailable enables or disables the given chunks of a document.
func (s *Service) SetChunksAvailable(ctx context.Context, tenantID, datasetID, documentID string, chunkIDs []string, enabled bool) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	return s.RAGFlow.SetChunksAvailable(ctx, d.RAGFlowDatasetID, documentID, chunkIDs, enabled)
}

// AddChunk appends a manually authored chunk to a parsed document.
func (s *Service) AddChunk(ctx context.Context, tenantID, datasetID, documentID string, input ragflow.AddChunkInput) (ChunkSummary, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return ChunkSummary{}, err
	}
	chunk, err := s.RAGFlow.AddChunk(ctx, d.RAGFlowDatasetID, documentID, input)
	if err != nil {
		return ChunkSummary{}, err
	}
	return ChunkSummary{ID: chunk.ID, Content: chunk.Content, DocName: chunk.DocName, Keywords: chunk.Keywords, Questions: chunk.Questions}, nil
}

// UpdateChunk rewrites an existing chunk's editable fields.
func (s *Service) UpdateChunk(ctx context.Context, tenantID, datasetID, documentID, chunkID string, input ragflow.UpdateChunkInput) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	err = s.RAGFlow.UpdateChunk(ctx, d.RAGFlowDatasetID, documentID, chunkID, input)
	if err != nil {
		// Surface a missing chunk as a 404 to the client; provider 4xx errors
		// are otherwise flattened into a generic 500 by response.Err.
		var re *ragflow.Error
		if errors.As(err, &re) && re.HTTPStatus == http.StatusNotFound {
			return httperr.NotFound("chunk not found")
		}
	}
	return err
}

// GetDatasetConfig returns a dataset's parsing/embedding/permission config.
func (s *Service) GetDatasetConfig(ctx context.Context, tenantID, datasetID string) (*ragflow.DatasetConfig, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	return s.RAGFlow.GetDatasetConfig(ctx, d.RAGFlowDatasetID)
}

// GetDatasetConfigForScope reads dataset configuration for governance views.
func (s *Service) GetDatasetConfigForScope(ctx context.Context, scope TenantScope, actorID, datasetID string) (*ragflow.DatasetConfig, error) {
	dataset, err := s.GetDatasetForScope(ctx, scope, actorID, datasetID)
	if err != nil {
		return nil, err
	}
	cfg, err := s.RAGFlow.GetDatasetConfig(ctx, dataset.RAGFlowDatasetID)
	if err != nil {
		return nil, httperr.New(502, 50294, "ragflow get dataset config failed")
	}
	return cfg, nil
}

// UpdateDatasetConfig updates a dataset's config.
func (s *Service) UpdateDatasetConfig(ctx context.Context, tenantID, datasetID string, cfg ragflow.DatasetConfigUpdate) error {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if err := s.canonicalizeDatasetEmbeddingUpdate(ctx, &cfg); err != nil {
		return err
	}
	if err := s.RAGFlow.UpdateDatasetConfig(ctx, d.RAGFlowDatasetID, cfg); err != nil {
		return httperr.New(502, 50295, "update dataset config failed")
	}
	return nil
}

type dsCacheEntry struct {
	items []DatasetSummary
	at    time.Time
}

const datasetCacheTTL = 15 * time.Second

// cacheDatasets memoizes dataset summaries per key for a short TTL so hot
// list endpoints do not fan out to the RAGFlow engine on every request.
func (s *Service) cacheDatasets(ctx context.Context, key string, load func(context.Context) ([]DatasetSummary, error)) ([]DatasetSummary, error) {
	now := time.Now()
	s.dsCacheMu.Lock()
	if e, ok := s.dsCache[key]; ok && now.Sub(e.at) < datasetCacheTTL {
		items := e.items
		s.dsCacheMu.Unlock()
		return append([]DatasetSummary(nil), items...), nil
	}
	s.dsCacheMu.Unlock()
	items, err := load(ctx)
	if err != nil {
		return nil, err
	}
	s.dsCacheMu.Lock()
	s.dsCache[key] = dsCacheEntry{items: items, at: time.Now()}
	s.dsCacheMu.Unlock()
	return items, nil
}

// invalidateDatasets clears the dataset cache after any structural write.
func (s *Service) invalidateDatasets() {
	s.dsCacheMu.Lock()
	s.dsCache = map[string]dsCacheEntry{}
	s.dsCacheMu.Unlock()
}

// datasetCounts fetches live RAGFlow document counts once, shared by loaders.
func (s *Service) datasetCounts(ctx context.Context) map[string]int64 {
	counts := map[string]int64{}
	if live, err := s.RAGFlow.ListDatasets(ctx); err == nil {
		for _, d := range live {
			counts[d.ID] = d.DocumentCount
		}
	}
	return counts
}

// composeDatasetSummaries builds summaries from links, optional tenant names,
// and document counts.
func composeDatasetSummaries(links []model.DatasetLink, tenantName map[string]string, counts map[string]int64) []DatasetSummary {
	out := make([]DatasetSummary, 0, len(links))
	for _, l := range links {
		out = append(out, DatasetSummary{
			ID: l.ID, TenantID: l.TenantID, Name: l.Name,
			TenantName: tenantName[l.TenantID], RAGFlowDatasetID: l.RAGFlowDatasetID,
			DocumentCount: counts[l.RAGFlowDatasetID],
		})
	}
	return out
}
