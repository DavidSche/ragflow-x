package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// pageParams reads and sanitizes the page/page_size query parameters.
func pageParams(c *gin.Context) (int, int) {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		page = 1
	}
	pageSize, err := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if err != nil || pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	return page, pageSize
}

type createDatasetRequest struct {
	Name string `json:"name" binding:"required"`
}

// updateDatasetRequest is a partial update: rename, compilation budget and the
// local pushdown policy are independent knobs. `name` used to be
// binding:"required", which made the pushdown toggle unreachable without also
// renaming the dataset — the writer existed but no request could reach it
// (drill defect 2026-11-13).
type updateDatasetRequest struct {
	Name                   string `json:"name"`
	CompilationTokenBudget *int64 `json:"compilation_token_budget"`
	// PushdownEnabled is the local retrieval-pushdown policy (doc/276 §7.4 /
	// R26): stored on rgx_dataset_link, never pushed to the engine config.
	PushdownEnabled *bool `json:"pushdown_enabled"`
	// AcknowledgeSharedImpact is required when other applications already use
	// the dataset.
	AcknowledgeSharedImpact bool `json:"acknowledge_shared_impact"`
}

// ListDatasets lists datasets bound to the authenticated tenant.
func (h *Handler) ListDatasets(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	filter := repository.DatasetFilter{
		Name:        c.Query("name"),
		CreatedFrom: c.Query("created_from"),
		CreatedTo:   c.Query("created_to"),
	}
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	items, err := h.Service.ListDatasetsForScope(c.Request.Context(), scope, filter)
	if err != nil {
		response.Err(c, err)
		return
	}
	items, err = h.Service.FilterDatasetsForActor(c.Request.Context(), c.GetString(middleware.ContextUserID), items)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, items)
}

// ListAllDatasets lists datasets across tenants for platform admins.
func (h *Handler) ListAllDatasets(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	filter := repository.DatasetFilter{
		Name:        c.Query("name"),
		TenantID:    c.Query("tenant_id"),
		CreatedFrom: c.Query("created_from"),
		CreatedTo:   c.Query("created_to"),
	}
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	if scope.ScopeAll() {
		items, err := h.Service.ListAllDatasets(c.Request.Context(), filter)
		if err != nil {
			response.Err(c, err)
			return
		}
		items, err = h.Service.FilterDatasetsForActor(c.Request.Context(), c.GetString(middleware.ContextUserID), items)
		if err != nil {
			response.Err(c, err)
			return
		}
		response.OK(c, items)
		return
	}
	items, err := h.Service.ListDatasetsForScope(c.Request.Context(), scope, filter)
	if err != nil {
		response.Err(c, err)
		return
	}
	items, err = h.Service.FilterDatasetsForActor(c.Request.Context(), c.GetString(middleware.ContextUserID), items)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, items)
}

// TestDatasetRetrieval runs a one-shot interactive retrieval against one
// dataset (C2 retrieval-test panel, 221 §5.4). Read-path: read dataset +
// resolved tenant scope; every execution is recorded as a knowledge-ops event
// inside the service layer.
func (h *Handler) TestDatasetRetrieval(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	var input service.DatasetRetrievalTestInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.Fail(c, 400, 40120, "invalid request body")
		return
	}
	result, err := h.Service.TestDatasetRetrieval(ctx, userID, scope, c.Param("id"), input)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

// GetDatasetGraph returns the read-only knowledge graph for one dataset (C6).
func (h *Handler) GetDatasetGraph(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	graph, err := h.Service.GetDatasetGraphForScope(ctx, scope, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, graph)
}

// GetDataset returns a single dataset bound to the authenticated tenant.
func (h *Handler) GetDataset(c *gin.Context) {
	datasetID := c.Param("id")
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	ds, err := h.Service.GetDatasetForScope(c.Request.Context(), scope, datasetID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, ds)
}

// GetDatasetModelOptions returns the tenant's chat/rerank/embedding models and
// defaults for the dataset config editor (embedding picker).
func (h *Handler) GetDatasetModelOptions(c *gin.Context) {
	ctx := c.Request.Context()
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	opts, err := h.Service.GetModelOptions(ctx)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, opts)
}

