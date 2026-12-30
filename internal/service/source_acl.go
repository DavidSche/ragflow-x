package service

// ScenarioID: SC-306-P1A
//
// doc/306 §11.8 (P1a): the ACL fast channel.
//
// The problem this file solves is not "read the ACL". It is "a tightening must be
// able to block a retrieval *before* the new content revision is published".
// A permission removal that waits for parse/evaluate/publish is a permission
// removal that is late by exactly the length of the pipeline, which is why the
// projection is its own table and `acl_update` never creates a revision.
//
// Two invariants are structural rather than configurable:
//
//   - `inherit` fails closed. If the source ACL cannot be read, we cannot prove
//     the caller may read the document, and "cannot prove" is "no". There is no
//     client switch to turn this off; a switch is how an operator disables
//     security by accident during an incident.
//   - A projection only *narrows* the dataset answer. An allow list can never
//     grant a principal who is not a member of the dataset, and `public` still
//     requires the tenant/dataset check to have happened upstream.
//
// Reading fails open with `degraded=true`, matching the active-version guard: a
// retrieval must not die because governance state is unreadable. The difference
// is that a degraded ACL read is *reported*, not silently ignored — the same
// filter struct carries it to the audit row and the panel.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// ACLPolicyInput is the per-binding contract. `Reason` is mandatory whenever the
// mode changes: `restricted` is an explicit downgrade with a risk owner, and an
// audit row that says "changed" without saying "why" is not an audit row.
type ACLPolicyInput struct {
	Mode            string `json:"mode" binding:"required"`
	MaxStaleSeconds int    `json:"max_stale_seconds"`
	PublicEvidence  string `json:"public_evidence"`
	Reason          string `json:"reason"`
}

// ACLProjectionInput writes the fast channel for one engine document.
type ACLProjectionInput struct {
	Mode string `json:"mode" binding:"required"`
	// Allow/Deny are optional; empty allow under `inherit` means "nobody" (see
	// aclDecision.allows), and `*` is the documented all-principals marker.
	AllowPrincipals    []string   `json:"allow_principals"`
	DenyPrincipals     []string   `json:"deny_principals"`
	ACLHash            string     `json:"acl_hash"`
	ACLSourceUpdatedAt *time.Time `json:"acl_source_updated_at"`
	ACLStatus          string     `json:"acl_status"`
	PublicEvidence     string     `json:"public_evidence"`
	LogicalDocumentID  string     `json:"logical_document_id"`
	Reason             string     `json:"reason"`
}

// ACLProjectionRefreshInput re-stamps the observation clock after a read that
// found nothing new. Every field has a default, because "I looked again and it is
// still active" is a complete observation — but it is still a payload, not a
// query string: a write whose only input lives in the URL cannot be typed by a
// generated client, which is what doc/310 §22 asks a contract for.
type ACLProjectionRefreshInput struct {
	ACLStatus string `json:"acl_status"`
}

const aclDefaultMaxStaleSeconds = 86400

// GetConnectorACLPolicy returns the stored policy or the effective default. A
// missing row is *not* an error: it means the binding never promised an ACL, and
// the honest reading of that is `restricted` — the behaviour the product already
// has (dataset members only).
func (s *Service) GetConnectorACLPolicy(ctx context.Context, tenantID, connectorID string, actorIDs ...string) (*model.ConnectorACLPolicy, error) {
	connector, err := s.Store.GetConnector(ctx, tenantID, connectorID)
	if err != nil {
		return nil, err
	}
	if connector == nil {
		return nil, httperr.NotFound("connector not found")
	}
	if err := s.enforceConnectorReadableByActor(ctx, connector, actorIDs...); err != nil {
		return nil, err
	}
	stored, err := s.Store.GetConnectorACLPolicy(ctx, tenantID, connectorID)
	if err != nil {
		return nil, err
	}
	if stored != nil {
		return stored, nil
	}
	return &model.ConnectorACLPolicy{
		TenantID: tenantID, ConnectorID: connectorID,
		Mode: model.ACLModeRestricted, MaxStaleSeconds: aclDefaultMaxStaleSeconds,
		PolicyVersion: 0,
	}, nil
}

