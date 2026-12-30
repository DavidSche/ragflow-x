package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// dataScopeBusinessTarget is one business assistant (chat/search/agent) as the
// runtime sees it, together with the effective dataset binding that must pass
// the second authorization layer.
type dataScopeBusinessTarget struct {
	Kind             string
	ID               string
	DatasetRefs      []string
	UpstreamRevision string
}

// dataScopeBusinessActive reports whether the tenant has explicitly activated
// DataScope. A missing state row keeps the pre-activation compatibility mode;
// an old schema row is active and fails closed during evaluation.
func (s *Service) dataScopeBusinessActive(ctx context.Context, tenantID string) (*model.DataScopeState, error) {
	state, err := s.Store.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return nil, nil
	}
	return state, nil
}

// dataScopeSubjects expands the actor into the subject principals considered
// by an evaluation. Role inheritance is explicit: roles carry grants only when
// a grant was explicitly bound to that role; no implicit union is invented.
func (s *Service) dataScopeSubjects(ctx context.Context, tenantID, actorID string) ([]DataScopeSubjectRef, error) {
	subjects := []DataScopeSubjectRef{{Type: model.DataScopeSubjectTenant, ID: tenantID}}
	if actorID == "" {
		return subjects, nil
	}
	user, err := s.Store.GetUser(ctx, actorID)
	if err != nil {
		return nil, err
	}
	if user == nil || user.TenantID != tenantID {
		return subjects, nil
	}
	subjects = append(subjects, DataScopeSubjectRef{Type: model.DataScopeSubjectUser, ID: actorID})
	roles, err := s.Store.ListRolesByUser(ctx, actorID)
	if err != nil {
		return nil, err
	}
	for _, role := range roles {
		// A quarantined/disabled role is no longer an active DataScope subject:
		// its grants must stop applying to later business requests (DS-08). RBAC
		// resolution keeps its own documented quarantine boundary.
		if role.ID != "" && !roleDisabled(&role) {
			subjects = append(subjects, DataScopeSubjectRef{Type: model.DataScopeSubjectRole, ID: role.ID})
		}
	}
	teams, err := s.Store.ListUserTeams(ctx, actorID)
	if err != nil {
		return nil, err
	}
	for _, team := range teams {
		if team.ID != "" && team.TenantID == tenantID {
			subjects = append(subjects, DataScopeSubjectRef{Type: model.DataScopeSubjectTeam, ID: team.ID})
		}
	}
	return subjects, nil
}

func splitDataScopeRefs(raw string) []string {
	out := make([]string, 0)
	seen := map[string]bool{}
	for _, ref := range strings.Split(raw, ",") {
		ref = strings.TrimSpace(ref)
		if ref != "" && !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	sort.Strings(out)
	return out
}

// resolveDataScopeDatasetLink resolves a shadow token (link id, link name or
// raw engine id) to the tenant's authoritative rgx_dataset_link row.
func (s *Service) resolveDataScopeDatasetLink(ctx context.Context, tenantID, ref string) (*model.DatasetLink, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, nil
	}
	if link, err := s.Store.GetDatasetLink(ctx, tenantID, ref); err != nil || link != nil {
		return link, err
	}
	if link, err := s.Store.GetDatasetLinkByName(ctx, tenantID, ref, ""); err != nil || link != nil {
		return link, err
	}
	return s.Store.GetDatasetLinkByEngineID(ctx, tenantID, ref)
}

func dataScopeUpstreamRevision(updateTime, createTime int64) string {
	if updateTime > 0 {
		return strconv.FormatInt(updateTime, 10)
	}
	if createTime > 0 {
		return strconv.FormatInt(createTime, 10)
	}
	return ""
}

// parseAgentCanvasDatasetRefs parses the dataset relation only from real
// retrieval nodes of the current canvas DSL. It fails closed when the canvas
// cannot be parsed or when a dataset node references a node that is absent
// from the same canvas (DS-32); agentDatasetIDs is deliberately not used as a
// relation proof because it checks engine existence, not canvas membership.
func parseAgentCanvasDatasetRefs(dsl map[string]interface{}) ([]string, error) {
	if len(dsl) == 0 {
		return nil, errors.New("canvas DSL is empty")
	}
	if _, ok := dsl["components"].(map[string]interface{}); !ok {
		return nil, errors.New("canvas DSL has no components object")
	}
	graph := agentGraphOf(ragflow.PrepareAgentDslForEngine(dsl))
	if len(graph.nodes) == 0 {
		return nil, errors.New("canvas DSL has no parseable components")
	}
	refs := make([]string, 0)
	for _, nodeID := range graph.order {
		node := graph.nodes[nodeID]
		if node == nil {
			return nil, fmt.Errorf("canvas node %q cannot be parsed", nodeID)
		}
		if node.component != "retrieval" {
			continue
		}
		from := strings.ToLower(strings.TrimSpace(stringFromAny(node.params["retrieval_from"])))
		// "dataset" is what the live RAGFlow canvas stores for a knowledge-base
		// retrieval node; "knowledgebase"/"kb" are older aliases and an empty
		// value predates retrieval_from.
		if from != "" && from != "knowledgebase" && from != "kb" && from != "dataset" {
			continue
		}
		for _, linked := range append(append([]string{}, node.upstream...), node.downstream...) {
			if !graph.has(linked) {
				return nil, fmt.Errorf("dataset node %q references missing node %q", nodeID, linked)
			}
		}
		for _, edge := range graph.edges {
			if edge[0] == nodeID && !graph.has(edge[1]) {
				return nil, fmt.Errorf("dataset node %q references missing node %q", nodeID, edge[1])
			}
			if edge[1] == nodeID && !graph.has(edge[0]) {
				return nil, fmt.Errorf("dataset node %q references missing node %q", nodeID, edge[0])
			}
		}
		bound, err := parseAgentNodeDatasetRefs(node)
		if err != nil {
			return nil, fmt.Errorf("dataset node %q cannot be parsed: %w", nodeID, err)
		}
		refs = append(refs, bound...)
	}
	return splitDataScopeRefs(strings.Join(refs, ",")), nil
}