// DeleteDataset deletes a dataset and its RAGFlow backing knowledge base.
func (h *Handler) DeleteDataset(c *gin.Context) {
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.AuthorizeObject(ctx, userID, "manage", "dataset", tenantID, ""); err != nil {
		response.Err(c, err)
		return
	}
	datasetID := c.Param("id")
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDataset, model.ApprovalActionDelete, datasetID, map[string]any{}) {
		return
	}
	outcome, err := h.Service.DeleteDataset(ctx, tenantID, datasetID, userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	// Same reasoning as agent delete: the engine's refusal is the audit's detail, because the
	// row is gone by the time anyone reads the log. The cascade counts (doc/419 row 17) are
	// recorded too: "how many logical documents went with this dataset" is what an operator
	// asks after the fact, and only this row remembers the number.
	detail := ""
	if outcome.EngineRefused || outcome.LogicalDocuments > 0 || outcome.Ingestion.Any() {
		recorded := map[string]any{}
		if outcome.EngineRefused {
			recorded["engine_refused"] = outcome.EngineMessage
		}
		if outcome.LogicalDocuments > 0 {
			recorded["logical_documents"] = outcome.LogicalDocuments
			recorded["document_versions"] = outcome.DocumentVersions
			recorded["version_publish_attempts"] = outcome.PublishAttempts
		}
		// The ingestion plane's half of the cascade: an operator asking "what did that
		// delete take with it" gets four more numbers, and this row is the only place
		// they survive (doc/419 row 17's second lesson).
		if outcome.Ingestion.Any() {
			recorded["ledger_rows"] = outcome.Ingestion.Ledger
			recorded["source_snapshots"] = outcome.Ingestion.Snapshots
			recorded["source_identities"] = outcome.Ingestion.Identities
			recorded["source_event_heads"] = outcome.Ingestion.EventHeads
		}
		if encoded, mErr := json.Marshal(recorded); mErr == nil {
			detail = string(encoded)
		}
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "dataset.delete", Resource: "dataset", ResourceID: datasetID, DetailJSON: detail, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, DeleteDatasetResponse{ID: datasetID})
}

// DeleteDatasets batch-deletes datasets.
func (h *Handler) DeleteDatasets(c *gin.Context) {
	var req DeleteDatasetsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "ids is required")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	if tenantID != scope.ActorTenantID {
		response.Fail(c, 400, 40000, "cross-tenant dataset batch delete is not enabled")
		return
	}
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.AuthorizeObject(ctx, userID, "manage", "dataset", tenantID, ""); err != nil {
		response.Err(c, err)
		return
	}
	outcomes, err := h.Service.DeleteDatasets(ctx, tenantID, req.IDs, userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	// A dataset the engine no longer held is still deleted locally; those ids go into the
	// audit detail so a later reader can tell a clean batch from one that repaired a drift.
	detail := strings.Join(req.IDs, ",")
	refused := make([]string, 0, len(outcomes))
	for _, outcome := range outcomes {
		if outcome.EngineRefused {
			refused = append(refused, outcome.DatasetID)
		}
	}
	if len(refused) > 0 {
		if encoded, mErr := json.Marshal(map[string]any{"ids": req.IDs, "engine_refused": refused}); mErr == nil {
			detail = string(encoded)
		}
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "dataset.delete.batch", Resource: "dataset", DetailJSON: detail, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, DeleteDatasetsResponse{Deleted: len(req.IDs)})
}

// ExportDatasets streams the dataset list as CSV.
func (h *Handler) ExportDatasets(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "dataset-export"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	rows, data, err := h.Service.ExportDatasetsForActor(ctx, scope, userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	entry := &model.AuditLog{
		TenantID: scope.ActorTenantID, UserID: c.GetString(middleware.ContextUserID),
		Action: "dataset.exported", Resource: "dataset-export", ResourceID: "csv",
		DetailJSON: fmt.Sprintf(`{"rows":%d,"limit":10000,"scope":%q,"target_tenant_id":%q}`,
			rows, scope.Kind, scope.TargetTenantID),
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	}
	entry.Scope = string(scope.Kind)
	entry.ActorTenantID = scope.ActorTenantID
	entry.TargetTenantID = scope.TargetTenantID
	entry.AuthorizationDecision = "ALLOW"
	entry.AuthorizationPermission = "read:dataset-export"
	entry.AuthorizationPolicyVersion = "explicit-rbac-v1"
	if err := h.RequireAudit(ctx, entry); err != nil {
		response.Err(c, err)
		return
	}
	c.Header("Content-Disposition", `attachment; filename="datasets.csv"`)
	c.Data(200, "text/csv; charset=utf-8", data)
}

// BindDatasetProject assigns a dataset to a tenant project.
func (h *Handler) BindDatasetProject(c *gin.Context) {
	var req BindDatasetProjectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid project binding payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	datasetID := c.Param("id")
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDataset, model.ApprovalActionUpdate, datasetID, map[string]any{"project_id": req.ProjectID}) {
		return
	}
	if err := h.Service.BindDatasetProject(ctx, tenantID, userID, datasetID, req.ProjectID); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "dataset.project", Resource: "dataset", ResourceID: datasetID, DetailJSON: req.ProjectID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, BindDatasetProjectResponse{ID: datasetID, ProjectID: req.ProjectID})
}

// CreateDataset creates a dataset for the authenticated tenant.
func (h *Handler) CreateDataset(c *gin.Context) {
	var req createDatasetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid dataset payload")
		return
	}
	scope, ok := h.resolveGovernanceWriteScope(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	ctx := c.Request.Context()
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDataset, model.ApprovalActionCreate, "new:"+req.Name, map[string]any{"name": req.Name}) {
		return
	}
	ds, err := h.Service.CreateDatasetWithActor(ctx, tenantID, userID, req.Name, nil)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: "dataset.create", Resource: "dataset",
		ResourceID: ds.ID, IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	response.OK(c, ds)
}

