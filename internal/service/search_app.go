package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// SearchAppDatasetOption is a picker row for the Search App binding wizard
// (doc/252 §向导数据面). linked rows come from rgx_dataset_link (X 层别名引用),
// engine rows are raw RAGFlow datasets that are not linked yet. Both are valid
// inputs to CreateSearchApp/UpdateSearchApp `dataset_ids` (link id, link name,
// or raw engine id all resolve).
//
// The picker keeps raw engine ids out of the UI: the frontend binds by
// link_id (or name) and only falls back to a raw engine id when Source==engine.
type SearchAppDatasetOption struct {
	LinkID           string `json:"link_id,omitempty"`
	Name             string `json:"name"`
	RAGFlowDatasetID string `json:"ragflow_dataset_id"`
	DocumentCount    int64  `json:"document_count"`
	Sensitivity      string `json:"sensitivity,omitempty"`
	Source           string `json:"source"` // linked | engine
}

// SearchAppDatasetOptions returns the datasets that can be bound to a Search
// App for the current governance scope: rgx_dataset_link rows first, raw
// engine datasets as fallback options. Linked rows carry a stable X 层 alias
// (link_id/name) so the wizard can avoid hands-on engine ids.
func (s *Service) SearchAppDatasetOptions(ctx context.Context, scope TenantScope, actorIDs ...string) ([]SearchAppDatasetOption, error) {
	needsFilter, err := s.scopeRequiresActorFilter(ctx, scope)
	if err != nil {
		return nil, err
	}
	actorID := knowledgeOpsActorID(actorIDs)
	datasetFilter := repository.DatasetFilter{}
	if needsFilter {
		if actorID == "" {
			// Fail closed: an active DataScope tenant cannot silently widen an
			// actor-less picker to every tenant link.
			datasetFilter.RestrictDatasetIDs = true
		} else {
			datasetFilter, err = s.restrictDatasetScopeFilterForActor(ctx, scope, actorID, datasetFilter)
			if err != nil {
				return nil, err
			}
		}
	}
	links, err := s.Store.ListDatasetLinksForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), datasetFilter)
	if err != nil {
		return nil, err
	}
	opts := make([]SearchAppDatasetOption, 0, len(links))
	seen := map[string]bool{}
	for _, l := range links {
		if l.RAGFlowDatasetID == "" {
			continue
		}
		seen[l.RAGFlowDatasetID] = true
		opts = append(opts, SearchAppDatasetOption{
			LinkID: l.ID, Name: l.Name, RAGFlowDatasetID: l.RAGFlowDatasetID,
			DocumentCount: l.DocumentCount, Sensitivity: l.Sensitivity, Source: "linked",
		})
	}
	// Raw engine datasets complete the picker ONLY for libraries no tenant has
	// linked yet; they stay bindable but are clearly tagged. Under a single
	// shared engine account the ownership of a still-unlinked orphan library
	// cannot be decided engine-side, so it is surfaced as an explicit engine
	// fallback choice. Once per-tenant engine credentials exist, this boundary
	// moves to the credential itself (doc/252 §隔离).
	if s.RAGFlow.Name() == "http" && !needsFilter {
		engineDatasets, err := s.RAGFlow.ListDatasets(ctx)
		if err != nil {
			return nil, httperr.New(502, 50248, "列出租户数据集选项失败")
		}
		engineIDs := make([]string, 0, len(engineDatasets))
		engineSeen := map[string]bool{}
		for _, d := range engineDatasets {
			if d.ID == "" || seen[d.ID] || engineSeen[d.ID] {
				continue
			}
			engineSeen[d.ID] = true
			engineIDs = append(engineIDs, d.ID)
		}
		claimedIDs, claimErr := s.Store.ListClaimedRAGFlowDatasetIDs(ctx, engineIDs, "")
		if claimErr != nil {
			return nil, claimErr
		}
		claimed := make(map[string]bool, len(claimedIDs))
		for _, datasetID := range claimedIDs {
			claimed[datasetID] = true
		}
		emitted := map[string]bool{}
		for _, d := range engineDatasets {
			if d.ID == "" || seen[d.ID] || claimed[d.ID] || emitted[d.ID] {
				continue
			}
			emitted[d.ID] = true
			opts = append(opts, SearchAppDatasetOption{
				Name: d.Name, RAGFlowDatasetID: d.ID, DocumentCount: d.DocumentCount, Source: "engine",
			})
		}
	}
	sort.SliceStable(opts, func(i, j int) bool {
		if opts[i].Name != opts[j].Name {
			return opts[i].Name < opts[j].Name
		}
		return opts[i].Source < opts[j].Source
	})
	return opts, nil
}

