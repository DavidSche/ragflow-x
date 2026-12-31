package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"gorm.io/gorm"
)

// DataScopeService is the G1 unified DataScope evaluation/version/audit kernel
// frozen by doc/develop/450. It is deliberately not wired to business routes in
// this batch: RBAC owns read/write/execute, DataScope owns data visibility/use.
type DataScopeService struct {
	Store repository.Store
	Now   func() time.Time
	// Bindings verifies subject/target existence and tenant ownership. The
	// default verifies against the repository; tests may inject a double.
	Bindings DataScopeBindingVerifier
	// RelationMaxVerify caps how long a verified assistant relation (DS-32) is
	// trusted. Zero uses the 30-day default; Service.DataScope injects the
	// deployment policy.
	RelationMaxVerify time.Duration
}

const dataScopeRelationMaxVerifyDefault = 30 * 24 * time.Hour

func (s *DataScopeService) relationMaxVerify() time.Duration {
	if s.RelationMaxVerify > 0 {
		return s.RelationMaxVerify
	}
	return dataScopeRelationMaxVerifyDefault
}

func NewDataScopeService(store repository.Store) *DataScopeService {
	return &DataScopeService{Store: store, Now: time.Now, Bindings: repositoryDataScopeBindings{store: store}}
}

// DataScope returns the G1 DataScope kernel bound to this Service's store. It is
// the single entry point handlers and the approval executors use; callers never
// build their own evaluator or grant rules.
func (s *Service) DataScope() *DataScopeService {
	ds := NewDataScopeService(s.Store)
	ds.RelationMaxVerify = s.dataScopeRelationMaxVerify()
	if s.dataScopeNow != nil {
		ds.Now = s.dataScopeNow
	}
	return ds
}

func (s *DataScopeService) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *DataScopeService) bindings() DataScopeBindingVerifier {
	if s.Bindings != nil {
		return s.Bindings
	}
	return repositoryDataScopeBindings{store: s.Store}
}

// DataScopeBindingVerifier exists so the kernel's fail-closed contract can be
// tested without fabricating every upstream entity, while production still
// checks real rows and tenant ownership.
type DataScopeBindingVerifier interface {
	VerifySubject(ctx context.Context, tenantID, subjectType, subjectID string) error
	VerifyTarget(ctx context.Context, tenantID, selectorType, selectorID string) error
}

type repositoryDataScopeBindings struct{ store repository.Store }

func (v repositoryDataScopeBindings) VerifySubject(ctx context.Context, tenantID, subjectType, subjectID string) error {
	switch subjectType {
	case model.DataScopeSubjectTenant:
		if subjectID != tenantID {
			return httperr.BadRequest(40000, "tenant subject must be the current tenant")
		}
		return nil
	case model.DataScopeSubjectUser:
		u, err := v.store.GetUser(ctx, subjectID)
		if err != nil {
			return err
		}
		if u == nil || u.TenantID != tenantID {
			return httperr.BadRequest(40000, "subject user does not belong to the tenant")
		}
	case model.DataScopeSubjectTeam:
		t, err := v.store.GetTeam(ctx, tenantID, subjectID)
		if err != nil {
			return err
		}
		if t == nil {
			return httperr.BadRequest(40000, "subject team does not belong to the tenant")
		}
	case model.DataScopeSubjectRole:
		r, err := v.store.GetRole(ctx, subjectID)
		if err != nil {
			return err
		}
		if r == nil || (r.TenantID != tenantID && r.TenantID != "") {
			return httperr.BadRequest(40000, "subject role does not belong to the tenant")
		}
	default:
		return httperr.BadRequest(40000, "unknown data-scope subject type")
	}
	return nil
}

func (v repositoryDataScopeBindings) VerifyTarget(ctx context.Context, tenantID, selectorType, selectorID string) error {
	if selectorID == "" {
		return httperr.BadRequest(40000, "selector id is required")
	}
	switch selectorType {
	case model.DataScopeSelectorTenant:
		return nil
	case model.DataScopeSelectorDataset:
		d, err := v.store.GetDatasetLink(ctx, tenantID, selectorID)
		if err != nil {
			return err
		}
		if d == nil {
			return httperr.BadRequest(40000, "dataset does not belong to the tenant")
		}
	case model.DataScopeSelectorProject:
		p, err := v.store.GetProject(ctx, tenantID, selectorID)
		if err != nil {
			return err
		}
		if p == nil {
			return httperr.BadRequest(40000, "project does not belong to the tenant")
		}
	case model.DataScopeSelectorAssistant:
		// A business assistant may be a chat, a search app or an agent. All three
		// share the assistant selector namespace; an id is valid only when one of
		// the tenant's shadows owns it.
		agent, err := v.store.GetAgentShadow(ctx, tenantID, selectorID, false)
		if err != nil {
			return err
		}
		if agent != nil {
			return nil
		}
		chat, err := v.store.GetChatShadow(ctx, tenantID, selectorID, false)
		if err != nil {
			return err
		}
		if chat != nil {
			return nil
		}
		search, err := v.store.GetSearchAppShadow(ctx, tenantID, selectorID, false)
		if err != nil {
			return err
		}
		if search == nil {
			return httperr.BadRequest(40000, "assistant does not belong to the tenant")
		}
	default:
		return httperr.BadRequest(40000, "unsupported selector type")
	}
	return nil
}

// DataScopeSubjectRef is one subject principal considered by an evaluation.
type DataScopeSubjectRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type DataScopeEvaluateRequest struct {
	TenantID     string
	ActorID      string
	Subjects     []DataScopeSubjectRef
	ResourceType string
	ResourceID   string
	// Selectors carries the target's identifiers for each selector dimension,
	// e.g. {"tenant": t1, "project": p1, "dataset": d1, "assistant": a1}.
	Selectors map[string]string
	// AssistantID, when set, requires a verified, unexpired upstream relation
	// (DS-32). ObservedRelationHash, when set, must equal the stored hash.
	AssistantID          string
	ObservedRelationHash string
	RequestID            string
}

type DataScopeDecisionResult struct {
	Allowed             bool           `json:"allowed"`
	ReasonCode          string         `json:"reason_code"`
	PolicyVersion       int64          `json:"policy_version"`
	PolicySchemaVersion string         `json:"policy_schema_version"`
	MatchedAllowID      string         `json:"matched_allow_id,omitempty"`
	WinningDenyID       string         `json:"winning_deny_id,omitempty"`
	DecisionID          string         `json:"decision_id,omitempty"`
	RequestID           string         `json:"request_id"`
	Explanation         map[string]any `json:"explanation,omitempty"`
	DeniedBy            []string       `json:"denied_by,omitempty"`
	Reconstructed       bool           `json:"reconstructed,omitempty"`
	ReconstructNote     string         `json:"reconstruct_note,omitempty"`
}

// Evaluate computes deny-wins over unexpired grants. Missing state is not
// version 0: it denies with state_missing. Every decision is persisted as an
// immutable explanation row.
func (s *DataScopeService) Evaluate(ctx context.Context, req DataScopeEvaluateRequest) (*DataScopeDecisionResult, error) {
	now := s.now()
	if req.RequestID == "" {
		req.RequestID = id.New()
	}
	decision, err := s.evaluate(ctx, req, now)
	if err != nil {
		return nil, err
	}
	return s.persistDecision(ctx, req, decision, now)
}

// previewDecision computes the same allow/deny outcome as Evaluate without
// persisting an explanation row. It exists for projection hashing (C-13): the
// authorization projection must capture the DataScope policy generation and the
// decision summary it depended on without minting a second decision row for a
// request that was already evaluated.
func (s *DataScopeService) previewDecision(ctx context.Context, req DataScopeEvaluateRequest) (*DataScopeDecisionResult, error) {
	return s.evaluate(ctx, req, s.now())
}

type dataScopeGrantCandidate struct {
	Grant  model.DataScopeGrant `json:"grant"`
	Status string               `json:"status"`
}

type dataScopeGrantOutcome struct {
	candidates        []dataScopeGrantCandidate
	denies            []model.DataScopeGrant
	allows            []model.DataScopeGrant
	expiredSeen       bool
	reviewOverdueSeen bool
}

// evaluateDataScopeGrantFacts applies deny-wins over the supplied grant facts.
// It is shared by live evaluation and DS-31 audit reconstruction so both can
// never drift into different selector/subject/expiry semantics.
func evaluateDataScopeGrantFacts(req DataScopeEvaluateRequest, grants []model.DataScopeGrant, now time.Time) dataScopeGrantOutcome {
	out := dataScopeGrantOutcome{candidates: make([]dataScopeGrantCandidate, 0, len(grants))}
	subjectSet := map[string]bool{}
	for _, sub := range req.Subjects {
		subjectSet[sub.Type+"|"+sub.ID] = true
	}
	for _, g := range grants {
		if !subjectSet[g.SubjectType+"|"+g.SubjectID] {
			continue
		}
		if !selectorMatches(g.SelectorType, g.SelectorID, req) {
			continue
		}
		status := "active"
		if g.ExpiresAt != nil && !g.ExpiresAt.After(now) {
			status = "expired"
			out.expiredSeen = true
		} else if g.ReviewDueAt != nil && !g.ReviewDueAt.After(now) {
			status = "review_overdue"
			out.reviewOverdueSeen = true
		}
		out.candidates = append(out.candidates, dataScopeGrantCandidate{Grant: g, Status: status})
		if status != "active" {
			continue
		}
		if g.Effect == model.DataScopeEffectDeny {
			out.denies = append(out.denies, g)
		} else if g.Effect == model.DataScopeEffectAllow {
			out.allows = append(out.allows, g)
		}
	}
	return out
}

