package service

// ScenarioID: SC-306-P1A
//
// doc/306 §11.8: the ACL gate sits between the active-version filter and Rerank,
// and each mode has exactly one fail-closed case that is easy to get wrong in the
// friendly direction:
//
//	inherit + no projection      → not allowed (cannot prove the read)
//	inherit + empty allow list   → not allowed (empty means nobody)
//	inherit + outdated in-window → allowed (the stale copy is still a fact)
//	public  + no evidence        → not allowed (public needs a fact behind it)
//	restricted                   → allowed (dataset membership was already checked)

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

func aclTestScope(policy datasetACLPolicyView, principal string, rows ...model.SourceACLProjection) *knowledgeACLScope {
	scope := &knowledgeACLScope{
		policies:    []datasetACLPolicyView{policy},
		projections: make(map[string]model.SourceACLProjection, len(rows)),
		principal:   principal,
		now:         time.Now().UTC(),
		evaluated:   aclModeRank(policy.Mode) > 1,
	}
	for _, row := range rows {
		scope.projections[row.RAGFlowDocumentID] = decodeACLPrincipals(row)
	}
	return scope
}

func TestACLInheritFailsClosedOnAnythingItCannotProve(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name      string
		principal string
		row       *model.SourceACLProjection
		want      bool
		reason    string
	}{
		{
			name: "no projection", principal: "user-1",
			want: false, reason: "acl_no_projection",
		},
		{
			name: "unreadable source", principal: "user-1",
			row: &model.SourceACLProjection{
				RAGFlowDocumentID: "rf-1", Mode: model.ACLModeInherit,
				ACLStatus: model.ACLStatusUnavailable, ACLObservedAt: now,
				AllowPrincipalsJSON: `["user-1"]`,
			},
			want: false, reason: "acl_unavailable",
		},
		{
			name: "empty allow list means nobody", principal: "user-1",
			row: &model.SourceACLProjection{
				RAGFlowDocumentID: "rf-1", Mode: model.ACLModeInherit,
				ACLStatus: model.ACLStatusActive, ACLObservedAt: now,
				AllowPrincipalsJSON: `[]`,
			},
			want: false, reason: "acl_not_allowed",
		},
		{
			name: "deny wins over allow", principal: "user-1",
			row: &model.SourceACLProjection{
				RAGFlowDocumentID: "rf-1", Mode: model.ACLModeInherit,
				ACLStatus: model.ACLStatusActive, ACLObservedAt: now,
				AllowPrincipalsJSON: `["user-1"]`, DenyPrincipalsJSON: `["user-1"]`,
			},
			want: false, reason: "acl_denied",
		},
		{
			name: "allow listed principal", principal: "user-1",
			row: &model.SourceACLProjection{
				RAGFlowDocumentID: "rf-1", Mode: model.ACLModeInherit,
				ACLStatus: model.ACLStatusActive, ACLObservedAt: now,
				AllowPrincipalsJSON: `["user-1"]`,
			},
			want: true,
		},
		{
			name: "no principal at all", principal: "",
			row: &model.SourceACLProjection{
				RAGFlowDocumentID: "rf-1", Mode: model.ACLModeInherit,
				ACLStatus: model.ACLStatusActive, ACLObservedAt: now,
				AllowPrincipalsJSON: `["user-1"]`,
			},
			want: false, reason: "acl_principal_unknown",
		},
		{
			name: "stale outdated projection", principal: "user-1",
			row: &model.SourceACLProjection{
				RAGFlowDocumentID: "rf-1", Mode: model.ACLModeInherit,
				ACLStatus: model.ACLStatusOutdated, ACLObservedAt: now.Add(-48 * time.Hour),
				AllowPrincipalsJSON: `["user-1"]`,
			},
			want: false, reason: "acl_stale",
		},
		{
			name: "outdated but inside the window", principal: "user-1",
			row: &model.SourceACLProjection{
				RAGFlowDocumentID: "rf-1", Mode: model.ACLModeInherit,
				ACLStatus: model.ACLStatusOutdated, ACLObservedAt: now.Add(-30 * time.Minute),
				AllowPrincipalsJSON: `["user-1"]`,
			},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scope := aclTestScope(datasetACLPolicyView{
				Mode: model.ACLModeInherit, MaxStaleSeconds: 3600,
			}, tc.principal)
			if tc.row != nil {
				row := *tc.row
				if row.ACLEffectiveAt.IsZero() {
					row.ACLEffectiveAt = row.ACLObservedAt
				}
				scope.projections[row.RAGFlowDocumentID] = decodeACLPrincipals(row)
			}
			decision := scope.allows("rf-1")
			if decision.Allow != tc.want {
				t.Fatalf("allows = %v, want %v (reason %q)", decision.Allow, tc.want, decision.Reason)
			}
			if !tc.want && tc.reason != "" && decision.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", decision.Reason, tc.reason)
			}
		})
	}
}

