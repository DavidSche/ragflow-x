package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func TestDataScopeTurnEvidenceChainRechecksSourcesAndACL(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	grant := func(resource, selector, value string, version int64) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, resource, selector, value, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, version,
			model.DataScopeSubjectUser, actorID, resource, selector, value, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s: %v", value, err)
		}
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	grant(model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", state.PolicyVersion)

	sources := []DataScopeTurnEvidenceSource{{
		Kind: TurnEvidenceSourceRetrieval, DatasetID: "rag-biz-1", DocumentID: "rf-doc-1", ChunkID: "chunk-1",
	}}
	extras := TurnEvidenceExtras{
		AssistantID: "chat-biz-1", TargetKind: "chat", Mode: TurnEvidenceModeNativeSearch,
		AttributionCompleteness: TurnEvidenceComplete, Sources: sources,
	}
	if err := svc.recordBusinessTurnEvidenceChain(ctx, tenantID, actorID, "chat", "chat-biz-1", "session-1", "req-1", []string{"rag-biz-1"}, extras); err != nil {
		t.Fatalf("record chain: %v", err)
	}
	ev, err := svc.Store.GetLatestDataScopeTurnEvidence(ctx, tenantID, "session-1")
	if err != nil || ev == nil {
		t.Fatalf("latest evidence: %+v, %v", ev, err)
	}
	if ev.EvidenceMode != TurnEvidenceModeNativeSearch || ev.AttributionCompleteness != TurnEvidenceComplete || ev.EvidenceDigest == "" {
		t.Fatalf("unexpected recorded evidence: %+v", ev)
	}
	if err := svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-biz-1", "session-1", []string{"rag-biz-1"}); err != nil {
		t.Fatalf("matching continuation: %v", err)
	}

	// A document-level ACL projection change invalidates the recorded summary,
	// even when the source ACL path itself would remain fail-open.
	if err := svc.Store.UpsertSourceACLProjection(ctx, &model.SourceACLProjection{
		ID: "proj-chain-1", TenantID: tenantID, DatasetID: "link-biz-1", RAGFlowDocumentID: "rf-doc-1",
		Mode: model.ACLModeInherit, ACLStatus: model.ACLStatusActive,
		ACLHash: "acl-hash-1", AllowPrincipalsJSON: `["someone"]`, ACLObservedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("projection: %v", err)
	}
	err = svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-biz-1", "session-1", []string{"rag-biz-1"})
	if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("ACL summary drift = %v, want 41314", err)
	}

	// Passthrough turns cannot claim complete attribution.
	if got := deriveAttributionCompleteness(TurnEvidenceModePassthrough, sources); got != TurnEvidenceUnknown {
		t.Fatalf("passthrough completeness = %q, want unknown", got)
	}
	_ = approverID
}

