package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func createLifecycleDataset(t *testing.T, svc *Service, tenantID, id, engineID, sensitivity string) *model.DatasetLink {
	t.Helper()
	link := &model.DatasetLink{
		ID: id, TenantID: tenantID, RAGFlowDatasetID: engineID,
		Name: "dataset-" + id, Sensitivity: sensitivity,
	}
	if err := svc.Store.CreateDatasetLink(context.Background(), link); err != nil {
		t.Fatal(err)
	}
	// Attach a confirmed sensitivity origin so the effective value is the
	// dataset's own level, not the unconfirmed escalation fallback.
	seedGateSensitivityOrigin(t, svc, tenantID, id, model.GovernanceStateConfirmed)
	return link
}

func TestAttachmentSensitivityCeilingFailsClosedAtUploadAndConsume(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
	tenant, err := svc.CreateTenant(ctx, "TenantLifecycle")
	if err != nil {
		t.Fatal(err)
	}
	internal := createLifecycleDataset(t, svc, tenant.ID, "ds-lifecycle-internal", "rf-lifecycle-internal", model.SensitivityInternal)
	restricted := createLifecycleDataset(t, svc, tenant.ID, "ds-lifecycle-restricted", "rf-lifecycle-restricted", model.SensitivityRestricted)

	internalChat, err := svc.CreateChat(ctx, tenant.ID, "internal-chat", []string{internal.ID})
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.RAGFlow.CreateChatSession(ctx, internalChat.ID, "s-internal")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenant.ID, ActorID: "user-1", ChatID: internalChat.ID, SessionID: session.ID,
		Filename: "notes.txt", Content: []byte("lifecycle"),
	})
	if err != nil {
		t.Fatalf("internal context must allow attachment upload: %v", err)
	}

	// Changing the dataset sensitivity after upload is re-checked at consume
	// time, so a stored ticket cannot bypass the raised bound.
	internal.Sensitivity = model.SensitivityRestricted
	expected := internal.GovernanceVersion
	internal.GovernanceVersion++
	if _, err := svc.Store.UpdateDatasetGovernance(ctx, internal, expected); err != nil {
		t.Fatal(err)
	}
	_, err = svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "lifecycle-consume-1"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: internalChat.ID, SessionID: session.ID,
		Files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}},
	})
	requireAttachmentError(t, err, 403, httperr.CodeAttachmentSensitivityDenied)

	// A restricted chat is refused before the multipart body is uploaded.
	restrictedChat, err := svc.CreateChat(ctx, tenant.ID, "restricted-chat", []string{restricted.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenant.ID, ActorID: "user-1", ChatID: restrictedChat.ID,
		Filename: "notes.txt", Content: []byte("blocked"),
	})
	requireAttachmentError(t, err, 403, httperr.CodeAttachmentSensitivityDenied)

	// An unresolvable dataset id is treated as top_secret, never as internal.
	unresolvedChat, err := svc.CreateChat(ctx, tenant.ID, "unresolved-chat", []string{"rf-lifecycle-missing"})
	if err != nil {
		t.Fatal(err)
	}
	err = svc.AuthorizeChatAttachmentUpload(ctx, tenant.ID, "user-1", unresolvedChat.ID, "")
	requireAttachmentError(t, err, 403, httperr.CodeAttachmentSensitivityDenied)

	// Agent canvases are checked recursively across their DSL dataset refs.
	restrictedAgent, err := svc.CreateAgent(ctx, tenant.ID, "restricted-agent", map[string]interface{}{
		"components": map[string]interface{}{
			"Retrieval": map[string]interface{}{
				"obj": map[string]interface{}{"params": map[string]interface{}{"kb_ids": []interface{}{restricted.RAGFlowDatasetID}}},
			},
		},
	}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	err = svc.AuthorizeAgentAttachmentUpload(ctx, tenant.ID, "user-1", restrictedAgent.ID)
	requireAttachmentError(t, err, 403, httperr.CodeAttachmentSensitivityDenied)

	// Control: an agent without dataset context still admits attachments.
	plainAgent, err := svc.CreateAgent(ctx, tenant.ID, "plain-agent", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AuthorizeAgentAttachmentUpload(ctx, tenant.ID, "user-1", plainAgent.ID); err != nil {
		t.Fatalf("agent without datasets must allow attachment upload: %v", err)
	}
}

func TestMaintainAttachmentStatePurgesExpiredResultSnapshots(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
	now := time.Now().UTC()
	for _, snapshot := range []*model.AttachmentResultSnapshot{
		{ResultID: "snap-expired", TenantID: "t", ActorID: "u", Purpose: model.AttachmentPurposeChat, AppID: "a", ConsumeID: "c-expired", ResultJSON: "{}", ResultDigest: "d", ExpiresAt: now.Add(-time.Hour), CreatedAt: now.Add(-25 * time.Hour)},
		{ResultID: "snap-live", TenantID: "t", ActorID: "u", Purpose: model.AttachmentPurposeChat, AppID: "a", ConsumeID: "c-live", ResultJSON: "{}", ResultDigest: "d", ExpiresAt: now.Add(time.Hour), CreatedAt: now},
	} {
		if err := svc.Store.CreateAttachmentResultSnapshot(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.MaintainAttachmentState(ctx); err != nil {
		t.Fatalf("maintenance sweep failed: %v", err)
	}
	expired, err := svc.Store.GetAttachmentResultSnapshot(ctx, "snap-expired")
	if err != nil || expired != nil {
		t.Fatalf("expired result snapshot must be purged: row=%+v err=%v", expired, err)
	}
	live, err := svc.Store.GetAttachmentResultSnapshot(ctx, "snap-live")
	if err != nil || live == nil {
		t.Fatalf("live result snapshot must remain: row=%+v err=%v", live, err)
	}
}
