package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const (
	impactPrecheckMaxQueries        = 5
	impactPrecheckCitationLimit     = 20
	impactPrecheckErrorMaxRunes     = 500
	impactPrecheckStatusPassed      = "passed"
	impactPrecheckStatusFailed      = "failed"
	impactPrecheckStatusUnavailable = "unavailable"
	impactPrecheckStatusSkipped     = "skipped"
)

// KnowledgeImpactReportOptions carries optional operator overrides for the
// impact report's synchronous retrieval precheck. An empty value derives both
// queries and target documents from the affected lists.
type KnowledgeImpactReportOptions struct {
	Queries     []string `json:"queries"`
	DocumentIDs []string `json:"document_ids"`
}

type impactRetrievalPrecheck struct {
	Status  string                  `json:"status"`
	Queries []string                `json:"queries"`
	Targets []string                `json:"targets"`
	Hits    []string                `json:"hits"`
	Error   string                  `json:"error"`
	RanAt   time.Time               `json:"ran_at"`
	Details []impactRetrievalDetail `json:"details"`
}

type impactRetrievalDetail struct {
	Query             string   `json:"query"`
	TargetDocumentIDs []string `json:"target_document_ids"`
	HitDocumentIDs    []string `json:"hit_document_ids"`
	Passed            bool     `json:"passed"`
}

type impactQueryCandidate struct {
	Query             string
	TargetDocumentIDs []string
}

func newImpactRetrievalPrecheck(status string, ranAt time.Time) *impactRetrievalPrecheck {
	return &impactRetrievalPrecheck{
		Status:  status,
		Queries: []string{},
		Targets: []string{},
		Hits:    []string{},
		RanAt:   ranAt.UTC(),
		Details: []impactRetrievalDetail{},
	}
}

func (s *Service) runImpactRetrievalPrecheck(
	ctx context.Context,
	actorID, tenantID, datasetID, level string,
	affectedSets, affectedBadcases []string,
	options KnowledgeImpactReportOptions,
) *impactRetrievalPrecheck {
	now := time.Now().UTC()
	if !impactLevelRequiresPrecheck(level) {
		return newImpactRetrievalPrecheck(impactPrecheckStatusSkipped, now)
	}
	precheck := newImpactRetrievalPrecheck(impactPrecheckStatusUnavailable, now)
	fail := func(message string) *impactRetrievalPrecheck {
		precheck.Status = impactPrecheckStatusUnavailable
		precheck.Error = truncateKnowledgeText(message, impactPrecheckErrorMaxRunes)
		return precheck
	}

	candidates, truncated, err := s.impactPrecheckCandidates(ctx, tenantID, affectedSets, affectedBadcases, options.Queries)
	if err != nil {
		return fail(err.Error())
	}
	queries := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		queries = append(queries, candidate.Query)
	}
	precheck.Queries = queries
	if len(candidates) == 0 {
		return fail("no affected queries available")
	}

	overrideTargets := impactPrecheckNormalizeStrings(options.DocumentIDs)
	var citationTargets []string
	citationLoaded := false
	for i := range candidates {
		targets := candidates[i].TargetDocumentIDs
		if len(overrideTargets) > 0 {
			targets = overrideTargets
		}
		if len(targets) == 0 {
			if !citationLoaded {
				loaded, loadErr := s.Store.ListCitationReferenceDocumentIDs(ctx, tenantID, datasetID, impactPrecheckCitationLimit)
				if loadErr != nil {
					return fail(loadErr.Error())
				}
				citationTargets = impactPrecheckNormalizeStrings(loaded)
				citationLoaded = true
			}
			targets = citationTargets
		}
		candidates[i].TargetDocumentIDs = targets
	}
	targets := []string{}
	targetSeen := map[string]struct{}{}
	for _, candidate := range candidates {
		impactPrecheckMergeUnique(&targets, targetSeen, candidate.TargetDocumentIDs)
	}
	precheck.Targets = targets
	if len(targets) == 0 {
		return fail("no target documents available")
	}

	link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return fail(err.Error())
	}
	if link == nil || strings.TrimSpace(link.RAGFlowDatasetID) == "" {
		return fail("dataset is not mapped to a ragflow dataset")
	}
	engineDatasetID := strings.TrimSpace(link.RAGFlowDatasetID)
	if err := s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{link.ID}); err != nil {
		return fail(impactPrecheckRefusalError(err))
	}
	if err := s.EnforceRetrievalControls(ctx, tenantID, []string{link.ID, engineDatasetID}); err != nil {
		return fail(impactPrecheckRefusalError(err))
	}
	if s.RAGFlow == nil {
		return fail("ragflow provider is unavailable")
	}
	scope, err := s.loadKnowledgeActiveVersionScope(ctx, tenantID, link.ID, actorID)
	if err != nil {
		return fail(err.Error())
	}

	hits := []string{}
	hitSeen := map[string]struct{}{}
	details := make([]impactRetrievalDetail, 0, len(candidates))
	allPassed := true
	for _, candidate := range candidates {
		detail := impactRetrievalDetail{
			Query:             candidate.Query,
			TargetDocumentIDs: candidate.TargetDocumentIDs,
			HitDocumentIDs:    []string{},
			Passed:            false,
		}
		if len(candidate.TargetDocumentIDs) == 0 {
			details = append(details, detail)
			precheck.Details = details
			allPassed = false
			continue
		}
		threshold := 0.2
		weight := 0.3
		result, _, retrieveErr := s.retrieveTestingWithActiveVersions(ctx, scope, impactPrecheckMaxQueries, func(size int) ragflow.RetrievalTestingRequest {
			return ragflow.RetrievalTestingRequest{
				DatasetIDs:             []string{engineDatasetID},
				Question:               candidate.Query,
				Page:                   1,
				PageSize:               size,
				SimilarityThreshold:    &threshold,
				VectorSimilarityWeight: &weight,
				Keyword:                false,
			}
		})
		if retrieveErr != nil {
			details = append(details, detail)
			precheck.Details = details
			return fail(retrieveErr.Error())
		}
		detail.HitDocumentIDs = impactPrecheckHitDocumentIDs(result)
		detail.Passed = impactPrecheckIntersects(detail.HitDocumentIDs, candidate.TargetDocumentIDs)
		impactPrecheckMergeUnique(&hits, hitSeen, detail.HitDocumentIDs)
		details = append(details, detail)
		precheck.Details = details
		precheck.Hits = hits
		if !detail.Passed {
			allPassed = false
		}
	}
	precheck.Hits = hits
	precheck.Details = details
	if allPassed {
		precheck.Status = impactPrecheckStatusPassed
	} else {
		precheck.Status = impactPrecheckStatusFailed
	}
	if truncated {
		precheck.Error = "truncated to 5 queries"
	}
	return precheck
}