// ListSearchApps returns the tenant's Search Apps (or all tenants for scopeAll).
func (s *Service) ListSearchApps(ctx context.Context, tenantID string, scopeAll bool, filter repository.SearchAppFilter, page, pageSize int) ([]model.SearchAppShadow, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	return s.Store.ListSearchAppShadows(ctx, tenantID, scopeAll, filter, page, pageSize)
}

// ListSearchAppsForScope is the Resolver-backed governance read path.
func (s *Service) ListSearchAppsForScope(ctx context.Context, scope TenantScope, filter repository.SearchAppFilter, page, pageSize int, actorIDs ...string) ([]model.SearchAppShadow, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	filter, _, err := s.restrictSearchAppScopeFilterForActor(ctx, scope, knowledgeOpsActorID(actorIDs), filter)
	if err != nil {
		return nil, 0, err
	}
	return s.Store.ListSearchAppShadowsForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), filter, page, pageSize)
}

// GetSearchApp returns a Search App the caller may access.
func (s *Service) GetSearchApp(ctx context.Context, tenantID, searchAppID string, scopeAll bool) (*model.SearchAppShadow, error) {
	sa, err := s.Store.GetSearchAppShadow(ctx, tenantID, searchAppID, scopeAll)
	if err != nil {
		return nil, err
	}
	if sa == nil {
		return nil, httperr.NotFound("search app not found")
	}
	return sa, nil
}

// GetSearchAppForScope reads a Search App only within the resolved scope.
func (s *Service) GetSearchAppForScope(ctx context.Context, scope TenantScope, searchAppID string, actorIDs ...string) (*model.SearchAppShadow, error) {
	sa, err := s.Store.GetSearchAppShadowForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), searchAppID)
	if err != nil {
		return nil, err
	}
	if sa == nil {
		return nil, httperr.NotFound("search app not found")
	}
	if err := s.enforceCurrentScopeTargetDataScope(ctx, scope, knowledgeOpsActorID(actorIDs), "search", sa.ID); err != nil {
		return nil, err
	}
	return sa, nil
}

// GetSearchAppConfig returns the live RAGFlow-side search_config so the
// config editor can prefill current retrieval/model settings.
func (s *Service) GetSearchAppConfig(ctx context.Context, tenantID, searchAppID string, scopeAll bool) (*ragflow.SearchApp, error) {
	sa, err := s.Store.GetSearchAppShadow(ctx, tenantID, searchAppID, scopeAll)
	if err != nil {
		return nil, err
	}
	if sa == nil {
		return nil, httperr.NotFound("search app not found")
	}
	live, err := s.RAGFlow.GetSearchApp(ctx, searchAppID)
	if err != nil {
		return nil, httperr.New(502, 50264, "ragflow get search app config failed")
	}
	if live == nil {
		return nil, httperr.NotFound("search app not found")
	}
	return live, nil
}

