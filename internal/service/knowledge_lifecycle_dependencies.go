package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// DependencyIndexSummary reports what the last rebuild discovered.
type DependencyIndexSummary struct {
	Total   int            `json:"total"`
	ByType  map[string]int `json:"by_type"`
	BuiltAt time.Time      `json:"built_at"`
}

// ReportCitationImpactEntry is one report revision that cited the target.
type ReportCitationImpactEntry struct {
	ReportID   string `json:"report_id"`
	RevisionID string `json:"revision_id"`
	Revision   int64  `json:"revision"`
	Citations  int64  `json:"citations"`
}

// ReportCitationImpactView answers "which saved reports cite this asset" without
// guessing: unresolved engine document ids are surfaced as partial coverage.
type ReportCitationImpactView struct {
	TargetType     string                      `json:"target_type"`
	TargetID       string                      `json:"target_id"`
	TargetVersion  string                      `json:"target_version"`
	Status         string                      `json:"status"`
	Reasons        []string                    `json:"reasons"`
	TotalCitations int64                       `json:"total_citations"`
	Reports        []ReportCitationImpactEntry `json:"reports"`
}

func splitIDList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err == nil {
			out := make([]string, 0, len(list))
			for _, item := range list {
				if item = strings.TrimSpace(item); item != "" {
					out = append(out, item)
				}
			}
			return out
		}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// IndexAssetDependencies rebuilds rgx_asset_dependency from the owning tables.