// PutConnectorACLPolicy validates and stores the policy.
func (s *Service) PutConnectorACLPolicy(
	ctx context.Context, tenantID, userID, connectorID string, input ACLPolicyInput,
) (*model.ConnectorACLPolicy, error) {
	connector, err := s.Store.GetConnector(ctx, tenantID, connectorID)
	if err != nil {
		return nil, err
	}
	if connector == nil {
		return nil, httperr.NotFound("connector not found")
	}
	mode := strings.ToLower(strings.TrimSpace(input.Mode))
	if !model.IsACLMode(mode) {
		return nil, httperr.BadRequest(40090, "mode must be inherit, public or restricted")
	}
	evidence := strings.TrimSpace(input.PublicEvidence)
	if mode == model.ACLModePublic && evidence == "" {
		// doc/306 §11.8: `public` requires evidence. Without it, "public" is a
		// permission grant with no fact behind it, and the next reader cannot tell
		// it apart from a typo.
		return nil, httperr.BadRequest(40090, "mode=public requires public_evidence")
	}
	if len(evidence) > 256 {
		return nil, httperr.BadRequest(40090, "public_evidence must be at most 256 characters")
	}
	if mode != model.ACLModePublic {
		evidence = ""
	}
	maxStale := input.MaxStaleSeconds
	if maxStale <= 0 {
		maxStale = aclDefaultMaxStaleSeconds
	}
	if maxStale > 30*24*3600 {
		return nil, httperr.BadRequest(40090, "max_stale_seconds must be at most 30 days")
	}
	reason := strings.TrimSpace(input.Reason)
	current, err := s.Store.GetConnectorACLPolicy(ctx, tenantID, connectorID)
	if err != nil {
		return nil, err
	}
	if (current == nil || current.EffectiveMode() != mode) && (reason == "" || len(reason) > 512) {
		return nil, httperr.BadRequest(40090, "reason (1-512 characters) is required when the ACL mode changes")
	}
	now := time.Now().UTC()
	row := &model.ConnectorACLPolicy{
		ID: id.New(), TenantID: tenantID, ConnectorID: connectorID,
		Mode: mode, MaxStaleSeconds: maxStale, PublicEvidence: evidence,
		PolicyVersion: 1, UpdatedBy: userID, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.UpsertConnectorACLPolicy(ctx, row); err != nil {
		return nil, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "connector_acl_policy.update", "connector", connectorID, map[string]interface{}{
		"mode": mode, "max_stale_seconds": maxStale, "public_evidence": evidence, "reason": reason,
	}); err != nil {
		return nil, err
	}
	stored, err := s.Store.GetConnectorACLPolicy(ctx, tenantID, connectorID)
	if err != nil {
		return nil, err
	}
	if stored != nil {
		return stored, nil
	}
	return row, nil
}

// ListSourceACLProjections is the dataset read the panel uses.
func (s *Service) ListSourceACLProjections(ctx context.Context, tenantID, datasetID string, actorIDs ...string) ([]model.SourceACLProjection, error) {
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), dataset.ID); err != nil {
		return nil, err
	}
	rows, err := s.Store.ListSourceACLProjections(ctx, tenantID, dataset.ID)
	if err != nil {
		return nil, err
	}
	for index := range rows {
		rows[index] = decodeACLPrincipals(rows[index])
	}
	return rows, nil
}