func parseAgentNodeDatasetRefs(node *agentGraphNode) ([]string, error) {
	parse := func(key string, raw interface{}) ([]string, error) {
		if raw == nil {
			return nil, nil
		}
		switch value := raw.(type) {
		case []interface{}:
			out := make([]string, 0, len(value))
			for _, item := range value {
				text, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("%s contains a non-string dataset id", key)
				}
				if text = strings.TrimSpace(text); text != "" {
					out = append(out, text)
				}
			}
			return out, nil
		case []string:
			out := make([]string, 0, len(value))
			for _, item := range value {
				if item = strings.TrimSpace(item); item != "" {
					out = append(out, item)
				}
			}
			return out, nil
		case string:
			text := strings.TrimSpace(value)
			if text == "" {
				return nil, nil
			}
			return []string{text}, nil
		default:
			return nil, fmt.Errorf("%s has unsupported type %T", key, raw)
		}
	}
	if raw, exists := node.params["kb_ids"]; exists {
		bound, err := parse("kb_ids", raw)
		if err != nil {
			return nil, err
		}
		if len(bound) > 0 {
			return bound, nil
		}
	}
	if raw, exists := node.params["dataset_ids"]; exists {
		return parse("dataset_ids", raw)
	}
	return nil, nil
}

// markDataScopeRelationUnverifiable degrades a stored relation when live
// verification fails. Errors are deliberately ignored here: the caller is
// already returning a fail-closed refusal, and the absence of a row or state
// must not replace that refusal with a different error.
func (s *Service) markDataScopeRelationUnverifiable(ctx context.Context, tenantID, assistantID, reason string) {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(assistantID) == "" {
		return
	}
	_, _ = s.DataScope().MarkAssistantRelationUnverifiable(ctx, tenantID, assistantID, "system", reason)
}

func (s *Service) loadDataScopeBusinessTarget(ctx context.Context, tenantID, kind, targetID string) (*dataScopeBusinessTarget, error) {
	return s.loadDataScopeBusinessTargetMode(ctx, tenantID, kind, targetID, true)
}

// loadDataScopeBusinessTargetReadOnly resolves a target from live RAGFlow without
// mutating the stored relation. Governance read endpoints must not bump policy
// generations or write audit events just by being read.
func (s *Service) loadDataScopeBusinessTargetReadOnly(ctx context.Context, tenantID, kind, targetID string) (*dataScopeBusinessTarget, error) {
	return s.loadDataScopeBusinessTargetMode(ctx, tenantID, kind, targetID, false)
}

func (s *Service) loadDataScopeBusinessTargetMode(ctx context.Context, tenantID, kind, targetID string, markUnverifiable bool) (*dataScopeBusinessTarget, error) {
	mark := func(reason string) {
		if markUnverifiable {
			s.markDataScopeRelationUnverifiable(ctx, tenantID, targetID, reason)
		}
	}
	switch kind {
	case "chat":
		shadow, err := s.Store.GetChatShadow(ctx, tenantID, targetID, false)
		if err != nil {
			return nil, err
		}
		if shadow == nil || !dataScopeAssistantStatusAvailable(shadow.Status) {
			return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "chat target cannot be verified for data-scope access")
		}
		live, err := s.RAGFlow.GetChat(ctx, targetID)
		if err != nil || live == nil {
			mark("live chat relation is unreadable")
			return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "chat dataset relation cannot be read from live RAGFlow for data-scope access")
		}
		return &dataScopeBusinessTarget{
			Kind: kind, ID: targetID, DatasetRefs: splitDataScopeRefs(strings.Join(live.DatasetIDs, ",")),
			UpstreamRevision: dataScopeUpstreamRevision(live.UpdateTime, live.CreateTime),
		}, nil
	case "search":
		shadow, err := s.Store.GetSearchAppShadow(ctx, tenantID, targetID, false)
		if err != nil {
			return nil, err
		}
		if shadow == nil || !dataScopeAssistantStatusAvailable(shadow.Status) {
			return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "search app target cannot be verified for data-scope access")
		}
		live, err := s.RAGFlow.GetSearchApp(ctx, targetID)
		if err != nil || live == nil || live.SearchConfig == nil {
			mark("live search app relation is unreadable")
			return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "search app dataset relation cannot be read from live RAGFlow for data-scope access")
		}
		return &dataScopeBusinessTarget{
			Kind: kind, ID: targetID, DatasetRefs: splitDataScopeRefs(strings.Join(live.SearchConfig.KbIDs, ",")),
			UpstreamRevision: dataScopeUpstreamRevision(live.UpdateTime, live.CreateTime),
		}, nil
	case "agent":
		shadow, err := s.Store.GetAgentShadow(ctx, tenantID, targetID, false)
		if err != nil {
			return nil, err
		}
		if shadow == nil || !dataScopeAssistantStatusAvailable(shadow.Status) {
			return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "agent target cannot be verified for data-scope access")
		}
		live, err := s.RAGFlow.GetAgent(ctx, targetID)
		if err != nil || live == nil {
			mark("live agent relation is unreadable")
			return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "agent dataset relation cannot be read from live RAGFlow for data-scope access")
		}
		refs, err := parseAgentCanvasDatasetRefs(live.Dsl)
		if err != nil {
			mark("live agent canvas DSL cannot be parsed")
			return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "agent dataset relation cannot be parsed from live canvas DSL for data-scope access")
		}
		return &dataScopeBusinessTarget{
			Kind: kind, ID: targetID, DatasetRefs: refs,
			UpstreamRevision: dataScopeUpstreamRevision(live.UpdateTime, 0),
		}, nil
	default:
		return nil, httperr.BadRequest(40000, "unknown business assistant kind")
	}
}