func applyDataScopeGrantOutcome(decision *DataScopeDecisionResult, out dataScopeGrantOutcome) {
	decision.Explanation["candidates"] = out.candidates
	if len(out.denies) > 0 {
		win := out.denies[0]
		for _, g := range out.denies[1:] {
			if g.CreatedAt.Before(win.CreatedAt) || (g.CreatedAt.Equal(win.CreatedAt) && g.ID < win.ID) {
				win = g
			}
		}
		decision.Allowed = false
		decision.ReasonCode = model.DataScopeReasonExplicitDeny
		decision.WinningDenyID = win.ID
		decision.DeniedBy = []string{win.ID}
		decision.Explanation["winning_deny"] = win
		return
	}
	if len(out.allows) > 0 {
		win := out.allows[0]
		for _, g := range out.allows[1:] {
			if g.CreatedAt.Before(win.CreatedAt) || (g.CreatedAt.Equal(win.CreatedAt) && g.ID < win.ID) {
				win = g
			}
		}
		decision.Allowed = true
		decision.ReasonCode = model.DataScopeReasonAllowed
		decision.MatchedAllowID = win.ID
		decision.Explanation["matched_allow"] = win
		return
	}
	decision.Allowed = false
	if out.reviewOverdueSeen {
		decision.ReasonCode = model.DataScopeReasonReviewOverdue
	} else if out.expiredSeen {
		decision.ReasonCode = model.DataScopeReasonExpired
	} else {
		decision.ReasonCode = model.DataScopeReasonNoAllow
	}
}

func newDataScopeDecision(req DataScopeEvaluateRequest) *DataScopeDecisionResult {
	decision := &DataScopeDecisionResult{
		PolicySchemaVersion: model.DataScopePolicySchemaVersion,
		RequestID:           req.RequestID,
		Explanation: map[string]any{
			"subjects": req.Subjects, "selectors": req.Selectors,
			"resource_type": req.ResourceType, "resource_id": req.ResourceID,
		},
	}
	if req.AssistantID != "" {
		decision.Explanation["assistant_id"] = req.AssistantID
	}
	return decision
}

func (s *DataScopeService) evaluate(ctx context.Context, req DataScopeEvaluateRequest, now time.Time) (*DataScopeDecisionResult, error) {
	if req.TenantID == "" || req.ResourceType == "" || req.ResourceID == "" {
		return nil, httperr.BadRequest(40000, "tenant, resource type and resource id are required")
	}
	if !model.IsDataScopeResource(req.ResourceType) {
		return nil, httperr.BadRequest(40000, "unknown data-scope resource type")
	}
	if len(req.Subjects) == 0 && req.ActorID != "" {
		req.Subjects = []DataScopeSubjectRef{{Type: model.DataScopeSubjectUser, ID: req.ActorID}}
	}
	if len(req.Subjects) == 0 {
		return nil, httperr.BadRequest(40000, "at least one subject is required")
	}
	if req.RequestID == "" {
		req.RequestID = id.New()
	}
	decision := newDataScopeDecision(req)

	state, err := s.Store.GetDataScopeState(ctx, req.TenantID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		decision.Allowed = false
		decision.ReasonCode = model.DataScopeReasonStateMissing
		decision.Explanation["mode"] = "state_missing"
		decision.Explanation["detail"] = "tenant DataScope state row is missing; absent state is not policy version 0"
		return decision, nil
	}
	decision.PolicyVersion = state.PolicyVersion
	if state.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
		decision.Allowed = false
		decision.ReasonCode = model.DataScopeReasonEvidenceUnverified
		decision.Explanation["mode"] = stateMode(state)
		decision.Explanation["detail"] = "policy schema version is not authorization.v2; refusing to trust an old projection"
		return decision, nil
	}
	mode := stateMode(state)
	decision.Explanation["mode"] = mode
	decision.Explanation["policy_version"] = state.PolicyVersion
	// Rollback tier 2: restricted mode refuses affected business immediately.
	// Recovery requires explicit precheck evidence and restores enforcing.
	if mode == model.DataScopeModeRestricted {
		decision.Allowed = false
		decision.ReasonCode = model.DataScopeReasonRestrictedMode
		decision.Explanation["restricted"] = true
		if state.RestrictedAt != nil {
			decision.Explanation["restricted_at"] = state.RestrictedAt
		}
		decision.Explanation["detail"] = "tenant DataScope is in restricted mode; affected business reads are denied until recovery precheck"
		return decision, nil
	}

	if err := s.attachDataScopeACLReference(ctx, decision, req); err != nil {
		return nil, err
	}
	grants, err := s.Store.ListDataScopeGrants(ctx, req.TenantID, req.ResourceType)
	if err != nil {
		return nil, err
	}
	out := evaluateDataScopeGrantFacts(req, grants, now)
	decision.Explanation["candidates"] = out.candidates
	// R4: explicit deny always wins, including during an emergency exception.
	if len(out.denies) > 0 {
		applyDataScopeGrantOutcome(decision, out)
		return decision, nil
	}
	// G1-03: only after explicit denies has an approved, unexpired, in-scope
	// emergency exception allow pre-activation behavior. The effective mode is
	// derived on every request, so expiry restores enforcing automatically.
	emergencies, err := s.activeEmergencyExceptions(ctx, req.TenantID, now, &req)
	if err != nil {
		return nil, err
	}
	if len(emergencies) > 0 {
		ex := emergencies[0]
		for _, other := range emergencies[1:] {
			if other.ExpiresAt.Before(ex.ExpiresAt) || (other.ExpiresAt.Equal(ex.ExpiresAt) && other.ID < ex.ID) {
				ex = other
			}
		}
		decision.Allowed = true
		decision.ReasonCode = model.DataScopeReasonEmergencyException
		decision.Explanation["mode"] = model.DataScopeModeEmergencyException
		decision.Explanation["emergency_exception_id"] = ex.ID
		decision.Explanation["emergency_scope_type"] = ex.ScopeType
		decision.Explanation["emergency_scope_id"] = ex.ScopeID
		decision.Explanation["emergency_expires_at"] = ex.ExpiresAt
		decision.Explanation["emergency_override"] = true
		decision.Explanation["detail"] = "explicit denies were evaluated first; approved scoped emergency exception applies old behavior until expiry"
		return decision, nil
	}

	// DS-32: assistant relation must be verified and unexpired.
	if req.AssistantID != "" {
		rel, err := s.Store.GetDataScopeAssistantRelation(ctx, req.TenantID, req.AssistantID)
		if err != nil {
			return nil, err
		}
		maxVerify := s.relationMaxVerify()
		if rel == nil ||
			rel.RelationStatus != model.DataScopeRelationVerified ||
			rel.RelationVerifiedAt == nil ||
			!rel.RelationVerifiedAt.Add(maxVerify).After(now) ||
			!rel.RelationValidUntil.After(now) ||
			rel.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
			decision.Allowed = false
			decision.ReasonCode = model.DataScopeReasonEvidenceUnverified
			decision.Explanation["detail"] = "assistant relation is missing, unverifiable or verification expired"
			return decision, nil
		}
		if req.ObservedRelationHash != "" && req.ObservedRelationHash != rel.RelationHash {
			decision.Allowed = false
			decision.ReasonCode = model.DataScopeReasonEvidenceUnverified
			decision.Explanation["detail"] = "observed assistant relation hash differs from the verified hash"
			return decision, nil
		}
		decision.Explanation["relation_hash"] = rel.RelationHash
		decision.Explanation["relation_status"] = rel.RelationStatus
		decision.Explanation["relation_verified_at"] = rel.RelationVerifiedAt
		decision.Explanation["relation_valid_until"] = rel.RelationValidUntil
	}

	applyDataScopeGrantOutcome(decision, out)
	return decision, nil
}

// dataScopeRequestDatasetID selects the dataset whose source ACL projection
// must be referenced by the explanation. Only dataset requests and dataset
// selectors carry a source ACL; other resources are not narrowed by it.
func dataScopeRequestDatasetID(req DataScopeEvaluateRequest) string {
	if req.ResourceType == model.DataScopeResourceDataset && req.ResourceID != "" {
		return req.ResourceID
	}
	if req.Selectors != nil {
		return req.Selectors[model.DataScopeSelectorDataset]
	}
	return ""
}

// attachDataScopeACLReference records ACL version/digest/status on every
// decision (DS-31). It stores only a compact digest and status counts, never
// principals or document content.
func (s *DataScopeService) attachDataScopeACLReference(ctx context.Context, decision *DataScopeDecisionResult, req DataScopeEvaluateRequest) error {
	datasetID := dataScopeRequestDatasetID(req)
	ref := map[string]any{"dataset_id": datasetID, "version": 0, "digest": "", "status": "not_applicable", "projection_count": 0}
	if datasetID == "" {
		decision.Explanation["acl_reference"] = ref
		return nil
	}
	rows, err := s.Store.ListSourceACLProjections(ctx, req.TenantID, datasetID)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		ref["status"] = "missing"
		decision.Explanation["acl_reference"] = ref
		return nil
	}
	parts := make([]string, 0, len(rows))
	statuses := map[string]int{}
	maxVersion := 0
	overall := model.ACLStatusActive
	rank := map[string]int{model.ACLStatusActive: 0, model.ACLStatusOutdated: 1, model.ACLStatusUnavailable: 2, model.ACLStatusFailed: 3}
	for i := range rows {
		row := &rows[i]
		parts = append(parts, strings.Join([]string{
			row.RAGFlowDocumentID, row.ACLHash, row.Mode, row.ACLStatus,
			strconv.Itoa(row.PolicyVersion), row.ACLEffectiveAt.UTC().Format(time.RFC3339Nano),
		}, "|"))
		statuses[row.ACLStatus]++
		if row.PolicyVersion > maxVersion {
			maxVersion = row.PolicyVersion
		}
		if r, ok := rank[row.ACLStatus]; ok && r > rank[overall] {
			overall = row.ACLStatus
		}
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	ref["version"] = maxVersion
	ref["digest"] = hex.EncodeToString(sum[:])
	ref["status"] = overall
	ref["statuses"] = statuses
	ref["projection_count"] = len(rows)
	decision.Explanation["acl_reference"] = ref
	return nil
}

func selectorMatches(selectorType, selectorID string, req DataScopeEvaluateRequest) bool {
	if selectorType == model.DataScopeSelectorTenant {
		return selectorID != "" && selectorID == req.TenantID
	}
	return req.Selectors != nil && selectorID != "" && req.Selectors[selectorType] == selectorID
}