// TestACLPublicNeedsEvidenceAndRestrictedDoesNotRead the two modes that are not
// per-principal. `public` without evidence is the exact shape of a grant nobody can
// justify, and `restricted` must stay a no-op so shipping this did not require
// touching every existing dataset.
func TestACLPublicNeedsEvidenceAndRestrictedDoesNotRead(t *testing.T) {
	now := time.Now().UTC()
	public := aclTestScope(datasetACLPolicyView{Mode: model.ACLModePublic, MaxStaleSeconds: 3600}, "", model.SourceACLProjection{
		RAGFlowDocumentID: "rf-1", Mode: model.ACLModePublic, ACLStatus: model.ACLStatusActive,
		ACLObservedAt: now, ACLEffectiveAt: now,
	})
	if decision := public.allows("rf-1"); decision.Allow || decision.Reason != "acl_public_without_evidence" {
		t.Fatalf("public without evidence = %+v", decision)
	}
	backed := aclTestScope(datasetACLPolicyView{Mode: model.ACLModePublic, MaxStaleSeconds: 3600}, "", model.SourceACLProjection{
		RAGFlowDocumentID: "rf-1", Mode: model.ACLModePublic, ACLStatus: model.ACLStatusActive,
		ACLObservedAt: now, ACLEffectiveAt: now, PublicEvidence: "policy:public-website",
	})
	if decision := backed.allows("rf-1"); !decision.Allow {
		t.Fatalf("public with evidence = %+v", decision)
	}
	restricted := aclTestScope(datasetACLPolicyView{Mode: model.ACLModeRestricted}, "user-1")
	if restricted.evaluated {
		t.Fatal("restricted must not mark the gate as evaluated")
	}
}

// TestACLGateRunsInsideTheOverFetchLoop is the wiring assertion for the ordering
// `召回 → Active → ACL → Rerank`: a page whose head is permission-blocked must be
// refilled rather than returned short, exactly like a page of superseded revisions.
func TestACLGateRunsInsideTheOverFetchLoop(t *testing.T) {
	ctx := context.Background()
	provider := &activeVersionProvider{}
	svc := &Service{RAGFlow: provider}
	scope := aclTestScope(datasetACLPolicyView{
		Mode: model.ACLModeInherit, MaxStaleSeconds: 3600,
	}, "user-1")
	now := time.Now().UTC()
	scope.projections["rf-allowed"] = decodeACLPrincipals(model.SourceACLProjection{
		RAGFlowDocumentID: "rf-allowed", Mode: model.ACLModeInherit,
		ACLStatus: model.ACLStatusActive, ACLObservedAt: now, ACLEffectiveAt: now,
		AllowPrincipalsJSON: `["user-1"]`,
	})
	activeScope := newKnowledgeActiveVersionScope(nil)
	activeScope.acl = scope

	provider.page = func(req ragflow.RetrieveDatasetsRequest) []map[string]interface{} {
		if req.PageSize <= 2 {
			// The head of the ranking is entirely unreadable for this principal.
			return []map[string]interface{}{
				chunkOf("rf-blocked", "secret one"), chunkOf("rf-blocked", "secret two"),
			}
		}
		return []map[string]interface{}{
			chunkOf("rf-blocked", "secret one"), chunkOf("rf-blocked", "secret two"),
			chunkOf("rf-allowed", "allowed one"), chunkOf("rf-allowed", "allowed two"),
		}
	}
	page, filter, err := svc.retrieveWithActiveVersions(ctx, activeScope, 2,
		func(size int) ragflow.RetrieveDatasetsRequest {
			return ragflow.RetrieveDatasetsRequest{Question: "q", Page: 1, PageSize: size}
		})
	if err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	if len(page.Chunks) != 2 {
		t.Fatalf("kept %d chunk(s), want 2: the ACL gate must refill instead of shortening the page", len(page.Chunks))
	}
	for _, chunk := range page.Chunks {
		if valueString(chunk["document_id"]) != "rf-allowed" {
			t.Fatalf("blocked chunk survived: %v", chunk["document_id"])
		}
	}
	if !filter.OverFetched || filter.Rounds < 2 {
		t.Fatalf("over-fetch not exercised: rounds=%d over_fetched=%v", filter.Rounds, filter.OverFetched)
	}
	if filter.ACLDropped != 2 {
		t.Fatalf("acl_dropped = %d, want 2 (the last round's blocked rows)", filter.ACLDropped)
	}
	if filter.Dropped != 0 {
		t.Fatalf("active-version dropped = %d, want 0: the two counters must not be merged", filter.Dropped)
	}
	if filter.Partial {
		t.Fatal("a refilled page is not partial")
	}
}