// PutSourceACLProjection writes a projection. The four timestamps are stamped
// here, in the order the spec requires, and an out-of-order source time is a 400
// rather than something to "fix" silently: an observation older than the source
// modification is a clock or a source-adapter bug, and storing it would make the
// staleness clock lie in the safe-looking direction.
func (s *Service) PutSourceACLProjection(
	ctx context.Context, tenantID, userID, datasetID, ragflowDocumentID string, input ACLProjectionInput,
) (*model.SourceACLProjection, error) {
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	ragflowDocumentID = strings.TrimSpace(ragflowDocumentID)
	if ragflowDocumentID == "" {
		return nil, httperr.BadRequest(40090, "ragflow_document_id is required")
	}
	mode := strings.ToLower(strings.TrimSpace(input.Mode))
	if !model.IsACLMode(mode) {
		return nil, httperr.BadRequest(40090, "mode must be inherit, public or restricted")
	}
	status := strings.ToLower(strings.TrimSpace(input.ACLStatus))
	if status == "" {
		status = model.ACLStatusActive
	}
	if !isACLStatus(status) {
		return nil, httperr.BadRequest(40090, "acl_status must be active, outdated, unavailable or failed")
	}
	if mode == model.ACLModePublic && strings.TrimSpace(input.PublicEvidence) == "" {
		return nil, httperr.BadRequest(40090, "mode=public requires public_evidence")
	}
	if input.ACLSourceUpdatedAt != nil && input.ACLSourceUpdatedAt.After(time.Now().UTC()) {
		return nil, httperr.BadRequest(40090, "acl_source_updated_at cannot be in the future")
	}
	logicalDocumentID := strings.TrimSpace(input.LogicalDocumentID)
	if logicalDocumentID != "" {
		logical, logicalErr := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID)
		if logicalErr != nil {
			return nil, logicalErr
		}
		if logical.DatasetID != dataset.ID {
			return nil, httperr.BadRequest(40090, "logical_document_id must belong to the same dataset")
		}
	}
	now := time.Now().UTC()
	// The projection records the connector ACL policy generation it was
	// observed under. Passthrough eligibility requires this generation to equal
	// the declared connector policy generation, so a manual or source-driven
	// projection write must stamp the current generation; otherwise a freshly
	// written projection can never prove dataset-only isolation. A later policy
	// edit bumps the policy generation and leaves old projections fail-closed
	// until they are rewritten. When several connectors feed one dataset the
	// highest generation wins: the check compares for equality, so a mismatch
	// degrades to refusal rather than accepting a stale projection.
	policyVersion := 0
	policies, err := s.Store.ListConnectorACLPolicyByDataset(ctx, tenantID, []string{dataset.ID})
	if err != nil {
		return nil, err
	}
	for i := range policies {
		if policies[i].PolicyVersion > policyVersion {
			policyVersion = policies[i].PolicyVersion
		}
	}
	allowJSON, denyJSON, err := encodeACLPrincipals(input.AllowPrincipals, input.DenyPrincipals)
	if err != nil {
		return nil, err
	}
	row := &model.SourceACLProjection{
		ID: id.New(), TenantID: tenantID, DatasetID: dataset.ID,
		RAGFlowDocumentID: ragflowDocumentID, LogicalDocumentID: logicalDocumentID,
		ACLHash: strings.TrimSpace(input.ACLHash), Mode: mode,
		AllowPrincipalsJSON: allowJSON, DenyPrincipalsJSON: denyJSON,
		ACLSourceUpdatedAt: utcOrNil(input.ACLSourceUpdatedAt),
		ACLObservedAt:      now, ACLProjectedAt: now, ACLEffectiveAt: now,
		ACLStatus: status, PublicEvidence: strings.TrimSpace(input.PublicEvidence),
		PolicyVersion: policyVersion, Reason: strings.TrimSpace(input.Reason), UpdatedAt: now,
	}
	if err := s.Store.UpsertSourceACLProjection(ctx, row); err != nil {
		return nil, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "source_acl_projection.put", "source-acl-projection", row.ID, map[string]interface{}{
		"dataset_id": dataset.ID, "ragflow_document_id": ragflowDocumentID,
		"mode": mode, "acl_status": status,
	}); err != nil {
		return nil, err
	}
	stored, err := s.Store.GetSourceACLProjection(ctx, tenantID, dataset.ID, ragflowDocumentID)
	if err != nil || stored == nil {
		safe := decodeACLPrincipals(*row)
		return &safe, err
	}
	safe := decodeACLPrincipals(*stored)
	return &safe, nil
}