// GetSearchAppConfigForScope returns live configuration for governance reads.
func (s *Service) GetSearchAppConfigForScope(ctx context.Context, scope TenantScope, searchAppID string, actorIDs ...string) (*ragflow.SearchApp, error) {
	if _, err := s.GetSearchAppForScope(ctx, scope, searchAppID, actorIDs...); err != nil {
		return nil, err
	}
	live, err := s.RAGFlow.GetSearchApp(ctx, searchAppID)
	if err != nil {
		return nil, httperr.New(502, 50262, "ragflow get search app config failed")
	}
	if live == nil {
		return nil, httperr.NotFound("search app not found")
	}
	return live, nil
}

// ragflowErrorMessage returns the engine's own sentence for a provider error so
// an operator reads the cause instead of only our code number.
func ragflowErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	var ragErr *ragflow.Error
	if errors.As(err, &ragErr) && strings.TrimSpace(ragErr.Message) != "" {
		return truncateRunes(strings.TrimSpace(ragErr.Message), 200)
	}
	return truncateRunes(strings.TrimSpace(err.Error()), 200)
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// isSearchAppNameRejection reports RAGFlow's duplicate-name rejection, which
// arrives as **HTTP 200 + {"code":102,"message":"Duplicated search name."}**.
//
// The asymmetry is the trap: `POST /searches` accepts two apps with one name,
// `PUT /searches/<id>` refuses the second one. A wizard that prefills the
// template's name therefore succeeds once and fails for every later
// instantiation of the same template — with a generic 502 unless this shape is
// recognised (doc/304 §4 E169).
func isSearchAppNameRejection(err error) bool {
	var ragErr *ragflow.Error
	if !errors.As(err, &ragErr) {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(ragErr.Message))
	return strings.Contains(msg, "duplicated search name") ||
		strings.Contains(msg, "duplicate search name")
}

// searchAppWriteError converts an upstream write failure into an answer the
// operator can act on. Every branch keeps the engine's sentence: a code number
// alone told the 2026-11-26 drill "configure search app failed" while the
// engine had said exactly what was wrong (doc/304 §4 E169).
func searchAppWriteError(err error, code int, action, name string) error {
	if isSearchAppNameRejection(err) {
		msg := "已存在同名搜索应用，无法再次使用这个名字：RAGFlow 不允许两个搜索应用重名。请换一个名称后重试"
		if strings.TrimSpace(name) != "" {
			msg += "（已存在的是「" + strings.TrimSpace(name) + "」，可先在搜索应用列表里改名或删除）"
		}
		return httperr.New(http.StatusConflict, httperr.CodeSearchAppNameTaken, msg)
	}
	if upstream := ragflowErrorMessage(err); upstream != "" {
		return httperr.New(502, code, "ragflow "+action+" failed: "+upstream)
	}
	return httperr.New(502, code, "ragflow "+action+" failed")
}