// resolveDataScopeTargetDatasets returns the authoritative links and canonical
// engine ids for a target. An unregistered or unresolvable dataset is a
// refusal, never silently dropped (DS-23 / C-21).
func (s *Service) resolveDataScopeTargetDatasets(ctx context.Context, tenantID string, target *dataScopeBusinessTarget) ([]*model.DatasetLink, []string, error) {
	links := make([]*model.DatasetLink, 0, len(target.DatasetRefs))
	engineIDs := make([]string, 0, len(target.DatasetRefs))
	seen := map[string]bool{}
	for _, ref := range target.DatasetRefs {
		link, err := s.resolveDataScopeDatasetLink(ctx, tenantID, ref)
		if err != nil {
			return nil, nil, err
		}
		if link == nil {
			s.markDataScopeRelationUnverifiable(ctx, tenantID, target.ID, "dataset reference is not registered in the tenant")
			return nil, nil, httperr.New(403, httperr.CodeDataScopeAccessDenied, "dataset reference is not registered in the tenant: "+ref)
		}
		if seen[link.ID] {
			continue
		}
		seen[link.ID] = true
		links = append(links, link)
		engineIDs = append(engineIDs, link.RAGFlowDatasetID)
	}
	sort.Strings(engineIDs)
	return links, engineIDs, nil
}

// dataScopeRefusal translates a kernel decision into the frozen 413xx band.
func dataScopeRefusal(res *DataScopeDecisionResult, resource string) error {
	if res == nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "data-scope decision is unavailable")
	}
	switch res.ReasonCode {
	case model.DataScopeReasonStateMissing:
		return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
	case model.DataScopeReasonExpired:
		return httperr.New(409, httperr.CodeDataScopeGrantExpired, "data-scope grant expired for "+resource)
	case model.DataScopeReasonEvidenceUnverified:
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "data-scope evidence cannot be verified for "+resource)
	default:
		return httperr.New(403, httperr.CodeDataScopeAccessDenied, "data-scope policy denies "+resource+" ("+res.ReasonCode+")")
	}
}

func (s *Service) evaluateDataScopeResource(
	ctx context.Context, tenantID, actorID string, subjects []DataScopeSubjectRef,
	resourceType, resourceID string, selectors map[string]string, assistantID, observedRelationHash string,
) error {
	res, err := s.DataScope().Evaluate(ctx, DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: actorID, Subjects: subjects,
		ResourceType: resourceType, ResourceID: resourceID, Selectors: selectors,
		AssistantID: assistantID, ObservedRelationHash: observedRelationHash,
		RequestID: id.New(),
	})
	if err != nil {
		return err
	}
	if !res.Allowed {
		return dataScopeRefusal(res, resourceType+":"+resourceID)
	}
	return nil
}

// SetDataScopePolicy stores the DS-32 verification policy.
func (s *Service) SetDataScopePolicy(cfg config.DataScope) {
	s.dataScopePolicyMu.Lock()
	defer s.dataScopePolicyMu.Unlock()
	s.dataScopePolicy = cfg
}

func (s *Service) dataScopePolicySnapshot() config.DataScope {
	s.dataScopePolicyMu.RLock()
	defer s.dataScopePolicyMu.RUnlock()
	return s.dataScopePolicy
}

func (s *Service) dataScopeRelationMaxVerify() time.Duration {
	cfg := s.dataScopePolicySnapshot()
	if cfg.RelationMaxVerifySec > 0 {
		return time.Duration(cfg.RelationMaxVerifySec) * time.Second
	}
	return dataScopeRelationMaxVerifyDefault
}

func (s *Service) dataScopeRelationReconcileInterval() time.Duration {
	cfg := s.dataScopePolicySnapshot()
	if cfg.RelationReconcileIntervalSec > 0 {
		return time.Duration(cfg.RelationReconcileIntervalSec) * time.Second
	}
	return time.Hour
}

// refreshBusinessTargetRelation verifies the upstream assistant relation
// against the stored snapshot (DS-32). A missing relation is left for Evaluate
// to refuse unless allowCreate is set (write paths). An expired or drifted
// relation is re-bound: a changed hash bumps the tenant policy generation in
// the same transaction, while a same-hash refresh only extends validity.
func (s *Service) refreshBusinessTargetRelation(ctx context.Context, tenantID, actorID, assistantID string, engineIDs []string, upstreamRevision string, allowCreate, force bool) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return err
	}
	ds := s.DataScope()
	maxVerify := ds.relationMaxVerify()
	hash := DataScopeRelationHash(engineIDs)
	for attempt := 0; attempt < 3; attempt++ {
		state, err = s.dataScopeBusinessActive(ctx, tenantID)
		if err != nil || state == nil {
			return err
		}
		rel, err := s.Store.GetDataScopeAssistantRelation(ctx, tenantID, assistantID)
		if err != nil {
			return err
		}
		now := ds.now()
		if rel != nil && !force {
			fresh := rel.RelationStatus == model.DataScopeRelationVerified &&
				rel.RelationVerifiedAt != nil &&
				rel.RelationVerifiedAt.Add(maxVerify).After(now) &&
				rel.RelationValidUntil.After(now) &&
				rel.PolicySchemaVersion == model.DataScopePolicySchemaVersion &&
				rel.RelationHash == hash &&
				rel.UpstreamRevision == upstreamRevision
			if fresh {
				return nil
			}
		} else if rel == nil && !allowCreate {
			return nil
		}
		version := state.PolicyVersion
		_, err = ds.BindAssistantRelation(ctx, DataScopeAssistantRelationRequest{
			TenantID: tenantID, AssistantID: assistantID, Source: "ragflow",
			RelationHash: hash, RelationValidUntil: now.Add(maxVerify),
			UpstreamRevision: upstreamRevision,
			ActorID:          actorID, ExpectedPolicyVersion: &version,
		})
		if err == nil {
			return nil
		}
		if dataScopeErrorCode(err) != httperr.CodeDataScopePolicyStale {
			return err
		}
	}
	return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
}

// dataScopeAssistantStatusAvailable treats an empty status as active for old
// shadow rows, while a disabled or otherwise retired assistant is never a
// valid DataScope target.
func dataScopeAssistantStatusAvailable(status string) bool {
	return status == "" || status == model.TenantStatusActive
}

