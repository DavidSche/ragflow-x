package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// Grading-driven routing (doc/develop/419 row 11, G8 in doc/412).
//
// Before this file, a question's model and retrieval depth were whatever the
// engine's chat configuration said: the sensitivity level of a dataset was read
// by the retrieval pushdown and by the answer redaction, but nothing turned "this
// dataset is confidential" into "answer with this model, retrieve this deep".
//
// The chain is deliberately one lookup and one cap:
//
//	dataset sensitivity (fail-closed) → one policy row (tenant, sensitivity)
//	  → model alias the gateway resolves + depth caps clamped onto the request
//
// Three properties this file refuses to give up, each because the alternative is
// a silent lie:
//
//   - no rule is not "routed to the default". The evidence records
//     `no_policy_for_sensitivity` with the level that was looked up, so a reader
//     can tell "nobody configured this level" from "this level routes to the
//     default model".
//   - the depth caps only *tighten*. A rule can raise the similarity floor or
//     lower top_k/top_n; it can never widen a retrieval the engine would have
//     done. Widening a confidential query's recall is the one direction no
//     grading policy should be able to move in.
//   - an egress refusal is a refusal, not a degradation. If a level's rule names
//     a model alias whose provider is external while the level is restricted or
//     above, the request is answered with `egress_blocked` rather than sent.

// SensitivityRoutingEvidence is the persisted answer to "how did the grading
// decide this answer's model and depth?" — the readable half of the row's
// judging criterion. It is written to the authorization projection beside the
// retrieval pushdown evidence, and returned to the caller with the answer.
type SensitivityRoutingEvidence struct {
	Policy      string `json:"policy_version"`
	Sensitivity string `json:"sensitivity"`
	// Rank is the numeric position of Sensitivity on the fail-closed scale. It is
	// recorded so a reader does not have to re-derive the ordering.
	Rank int `json:"rank"`
	// ModelAlias is the model the rule names; empty when the rule left the model
	// alone or when no rule applied.
	ModelAlias string `json:"model_alias,omitempty"`
	// TopK / TopN / MinSimilarityThreshold are the caps that were actually applied
	// to the request (0 when none was).
	TopK                   int     `json:"top_k,omitempty"`
	TopN                   int     `json:"top_n,omitempty"`
	MinSimilarityThreshold float64 `json:"min_similarity_threshold,omitempty"`
	// EgressClass is the egress class of the provider the alias resolved to, when
	// one was resolved. Empty when the model was not changed or could not be.
	EgressClass string `json:"egress_class,omitempty"`
	// Degraded is true when the routing could not be computed as intended (lookup
	// failure), false otherwise. It is distinct from a `no_policy` reason: the
	// latter is a clean answer, not a failure.
	Degraded bool `json:"degraded"`
	// Reason is the closed-set sentence a caller reads.
	Reason string `json:"reason"`
}

// routingEvidenceJSON serializes evidence for the projection column.
func routingEvidenceJSON(evidence *SensitivityRoutingEvidence) string {
	if evidence == nil {
		return ""
	}
	data, err := json.Marshal(evidence)
	if err != nil {
		return ""
	}
	return string(data)
}

// routingPolicyInputHashInputs appends the routing keys to the projection policy
// input so audit recomputation covers the routing layer, exactly like the
// pushdown half does.
func routingPolicyInputHashInputs(policyInput map[string]string, evidence *SensitivityRoutingEvidence) {
	if evidence == nil {
		return
	}
	policyInput["routing_policy_version"] = evidence.Policy
	policyInput["routing_sensitivity"] = evidence.Sensitivity
	policyInput["routing_reason"] = evidence.Reason
}

// sensitivityRoutingPolicyInput is the write shape of a rule. Pointers are used
// only where "not sent" must be distinguishable from "sent as zero": a rule that
// clears its caps must be able to say 0 on purpose.
type SensitivityRoutingPolicyInput struct {
	Sensitivity            string  `json:"sensitivity"`
	ModelAlias             string  `json:"model_alias"`
	MaxTopK                int     `json:"max_top_k"`
	MaxTopN                int     `json:"max_top_n"`
	MinSimilarityThreshold float64 `json:"min_similarity_threshold"`
	Enabled                *bool   `json:"enabled,omitempty"`
}

// validSensitivityLevels is the closed set a rule may name: the canonical five
// levels from CanonicalSensitivityRank (doc/develop/434 F3-01/F3-04). A rule for
// a level the reader cannot map is rejected at write time.
var validSensitivityLevels = map[string]bool{
	model.SensitivityPublic:       true,
	model.SensitivityInternal:     true,
	model.SensitivityRestricted:   true,
	model.SensitivityConfidential: true,
	model.SensitivityTopSecret:    true,
}

