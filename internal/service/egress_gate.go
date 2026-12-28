package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// Egress admission gate (doc/develop/434 F4-01).
//
// The gate is the single independent decision every model-call entry point runs
// before any provider network request. Sensitivity routing chooses which model
// and how deep to retrieve; it is not an exemption. Only an explicit
// `egress_class=local` provider is local. Everything else — empty, unknown,
// missing provider, unresolvable target model — is external and fail-closed.
//
// External may carry knowledge context only when every associated asset is
// `confirmed` at public or internal rank; otherwise the call is refused with
// 403 + 42262, the refusal envelope carries the effective sensitivity and
// reason, and a security denial audit is written. Local models bypass this
// gate's refusal only; clearance, document projection, permissions and routing
// caps still apply independently.

const (
	EgressGateReasonNoContext             = "no_knowledge_context"
	EgressGateReasonConfirmed             = "confirmed"
	EgressGateReasonUnconfirmedEscalation = "unconfirmed_escalation"
	EgressGateReasonUnclassifiedFallback  = "unclassified_fallback"
	EgressGateReasonInvalidValueFallback  = "invalid_value_fallback"
	EgressGateReasonGovernanceUnavailable = "governance_state_unavailable"
	EgressGateAuditAction                 = "security.egress_blocked"
	EgressGateBusinessCode                = 42262
)

// EgressGateInput describes one model call about to leave the service layer.
type EgressGateInput struct {
	Path      string
	TenantID  string
	ActorID   string
	RequestID string
	// DatasetIDs are the platform dataset identifiers the call will read.
	// Knowledge collection / compiled view references are expanded by the
	// resolver when they do not resolve directly to a dataset link.
	DatasetIDs []string
	// ContextClaimed marks a knowledge-bearing request whose dataset set is
	// empty or unresolved. It must be true when the request carries knowledge
	// context even if no dataset ID could be extracted; that case is blocked as
	// governance_state_unavailable, never treated as "no knowledge context".
	ContextClaimed bool
	// BindingUnavailable marks a request whose asset binding (chat shadow,
	// agent canvas, collection expansion) could not be read.
	BindingUnavailable bool
	// TargetModel is the bare or composite model id (name@instance@provider).
	TargetModel string
	// TargetAlias is a model route alias, used only when TargetModel is empty.
	TargetAlias string
	// ProviderID is an already resolved provider (gateway model-route path).
	ProviderID string
	// Provider holds an already resolved provider for the gateway path; when
	// nil and ProviderID is set the store is consulted.
	Provider *model.ModelProvider
}

// EgressGateAsset is one resolved knowledge asset in the audit/response.
type EgressGateAsset struct {
	TenantID             string `json:"tenant_id"`
	AssetType            string `json:"asset_type"`
	AssetID              string `json:"asset_id"`
	EffectiveSensitivity string `json:"effective_sensitivity"`
	EffectiveReason      string `json:"effective_reason"`
	Rank                 int    `json:"rank"`
}

// EgressGateDecision is the complete, auditable answer of the gate.
type EgressGateDecision struct {
	Applicable           bool              `json:"applicable"`
	Allowed              bool              `json:"allowed"`
	Path                 string            `json:"path"`
	EffectiveSensitivity string            `json:"effective_sensitivity,omitempty"`
	EffectiveReason      string            `json:"effective_reason,omitempty"`
	EgressClass          string            `json:"egress_class"`
	TargetModel          string            `json:"target_model,omitempty"`
	TargetProviderID     string            `json:"target_provider_id,omitempty"`
	Assets               []EgressGateAsset `json:"assets,omitempty"`
	Reason               string            `json:"reason,omitempty"`
}

func egressGateReasonPriority(reason string) int {
	switch reason {
	case EgressGateReasonGovernanceUnavailable:
		return 5
	case EgressGateReasonInvalidValueFallback:
		return 4
	case EgressGateReasonUnclassifiedFallback:
		return 3
	case EgressGateReasonUnconfirmedEscalation:
		return 2
	case EgressGateReasonConfirmed:
		return 1
	default:
		return 0
	}
}

func egressUnavailableAsset(tenantID, assetID string) EgressGateAsset {
	return EgressGateAsset{
		TenantID:             tenantID,
		AssetType:            "dataset",
		AssetID:              assetID,
		EffectiveSensitivity: model.SensitivityTopSecret,
		EffectiveReason:      EgressGateReasonGovernanceUnavailable,
		Rank:                 4,
	}
}

