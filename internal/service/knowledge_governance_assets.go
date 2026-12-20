package service

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Frozen asset types accepted by the 360 read model (doc/develop/435 §3.7).
var governanceAssetTypes = map[string]bool{
	"dataset":              true,
	"logical_document":     true,
	"connector":            true,
	"knowledge_collection": true,
}

var governanceTodoTypes = map[string]bool{
	"owner_missing":               true,
	"owner_reassignment":          true,
	"owner_unconfirmed":           true,
	"sensitivity_unclassified":    true,
	"sensitivity_unconfirmed":     true,
	"sensitivity_invalid":         true,
	"business_domain_unconfirmed": true,
	"validity_unconfirmed":        true,
	"validity_invalid_config":     true,
	"validity_expired":            true,
	"review_unconfirmed":          true,
	"review_overdue":              true,
}

var governanceTodoPriorities = map[string]bool{"P0": true, "P1": true, "P2": true}

type GovernanceTodoFilter struct {
	Page      int
	PageSize  int
	AssetType string
	AssetID   string
	ProjectID string
	Field     string
	TodoType  string
	Priority  string
}

func asset360Section(status string, data any, note string) Asset360Section {
	if status == "not_implemented" || status == "not_verified" || status == "unavailable" {
		data = nil
	}
	return Asset360Section{Status: status, Data: data, Note: note}
}

func asset360ConstantSections(sections map[string]Asset360Section) {
	sections["relations"] = asset360Section("not_verified", nil, "依赖关系索引尚未建立，暂时无法确认完整关联范围")
	sections["lifecycle"] = asset360Section("not_implemented", nil, "E1 不交付退役执行；运行状态见治理区块")
}

func asset360AuditSection(ctx context.Context, s *Service, tenantID, resourceID string) Asset360Section {
	logs, total, err := s.Store.ListAuditLogsForResource(ctx, tenantID, "knowledge-lifecycle", resourceID, 20)
	if err != nil {
		return asset360Section("unavailable", nil, "审计记录暂时不可读")
	}
	items := make([]map[string]any, 0, len(logs))
	for _, l := range logs {
		items = append(items, map[string]any{
			"id":          l.ID,
			"at":          l.At.UTC().Format(time.RFC3339),
			"user_id":     l.UserID,
			"action":      l.Action,
			"resource_id": l.ResourceID,
		})
	}
	status := "empty"
	if len(items) > 0 {
		status = "available"
	}
	if total > int64(len(items)) {
		status = "truncated"
	}
	return asset360Section(status, map[string]any{"items": items, "total": total, "truncated": total > int64(len(items))}, "")
}

func logicalDocumentLegacyGovernance(ctx context.Context, s *Service, tenantID string, doc *model.LogicalDocument) (map[string]any, error) {
	// Document governance annotations are keyed by the engine document id. A
	// logical document maps to one through its immutable revisions; the first
	// matching annotation wins, and a missing one is a valid "no origin" state.
	var record *model.DocumentGovernance
	versions, _, err := s.Store.ListDocumentVersions(ctx, tenantID, doc.ID, 1, 100)
	if err != nil {
		return nil, err
	}
	for _, v := range versions {
		if v.RAGFlowDocumentID == "" {
			continue
		}
		g, err := s.Store.GetDocumentGovernance(ctx, tenantID, doc.DatasetID, v.RAGFlowDocumentID)
		if err != nil {
			return nil, err
		}
		if g != nil {
			record = g
			break
		}
	}
	if record == nil {
		g, err := s.Store.GetDocumentGovernance(ctx, tenantID, doc.DatasetID, doc.ID)
		if err != nil {
			return nil, err
		}
		record = g
	}
	var legacySource *string
	var legacyLevel *string
	effective := model.SensitivityConfidential
	reason := "unclassified_fallback"
	if record != nil {
		rawLevel := record.Level
		legacyLevel = &rawLevel
		var normalizedSource string
		switch record.Source {
		case "manual":
			normalizedSource = "manual"
		case "approval":
			normalizedSource = "approval"
		case "auto":
			normalizedSource = "system_sync"
		}
		if normalizedSource != "" {
			legacySource = &normalizedSource
		}
		if normalizedSource == "" {
			// Missing or unmappable source is treated as no origin under F2-08/F3.
			legacySource = nil
		}
		canon, _, ok := canonicalSensitivityValue(record.Level)
		if normalizedSource == "manual" || normalizedSource == "approval" {
			if !ok {
				effective = model.SensitivityTopSecret
				reason = "invalid_value_fallback"
			} else {
				effective = canon
				reason = "confirmed"
			}
		} else if strings.TrimSpace(record.Level) == "" {
			effective = model.SensitivityConfidential
			reason = "unclassified_fallback"
		} else if !ok {
			effective = model.SensitivityTopSecret
			reason = "invalid_value_fallback"
		} else {
			// Unconfirmed (system_sync / no origin) follows the F3-05 pending mapping.
			effective = pendingSensitivityEscalation(canon)
			reason = "unconfirmed_escalation"
		}
	}
	return map[string]any{
		"dataset_id":            doc.DatasetID,
		"document_id":           doc.ID,
		"legacy_source":         legacySource,
		"legacy_level":          legacyLevel,
		"effective_sensitivity": effective,
		"effective_reason":      reason,
	}, nil
}