// ValidateSensitivityRoutingPolicyInput refuses a rule that cannot mean what it
// says. It returns the field-level reason so the panel can point at the knob.
func ValidateSensitivityRoutingPolicyInput(in SensitivityRoutingPolicyInput) error {
	level := strings.ToLower(strings.TrimSpace(in.Sensitivity))
	if !validSensitivityLevels[level] {
		return httperr.BadRequest(httperr.CodeSensitivityRoutingPolicyInvalid,
			"sensitivity must be one of public, internal, restricted, confidential, top_secret")
	}
	if in.MaxTopK < 0 || in.MaxTopN < 0 {
		return httperr.BadRequest(httperr.CodeSensitivityRoutingPolicyInvalid,
			"max_top_k and max_top_n cannot be negative")
	}
	if in.MinSimilarityThreshold < 0 || in.MinSimilarityThreshold > 1 {
		return httperr.BadRequest(httperr.CodeSensitivityRoutingPolicyInvalid,
			"min_similarity_threshold must be between 0 and 1")
	}
	if strings.TrimSpace(in.ModelAlias) != "" && len(in.ModelAlias) > 128 {
		return httperr.BadRequest(httperr.CodeSensitivityRoutingPolicyInvalid,
			"model_alias is longer than 128 characters")
	}
	return nil
}

// SaveSensitivityRoutingPolicy writes one rule for the tenant. A missing
// `enabled` means enabled — a rule somebody just wrote is meant to run.
func (s *Service) SaveSensitivityRoutingPolicy(ctx context.Context, tenantID, userID string, in SensitivityRoutingPolicyInput) (*model.SensitivityRoutingPolicy, error) {
	if err := ValidateSensitivityRoutingPolicyInput(in); err != nil {
		return nil, err
	}
	level := strings.ToLower(strings.TrimSpace(in.Sensitivity))
	existing, err := s.Store.GetSensitivityRoutingPolicy(ctx, tenantID, level)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	row := &model.SensitivityRoutingPolicy{
		ID:                     id.New(),
		TenantID:               tenantID,
		Sensitivity:            level,
		ModelAlias:             strings.TrimSpace(in.ModelAlias),
		MaxTopK:                in.MaxTopK,
		MaxTopN:                in.MaxTopN,
		MinSimilarityThreshold: in.MinSimilarityThreshold,
		Enabled:                in.Enabled == nil || *in.Enabled,
		CreatedBy:              userID,
		CreatedAt:              now,
		UpdatedAt:              now,
	}
	if existing != nil {
		row.ID = existing.ID
		row.CreatedAt = existing.CreatedAt
		row.CreatedBy = existing.CreatedBy
	}
	if err := s.Store.UpsertSensitivityRoutingPolicy(ctx, row); err != nil {
		return nil, err
	}
	// Re-read: the stored row is the truth (GORM may have swapped a zero bool in
	// on the way through). Returning the in-memory copy would let the panel show
	// "enabled" for a rule the database has switched off.
	stored, err := s.Store.GetSensitivityRoutingPolicy(ctx, tenantID, level)
	if err != nil {
		return nil, err
	}
	if stored != nil {
		return stored, nil
	}
	return row, nil
}

// ListSensitivityRoutingPolicies returns the tenant's rules ordered
// public → top_secret.
func (s *Service) ListSensitivityRoutingPolicies(ctx context.Context, tenantID string) ([]model.SensitivityRoutingPolicy, error) {
	return s.Store.ListSensitivityRoutingPolicies(ctx, tenantID)
}

// DeleteSensitivityRoutingPolicy removes one rule. A rule that does not exist is
// a 404 for the same reason the freshness policy delete is: the caller pressed a
// button on a row that is gone.
func (s *Service) DeleteSensitivityRoutingPolicy(ctx context.Context, tenantID, sensitivity string) error {
	level := strings.ToLower(strings.TrimSpace(sensitivity))
	removed, err := s.Store.DeleteSensitivityRoutingPolicy(ctx, tenantID, level)
	if err != nil {
		return err
	}
	if !removed {
		return httperr.NotFound("sensitivity routing policy not found")
	}
	return nil
}