// CreateSearchApp creates a Search App in RAGFlow with the given config and
// records its ownership in the shadow table.
func (s *Service) CreateSearchApp(ctx context.Context, tenantID, name string, cfg *ragflow.SearchConfig) (*model.SearchAppShadow, error) {
	if strings.TrimSpace(name) == "" {
		return nil, httperr.BadRequest(40093, "search app name is required")
	}
	if err := validateSearchConfigSelfConsistency(cfg); err != nil {
		return nil, err
	}
	kbIDs, resolveErr := s.resolveSearchKBs(ctx, tenantID, cfg)
	if resolveErr != nil {
		return nil, resolveErr
	}
	if err := s.validateOwnedDatasets(ctx, tenantID, kbIDs); err != nil {
		return nil, err
	}
	if cfg != nil {
		cfg.KbIDs = kbIDs
	}
	id, err := s.RAGFlow.CreateSearchApp(ctx, ragflow.CreateSearchAppRequest{Name: name})
	if err != nil {
		return nil, searchAppWriteError(err, 50260, "create search app", name)
	}
	// The engine makes the name unique itself: `POST /searches` accepts a name
	// another app already carries and stores it suffixed ("客服 FAQ(1)"). `PUT
	// /searches/<id>` is the asymmetric half — it compares the name it is handed
	// against every *other* app, so re-sending the name we asked for is a
	// guaranteed `code 102` for a suffixed app. Read back what the engine
	// actually called it and configure under that name (doc/304 §4 E169: this is
	// why instantiating the same template twice failed the second time).
	actualName := name
	if created, err := s.RAGFlow.GetSearchApp(ctx, id); err == nil && created != nil && strings.TrimSpace(created.Name) != "" {
		actualName = created.Name
	}
	if cfg != nil && !searchConfigEmpty(cfg) {
		if _, err := s.RAGFlow.UpdateSearchApp(ctx, id, ragflow.UpdateSearchAppRequest{Name: actualName, SearchConfig: cfg}); err != nil {
			// Compensating delete: the POST above already created the app, and a
			// failed configure must not leave one behind — no shadow row and no
			// upstream_refs would point at it, so neither the UI nor the orphan
			// reconcile task could ever find it again (doc/304 §4 E169: two
			// drill attempts stranded apps in the engine).
			if delErr := s.RAGFlow.DeleteSearchApp(ctx, id); delErr != nil {
				logger.Warn("search app left upstream after failed configure",
					"search_app_id", id, "error", delErr)
			}
			return nil, searchAppWriteError(err, 50261, "configure search app", actualName)
		}
	}
	now := time.Now().UTC()
	sa := &model.SearchAppShadow{
		ID: id, TenantID: tenantID, Name: actualName, Status: "active",
		DatasetIDs: strings.Join(kbIDs, ","), CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.UpsertSearchAppShadow(ctx, sa); err != nil {
		return nil, err
	}
	if err := s.bindBusinessTargetRelation(ctx, tenantID, "", "search", sa.ID); err != nil {
		return nil, err
	}
	return sa, nil
}

// UpdateSearchApp updates a Search App's name and search_config.
func (s *Service) UpdateSearchApp(ctx context.Context, tenantID, searchAppID, name string, cfg *ragflow.SearchConfig, scopeAll bool) (*model.SearchAppShadow, error) {
	sa, err := s.Store.GetSearchAppShadow(ctx, tenantID, searchAppID, scopeAll)
	if err != nil {
		return nil, err
	}
	if sa == nil {
		return nil, httperr.NotFound("search app not found")
	}
	if err := validateSearchConfigSelfConsistency(cfg); err != nil {
		return nil, err
	}
	if cfg != nil {
		kbIDs, resolveErr := s.resolveSearchKBs(ctx, tenantID, cfg)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if err := s.validateOwnedDatasets(ctx, tenantID, kbIDs); err != nil {
			return nil, err
		}
		cfg.KbIDs = kbIDs
	}
	req := ragflow.UpdateSearchAppRequest{Name: name}
	if cfg != nil {
		req.SearchConfig = cfg
	}
	if _, err := s.RAGFlow.UpdateSearchApp(ctx, searchAppID, req); err != nil {
		return nil, searchAppWriteError(err, 50262, "update search app", name)
	}
	if name != "" {
		sa.Name = name
	}
	if cfg != nil {
		sa.DatasetIDs = strings.Join(cfg.KbIDs, ",")
	}
	sa.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpsertSearchAppShadow(ctx, sa); err != nil {
		return nil, err
	}
	if err := s.bindBusinessTargetRelation(ctx, tenantID, "", "search", sa.ID); err != nil {
		return nil, err
	}
	return sa, nil
}

// DeleteSearchApp deletes a Search App the caller owns.
func (s *Service) DeleteSearchApp(ctx context.Context, tenantID, searchAppID string, scopeAll bool, actorID ...string) error {
	sa, err := s.Store.GetSearchAppShadow(ctx, tenantID, searchAppID, scopeAll)
	if err != nil {
		return err
	}
	if sa == nil {
		return httperr.NotFound("search app not found")
	}
	if err := s.RAGFlow.DeleteSearchApp(ctx, searchAppID); err != nil {
		return httperr.New(502, 50263, "ragflow delete search app failed")
	}
	actor := dataScopeLifecycleActor(actorID)
	return s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if err := tx.DeleteSearchAppShadow(ctx, searchAppID); err != nil {
			return err
		}
		return s.invalidateAssistantLifecycleTx(ctx, tx, sa.TenantID, sa.ID, actor, "search", sa.Status, "deleted",
			"assistant search app deleted; relation and cached projections invalidated")
	})
}