// ListDocuments lists documents of a dataset.
func (h *Handler) ListDocuments(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "document"); err != nil {
		response.Err(c, err)
		return
	}
	datasetID := c.Param("id")
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	actorTenantID := c.GetString(middleware.ContextTenantID)
	currentTenantID := scope.CurrentTenantID()
	var items []service.DocumentSummary
	var err error
	if currentTenantID == actorTenantID {
		items, err = h.Service.ListDocumentsForUser(c.Request.Context(), currentTenantID, datasetID, c.GetString(middleware.ContextUserID))
	} else {
		items, err = h.Service.ListDocumentsForScope(c.Request.Context(), scope, datasetID)
	}
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, items)
}

// UploadDocument uploads a document into a dataset via multipart form.
//
// Two field failures are fixed here (doc/350 §3). The file is spooled to disk
// instead of being read into the heap, so the ceiling can be 100 MiB rather than
// "whatever fits in a JSON body". And a body the server refused to read is
// reported as 413/41300 — it used to surface as 400/40000 "file is required",
// which told the caller to attach a file it had already attached.
func (h *Handler) UploadDocument(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	datasetID := c.Param("id")
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)

	if err := h.Service.Authorize(ctx, userID, "append", "document"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	if scope.CurrentTenantID() != tenantID {
		response.Fail(c, 400, 40000, "cross-tenant document upload is not supported")
		return
	}

	file, header, err := c.Request.FormFile("file")
	if err != nil {
		response.Err(c, uploadFormError(c, err))
		return
	}
	defer func() { _ = file.Close() }()

	limit := h.Service.DocumentUploadLimit()
	path, size, err := spoolUpload(file, limit)
	if err != nil {
		response.Err(c, err)
		return
	}
	defer func() { _ = os.Remove(path) }()

	sourceKey := strings.TrimSpace(c.PostForm("source_key"))
	doc, err := h.Service.UploadDocumentFromFile(ctx, tenantID, datasetID, userID, header.Filename, sourceKey, path, size)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, doc)
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "document.upload", Resource: "document", ResourceID: datasetID, DetailJSON: header.Filename, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
}

// uploadFormError classifies the two ways reading the multipart form fails. The
// difference matters to the caller: "the body was too large" is actionable by
// uploading a smaller file, "file is required" is not actionable at all when the
// file was sent and the server dropped it.
func uploadFormError(c *gin.Context, err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return httperr.New(413, 41300, "upload exceeds the request body limit")
	}
	if strings.Contains(err.Error(), "message too large") {
		return httperr.New(413, 41300, "upload exceeds the request body limit")
	}
	if strings.Contains(err.Error(), "multipart:") {
		return httperr.BadRequest(40000, "upload must be a multipart form with a file field")
	}
	return httperr.BadRequest(40000, "file is required")
}

// spoolUpload copies the uploaded file to a temporary file under the upload
// ceiling, and reports the ceiling as 413 rather than letting the copy run until
// the disk fills. Reading one byte past the limit is deliberate: it is how
// "exactly at the limit" and "one byte over" stay distinguishable.
func spoolUpload(src io.Reader, limit int64) (string, int64, error) {
	dir := filepath.Join(os.TempDir(), "ragflow-x-uploads")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", 0, httperr.Internal("upload staging directory unavailable")
	}
	tmp, err := os.CreateTemp(dir, "upload-*")
	if err != nil {
		return "", 0, httperr.Internal("upload staging directory unavailable")
	}
	path := tmp.Name()
	written, copyErr := io.Copy(tmp, io.LimitReader(src, limit+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		_ = os.Remove(path)
		return "", 0, httperr.BadRequest(40000, "upload could not be read")
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return "", 0, httperr.Internal("upload staging failed")
	}
	if written > limit {
		_ = os.Remove(path)
		return "", 0, httperr.New(413, 41300,
			fmt.Sprintf("document exceeds the %d MiB upload limit", limit>>20))
	}
	return path, written, nil
}

// purgeTombstonesRequest is the maintenance escape hatch's input. `reason` is
// required for the same reason a requeue needs one (doc/342): an action that
// changes the state machine without saying why is indistinguishable from a bug
// when someone reads the audit log a month later.
type purgeTombstonesRequest struct {
	DocumentIDs     []string `json:"document_ids"`
	DeleteDocuments bool     `json:"delete_documents"`
	Reason          string   `json:"reason" binding:"required"`
}