// resolveEgressGateAsset reads one dataset's origin and business columns. A
// dataset ID that is actually a knowledge collection is expanded to its dataset;
// inability to resolve or read is governance_state_unavailable → top_secret.
func (s *Service) resolveEgressGateAsset(ctx context.Context, tenantID, assetID string) EgressGateAsset {
	id := strings.TrimSpace(assetID)
	if id == "" {
		return egressUnavailableAsset(tenantID, "")
	}
	link, err := s.Store.GetDatasetLink(ctx, tenantID, id)
	if err != nil {
		return egressUnavailableAsset(tenantID, id)
	}
	if link == nil {
		// Shadow rows, search-app configs and agent canvases carry the engine's
		// RAGFlow dataset id. Resolve it to the platform link so the asset keeps
		// its stable platform identity (434 F5-01).
		link, err = s.Store.GetRAGFlowDatasetLinkForScope(ctx, false, []string{tenantID}, id)
		if err != nil {
			return egressUnavailableAsset(tenantID, id)
		}
	}
	if link == nil {
		// A knowledge collection reference expands to its associated dataset.
		if profile, perr := s.Store.GetKnowledgeProfile(ctx, tenantID, id); perr == nil && profile != nil {
			link, err = s.Store.GetDatasetLink(ctx, tenantID, profile.DatasetID)
			if err != nil || link == nil {
				return egressUnavailableAsset(tenantID, id)
			}
		} else {
			return egressUnavailableAsset(tenantID, id)
		}
	}
	origins, err := s.Store.ListAssetGovernanceOrigins(ctx, tenantID, "dataset", link.ID)
	if err != nil {
		return egressUnavailableAsset(tenantID, link.ID)
	}
	omap := map[string]*model.AssetGovernanceOrigin{}
	for i := range origins {
		omap[origins[i].Field] = &origins[i]
	}
	origin := stateOf(omap, model.GovernanceFieldSensitivity, link)
	effective, reason := effectiveSensitivityFor(link, origin)
	rank, ok := model.CanonicalSensitivityRank(effective)
	if !ok {
		effective, rank, reason = model.SensitivityTopSecret, 4, EgressGateReasonInvalidValueFallback
	}
	return EgressGateAsset{
		TenantID:             tenantID,
		AssetType:            "dataset",
		AssetID:              link.ID,
		EffectiveSensitivity: effective,
		EffectiveReason:      reason,
		Rank:                 rank,
	}
}

