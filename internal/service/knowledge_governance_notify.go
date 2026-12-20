package service

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
)

// governanceNotificationEventType picks the closed notification event type for
// a todo. Overdue review reminders get their own type so the inbox can label
// them, while still sharing the approval category (M1 adds no category or
// channel, 429 §7.3).
func governanceNotificationEventType(todoTodoType string) string {
	if todoTodoType == "review_overdue" {
		return "governance.review_overdue"
	}
	return "governance.todo_open"
}

func governanceTodoNotificationTitle(todo GovernanceTodoView) string {
	switch todo.TodoType {
	case "review_overdue":
		return "Knowledge dataset review overdue"
	case "validity_expired":
		return "Knowledge dataset validity expired"
	case "owner_missing":
		return "Knowledge dataset owner missing"
	case "owner_reassignment":
		return "Knowledge dataset owner needs reassignment"
	case "sensitivity_unclassified":
		return "Knowledge dataset sensitivity unclassified"
	case "sensitivity_invalid":
		return "Knowledge dataset sensitivity invalid"
	default:
		return "Knowledge dataset governance todo: " + todo.TodoType
	}
}

func governanceTodoRecipients(link *model.DatasetLink) string {
	parts := make([]string, 0, 3)
	if owner := strings.TrimSpace(link.OwnerID); owner != "" {
		parts = append(parts, "user:"+owner)
	}
	if team := strings.TrimSpace(link.OwnerTeamID); team != "" {
		parts = append(parts, "team:"+team)
	}
	if len(parts) == 0 {
		parts = append(parts, "role:"+model.RoleTenantAdmin)
	}
	return strings.Join(parts, ",")
}

// emitGovernanceTodoNotifications emits the current real-time todos for one
// dataset. Repeated emits are idempotent: the hub fanout derives the per-user
// dedupe key through notificationDedupeKey(eventType, resource, resourceID) and
// CreateNotificationIfAbsent hits uk_rgx_notification_dedupe, so the same |user,
// event type, resource, resource id| never creates a second row. Notification
// failures never roll back the governance write (429 §7.3).
func (s *Service) emitGovernanceTodoNotificationsForDataset(ctx context.Context, tenantID, datasetID string) {
	if s == nil || s.Store == nil {
		return
	}
	link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil || link == nil {
		return
	}
	origins, err := s.Store.ListAssetGovernanceOrigins(ctx, tenantID, model.GovernanceAssetTypeDataset, datasetID)
	if err != nil {
		return
	}
	omap := map[string]*model.AssetGovernanceOrigin{}
	for i := range origins {
		cp := origins[i]
		omap[origins[i].Field] = &cp
	}
	now := time.Now().UTC()
	view, err := s.loadDatasetGovernanceView(ctx, s.Store, tenantID, link, now)
	if err != nil {
		return
	}
	todos := deriveGovernanceTodos(link, view.Fields, omap, now)
	if len(todos) == 0 {
		return
	}
	recipients := governanceTodoRecipients(link)
	detail := strings.TrimSpace(link.Name)
	for _, todo := range todos {
		eventType := governanceNotificationEventType(todo.TodoType)
		fields := map[string]string{
			"recipients":         recipients,
			"dataset_id":         link.ID,
			"todo_key":           todo.TodoKey,
			"todo_type":          todo.TodoType,
			"field":              todo.Field,
			"priority":           todo.Priority,
			"current_state":      todo.CurrentState,
			"recommended_action": todo.RecommendedAction,
			"policy_version":     strconv.FormatInt(todo.PolicyVersion, 10),
			"action_url":         "/asset-governance?tab=knowledge-health",
		}
		notify.Emit(ctx, notify.Event{
			Title:      governanceTodoNotificationTitle(todo),
			Severity:   "warn",
			Type:       eventType,
			TenantID:   tenantID,
			Resource:   "governance_todo",
			ResourceID: todo.TodoKey,
			Detail:     detail,
			Fields:     fields,
		})
	}
}