// PurgeDatasetTombstones is the administrative repair path for documents whose
// expired source tombstone blocks deletion (doc/350 §2/§4).
//
// It is deliberately not an approval path. The approval executor is what needs
// this repair: requiring an approval to clear the rows that approvals cannot
// clear would be the same deadlock one level up. The guards are a required
// reason, an audit row, an expired-tombstone-only selection, and a governance
// manage permission — the same permission that decides document deletion.
//
// @ID purgeDatasetTombstones
// @Summary 清理过期的源墓碑（管理员）
// @Description 把已过期、但仍处于 tombstone 状态的文档登记为删除完成，可选同时删除引擎文档。仅限过期墓碑；观察期内的墓碑会被拒绝并给出原因。必须填写原因，操作会写入审计。
// @Description Purge expired source tombstones for a dataset. Only expired tombstones are eligible, a reason is required, and the action is audited. Optional document deletion is verified against the engine.
// @Tags 数据集
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "数据集 ID"
// @Param request body purgeTombstonesRequest true "文档范围、是否同时删除引擎文档、原因"
// @Success 200 {object} service.TombstonePurgeResult
// @Failure 400 {object} docs.Envelope "错误码 40000"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Failure 404 {object} docs.Envelope "错误码 404"
// @Router /api/v1/datasets/{id}/tombstones/purge [post]
func (h *Handler) PurgeDatasetTombstones(c *gin.Context) {
	var req purgeTombstonesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "reason is required")
		return
	}
	scope, ok := h.resolveGovernanceWriteScope(c, "document-governance")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	datasetID := c.Param("id")
	userID := c.GetString(middleware.ContextUserID)
	result, err := h.Service.PurgeExpiredTombstones(c.Request.Context(), tenantID, datasetID, userID, req.DocumentIDs, req.DeleteDocuments, req.Reason)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

// ListIncrementalLedger exposes the tenant's logical revision projection.
func (h *Handler) ListIncrementalLedger(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	scope, ok := h.resolveGovernanceScope(c, "document")
	if !ok {
		return
	}
	rows, err := h.Service.ListIncrementalLedgerForActor(ctx, userID, scope.CurrentTenantID(), c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, rows)
}

// ListRemovedIncrementalSources lists the sources a scan removed and says, per row,
// whether it can still be switched back on (B-2, doc/371 §2).
//
// The verdict travels in the payload (`can_restore` / `restore_refusal` /
// `restore_action`) because the panel must not derive it from `state == "tombstone"`: the
// write endpoint refuses more cases than the state string can see (a missing revision, a
// revision that cannot go back online), and a button offered for a row that answers 409 is
// the exact failure doc/366 §5 names.
func (h *Handler) ListRemovedIncrementalSources(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	scope, ok := h.resolveGovernanceScope(c, "document")
	if !ok {
		return
	}
	list, err := h.Service.ListRemovedIncrementalSourcesForActor(ctx, userID, scope.CurrentTenantID(), c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, list)
}

type incrementalScanRequest struct {
	Events   []service.IncrementalSourceEvent `json:"events"`
	Snapshot bool                             `json:"snapshot"`
	// MassRemovalApproved is the second confirmation for a snapshot that would retire
	// more than 20% (or more than 100) of the dataset's live sources. Without it the
	// batch is refused before anything is written (doc/306 §8.6).
	MassRemovalApproved bool `json:"mass_removal_approved"`
}

// ApplyIncrementalSourceBatch accepts a bounded connector snapshot. The batch
// can add/change documents and tombstone sources absent from the snapshot.
func (h *Handler) ApplyIncrementalSourceBatch(c *gin.Context) {
	var req incrementalScanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40295, "invalid incremental batch payload")
		return
	}
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	result, err := h.Service.ApplyIncrementalSourceBatch(ctx, scope.CurrentTenantID(), c.Param("id"), userID, req.Events,
		service.IncrementalBatchOptions{Snapshot: req.Snapshot, MassRemovalApproved: req.MassRemovalApproved})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

type incrementalRestoreRequest struct {
	SourceKey string `json:"source_key"`
	Reason    string `json:"reason"`
}

// RestoreIncrementalSource puts a tombstoned source back online inside its
// observation window without re-parsing it (doc/306 §8.6). It re-publishes the
// revision through the ordinary publication path, so the gate runs again.
func (h *Handler) RestoreIncrementalSource(c *gin.Context) {
	var req incrementalRestoreRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "source_key and reason are required")
		return
	}
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	result, err := h.Service.RestoreIncrementalSource(ctx, scope.CurrentTenantID(), c.Param("id"), userID, req.SourceKey, req.Reason)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

type parseRequest struct {
	DocumentIDs []string `json:"document_ids"`
}