// resolveEgressGateClass returns the normalized egress class of the actual
// target model. ok=false means the target could not be resolved; callers treat
// that as external (fail-closed).
func (s *Service) resolveEgressGateClass(ctx context.Context, in EgressGateInput) (class, targetModel, providerID string, ok bool) {
	targetModel = strings.TrimSpace(in.TargetModel)
	if in.Provider != nil {
		providerID = in.Provider.ID
		if !in.Provider.Enabled {
			return model.EgressClassExternal, targetModel, providerID, true
		}
		return model.NormalizeEgressClass(in.Provider.EgressClass), targetModel, providerID, true
	}
	if strings.TrimSpace(in.ProviderID) != "" {
		provider, err := s.Store.GetModelProvider(ctx, in.TenantID, strings.TrimSpace(in.ProviderID))
		if err != nil || provider == nil {
			return model.EgressClassExternal, targetModel, strings.TrimSpace(in.ProviderID), false
		}
		providerID = provider.ID
		if !provider.Enabled {
			return model.EgressClassExternal, targetModel, providerID, true
		}
		return model.NormalizeEgressClass(provider.EgressClass), targetModel, providerID, true
	}
	if targetModel == "" && strings.TrimSpace(in.TargetAlias) != "" {
		alias := strings.TrimSpace(in.TargetAlias)
		if egress, resolved := s.resolveAliasEgressClass(ctx, in.TenantID, alias); resolved {
			return egress, targetModel, "", true
		}
		return model.EgressClassExternal, targetModel, "", false
	}
	if targetModel == "" {
		return model.EgressClassExternal, targetModel, "", false
	}
	providers, err := s.Store.ListModelProviders(ctx, in.TenantID)
	if err != nil {
		return model.EgressClassExternal, targetModel, "", false
	}
	byID := map[string]model.ModelProvider{}
	for i := range providers {
		byID[providers[i].ID] = providers[i]
	}
	parts := strings.Split(targetModel, "@")
	if len(parts) == 3 {
		modelName, instanceName, providerName := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
		if modelName == "" || instanceName == "" || providerName == "" {
			return model.EgressClassExternal, targetModel, "", false
		}
		instances, ierr := s.Store.ListModelProviderInstancesByTenant(ctx, in.TenantID)
		if ierr != nil {
			return model.EgressClassExternal, targetModel, "", false
		}
		matched := []string{}
		for i := range instances {
			if instances[i].InstanceName != instanceName {
				continue
			}
			p, ok := byID[instances[i].ProviderID]
			if !ok || !p.Enabled {
				continue
			}
			if strings.EqualFold(p.Name, providerName) || strings.EqualFold(p.ProviderType, providerName) {
				matched = append(matched, p.ID)
			}
		}
		if len(matched) != 1 {
			return model.EgressClassExternal, targetModel, "", false
		}
		p := byID[matched[0]]
		return model.NormalizeEgressClass(p.EgressClass), targetModel, p.ID, true
	}
	// Bare model id: resolve through configured provider models. A model that
	// exists on more than one provider is resolved only when every matching
	// provider is local; otherwise it is treated as external.
	instances, ierr := s.Store.ListModelProviderInstancesByTenant(ctx, in.TenantID)
	if ierr != nil {
		return model.EgressClassExternal, targetModel, "", false
	}
	instanceIDs := make([]string, 0, len(instances))
	for i := range instances {
		instanceIDs = append(instanceIDs, instances[i].ID)
	}
	models, merr := s.Store.ListModelProviderModelsByInstanceIDs(ctx, in.TenantID, instanceIDs)
	if merr != nil {
		return model.EgressClassExternal, targetModel, "", false
	}
	matchedProviders := map[string]bool{}
	for i := range models {
		if models[i].ModelName != targetModel && models[i].ID != targetModel {
			continue
		}
		if p, ok := byID[models[i].ProviderID]; ok && p.Enabled {
			matchedProviders[p.ID] = true
		}
	}
	if len(matchedProviders) == 0 {
		return model.EgressClassExternal, targetModel, "", false
	}
	egress := model.EgressClassLocal
	ids := make([]string, 0, len(matchedProviders))
	for id := range matchedProviders {
		ids = append(ids, id)
		if model.NormalizeEgressClass(byID[id].EgressClass) != model.EgressClassLocal {
			egress = model.EgressClassExternal
		}
	}
	if len(ids) == 1 {
		providerID = ids[0]
	}
	return egress, targetModel, providerID, true
}

// EvaluateEgressGate computes the gate decision without refusing or auditing.
func (s *Service) EvaluateEgressGate(ctx context.Context, in EgressGateInput) EgressGateDecision {
	decision := EgressGateDecision{Path: in.Path, Applicable: false, Allowed: true}
	class, targetModel, providerID, _ := s.resolveEgressGateClass(ctx, in)
	decision.EgressClass = class
	decision.TargetModel = targetModel
	decision.TargetProviderID = providerID

	ids := make([]string, 0, len(in.DatasetIDs))
	seen := map[string]bool{}
	for _, raw := range in.DatasetIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	hasContext := len(ids) > 0 || in.ContextClaimed || in.BindingUnavailable
	if !hasContext {
		decision.Applicable = false
		decision.Allowed = true
		decision.Reason = EgressGateReasonNoContext
		return decision
	}
	decision.Applicable = true

	if in.BindingUnavailable {
		decision.Assets = append(decision.Assets, egressUnavailableAsset(in.TenantID, ""))
	} else {
		for _, id := range ids {
			decision.Assets = append(decision.Assets, s.resolveEgressGateAsset(ctx, in.TenantID, id))
		}
		if len(decision.Assets) == 0 {
			decision.Assets = append(decision.Assets, egressUnavailableAsset(in.TenantID, ""))
		}
	}

	effectiveRank := 0
	effectiveSensitivity := model.SensitivityPublic
	effectiveReason := ""
	for _, asset := range decision.Assets {
		if asset.Rank >= effectiveRank {
			effectiveRank = asset.Rank
			effectiveSensitivity = asset.EffectiveSensitivity
		}
		if effectiveReason == "" || egressGateReasonPriority(asset.EffectiveReason) > egressGateReasonPriority(effectiveReason) {
			effectiveReason = asset.EffectiveReason
		}
	}
	decision.EffectiveSensitivity = effectiveSensitivity
	decision.EffectiveReason = effectiveReason
	decision.Reason = effectiveReason

	if class == model.EgressClassLocal {
		decision.Allowed = true
		return decision
	}
	allowed := effectiveReason == EgressGateReasonConfirmed && effectiveRank <= 1
	decision.Allowed = allowed
	return decision
}