// It is a derived read model: every edge is replaceable and carries the
// evidence_ref of the row it came from.
func (s *Service) IndexAssetDependencies(ctx context.Context, tenantID string) (*DependencyIndexSummary, error) {
	now := time.Now().UTC()
	deps := make([]model.AssetDependency, 0)
	add := func(dep model.AssetDependency) {
		dep.TenantID = tenantID
		dep.Active = true
		dep.DiscoveredAt = now
		deps = append(deps, dep)
	}

	logicalDocs, err := s.Store.ListLogicalDocumentsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, doc := range logicalDocs {
		add(model.AssetDependency{
			ID: id.New(), DependencyType: model.AssetDependencyAssetRelation,
			SourceType: model.LifecycleAssetTypeLogicalDocument, SourceID: doc.ID,
			TargetType: model.LifecycleAssetTypeDataset, TargetID: doc.DatasetID,
			EvidenceRef: "rgx_logical_document.dataset_id",
		})
	}
	versions, err := s.Store.ListDocumentVersionsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	versionByEngine := map[string][]model.DocumentVersion{}
	for _, version := range versions {
		add(model.AssetDependency{
			ID: id.New(), DependencyType: model.AssetDependencyAssetRelation,
			SourceType: model.LifecycleAssetTypeDocumentVersion, SourceID: version.ID,
			SourceVersion: strconv.FormatInt(version.Version, 10),
			TargetType:    model.LifecycleAssetTypeLogicalDocument, TargetID: version.LogicalDocumentID,
			EvidenceRef: "rgx_document_version.logical_document_id",
		})
		if version.RAGFlowDocumentID != "" {
			versionByEngine[version.RAGFlowDocumentID] = append(versionByEngine[version.RAGFlowDocumentID], version)
		}
	}
	connectors, err := s.Store.ListConnectorsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, connector := range connectors {
		add(model.AssetDependency{
			ID: id.New(), DependencyType: model.AssetDependencyAssetRelation,
			SourceType: "connector", SourceID: connector.ID,
			TargetType: model.LifecycleAssetTypeDataset, TargetID: connector.TargetDatasetID,
			EvidenceRef: "rgx_connector.target_dataset_id",
		})
	}
	chats, err := s.Store.ListChatShadowsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, chat := range chats {
		for _, datasetID := range splitIDList(chat.DatasetIDs) {
			add(model.AssetDependency{
				ID: id.New(), DependencyType: model.AssetDependencyApplicationReference,
				SourceType: "chat_app", SourceID: chat.ID,
				TargetType: model.LifecycleAssetTypeDataset, TargetID: datasetID,
				EvidenceRef: "rgx_chat.dataset_ids",
			})
		}
	}
	searchApps, err := s.Store.ListSearchAppShadowsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, app := range searchApps {
		for _, datasetID := range splitIDList(app.DatasetIDs) {
			add(model.AssetDependency{
				ID: id.New(), DependencyType: model.AssetDependencyApplicationReference,
				SourceType: "search_app", SourceID: app.ID,
				TargetType: model.LifecycleAssetTypeDataset, TargetID: datasetID,
				EvidenceRef: "rgx_search_app.dataset_ids",
			})
		}
	}
	releases, err := s.Store.ListAssistantReleasesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	releaseVersion := map[string]string{}
	for _, release := range releases {
		releaseVersion[release.ID] = strconv.FormatInt(release.ReleaseVersion, 10)
	}
	bindings, err := s.Store.ListDatasetBindingVersionsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, binding := range bindings {
		version := releaseVersion[binding.AssistantReleaseID]
		if version == "" {
			version = strconv.FormatInt(binding.Version, 10)
		}
		add(model.AssetDependency{
			ID: id.New(), DependencyType: model.AssetDependencyReleaseReference,
			SourceType: "assistant_release", SourceID: binding.AssistantReleaseID, SourceVersion: version,
			TargetType: model.LifecycleAssetTypeDataset, TargetID: binding.DatasetID,
			EvidenceRef: "rgx_dataset_binding_version.dataset_id", Pinned: true,
		})
	}
	evalSets, err := s.Store.ListEvalSetsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, set := range evalSets {
		for _, datasetID := range splitIDList(set.DatasetIDs) {
			add(model.AssetDependency{
				ID: id.New(), DependencyType: model.AssetDependencyEvaluationReference,
				SourceType: "evaluation_set", SourceID: set.ID,
				SourceVersion: strconv.FormatInt(set.Version, 10),
				TargetType:    model.LifecycleAssetTypeDataset, TargetID: datasetID,
				EvidenceRef: "rgx_eval_set.dataset_ids", Pinned: true,
			})
		}
	}
	citations, err := s.Store.ListReportCitationsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, citation := range citations {
		sourceVersion := strconv.FormatInt(citation.Revision, 10)
		if citation.SourceDatasetID != "" {
			add(model.AssetDependency{
				ID: id.New(), DependencyType: model.AssetDependencyReportSnapshot,
				SourceType: "report", SourceID: citation.ReportID, SourceVersion: sourceVersion,
				TargetType: model.LifecycleAssetTypeDataset, TargetID: citation.SourceDatasetID,
				EvidenceRef: "rgx_report_citation.source_dataset_id(" + citation.RevisionID + ")", Pinned: true,
			})
		}
		if matches := versionByEngine[citation.SourceDocumentID]; len(matches) > 0 {
			for _, version := range matches {
				add(model.AssetDependency{
					ID: id.New(), DependencyType: model.AssetDependencyReportSnapshot,
					SourceType: "report", SourceID: citation.ReportID, SourceVersion: sourceVersion,
					TargetType: model.LifecycleAssetTypeLogicalDocument, TargetID: version.LogicalDocumentID,
					EvidenceRef: "rgx_report_citation.source_document_id(" + citation.RevisionID + ")", Pinned: true,
				})
				add(model.AssetDependency{
					ID: id.New(), DependencyType: model.AssetDependencyReportSnapshot,
					SourceType: "report", SourceID: citation.ReportID, SourceVersion: sourceVersion,
					TargetType: model.LifecycleAssetTypeDocumentVersion, TargetID: version.ID,
					TargetVersion: strconv.FormatInt(version.Version, 10),
					EvidenceRef:   "rgx_report_citation.source_document_id(" + citation.RevisionID + ")", Pinned: true,
				})
			}
		}
	}
	if err := s.Store.SyncAssetDependencies(ctx, tenantID, deps); err != nil {
		return nil, err
	}
	summary := &DependencyIndexSummary{Total: len(deps), ByType: map[string]int{}, BuiltAt: now}
	for _, dep := range deps {
		summary.ByType[dep.DependencyType]++
	}
	return summary, nil
}