// ParseDocuments triggers parsing for documents of a dataset.
func (h *Handler) ParseDocuments(c *gin.Context) {
	var req parseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid parse payload")
		return
	}
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	datasetID := c.Param("id")
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	// The engine has no "parse everything" form: an empty list comes back as
	// `code:102 document_ids is required`, which used to surface as
	// `502 ragflow parse documents failed` — an outage message for a caller
	// error. Same guard as stop/status/delete.
	if len(req.DocumentIDs) == 0 {
		response.Fail(c, 400, 40000, "document_ids is required")
		return
	}
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	if crossTenant {
		if len(req.DocumentIDs) != 1 {
			response.Fail(c, 400, 40000, "cross-tenant document operations require one selected document")
			return
		}
		payload, payloadErr := payloadFromRequest(map[string]any{"dataset_id": datasetID, "document_id": req.DocumentIDs[0]})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocument, model.ApprovalActionParse, req.DocumentIDs[0], payload) {
			return
		}
	}
	if err := h.Service.ParseDocuments(c.Request.Context(), tenantID, datasetID, req.DocumentIDs); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "document.parse", Resource: "document", ResourceID: datasetID, DetailJSON: strings.Join(req.DocumentIDs, ","), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, ParseDocumentsResponse{Parsed: len(req.DocumentIDs)})
}

// StopDocuments stops parsing for documents of a dataset.
func (h *Handler) StopDocuments(c *gin.Context) {
	var req parseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid stop payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	datasetID := c.Param("id")
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	if crossTenant {
		if len(req.DocumentIDs) != 1 {
			response.Fail(c, 400, 40000, "cross-tenant document operations require one selected document")
			return
		}
		payload, payloadErr := payloadFromRequest(map[string]any{"dataset_id": datasetID, "document_id": req.DocumentIDs[0]})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocument, model.ApprovalActionStop, req.DocumentIDs[0], payload) {
			return
		}
	}
	if err := h.Service.StopDocuments(ctx, tenantID, datasetID, req.DocumentIDs); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: c.GetString(middleware.ContextUserID), Action: "document.stop", Resource: "document", ResourceID: datasetID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, StopDocumentsResponse{Stopped: len(req.DocumentIDs)})
}

// DeleteDocuments removes documents from a dataset.
func (h *Handler) DeleteDocuments(c *gin.Context) {
	var req parseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid delete payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	datasetID := c.Param("id")
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "delete:own", "document"); err != nil {
		response.Err(c, err)
		return
	}
	if len(req.DocumentIDs) == 0 {
		response.Fail(c, 400, 40000, "document_ids is required")
		return
	}
	canDeleteAll := h.Service.Authorize(ctx, userID, "execute", "document") == nil
	if !canDeleteAll {
		if crossTenant {
			response.Fail(c, 403, 40300, "cross-tenant document deletion requires document governance")
			return
		}
		if err := h.Service.DeleteOwnedDocuments(ctx, tenantID, datasetID, userID, req.DocumentIDs); err != nil {
			var due *service.DueTombstoneError
			if errors.As(err, &due) {
				response.Fail(c, 409, 40294, "expired tombstones require governance approval; ask a document governance owner to delete it")
				return
			}
			response.Err(c, err)
			return
		}
		h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "document.delete.own", Resource: "document", ResourceID: datasetID, DetailJSON: strings.Join(req.DocumentIDs, ","), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
		response.OK(c, DeleteDocumentsResponse{Deleted: len(req.DocumentIDs)})
		return
	}
	if crossTenant {
		if len(req.DocumentIDs) != 1 {
			response.Fail(c, 400, 40000, "cross-tenant document operations require one selected document")
			return
		}
		payload, payloadErr := payloadFromRequest(map[string]any{"dataset_id": datasetID, "document_id": req.DocumentIDs[0]})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocument, model.ApprovalActionDelete, req.DocumentIDs[0], payload) {
			return
		}
	}
	err := h.Service.DeleteDocuments(ctx, tenantID, datasetID, req.DocumentIDs)
	var due *service.DueTombstoneError
	if errors.As(err, &due) {
		h.deleteWithExpiredTombstoneApprovals(c, tenantID, datasetID, userID, req.DocumentIDs, due)
		return
	}
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: c.GetString(middleware.ContextUserID), Action: "document.delete", Resource: "document", ResourceID: datasetID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, DeleteDocumentsResponse{Deleted: len(req.DocumentIDs)})
}