// EnforceEgressGate evaluates the gate, and on refusal writes the independent
// security denial audit and returns the frozen 403 + 42262 envelope. It never
// mutates business values, origins, confirmation state or governance versions.
// enforceEgressGateDataScope is a defense-in-depth check at the last service
// choke point before a model call: in an active DataScope tenant the actor must
// still be authorized for every dataset in the model context. A knowledge-bearing
// request without a resolvable dataset set cannot be proven safe and fails closed.
func (s *Service) enforceEgressGateDataScope(ctx context.Context, in EgressGateInput) error {
	if strings.TrimSpace(in.ActorID) == "" || strings.TrimSpace(in.TenantID) == "" {
		return nil
	}
	ids := trimmedUniqueStrings(in.DatasetIDs)
	if len(ids) == 0 && !in.ContextClaimed {
		return nil
	}
	state, err := s.dataScopeBusinessActive(ctx, in.TenantID)
	if err != nil || state == nil {
		return err
	}
	if len(ids) == 0 {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "egress context has no verifiable dataset source")
	}
	return s.enforceBusinessDatasetDataScope(ctx, in.TenantID, in.ActorID, ids)
}

func (s *Service) EnforceEgressGate(ctx context.Context, in EgressGateInput) error {
	if err := s.enforceEgressGateDataScope(ctx, in); err != nil {
		return err
	}
	decision := s.EvaluateEgressGate(ctx, in)
	if decision.Allowed {
		return nil
	}
	s.recordEgressGateDenial(ctx, in, decision)
	return egressGateRefusal(decision)
}

func egressGateRefusal(decision EgressGateDecision) error {
	message := fmt.Sprintf(
		"external model call refused by egress gate: effective_sensitivity=%s effective_reason=%s; confirm the knowledge assets as public or internal, or switch to a local model/provider",
		decision.EffectiveSensitivity, decision.EffectiveReason)
	return httperr.New(403, EgressGateBusinessCode, message).WithData(map[string]any{
		"effective_sensitivity": decision.EffectiveSensitivity,
		"effective_reason":      decision.EffectiveReason,
		"egress_class":          decision.EgressClass,
		"path":                  decision.Path,
		"assets":                decision.Assets,
	})
}

func (s *Service) recordEgressGateDenial(ctx context.Context, in EgressGateInput, decision EgressGateDecision) {
	// Compact asset tuples keep the 2048-byte audit detail able to carry the
	// complete asset set for typical calls: [tenant, asset_type, asset_id,
	// effective_sensitivity, effective_reason].
	assets := make([][]string, 0, len(decision.Assets))
	for _, asset := range decision.Assets {
		assets = append(assets, []string{asset.TenantID, asset.AssetType, asset.AssetID, asset.EffectiveSensitivity, asset.EffectiveReason})
	}
	detail := map[string]any{
		"path":                  decision.Path,
		"tenant_id":             in.TenantID,
		"actor_id":              in.ActorID,
		"request_id":            in.RequestID,
		"assets":                assets,
		"effective_sensitivity": decision.EffectiveSensitivity,
		"effective_reason":      decision.EffectiveReason,
		"egress_class":          decision.EgressClass,
		"target_model":          decision.TargetModel,
		"target_provider_id":    decision.TargetProviderID,
		"result":                "blocked",
	}
	raw, _ := json.Marshal(detail)
	actor := strings.TrimSpace(in.ActorID)
	if actor == "" {
		actor = "system"
	}
	audit := &model.AuditLog{
		TenantID:              in.TenantID,
		UserID:                actor,
		Action:                EgressGateAuditAction,
		Resource:              "model-call",
		ResourceID:            decision.Path,
		Result:                "DENIED",
		AuthorizationDecision: "DENY",
		DetailJSON:            string(raw),
		TraceID:               in.RequestID,
		At:                    time.Now().UTC(),
	}
	if err := s.RecordAudit(ctx, audit); err != nil {
		// The refusal is already decided; an audit write failure must not turn
		// the 403 into a 500 or let the provider call proceed.
		logger.Error("egress gate denial audit failed", "tenant_id", in.TenantID, "path", decision.Path, "error", err)
	}
}