func (s *Service) impactPrecheckCandidates(
	ctx context.Context, tenantID string,
	affectedSets, affectedBadcases, overrideQueries []string,
) ([]impactQueryCandidate, bool, error) {
	normalizedOverrides := impactPrecheckNormalizeStrings(overrideQueries)
	if len(normalizedOverrides) > 0 {
		truncated := len(normalizedOverrides) > impactPrecheckMaxQueries
		if truncated {
			normalizedOverrides = normalizedOverrides[:impactPrecheckMaxQueries]
		}
		candidates := make([]impactQueryCandidate, 0, len(normalizedOverrides))
		for _, query := range normalizedOverrides {
			candidates = append(candidates, impactQueryCandidate{Query: query, TargetDocumentIDs: []string{}})
		}
		return candidates, truncated, nil
	}

	candidates := make([]impactQueryCandidate, 0, impactPrecheckMaxQueries)
	seen := map[string]struct{}{}
	appendCase := func(evalCase *model.EvalCase) bool {
		if evalCase == nil {
			return false
		}
		question := strings.TrimSpace(evalCase.Question)
		if question == "" {
			return false
		}
		if _, ok := seen[question]; ok {
			return false
		}
		if len(candidates) >= impactPrecheckMaxQueries {
			return true
		}
		seen[question] = struct{}{}
		candidates = append(candidates, impactQueryCandidate{
			Query:             question,
			TargetDocumentIDs: impactPrecheckExpectedDocumentIDs(evalCase.ExpectedCitationDocIDs),
		})
		return false
	}
	for _, setID := range affectedSets {
		cases, err := s.Store.ListEvalCases(ctx, tenantID, setID)
		if err != nil {
			return nil, false, err
		}
		for i := range cases {
			if appendCase(&cases[i]) {
				return candidates, true, nil
			}
		}
	}
	for _, caseID := range affectedBadcases {
		evalCase, err := s.Store.GetEvalCase(ctx, tenantID, caseID)
		if err != nil {
			return nil, false, err
		}
		if appendCase(evalCase) {
			return candidates, true, nil
		}
	}
	return candidates, false, nil
}