// sensitivityOfDatasets returns the strictest sensitivity level among a set of
// datasets, using the same fail-closed scale as normalizeSensitivity. A dataset
// that does not resolve, or an empty id list, is treated as internal — the same
// default the answer projection uses for an unknown dataset.
func (s *Service) sensitivityOfDatasets(ctx context.Context, tenantID string, datasetIDs []string) (level string, rank int) {
	strictest := -1
	level = model.SensitivityInternal
	for _, datasetID := range datasetIDs {
		if strings.TrimSpace(datasetID) == "" {
			continue
		}
		ds, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
		candidate, candidateRank := model.SensitivityTopSecret, 4
		if err == nil && ds != nil {
			if r, ok := model.CanonicalSensitivityRank(ds.Sensitivity); ok {
				candidate = strings.ToLower(strings.TrimSpace(ds.Sensitivity))
				candidateRank = r
			}
		}
		if candidateRank > strictest {
			strictest = candidateRank
			level = candidate
		}
	}
	if strictest < 0 {
		return model.SensitivityInternal, 1
	}
	return level, strictest
}

// applySensitivityRouting is the decision chain. It returns the evidence for
// anything it did, or nil when there was nothing to decide about (no datasets).
//
// The request is modified in place: the model alias (when the chat request body
// carries one; the engine resolves an empty alias with its own configured model)
// and the depth caps clamped onto the request's top_k/top_n/similarity fields.
func (s *Service) applySensitivityRouting(ctx context.Context, tenantID string, datasetIDs []string, req *ragflow.CompletionRequest) *SensitivityRoutingEvidence {
	if len(datasetIDs) == 0 {
		return &SensitivityRoutingEvidence{
			Policy: model.SensitivityRoutingPolicyVersion, Reason: model.RoutingReasonNoDatasets, Degraded: false,
		}
	}
	level, rank := s.sensitivityOfDatasets(ctx, tenantID, datasetIDs)
	evidence := &SensitivityRoutingEvidence{
		Policy:      model.SensitivityRoutingPolicyVersion,
		Sensitivity: level,
		Rank:        rank,
	}
	policy, err := s.Store.GetSensitivityRoutingPolicy(ctx, tenantID, level)
	if err != nil {
		evidence.Degraded = true
		evidence.Reason = model.RoutingReasonPolicyLookupFailed
		return evidence
	}
	if policy == nil && level == model.SensitivityTopSecret {
		// A stored row whose sensitivity is not a canonical level is evaluated as
		// top_secret (doc/develop/434 F3-02), so it participates in routing for the
		// strictest canonical level instead of silently disappearing.
		rows, listErr := s.Store.ListSensitivityRoutingPolicies(ctx, tenantID)
		if listErr != nil {
			evidence.Degraded = true
			evidence.Reason = model.RoutingReasonPolicyLookupFailed
			return evidence
		}
		for i := range rows {
			if _, ok := model.CanonicalSensitivityRank(rows[i].Sensitivity); !ok {
				policy = &rows[i]
				break
			}
		}
	}
	if policy == nil {
		evidence.Reason = model.RoutingReasonNoPolicy
		return evidence
	}
	if !policy.Enabled {
		evidence.Reason = model.RoutingReasonPolicyDisabled
		return evidence
	}
	evidence.Reason = model.RoutingReasonRoutedBySensitivity

	// Egress check before anything is modified: a level at or above restricted
	// must not leave the deployment. An alias that resolves to a provider whose
	// egress class is not explicitly `local` is refused outright.
	if rank >= model.SensitivityRank(model.SensitivityRestricted) && strings.TrimSpace(policy.ModelAlias) != "" {
		if egress, ok := s.resolveAliasEgressClass(ctx, tenantID, policy.ModelAlias); ok {
			evidence.EgressClass = egress
			if egress != model.EgressClassLocal {
				evidence.Reason = model.RoutingReasonEgressBlocked
				evidence.Degraded = false
				return evidence
			}
		}
	} else if strings.TrimSpace(policy.ModelAlias) != "" {
		if egress, ok := s.resolveAliasEgressClass(ctx, tenantID, policy.ModelAlias); ok {
			evidence.EgressClass = egress
		}
	}

	// Depth caps only tighten. A cap of 0 means "no cap on this field".
	if policy.MaxTopK > 0 && (req.TopK == 0 || policy.MaxTopK < req.TopK) {
		req.TopK = policy.MaxTopK
		evidence.TopK = policy.MaxTopK
	}
	if policy.MaxTopN > 0 && (req.TopN == 0 || policy.MaxTopN < req.TopN) {
		req.TopN = policy.MaxTopN
		evidence.TopN = policy.MaxTopN
	}
	if policy.MinSimilarityThreshold > 0 && policy.MinSimilarityThreshold > req.SimilarityThreshold {
		req.SimilarityThreshold = policy.MinSimilarityThreshold
		evidence.MinSimilarityThreshold = policy.MinSimilarityThreshold
	}
	if evidence.TopK > 0 || evidence.TopN > 0 || evidence.MinSimilarityThreshold > 0 {
		evidence.Reason = model.RoutingReasonCapApplied
	}
	// The model alias, when the rule names one, is carried on the evidence; the
	// engine-side swap itself is applied by the caller because the request body
	// shape differs between the chat and search endpoints.
	if strings.TrimSpace(policy.ModelAlias) != "" {
		evidence.ModelAlias = strings.TrimSpace(policy.ModelAlias)
	}
	return evidence
}

