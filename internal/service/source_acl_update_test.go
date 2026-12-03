package service

// doc/306 §11.8 (P1b): the fast channel. These guards cover the three ways the write path
// can be wrong in a way nobody notices — an ACL change that quietly becomes new knowledge,
// a snapshot hash that moves with the order of its principals, and a tightening that is
// recorded but not actually enforced by the retrieval gate.

import (
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestIncrementalBatchProjectsACLUpdateWithoutCreatingARevision is S5's ACL stream, now on
// the P1b write path: the observation becomes a projection and a tracked delivery, and still
// no content revision.
//
// The three assertions are the three ways this could have gone wrong:
//   - the ledger keeps exactly the one revision the upload created, because an ACL change is
//     not new knowledge (an extra row would re-parse a document to change its audience);
//   - the projection carries the normalized snapshot hash, which is what the Worker compares
//     against the event's `source_fingerprint` and what proves the tightening is the one that
//     was announced;
//   - the delivery was recorded in the *ACL* stream, not the content one, so it cannot
//     compete with a content change for the source key's open slot.
func TestIncrementalBatchProjectsACLUpdateWithoutCreatingARevision(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("alpha")); err != nil {
		t.Fatalf("upload: %v", err)
	}
	ledger, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
	if err != nil || ledger == nil {
		t.Fatalf("ledger after upload = %v, %v", ledger, err)
	}

	// Deliberately unsorted and duplicated: the snapshot is hashed, and a hash of "the same
	// permission set in a different order" would read as a different ACL.
	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{{
		Operation: "acl_update", SourceKey: sourceKey,
		ACL: []string{"user:alice", "group:legal", "user:alice"},
	}}, IncrementalBatchOptions{Snapshot: false})
	if err != nil {
		t.Fatalf("acl_update: %v", err)
	}
	if len(result.Failures) != 0 || result.ACLUpdated != 1 {
		t.Fatalf("result = %+v, want exactly one projected acl update", result)
	}
	if result.Added+result.Changed+result.Moved+result.Removed != 0 {
		t.Fatalf("an ACL observation counted as a content change: %+v", result)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("an ACL observation created %d ledger rows: %+v", len(rows), rows)
	}

	projection, err := svc.Store.GetSourceACLProjection(ctx, tenant.ID, dataset.ID, ledger.RAGFlowDocumentID)
	if err != nil || projection == nil {
		t.Fatalf("projection = %v, %v", projection, err)
	}
	if projection.Mode != model.ACLModeInherit || projection.ACLStatus != model.ACLStatusActive {
		t.Fatalf("projection = mode %q status %q, want inherit/active", projection.Mode, projection.ACLStatus)
	}
	want := model.ACLPrincipalSnapshotHash([]string{"group:legal", "user:alice"})
	if projection.ACLHash != want {
		t.Fatalf("acl_hash = %q, want the normalized snapshot hash %q", projection.ACLHash, want)
	}
	decoded := decodeACLPrincipals(*projection)
	if len(decoded.AllowPrincipals) != 2 || decoded.AllowPrincipals[0] != "group:legal" || decoded.AllowPrincipals[1] != "user:alice" {
		t.Fatalf("allow principals = %v, want the sorted, de-duplicated snapshot", decoded.AllowPrincipals)
	}

	events, err := svc.Store.ListOpenChangeEvents(ctx, tenant.ID, dataset.ID, connectorSourceKeyHash(sourceKey))
	if err != nil {
		t.Fatalf("open events: %v", err)
	}
	if len(events) != 1 || events[0].Op != model.ChangeOpACLUpdate || model.ChangeStreamOf(events[0].Op) != model.ChangeStreamACL {
		t.Fatalf("open events = %+v, want one acl_update in the acl stream", events)
	}
	if events[0].SourceFingerprint != want {
		t.Fatalf("event fingerprint = %q, want the projection's hash %q", events[0].SourceFingerprint, want)
	}

	// A payload without principals is a different mistake, and it says which one.
	result, err = svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{{
		Operation: "acl_update", SourceKey: sourceKey,
	}}, IncrementalBatchOptions{Snapshot: false})
	if err != nil {
		t.Fatalf("acl_update without principals: %v", err)
	}
	if len(result.Failures) != 1 || !strings.Contains(result.Failures[0].Error, "acl principals") {
		t.Fatalf("refusal for a missing payload = %+v", result.Failures)
	}
}