// enforceImpactRetrievalPrecheck is the 409/41181 gate consumed by the change
// validation and approval entry points. No latest report means skip for
// backward compatibility; an explicit risk acceptance always passes.
func (s *Service) enforceImpactRetrievalPrecheck(ctx context.Context, tenantID, actorID string, item *model.KnowledgeChangeCase) error {
	if item == nil {
		return nil
	}
	_ = actorID
	datasetID, err := s.resolveImpactPrecheckDatasetID(ctx, tenantID, item)
	if err != nil {
		return err
	}
	if datasetID == "" {
		return nil
	}
	reports, _, err := s.Store.ListImpactReports(ctx, tenantID, 1, 1, repository.KnowledgeImpactFilter{
		TargetType: "dataset",
		TargetID:   datasetID,
	})
	if err != nil {
		return err
	}
	if len(reports) == 0 {
		return nil
	}
	latest := reports[0]
	if !impactLevelRequiresPrecheck(latest.ImpactLevel) {
		return nil
	}
	if impactRetrievalPrecheckStatus(latest.ImpactDimensionsJSON) == impactPrecheckStatusPassed {
		return nil
	}
	if item.RiskAcceptedBy != nil {
		return nil
	}
	return httperr.New(409, httperr.CodeImpactRetrievalPrecheckBlocked, "latest impact report retrieval precheck is not passed; accept risk or rerun retrieval testing")
}

func (s *Service) resolveImpactPrecheckDatasetID(ctx context.Context, tenantID string, item *model.KnowledgeChangeCase) (string, error) {
	switch item.AssetType {
	case model.LifecycleAssetTypeDataset:
		return strings.TrimSpace(item.AssetID), nil
	case model.LifecycleAssetTypeLogicalDocument:
		logical, err := s.Store.GetLogicalDocument(ctx, tenantID, item.AssetID)
		if err != nil || logical == nil {
			return "", err
		}
		return strings.TrimSpace(logical.DatasetID), nil
	case model.LifecycleAssetTypeDocumentVersion:
		version, err := s.Store.GetDocumentVersion(ctx, tenantID, item.AssetID)
		if err != nil {
			return "", err
		}
		if version == nil {
			version, err = s.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, item.AssetID)
			if err != nil || version == nil {
				return "", err
			}
		}
		logicalID := strings.TrimSpace(version.LogicalDocumentID)
		if logicalID == "" {
			return "", nil
		}
		logical, err := s.Store.GetLogicalDocument(ctx, tenantID, logicalID)
		if err != nil || logical == nil {
			return "", err
		}
		return strings.TrimSpace(logical.DatasetID), nil
	default:
		return "", nil
	}
}

func impactLevelRequiresPrecheck(level string) bool {
	return strings.EqualFold(strings.TrimSpace(level), model.ImpactLevelHigh) ||
		strings.EqualFold(strings.TrimSpace(level), model.ImpactLevelCritical)
}

func impactRetrievalPrecheckStatus(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	var dimensions map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &dimensions); err != nil {
		return ""
	}
	precheck, ok := dimensions["retrieval_precheck"].(map[string]interface{})
	if !ok {
		return ""
	}
	status, _ := precheck["status"].(string)
	return strings.TrimSpace(status)
}

func impactPrecheckRefusalError(err error) string {
	var hErr *httperr.Error
	if errors.As(err, &hErr) {
		if hErr.Message != "" {
			return hErr.Message
		}
	}
	return err.Error()
}

func impactPrecheckHitDocumentIDs(result *ragflow.RetrievalTestingResult) []string {
	if result == nil {
		return []string{}
	}
	values := make([]string, 0, len(result.Hits))
	for _, hit := range result.Hits {
		values = append(values, hit.DocumentID)
	}
	if len(values) == 0 {
		for _, chunk := range result.Chunks {
			if docID, ok := chunk["document_id"].(string); ok {
				values = append(values, docID)
			}
		}
	}
	return impactPrecheckNormalizeStrings(values)
}

func impactPrecheckIntersects(left, right []string) bool {
	if len(left) == 0 || len(right) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(right))
	for _, value := range right {
		set[value] = struct{}{}
	}
	for _, value := range left {
		if _, ok := set[value]; ok {
			return true
		}
	}
	return false
}

func impactPrecheckNormalizeStrings(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func impactPrecheckExpectedDocumentIDs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
	return impactPrecheckNormalizeStrings(parts)
}

func impactPrecheckMergeUnique(into *[]string, seen map[string]struct{}, values []string) {
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		*into = append(*into, value)
	}
}