func (s *DataScopeService) persistDecision(ctx context.Context, req DataScopeEvaluateRequest, d *DataScopeDecisionResult, now time.Time) (*DataScopeDecisionResult, error) {
	explanation, _ := json.Marshal(d.Explanation)
	sum := sha256.Sum256(explanation)
	d.DecisionID = id.New()
	row := &model.DataScopeDecision{
		ID: d.DecisionID, TenantID: req.TenantID, RequestID: req.RequestID, ActorID: req.ActorID,
		ResourceType: req.ResourceType, ResourceID: req.ResourceID,
		Decision:   map[bool]string{true: "allow", false: "deny"}[d.Allowed],
		ReasonCode: d.ReasonCode, PolicyVersion: d.PolicyVersion,
		PolicySchemaVersion: d.PolicySchemaVersion, MatchedAllowID: d.MatchedAllowID,
		WinningDenyID: d.WinningDenyID, ExplanationHash: hex.EncodeToString(sum[:]),
		ExplanationJSON: string(explanation), CreatedAt: now,
	}
	if err := s.Store.CreateDataScopeDecision(ctx, row); err != nil {
		return nil, err
	}
	return d, nil
}

type DataScopeGrantRequest struct {
	TenantID              string     `json:"tenant_id,omitempty"`
	ActorID               string     `json:"actor_id,omitempty"`
	SubjectType           string     `json:"subject_type"`
	SubjectID             string     `json:"subject_id"`
	ResourceType          string     `json:"resource_type"`
	SelectorType          string     `json:"selector_type"`
	SelectorID            string     `json:"selector_id"`
	Effect                string     `json:"effect"`
	Reason                string     `json:"reason"`
	ApprovalID            string     `json:"approval_id,omitempty"`
	ExpiresAt             *time.Time `json:"expires_at,omitempty"`
	ReviewDueAt           *time.Time `json:"review_due_at,omitempty"`
	ExpectedPolicyVersion *int64     `json:"expected_policy_version"`
}

// DataScopeGrantKey is the stable object id an approval for a grant must bind
// to. The fact table's unique key is this tuple (plus tenant, not included).
func DataScopeGrantKey(subjectType, subjectID, resourceType, selectorType, selectorID, effect string) string {
	return strings.Join([]string{subjectType, subjectID, resourceType, selectorType, selectorID, effect}, "|")
}

// DataScopeGrantApprovalObjectID returns the approval object id for a grant
// request after applying the same selector normalization the kernel uses. It
// is exported so handlers bind the approval to the exact key the service will
// verify, without duplicating selector rules in the handler.
func DataScopeGrantApprovalObjectID(tenantID, subjectType, subjectID, resourceType, selectorType, selectorID, effect string) (string, error) {
	sel, err := normalizeDataScopeSelector(tenantID, selectorType, selectorID)
	if err != nil {
		return "", err
	}
	return DataScopeGrantKey(subjectType, subjectID, resourceType, selectorType, sel, effect), nil
}

func normalizeDataScopeSelector(tenantID, selectorType, selectorID string) (string, error) {
	switch selectorType {
	case model.DataScopeSelectorTenant:
		selectorID = strings.TrimSpace(selectorID)
		if selectorID == "" {
			selectorID = tenantID
		}
		if selectorID != tenantID {
			return "", httperr.BadRequest(40000, "tenant selector must be the current tenant")
		}
		return selectorID, nil
	case model.DataScopeSelectorProject, model.DataScopeSelectorDataset, model.DataScopeSelectorAssistant:
		selectorID = strings.TrimSpace(selectorID)
		if selectorID == "" {
			return "", httperr.BadRequest(40000, "selector_id is required; empty selector is never a wildcard")
		}
		return selectorID, nil
	default:
		return "", httperr.BadRequest(40000, "unsupported selector type; tag and empty selectors are rejected")
	}
}

// dataScopeApprovalSucceeded reports whether an approval has reached a state in
// which the shared executor may invoke (or has completed) the DataScope side
// effect. Approval rows created by tests or legacy flows may stay "approved",
// while the shared executor claims "executing" and finishes at "completed".
func dataScopeApprovalSucceeded(a *model.Approval) bool {
	if a == nil {
		return false
	}
	return a.Status == model.ApprovalStatusApproved ||
		a.Status == model.ApprovalStatusExecuting ||
		a.Status == model.ApprovalStatusCompleted
}

func (s *DataScopeService) verifyApproval(ctx context.Context, st repository.Store, tenantID, approvalID, objectType, action, objectID string) (*model.Approval, string, error) {
	return s.verifyApprovalStatuses(ctx, st, tenantID, approvalID, objectType, action, objectID, false)
}

// verifyRuntimeApproval is used by runtime projections (active emergency
// exceptions) where the shared executor has already completed the approval.
// Mutation flows keep the stricter verifyApproval so a completed approval
// cannot be replayed to create a second side effect.
func (s *DataScopeService) verifyRuntimeApproval(ctx context.Context, st repository.Store, tenantID, approvalID, objectType, action, objectID string) (*model.Approval, string, error) {
	return s.verifyApprovalStatuses(ctx, st, tenantID, approvalID, objectType, action, objectID, true)
}

func (s *DataScopeService) verifyApprovalStatuses(ctx context.Context, st repository.Store, tenantID, approvalID, objectType, action, objectID string, allowCompleted bool) (*model.Approval, string, error) {
	if approvalID == "" {
		return nil, "", httperr.New(403, httperr.CodeDataScopeApprovalRequired, "an approved shared approval is required")
	}
	a, err := st.GetApproval(ctx, tenantID, approvalID)
	if err != nil {
		return nil, "", err
	}
	statusOK := false
	if a != nil {
		if allowCompleted {
			statusOK = dataScopeApprovalSucceeded(a)
		} else {
			statusOK = a.Status == model.ApprovalStatusApproved || a.Status == model.ApprovalStatusExecuting
		}
	}
	if !statusOK || a.ObjectType != objectType || a.Action != action || a.TenantID != tenantID {
		return nil, "", httperr.New(403, httperr.CodeDataScopeApprovalRequired, "approval is missing, not approved, or bound to another object/action")
	}
	if objectID != "" && a.ObjectID != objectID {
		return nil, "", httperr.New(403, httperr.CodeDataScopeExceptionScopeMismatch, "approval is bound to another scope or grant key")
	}
	approverID := ""
	steps, err := st.ListApprovalSteps(ctx, tenantID, approvalID)
	if err != nil {
		return nil, "", err
	}
	for _, step := range steps {
		if step.ActedBy != nil && *step.ActedBy != "" {
			approverID = *step.ActedBy
		}
	}
	return a, approverID, nil
}

type dataScopeAuditAppend struct {
	EventType   string
	Aggregate   string
	AggregateID string
	ActorID     string
	ApproverID  string
	Reason      string
	ApprovalID  string
	Before      any
	After       any
	OldVersion  int64
	NewVersion  int64
	RequestID   string
	Source      string
}

func appendDataScopeAuditTx(ctx context.Context, st repository.Store, tenantID string, e dataScopeAuditAppend, now time.Time) error {
	last, err := st.LatestDataScopeAuditEvent(ctx, tenantID)
	if err != nil {
		return err
	}
	seq := int64(1)
	prev := ""
	if last != nil {
		seq = last.Seq + 1
		prev = last.EventHash
	}
	beforeJSON, _ := json.Marshal(e.Before)
	afterJSON, _ := json.Marshal(e.After)
	if len(beforeJSON) == 0 || string(beforeJSON) == "null" {
		beforeJSON = []byte("{}")
	}
	if len(afterJSON) == 0 || string(afterJSON) == "null" {
		afterJSON = []byte("{}")
	}
	ev := &model.DataScopeAuditEvent{
		ID: id.New(), TenantID: tenantID, Seq: seq, EventType: e.EventType,
		AggregateType: e.Aggregate, AggregateID: e.AggregateID, ActorID: e.ActorID,
		ApproverID: e.ApproverID, Reason: e.Reason, ApprovalID: e.ApprovalID,
		OldPolicyVersion: e.OldVersion, NewPolicyVersion: e.NewVersion,
		PolicySchemaVersion: model.DataScopePolicySchemaVersion,
		BeforeJSON:          string(beforeJSON), AfterJSON: string(afterJSON),
		RequestID: e.RequestID, Source: e.Source, PrevHash: prev,
		CreatedAt: now,
	}
	canonical, _ := json.Marshal([]any{ev.TenantID, ev.Seq, ev.EventType, ev.AggregateType, ev.AggregateID, ev.ActorID, ev.ApproverID, ev.Reason, ev.ApprovalID, ev.OldPolicyVersion, ev.NewPolicyVersion, ev.BeforeJSON, ev.AfterJSON, ev.PrevHash})
	sum := sha256.Sum256(canonical)
	ev.EventHash = hex.EncodeToString(sum[:])
	return st.CreateDataScopeAuditEvent(ctx, ev)
}

func bumpDataScopeVersionTx(ctx context.Context, st repository.Store, tenantID string, expected int64, now time.Time, meta dataScopeAuditAppend) (int64, error) {
	newVer, err := st.BumpDataScopePolicyVersion(ctx, tenantID, expected)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		if errors.Is(err, gorm.ErrInvalidData) {
			return 0, httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		return 0, err
	}
	meta.OldVersion = expected
	meta.NewVersion = newVer
	if err := appendDataScopeAuditTx(ctx, st, tenantID, meta, now); err != nil {
		return 0, err
	}
	return newVer, nil
}

func sameGrantMetadata(a *model.DataScopeGrant, req DataScopeGrantRequest) bool {
	if a == nil {
		return false
	}
	sameTime := func(x, y *time.Time) bool {
		if x == nil || y == nil {
			return x == nil && y == nil
		}
		return x.UTC().Equal(y.UTC())
	}
	return a.Reason == req.Reason && a.ApprovalID == req.ApprovalID && sameTime(a.ExpiresAt, req.ExpiresAt) && sameTime(a.ReviewDueAt, req.ReviewDueAt)
}