// TestACLUpdateDeduplicatesTheSameSnapshotButNotADifferentOne pins the ACL stream's version
// of the A→B→A question, answered differently from content on purpose: the ACL's published
// state is the projection row itself, so re-observing a snapshot that is already in force is
// one delivery, while moving to a different snapshot is a second one.
func TestACLUpdateDeduplicatesTheSameSnapshotButNotADifferentOne(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:2"
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("alpha")); err != nil {
		t.Fatalf("upload: %v", err)
	}
	first, err := svc.ApplySourceACLUpdate(ctx, tenant.ID, "admin", dataset.ID, sourceKey, []string{"group:legal"})
	if err != nil {
		t.Fatalf("first acl update: %v", err)
	}
	if first.EventReused {
		t.Fatalf("the first observation reused a delivery: %+v", first)
	}
	again, err := svc.ApplySourceACLUpdate(ctx, tenant.ID, "admin", dataset.ID, sourceKey, []string{" group:legal "})
	if err != nil {
		t.Fatalf("repeated acl update: %v", err)
	}
	if !again.EventReused || again.ChangeEventID != first.ChangeEventID {
		t.Fatalf("repeated snapshot = %+v, want the same delivery %q", again, first.ChangeEventID)
	}
	if again.ACLHash != first.ACLHash {
		t.Fatalf("whitespace changed the snapshot hash: %q vs %q", again.ACLHash, first.ACLHash)
	}
	second, err := svc.ApplySourceACLUpdate(ctx, tenant.ID, "admin", dataset.ID, sourceKey, []string{"group:finance"})
	if err != nil {
		t.Fatalf("second acl update: %v", err)
	}
	if second.EventReused || second.ChangeEventID == first.ChangeEventID {
		t.Fatalf("a different snapshot reused the previous delivery: %+v", second)
	}
	if second.ACLHash == first.ACLHash {
		t.Fatal("two different snapshots hashed equal")
	}
}

// TestACLUpdateRequiresARevisionToProtect is the refusal that keeps a caller from believing a
// tightening was applied to a document that does not exist.
func TestACLUpdateRequiresARevisionToProtect(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{{
		Operation: "acl_update", SourceKey: "connector:policy:missing", ACL: []string{"group:legal"},
	}}, IncrementalBatchOptions{Snapshot: false})
	if err != nil {
		t.Fatalf("acl_update: %v", err)
	}
	if len(result.Failures) != 1 || result.ACLUpdated != 0 {
		t.Fatalf("result = %+v, want one refusal and no projection", result)
	}
	if !strings.Contains(result.Failures[0].Error, "requires a revision") {
		t.Fatalf("refusal = %q, want it to name the missing revision", result.Failures[0].Error)
	}
}

// TestACLUpdateNarrowsTheRetrievalGateBeforeAnyContentIsPublished is doc/306 §11.8's actual
// promise, and the reason the projection is a separate table: the tightening must be able to
// deny a reader *now*, not after the next revision is parsed, evaluated and published.
//
// The gate is exercised through the real `allows` decision and a real projection row, so what
// this pins is the join the two halves make — normalize/hash on write, principal match on read
// — not a hand-built map.
func TestACLUpdateNarrowsTheRetrievalGateBeforeAnyContentIsPublished(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:3"
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("alpha")); err != nil {
		t.Fatalf("upload: %v", err)
	}
	ledger, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
	if err != nil || ledger == nil {
		t.Fatalf("ledger = %v, %v", ledger, err)
	}
	if ledger.State != model.IncrementalStateParsing {
		t.Fatalf("revision state = %q, want a revision that is not published yet", ledger.State)
	}
	if _, err := svc.ApplySourceACLUpdate(ctx, tenant.ID, "admin", dataset.ID, sourceKey, []string{"user:alice"}); err != nil {
		t.Fatalf("acl update: %v", err)
	}
	stored, err := svc.Store.GetSourceACLProjection(ctx, tenant.ID, dataset.ID, ledger.RAGFlowDocumentID)
	if err != nil || stored == nil {
		t.Fatalf("projection = %v, %v", stored, err)
	}
	scopeFor := func(principal string) *knowledgeACLScope {
		return &knowledgeACLScope{
			evaluated: true,
			policies: []datasetACLPolicyView{{
				Mode: model.ACLModeInherit, MaxStaleSeconds: 3600,
			}},
			projections: map[string]model.SourceACLProjection{
				stored.RAGFlowDocumentID: decodeACLPrincipals(*stored),
			},
			principal: principal,
			now:       time.Now().UTC(),
		}
	}
	if decision := scopeFor("user:alice").allows(ledger.RAGFlowDocumentID); !decision.Allow {
		t.Fatalf("alice was denied by an allow list that names her: %+v", decision)
	}
	if decision := scopeFor("user:bob").allows(ledger.RAGFlowDocumentID); decision.Allow {
		t.Fatalf("bob was allowed by alice's allow list: %+v", decision)
	}
	// A document with no projection at all is not readable under `inherit`: the write path
	// writes before any content is published, so "missing" means "not yet observed", and that
	// cannot be read as "everyone".
	if decision := scopeFor("user:alice").allows("engine-doc-without-projection"); decision.Allow {
		t.Fatalf("an unprojected document was allowed: %+v", decision)
	}
}
