package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func TestKnowledgeChangeCaseTransitionsNotifyAndDedupe(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	ds, err := f.svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "notify-change-ds")
	if err != nil {
		t.Fatal(err)
	}
	hub := notify.NewHubWithNotifiers(nil, 0)
	hub.SetSink(f.svc)
	notify.Set(hub)
	defer func() { notify.Set(nil) }()

	created, err := f.svc.OpenKnowledgeChangeCase(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID,
		ChangeType: model.ChangeTypeUpdate, IdempotencyKey: "notify-idem",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AnalyzeKnowledgeChangeCase(ctx, f.tenantID, f.adminID, created.ID, created.RowVersion); err != nil {
		t.Fatal(err)
	}
	var rows []model.Notification
	var total int64
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, total, err = f.svc.Store.ListNotifications(ctx, f.tenantID, f.adminID, repository.NotificationFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if total == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	hub.Shutdown()

	for _, row := range rows {
		t.Logf("row: %+v", row)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("expected one notification per transition, rows=%d total=%d", len(rows), total)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.EventType != "knowledge.case_action_required" {
			t.Fatalf("unexpected event type: %+v", row)
		}
		if row.Category != model.NotificationCategoryApproval {
			t.Fatalf("unexpected category: %+v", row)
		}
		if seen[row.DedupeKey] {
			t.Fatalf("duplicate dedupe key: %s", row.DedupeKey)
		}
		seen[row.DedupeKey] = true
	}
}