// GrantDataScope writes one grant fact. The write requires an approved
// data-scope-grant/grant approval bound to DataScopeGrantKey, a current state
// row and an unexpired optimistic version. Identical resubmits are idempotent;
// same-key different metadata is a 409 conflict; an expired row is purged and
// audited in the same transaction before the new grant is written.
func (s *DataScopeService) GrantDataScope(ctx context.Context, req DataScopeGrantRequest) (*model.DataScopeGrant, error) {
	now := s.now()
	if req.TenantID == "" || !model.IsDataScopeSubject(req.SubjectType) || !model.IsDataScopeResource(req.ResourceType) || !model.IsDataScopeEffect(req.Effect) {
		return nil, httperr.BadRequest(40000, "invalid data-scope grant request")
	}
	if req.ExpectedPolicyVersion == nil {
		return nil, httperr.BadRequest(40000, "expected_policy_version is required")
	}
	if req.SubjectID == "" {
		return nil, httperr.BadRequest(40000, "subject_id is required")
	}
	if req.SubjectType == model.DataScopeSubjectTenant && req.SubjectID != req.TenantID {
		return nil, httperr.BadRequest(40000, "tenant subject must be the current tenant")
	}
	sel, err := normalizeDataScopeSelector(req.TenantID, req.SelectorType, req.SelectorID)
	if err != nil {
		return nil, err
	}
	if req.ExpiresAt != nil {
		if !req.ExpiresAt.After(now) {
			return nil, httperr.New(409, httperr.CodeDataScopeGrantExpired, "grant expiry must be in the future")
		}
		if req.ExpiresAt.After(now.Add(90 * 24 * time.Hour)) {
			return nil, httperr.BadRequest(40000, "grant expiry may not exceed 90 days")
		}
	}
	keyID := DataScopeGrantKey(req.SubjectType, req.SubjectID, req.ResourceType, req.SelectorType, sel, req.Effect)
	if err := s.bindings().VerifySubject(ctx, req.TenantID, req.SubjectType, req.SubjectID); err != nil {
		return nil, err
	}
	if err := s.bindings().VerifyTarget(ctx, req.TenantID, req.SelectorType, sel); err != nil {
		return nil, err
	}
	var result *model.DataScopeGrant
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		_, approverID, err := s.verifyApproval(ctx, tx, req.TenantID, req.ApprovalID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, keyID)
		if err != nil {
			return err
		}
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		existing, err := tx.GetDataScopeGrantByKey(ctx, req.TenantID, req.SubjectType, req.SubjectID, req.ResourceType, req.SelectorType, sel, req.Effect)
		if err != nil {
			return err
		}
		// Identical resubmit is idempotent even if the caller's expected
		// generation is stale: nothing changes and no version is bumped.
		if existing != nil && (existing.ExpiresAt == nil || existing.ExpiresAt.After(now)) && sameGrantMetadata(existing, req) {
			result = existing
			return nil
		}
		if *req.ExpectedPolicyVersion != state.PolicyVersion {
			return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		version := state.PolicyVersion
		if existing != nil {
			expired := existing.ExpiresAt != nil && !existing.ExpiresAt.After(now)
			if expired {
				deleted, err := tx.DeleteDataScopeGrant(ctx, req.TenantID, existing.ID)
				if err != nil {
					return err
				}
				if deleted {
					version, err = bumpDataScopeVersionTx(ctx, tx, req.TenantID, version, now, dataScopeAuditAppend{
						EventType: "data_scope.expired_purged", Aggregate: "data_scope_grant", AggregateID: existing.ID,
						ActorID: req.ActorID, Reason: "expired grant purged before replacement", ApprovalID: req.ApprovalID,
						Before: *existing, After: map[string]any{"purged": true}, RequestID: id.New(), Source: "data_scope.grant",
					})
					if err != nil {
						return err
					}
				}
			} else if sameGrantMetadata(existing, req) {
				result = existing
				return nil
			} else {
				return httperr.New(409, httperr.CodeDataScopeGrantConflict, "same grant key already exists with different metadata")
			}
		}
		grant := &model.DataScopeGrant{
			ID: id.New(), TenantID: req.TenantID, SubjectType: req.SubjectType, SubjectID: req.SubjectID,
			ResourceType: req.ResourceType, SelectorType: req.SelectorType, SelectorID: sel,
			Effect: req.Effect, Reason: req.Reason, ApprovalID: req.ApprovalID,
			ExpiresAt: req.ExpiresAt, ReviewDueAt: req.ReviewDueAt, CreatedBy: req.ActorID,
			CreatedAt: now, PolicyVersion: version + 1,
		}
		if err := tx.CreateDataScopeGrant(ctx, grant); err != nil {
			if isUniqueViolation(err) {
				return httperr.New(409, httperr.CodeDataScopeGrantConflict, "grant key already exists")
			}
			return err
		}
		newVer, err := bumpDataScopeVersionTx(ctx, tx, req.TenantID, version, now, dataScopeAuditAppend{
			EventType: "data_scope.granted", Aggregate: "data_scope_grant", AggregateID: grant.ID,
			ActorID: req.ActorID, ApproverID: approverID, Reason: req.Reason, ApprovalID: req.ApprovalID,
			Before: map[string]any{}, After: *grant, RequestID: id.New(), Source: "data_scope.grant",
		})
		if err != nil {
			return err
		}
		grant.PolicyVersion = newVer
		result = grant
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type DataScopeRevokeRequest struct {
	TenantID              string `json:"tenant_id,omitempty"`
	ActorID               string `json:"actor_id,omitempty"`
	GrantID               string `json:"grant_id"`
	Reason                string `json:"reason"`
	ApprovalID            string `json:"approval_id,omitempty"`
	ExpectedPolicyVersion *int64 `json:"expected_policy_version"`
}

// RevokeDataScopeGrant deletes the un-revoked fact and writes an immutable
// audit snapshot (full old fact, actor, reason, approval and old/new policy
// version) in the same transaction. Re-granting uses a fresh ID.
func (s *DataScopeService) RevokeDataScopeGrant(ctx context.Context, req DataScopeRevokeRequest) error {
	now := s.now()
	if req.TenantID == "" || req.GrantID == "" || req.ExpectedPolicyVersion == nil {
		return httperr.BadRequest(40000, "tenant, grant id and expected_policy_version are required")
	}
	return s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		_, approverID, err := s.verifyApproval(ctx, tx, req.TenantID, req.ApprovalID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke, req.GrantID)
		if err != nil {
			return err
		}
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		if *req.ExpectedPolicyVersion != state.PolicyVersion {
			return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		grant, err := tx.GetDataScopeGrantByID(ctx, req.TenantID, req.GrantID)
		if err != nil {
			return err
		}
		if grant == nil {
			return httperr.New(409, httperr.CodeDataScopeGrantConflict, "grant not found")
		}
		deleted, err := tx.DeleteDataScopeGrant(ctx, req.TenantID, grant.ID)
		if err != nil {
			return err
		}
		if !deleted {
			return httperr.New(409, httperr.CodeDataScopeGrantConflict, "grant was already revoked")
		}
		_, err = bumpDataScopeVersionTx(ctx, tx, req.TenantID, state.PolicyVersion, now, dataScopeAuditAppend{
			EventType: "data_scope.revoked", Aggregate: "data_scope_grant", AggregateID: grant.ID,
			ActorID: req.ActorID, ApproverID: approverID, Reason: req.Reason, ApprovalID: req.ApprovalID,
			Before: *grant, After: map[string]any{"revoked": true}, RequestID: id.New(), Source: "data_scope.revoke",
		})
		return err
	})
}

type DataScopeInitRequest struct {
	TenantID   string
	ActorID    string
	ApproverID string
	ApprovalID string
}

// InitializeTenantPolicy is the explicit, approved activation entry. A missing
// state row is never treated as version 0 by evaluation; this call is how a
// tenant gets version 1 with an immutable activation event.
func (s *DataScopeService) InitializeTenantPolicy(ctx context.Context, req DataScopeInitRequest) (*model.DataScopeState, error) {
	now := s.now()
	if req.TenantID == "" || req.ActorID == "" || req.ApproverID == "" || req.ApproverID == req.ActorID {
		return nil, httperr.BadRequest(40000, "tenant, actor and a distinct approver are required")
	}
	objID := "activate|" + req.TenantID
	var result *model.DataScopeState
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		_, _, err := s.verifyApproval(ctx, tx, req.TenantID, req.ApprovalID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, objID)
		if err != nil {
			return err
		}
		existing, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if existing != nil {
			result = existing
			return nil
		}
		st := &model.DataScopeState{
			TenantID: req.TenantID, PolicyVersion: 1, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
			ActivatedBy: req.ActorID, ActivatedApprover: req.ApproverID, ActivatedAt: now, UpdatedAt: now,
		}
		if err := tx.CreateDataScopeState(ctx, st); err != nil {
			return err
		}
		if err := appendDataScopeAuditTx(ctx, tx, req.TenantID, dataScopeAuditAppend{
			EventType: "data_scope.activated", Aggregate: "data_scope_state", AggregateID: req.TenantID,
			ActorID: req.ActorID, ApproverID: req.ApproverID, Reason: "explicit DataScope activation", ApprovalID: req.ApprovalID,
			Before: map[string]any{}, After: map[string]any{"policy_version": 1, "policy_schema_version": model.DataScopePolicySchemaVersion},
			OldVersion: 0, NewVersion: 1, RequestID: id.New(), Source: "data_scope.init",
		}, now); err != nil {
			return err
		}
		result = st
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// NotifyPolicyInputChanged bumps the tenant policy generation after an
// ACL-linked qualification or source metadata change. Evaluation never trusts a
// cached projection whose policy_revision is behind this generation.
func (s *DataScopeService) NotifyPolicyInputChanged(ctx context.Context, tenantID, actorID, reason, source string) (int64, error) {
	now := s.now()
	if tenantID == "" {
		return 0, httperr.BadRequest(40000, "tenant id is required")
	}
	var newVer int64
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		state, err := tx.GetDataScopeState(ctx, tenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		newVer, err = bumpDataScopeVersionTx(ctx, tx, tenantID, state.PolicyVersion, now, dataScopeAuditAppend{
			EventType: "data_scope.policy_input_changed", Aggregate: "data_scope_state", AggregateID: tenantID,
			ActorID: actorID, Reason: reason, Before: map[string]any{"policy_version": state.PolicyVersion},
			After: map[string]any{"policy_version": state.PolicyVersion + 1}, RequestID: id.New(), Source: source,
		})
		return err
	})
	return newVer, err
}

// PurgeExpiredDataScopeFacts removes expired grant rows and audits each purge
// with a version bump. Evaluation already rejects expires_at <= now, so a
// delayed or failed purge never keeps an expired grant effective.
func (s *DataScopeService) PurgeExpiredDataScopeFacts(ctx context.Context, tenantID string) (int, error) {
	now := s.now()
	rows, err := s.Store.ListExpiredDataScopeGrants(ctx, now)
	if err != nil {
		return 0, err
	}
	purged := 0
	for _, g := range rows {
		if tenantID != "" && g.TenantID != tenantID {
			continue
		}
		err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
			state, err := tx.GetDataScopeState(ctx, g.TenantID)
			if err != nil {
				return err
			}
			if state == nil {
				return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
			}
			deleted, err := tx.DeleteDataScopeGrant(ctx, g.TenantID, g.ID)
			if err != nil {
				return err
			}
			if !deleted {
				return nil
			}
			if _, err := bumpDataScopeVersionTx(ctx, tx, g.TenantID, state.PolicyVersion, now, dataScopeAuditAppend{
				EventType: "data_scope.expired_purged", Aggregate: "data_scope_grant", AggregateID: g.ID,
				ActorID: "system", Reason: "expired grant purge", Before: g,
				After: map[string]any{"purged": true}, RequestID: id.New(), Source: "data_scope.purge",
			}); err != nil {
				return err
			}
			purged++
			return nil
		})
		if err != nil {
			return purged, err
		}
	}
	return purged, nil
}

