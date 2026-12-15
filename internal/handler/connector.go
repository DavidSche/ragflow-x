package handler

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// connectorPayloadFromRequest builds the approval/creation payload surface.
type connectorPayloadFromRequest struct {
	Name                string         `json:"name"`
	Provider            string         `json:"provider"`
	ProviderType        string         `json:"provider_type"` // doc/225 §7.2 spelling
	AdapterKind         string         `json:"adapter_kind"`
	ExternalConnectorID string         `json:"external_connector_id"`
	TargetDataset       string         `json:"target_dataset_id"`
	Spec                map[string]any `json:"spec"`
	Credential          map[string]any `json:"credential"`
	// Schedule accepts either the flat form ("schedule":"interval") or the
	// doc/225 §7.2 object form ({"kind":"interval","minutes":30}).
	Schedule      any   `json:"schedule"`
	ScheduleValue int   `json:"schedule_value"`
	TZOffsetMin   *int  `json:"schedule_tz_offset_min"`
	Sensitive     *bool `json:"sensitive"`
	Enabled       *bool `json:"enabled"`
}

func (p connectorPayloadFromRequest) provider() string {
	if strings.TrimSpace(p.Provider) != "" {
		return p.Provider
	}
	return p.ProviderType
}

func (p connectorPayloadFromRequest) schedule() (string, int) {
	kind, value := normalizeConnectorScheduleInput(p.Schedule, p.ScheduleValue)
	// doc/225 F7: the object form carries a wall-clock HHMM; store UTC
	// minute-of-day. Flat schedule_value is already UTC (legacy/API form).
	if kind == model.ConnectorScheduleDaily {
		if _, ok := p.Schedule.(map[string]any); ok {
			value = connectorLocalMinuteToUTC(value, p.tzOffset())
		}
	}
	return kind, value
}

// tzOffset returns the display offset; daily object payloads default to +08:00
// (doc/225 F7) when the client omits it.
func (p connectorPayloadFromRequest) tzOffset() int {
	if p.TZOffsetMin == nil {
		if p.Schedule != nil {
			return model.ConnectorDefaultTZOffsetMin
		}
		return 0
	}
	return *p.TZOffsetMin
}

func connectorLocalMinuteToUTC(value, offset int) int {
	offset %= 1440
	return ((value-offset)%1440 + 1440) % 1440
}

func (p connectorPayloadFromRequest) toMap() map[string]any {
	kind, value := p.schedule()
	out := map[string]any{
		"name":                   p.Name,
		"provider":               p.provider(),
		"adapter_kind":           strings.TrimSpace(p.AdapterKind),
		"external_connector_id":  strings.TrimSpace(p.ExternalConnectorID),
		"target_dataset_id":      strings.TrimSpace(p.TargetDataset),
		"spec":                   p.Spec,
		"credential":             p.Credential,
		"schedule":               kind,
		"schedule_value":         value,
		"schedule_tz_offset_min": p.tzOffset(),
	}
	if p.Sensitive != nil {
		out["sensitive"] = *p.Sensitive
	}
	if p.Enabled != nil {
		out["enabled"] = *p.Enabled
	}
	return out
}

// normalizeConnectorScheduleInput accepts the string kind ("interval") and the
// documented object form ({"kind":"daily","hhmm":"09:30"}).
func normalizeConnectorScheduleInput(raw any, fallbackValue int) (string, int) {
	switch v := raw.(type) {
	case nil:
		return "", fallbackValue
	case string:
		return strings.TrimSpace(v), fallbackValue
	case map[string]any:
		kind, _ := v["kind"].(string)
		kind = strings.TrimSpace(kind)
		if n, ok := numericScheduleValue(v["minutes"]); ok {
			return kind, n
		}
		if n, ok := numericScheduleValue(v["value"]); ok {
			return kind, n
		}
		if hhmm, ok := v["hhmm"].(string); ok {
			if n, ok := parseHHMM(hhmm); ok {
				return kind, n
			}
		}
		return kind, fallbackValue
	default:
		return "", fallbackValue
	}
}

func numericScheduleValue(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	}
	return 0, false
}