// SearchAppCompletion runs a retrieval against an owned Search App and meters
// the real consumption.
func (s *Service) SearchAppCompletion(ctx context.Context, tenantID, actorID, searchAppID, question, requestID string, scopeAll bool) (*ragflow.SearchAppCompletionResult, error) {
	sa, err := s.Store.GetSearchAppShadow(ctx, tenantID, searchAppID, scopeAll)
	if err != nil {
		return nil, err
	}
	if sa == nil {
		return nil, httperr.NotFound("search app not found")
	}
	if strings.TrimSpace(question) == "" {
		return nil, httperr.BadRequest(40094, "question is required")
	}
	if requestID == "" {
		requestID = id.New()
	}
	// C-19: events, answer snapshots and metering belong to the caller, not to
	// the app owner; fall back only for an actor-less internal call, and mark
	// that fallback as legacy owner attribution instead of actor attribution
	// (DS-21).
	attributionID := strings.TrimSpace(actorID)
	attributionSource := model.AttributionSourceActor
	if attributionID == "" {
		attributionID = sa.OwnerID
		attributionSource = model.AttributionSourceOwnerLegacy
	}
	if _, err := s.AuthorizeConversationContext(ctx, tenantID, actorID, ConversationContextAuthorizationInput{
		ActorID: actorID, RequestID: requestID, RequestKind: model.ContextDecisionSearch, TargetKind: "search",
		AssistantID: searchAppID, Query: question,
	}); err != nil {
		return nil, err
	}
	startedAt := time.Now()
	kbIDs, err := s.searchAppKbIDs(ctx, sa)
	if err != nil {
		return nil, err
	}
	datasetIDs, err := s.enforceBusinessTargetByID(ctx, tenantID, actorID, "search", searchAppID)
	if err != nil {
		return nil, err
	}
	if err := s.EnforceRetrievalControls(ctx, tenantID, kbIDs); err != nil {
		return nil, err
	}
	if err := s.enforceSearchAppEgressGate(ctx, tenantID, actorID, searchAppID, requestID, kbIDs); err != nil {
		return nil, err
	}
	turnKey := "search:" + requestID
	if err := s.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "search", searchAppID, turnKey, datasetIDs); err != nil {
		return nil, err
	}
	if err := s.recordBusinessTurnEvidenceChain(ctx, tenantID, actorID, "search", searchAppID, turnKey, requestID, datasetIDs, TurnEvidenceExtras{
		Mode: TurnEvidenceModePassthrough,
	}); err != nil {
		return nil, err
	}
	searchReq := ragflow.SearchAppCompletionRequest{Question: question, KbIDs: kbIDs}
	pushdown := s.applySearchPushdown(ctx, tenantID, nil, &searchReq)
	resp, err := s.RAGFlow.SearchAppCompletion(ctx, searchAppID, searchReq)
	if err != nil {
		failEvent := withAttributionSource(knowledgeEvent(tenantID, attributionID, "search", searchAppID, "", requestID, question, "", 0, 0, 0, time.Since(startedAt).Milliseconds()), attributionSource)
		applyKnowledgeEventDatasetAttribution(failEvent, datasetIDs, nil, datasetIDs, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
		s.recordKnowledgeEvent(ctx, failEvent)
		s.recordFailedAnswerDelivery(ctx, tenantID, attributionID, "search", searchAppID, "", requestID, question, "", err.Error(), attributionSource)
		return nil, httperr.New(502, 50265, "ragflow search completion failed")
	}
	answer, citations := "", int64(0)
	if resp != nil {
		resp.Answer = visibleRAGFlowAnswer(resp.Answer)
		answer = resp.Answer
		citations = citationCountFromMaps(resp.Reference)
	}
	citedDatasetIDs, citedCompleteness := []string(nil), model.AttributionCompletenessComplete
	if resp != nil {
		citedDatasetIDs, citedCompleteness = s.citedDatasetAttribution(ctx, tenantID, datasetIDs, resp.Reference)
	}
	searchEvent := withAttributionSource(knowledgeEvent(tenantID, attributionID, "search", searchAppID, "", requestID, question, answer, citations, int64(len([]rune(question))), int64(len([]rune(answer))), time.Since(startedAt).Milliseconds()), attributionSource)
	applyKnowledgeEventDatasetAttribution(searchEvent, datasetIDs, nil, datasetIDs, citedDatasetIDs, model.AttributionCompletenessUnknown, citedCompleteness)
	if resp != nil {
		s.attachAnswerabilityClaim(searchEvent, answer, resp.Reference)
		applyReferenceMetrics(searchEvent, resp.Reference)
	}
	s.recordKnowledgeEvent(ctx, searchEvent)
	if resp != nil {
		s.recordAnswerDeliveryWithPushdown(ctx, tenantID, attributionID, "search", searchAppID, "", requestID, question, answer, citationsFromProviderReferences(resp.Reference), pushdown, nil, attributionSource)
	}
	s.MeterSearchCompletion(ctx, tenantID, attributionID, requestID, int64(len([]rune(question))), attributionSource)
	return resp, nil
}