// ExplainDataScopeDecision returns the immutable explanation for one decision.
// Callers must resolve explanation permission (data-scope:read or audit read)
// before calling; an unauthorized caller gets the same generic non-enumerating
// refusal whether or not the request id exists.
func (s *DataScopeService) ExplainDataScopeDecision(ctx context.Context, tenantID, requestID string, actorHasPermission bool) (*model.DataScopeDecision, error) {
	if !actorHasPermission {
		return nil, httperr.New(403, httperr.CodeDataScopeExplanationForbidden, "data-scope explanation permission is required")
	}
	if tenantID == "" || requestID == "" {
		return nil, httperr.BadRequest(40000, "tenant id and request id are required")
	}
	return s.Store.GetDataScopeDecision(ctx, tenantID, requestID)
}

// RetentionPolicy states the frozen 365/90/90 windows. Fact cleanup at 90 days
// never precedes the audit reconstruction window; audit events are kept 365
// days and decision explanations 90 days.
func RetentionPolicy() (auditDays, factCleanupDays, decisionDays int) {
	return model.DataScopeAuditRetentionDays, model.DataScopeFactCleanupDays, model.DataScopeDecisionRetentionDays
}

func isUniqueViolation(err error) bool {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate")
}

func DataScopeCapabilityApprovalObjectID(datasetID string) string { return datasetID }
func DataScopePassthroughExceptionObjectID(datasetID, assistantID string) string {
	return datasetID + "|" + assistantID
}
func DataScopeEmergencyExceptionObjectID(scopeType, scopeID string) string {
	return scopeType + "|" + scopeID
}

type DataScopeCapabilityRequest struct {
	TenantID              string    `json:"tenant_id,omitempty"`
	DatasetID             string    `json:"dataset_id"`
	ConnectorID           string    `json:"connector_id"`
	Capability            string    `json:"capability"`
	Evidence              string    `json:"evidence"`
	DeclaredBy            string    `json:"declared_by,omitempty"`
	ApprovedBy            string    `json:"approved_by,omitempty"`
	ApprovalID            string    `json:"approval_id,omitempty"`
	ValidUntil            time.Time `json:"valid_until"`
	ExpectedPolicyVersion *int64    `json:"expected_policy_version"`
}