// resolveAliasEgressClass walks model alias → route → provider and returns the
// provider's egress class (normalized fail-closed). The boolean is false when
// the alias does not resolve to an enabled route/provider — then there is no
// egress to judge, and the caller treats the rule as inapplicable rather than
// blocking a request over a stale alias.
func (s *Service) resolveAliasEgressClass(ctx context.Context, tenantID, alias string) (string, bool) {
	routes, err := s.Store.ListModelRoutes(ctx, tenantID)
	if err != nil {
		return "", false
	}
	for i := range routes {
		if !routes[i].Enabled || routes[i].ModelAlias != alias {
			continue
		}
		provider, err := s.Store.GetModelProvider(ctx, tenantID, routes[i].ProviderID)
		if err != nil || provider == nil || !provider.Enabled {
			return "", false
		}
		return model.NormalizeEgressClass(provider.EgressClass), true
	}
	return "", false
}

// RoutingRefusalError turns an `egress_blocked` evidence into the HTTP refusal
// a caller sees. It is a separate helper because the refusal is the one branch
// of this chain that stops a request rather than degrading it.
func RoutingRefusalError(evidence *SensitivityRoutingEvidence) error {
	if evidence == nil || evidence.Reason != model.RoutingReasonEgressBlocked {
		return nil
	}
	// A 403 with its own code, not the 41199 validation code: "your rule is
	// malformed" and "this request must not leave the deployment" are different
	// answers and the client acts on them differently (fix the rule vs. pick a
	// local model). The number lives in the gateway band 422xx beside the other
	// routing refusals, as a literal like its neighbours.
	return httperr.New(403, 42262,
		fmt.Sprintf("sensitivity %s cannot be routed to an external model (alias %q)",
			evidence.Sensitivity, evidence.ModelAlias))
}

// applyChatSensitivityRouting resolves the chat assistant's datasets and applies
// the grading rule to the request. It mirrors applyChatPushdownForChat: the
// evidence rides into the answer projection regardless of whether a rule applied.
func (s *Service) applyChatSensitivityRouting(ctx context.Context, tenantID, chatID string, req *ragflow.CompletionRequest) *SensitivityRoutingEvidence {
	shadow, err := s.Store.GetChatShadow(ctx, tenantID, chatID, false)
	if err != nil || shadow == nil {
		return &SensitivityRoutingEvidence{
			Policy: model.SensitivityRoutingPolicyVersion, Reason: model.RoutingReasonNoDatasets, Degraded: true,
		}
	}
	var datasetIDs []string
	if strings.TrimSpace(shadow.DatasetIDs) != "" {
		datasetIDs = strings.Split(shadow.DatasetIDs, ",")
	}
	return s.applySensitivityRouting(ctx, tenantID, datasetIDs, req)
}

// attachRoutingNote adds the routing evidence to a completion response body as
// `x_ragflow_routing`, next to the answer's other OpenAI-compatible fields. A
// response that cannot be parsed as a JSON object is returned unchanged — the
// note is additive, never a reason to fail an answer that already succeeded.
func attachRoutingNote(body []byte, routing *SensitivityRoutingEvidence) []byte {
	if routing == nil || len(body) == 0 {
		return body
	}
	var obj map[string]interface{}
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body
	}
	obj["x_ragflow_routing"] = routing
	merged, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return merged
}

// streamRoutingComment renders the routing evidence as an SSE comment frame. A
// comment (`: ...`) is ignored by every SSE parser and is the one place a
// stream can carry a note without changing the event grammar the OpenAI-shaped
// passthrough already commits to.
func streamRoutingComment(routing *SensitivityRoutingEvidence) string {
	if routing == nil {
		return ""
	}
	raw, err := json.Marshal(routing)
	if err != nil {
		return ""
	}
	return ": x_ragflow_routing " + string(raw) + "\n\n"
}