func dataScopeLifecycleActor(actorIDs []string) string {
	for _, actorID := range actorIDs {
		if strings.TrimSpace(actorID) != "" {
			return actorID
		}
	}
	return "system"
}

// invalidateAssistantLifecycleTx bumps the tenant policy version and marks the
// assistant relation unverifiable inside the caller's write transaction when an
// assistant is disabled, restored, or deleted. The bump invalidates cached
// decisions/projections and turn evidence; marking the relation unverifiable
// forces a live re-verification on the next use. A tenant without a state row
// is still in pre-activation compatibility mode, so nothing is written.
func (s *Service) invalidateAssistantLifecycleTx(ctx context.Context, tx repository.Store, tenantID, assistantID, actorID, kind, oldStatus, newStatus, reason string) error {
	if tenantID == "" || assistantID == "" {
		return nil
	}
	state, err := tx.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return err
	}
	if state == nil {
		return nil
	}
	now := time.Now().UTC()
	if s.dataScopeNow != nil {
		now = s.dataScopeNow().UTC()
	}
	oldRel, err := tx.GetDataScopeAssistantRelation(ctx, tenantID, assistantID)
	if err != nil {
		return err
	}
	rel := &model.DataScopeAssistantRelation{
		ID:                  id.New(),
		TenantID:            tenantID,
		AssistantID:         assistantID,
		RelationStatus:      model.DataScopeRelationUnverifiable,
		RelationVerifiedAt:  nil,
		UpstreamRevision:    "",
		RelationValidUntil:  now,
		PolicySchemaVersion: model.DataScopePolicySchemaVersion,
		UpdatedAt:           now,
	}
	before := map[string]any{
		"kind": kind, "assistant_id": assistantID, "status": oldStatus,
	}
	if oldRel != nil {
		rel.ID = oldRel.ID
		rel.RelationHash = oldRel.RelationHash
		rel.Source = oldRel.Source
		before["relation_status"] = oldRel.RelationStatus
		before["relation_hash"] = oldRel.RelationHash
		before["relation_policy_version"] = oldRel.PolicyVersion
	}
	if strings.TrimSpace(reason) == "" {
		reason = "assistant lifecycle changed; relation invalidated"
	}
	after := map[string]any{
		"kind": kind, "assistant_id": assistantID, "status_before": oldStatus, "status_after": newStatus,
		"relation_status": model.DataScopeRelationUnverifiable,
	}
	newVer, err := bumpDataScopeVersionTx(ctx, tx, tenantID, state.PolicyVersion, now, dataScopeAuditAppend{
		EventType: "data_scope.assistant_lifecycle_changed", Aggregate: "data_scope_assistant_relation",
		AggregateID: assistantID, ActorID: actorID, Reason: reason,
		Before: before, After: after, RequestID: id.New(), Source: "data_scope.lifecycle",
	})
	if err != nil {
		return err
	}
	rel.PolicyVersion = newVer
	return tx.UpsertDataScopeAssistantRelation(ctx, rel)
}

// invalidateDatasetDeletionTx bumps the tenant policy version and marks every
// assistant relation unverifiable inside the caller's write transaction when a
// dataset is deleted. Relation hashes cannot be inverted to tell which
// assistants reference the removed dataset (and upstream configs may use
// aliases), so invalidating all tenant relations is the fail-closed choice: the
// next use re-verifies the live relation and appends a fresh generation.
// A tenant without a state row is still in pre-activation compatibility mode,
// so nothing is written.
func (s *Service) invalidateDatasetDeletionTx(ctx context.Context, tx repository.Store, tenantID, datasetID, engineDatasetID, actorID, reason string) error {
	if tenantID == "" || datasetID == "" {
		return nil
	}
	state, err := tx.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return err
	}
	if state == nil {
		return nil
	}
	now := time.Now().UTC()
	if s.dataScopeNow != nil {
		now = s.dataScopeNow().UTC()
	}
	relations, err := tx.ListDataScopeAssistantRelations(ctx, tenantID)
	if err != nil {
		return err
	}
	affected := make([]string, 0, len(relations))
	for i := range relations {
		if relations[i].AssistantID != "" {
			affected = append(affected, relations[i].AssistantID)
		}
	}
	if strings.TrimSpace(reason) == "" {
		reason = "dataset deleted; cached projections and assistant relations invalidated"
	}
	before := map[string]any{
		"dataset_id": datasetID, "ragflow_dataset_id": engineDatasetID,
		"affected_relations": len(affected),
	}
	after := map[string]any{
		"dataset_id": datasetID, "status_after": "deleted",
		"affected_assistants": affected, "relation_status": model.DataScopeRelationUnverifiable,
	}
	newVer, err := bumpDataScopeVersionTx(ctx, tx, tenantID, state.PolicyVersion, now, dataScopeAuditAppend{
		EventType: "data_scope.dataset_deleted", Aggregate: "data_scope_dataset",
		AggregateID: datasetID, ActorID: actorID, Reason: reason,
		Before: before, After: after, RequestID: id.New(), Source: "data_scope.lifecycle",
	})
	if err != nil {
		return err
	}
	for i := range relations {
		rel := &relations[i]
		rel.RelationStatus = model.DataScopeRelationUnverifiable
		rel.RelationVerifiedAt = nil
		rel.UpstreamRevision = ""
		rel.RelationValidUntil = now
		rel.PolicySchemaVersion = model.DataScopePolicySchemaVersion
		rel.PolicyVersion = newVer
		rel.UpdatedAt = now
		if err := tx.UpsertDataScopeAssistantRelation(ctx, rel); err != nil {
			return err
		}
	}
	return nil
}

// bindBusinessTargetRelation records the verified upstream relation after a
// write path (chat/search/agent create or update). It is a no-op while the
// tenant has not activated DataScope.
func (s *Service) bindBusinessTargetRelation(ctx context.Context, tenantID, actorID, kind, targetID string) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return err
	}
	target, err := s.loadDataScopeBusinessTarget(ctx, tenantID, kind, targetID)
	if err != nil {
		return err
	}
	_, engineIDs, err := s.resolveDataScopeTargetDatasets(ctx, tenantID, target)
	if err != nil {
		return err
	}
	return s.refreshBusinessTargetRelation(ctx, tenantID, actorID, target.ID, engineIDs, target.UpstreamRevision, true, true)
}