// GetAsset360 renders the read-only six-section aggregate model for one asset.
func (s *Service) GetAsset360(ctx context.Context, tenantID, actorID, assetType, assetID string) (*Asset360View, error) {
	if !governanceAssetTypes[assetType] {
		return nil, governanceBadRequest("unsupported asset_type")
	}
	if strings.TrimSpace(assetID) == "" {
		return nil, governanceBadRequest("asset_id is required")
	}
	actor, err := s.activeGovernanceActor(ctx, s.Store, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	roles, err := s.governanceRoles(ctx, s.Store, actor.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	sections := map[string]Asset360Section{
		"identity":   {},
		"governance": {},
		"relations":  {},
		"lifecycle":  {},
		"audit":      {},
		"quality":    {},
	}
	asset360ConstantSections(sections)

	switch assetType {
	case "dataset":
		link, err := s.Store.GetDatasetLink(ctx, tenantID, assetID)
		if err != nil {
			return nil, governanceInternal(err)
		}
		if link == nil {
			return nil, httperr.NotFound("asset not found")
		}
		visible, err := s.governanceDatasetVisible(ctx, s.Store, tenantID, actorID, roles, link)
		if err != nil {
			return nil, err
		}
		if !visible {
			return nil, httperr.NotFound("asset not found")
		}
		sections["identity"] = asset360Section("available", map[string]any{
			"asset_type": "dataset",
			"asset_id":   link.ID,
			"name":       link.Name,
			"tenant_id":  link.TenantID,
			"project_id": nullableStr(link.ProjectID),
		}, "")
		governanceSection := func() Asset360Section {
			view, err := s.loadDatasetGovernanceView(ctx, s.Store, tenantID, link, now)
			if err != nil {
				return asset360Section("unavailable", nil, "治理状态暂时不可读")
			}
			return asset360Section("available", view, "")
		}
		sections["governance"] = governanceSection()
		sections["audit"] = asset360AuditSection(ctx, s, tenantID, link.ID)
		sections["quality"] = asset360Section("not_implemented", nil, "E1 不再把 legacy quality_score 展示为质量指标；L1-L3 质量分层将在 E3 交付")
	case "logical_document":
		doc, err := s.Store.GetLogicalDocument(ctx, tenantID, assetID)
		if err != nil {
			return nil, governanceInternal(err)
		}
		if doc == nil {
			return nil, httperr.NotFound("asset not found")
		}
		link, err := s.Store.GetDatasetLink(ctx, tenantID, doc.DatasetID)
		if err != nil {
			return nil, governanceInternal(err)
		}
		if link == nil {
			return nil, httperr.NotFound("asset not found")
		}
		visible, err := s.governanceDatasetVisible(ctx, s.Store, tenantID, actorID, roles, link)
		if err != nil {
			return nil, err
		}
		if !visible {
			return nil, httperr.NotFound("asset not found")
		}
		sections["identity"] = asset360Section("available", map[string]any{
			"asset_type": "logical_document",
			"asset_id":   doc.ID,
			"name":       nullableStr(doc.Name),
			"tenant_id":  doc.TenantID,
			"project_id": nullableStr(link.ProjectID),
		}, "")
		gov, err := logicalDocumentLegacyGovernance(ctx, s, tenantID, doc)
		if err != nil {
			sections["governance"] = asset360Section("unavailable", nil, "治理状态暂时不可读")
		} else {
			sections["governance"] = asset360Section("available", gov, "")
		}
		sections["lifecycle"] = asset360Section("not_implemented", nil, "文档级生效/退役归 E2")
		sections["audit"] = asset360Section("not_implemented", nil, "E1 不记录文档级治理变更审计")
		sections["quality"] = asset360Section("not_implemented", nil, "文档级质量分层未交付")
	case "connector":
		conn, err := s.Store.GetConnectorForScope(ctx, false, []string{tenantID}, assetID)
		if err != nil {
			if errors.Is(err, errRecordMissing) {
				return nil, httperr.NotFound("asset not found")
			}
			var he *httperr.Error
			if errors.As(err, &he) {
				return nil, err
			}
			return nil, governanceInternal(err)
		}
		if conn == nil || conn.TenantID != tenantID {
			return nil, httperr.NotFound("asset not found")
		}
		link, err := s.Store.GetDatasetLink(ctx, tenantID, conn.TargetDatasetID)
		if err != nil {
			return nil, governanceInternal(err)
		}
		if link == nil {
			return nil, httperr.NotFound("asset not found")
		}
		visible, err := s.governanceDatasetVisible(ctx, s.Store, tenantID, actorID, roles, link)
		if err != nil {
			return nil, err
		}
		if !visible {
			return nil, httperr.NotFound("asset not found")
		}
		sections["identity"] = asset360Section("available", map[string]any{
			"asset_type": "connector",
			"asset_id":   conn.ID,
			"name":       conn.Name,
			"tenant_id":  conn.TenantID,
			"project_id": nil,
			"subtype":    conn.Provider,
		}, "")
		sections["governance"] = asset360Section("not_implemented", nil, "E1 不写连接器治理字段")
		sections["lifecycle"] = asset360Section("available", map[string]any{
			"enabled":         conn.Enabled,
			"status":          conn.Status,
			"last_run_at":     utcTimePtr(conn.LastRunAt),
			"last_run_status": conn.LastRunStatus,
		}, "")
		sections["audit"] = asset360Section("not_implemented", nil, "E1 不记录连接器治理变更审计")
		sections["quality"] = asset360Section("not_implemented", nil, "连接器质量分层未交付")
	case "knowledge_collection":
		profile, err := s.Store.GetKnowledgeProfile(ctx, tenantID, assetID)
		if err != nil {
			return nil, governanceInternal(err)
		}
		if profile == nil {
			return nil, httperr.NotFound("asset not found")
		}
		link, err := s.Store.GetDatasetLink(ctx, tenantID, profile.DatasetID)
		if err != nil {
			return nil, governanceInternal(err)
		}
		if link == nil {
			return nil, httperr.NotFound("asset not found")
		}
		visible, err := s.governanceDatasetVisible(ctx, s.Store, tenantID, actorID, roles, link)
		if err != nil {
			return nil, err
		}
		if !visible {
			return nil, httperr.NotFound("asset not found")
		}
		sections["identity"] = asset360Section("available", map[string]any{
			"asset_type": "knowledge_collection",
			"asset_id":   profile.ID,
			"name":       profile.Name,
			"tenant_id":  profile.TenantID,
			"project_id": nullableStr(profile.ProjectID),
			"subtype":    profile.ProfileType,
		}, "")
		sections["governance"] = asset360Section("not_implemented", nil, "集合治理继承所属数据集，E1 不单独写 origin")
		state, err := s.Store.LatestCompilationRunState(ctx, tenantID, profile.DatasetID)
		if err != nil {
			sections["lifecycle"] = asset360Section("unavailable", nil, "运行状态暂时不可读")
		} else {
			sections["lifecycle"] = asset360Section("available", map[string]any{
				"profile_status":           profile.Status,
				"latest_compilation_state": nullableStr(state),
			}, "")
		}
		sections["audit"] = asset360Section("not_implemented", nil, "E1 不记录知识集合治理变更审计")
		sections["quality"] = asset360Section("not_implemented", nil, "知识集合质量分层未交付")
	}
	sections["relations"] = s.asset360RelationsSection(ctx, tenantID, assetType, assetID)
	return &Asset360View{AssetType: assetType, AssetID: assetID, AsOf: now, Sections: sections}, nil
}

// asset360RelationsSection projects the E2 dependency index onto one asset.
// An empty tenant index is not_verified (never an empty "no relations" claim).
func (s *Service) asset360RelationsSection(ctx context.Context, tenantID, assetType, assetID string) Asset360Section {
	total, err := s.Store.CountAssetDependencies(ctx, tenantID)
	if err != nil {
		return asset360Section("unavailable", nil, "依赖关系暂时不可读")
	}
	if total == 0 {
		return asset360Section("not_verified", nil, "依赖关系索引尚未建立，暂时无法确认完整关联范围")
	}
	deps, err := s.Store.ListAllAssetDependencies(ctx, tenantID)
	if err != nil {
		return asset360Section("unavailable", nil, "依赖关系暂时不可读")
	}
	inbound := make([]repository.KnowledgeAssetRelation, 0)
	outbound := make([]repository.KnowledgeAssetRelation, 0)
	for _, dep := range deps {
		if !dep.Active {
			continue
		}
		item := repository.KnowledgeAssetRelation{
			DependencyType: dep.DependencyType,
			SourceType:     dep.SourceType, SourceID: dep.SourceID, SourceVersion: dep.SourceVersion,
			TargetType: dep.TargetType, TargetID: dep.TargetID, TargetVersion: dep.TargetVersion,
			Pinned: dep.Pinned,
		}
		if dep.TargetType == assetType && dep.TargetID == assetID {
			inbound = append(inbound, item)
		}
		if dep.SourceType == assetType && dep.SourceID == assetID {
			outbound = append(outbound, item)
		}
	}
	data := map[string]any{
		"index_status": "complete",
		"inbound":      inbound,
		"outbound":     outbound,
	}
	if len(inbound) == 0 && len(outbound) == 0 {
		return asset360Section("empty", data, "依赖索引已建立，未记录直接关联")
	}
	return asset360Section("available", data, "")
}

// errRecordMissing is an internal sentinel; repository scope readers return
// nil when absent, so it only matters if a store chooses to wrap a missing row.
var errRecordMissing = httperr.NotFound("asset not found")

// ListGovernanceTodos derives open governance todos live from the visible
// datasets, filters them, and paginates the global priority ordering.
func (s *Service) ListGovernanceTodos(ctx context.Context, tenantID, actorID string, filter GovernanceTodoFilter) (*GovernanceTodoPage, error) {
	if _, err := s.activeGovernanceActor(ctx, s.Store, tenantID, actorID); err != nil {
		return nil, err
	}
	roles, err := s.governanceRoles(ctx, s.Store, actorID)
	if err != nil {
		return nil, err
	}
	if filter.AssetType != "" && filter.AssetType != "dataset" {
		return nil, governanceBadRequest("asset_type must be dataset")
	}
	if filter.Field != "" {
		ok := false
		for _, f := range governanceAllFields {
			if f == filter.Field {
				ok = true
				break
			}
		}
		if !ok {
			return nil, governanceBadRequest("unsupported field")
		}
	}
	if filter.TodoType != "" && !governanceTodoTypes[filter.TodoType] {
		return nil, governanceBadRequest("unsupported todo_type")
	}
	if filter.Priority != "" && !governanceTodoPriorities[filter.Priority] {
		return nil, governanceBadRequest("priority must be P0, P1 or P2")
	}
	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		return nil, governanceBadRequest("page_size must be at most 100")
	}
	now := time.Now().UTC()
	links, err := s.Store.ListByTenant(ctx, tenantID, repository.DatasetFilter{})
	if err != nil {
		return nil, governanceInternal(err)
	}
	origins, err := s.Store.ListAllAssetGovernanceOrigins(ctx, tenantID)
	if err != nil {
		return nil, governanceInternal(err)
	}
	defaults, err := s.Store.GetTenantGovernanceDefault(ctx, tenantID)
	if err != nil {
		return nil, governanceInternal(err)
	}
	byAsset := map[string]map[string]*model.AssetGovernanceOrigin{}
	for i := range origins {
		o := &origins[i]
		if o.AssetType != model.GovernanceAssetTypeDataset {
			continue
		}
		m := byAsset[o.AssetID]
		if m == nil {
			m = map[string]*model.AssetGovernanceOrigin{}
			byAsset[o.AssetID] = m
		}
		cp := *o
		m[o.Field] = &cp
	}
	all := []GovernanceTodoView{}
	for i := range links {
		link := links[i]
		visible, err := s.governanceDatasetVisible(ctx, s.Store, tenantID, actorID, roles, &link)
		if err != nil {
			return nil, err
		}
		if !visible {
			continue
		}
		if filter.AssetID != "" && link.ID != filter.AssetID {
			continue
		}
		if filter.ProjectID != "" && link.ProjectID != filter.ProjectID {
			continue
		}
		om := byAsset[link.ID]
		view, err := buildDatasetGovernanceView(ctx, s.Store, tenantID, &link, om, defaults, now)
		if err != nil {
			return nil, governanceInternal(err)
		}
		for _, t := range deriveGovernanceTodos(&link, view.Fields, om, now) {
			if filter.Field != "" && t.Field != filter.Field {
				continue
			}
			if filter.TodoType != "" && t.TodoType != filter.TodoType {
				continue
			}
			if filter.Priority != "" && t.Priority != filter.Priority {
				continue
			}
			all = append(all, t)
		}
	}
	sortGovernanceTodos(all)
	total := len(all)
	start := total
	if page <= 1 || page-1 <= total/pageSize {
		start = (page - 1) * pageSize
		if start > total {
			start = total
		}
	}
	end := total
	if pageSize <= total-start {
		end = start + pageSize
	}
	items := make([]GovernanceTodoView, 0, end-start)
	items = append(items, all[start:end]...)
	return &GovernanceTodoPage{Items: items, Total: total, Page: page, PageSize: pageSize, AsOf: now}, nil
}

// keep sort imported for deterministic future extensions
var _ = sort.SliceStable