// RefreshSourceACLProjection re-stamps the observation clock after a successful
// read that found no change. doc/306 §11.8: staleness is measured from the last
// *successful observation*, so an ACL that never changes still needs its clock
// refreshed — otherwise a healthy document is judged stale forever.
func (s *Service) RefreshSourceACLProjection(
	ctx context.Context, tenantID, userID, datasetID, ragflowDocumentID, status string,
) (*model.SourceACLProjection, error) {
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	existing, err := s.Store.GetSourceACLProjection(ctx, tenantID, dataset.ID, ragflowDocumentID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, httperr.NotFound("acl projection not found")
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		status = model.ACLStatusActive
	}
	if !isACLStatus(status) {
		return nil, httperr.BadRequest(40090, "acl_status must be active, outdated, unavailable or failed")
	}
	now := time.Now().UTC()
	existing.ACLObservedAt = now
	existing.ACLStatus = status
	if status == model.ACLStatusActive {
		existing.ACLEffectiveAt = now
	}
	existing.UpdatedAt = now
	if err := s.Store.UpsertSourceACLProjection(ctx, existing); err != nil {
		return nil, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "source_acl_projection.refresh", "source-acl-projection", existing.ID, map[string]interface{}{
		"dataset_id": dataset.ID, "ragflow_document_id": ragflowDocumentID, "acl_status": status,
	}); err != nil {
		return nil, err
	}
	safe := decodeACLPrincipals(*existing)
	return &safe, nil
}

func isACLStatus(status string) bool {
	for _, candidate := range model.ACLStatuses() {
		if candidate == status {
			return true
		}
	}
	return false
}

func utcOrNil(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}

// encodeACLPrincipals validates, canonicalizes and encodes both principal lists.
// The canonicalization is `model.NormalizeACLPrincipals` rather than a local sort:
// `acl_update` events hash the same snapshot, and two normalizations of one list is
// how a projection ends up permanently "not matching" the event that wrote it.
func encodeACLPrincipals(allow, deny []string) (string, string, error) {
	encode := func(values []string) (string, error) {
		for _, value := range values {
			if len(strings.TrimSpace(value)) > 128 {
				return "", httperr.BadRequest(40090, "principal ids must be at most 128 characters")
			}
		}
		cleaned := model.NormalizeACLPrincipals(values)
		if len(cleaned) > 512 {
			return "", httperr.BadRequest(40090, "at most 512 principals per projection")
		}
		encoded, err := json.Marshal(cleaned)
		if err != nil {
			return "", fmt.Errorf("encode acl principals: %w", err)
		}
		return string(encoded), nil
	}
	allowJSON, err := encode(allow)
	if err != nil {
		return "", "", err
	}
	denyJSON, err := encode(deny)
	if err != nil {
		return "", "", err
	}
	return allowJSON, denyJSON, nil
}

func decodeACLPrincipals(row model.SourceACLProjection) model.SourceACLProjection {
	row.AllowPrincipals = decodePrincipalList(row.AllowPrincipalsJSON)
	row.DenyPrincipals = decodePrincipalList(row.DenyPrincipalsJSON)
	return row
}

func decodePrincipalList(encoded string) []string {
	if strings.TrimSpace(encoded) == "" {
		return []string{}
	}
	var values []string
	if err := json.Unmarshal([]byte(encoded), &values); err != nil {
		return []string{}
	}
	if values == nil {
		return []string{}
	}
	return values
}

// --- retrieval gate -------------------------------------------------------

// datasetACLPolicyView is the strictest policy that applies to one retrieval.
type datasetACLPolicyView struct {
	Mode            string
	MaxStaleSeconds int
	PublicEvidence  string
	PolicyVersion   int
}

// aclModeRank orders the modes by how much they claim: `inherit` makes a
// per-principal promise, `public` claims the object is open, `restricted` claims
// nothing beyond membership. A dataset fed by two bindings is only as open as its
// strictest binding, so the maximum rank wins.
func aclModeRank(mode string) int {
	switch mode {
	case model.ACLModeInherit:
		return 3
	case model.ACLModePublic:
		return 2
	case model.ACLModeRestricted:
		return 1
	default:
		// An unknown mode outranks everything so it is the policy that gets selected,
		// where `allows` denies it as `acl_mode_unknown`. Ranking it 1 would let a
		// corrupt row silently behave like `restricted` — the permissive-by-membership
		// case that looks like nothing is wrong.
		return 4
	}
}