// enforceBusinessTargetDataScope is the single service-layer choke point for a
// business assistant: RBAC remains the caller's job, while this composes the
// DataScope layer over the assistant and every dataset it binds. It returns
// the canonical dataset ids so callers can record turn evidence.
func (s *Service) enforceBusinessTargetDataScope(ctx context.Context, tenantID, actorID string, target *dataScopeBusinessTarget) ([]string, error) {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return nil, err
	}
	subjects, err := s.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	links, engineIDs, err := s.enforceBusinessTargetDataScopeWithSubjects(ctx, tenantID, actorID, subjects, target)
	if err != nil {
		return nil, err
	}
	// DS-28 / G1-05: these three entry points pass straight through to the
	// engine and cannot filter documents by principal, so every bound dataset
	// must prove dataset-only isolation or hold an approved, time-boxed
	// exception. An exception never bypasses the DataScope checks above.
	for _, link := range links {
		eligibility, err := s.DataScope().RequirePassthroughEligible(ctx, tenantID, link.ID, target.ID)
		if err != nil {
			return nil, err
		}
		if eligibility != nil && eligibility.Eligible && eligibility.ResidualRisk && eligibility.ReasonCode == "passthrough_exception" {
			s.markDataScopeRisk(ctx, tenantID, link.ID, target.ID, eligibility.ExceptionID, eligibility.KnownLimitation)
		}
	}
	return engineIDs, nil
}

// enforceBusinessTargetDataScopeWithSubjects evaluates the assistant resource
// and every bound dataset for one target without the passthrough-eligibility
// check. Read models such as knowledge-ops visibility use it to decide which
// apps an actor may see; write/passthrough callers go through
// enforceBusinessTargetDataScope above.
func (s *Service) enforceBusinessTargetDataScopeWithSubjects(
	ctx context.Context, tenantID, actorID string, subjects []DataScopeSubjectRef, target *dataScopeBusinessTarget,
) ([]*model.DatasetLink, []string, error) {
	links, engineIDs, err := s.resolveDataScopeTargetDatasets(ctx, tenantID, target)
	if err != nil {
		return nil, nil, err
	}
	if err := s.refreshBusinessTargetRelation(ctx, tenantID, actorID, target.ID, engineIDs, target.UpstreamRevision, false, false); err != nil {
		return nil, nil, err
	}
	relationHash := DataScopeRelationHash(engineIDs)
	if err := s.evaluateDataScopeResource(ctx, tenantID, actorID, subjects,
		model.DataScopeResourceAssistant, target.ID,
		map[string]string{model.DataScopeSelectorAssistant: target.ID},
		target.ID, relationHash,
	); err != nil {
		return nil, nil, err
	}
	for _, link := range links {
		selectors := map[string]string{model.DataScopeSelectorDataset: link.ID}
		if link.ProjectID != "" {
			selectors[model.DataScopeSelectorProject] = link.ProjectID
		}
		if err := s.evaluateDataScopeResource(ctx, tenantID, actorID, subjects,
			model.DataScopeResourceDataset, link.ID, selectors, "", "",
		); err != nil {
			return nil, nil, err
		}
	}
	return links, engineIDs, nil
}

// enforceBusinessDatasetIDDataScope enforces the dataset layer for one known
// dataset id. An active tenant with an empty dataset reference fails closed
// instead of treating "no refs" as an empty, allowed target.
func (s *Service) enforceBusinessDatasetIDDataScope(ctx context.Context, tenantID, actorID, datasetID string) error {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return nil
	}
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return err
	}
	datasetID = strings.TrimSpace(datasetID)
	if datasetID == "" {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "dataset reference cannot be resolved for data-scope verification")
	}
	return s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{datasetID})
}

// enforceLogicalDocumentDataScope applies the dataset layer to a logical
// document read. Documents belong to one dataset, so the dataset check is the
// complete visibility rule; an internal caller without an actor keeps the
// pre-DataScope behavior.
func (s *Service) enforceLogicalDocumentDataScope(ctx context.Context, tenantID, actorID string, document *model.LogicalDocument) error {
	if document == nil {
		return nil
	}
	return s.enforceBusinessDatasetIDDataScope(ctx, tenantID, actorID, document.DatasetID)
}

// visibleBusinessDatasetIDs returns the dataset links the actor may see in an
// active DataScope tenant. The boolean reports whether DataScope filtering is
// active; compatibility mode and actor-less internal calls leave list queries
// untouched.
func (s *Service) visibleBusinessDatasetIDs(ctx context.Context, tenantID, actorID string) ([]string, bool, error) {
	actorID = strings.TrimSpace(actorID)
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil || actorID == "" {
		return nil, false, err
	}
	subjects, err := s.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		return nil, false, err
	}
	candidates, err := s.Store.ListDatasetLinkSelectorsForScope(ctx, false, []string{tenantID})
	if err != nil {
		return nil, false, err
	}
	visible := make([]string, 0, len(candidates))
	for index := range candidates {
		link := &candidates[index]
		selectors := map[string]string{model.DataScopeSelectorDataset: link.ID}
		if link.ProjectID != "" {
			selectors[model.DataScopeSelectorProject] = link.ProjectID
		}
		err := s.evaluateDataScopeResource(ctx, tenantID, actorID, subjects,
			model.DataScopeResourceDataset, link.ID, selectors, "", "")
		if err == nil {
			visible = append(visible, link.ID)
			continue
		}
		if dataScopeRefusalError(err) {
			continue
		}
		return nil, false, err
	}
	sort.Strings(visible)
	return visible, true, nil
}