// TestRestrictedPolicyAddsNoReads: shipping the ACL gate must not add a query for
// the (majority) datasets that never asked for an ACL. A projection read here would
// be a cost with no decision behind it.
func TestRestrictedPolicyAddsNoReads(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	datasetID := createKnowledgeStrategyDataset(t, svc, tenant, project)
	scope, err := svc.loadKnowledgeActiveVersionScope(ctx, tenant, datasetID, user)
	if err != nil {
		t.Fatalf("load scope: %v", err)
	}
	if scope.acl == nil || scope.acl.evaluated {
		t.Fatalf("default policy should leave the ACL gate unevaluated: %+v", scope.acl)
	}
	verdict := scope.apply([]map[string]interface{}{chunkOf("rf-anything", "text")})
	if len(verdict.Kept) != 1 || verdict.ACLDropped != 0 {
		t.Fatalf("restricted gate dropped something: %+v", verdict)
	}
}

// TestACLPolicyRejectsPublicWithoutEvidence is the service-level half of the rule:
// the request must fail at write time, not be sanitised into something that looks
// public but is not.
func TestACLPolicyRejectsPublicWithoutEvidence(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user := id.New(), id.New()
	datasetID := id.New()
	seedScanBatchDataset(t, svc, tenant, datasetID)
	connector := seedScanBatchConnector(t, svc, tenant, id.New(), datasetID, "http://127.0.0.1:1", "")
	if _, err := svc.PutConnectorACLPolicy(ctx, tenant, user, connector.ID, ACLPolicyInput{
		Mode: model.ACLModePublic, Reason: "go public",
	}); err == nil {
		t.Fatal("mode=public without public_evidence was accepted")
	}
	policy, err := svc.PutConnectorACLPolicy(ctx, tenant, user, connector.ID, ACLPolicyInput{
		Mode: model.ACLModePublic, Reason: "go public", PublicEvidence: "website:about",
	})
	if err != nil {
		t.Fatalf("put policy: %v", err)
	}
	if policy.EffectiveMode() != model.ACLModePublic || policy.PublicEvidence != "website:about" {
		t.Fatalf("stored policy = %+v", policy)
	}
	// A mode change without a reason is an audit row that explains nothing.
	if _, err := svc.PutConnectorACLPolicy(ctx, tenant, user, connector.ID, ACLPolicyInput{
		Mode: model.ACLModeRestricted,
	}); err == nil {
		t.Fatal("mode change without a reason was accepted")
	}
	// Re-asserting the same mode is not a change, so no reason is required.
	if _, err := svc.PutConnectorACLPolicy(ctx, tenant, user, connector.ID, ACLPolicyInput{
		Mode: model.ACLModePublic, PublicEvidence: "website:about",
	}); err != nil {
		t.Fatalf("re-asserting the same mode should not need a reason: %v", err)
	}
}