// DeclareDataScopeCapability records the governed proof for G1-05. Evidence is
// mandatory (1-256 chars); a bare mode name or a missing policy row is never
// proof. Each declaration bumps the tenant policy generation and is audited.
func (s *DataScopeService) DeclareDataScopeCapability(ctx context.Context, req DataScopeCapabilityRequest) (*model.DataScopeCapabilityDeclaration, error) {
	now := s.now()
	if req.TenantID == "" || req.DatasetID == "" || req.ConnectorID == "" || req.DeclaredBy == "" || req.ApprovedBy == "" || req.ApprovalID == "" {
		return nil, httperr.BadRequest(40000, "capability declaration requires tenant, dataset, connector, declarer, approver and approval")
	}
	if req.ExpectedPolicyVersion == nil {
		return nil, httperr.BadRequest(40000, "expected_policy_version is required")
	}
	if req.ApprovedBy == req.DeclaredBy {
		return nil, httperr.New(403, httperr.CodeDataScopeApprovalRequired, "declarer and approver must be different people")
	}
	if req.Capability != "dataset_only" {
		return nil, httperr.BadRequest(40000, "only the dataset_only capability can be declared")
	}
	evidence := strings.TrimSpace(req.Evidence)
	if len(evidence) < 1 || len(evidence) > 256 {
		return nil, httperr.BadRequest(40000, "capability evidence must be 1-256 characters")
	}
	if !req.ValidUntil.After(now) || req.ValidUntil.After(now.Add(90*24*time.Hour)) {
		return nil, httperr.BadRequest(40000, "capability validity must be in the future and within 90 days")
	}
	if err := s.bindings().VerifyTarget(ctx, req.TenantID, model.DataScopeSelectorDataset, req.DatasetID); err != nil {
		return nil, err
	}
	var result *model.DataScopeCapabilityDeclaration
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if _, _, err := s.verifyApproval(ctx, tx, req.TenantID, req.ApprovalID, model.ApprovalObjectDataScopeCapability, model.ApprovalActionGrant, DataScopeCapabilityApprovalObjectID(req.DatasetID)); err != nil {
			return err
		}
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		if *req.ExpectedPolicyVersion != state.PolicyVersion {
			return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		old, err := tx.GetDataScopeCapability(ctx, req.TenantID, req.DatasetID)
		if err != nil {
			return err
		}
		decl := &model.DataScopeCapabilityDeclaration{
			TenantID: req.TenantID, DatasetID: req.DatasetID, ConnectorID: req.ConnectorID,
			Capability: req.Capability, Evidence: evidence, DeclaredBy: req.DeclaredBy,
			ApprovedBy: req.ApprovedBy, ApprovalID: req.ApprovalID, Version: 1,
			ValidUntil: req.ValidUntil, PolicyVersion: state.PolicyVersion + 1,
			PolicySchemaVersion: model.DataScopePolicySchemaVersion, CreatedAt: now, UpdatedAt: now,
		}
		if old != nil {
			decl.ID = old.ID
			decl.CreatedAt = old.CreatedAt
			decl.Version = old.Version + 1
		}
		if err := tx.UpsertDataScopeCapability(ctx, decl); err != nil {
			return err
		}
		var before any = map[string]any{}
		if old != nil {
			before = *old
		}
		newVer, err := bumpDataScopeVersionTx(ctx, tx, req.TenantID, state.PolicyVersion, now, dataScopeAuditAppend{
			EventType: "data_scope.capability_declared", Aggregate: "data_scope_capability", AggregateID: req.DatasetID,
			ActorID: req.DeclaredBy, ApproverID: req.ApprovedBy, Reason: evidence, ApprovalID: req.ApprovalID,
			Before: before, After: *decl, RequestID: id.New(), Source: "data_scope.capability",
		})
		if err != nil {
			return err
		}
		decl.PolicyVersion = newVer
		result = decl
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type DataScopePassthroughEligibility struct {
	Eligible            bool   `json:"eligible"`
	ReasonCode          string `json:"reason_code"`
	ExceptionID         string `json:"exception_id,omitempty"`
	ResidualRisk        bool   `json:"residual_risk"`
	PolicyVersion       int64  `json:"policy_version"`
	PolicySchemaVersion string `json:"policy_schema_version"`
	KnownLimitation     string `json:"known_limitation,omitempty"`
}

func emptyACLPrincipals(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "[]" {
		return true
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return false
	}
	return len(model.NormalizeACLPrincipals(values)) == 0
}

// EvaluatePassthroughEligibility decides whether a source has provable
// dataset-level isolation. It never replaces Evaluate: callers must still run
// DataScope, and an approved exception never overrides an explicit deny. A
// missing policy row is not proof (DS-28), despite EffectiveMode() defaulting to
// restricted for retrieval compatibility.
func (s *DataScopeService) EvaluatePassthroughEligibility(ctx context.Context, tenantID, datasetID, assistantID string) (*DataScopePassthroughEligibility, error) {
	now := s.now()
	out := &DataScopePassthroughEligibility{PolicySchemaVersion: model.DataScopePolicySchemaVersion}
	if tenantID == "" || datasetID == "" {
		return nil, httperr.BadRequest(40000, "tenant and dataset are required")
	}
	state, err := s.Store.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		out.ReasonCode = model.DataScopeReasonStateMissing
		return out, nil
	}
	out.PolicyVersion = state.PolicyVersion
	if state.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
		out.ReasonCode = model.DataScopeReasonEvidenceUnverified
		return out, nil
	}
	if stateMode(state) == model.DataScopeModeRestricted {
		out.ReasonCode = model.DataScopeReasonRestrictedMode
		return out, nil
	}
	decl, err := s.Store.GetDataScopeCapability(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	proven := false
	if decl != nil && decl.Capability == "dataset_only" && decl.ApprovedBy != "" && decl.DeclaredBy != "" &&
		decl.ApprovedBy != decl.DeclaredBy && decl.ValidUntil.After(now) &&
		len(strings.TrimSpace(decl.Evidence)) >= 1 && len(strings.TrimSpace(decl.Evidence)) <= 256 {
		policy, err := s.Store.GetConnectorACLPolicy(ctx, tenantID, decl.ConnectorID)
		if err != nil {
			return nil, err
		}
		if policy != nil && policy.EffectiveMode() == model.ACLModeRestricted && policy.MaxStaleSeconds > 0 {
			projections, err := s.Store.ListSourceACLProjections(ctx, tenantID, datasetID)
			if err != nil {
				return nil, err
			}
			if len(projections) > 0 {
				allGood := true
				maxStale := time.Duration(policy.MaxStaleSeconds) * time.Second
				for i := range projections {
					row := &projections[i]
					if row.Mode != model.ACLModeRestricted || row.ACLStatus != model.ACLStatusActive ||
						row.IsStale(now, maxStale) || row.PolicyVersion != policy.PolicyVersion ||
						!emptyACLPrincipals(row.AllowPrincipalsJSON) || !emptyACLPrincipals(row.DenyPrincipalsJSON) {
						allGood = false
						break
					}
				}
				proven = allGood
			}
		}
	}
	if proven {
		out.Eligible = true
		out.ReasonCode = "dataset_only_proven"
		return out, nil
	}
	// DS-28 path 3: an explicit public ACL policy with valid evidence and a
	// complete set of fresh active public projections also proves that no
	// document-level narrowing applies. A public policy without projections is
	// not proof, and any non-public policy on any connector feeding the dataset
	// keeps the dataset out of this path (fail closed).
	policies, err := s.Store.ListConnectorACLPolicyByDataset(ctx, tenantID, []string{datasetID})
	if err != nil {
		return nil, err
	}
	if publicProven, err := s.publicACLPassthroughProven(ctx, tenantID, datasetID, policies, now); err != nil {
		return nil, err
	} else if publicProven {
		out.Eligible = true
		out.ReasonCode = "public_proven"
		return out, nil
	}
	ex, err := s.Store.GetDataScopePassthroughException(ctx, tenantID, datasetID, assistantID)
	if err != nil {
		return nil, err
	}
	if ex != nil && ex.ExpiresAt.After(now) && ex.RequestedBy != "" && ex.ApprovedBy != "" &&
		ex.RequestedBy != ex.ApprovedBy && strings.TrimSpace(ex.Reason) != "" &&
		strings.TrimSpace(ex.ResidualRiskNotice) != "" && ex.ApprovalID != "" {
		approval, err := s.Store.GetApproval(ctx, tenantID, ex.ApprovalID)
		if err != nil {
			return nil, err
		}
		if dataScopeApprovalSucceeded(approval) &&
			approval.ObjectType == model.ApprovalObjectDataScopePassthroughException &&
			approval.Action == model.ApprovalActionException && approval.TenantID == tenantID &&
			approval.ObjectID == DataScopePassthroughExceptionObjectID(datasetID, assistantID) {
			out.Eligible = true
			out.ReasonCode = "passthrough_exception"
			out.ExceptionID = ex.ID
			out.ResidualRisk = true
			out.KnownLimitation = ex.ResidualRiskNotice
			return out, nil
		}
	}
	out.ReasonCode = model.DataScopeReasonEvidenceUnverified
	return out, nil
}

// publicACLPassthroughProven evaluates the explicit public-ACL proof path of
// DS-28. It requires at least one explicit policy row, every policy feeding the
// dataset to be public with non-empty evidence and a positive staleness window,
// at least one projection, and every projection to be active/public/fresh,
// stamped with the current policy generation, carrying public evidence and no
// principal-level narrowing fields.
func (s *DataScopeService) publicACLPassthroughProven(
	ctx context.Context, tenantID, datasetID string, policies []model.ConnectorACLPolicy, now time.Time,
) (bool, error) {
	if len(policies) == 0 {
		return false, nil
	}
	minStale := time.Duration(0)
	maxVersion := 0
	for i := range policies {
		p := &policies[i]
		if p.EffectiveMode() != model.ACLModePublic || strings.TrimSpace(p.PublicEvidence) == "" || p.MaxStaleSeconds <= 0 {
			return false, nil
		}
		stale := time.Duration(p.MaxStaleSeconds) * time.Second
		if minStale == 0 || stale < minStale {
			minStale = stale
		}
		if p.PolicyVersion > maxVersion {
			maxVersion = p.PolicyVersion
		}
	}
	projections, err := s.Store.ListSourceACLProjections(ctx, tenantID, datasetID)
	if err != nil {
		return false, err
	}
	if len(projections) == 0 {
		return false, nil
	}
	for i := range projections {
		row := &projections[i]
		if row.Mode != model.ACLModePublic || row.ACLStatus != model.ACLStatusActive ||
			row.IsStale(now, minStale) || row.PolicyVersion != maxVersion ||
			strings.TrimSpace(row.PublicEvidence) == "" ||
			!emptyACLPrincipals(row.AllowPrincipalsJSON) || !emptyACLPrincipals(row.DenyPrincipalsJSON) {
			return false, nil
		}
	}
	return true, nil
}

type DataScopePassthroughExceptionRequest struct {
	TenantID              string    `json:"tenant_id,omitempty"`
	DatasetID             string    `json:"dataset_id"`
	AssistantID           string    `json:"assistant_id,omitempty"`
	RequestedBy           string    `json:"requested_by,omitempty"`
	ApprovedBy            string    `json:"approved_by,omitempty"`
	ApprovalID            string    `json:"approval_id,omitempty"`
	Reason                string    `json:"reason"`
	ResidualRiskNotice    string    `json:"residual_risk_notice"`
	ExpiresAt             time.Time `json:"expires_at"`
	ExpectedPolicyVersion *int64    `json:"expected_policy_version"`
}

// CreatePassthroughException records the approval-gated G1-05 exception. It is
// default off: no exception row means no passthrough. It cannot reuse an
// emergency exception approval (DS-27).
func (s *DataScopeService) CreatePassthroughException(ctx context.Context, req DataScopePassthroughExceptionRequest) (*model.DataScopePassthroughException, error) {
	now := s.now()
	if req.TenantID == "" || req.DatasetID == "" || req.RequestedBy == "" || req.ApprovedBy == "" || req.ApprovalID == "" || req.ExpectedPolicyVersion == nil {
		return nil, httperr.BadRequest(40000, "passthrough exception requires requester, approver, approval and expected policy version")
	}
	if req.RequestedBy == req.ApprovedBy {
		return nil, httperr.New(403, httperr.CodeDataScopeApprovalRequired, "requester and approver must be different people")
	}
	if strings.TrimSpace(req.Reason) == "" || strings.TrimSpace(req.ResidualRiskNotice) == "" {
		return nil, httperr.BadRequest(40000, "reason and residual risk notice are required")
	}
	if !req.ExpiresAt.After(now) || req.ExpiresAt.After(now.Add(90*24*time.Hour)) {
		return nil, httperr.BadRequest(40000, "exception expiry must be in the future and within 90 days")
	}
	if err := s.bindings().VerifyTarget(ctx, req.TenantID, model.DataScopeSelectorDataset, req.DatasetID); err != nil {
		return nil, err
	}
	objectID := DataScopePassthroughExceptionObjectID(req.DatasetID, req.AssistantID)
	var result *model.DataScopePassthroughException
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if _, _, err := s.verifyApproval(ctx, tx, req.TenantID, req.ApprovalID, model.ApprovalObjectDataScopePassthroughException, model.ApprovalActionException, objectID); err != nil {
			return err
		}
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		if *req.ExpectedPolicyVersion != state.PolicyVersion {
			return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		ex := &model.DataScopePassthroughException{
			ID: id.New(), TenantID: req.TenantID, DatasetID: req.DatasetID, AssistantID: req.AssistantID,
			ApprovalID: req.ApprovalID, Reason: strings.TrimSpace(req.Reason),
			ResidualRiskNotice: strings.TrimSpace(req.ResidualRiskNotice), ApprovedBy: req.ApprovedBy,
			RequestedBy: req.RequestedBy, ExpiresAt: req.ExpiresAt, PolicyVersion: state.PolicyVersion + 1,
			PolicySchemaVersion: model.DataScopePolicySchemaVersion, CreatedAt: now,
		}
		if err := tx.CreateDataScopePassthroughException(ctx, ex); err != nil {
			return err
		}
		newVer, err := bumpDataScopeVersionTx(ctx, tx, req.TenantID, state.PolicyVersion, now, dataScopeAuditAppend{
			EventType: "data_scope.passthrough_exception_created", Aggregate: "data_scope_passthrough_exception", AggregateID: ex.ID,
			ActorID: req.RequestedBy, ApproverID: req.ApprovedBy, Reason: ex.Reason, ApprovalID: req.ApprovalID,
			Before: map[string]any{}, After: *ex, RequestID: id.New(), Source: "data_scope.exception",
		})
		if err != nil {
			return err
		}
		ex.PolicyVersion = newVer
		result = ex
		return nil
	})
	if err != nil {
		return nil, err
	}
	emitDataScopeAlert(ctx, notify.Event{
		ID: id.New(), Title: "DataScope passthrough exception created", Severity: "warning",
		Type: "data_scope.passthrough_exception.created", TenantID: result.TenantID,
		Resource: "data-scope-passthrough-exception", ResourceID: result.ID, ObjectType: "data-scope-passthrough-exception",
		Action: "created", ApprovalID: result.ApprovalID, OccurredAt: now,
		Detail: "A time-boxed G1-05 passthrough exception is active; passthrough performs no document-level filtering and the residual risk is: " + result.ResidualRiskNotice,
		Fields: map[string]string{
			"dataset_id": result.DatasetID, "assistant_id": result.AssistantID,
			"expires_at":           result.ExpiresAt.UTC().Format(time.RFC3339),
			"policy_version":       strconv.FormatInt(result.PolicyVersion, 10),
			"residual_risk_notice": result.ResidualRiskNotice,
		},
	})
	return result, nil
}