// intersectDatasetIDs returns the ids present in both slices without duplicates.
func intersectDatasetIDs(left, right []string) []string {
	if len(left) == 0 || len(right) == 0 {
		return []string{}
	}
	allowed := make(map[string]bool, len(right))
	for _, id := range right {
		allowed[id] = true
	}
	out := make([]string, 0, len(left))
	seen := make(map[string]bool, len(left))
	for _, id := range left {
		if allowed[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// enforceBusinessDatasetDataScope applies the dataset layer to one retrieval
// entry point (dataset retrieval test, direct preview, export sources).
func (s *Service) enforceBusinessDatasetDataScope(ctx context.Context, tenantID, actorID string, refs []string) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return err
	}
	subjects, err := s.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		return err
	}
	target := &dataScopeBusinessTarget{Kind: "dataset", ID: "dataset", DatasetRefs: splitDataScopeRefs(strings.Join(refs, ","))}
	links, _, err := s.resolveDataScopeTargetDatasets(ctx, tenantID, target)
	if err != nil {
		return err
	}
	for _, link := range links {
		selectors := map[string]string{model.DataScopeSelectorDataset: link.ID}
		if link.ProjectID != "" {
			selectors[model.DataScopeSelectorProject] = link.ProjectID
		}
		if err := s.evaluateDataScopeResource(ctx, tenantID, actorID, subjects,
			model.DataScopeResourceDataset, link.ID, selectors, "", "",
		); err != nil {
			return err
		}
	}
	return nil
}

// currentBusinessTargetDatasetIDs returns the canonical dataset ids for turn
// evidence without writing another decision row. It assumes enforcement has
// already succeeded on the same request.
func (s *Service) currentBusinessTargetDatasetIDs(ctx context.Context, tenantID, kind, targetID string) ([]string, error) {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return nil, err
	}
	target, err := s.loadDataScopeBusinessTarget(ctx, tenantID, kind, targetID)
	if err != nil {
		return nil, err
	}
	_, engineIDs, err := s.resolveDataScopeTargetDatasets(ctx, tenantID, target)
	return engineIDs, err
}

// enforceBusinessTargetByID loads and enforces a chat/search/agent target.
func (s *Service) enforceBusinessTargetByID(ctx context.Context, tenantID, actorID, kind, targetID string) ([]string, error) {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return nil, err
	}
	target, err := s.loadDataScopeBusinessTarget(ctx, tenantID, kind, targetID)
	if err != nil {
		return nil, err
	}
	return s.enforceBusinessTargetDataScope(ctx, tenantID, actorID, target)
}

// enforceAssistantDataScopeByID resolves which assistant namespace an id
// belongs to and enforces its DataScope. It is used by replay/read paths that
// only persisted the assistant id (conversation context decisions, citations,
// recent sessions). In compatibility mode (no state row) it is a no-op.
func (s *Service) resolveAssistantTargetKind(ctx context.Context, tenantID, assistantID string) (string, error) {
	if strings.TrimSpace(assistantID) == "" {
		return "", httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "assistant relation cannot be resolved for data-scope verification")
	}
	chat, err := s.Store.GetChatShadow(ctx, tenantID, assistantID, false)
	if err != nil {
		return "", err
	}
	if chat != nil {
		return "chat", nil
	}
	search, err := s.Store.GetSearchAppShadow(ctx, tenantID, assistantID, false)
	if err != nil {
		return "", err
	}
	if search != nil {
		return "search", nil
	}
	agent, err := s.Store.GetAgentShadow(ctx, tenantID, assistantID, false)
	if err != nil {
		return "", err
	}
	if agent != nil {
		return "agent", nil
	}
	return "", httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "assistant relation cannot be resolved for data-scope verification")
}

func (s *Service) enforceAssistantDataScopeByID(ctx context.Context, tenantID, actorID, assistantID string) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return err
	}
	kind, err := s.resolveAssistantTargetKind(ctx, tenantID, assistantID)
	if err != nil {
		return err
	}
	_, err = s.enforceBusinessTargetByID(ctx, tenantID, actorID, kind, assistantID)
	return err
}

// FilterDatasetsForActor applies the second authorization layer to a dataset
// list. Datasets the actor is not granted are removed rather than aborting the
// whole list; compatibility mode (no state row) passes through unchanged.
// Cross-tenant rows are evaluated against their own tenant policy and fail
// closed when the actor holds no grant there.
func (s *Service) FilterDatasetsForActor(ctx context.Context, actorID string, items []DatasetSummary) ([]DatasetSummary, error) {
	if len(items) == 0 {
		return items, nil
	}
	cache := newDatasetVisibilityCache()
	out := make([]DatasetSummary, 0, len(items))
	for _, item := range items {
		link, err := s.Store.GetDatasetLink(ctx, item.TenantID, item.ID)
		if err != nil {
			return nil, err
		}
		projectID := ""
		if link != nil {
			projectID = link.ProjectID
		}
		visible, _, err := cache.datasetVisible(ctx, s, item.TenantID, actorID, item.ID, projectID)
		if err != nil {
			return nil, err
		}
		if visible {
			out = append(out, item)
		}
	}
	return out, nil
}

// scopeRequiresActorFilter reports whether any tenant in the governance scope
// currently enforces DataScope. Compatibility mode (no state row) leaves list
// pagination untouched; active mode filters before slicing pagination so hidden
// rows never consume a page slot or inflate the total.
func (s *Service) scopeRequiresActorFilter(ctx context.Context, scope TenantScope) (bool, error) {
	tenantIDs := scope.AllowedTenantIDs
	if len(tenantIDs) == 0 {
		if current := scope.CurrentTenantID(); current != "" {
			tenantIDs = []string{current}
		}
	}
	for _, tenantID := range tenantIDs {
		state, err := s.dataScopeBusinessActive(ctx, tenantID)
		if err != nil {
			return false, err
		}
		if state != nil {
			return true, nil
		}
	}
	return false, nil
}

// enforceCurrentScopeTargetDataScope applies DataScope to a business entity read
// in the actor's current workspace. Explicit cross-workspace governance reads
// keep their Resolver/RBAC contract; write paths keep their existing RBAC gate
// and are not turned into visibility checks.
func (s *Service) enforceCurrentScopeTargetDataScope(ctx context.Context, scope TenantScope, actorID, resource, targetID string) error {
	if scope.Kind != TenantScopeCurrent || strings.TrimSpace(targetID) == "" {
		return nil
	}
	_, err := s.enforceBusinessTargetByID(ctx, scope.CurrentTenantID(), actorID, resource, targetID)
	return err
}