// GetReportCitationImpact returns the saved reports citing one asset.
func (s *Service) GetReportCitationImpact(ctx context.Context, tenantID, targetType, targetID, targetVersion string) (*ReportCitationImpactView, error) {
	view := &ReportCitationImpactView{
		TargetType: targetType, TargetID: targetID, TargetVersion: targetVersion,
		Status: model.ImpactIndexComplete, Reasons: []string{}, Reports: []ReportCitationImpactEntry{},
	}
	citations, err := s.Store.ListReportCitationsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var versions []model.DocumentVersion
	if targetType != model.LifecycleAssetTypeDataset {
		versions, err = s.Store.ListDocumentVersionsByTenant(ctx, tenantID)
		if err != nil {
			return nil, err
		}
	}
	matchEngine := map[string]bool{}
	if targetType == model.LifecycleAssetTypeLogicalDocument {
		for _, version := range versions {
			if version.LogicalDocumentID == targetID && version.RAGFlowDocumentID != "" {
				matchEngine[version.RAGFlowDocumentID] = true
			}
		}
	}
	if targetType == model.LifecycleAssetTypeDocumentVersion {
		for _, version := range versions {
			if version.ID == targetID && version.RAGFlowDocumentID != "" {
				matchEngine[version.RAGFlowDocumentID] = true
			}
		}
	}
	type key struct{ reportID, revisionID string }
	groups := map[key]*ReportCitationImpactEntry{}
	unresolved := 0
	for _, citation := range citations {
		matched := false
		switch targetType {
		case model.LifecycleAssetTypeDataset:
			matched = citation.SourceDatasetID == targetID
		case model.LifecycleAssetTypeLogicalDocument, model.LifecycleAssetTypeDocumentVersion:
			if matchEngine[citation.SourceDocumentID] {
				matched = true
			} else if citation.SourceDocumentID == "" {
				unresolved++
			}
		default:
			return nil, fmt.Errorf("unsupported citation impact target_type %q", targetType)
		}
		if !matched {
			continue
		}
		if targetVersion != "" && citation.SourceDocumentRevision > 0 && strconv.FormatInt(citation.SourceDocumentRevision, 10) != targetVersion {
			continue
		}
		k := key{citation.ReportID, citation.RevisionID}
		entry := groups[k]
		if entry == nil {
			entry = &ReportCitationImpactEntry{ReportID: citation.ReportID, RevisionID: citation.RevisionID, Revision: citation.Revision}
			groups[k] = entry
		}
		entry.Citations++
		view.TotalCitations++
	}
	for _, entry := range groups {
		view.Reports = append(view.Reports, *entry)
	}
	sort.Slice(view.Reports, func(i, j int) bool {
		if view.Reports[i].ReportID != view.Reports[j].ReportID {
			return view.Reports[i].ReportID < view.Reports[j].ReportID
		}
		return view.Reports[i].Revision > view.Reports[j].Revision
	})
	if targetType != model.LifecycleAssetTypeDataset {
		if unresolved > 0 || (len(matchEngine) == 0 && targetType == model.LifecycleAssetTypeLogicalDocument) {
			view.Status = model.ImpactIndexPartial
			if unresolved > 0 {
				view.Reasons = append(view.Reasons, fmt.Sprintf("%d citations had no engine document id", unresolved))
			}
			if len(matchEngine) == 0 {
				view.Reasons = append(view.Reasons, "no engine document id is mapped for this asset")
			}
		}
	}
	return view, nil
}