func parseHHMM(v string) (int, bool) {
	parts := strings.SplitN(strings.TrimSpace(v), ":", 2)
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func (h *Handler) ListConnectors(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "connector")
	if !ok {
		return
	}
	if !h.requireSensitiveGovernanceRead(c, scope) {
		return
	}
	page, pageSize := pageAndSize(c)
	var tenantIDs []string
	if !scope.ScopeAll() {
		tenantIDs = scope.AllowedTenantIDs
	}
	status := strings.TrimSpace(c.Query("status"))
	datasetID := strings.TrimSpace(c.Query("dataset_id"))
	list, total, err := h.Service.ListConnectors(c.Request.Context(), scope.ScopeAll(), tenantIDs, status, datasetID, page, pageSize)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, list, total, page, pageSize)
}

// ListConnectorProvidersMeta is a platform-wide capability read; no tenant
// scope applies.
func (h *Handler) ListConnectorProvidersMeta(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, h.Service.ConnectorProvidersMeta())
}

// ListConnectorMappings lists the object mappings of one binding.
func (h *Handler) ListConnectorMappings(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	rows, err := h.Service.ListConnectorMappings(c.Request.Context(), true, nil, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, ConnectorMappingList{Items: rows})
}

// SaveConnectorMapping writes one object mapping (doc/306 §11.3).
func (h *Handler) SaveConnectorMapping(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	var req = service.SourceMappingInput{}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector mapping payload")
		return
	}
	mapping, changed, err := h.Service.SaveConnectorMapping(c.Request.Context(), true, nil, c.Param("id"), req)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, SaveConnectorMappingResponse{Mapping: *mapping, Republished: changed})
}

// ListConnectorTables lists the tables and views the bound source offers, so the
// wizard can offer the source's own list instead of a text field a human copies
// table names into.
func (h *Handler) ListConnectorTables(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	view, err := h.Service.ConnectorTablesOverview(c.Request.Context(), true, nil, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, ConnectorTablesList{Items: view.Items, Missing: view.Missing, PendingNew: view.PendingNew})
}