// businessTargetVisibleToActor evaluates one row for a list response. A DataScope
// refusal in the 413xx band hides the row; any other failure aborts the list so
// an unreadable policy state never silently leaks or hides rows.
func (s *Service) businessTargetVisibleToActor(ctx context.Context, tenantID, actorID, resource, targetID string) (bool, error) {
	_, err := s.enforceBusinessTargetByID(ctx, tenantID, actorID, resource, targetID)
	if err == nil {
		return true, nil
	}
	if dataScopeRefusalError(err) {
		return false, nil
	}
	return false, err
}

// verifyBusinessTurnContinuation enforces DS-24/DS-30 before a session turn:
// every recorded historical snapshot is re-verified against the assistant's
// current dataset set, the current DataScope / relation / policy generation and
// the current ACL/lifecycle state of each evidence source. A session that
// already has history but no snapshot fails closed; a brand-new empty session is
// allowed to start.
func (s *Service) verifyBusinessTurnContinuation(ctx context.Context, tenantID, actorID, kind, targetID, sessionID string, currentDatasetIDs []string) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil || sessionID == "" {
		return err
	}
	rows, err := s.Store.ListDataScopeTurnEvidence(ctx, tenantID, sessionID)
	if err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence cannot be read for data-scope access")
	}
	if len(rows) == 0 {
		// No snapshot exists yet. A brand-new session starts cleanly; an old
		// session (engine already holds messages) cannot be proven safe. Search
		// apps are single-turn endpoints and have no engine session history.
		if kind == "search" {
			return nil
		}
		var sessionErr error
		var messages []ragflow.Message
		switch kind {
		case "agent":
			session, sErr := s.RAGFlow.GetAgentSession(ctx, targetID, sessionID)
			if sErr != nil {
				sessionErr = sErr
			} else if session != nil {
				messages = session.Messages
			}
		default:
			session, sErr := s.RAGFlow.GetChatSession(ctx, targetID, sessionID)
			if sErr != nil {
				sessionErr = sErr
			} else if session != nil {
				messages = session.Messages
			}
		}
		if sessionErr != nil {
			text := strings.ToLower(sessionErr.Error())
			if strings.Contains(text, "not found") || strings.Contains(text, "404") {
				return nil
			}
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "session history cannot be verified for data-scope access")
		}
		// A newly created RAGFlow v1.1 chat session carries the assistant's
		// opener greeting as an assistant-only message. That greeting never
		// entered model context from tenant data, so it is not conversation
		// history; any prior user turn is history and must have evidence.
		for i := range messages {
			if strings.EqualFold(strings.TrimSpace(messages[i].Role), "user") {
				return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "session has history but no verifiable data-scope turn evidence")
			}
		}
		return nil
	}
	current := append([]string(nil), currentDatasetIDs...)
	sort.Strings(current)
	currentKey := strings.Join(current, "\x00")
	datasetScopeChecked := false
	for i := range rows {
		ev := &rows[i]
		var snapshotIDs []string
		if err := json.Unmarshal([]byte(ev.DatasetIDsJSON), &snapshotIDs); err != nil {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence snapshot is unreadable")
		}
		sort.Strings(snapshotIDs)
		if strings.Join(snapshotIDs, "\x00") != currentKey {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "assistant dataset relation changed since the recorded turn")
		}
		// Re-check the current DataScope for every historical snapshot dataset.
		// All verified snapshots equal the current set, so one proof covers them
		// all; a mismatch above refuses before this point.
		if !datasetScopeChecked {
			if err := s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, snapshotIDs); err != nil {
				return err
			}
			datasetScopeChecked = true
		}
		if err := s.DataScope().RequireTurnEvidence(ctx, tenantID, sessionID, ev.TurnID, actorID, snapshotIDs, ev.InputHash); err != nil {
			return err
		}
		if err := s.verifyTurnEvidenceChain(ctx, tenantID, actorID, kind, targetID, ev); err != nil {
			return err
		}
	}
	return nil
}

// recordBusinessTurnEvidenceChain records the full source chain that entered
// model context (all retrieved chunks, pre-model memory, attachments, report
// context) together with an ACL summary, so a later continuation can re-prove it.
func (s *Service) recordBusinessTurnEvidenceChain(
	ctx context.Context, tenantID, actorID, kind, targetID, sessionID, requestID string,
	datasetIDs []string, extras TurnEvidenceExtras,
) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil || sessionID == "" {
		return err
	}
	if requestID == "" {
		requestID = id.New()
	}
	mode := strings.TrimSpace(extras.Mode)
	if mode == "" {
		mode = TurnEvidenceModePassthrough
	}
	sources, err := canonicalTurnEvidenceSources(extras.Sources)
	if err != nil {
		return err
	}
	completeness := strings.TrimSpace(extras.AttributionCompleteness)
	if completeness == "" {
		completeness = deriveAttributionCompleteness(mode, sources)
	}
	aclSummary, err := s.buildTurnEvidenceACLSummary(ctx, tenantID, datasetIDs, sources)
	if err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence ACL summary cannot be read")
	}
	aclJSON, _ := json.Marshal(aclSummary)
	relationValidUntil := extras.RelationValidUntil
	if relationValidUntil == nil && targetID != "" {
		rel, relErr := s.Store.GetDataScopeAssistantRelation(ctx, tenantID, targetID)
		if relErr != nil {
			return relErr
		}
		if rel != nil && !rel.RelationValidUntil.IsZero() {
			value := rel.RelationValidUntil.UTC()
			relationValidUntil = &value
		}
	}
	_, err = s.DataScope().RecordTurnEvidence(ctx, DataScopeTurnEvidenceRequest{
		TenantID: tenantID, ConversationID: sessionID, TurnID: requestID, ActorID: actorID,
		AssistantID: targetID, TargetKind: kind, EvidenceMode: mode,
		AttributionCompleteness: completeness, DatasetIDs: datasetIDs, Sources: sources,
		ACLSummaryJSON: string(aclJSON), RelationValidUntil: relationValidUntil,
		ValidUntil: time.Now().UTC().Add(30 * 24 * time.Hour),
	})
	return err
}