// deleteWithExpiredTombstoneApprovals handles a batch delete in which some
// documents are expired source tombstones. It deletes what may be deleted and
// asks the approval gate for the rest, one object per request, because an
// approval names a single object.
//
// When the gate reports "no policy" for a same-tenant document, the deletion is
// allowed and audited (v0.8 decision A+C): a workspace that has not configured a
// delete policy has nobody to ask, and a permanent 409 would make the document
// undeletable rather than governed. The allow-and-audit branch is deliberately
// absent for cross-tenant writes, where `approvalRequest` refuses instead.
func (h *Handler) deleteWithExpiredTombstoneApprovals(
	c *gin.Context, tenantID, datasetID, userID string, requestedIDs []string, due *service.DueTombstoneError,
) {
	ctx := c.Request.Context()
	blocked := make(map[string]struct{}, len(due.DocumentIDs))
	for _, documentID := range due.DocumentIDs {
		blocked[documentID] = struct{}{}
	}
	deletable := make([]string, 0, len(requestedIDs))
	for _, documentID := range requestedIDs {
		if _, exists := blocked[documentID]; !exists {
			deletable = append(deletable, documentID)
		}
	}
	deleted := 0
	if len(deletable) > 0 {
		if err := h.Service.DeleteDocuments(ctx, tenantID, datasetID, deletable); err != nil {
			response.Err(c, err)
			return
		}
		deleted = len(deletable)
	}
	pending := make([]string, 0, len(due.DocumentIDs))
	requests := make([]string, 0, len(due.DocumentIDs))
	baseKey := c.GetHeader("Idempotency-Key")
	for _, documentID := range due.DocumentIDs {
		payload, payloadErr := payloadFromRequest(map[string]any{
			"dataset_id": datasetID, "document_id": documentID,
			"reason": "expired source tombstone",
		})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		idempotencyKey := ""
		if baseKey != "" {
			idempotencyKey = baseKey + "/" + documentID
		}
		// Only a same-tenant request reaches this loop: a cross-tenant delete is
		// already one document and was answered above, so `ApprovalGate` (not the
		// cross-tenant variant) is the gate that applies here. The cross-tenant
		// "a policy must exist" rule stays in `approvalHoldForTenant` alone.
		approval, hold, err := h.Service.ApprovalGate(
			ctx, c.GetString(middleware.ContextUserID), model.ApprovalObjectDocument, model.ApprovalActionDelete,
			documentID, payload, idempotencyKey,
		)
		if err != nil {
			response.Err(c, err)
			return
		}
		if hold {
			pending = append(pending, documentID)
			requests = append(requests, approval.RequestNo)
			continue
		}
		if err := h.Service.DeleteExpiredTombstonesWithoutPolicy(ctx, tenantID, datasetID, userID, []string{documentID}); err != nil {
			response.Err(c, err)
			return
		}
		deleted++
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "document.delete", Resource: "document", ResourceID: datasetID, DetailJSON: strings.Join(requestedIDs, ","), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	result := DeleteDocumentsResponse{Deleted: deleted, PendingApprovalDocumentIDs: pending, ApprovalRequestNos: requests}
	if len(pending) > 0 {
		c.Header("X-Approval-Request-Id", requests[0])
		response.Accepted(c, result)
		return
	}
	response.OK(c, result)
}

// UpdateDataset renames a dataset.
// SetDocumentsStatus enables or disables the selected documents of a dataset.
func (h *Handler) SetDocumentsStatus(c *gin.Context) {
	var req SetDocumentsStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid document status payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	if len(req.DocumentIDs) == 0 {
		response.Fail(c, 400, 40000, "document_ids is required")
		return
	}
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	action := model.ApprovalActionDisable
	if req.Enabled {
		action = model.ApprovalActionEnable
	}
	if crossTenant {
		if len(req.DocumentIDs) != 1 {
			response.Fail(c, 400, 40000, "cross-tenant document operations require one selected document")
			return
		}
		payload, payloadErr := payloadFromRequest(map[string]any{
			"dataset_id": datasetID, "document_id": req.DocumentIDs[0], "enabled": req.Enabled,
		})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocument, action, req.DocumentIDs[0], payload) {
			return
		}
	}
	if err := h.Service.SetDocumentsStatus(ctx, tenantID, datasetID, req.DocumentIDs, req.Enabled); err != nil {
		response.Err(c, err)
		return
	}
	actionName := "document.disable"
	if req.Enabled {
		actionName = "document.enable"
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: actionName, Resource: "document", ResourceID: strings.Join(req.DocumentIDs, ","), DetailJSON: strings.Join(req.DocumentIDs, ","), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, SetDocumentsStatusResponse{Enabled: req.Enabled, Updated: len(req.DocumentIDs)})
}

// UpdateDocumentMetadata replaces a document's metadata configuration.
func (h *Handler) UpdateDocumentMetadata(c *gin.Context) {
	var req UpdateDocumentMetadataRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid metadata payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	docID := c.Param("docId")
	if req.Metadata == nil {
		response.Fail(c, 400, 40000, "metadata is required")
		return
	}
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	payload, payloadErr := payloadFromRequest(map[string]any{
		"dataset_id": datasetID, "document_id": docID, "metadata": req.Metadata,
	})
	if payloadErr != nil {
		response.Err(c, payloadErr)
		return
	}
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocument, model.ApprovalActionUpdate, docID, payload) {
		return
	}
	if err := h.Service.UpdateDocumentMetadata(ctx, tenantID, datasetID, docID, req.Metadata); err != nil {
		response.Err(c, err)
		return
	}
	metaJSON, _ := json.Marshal(req.Metadata)
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "document.metadata", Resource: "document", ResourceID: docID, DetailJSON: string(metaJSON), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, UpdateDocumentMetadataResponse{DocumentID: docID, Updated: true})
}