// SuggestConnectorTableFor derives a default mapping for one table the binding does
// not publish from yet (doc/410 §8.4). It reads the stored spec and credential, so
// the adoption dialog cannot be used to probe a source the caller cannot reach
// through the binding itself.
func (h *Handler) SuggestConnectorTableFor(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	result, err := h.Service.SuggestConnectorTableFor(c.Request.Context(), false, []string{tenantID}, c.Param("id"), c.Query("table"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

// AdoptConnectorTable adds one table to a binding's spec (doc/410 §3.4, §8.4).
//
// The body is one table and its mapping, never a whole spec: an adoption is an
// intent about one table, and an endpoint that accepted the spec could be used to
// rewrite the other tables' mappings without saying so.
func (h *Handler) AdoptConnectorTable(c *gin.Context) {
	var req AdoptConnectorTableRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector table payload")
		return
	}
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	// Probing is the point of the step: a table adopted on a mapping nobody measured
	// publishes duplicates until someone notices. `probe:false` stays available for
	// the slow-source case, and it is the caller's word, not a default.
	probe := true
	if req.Probe != nil {
		probe = *req.Probe
	}
	_, result, err := h.Service.AdoptConnectorTable(ctx, false, []string{tenantID}, c.Param("id"), service.ConnectorTableAdoptInput{
		Table: req.Table, Mapping: req.Mapping, Probe: probe,
	})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

// PreviewConnectorTableRetire sizes a retirement before anyone confirms it
// (doc/410 §3.4). A GET because it changes nothing: reading how many documents
// would stop being updated must be possible without deciding to stop updating them.
func (h *Handler) PreviewConnectorTableRetire(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	preview, err := h.Service.PreviewConnectorTableRetire(c.Request.Context(), false, []string{tenantID}, c.Param("id"), connectorTableQuery(c))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, preview)
}

// RetireConnectorTables removes tables from a binding and retires their documents
// (doc/410 §3.4, §12 P6).
//
// `mass_removal_approved` is a separate field rather than a flag on the table list
// for the same reason the incremental batch keeps it separate: it is a second
// question, and a caller answering the first should not answer the second by
// accident.
func (h *Handler) RetireConnectorTables(c *gin.Context) {
	var req RetireConnectorTablesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector table retire payload")
		return
	}
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	result, err := h.Service.RetireConnectorTables(ctx, false, []string{tenantID}, c.Param("id"), req.Tables, req.MassRemovalApproved)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

// connectorTableQuery reads the tables a retire preview is about. Repeated `table`
// parameters and one comma-separated `tables` both work, so a client that builds
// URLs with a list library does not have to know which one this endpoint prefers.
func connectorTableQuery(c *gin.Context) []string {
	out := make([]string, 0, 2)
	out = append(out, c.QueryArray("table")...)
	for _, part := range strings.Split(c.Query("tables"), ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (h *Handler) CreateConnector(c *gin.Context) {
	var req connectorPayloadFromRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector payload")
		return
	}
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	sensitive := req.Sensitive != nil && *req.Sensitive
	payload, err := h.Service.SealConnectorApprovalPayload(req.toMap())
	if err != nil {
		response.Err(c, err)
		return
	}
	if h.approvalHoldForce(c, model.ApprovalObjectConnector, model.ApprovalActionCreate, "new:"+req.provider(), payload, sensitive) {
		return
	}
	kind, value := req.schedule()
	in := service.ConnectorCreateInput{
		Name:                req.Name,
		Provider:            req.provider(),
		AdapterKind:         req.AdapterKind,
		ExternalConnectorID: req.ExternalConnectorID,
		TargetDatasetID:     req.TargetDataset,
		ScheduleKind:        kind,
		ScheduleValue:       value,
		ScheduleTZOffsetMin: req.tzOffset(),
		Sensitive:           req.Sensitive != nil && *req.Sensitive,
		Enabled:             req.Enabled,
		CreatedBy:           userID,
	}
	if req.Spec != nil {
		if b, err := jsonMarshalMap(req.Spec); err == nil {
			in.SpecJSON = string(b)
		}
	}
	if req.Credential != nil {
		if b, err := jsonMarshalMap(req.Credential); err == nil {
			in.CredentialJSON = string(b)
		}
	}
	view, err := h.Service.CreateConnector(ctx, tenantID, in)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: "connector.create",
		Resource: "connector", ResourceID: view.ID,
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	response.OK(c, view)
}

// TestConnector probes an unsaved provider/spec/credential triple (wizard
// validation); the persisted probe lives at POST /connectors/:id/test.
func (h *Handler) TestConnector(c *gin.Context) {
	var req TestConnectorRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector test payload")
		return
	}
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	specJSON, _ := jsonMarshalMap(req.Spec)
	credJSON, _ := jsonMarshalMap(req.Credential)
	err := h.Service.TestConnector(ctx, service.ConnectorTestInput{
		Provider: req.Provider, SpecJSON: string(specJSON), CredentialJSON: string(credJSON),
	})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, TestConnectorResponse{Ok: true})
}

// SuggestConnectorTables derives a default mapping for every table of an unsaved
// source, so the wizard can show "this is what we would sync, and why" instead of
// an empty form per table (doc/410 §8.2).
//
// This is the read-only half of the two-step design: it reports catalog facts and
// leaves the rows that need real data at `unverified`. Nothing is persisted and
// nothing is enqueued — the settings only become a connector when the wizard
// submits it.
func (h *Handler) SuggestConnectorTables(c *gin.Context) {
	var req SuggestConnectorTablesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector suggest payload")
		return
	}
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	specJSON, _ := jsonMarshalMap(req.Spec)
	credJSON, _ := jsonMarshalMap(req.Credential)
	result, err := h.Service.SuggestConnectorTables(ctx, service.ConnectorSuggestInput{
		Provider:       req.Provider,
		SpecJSON:       string(specJSON),
		CredentialJSON: string(credJSON),
		Tables:         req.Tables,
		Limit:          req.Limit,
	})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

// ValidateConnectorTables checks table mappings against the live source before a
// connector is created or updated (doc/410 §7, §8.3).
//
// Nothing is persisted and nothing is enqueued: the endpoint exists so the wizard
// can tell an operator "this key is not unique" while they are still on the step,
// instead of after the first scan has already published a hundred duplicates.
func (h *Handler) ValidateConnectorTables(c *gin.Context) {
	var req ValidateConnectorTablesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector validate payload")
		return
	}
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	specJSON, _ := jsonMarshalMap(req.Spec)
	credJSON, _ := jsonMarshalMap(req.Credential)
	result, err := h.Service.ValidateConnectorTables(ctx, service.ConnectorValidateInput{
		Provider:       req.Provider,
		SpecJSON:       string(specJSON),
		CredentialJSON: string(credJSON),
		Tables:         req.Tables,
		Probe:          req.Probe,
	})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, result)
}