type knowledgeACLScope struct {
	policies    []datasetACLPolicyView
	projections map[string]model.SourceACLProjection
	principal   string
	now         time.Time
	// evaluated is true when at least one policy asks for more than `restricted`.
	// When nothing does, the gate is a no-op and retrieval keeps its exact previous
	// behaviour — which is what lets this ship without a data migration.
	evaluated bool
}

func (s *Service) loadKnowledgeACLScope(
	ctx context.Context, tenantID string, datasetIDs []string, principal string,
) (*knowledgeACLScope, error) {
	unique := make([]string, 0, len(datasetIDs))
	seen := make(map[string]struct{}, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		if datasetID == "" {
			continue
		}
		if _, ok := seen[datasetID]; ok {
			continue
		}
		seen[datasetID] = struct{}{}
		unique = append(unique, datasetID)
	}
	scope := &knowledgeACLScope{principal: principal, now: time.Now().UTC()}
	if len(unique) == 0 {
		return scope, nil
	}
	policies, err := s.Store.ListConnectorACLPolicyByDataset(ctx, tenantID, unique)
	if err != nil {
		return nil, fmt.Errorf("load connector acl policies: %w", err)
	}
	scope.policies = make([]datasetACLPolicyView, 0, len(policies))
	for _, policy := range policies {
		view := datasetACLPolicyView{
			Mode: policy.EffectiveMode(), MaxStaleSeconds: policy.MaxStaleSeconds,
			PublicEvidence: policy.PublicEvidence, PolicyVersion: policy.PolicyVersion,
		}
		if view.MaxStaleSeconds <= 0 {
			view.MaxStaleSeconds = aclDefaultMaxStaleSeconds
		}
		if aclModeRank(view.Mode) > 1 {
			scope.evaluated = true
		}
		scope.policies = append(scope.policies, view)
	}
	if !scope.evaluated {
		// Nothing but `restricted`: the dataset membership check the API already did
		// is the whole answer. Do not read projections for a decision that cannot
		// change.
		return scope, nil
	}
	scope.projections = make(map[string]model.SourceACLProjection, 64)
	for _, datasetID := range unique {
		rows, readErr := s.Store.ListSourceACLProjections(ctx, tenantID, datasetID)
		if readErr != nil {
			return nil, fmt.Errorf("load source acl projections: %w", readErr)
		}
		for _, row := range rows {
			scope.projections[row.RAGFlowDocumentID] = decodeACLPrincipals(row)
		}
	}
	return scope, nil
}

func (scope *knowledgeACLScope) strictestPolicy() datasetACLPolicyView {
	strictest := datasetACLPolicyView{Mode: model.ACLModeRestricted, MaxStaleSeconds: aclDefaultMaxStaleSeconds}
	rank := 0
	for _, policy := range scope.policies {
		current := aclModeRank(policy.Mode)
		if current > rank {
			strictest, rank = policy, current
		}
	}
	return strictest
}

// aclDecision is the verdict plus the machine word that explains it. The word
// matters: "dropped 4 chunks" without a reason is indistinguishable from a
// version filter, and the difference is exactly what an operator needs during an
// access incident.
type aclDecision struct {
	Allow  bool
	Reason string
}