type DataScopeEmergencyExceptionRequest struct {
	TenantID              string    `json:"tenant_id,omitempty"`
	ScopeType             string    `json:"scope_type"`
	ScopeID               string    `json:"scope_id"`
	RequestedBy           string    `json:"requested_by,omitempty"`
	ApprovedBy            string    `json:"approved_by,omitempty"`
	ApprovalID            string    `json:"approval_id,omitempty"`
	Reason                string    `json:"reason"`
	ExpiresAt             time.Time `json:"expires_at"`
	ExpectedPolicyVersion *int64    `json:"expected_policy_version"`
}

// CreateEmergencyException records the G1-03 scoped, time-boxed safety
// exception. It refuses when an unexpired explicit deny covers the scope, and
// evaluation applies it only after explicit denies have been evaluated (R4).
// Its approval object and action differ from G1-05, so approvals cannot be
// transplanted (DS-27). An alert is emitted after the transaction commits.
func (s *DataScopeService) CreateEmergencyException(ctx context.Context, req DataScopeEmergencyExceptionRequest) (*model.DataScopeEmergencyException, error) {
	now := s.now()
	if req.TenantID == "" || req.ScopeType == "" || req.ScopeID == "" || req.RequestedBy == "" || req.ApprovedBy == "" || req.ApprovalID == "" || req.ExpectedPolicyVersion == nil {
		return nil, httperr.BadRequest(40000, "emergency exception requires scope, requester, approver, approval and expected policy version")
	}
	if !model.IsDataScopeSelector(req.ScopeType) {
		return nil, httperr.BadRequest(40000, "unsupported emergency scope type")
	}
	if req.ScopeType == model.DataScopeSelectorTenant && req.ScopeID != req.TenantID {
		return nil, httperr.BadRequest(40000, "tenant emergency scope must be the current tenant")
	}
	if req.RequestedBy == req.ApprovedBy {
		return nil, httperr.New(403, httperr.CodeDataScopeApprovalRequired, "requester and approver must be different people")
	}
	if strings.TrimSpace(req.Reason) == "" {
		return nil, httperr.BadRequest(40000, "reason is required")
	}
	if !req.ExpiresAt.After(now) || req.ExpiresAt.After(now.Add(90*24*time.Hour)) {
		return nil, httperr.BadRequest(40000, "exception expiry must be in the future and within 90 days")
	}
	if err := s.bindings().VerifyTarget(ctx, req.TenantID, req.ScopeType, req.ScopeID); err != nil {
		return nil, err
	}
	objectID := DataScopeEmergencyExceptionObjectID(req.ScopeType, req.ScopeID)
	var result *model.DataScopeEmergencyException
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		approval, _, err := s.verifyApproval(ctx, tx, req.TenantID, req.ApprovalID, model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException, objectID)
		if err != nil {
			return err
		}
		// Two-person control: the exception requester must match the approval
		// requester and the approver must be someone else. An approval engine
		// that cannot present this evidence fails closed.
		if approval == nil || approval.RequesterID == "" || approval.RequesterID != req.RequestedBy ||
			approval.RequesterID == req.ApprovedBy || req.RequestedBy == req.ApprovedBy {
			return httperr.New(403, httperr.CodeDataScopeApprovalRequired, "emergency exception requires an approved two-person approval bound to the requester")
		}
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		if *req.ExpectedPolicyVersion != state.PolicyVersion {
			return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		grants, err := tx.ListDataScopeGrants(ctx, req.TenantID, "")
		if err != nil {
			return err
		}
		for _, g := range grants {
			if g.Effect != model.DataScopeEffectDeny {
				continue
			}
			if g.ExpiresAt != nil && !g.ExpiresAt.After(now) {
				continue
			}
			if g.SelectorType == model.DataScopeSelectorTenant && g.SelectorID == req.TenantID ||
				(g.SelectorType == req.ScopeType && g.SelectorID == req.ScopeID) {
				return httperr.New(403, httperr.CodeDataScopeEmergencyExceptionDenied, "emergency exception cannot override an explicit deny")
			}
		}
		ex := &model.DataScopeEmergencyException{
			ID: id.New(), TenantID: req.TenantID, ScopeType: req.ScopeType, ScopeID: req.ScopeID,
			ApprovalID: req.ApprovalID, Reason: strings.TrimSpace(req.Reason), ApprovedBy: req.ApprovedBy,
			RequestedBy: req.RequestedBy, ExpiresAt: req.ExpiresAt, PolicyVersion: state.PolicyVersion + 1,
			PolicySchemaVersion: model.DataScopePolicySchemaVersion, CreatedAt: now,
		}
		if err := tx.CreateDataScopeEmergencyException(ctx, ex); err != nil {
			return err
		}
		newVer, err := bumpDataScopeVersionTx(ctx, tx, req.TenantID, state.PolicyVersion, now, dataScopeAuditAppend{
			EventType: "data_scope.emergency_exception_created", Aggregate: "data_scope_emergency_exception", AggregateID: ex.ID,
			ActorID: req.RequestedBy, ApproverID: req.ApprovedBy, Reason: ex.Reason, ApprovalID: req.ApprovalID,
			Before: map[string]any{}, After: *ex, RequestID: id.New(), Source: "data_scope.exception",
		})
		if err != nil {
			return err
		}
		ex.PolicyVersion = newVer
		result = ex
		return nil
	})
	if err != nil {
		return nil, err
	}
	emitDataScopeAlert(ctx, notify.Event{
		ID: id.New(), Title: "DataScope emergency exception created", Severity: "critical",
		Type: "data_scope.emergency_exception.created", TenantID: result.TenantID,
		Resource: "data-scope-emergency-exception", ResourceID: result.ID, ObjectType: "data-scope-emergency-exception",
		Action: "created", ApprovalID: result.ApprovalID, OccurredAt: now,
		Detail: "A time-boxed G1-03 emergency exception is active; explicit denies remain enforced and expiry restores enforcing mode automatically.",
		Fields: map[string]string{
			"scope_type": result.ScopeType, "scope_id": result.ScopeID,
			"expires_at":     result.ExpiresAt.UTC().Format(time.RFC3339),
			"policy_version": strconv.FormatInt(result.PolicyVersion, 10),
		},
	})
	return result, nil
}

// DataScopeRelationHash is the canonical digest of an assistant's upstream
// dataset relation (sorted, de-duplicated dataset ids).
func DataScopeRelationHash(datasetIDs []string) string {
	clean := make([]string, 0, len(datasetIDs))
	seen := map[string]bool{}
	for _, d := range datasetIDs {
		d = strings.TrimSpace(d)
		if d != "" && !seen[d] {
			seen[d] = true
			clean = append(clean, d)
		}
	}
	sort.Strings(clean)
	sum := sha256.Sum256([]byte(strings.Join(clean, "\n")))
	return hex.EncodeToString(sum[:])
}

type DataScopeAssistantRelationRequest struct {
	TenantID              string
	AssistantID           string
	Source                string
	RelationHash          string
	RelationValidUntil    time.Time
	UpstreamRevision      string
	ActorID               string
	ExpectedPolicyVersion *int64
}