// TestConnectorByID probes a persisted connector (read-only; doc/225 §7.2).
func (h *Handler) TestConnectorByID(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "connector")
	if !ok {
		return
	}
	health, err := h.Service.TestConnectorByID(c.Request.Context(), scope.ScopeAll(), scope.AllowedTenantIDs, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, health)
}

func (h *Handler) GetConnector(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "connector")
	if !ok {
		return
	}
	if !h.requireSensitiveGovernanceRead(c, scope) {
		return
	}
	view, err := h.Service.GetConnectorForScope(c.Request.Context(), scope.ScopeAll(), scope.AllowedTenantIDs, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, view)
}

func (h *Handler) UpdateConnector(c *gin.Context) {
	var req connectorPayloadFromRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector payload")
		return
	}
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	id := c.Param("id")
	current, gerr := h.Service.GetConnectorForScope(ctx, false, []string{tenantID}, id)
	if gerr != nil {
		response.Err(c, gerr)
		return
	}
	approvalAction := model.ApprovalActionUpdate
	if len(req.Credential) > 0 {
		// Credential rotation is its own approval action (doc/225 §7.1).
		approvalAction = model.ApprovalActionRotateCredential
	}
	// Sensitive sources always gate writes (doc/225 §9), even without a
	// matching policy; the approval payload carries the effective flag.
	payload := req.toMap()
	effectiveSensitive := current.Sensitive
	if req.Sensitive != nil {
		effectiveSensitive = *req.Sensitive
	}
	payload["sensitive"] = effectiveSensitive
	if payload["provider"] == "" {
		payload["provider"] = current.Provider
	}
	payload, err := h.Service.SealConnectorApprovalPayload(payload)
	if err != nil {
		response.Err(c, err)
		return
	}
	if h.approvalHoldForce(c, model.ApprovalObjectConnector, approvalAction, id, payload, effectiveSensitive) {
		return
	}
	kind, value := req.schedule()
	in := service.ConnectorUpdateInput{
		Name:                req.Name,
		Provider:            req.provider(),
		AdapterKind:         req.AdapterKind,
		ExternalConnectorID: req.ExternalConnectorID,
		TargetDatasetID:     req.TargetDataset,
		ScheduleKind:        kind,
		ScheduleValue:       value,
		ScheduleTZOffsetMin: req.tzOffset(),
		ScheduleTZOffsetSet: req.TZOffsetMin != nil || req.Schedule != nil,
		Sensitive:           req.Sensitive,
		Enabled:             req.Enabled,
	}
	// PUT is a partial update: an omitted spec/credential must leave the
	// stored value untouched, not overwrite it with an empty object.
	if req.Spec != nil {
		if b, err := jsonMarshalMap(req.Spec); err == nil {
			in.SpecJSON = string(b)
		}
	}
	if req.Credential != nil {
		if b, err := jsonMarshalMap(req.Credential); err == nil {
			in.CredentialJSON = string(b)
		}
	}
	view, err := h.Service.UpdateConnector(ctx, false, []string{tenantID}, id, in)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: "connector.update",
		Resource: "connector", ResourceID: view.ID,
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	response.OK(c, view)
}