// ListDocumentChunks returns a document's parsed chunks for verification.
func (h *Handler) ListDocumentChunks(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	docID := c.Param("docId")
	if err := h.Service.Authorize(ctx, userID, "read", "document"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "document")
	if !ok {
		return
	}
	page, pageSize := pageParams(c)
	if pageSize > 100 {
		pageSize = 100
	}
	chunks, total, err := h.Service.ListDocumentChunksForScope(ctx, scope, userID, datasetID, docID, page, pageSize)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, chunks, total, page, pageSize)
}

// PreviewDocument streams a document's raw file so the original can be shown
// alongside its parsed chunks.
func (h *Handler) PreviewDocument(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	docID := c.Param("docId")
	if err := h.Service.Authorize(ctx, userID, "read", "document"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "document")
	if !ok {
		return
	}
	data, ct, err := h.Service.GetDocumentContentForScope(ctx, scope, userID, datasetID, docID)
	if err != nil {
		response.Err(c, err)
		return
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	c.Data(200, ct, data)
}

// DeleteDocumentChunks deletes the selected chunks of a document.
func (h *Handler) DeleteDocumentChunks(c *gin.Context) {
	var req DeleteDocumentChunksRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid chunk payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	docID := c.Param("docId")
	if len(req.ChunkIDs) == 0 {
		response.Fail(c, 400, 40000, "chunk_ids is required")
		return
	}
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	if crossTenant {
		if len(req.ChunkIDs) != 1 {
			response.Fail(c, 400, 40000, "cross-tenant chunk operations require one selected chunk")
			return
		}
		payload, payloadErr := payloadFromRequest(map[string]any{
			"dataset_id": datasetID, "document_id": docID, "chunk_id": req.ChunkIDs[0],
		})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocumentChunk, model.ApprovalActionDelete, req.ChunkIDs[0], payload) {
			return
		}
	}
	if err := h.Service.DeleteChunks(ctx, tenantID, datasetID, docID, req.ChunkIDs); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "chunk.delete", Resource: "document", ResourceID: docID, DetailJSON: strings.Join(req.ChunkIDs, ","), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, DeleteDocumentChunksResponse{Deleted: len(req.ChunkIDs)})
}

// SetDocumentChunksAvailable enables or disables the selected chunks.
func (h *Handler) SetDocumentChunksAvailable(c *gin.Context) {
	var req SetDocumentChunksAvailableRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid chunk payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	docID := c.Param("docId")
	if len(req.ChunkIDs) == 0 {
		response.Fail(c, 400, 40000, "chunk_ids is required")
		return
	}
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	action := model.ApprovalActionDisable
	if req.Enabled {
		action = model.ApprovalActionEnable
	}
	if crossTenant {
		if len(req.ChunkIDs) != 1 {
			response.Fail(c, 400, 40000, "cross-tenant chunk operations require one selected chunk")
			return
		}
		payload, payloadErr := payloadFromRequest(map[string]any{
			"dataset_id": datasetID, "document_id": docID, "chunk_id": req.ChunkIDs[0], "enabled": req.Enabled,
		})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocumentChunk, action, req.ChunkIDs[0], payload) {
			return
		}
	}
	if err := h.Service.SetChunksAvailable(ctx, tenantID, datasetID, docID, req.ChunkIDs, req.Enabled); err != nil {
		response.Err(c, err)
		return
	}
	actionName := "chunk.disable"
	if req.Enabled {
		actionName = "chunk.enable"
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: actionName, Resource: "document", ResourceID: docID, DetailJSON: strings.Join(req.ChunkIDs, ","), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, SetDocumentChunksAvailableResponse{Enabled: req.Enabled, Updated: len(req.ChunkIDs)})
}

// AddDocumentChunk appends a manually authored chunk to a parsed document.
func (h *Handler) AddDocumentChunk(c *gin.Context) {
	var req AddDocumentChunkRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid chunk payload")
		return
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		response.Fail(c, 400, 40000, "content is required")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	docID := c.Param("docId")
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	if crossTenant {
		payload, payloadErr := payloadFromRequest(map[string]any{
			"dataset_id": datasetID, "document_id": docID,
			"content": content, "important_keywords": req.ImportantKeywords, "questions": req.Questions,
		})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocumentChunk, model.ApprovalActionCreate, "new:chunk", payload) {
			return
		}
	}
	chunk, err := h.Service.AddChunk(ctx, tenantID, datasetID, docID, ragflow.AddChunkInput{
		Content:           content,
		ImportantKeywords: req.ImportantKeywords,
		Questions:         req.Questions,
	})
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "chunk.create", Resource: "document", ResourceID: docID, DetailJSON: chunk.ID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, AddDocumentChunkResponse{Chunk: chunk})
}