// allows implements doc/306 §11.8's table:
//
//	inherit    active projection + allow/deny; unavailable/failed/outdated-past-stale
//	           and unknown principal all fail closed.
//	public     requires evidence on the projection; missing evidence is not public.
//	restricted dataset members only — already enforced upstream, so allowed here.
func (scope *knowledgeACLScope) allows(ragflowDocumentID string) aclDecision {
	if scope == nil || !scope.evaluated {
		return aclDecision{Allow: true}
	}
	policy := scope.strictestPolicy()
	projection, governed := scope.projections[ragflowDocumentID]
	mode := policy.Mode
	if governed && projection.Mode != "" && model.IsACLMode(mode) {
		// The projection was stamped with the binding's mode at write time. It is the
		// more specific statement, so it wins; a later policy edit is handled by the
		// next projection write (and by the policy generation in the cache key). An
		// unknown/corrupt binding mode is never overridden by an old projection: it
		// stays selected so the switch below fails closed as `acl_mode_unknown`.
		mode = projection.Mode
	}
	switch mode {
	case model.ACLModeRestricted:
		return aclDecision{Allow: true}
	case model.ACLModePublic:
		if !governed {
			return aclDecision{Allow: false, Reason: "acl_no_projection"}
		}
		if strings.TrimSpace(projection.PublicEvidence) == "" && strings.TrimSpace(policy.PublicEvidence) == "" {
			return aclDecision{Allow: false, Reason: "acl_public_without_evidence"}
		}
		if projection.ACLStatus == model.ACLStatusUnavailable || projection.ACLStatus == model.ACLStatusFailed {
			return aclDecision{Allow: false, Reason: "acl_" + projection.ACLStatus}
		}
		if projection.IsStale(scope.now, time.Duration(policy.MaxStaleSeconds)*time.Second) {
			return aclDecision{Allow: false, Reason: "acl_stale"}
		}
		return aclDecision{Allow: true}
	case model.ACLModeInherit:
		if !governed {
			// Cannot prove the caller may read this document. Fail closed.
			return aclDecision{Allow: false, Reason: "acl_no_projection"}
		}
		switch projection.ACLStatus {
		case model.ACLStatusUnavailable, model.ACLStatusFailed:
			return aclDecision{Allow: false, Reason: "acl_" + projection.ACLStatus}
		case model.ACLStatusOutdated:
			if projection.IsStale(scope.now, time.Duration(policy.MaxStaleSeconds)*time.Second) {
				return aclDecision{Allow: false, Reason: "acl_stale"}
			}
		case model.ACLStatusActive:
		default:
			return aclDecision{Allow: false, Reason: "acl_status_unknown"}
		}
		principal := strings.TrimSpace(scope.principal)
		if principal == "" {
			return aclDecision{Allow: false, Reason: "acl_principal_unknown"}
		}
		for _, denied := range projection.DenyPrincipals {
			if denied == principal || denied == "*" {
				return aclDecision{Allow: false, Reason: "acl_denied"}
			}
		}
		for _, allowed := range projection.AllowPrincipals {
			if allowed == principal || allowed == "*" {
				return aclDecision{Allow: true}
			}
		}
		// An inherit projection with an empty allow list means nobody, not
		// everybody. Guessing the friendlier reading here would turn a missing
		// adapter field into an open dataset.
		return aclDecision{Allow: false, Reason: "acl_not_allowed"}
	}
	return aclDecision{Allow: false, Reason: "acl_mode_unknown"}
}

// applyACL keeps the readable chunks and counts the ones the projection removed.
func (scope *knowledgeACLScope) applyACL(chunks []map[string]interface{}) ([]map[string]interface{}, int) {
	if scope == nil || !scope.evaluated {
		return chunks, 0
	}
	kept := make([]map[string]interface{}, 0, len(chunks))
	dropped := 0
	for _, chunk := range chunks {
		if scope.allows(valueString(chunk["document_id"])).Allow {
			kept = append(kept, chunk)
			continue
		}
		dropped++
	}
	return kept, dropped
}

// aclPolicyVersionForCacheKey is the generation a cached answer must include
// (doc/306 §8.5). Nothing in this repository caches retrieval results today, so
// this is a contract other slices read rather than a cache implementation.
func (scope *knowledgeACLScope) aclPolicyVersionForCacheKey() int {
	if scope == nil {
		return 0
	}
	version := 0
	for _, policy := range scope.policies {
		if policy.PolicyVersion > version {
			version = policy.PolicyVersion
		}
	}
	return version
}