func (h *Handler) DeleteConnector(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	id := c.Param("id")
	// withdraw_documents is the delete dialog's "also take down the documents it synced"
	// checkbox. Default false: a delete stops future syncs and leaves what is already
	// searchable searchable, and only an explicit tick retires it (doc/225 F4).
	withdraw := strings.EqualFold(c.Query("withdraw_documents"), "true")
	current, gerr := h.Service.GetConnectorForScope(ctx, false, []string{tenantID}, id)
	if gerr != nil {
		response.Err(c, gerr)
		return
	}
	payload := map[string]any{
		"provider": current.Provider, "sensitive": current.Sensitive,
		"withdraw_documents": withdraw,
	}
	if h.approvalHoldForce(c, model.ApprovalObjectConnector, model.ApprovalActionDelete, id, payload, current.Sensitive) {
		return
	}
	if err := h.Service.DeleteConnector(ctx, false, []string{tenantID}, id,
		service.DeleteConnectorOptions{WithdrawDocuments: withdraw}); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: "connector.delete",
		Resource: "connector", ResourceID: id,
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	response.OK(c, DeleteConnectorResponse{Ok: true})
}

// SetConnectorEnabled handles both POST /enable and POST /disable; the router
// registers the shared handler under both paths.
func (h *Handler) SetConnectorEnabled(c *gin.Context) {
	disabled := strings.HasSuffix(c.Request.URL.Path, "/disable") || c.Param("state") == "disable"
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	id := c.Param("id")
	current, gerr := h.Service.GetConnectorForScope(ctx, false, []string{tenantID}, id)
	if gerr != nil {
		response.Err(c, gerr)
		return
	}
	payload := map[string]any{"provider": current.Provider, "sensitive": current.Sensitive, "enabled": !disabled}
	if h.approvalHoldForce(c, model.ApprovalObjectConnector, model.ApprovalActionUpdate, id, payload, current.Sensitive) {
		return
	}
	if err := h.Service.SetConnectorEnabled(ctx, false, []string{tenantID}, id, disabled); err != nil {
		response.Err(c, err)
		return
	}
	action := "connector.enable"
	if disabled {
		action = "connector.disable"
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: action,
		Resource: "connector", ResourceID: id,
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	response.OK(c, SetConnectorEnabledResponse{Ok: true})
}

// SyncConnectorNow enqueues a durable manual sync job.
func (h *Handler) SyncConnectorNow(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	queued, err := h.Service.EnqueueConnectorManualTrigger(ctx, false, []string{tenantID}, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, SyncConnectorNowResponse{Queued: queued})
}

// PreviewConnectorRekey reports what migrating this binding's document identity
// would retire and republish (doc/410 §4.3). It is a GET because it changes
// nothing: reading the numbers must be possible without approving them.
func (h *Handler) PreviewConnectorRekey(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	preview, err := h.Service.ConnectorRekeyPreviewFor(ctx, false, []string{tenantID}, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, preview)
}

// ConfirmConnectorRekey records the one approval that lets the next run move this
// binding's documents to their table-scoped keys (doc/410 §4.3). The body is
// mandatory and explicit: a confirmation that a client can omit is one a buggy
// client can send by accident, and this approval retires documents.
func (h *Handler) ConfirmConnectorRekey(c *gin.Context) {
	var req ConfirmConnectorRekeyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40060, "invalid connector rekey payload")
		return
	}
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	if !req.Confirm {
		response.Fail(c, 409, 40347, "the re-key must be confirmed explicitly")
		return
	}
	preview, err := h.Service.ConfirmConnectorRekey(ctx, false, []string{tenantID}, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, preview)
}