// StreamSearchAppCompletion proxies the SSE completion to w after authorization.
func (s *Service) StreamSearchAppCompletion(ctx context.Context, tenantID, actorID, searchAppID, question, requestID string, scopeAll bool, w io.Writer) error {
	sa, err := s.Store.GetSearchAppShadow(ctx, tenantID, searchAppID, scopeAll)
	if err != nil {
		return err
	}
	if sa == nil {
		return httperr.NotFound("search app not found")
	}
	if strings.TrimSpace(question) == "" {
		return httperr.BadRequest(40094, "question is required")
	}
	startedAt := time.Now()
	if requestID == "" {
		requestID = id.New()
	}
	attributionID := strings.TrimSpace(actorID)
	attributionSource := model.AttributionSourceActor
	if attributionID == "" {
		attributionID = sa.OwnerID
		attributionSource = model.AttributionSourceOwnerLegacy
	}
	if _, err := s.AuthorizeConversationContext(ctx, tenantID, actorID, ConversationContextAuthorizationInput{
		ActorID: actorID, RequestID: requestID, RequestKind: model.ContextDecisionSearch, TargetKind: "search",
		AssistantID: searchAppID, Query: question,
	}); err != nil {
		return err
	}
	kbIDs, err := s.searchAppKbIDs(ctx, sa)
	if err != nil {
		return err
	}
	datasetIDs, err := s.enforceBusinessTargetByID(ctx, tenantID, actorID, "search", searchAppID)
	if err != nil {
		return err
	}
	if err := s.EnforceRetrievalControls(ctx, tenantID, kbIDs); err != nil {
		return err
	}
	if err := s.enforceSearchAppEgressGate(ctx, tenantID, actorID, searchAppID, requestID, kbIDs); err != nil {
		return err
	}
	turnKey := "search:" + requestID
	if err := s.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "search", searchAppID, turnKey, datasetIDs); err != nil {
		return err
	}
	if err := s.recordBusinessTurnEvidenceChain(ctx, tenantID, actorID, "search", searchAppID, turnKey, requestID, datasetIDs, TurnEvidenceExtras{
		Mode: TurnEvidenceModePassthrough,
	}); err != nil {
		return err
	}
	streamReq := ragflow.SearchAppCompletionRequest{Question: question, KbIDs: kbIDs}
	streamPushdown := s.applySearchPushdown(ctx, tenantID, nil, &streamReq)
	capture := &knowledgeOpsStreamCapture{w: w}
	err = s.RAGFlow.StreamSearchAppCompletion(ctx, searchAppID, streamReq, capture)
	if flushErr := capture.Flush(); flushErr != nil {
		err = flushErr
	}
	// The stream is over: from here the writes describe what happened. Detach
	// them from a connection that is likely already gone (doc/316 §十).
	bookCtx, bookCancel := StreamBookkeepingContext(ctx)
	defer bookCancel()
	ctx = bookCtx
	if err != nil {
		failEvent := withAttributionSource(knowledgeEvent(tenantID, attributionID, "search", searchAppID, "", requestID, question, "", 0, 0, 0, time.Since(startedAt).Milliseconds()), attributionSource)
		applyKnowledgeEventDatasetAttribution(failEvent, datasetIDs, nil, datasetIDs, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
		s.recordKnowledgeEvent(ctx, failEvent)
		s.recordFailedAnswerDelivery(ctx, tenantID, attributionID, "search", searchAppID, "", requestID, question, capture.answer.String(), err.Error(), attributionSource)
		return err
	}
	if capture.sawError {
		// The upstream reported the failure in-band on an already committed 200
		// stream: record the failed delivery, but let the handler skip a second
		// terminal frame (doc/227 C3.3).
		failEvent := withAttributionSource(knowledgeEvent(tenantID, attributionID, "search", searchAppID, "", requestID, question, "", 0, 0, 0, time.Since(startedAt).Milliseconds()), attributionSource)
		applyKnowledgeEventDatasetAttribution(failEvent, datasetIDs, nil, datasetIDs, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
		s.recordKnowledgeEvent(ctx, failEvent)
		reason := errUpstreamStreamError.Error()
		if capture.streamError != "" {
			reason = capture.streamError
		}
		s.recordFailedAnswerDelivery(ctx, tenantID, attributionID, "search", searchAppID, "", requestID, question, capture.answer.String(), reason, attributionSource)
		return reportedStreamFailure(httperr.New(502, 50265, "ragflow search app stream failed"))
	}
	citedDatasetIDs, citedCompleteness := s.citedDatasetAttribution(ctx, tenantID, datasetIDs, capture.reference)
	searchEvent := withAttributionSource(knowledgeEvent(tenantID, attributionID, "search", searchAppID, "", requestID, question, capture.answer.String(), int64(capture.citations), int64(len([]rune(question))), capture.tokensOut, time.Since(startedAt).Milliseconds()), attributionSource)
	applyKnowledgeEventDatasetAttribution(searchEvent, datasetIDs, nil, datasetIDs, citedDatasetIDs, model.AttributionCompletenessUnknown, citedCompleteness)
	s.attachAnswerabilityClaim(searchEvent, capture.answer.String(), capture.reference)
	applyReferenceMetrics(searchEvent, capture.reference)
	s.recordKnowledgeEvent(ctx, searchEvent)
	s.recordAnswerDeliveryWithPushdown(ctx, tenantID, attributionID, "search", searchAppID, "", requestID, question, capture.answer.String(), citationsFromProviderReferences(capture.reference), streamPushdown, nil, attributionSource)
	s.MeterSearchCompletion(ctx, tenantID, attributionID, requestID, int64(len([]rune(question))), attributionSource)
	return nil
}

func (s *Service) searchAppKbIDs(ctx context.Context, sa *model.SearchAppShadow) ([]string, error) {
	ids := make([]string, 0)
	if strings.TrimSpace(sa.DatasetIDs) != "" {
		for _, datasetID := range strings.Split(sa.DatasetIDs, ",") {
			if strings.TrimSpace(datasetID) != "" {
				ids = append(ids, strings.TrimSpace(datasetID))
			}
		}
	}
	resolved, err := s.resolveRAGFlowDatasetIDs(ctx, sa.TenantID, ids)
	if err != nil {
		return nil, err
	}
	if err := s.validateOwnedDatasets(ctx, sa.TenantID, resolved); err != nil {
		return nil, err
	}
	if len(resolved) == 0 {
		return nil, httperr.BadRequest(40094, "search app has no configured datasets")
	}
	return resolved, nil
}

func (s *Service) resolveSearchKBs(ctx context.Context, tenantID string, cfg *ragflow.SearchConfig) ([]string, error) {
	if cfg == nil || len(cfg.KbIDs) == 0 {
		return nil, nil
	}
	resolved, err := s.resolveRAGFlowDatasetIDs(ctx, tenantID, cfg.KbIDs)
	if err != nil {
		return nil, err
	}
	return resolved, nil
}

func searchConfigEmpty(cfg *ragflow.SearchConfig) bool {
	if cfg == nil {
		return true
	}
	return len(cfg.KbIDs) == 0 && len(cfg.DocIDs) == 0 && cfg.SimilarityThreshold == 0 &&
		cfg.VectorSimilarityWeight == 0 && !cfg.UseKG && cfg.RerankID == "" && cfg.TopK == 0 &&
		!cfg.Summary && cfg.ChatID == "" && len(cfg.LLMSetting) == 0
}

// validateSearchConfigSelfConsistency rejects search-config combinations that
// the engine would silently mis-handle, before they reach RAGFlow (doc/268 §3
// P2). Pure value-domain checks — no engine round-trip — so failure is
// deterministic and testable. Ranges mirror RAGFlow search-app semantics
// (top_k 1..2048, similarity [0,1], weight [0,1]; rerank enabled requires a
// concrete rerank_id).
func validateSearchConfigSelfConsistency(cfg *ragflow.SearchConfig) error {
	if cfg == nil {
		return nil
	}
	const maxTopK = 2048
	if cfg.TopK > maxTopK {
		return httperr.BadRequest(40099, fmt.Sprintf("top_k %d exceeds the %d cap", cfg.TopK, maxTopK))
	}
	if cfg.TopK < 0 {
		return httperr.BadRequest(40099, "top_k must not be negative")
	}
	if cfg.SimilarityThreshold < 0 || cfg.SimilarityThreshold > 1 {
		return httperr.BadRequest(40099, "similarity_threshold must be within [0,1]")
	}
	if cfg.VectorSimilarityWeight < 0 || cfg.VectorSimilarityWeight > 1 {
		return httperr.BadRequest(40099, "vector_similarity_weight must be within [0,1]")
	}
	if cfg.UseRerank != nil && *cfg.UseRerank && strings.TrimSpace(cfg.RerankID) == "" {
		return httperr.BadRequest(40099, "rerank requires a rerank_id")
	}
	return nil
}

// MeterSearchCompletion records a real Search App retrieval so the operator
// sees the consumption in the daily aggregate and per-request detail.
// attributionSource carries DS-21 provenance: actor for a caller-attributed
// turn, owner_legacy when the app owner was substituted for an actor-less call.
func (s *Service) MeterSearchCompletion(ctx context.Context, tenantID, userID, requestID string, tIn int64, attributionSource string) {
	if requestID == "" {
		requestID = id.New()
	}
	tOut := tIn / 2
	s.GatewayMetering(ctx, &model.MeteringIntent{
		TenantID: tenantID, UserID: userID, AttributionSource: model.NormalizeAttributionSource(attributionSource),
		RequestID: requestID,
		Date:      time.Now().UTC().Format("2006-01-02"), TokensIn: tIn, TokensOut: tOut, Requests: 1,
		Model: "search-app", Scenario: "search",
		EstimatedCost: (float64(tIn) + float64(tOut)) / 1000 * s.EstimatedCostPer1K,
		Estimated:     tIn+tOut == 0,
	})
}
