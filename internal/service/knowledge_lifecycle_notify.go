package service

import (
	"context"
	"strconv"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
)

// emitKnowledgeLifecycleNotification emits one event per persisted case
// transition. The resource id carries case, action and row version so a retried
// transition of the same case is deduped by the notification store, while a
// later transition of the same case can still notify.
func (s *Service) emitKnowledgeLifecycleNotification(ctx context.Context, item *model.KnowledgeChangeCase, action string) {
	if s == nil || s.Store == nil || item == nil || action == "" {
		return
	}
	recipients := make([]string, 0, 3)
	seen := map[string]bool{}
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			return
		}
		seen[value] = true
		recipients = append(recipients, value)
	}
	if creator := strings.TrimSpace(item.CreatedBy); creator != "" {
		add("user:" + creator)
	}
	add("role:" + model.RoleTenantAdmin)
	notify.Emit(ctx, notify.Event{
		Title:      "Knowledge change case updated",
		Severity:   "info",
		Type:       "knowledge.case_action_required",
		TenantID:   item.TenantID,
		Resource:   "knowledge-change-case",
		ResourceID: item.ID + ":" + action + ":" + strconv.FormatInt(item.RowVersion, 10),
		Detail:     string(item.State),
		Fields: map[string]string{
			"recipients":  strings.Join(recipients, ","),
			"case_id":     item.ID,
			"action":      action,
			"state":       item.State,
			"row_version": strconv.FormatInt(item.RowVersion, 10),
			"action_url":  "/asset-governance?tab=knowledge-change",
		},
	})
}