// SetConnectorSchedule changes the period or switches between manual/interval/
// daily without touching the source spec (doc/225 §7.2 PUT /schedule).
func (h *Handler) SetConnectorSchedule(c *gin.Context) {
	var req SetConnectorScheduleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40335, "invalid connector schedule payload")
		return
	}
	kind := strings.TrimSpace(req.Kind)
	value := req.Value
	if req.Schedule != nil {
		kind, value = normalizeConnectorScheduleInput(req.Schedule, value)
	}
	if req.Minutes > 0 {
		value = req.Minutes
	}
	if req.HHMM != "" {
		n, ok := parseHHMM(req.HHMM)
		if !ok {
			response.Fail(c, 400, 40335, "invalid connector schedule payload: hhmm must be HH:MM")
			return
		}
		value = n
	}
	tzOffset := 0
	if req.TZOffsetMin != nil {
		tzOffset = *req.TZOffsetMin
	} else if req.Schedule != nil {
		tzOffset = model.ConnectorDefaultTZOffsetMin
	}
	if req.Schedule != nil && kind == model.ConnectorScheduleDaily {
		value = connectorLocalMinuteToUTC(value, tzOffset)
	}
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	id := c.Param("id")
	current, gerr := h.Service.GetConnectorForScope(ctx, false, []string{tenantID}, id)
	if gerr != nil {
		response.Err(c, gerr)
		return
	}
	payload := map[string]any{
		"provider": current.Provider, "sensitive": current.Sensitive,
		"schedule": kind, "schedule_value": value, "schedule_tz_offset_min": tzOffset,
	}
	if h.approvalHoldForce(c, model.ApprovalObjectConnector, model.ApprovalActionUpdate, id, payload, current.Sensitive) {
		return
	}
	view, err := h.Service.SetConnectorSchedule(ctx, false, []string{tenantID}, id, kind, value, tzOffset)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: "connector.schedule",
		Resource: "connector", ResourceID: view.ID, DetailJSON: fmt.Sprintf(`{"kind":%q}`, kind),
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	response.OK(c, view)
}

// PreviewConnector dry-runs a connector and reports the diff (read-only). Without
// `full` it reads the first page; with it, every table to its end, which is the only
// way a deletion count can be an answer (doc/411 T10).
func (h *Handler) PreviewConnector(c *gin.Context) {
	var req PreviewConnectorRequest
	_ = c.ShouldBindJSON(&req)
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "connector")
	if !ok {
		return
	}
	preview, err := h.Service.PreviewConnector(ctx, scope.ScopeAll(), scope.AllowedTenantIDs, c.Param("id"), req.Limit, req.Full)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, preview)
}

// SampleConnector reads the first few entries of a connector's source and
// returns their content, so the operator can see what it holds before trusting a
// run (read-only).
func (h *Handler) SampleConnector(c *gin.Context) {
	var req ConnectorSampleRequest
	_ = c.ShouldBindJSON(&req)
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "connector")
	if !ok {
		return
	}
	sample, err := h.Service.SampleConnector(ctx, scope.ScopeAll(), scope.AllowedTenantIDs, c.Param("id"), req.Limit)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, sample)
}

func (h *Handler) ListConnectorRuns(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "connector")
	if !ok {
		return
	}
	if !h.requireSensitiveGovernanceRead(c, scope) {
		return
	}
	page, pageSize := pageAndSize(c)
	var tenantIDs []string
	if !scope.ScopeAll() {
		tenantIDs = scope.AllowedTenantIDs
	}
	list, total, err := h.Service.ListConnectorRuns(c.Request.Context(), scope.ScopeAll(), tenantIDs, c.Param("id"), page, pageSize)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, list, total, page, pageSize)
}

// GetConnectorRun returns one run row (doc/225 §7.2 run detail).
func (h *Handler) GetConnectorRun(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "connector"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "connector")
	if !ok {
		return
	}
	if !h.requireSensitiveGovernanceRead(c, scope) {
		return
	}
	run, err := h.Service.GetConnectorRun(c.Request.Context(), scope.ScopeAll(), scope.AllowedTenantIDs, c.Param("id"), c.Param("runID"))
	if err != nil {
		response.Err(c, err)
		return
	}
	// DetailJSON stays internal on the model (it is not selected into list
	// responses); the run-detail endpoint exposes a parsed view so operators can
	// see per-object skip reasons without leaking raw storage columns.
	detail := map[string]any{}
	if strings.TrimSpace(run.DetailJSON) != "" {
		_ = json.Unmarshal([]byte(run.DetailJSON), &detail)
	}
	response.OK(c, struct {
		*model.ConnectorRun
		Detail map[string]any `json:"detail"`
	}{ConnectorRun: run, Detail: detail})
}

// jsonMarshalMap marshals a map until nil/empty-tolerant semantics.
func jsonMarshalMap(m map[string]any) ([]byte, error) {
	if m == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(m)
}