// enforceAnswerSnapshotDataScope re-checks a previously produced answer against
// the caller's current DataScope. It resolves ownership through the answer run
// (assistant) and cited dataset ids; when neither is resolvable it fails closed
// instead of trusting an empty ProjectID (DS-22).
func (s *Service) enforceAnswerSnapshotDataScope(ctx context.Context, actorID, tenantID string, snapshot *model.AnswerSnapshot) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil || snapshot == nil {
		return err
	}
	citations := make([]model.AnswerCitation, 0)
	if strings.TrimSpace(snapshot.CitationsJSON) != "" {
		if err := json.Unmarshal([]byte(snapshot.CitationsJSON), &citations); err != nil {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "answer citations are unreadable for data-scope verification")
		}
	}
	datasetRefs := make([]string, 0, len(citations))
	for _, citation := range citations {
		if strings.TrimSpace(citation.DatasetID) != "" {
			datasetRefs = append(datasetRefs, citation.DatasetID)
		}
	}
	resolvedAssistant := false
	if snapshot.AnswerRunID != "" {
		run, err := s.Store.GetAnswerRun(ctx, tenantID, snapshot.AnswerRunID)
		if err != nil {
			return err
		}
		if run != nil && strings.TrimSpace(run.AssistantID) != "" {
			enforced := false
			for _, kind := range []string{"chat", "search", "agent"} {
				target, loadErr := s.loadDataScopeBusinessTarget(ctx, tenantID, kind, run.AssistantID)
				if loadErr != nil {
					continue
				}
				if target != nil {
					if _, err := s.enforceBusinessTargetDataScope(ctx, tenantID, actorID, target); err != nil {
						return err
					}
					enforced = true
					resolvedAssistant = true
					break
				}
			}
			if !enforced {
				return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "answer assistant relation cannot be resolved for data-scope verification")
			}
		}
	}
	if len(datasetRefs) == 0 {
		if !resolvedAssistant {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "answer has no resolvable assistant or dataset source")
		}
		return nil
	}
	return s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, datasetRefs)
}

// enforceExportJobDataScope re-checks every answer snapshot captured by an
// export job, including conversation exports whose synthetic snapshot id has
// no row in rgx_answer_snapshot (C-04, background and download points).
func (s *Service) enforceExportJobDataScope(ctx context.Context, actorID, tenantID string, job *model.ExportJob) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil || job == nil {
		return err
	}
	exportSnapshot, err := s.Store.GetExportSnapshot(ctx, tenantID, job.ExportSnapshotID)
	if err != nil {
		return err
	}
	if exportSnapshot == nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "export snapshot cannot be resolved for data-scope verification")
	}
	var payload struct {
		AnswerSnapshots []model.AnswerSnapshot `json:"answer_snapshots"`
		AnswerSnapshot  *model.AnswerSnapshot  `json:"answer_snapshot"`
	}
	if err := json.Unmarshal([]byte(exportSnapshot.PayloadJSON), &payload); err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "export snapshot payload is unreadable for data-scope verification")
	}
	snapshots := payload.AnswerSnapshots
	if len(snapshots) == 0 && payload.AnswerSnapshot != nil {
		snapshots = []model.AnswerSnapshot{*payload.AnswerSnapshot}
	}
	if len(snapshots) == 0 {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "export carries no verifiable answer snapshot")
	}
	for index := range snapshots {
		if err := s.enforceAnswerSnapshotDataScope(ctx, actorID, tenantID, &snapshots[index]); err != nil {
			return err
		}
	}
	return nil
}

// ListIncrementalLedgerForActor moves the ledger read behind the service choke
// point: the handler no longer touches Store directly (B-01), and the dataset
// layer is enforced before any tenant revision row is returned.
func (s *Service) ListIncrementalLedgerForActor(ctx context.Context, actorID, tenantID, datasetRef string) ([]model.IncrementalLedger, error) {
	if err := s.Authorize(ctx, actorID, "read", "document"); err != nil {
		return nil, err
	}
	d, err := s.resolveDataset(ctx, tenantID, datasetRef)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{d.ID}); err != nil {
		return nil, err
	}
	return s.Store.ListIncrementalLedger(ctx, tenantID, d.ID)
}

// ListRemovedIncrementalSourcesForActor is the actor-scoped wrapper for the
// removed-source panel (B-01 family).
func (s *Service) ListRemovedIncrementalSourcesForActor(ctx context.Context, actorID, tenantID, datasetRef string) (*RemovedSourceList, error) {
	if err := s.Authorize(ctx, actorID, "read", "document"); err != nil {
		return nil, err
	}
	d, err := s.resolveDataset(ctx, tenantID, datasetRef)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{d.ID}); err != nil {
		return nil, err
	}
	return s.ListRemovedIncrementalSources(ctx, tenantID, d.ID)
}

// GetPromptPolicyForActor and DeletePromptPolicyForActor keep handler read and
// delete on the service boundary instead of reaching into Store (B-02/B-03).
func (s *Service) GetPromptPolicyForActor(ctx context.Context, actorID, tenantID, policyID string) (*model.PromptPolicyVersion, error) {
	if err := s.Authorize(ctx, actorID, "read", "prompt-policy"); err != nil {
		return nil, err
	}
	return s.Store.GetPromptPolicy(ctx, tenantID, policyID)
}

func (s *Service) DeletePromptPolicyForActor(ctx context.Context, actorID, tenantID, policyID string) (bool, error) {
	if err := s.Authorize(ctx, actorID, "manage", "prompt-policy"); err != nil {
		return false, err
	}
	return s.Store.DeletePromptPolicy(ctx, tenantID, policyID)
}

func dataScopeErrorCode(err error) int {
	if err == nil {
		return 0
	}
	var ae *httperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return 0
}