// UpdateDocumentChunk rewrites an existing chunk's editable fields.
func (h *Handler) UpdateDocumentChunk(c *gin.Context) {
	var req UpdateDocumentChunkRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid chunk payload")
		return
	}
	if req.Content == nil && req.ImportantKeywords == nil && req.Questions == nil {
		response.Fail(c, 400, 40000, "at least one editable field is required")
		return
	}
	var content *string
	if req.Content != nil {
		trimmed := strings.TrimSpace(*req.Content)
		if trimmed == "" {
			response.Fail(c, 400, 40000, "content must not be blank")
			return
		}
		content = &trimmed
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "document")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	docID := c.Param("docId")
	chunkID := c.Param("chunkId")
	if err := h.Service.Authorize(ctx, userID, "execute", "document"); err != nil {
		response.Err(c, err)
		return
	}
	if crossTenant {
		payload, payloadErr := payloadFromRequest(map[string]any{
			"dataset_id": datasetID, "document_id": docID, "chunk_id": chunkID,
			"content": content, "important_keywords": req.ImportantKeywords, "questions": req.Questions,
		})
		if payloadErr != nil {
			response.Err(c, payloadErr)
			return
		}
		if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDocumentChunk, model.ApprovalActionUpdate, chunkID, payload) {
			return
		}
	}
	if err := h.Service.UpdateChunk(ctx, tenantID, datasetID, docID, chunkID, ragflow.UpdateChunkInput{
		Content:           content,
		ImportantKeywords: req.ImportantKeywords,
		Questions:         req.Questions,
	}); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "chunk.update", Resource: "document", ResourceID: docID, DetailJSON: chunkID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, UpdateDocumentChunkResponse{Updated: true})
}

// GetDatasetParseProfile returns the dataset's current parse profile plus the
// write-impact pre-check the repair UI needs (doc/276 §7.4).
func (h *Handler) GetDatasetParseProfile(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	profile, err := h.Service.GetParseProfile(ctx, scope.CurrentTenantID(), c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, profile)
}

// ApplyDatasetParseProfile is the single protected channel for the
// `apply_parse_profile` repair action (doc/276 §7.4 / R4). It refuses to rewrite
// already-parsed content and refuses to touch a shared dataset without an
// explicit acknowledgement.
func (h *Handler) ApplyDatasetParseProfile(c *gin.Context) {
	var req service.ParseProfileInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid parse profile payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	if err := h.Service.Authorize(ctx, userID, "manage", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDataset, model.ApprovalActionUpdate, datasetID,
		map[string]any{"chunk_method": req.ChunkMethod}) {
		return
	}
	profile, err := h.Service.ApplyParseProfile(ctx, tenantID, userID, datasetID, req)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, profile)
}

// GetDatasetConfig returns a dataset's parsing/embedding/permission config.
func (h *Handler) GetDatasetConfig(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	if err := h.Service.Authorize(ctx, userID, "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "dataset")
	if !ok {
		return
	}
	cfg, err := h.Service.GetDatasetConfigForScope(ctx, scope, datasetID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, cfg)
}

// UpdateDatasetConfig updates a dataset's config (parser, embedding, permission).
func (h *Handler) UpdateDatasetConfig(c *gin.Context) {
	var req ragflow.DatasetConfigUpdate
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid dataset config payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	datasetID := c.Param("id")
	if err := h.Service.Authorize(ctx, userID, "manage", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	payload, err := payloadFromRequest(req)
	if err != nil {
		response.Err(c, err)
		return
	}
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDataset, model.ApprovalActionUpdate, datasetID, payload) {
		return
	}
	if err := h.Service.UpdateDatasetConfig(ctx, tenantID, datasetID, req); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "dataset.config", Resource: "dataset", ResourceID: datasetID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, UpdateDatasetConfigResponse{ID: datasetID, Updated: true})
}
func (h *Handler) UpdateDataset(c *gin.Context) {

	var req updateDatasetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid dataset payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	datasetID := c.Param("id")
	name := strings.TrimSpace(req.Name)
	if name == "" && req.CompilationTokenBudget == nil && req.PushdownEnabled == nil {
		response.Fail(c, 400, httperr.CodeDatasetPatchEmpty,
			"nothing to update: send name, compilation_token_budget or pushdown_enabled")
		return
	}
	approvalPayload := map[string]any{"name": name}
	if req.PushdownEnabled != nil {
		approvalPayload["pushdown_enabled"] = *req.PushdownEnabled
	}
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectDataset, model.ApprovalActionUpdate, datasetID, approvalPayload) {
		return
	}
	// Empty name keeps the current display name (pushdown/budget-only update).
	ds, err := h.Service.UpdateDataset(ctx, tenantID, datasetID, name)
	if err != nil {
		response.Err(c, err)
		return
	}
	if req.CompilationTokenBudget != nil {
		if err := h.Service.UpdateDatasetCompilationBudget(ctx, tenantID, datasetID, *req.CompilationTokenBudget); err != nil {
			response.Err(c, err)
			return
		}
	}
	if req.PushdownEnabled != nil {
		if err := h.Service.SetDatasetPushdown(ctx, tenantID, userID, datasetID, *req.PushdownEnabled, req.AcknowledgeSharedImpact); err != nil {
			response.Err(c, err)
			return
		}
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "dataset.update", Resource: "dataset", ResourceID: datasetID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, ds)
}