func TestDataScopeTurnAttachmentEvidenceRechecksAuthoritativeConsume(t *testing.T) {
	svc, _, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	// Make the fixture's target context explicitly internal so attachment
	// evidence is within the lifecycle sensitivity ceiling until the test raises it.
	link, err := svc.Store.GetDatasetLink(ctx, tenantID, "link-biz-1")
	if err != nil || link == nil {
		t.Fatalf("load fixture dataset: %+v, %v", link, err)
	}
	link.Sensitivity = model.SensitivityInternal
	expected := link.GovernanceVersion
	link.GovernanceVersion++
	if _, err := svc.Store.UpdateDatasetGovernance(ctx, link, expected); err != nil {
		t.Fatalf("set fixture sensitivity internal: %v", err)
	}
	seedGateSensitivityOrigin(t, svc, tenantID, link.ID, model.GovernanceStateConfirmed)

	verify := func(suffix string, mutate func(*model.AttachmentTicket, *model.AttachmentConsumeRequest, *model.AttachmentResultSnapshot)) error {
		ticketID := "ticket-att-" + suffix
		fileID := "file-att-" + suffix
		consumeID := "consume-att-" + suffix
		resultID := "result-att-" + suffix
		sessionID := "session-att-" + suffix
		digest := "digest-att-" + suffix
		expires := now.Add(time.Hour)
		resultExpires := now.Add(24 * time.Hour)
		ticket := &model.AttachmentTicket{
			TicketID: ticketID, TenantID: tenantID, ActorID: actorID,
			Purpose: model.AttachmentPurposeChat, AppID: "chat-biz-1", FileID: fileID,
			FileMetaJSON: `{"session_id":"` + sessionID + `"}`, ContentDigest: "content-digest",
			ExtractionDigest: "extract-digest", ExtractionVersion: "g2-extract-v1",
			ExtractionState: model.AttachmentExtractionExtracted, State: model.AttachmentTicketStateConsumed,
			IssuedAt: now, ExpiresAt: expires, ConsumedAt: &now,
			ConsumeRequestID: consumeID, CleanupState: model.AttachmentCleanupPending,
			CreatedAt: now, UpdatedAt: now,
		}
		consume := &model.AttachmentConsumeRequest{
			ConsumeID: consumeID, TenantID: tenantID, ActorID: actorID,
			Purpose: model.AttachmentPurposeChat, AppID: "chat-biz-1", RequestedSessionID: sessionID,
			IdempotencyKey: "idem-" + suffix, QuestionHash: "question-hash", TicketSetDigest: "ticket-set",
			State: model.AttachmentConsumeStateSucceeded, ResultRef: resultID,
			ResultExpiresAt: &resultExpires, ProcessingStartedAt: now, LastHeartbeatAt: now,
			CreatedAt: now, CompletedAt: &now,
		}
		sources, _ := json.Marshal([]DataScopeTurnEvidenceSource{{
			Kind: TurnEvidenceSourceAttachment, FileID: fileID, TicketDigest: digest,
			AssistantID: "chat-biz-1", SessionID: sessionID, Status: "consumed",
		}})
		snapshot := &model.AttachmentResultSnapshot{
			ResultID: resultID, TenantID: tenantID, ActorID: actorID,
			Purpose: model.AttachmentPurposeChat, AppID: "chat-biz-1", SessionID: sessionID,
			ConsumeID: consumeID, ResultJSON: "{}", ResultDigest: "result-digest",
			EvidenceSourcesJS: string(sources), ExpiresAt: resultExpires, CreatedAt: now,
		}
		if mutate != nil {
			mutate(ticket, consume, snapshot)
		}
		if err := svc.Store.CreateAttachmentTicket(ctx, ticket); err != nil {
			t.Fatalf("seed ticket %s: %v", suffix, err)
		}
		if err := svc.Store.CreateAttachmentConsumeRequest(ctx, consume); err != nil {
			t.Fatalf("seed consume %s: %v", suffix, err)
		}
		if err := svc.Store.CreateAttachmentResultSnapshot(ctx, snapshot); err != nil {
			t.Fatalf("seed snapshot %s: %v", suffix, err)
		}
		src := DataScopeTurnEvidenceSource{
			Kind: TurnEvidenceSourceAttachment, FileID: fileID, Filename: "a.txt",
			TicketDigest: digest, CreatedBy: actorID, AssistantID: "chat-biz-1",
			SessionID: sessionID, Status: "consumed", ExpiresAt: &expires,
		}
		return svc.verifyTurnAttachmentSource(ctx, tenantID, actorID, "chat", "chat-biz-1", sessionID, src)
	}

	if err := verify("valid", nil); err != nil {
		t.Fatalf("valid attachment evidence rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*model.AttachmentTicket, *model.AttachmentConsumeRequest, *model.AttachmentResultSnapshot)
	}{
		{"ticket-owned-by-other-actor", func(ticket *model.AttachmentTicket, _ *model.AttachmentConsumeRequest, _ *model.AttachmentResultSnapshot) {
			ticket.ActorID = "other-user"
		}},
		{"ticket-bound-to-other-app", func(ticket *model.AttachmentTicket, _ *model.AttachmentConsumeRequest, _ *model.AttachmentResultSnapshot) {
			ticket.AppID = "other-chat"
		}},
		{"consume-bound-to-other-session", func(_ *model.AttachmentTicket, consume *model.AttachmentConsumeRequest, _ *model.AttachmentResultSnapshot) {
			consume.RequestedSessionID = "other-session"
		}},
		{"consume-not-succeeded", func(_ *model.AttachmentTicket, consume *model.AttachmentConsumeRequest, _ *model.AttachmentResultSnapshot) {
			consume.State = model.AttachmentConsumeStateFailed
		}},
		{"ticket-cleaned-up", func(ticket *model.AttachmentTicket, _ *model.AttachmentConsumeRequest, _ *model.AttachmentResultSnapshot) {
			ticket.CleanupState = model.AttachmentCleanupDone
		}},
		{"consume-retention-expired", func(_ *model.AttachmentTicket, consume *model.AttachmentConsumeRequest, _ *model.AttachmentResultSnapshot) {
			past := time.Now().UTC().Add(-time.Minute)
			consume.ResultExpiresAt = &past
		}},
		{"snapshot-retention-expired", func(_ *model.AttachmentTicket, _ *model.AttachmentConsumeRequest, snapshot *model.AttachmentResultSnapshot) {
			snapshot.ExpiresAt = time.Now().UTC().Add(-time.Minute)
		}},
		{"snapshot-digest-mismatch", func(_ *model.AttachmentTicket, _ *model.AttachmentConsumeRequest, snapshot *model.AttachmentResultSnapshot) {
			sources, _ := json.Marshal([]DataScopeTurnEvidenceSource{{
				Kind: TurnEvidenceSourceAttachment, FileID: "file-att-other", TicketDigest: "other-digest",
			}})
			snapshot.EvidenceSourcesJS = string(sources)
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			err := verify(tc.name, tc.mutate)
			if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
				t.Fatalf("%s = %v, want 41314", tc.name, err)
			}
		})
	}

	// Raising the target context sensitivity above the lifecycle ceiling after
	// consumption makes the recorded attachment evidence unusable as well.
	link, err = svc.Store.GetDatasetLink(ctx, tenantID, "link-biz-1")
	if err != nil || link == nil {
		t.Fatalf("reload fixture dataset: %+v, %v", link, err)
	}
	link.Sensitivity = model.SensitivityConfidential
	expected = link.GovernanceVersion
	link.GovernanceVersion++
	if _, err := svc.Store.UpdateDatasetGovernance(ctx, link, expected); err != nil {
		t.Fatalf("raise context sensitivity: %v", err)
	}
	seedGateSensitivityOrigin(t, svc, tenantID, link.ID, model.GovernanceStateConfirmed)
	requireAttachmentError(t, verify("sensitivity-raised", nil), 403, httperr.CodeAttachmentSensitivityDenied)
}