// egressGateDatasetIDs splits a shadow's comma-separated dataset list.
func egressGateDatasetIDs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// chatEgressGateInput builds the gate input for a chat completion. A chat shadow
// that cannot be read is binding-unavailable, not "no context". The configured
// chat LLM is the actual target; a policy model alias is used as a fallback
// only when no LLM is configured.
func (s *Service) chatEgressGateInput(ctx context.Context, tenantID, actorID, chatID, requestID, alias string) EgressGateInput {
	in := EgressGateInput{
		Path: "chat", TenantID: tenantID, ActorID: actorID, RequestID: requestID,
		TargetAlias: alias,
	}
	shadow, err := s.Store.GetChatShadow(ctx, tenantID, chatID, false)
	if err != nil || shadow == nil {
		in.BindingUnavailable = true
		in.ContextClaimed = true
		return in
	}
	in.DatasetIDs = egressGateDatasetIDs(shadow.DatasetIDs)
	if strings.TrimSpace(shadow.ConfigJSON) != "" {
		var cfg map[string]any
		if json.Unmarshal([]byte(shadow.ConfigJSON), &cfg) == nil {
			in.TargetModel = stringFromAny(cfg["llm_id"])
			if strings.TrimSpace(in.TargetModel) == "" {
				if authoring, ok := cfg["authoring"].(map[string]any); ok {
					in.TargetModel = stringFromAny(authoring["llm_id"])
				}
			}
		}
	}
	return in
}

// collectionEgressDatasetIDs extracts dataset and retrieval references anywhere
// in a canvas DSL. It walks recursively so intermediate/subflow nodes cannot
// smuggle a dataset past the gate.
func collectionEgressDatasetIDs(v any, out *[]string) {
	switch typed := v.(type) {
	case map[string]any:
		for key, value := range typed {
			lower := strings.ToLower(key)
			switch lower {
			case "kb_ids", "dataset_ids", "kb_id", "dataset_id":
				*out = append(*out, agentStringList(value)...)
			default:
				collectionEgressDatasetIDs(value, out)
			}
		}
	case []any:
		for _, item := range typed {
			collectionEgressDatasetIDs(item, out)
		}
	}
}

// collectionEgressModelIDs extracts LLM references anywhere in a canvas DSL.
func collectionEgressModelIDs(v any, out *[]string) {
	switch typed := v.(type) {
	case map[string]any:
		for key, value := range typed {
			lower := strings.ToLower(key)
			switch lower {
			case "llm_id", "llm_model", "model_id":
				if s := strings.TrimSpace(stringFromAny(value)); s != "" {
					*out = append(*out, s)
				}
			default:
				collectionEgressModelIDs(value, out)
			}
		}
	case []any:
		for _, item := range typed {
			collectionEgressModelIDs(item, out)
		}
	}
}

func trimmedUniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// agentEgressGateModels resolves the canvas models to a single gate input. If
// several models are configured, every one must be local for the gate to treat
// the call as local; any external target means the external branch applies.
func (s *Service) enforceAgentEgressGate(ctx context.Context, tenantID, actorID, agentID, requestID string) error {
	live, err := s.RAGFlow.GetAgent(ctx, agentID)
	if err != nil || live == nil {
		return s.EnforceEgressGate(ctx, EgressGateInput{
			Path: "agent", TenantID: tenantID, ActorID: actorID, RequestID: requestID,
			ContextClaimed: true, BindingUnavailable: true,
		})
	}
	var datasetIDs, modelIDs []string
	collectionEgressDatasetIDs(map[string]any(live.Dsl), &datasetIDs)
	collectionEgressModelIDs(map[string]any(live.Dsl), &modelIDs)
	datasetIDs = trimmedUniqueStrings(datasetIDs)
	modelIDs = trimmedUniqueStrings(modelIDs)
	if len(datasetIDs) > 0 {
		if err := s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, datasetIDs); err != nil {
			return err
		}
	}
	if err := s.EnforceRetrievalControls(ctx, tenantID, datasetIDs); err != nil {
		return err
	}
	in := EgressGateInput{
		Path: "agent", TenantID: tenantID, ActorID: actorID, RequestID: requestID,
		DatasetIDs: datasetIDs,
	}
	// A retrieval node with no dataset id still carries knowledge context.
	if len(datasetIDs) == 0 && agentDslHasRetrieval(live.Dsl) {
		in.ContextClaimed = true
	}
	if len(modelIDs) == 0 {
		return s.EnforceEgressGate(ctx, in)
	}
	// Resolve each model and let one shared decision aggregate. Every target
	// must be local for the local branch; otherwise use the first non-local
	// model as the reported target.
	for _, modelID := range modelIDs {
		class, _, providerID, _ := s.resolveEgressGateClass(ctx, EgressGateInput{
			TenantID: tenantID, TargetModel: modelID,
		})
		if in.TargetModel == "" {
			in.TargetModel = modelID
			in.ProviderID = providerID
		}
		if class != model.EgressClassLocal {
			in.TargetModel = modelID
			in.ProviderID = providerID
			break
		}
	}
	// If all models were local, ProviderID points at a local provider; if the
	// loop found a non-local, it points at that provider or empty.
	return s.EnforceEgressGate(ctx, in)
}

func agentDslHasRetrieval(dsl map[string]any) bool {
	var has bool
	var walk func(any)
	walk = func(v any) {
		switch typed := v.(type) {
		case map[string]any:
			if comp := strings.ToLower(strings.TrimSpace(stringFromAny(typed["component_name"]))); comp == "retrieval" || comp == "kb" {
				has = true
			}
			for _, value := range typed {
				walk(value)
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(map[string]any(dsl))
	return has
}

// searchAppEgressGateInput reads the live search app config to discover its
// model references. A search app with no model-bearing configuration performs
// retrieval only; no model provider call is made, so the gate is not applicable.
func (s *Service) enforceSearchAppEgressGate(ctx context.Context, tenantID, actorID, searchAppID, requestID string, datasetIDs []string) error {
	if len(datasetIDs) == 0 {
		return s.EnforceEgressGate(ctx, EgressGateInput{
			Path: "retrieval", TenantID: tenantID, ActorID: actorID, RequestID: requestID,
			ContextClaimed: true, BindingUnavailable: true,
		})
	}
	live, err := s.RAGFlow.GetSearchApp(ctx, searchAppID)
	if err != nil || live == nil || live.SearchConfig == nil {
		// The retrieval itself is engine-internal; without a readable config we
		// cannot prove no model call is configured, so fail closed.
		return s.EnforceEgressGate(ctx, EgressGateInput{
			Path: "retrieval", TenantID: tenantID, ActorID: actorID, RequestID: requestID,
			DatasetIDs: datasetIDs,
		})
	}
	cfg := live.SearchConfig
	hasModelSetting := false
	for _, key := range []string{"llm_id", "llm_model", "model_id", "model"} {
		if strings.TrimSpace(stringFromAny(cfg.LLMSetting[key])) != "" {
			hasModelSetting = true
			break
		}
	}
	modelBearing := cfg.Summary || strings.TrimSpace(cfg.ChatID) != "" || hasModelSetting || strings.TrimSpace(cfg.RerankID) != ""
	if !modelBearing {
		return nil
	}
	in := EgressGateInput{
		Path: "retrieval", TenantID: tenantID, ActorID: actorID, RequestID: requestID,
		DatasetIDs: datasetIDs,
	}
	for _, key := range []string{"llm_id", "model_id", "model"} {
		if v := strings.TrimSpace(stringFromAny(cfg.LLMSetting[key])); v != "" {
			in.TargetModel = v
			break
		}
	}
	if in.TargetModel == "" && strings.TrimSpace(cfg.ChatID) != "" {
		chat, cerr := s.Store.GetChatShadow(ctx, tenantID, strings.TrimSpace(cfg.ChatID), true)
		if cerr == nil && chat != nil && strings.TrimSpace(chat.ConfigJSON) != "" {
			var chatCfg map[string]any
			if json.Unmarshal([]byte(chat.ConfigJSON), &chatCfg) == nil {
				in.TargetModel = stringFromAny(chatCfg["llm_id"])
			}
		}
	}
	return s.EnforceEgressGate(ctx, in)
}