// BindAssistantRelation records the verified upstream relation (DS-32). A hash
// drift bumps the policy generation in the same transaction; evaluation fails
// closed when the relation is missing, expired or its observed hash differs.
func (s *DataScopeService) BindAssistantRelation(ctx context.Context, req DataScopeAssistantRelationRequest) (*model.DataScopeAssistantRelation, error) {
	now := s.now()
	if req.TenantID == "" || req.AssistantID == "" || len(req.RelationHash) != 64 || req.ExpectedPolicyVersion == nil {
		return nil, httperr.BadRequest(40000, "assistant relation requires tenant, assistant, sha256 hash and expected policy version")
	}
	if !req.RelationValidUntil.After(now) {
		return nil, httperr.BadRequest(40000, "relation validity must be in the future")
	}
	if req.RelationValidUntil.After(now.Add(s.relationMaxVerify())) {
		req.RelationValidUntil = now.Add(s.relationMaxVerify())
	}
	if err := s.bindings().VerifyTarget(ctx, req.TenantID, model.DataScopeSelectorAssistant, req.AssistantID); err != nil {
		return nil, err
	}
	var result *model.DataScopeAssistantRelation
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		if *req.ExpectedPolicyVersion != state.PolicyVersion {
			return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		old, err := tx.GetDataScopeAssistantRelation(ctx, req.TenantID, req.AssistantID)
		if err != nil {
			return err
		}
		verifiedAt := now
		rel := &model.DataScopeAssistantRelation{
			TenantID: req.TenantID, AssistantID: req.AssistantID, RelationHash: req.RelationHash,
			Source: req.Source, RelationStatus: model.DataScopeRelationVerified,
			RelationVerifiedAt: &verifiedAt, UpstreamRevision: req.UpstreamRevision,
			RelationValidUntil: req.RelationValidUntil,
			PolicyVersion:      state.PolicyVersion, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
			UpdatedAt: now,
		}
		if old != nil {
			rel.ID = old.ID
		}
		needsBump := old == nil || old.RelationHash != req.RelationHash ||
			old.RelationStatus != model.DataScopeRelationVerified ||
			old.PolicySchemaVersion != model.DataScopePolicySchemaVersion
		if needsBump {
			reason := "upstream assistant relation verified"
			if old != nil && old.RelationHash != req.RelationHash {
				reason = "upstream assistant relation changed"
			} else if old != nil && old.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
				reason = "relation schema upgraded to authorization.v2"
			} else if old != nil && old.RelationStatus != model.DataScopeRelationVerified {
				reason = "assistant relation re-verified against live upstream"
			}
			newVer, err := bumpDataScopeVersionTx(ctx, tx, req.TenantID, state.PolicyVersion, now, dataScopeAuditAppend{
				EventType: "data_scope.assistant_relation_bound", Aggregate: "data_scope_assistant_relation", AggregateID: req.AssistantID,
				ActorID: req.ActorID, Reason: reason, Before: map[string]any{}, After: *rel,
				RequestID: id.New(), Source: "data_scope.relation",
			})
			if err != nil {
				return err
			}
			rel.PolicyVersion = newVer
		}
		if err := tx.UpsertDataScopeAssistantRelation(ctx, rel); err != nil {
			return err
		}
		result = rel
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// MarkAssistantRelationUnverifiable records that live RAGFlow could not be
// read or parsed (DS-32). The relation is made unverifiable immediately; when
// a previously verified hash existed, the generation is bumped in the same
// transaction so cached projections and turn evidence stop being trusted.
func (s *DataScopeService) MarkAssistantRelationUnverifiable(ctx context.Context, tenantID, assistantID, actorID, reason string) (*model.DataScopeAssistantRelation, error) {
	now := s.now()
	if tenantID == "" || assistantID == "" {
		return nil, httperr.BadRequest(40000, "assistant relation requires tenant and assistant")
	}
	var result *model.DataScopeAssistantRelation
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		state, err := tx.GetDataScopeState(ctx, tenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		old, err := tx.GetDataScopeAssistantRelation(ctx, tenantID, assistantID)
		if err != nil {
			return err
		}
		if old == nil {
			return nil
		}
		hash := old.RelationHash
		source := old.Source
		if old.RelationStatus == model.DataScopeRelationUnverifiable &&
			old.PolicySchemaVersion == model.DataScopePolicySchemaVersion &&
			!old.RelationValidUntil.After(now) {
			result = old
			return nil
		}
		rel := &model.DataScopeAssistantRelation{
			TenantID: tenantID, AssistantID: assistantID, RelationHash: hash,
			Source: source, RelationStatus: model.DataScopeRelationUnverifiable,
			RelationVerifiedAt: nil, UpstreamRevision: "",
			RelationValidUntil: now,
			PolicyVersion:      state.PolicyVersion, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
			UpdatedAt: now,
		}
		rel.ID = old.ID
		needsBump := old.RelationStatus == model.DataScopeRelationVerified ||
			old.PolicySchemaVersion != model.DataScopePolicySchemaVersion
		if needsBump {
			if reason == "" {
				reason = "live upstream assistant relation could not be verified"
			}
			newVer, err := bumpDataScopeVersionTx(ctx, tx, tenantID, state.PolicyVersion, now, dataScopeAuditAppend{
				EventType: "data_scope.assistant_relation_unverifiable", Aggregate: "data_scope_assistant_relation", AggregateID: assistantID,
				ActorID: actorID, Reason: reason, Before: map[string]any{}, After: *rel,
				RequestID: id.New(), Source: "data_scope.relation",
			})
			if err != nil {
				return err
			}
			rel.PolicyVersion = newVer
		}
		if err := tx.UpsertDataScopeAssistantRelation(ctx, rel); err != nil {
			return err
		}
		result = rel
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type DataScopeTurnEvidenceRequest struct {
	TenantID                string
	ConversationID          string
	TurnID                  string
	ActorID                 string
	AssistantID             string
	TargetKind              string
	EvidenceMode            string
	AttributionCompleteness string
	DatasetIDs              []string
	Sources                 []DataScopeTurnEvidenceSource
	ACLSummaryJSON          string
	RelationValidUntil      *time.Time
	InputHash               string
	ValidUntil              time.Time
}

// RecordTurnEvidence stores the conservative turn snapshot used to re-verify
// historical answers (DS-24/DS-30). Any policy-generation change invalidates it.
func (s *DataScopeService) RecordTurnEvidence(ctx context.Context, req DataScopeTurnEvidenceRequest) (*model.DataScopeTurnEvidence, error) {
	now := s.now()
	if req.TenantID == "" || req.ConversationID == "" || req.TurnID == "" || req.ActorID == "" || !req.ValidUntil.After(now) {
		return nil, httperr.BadRequest(40000, "turn evidence requires tenant, conversation, turn, actor and future validity")
	}
	state, err := s.Store.GetDataScopeState(ctx, req.TenantID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return nil, httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
	}
	clean := make([]string, 0, len(req.DatasetIDs))
	seen := map[string]bool{}
	for _, d := range req.DatasetIDs {
		d = strings.TrimSpace(d)
		if d != "" && !seen[d] {
			seen[d] = true
			clean = append(clean, d)
		}
	}
	sort.Strings(clean)
	data, _ := json.Marshal(clean)
	mode := strings.TrimSpace(req.EvidenceMode)
	if mode == "" {
		mode = TurnEvidenceModePassthrough
	}
	if mode != TurnEvidenceModePassthrough && mode != TurnEvidenceModeNativeSearch {
		return nil, httperr.BadRequest(40000, "turn evidence mode is invalid")
	}
	completeness := strings.TrimSpace(req.AttributionCompleteness)
	if completeness == "" {
		completeness = TurnEvidenceUnknown
	}
	if completeness != TurnEvidenceComplete && completeness != TurnEvidencePartial && completeness != TurnEvidenceUnknown {
		return nil, httperr.BadRequest(40000, "turn evidence attribution completeness is invalid")
	}
	sources, err := canonicalTurnEvidenceSources(req.Sources)
	if err != nil {
		return nil, err
	}
	sourceData, _ := json.Marshal(sources)
	aclSummary := strings.TrimSpace(req.ACLSummaryJSON)
	if aclSummary == "" {
		aclSummary = "{}"
	}
	ev := &model.DataScopeTurnEvidence{
		ID: id.New(), TenantID: req.TenantID, ConversationID: req.ConversationID, TurnID: req.TurnID,
		ActorID: req.ActorID, AssistantID: strings.TrimSpace(req.AssistantID),
		TargetKind: strings.TrimSpace(req.TargetKind), EvidenceMode: mode,
		AttributionCompleteness: completeness, DatasetIDsJSON: string(data),
		SourcesJSON: string(sourceData), ACLSummaryJSON: aclSummary,
		RelationValidUntil: req.RelationValidUntil, PolicyVersion: state.PolicyVersion,
		PolicySchemaVersion: state.PolicySchemaVersion, InputHash: req.InputHash,
		ValidUntil: req.ValidUntil, CreatedAt: now,
	}
	if ev.InputHash == "" {
		ev.InputHash = turnEvidenceHashHex("turn:" + req.TenantID + "\x00" + req.ConversationID + "\x00" + req.TurnID + "\x00" + req.ActorID)
	}
	ev.EvidenceDigest = turnEvidenceDigest(req.TenantID, req.ConversationID, req.TurnID, req.ActorID, ev)
	if state.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
		return nil, httperr.BadRequest(40000, "policy schema is not authorization.v2")
	}
	if err := s.Store.CreateDataScopeTurnEvidence(ctx, ev); err != nil {
		if isUniqueViolation(err) {
			return nil, httperr.New(409, httperr.CodeDataScopeGrantConflict, "turn evidence already exists for this turn")
		}
		return nil, err
	}
	return ev, nil
}

// VerifyTurnEvidence re-checks a historical turn: the snapshot must exist, be
// unexpired, match the actor, dataset set and input digest, and still belong to
// the current policy generation. Otherwise it fails closed.
func (s *DataScopeService) VerifyTurnEvidence(ctx context.Context, tenantID, conversationID, turnID, actorID string, datasetIDs []string, inputHash string) (bool, string, error) {
	now := s.now()
	state, err := s.Store.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return false, "", err
	}
	if state == nil {
		return false, model.DataScopeReasonStateMissing, nil
	}
	ev, err := s.Store.GetDataScopeTurnEvidence(ctx, tenantID, conversationID, turnID)
	if err != nil {
		return false, "", err
	}
	if ev == nil || !ev.ValidUntil.After(now) || ev.ActorID != actorID ||
		ev.PolicyVersion != state.PolicyVersion || ev.PolicySchemaVersion != model.DataScopePolicySchemaVersion ||
		(state.PolicySchemaVersion != model.DataScopePolicySchemaVersion) ||
		(ev.InputHash != "" && inputHash != "" && ev.InputHash != inputHash) ||
		(ev.EvidenceDigest == "" && ev.SourcesJSON != "" && ev.SourcesJSON != "[]" && ev.SourcesJSON != "{}") {
		return false, model.DataScopeReasonEvidenceUnverified, nil
	}
	if ev.EvidenceDigest != "" && ev.EvidenceDigest != turnEvidenceDigest(tenantID, conversationID, turnID, actorID, ev) {
		return false, model.DataScopeReasonEvidenceUnverified, nil
	}
	want := append([]string(nil), datasetIDs...)
	clean := make([]string, 0, len(want))
	seen := map[string]bool{}
	for _, d := range want {
		d = strings.TrimSpace(d)
		if d != "" && !seen[d] {
			seen[d] = true
			clean = append(clean, d)
		}
	}
	sort.Strings(clean)
	wantJSON, _ := json.Marshal(clean)
	if string(wantJSON) != ev.DatasetIDsJSON {
		return false, model.DataScopeReasonEvidenceUnverified, nil
	}
	return true, model.DataScopeReasonAllowed, nil
}

// RequirePassthroughEligible is the route-level guard for G1-05: callers that
// want a document-level passthrough path must first prove eligibility or hold an
// approved exception. It returns 41312 so the refusal is translatable.
func (s *DataScopeService) RequirePassthroughEligible(ctx context.Context, tenantID, datasetID, assistantID string) (*DataScopePassthroughEligibility, error) {
	el, err := s.EvaluatePassthroughEligibility(ctx, tenantID, datasetID, assistantID)
	if err != nil {
		return nil, err
	}
	if !el.Eligible {
		return el, httperr.New(403, httperr.CodeDataScopePassthroughIneligible, "passthrough requires provable dataset-only isolation or an approved exception")
	}
	return el, nil
}

// RequireTurnEvidence converts a failed turn-evidence verification into the
// frozen refusal 41314; callers must not serve a historical answer whose
// snapshot is missing, expired, mismatched or from an older policy generation.
func (s *DataScopeService) RequireTurnEvidence(ctx context.Context, tenantID, conversationID, turnID, actorID string, datasetIDs []string, inputHash string) error {
	ok, _, err := s.VerifyTurnEvidence(ctx, tenantID, conversationID, turnID, actorID, datasetIDs, inputHash)
	if err != nil {
		return err
	}
	if !ok {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence is missing, expired, mismatched, or from a stale policy generation")
	}
	return nil
}