func TestDataScopeTurnContinuationVerifiesEveryHistoricalTurn(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := ds.RecordTurnEvidence(ctx, DataScopeTurnEvidenceRequest{
		TenantID: tenantID, ConversationID: "session-history-1", TurnID: "turn-older", ActorID: actorID,
		DatasetIDs: []string{"rag-old-snapshot"}, ValidUntil: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.RecordTurnEvidence(ctx, DataScopeTurnEvidenceRequest{
		TenantID: tenantID, ConversationID: "session-history-1", TurnID: "turn-latest", ActorID: actorID,
		DatasetIDs: []string{"rag-biz-1"}, ValidUntil: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// The latest row matches and is authorized, but an older historical turn
	// carries a stale dataset snapshot and must still fail the whole session.
	err := svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-biz-1", "session-history-1", []string{"rag-biz-1"})
	if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("older historical snapshot = %v, want 41314", err)
	}
}

func TestTurnEvidenceRetrievalSourceMustBelongToSnapshotAndPassLifecycle(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	grant := func(resource, selector, value string, version int64) {
		key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, resource, selector, value, model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, version,
			model.DataScopeSubjectUser, actorID, resource, selector, value, model.DataScopeEffectAllow)); err != nil {
			t.Fatalf("grant %s: %v", value, err)
		}
	}
	grant(model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", state.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	grant(model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-proof-1", state.PolicyVersion)

	record := func(sessionID, turnID, datasetID, documentID string) {
		extras := TurnEvidenceExtras{
			Mode: TurnEvidenceModeNativeSearch, AttributionCompleteness: TurnEvidenceComplete,
			Sources: []DataScopeTurnEvidenceSource{{
				Kind: TurnEvidenceSourceRetrieval, DatasetID: datasetID, DocumentID: documentID, ChunkID: "chunk-1",
			}},
		}
		if err := svc.recordBusinessTurnEvidenceChain(ctx, tenantID, actorID, "chat", "chat-proof-1", sessionID, turnID, []string{"rag-biz-1"}, extras); err != nil {
			t.Fatalf("record %s: %v", turnID, err)
		}
	}

	record("session-outside-snapshot", "req-outside-snapshot", "rag-outside-snapshot", "rf-doc-1")
	err := svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-proof-1", "session-outside-snapshot", []string{"rag-biz-1"})
	if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("retrieval source outside snapshot = %v, want 41314", err)
	}

	// A governed document whose revision is no longer active is refused even
	// though its ACL projection and dataset scope are unchanged.
	record("session-superseded", "req-superseded", "rag-biz-1", "rf-doc-superseded")
	now := time.Now().UTC()
	if err := svc.Store.CreateLogicalDocument(ctx, &model.LogicalDocument{
		ID: "logical-proof-1", TenantID: tenantID, DatasetID: "link-biz-1", Name: "proof doc", CreatedBy: actorID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed logical document: %v", err)
	}
	if err := svc.Store.CreateDocumentVersion(ctx, &model.DocumentVersion{
		ID: "dv-proof-1", TenantID: tenantID, LogicalDocumentID: "logical-proof-1",
		RAGFlowDocumentID: "rf-doc-superseded", Version: 1, Status: model.DocumentVersionSuperseded,
		ContentHash: "hash-proof-superseded", CreatedBy: actorID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed superseded document version: %v", err)
	}
	err = svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-proof-1", "session-superseded", []string{"rag-biz-1"})
	if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("superseded retrieval document = %v, want 41314", err)
	}

	// Start a clean session with a provable native retrieval turn, then block
	// the dataset through a lifecycle control: continuation must refuse.
	record("session-proof-1", "req-clean", "rag-biz-1", "rf-doc-2")
	past := time.Now().UTC()
	if err := svc.Store.CreateRetrievalControl(ctx, &model.RetrievalControl{
		ID: "rc-proof-1", TenantID: tenantID, TargetType: model.RetrievalTargetDataset,
		TargetID: "link-biz-1", Scope: model.RetrievalScopeDatasetWide, State: model.RetrievalControlBlocked,
		CleanupState: model.CleanupPending, EffectiveAt: past, ControlSeq: 1,
		Reason: "proof lifecycle block", CreatedBy: actorID, CreatedAt: past, UpdatedAt: past,
	}); err != nil {
		t.Fatalf("seed lifecycle control: %v", err)
	}
	err = svc.verifyBusinessTurnContinuation(ctx, tenantID, actorID, "chat", "chat-proof-1", "session-proof-1", []string{"rag-biz-1"})
	if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("lifecycle-blocked retrieval source = %v, want 41314", err)
	}
}
