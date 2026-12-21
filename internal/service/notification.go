package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// User-level notification centre (doc/develop/419 row 6, G13 in doc/412).
//
// Three questions this file answers, and one it refuses to:
//
//   - who gets a notification for an event (the recipients resolution below);
//   - what a user's switches say (NotificationSubscriptions / Save...);
//   - how a digest email can be turned off without a session (the token rows).
//
// It refuses to treat "no switch row" as "off": a user who has never opened the
// panel still receives the notifications the product promises. Only an explicit
// `enabled = false` row turns a channel off.

// NotificationSubscriptionInput is the write shape of the eight switches. The
// map is keyed "<category>:<channel>" (e.g. "approval:site"); a key that is not
// in that shape is refused rather than silently ignored, because a typo would
// otherwise read as "leave this switch alone".
type NotificationSubscriptionInput struct {
	Switches map[string]bool `json:"switches"`
}

// NotificationSubscriptionView is the read shape: the eight switches with the
// default already applied, plus which of them were explicitly written.
type NotificationSubscriptionView struct {
	Categories []string        `json:"categories"`
	Channels   []string        `json:"channels"`
	Switches   map[string]bool `json:"switches"`
	Explicit   map[string]bool `json:"explicit"`
}

// notificationSwitchKey renders one switch's key.
func notificationSwitchKey(category, channel string) string {
	return category + ":" + channel
}

// defaultNotificationSwitch returns the default for a switch. Everything is on
// by default: a user who has never configured subscriptions must still receive
// the approvals they are blocking on.
func defaultNotificationSwitch(category, channel string) bool {
	_ = category
	_ = channel
	return true
}

// NotificationSwitchEnabled answers whether one switch is on, applying the
// default when no row exists.
func (s *Service) NotificationSwitchEnabled(ctx context.Context, tenantID, userID, category, channel string) bool {
	rows, err := s.Store.ListNotificationSubscriptions(ctx, tenantID, userID)
	if err != nil {
		// A read failure must not silence a user; the default is on.
		return defaultNotificationSwitch(category, channel)
	}
	for _, row := range rows {
		if row.Category == category && row.Channel == channel {
			return row.Enabled
		}
	}
	return defaultNotificationSwitch(category, channel)
}

// NotificationSubscriptions returns the caller's eight switches with defaults.
func (s *Service) NotificationSubscriptions(ctx context.Context, tenantID, userID string) (*NotificationSubscriptionView, error) {
	rows, err := s.Store.ListNotificationSubscriptions(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	view := &NotificationSubscriptionView{
		Categories: model.NotificationCategories(),
		Channels:   model.NotificationChannels(),
		Switches:   map[string]bool{},
		Explicit:   map[string]bool{},
	}
	for _, category := range view.Categories {
		for _, channel := range view.Channels {
			key := notificationSwitchKey(category, channel)
			view.Switches[key] = defaultNotificationSwitch(category, channel)
		}
	}
	for _, row := range rows {
		key := notificationSwitchKey(row.Category, row.Channel)
		view.Switches[key] = row.Enabled
		view.Explicit[key] = true
	}
	return view, nil
}

// SaveNotificationSubscriptions writes whichever switches the input names.
// Validation is all-or-nothing: an unknown key is refused before any row is
// written, so a typo cannot leave half the panel saved.
func (s *Service) SaveNotificationSubscriptions(ctx context.Context, tenantID, userID string, input NotificationSubscriptionInput) (*NotificationSubscriptionView, error) {
	if len(input.Switches) == 0 {
		return nil, httperr.BadRequest(40000, "no switches were provided")
	}
	valid := map[string]bool{}
	for _, category := range model.NotificationCategories() {
		for _, channel := range model.NotificationChannels() {
			valid[notificationSwitchKey(category, channel)] = true
		}
	}
	for key := range input.Switches {
		if !valid[key] {
			return nil, httperr.BadRequest(40000, "unknown notification switch: "+key)
		}
	}
	now := time.Now().UTC()
	for key, enabled := range input.Switches {
		parts := strings.SplitN(key, ":", 2)
		row := &model.NotificationSubscription{
			ID:        id.New(),
			TenantID:  tenantID,
			UserID:    userID,
			Category:  parts[0],
			Channel:   parts[1],
			Enabled:   enabled,
			UpdatedAt: now,
		}
		if err := s.Store.UpsertNotificationSubscription(ctx, row); err != nil {
			return nil, err
		}
	}
	return s.NotificationSubscriptions(ctx, tenantID, userID)
}

// ListNotifications returns a user's inbox.
func (s *Service) ListNotifications(ctx context.Context, tenantID, userID string, filter repository.NotificationFilter) ([]model.Notification, int64, error) {
	if filter.Category != "" {
		if model.NotificationCategoryForEventType(filter.Category) != "" {
			// The caller passed an event type where a category belongs; refuse
			// rather than return an empty page that looks like "no notifications".
			return nil, 0, httperr.BadRequest(40000, "category must be approval, report, sync or quality")
		}
		valid := false
		for _, category := range model.NotificationCategories() {
			if category == filter.Category {
				valid = true
				break
			}
		}
		if !valid {
			return nil, 0, httperr.BadRequest(40000, "category must be approval, report, sync or quality")
		}
	}
	return s.Store.ListNotifications(ctx, tenantID, userID, filter)
}

// CountUnreadNotifications returns the unread badge count.
func (s *Service) CountUnreadNotifications(ctx context.Context, tenantID, userID string) (int64, error) {
	return s.Store.CountUnreadNotifications(ctx, tenantID, userID)
}

// MarkNotificationRead stamps read_at on one row owned by the user.
func (s *Service) MarkNotificationRead(ctx context.Context, tenantID, userID, id string) (bool, error) {
	return s.Store.MarkNotificationRead(ctx, tenantID, userID, id, time.Now().UTC())
}

// MarkAllNotificationsRead stamps every unread row of the user.
func (s *Service) MarkAllNotificationsRead(ctx context.Context, tenantID, userID string) (int64, error) {
	return s.Store.MarkAllNotificationsRead(ctx, tenantID, userID, time.Now().UTC())
}

// unsubscribeToken mints a fresh capability.
func (s *Service) newUnsubscribeToken(ctx context.Context, tenantID, userID, category string) (*model.NotificationDigestToken, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	row := &model.NotificationDigestToken{
		Token:     hex.EncodeToString(raw),
		TenantID:  tenantID,
		UserID:    userID,
		Category:  category,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.Store.CreateNotificationDigestToken(ctx, row); err != nil {
		return nil, err
	}
	return row, nil
}

// UnsubscribeNotifications consumes a token and turns the (category, digest)
// switch off. It reports whether the token resolved at all; a token used twice
// still resolves (the second open says "already handled" rather than 404).
func (s *Service) UnsubscribeNotifications(ctx context.Context, token string) (bool, error) {
	if strings.TrimSpace(token) == "" {
		return false, nil
	}
	row, found, err := s.Store.ConsumeNotificationDigestToken(ctx, token, time.Now().UTC())
	if err != nil {
		return false, err
	}
	if !found || row == nil {
		return false, nil
	}
	if row.UsedAt != nil {
		// First use (or a re-open): make sure the switch really is off, so a token
		// that was minted before a manual re-subscribe still does what its link
		// promises.
		if err := s.Store.UpsertNotificationSubscription(ctx, &model.NotificationSubscription{
			ID:        id.New(),
			TenantID:  row.TenantID,
			UserID:    row.UserID,
			Category:  row.Category,
			Channel:   model.NotificationChannelDigest,
			Enabled:   false,
			UpdatedAt: time.Now().UTC(),
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

// notificationDedupeKey builds the per-recipient dedupe key that makes a
// retried emit idempotent: the same (event type, resource, resource id) for the
// same user lands on the same row.
func notificationDedupeKey(eventType, resource, resourceID string) string {
	return eventType + "|" + resource + "|" + resourceID
}

// RecordEventNotifications implements notify.EventSink: the hub calls it on
// its delivery goroutine for every emitted event. Non-notification event types
// are ignored by the category mapping, so this costs one map lookup for the
// majority of events.
func (s *Service) RecordEventNotifications(ctx context.Context, event notify.Event) error {
	// Derive the action URL here rather than trusting the emitter: the approval
	// emitter puts the path in Fields for the webhook payload, the other two
	// families do not carry one.
	actionURL := ""
	if event.Fields != nil {
		actionURL = event.Fields["action_url"]
	}
	if actionURL == "" {
		switch event.Resource {
		case "approval":
			actionURL = "/approvals/" + event.ResourceID + "/show"
		case "report":
			actionURL = "/reports/" + event.ResourceID + "/show"
		case "connector":
			actionURL = "/connectors/" + event.ResourceID + "/show"
		}
	}
	s.NotificationFanout(ctx, notificationEvent{
		Type:       event.Type,
		TenantID:   alertTenantID(event),
		Title:      event.Title,
		Detail:     event.Detail,
		Resource:   event.Resource,
		ResourceID: event.ResourceID,
		ActionURL:  actionURL,
		Fields:     event.Fields,
	})
	return nil
}

// NotificationFanout is the notify.EventSink hook body that turns one event
// into one row per recipient. It is called by the hub on the delivery
// goroutine, with a context that may already be detached from the request —
// which is why it re-reads everything it needs from the event or the store
// rather than from the request.
func (s *Service) NotificationFanout(ctx context.Context, event notificationEvent) {
	category := model.NotificationCategoryForEventType(event.Type)
	if category == "" {
		return
	}
	recipients, err := s.notificationRecipients(ctx, event, category)
	if err != nil || len(recipients) == 0 {
		return
	}
	dedupeKey := notificationDedupeKey(event.Type, event.Resource, event.ResourceID)
	for _, userID := range recipients {
		if userID == "" {
			continue
		}
		if !s.NotificationSwitchEnabled(ctx, event.TenantID, userID, category, model.NotificationChannelSite) {
			continue
		}
		row := &model.Notification{
			ID:         id.New(),
			TenantID:   event.TenantID,
			UserID:     userID,
			Category:   category,
			EventType:  event.Type,
			Title:      event.Title,
			Body:       event.Detail,
			Resource:   event.Resource,
			ResourceID: event.ResourceID,
			ActionURL:  event.ActionURL,
			DedupeKey:  dedupeKey,
			CreatedAt:  time.Now().UTC(),
		}
		if _, err := s.Store.CreateNotificationIfAbsent(ctx, row); err != nil {
			// One recipient's failure must not stop the others: the loop is the
			// whole point. Log and continue.
			continue
		}
	}
}

// notificationEvent is the subset of notify.Event the fanout needs. Defined
// here rather than importing notify keeps this file testable without a hub.
type notificationEvent struct {
	Type       string
	TenantID   string
	Title      string
	Detail     string
	Resource   string
	ResourceID string
	ActionURL  string
	// Fields carries the event's string fields; the approval recipient list is
	// read from `recipients` here.
	Fields map[string]string
}

// notificationRecipients resolves who a notification for this event belongs to.
// The three families resolve differently because their stakeholders differ:
//
//	approval — the event already names its recipients (user:<id>, role:<id>,
//	           team:<id>); this expands roles and teams to users.
//	report   — the report's owner (the report row's owner id), when it exists.
//	sync     — the connector's owner plus the tenant's admins.
func (s *Service) notificationRecipients(ctx context.Context, event notificationEvent, category string) ([]string, error) {
	switch category {
	case model.NotificationCategoryApproval:
		return s.expandApprovalRecipients(ctx, event), nil
	case model.NotificationCategoryReport:
		return s.reportNotificationRecipients(ctx, event), nil
	case model.NotificationCategorySync:
		return s.syncNotificationRecipients(ctx, event), nil
	case model.NotificationCategoryQuality:
		return s.weeklyQualityRecipients(ctx, event.TenantID), nil
	}
	return nil, nil
}

// weeklyQualityRecipients resolves who receives a weekly quality report: the
// tenant's admins and platform admins plus every active tenant user who can read
// knowledge-ops. Each is filtered later by their own site/digest switches.
func (s *Service) weeklyQualityRecipients(ctx context.Context, tenantID string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	add := func(userID string) {
		if userID == "" || seen[userID] {
			return
		}
		seen[userID] = true
		out = append(out, userID)
	}
	for _, userID := range s.tenantAdminUserIDs(ctx, tenantID) {
		add(userID)
	}
	page := 1
	for {
		users, total, err := s.Store.ListUsersByTenant(ctx, tenantID, page, 200, repository.UserFilter{Status: "active"})
		if err != nil || len(users) == 0 {
			break
		}
		for _, user := range users {
			if seen[user.ID] {
				continue
			}
			if s.CanAny(ctx, user.ID, PermissionRef{Action: "read", Resource: "knowledge-ops"}) {
				add(user.ID)
			}
		}
		if page*200 >= int(total) {
			break
		}
		page++
	}
	return out
}

// expandApprovalRecipients reads the event's `recipients` field and expands
// role:/team: references into user ids. A bare user id is kept as-is (the
// approval emitter writes the plain id for a user approver).
func (s *Service) expandApprovalRecipients(ctx context.Context, event notificationEvent) []string {
	raw := strings.TrimSpace(event.Fields["recipients"])
	if raw == "" {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, 2)
	add := func(userID string) {
		if userID == "" || seen[userID] {
			return
		}
		seen[userID] = true
		out = append(out, userID)
	}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		switch {
		case strings.HasPrefix(part, "role:"):
			for _, userID := range s.usersWithRole(ctx, event.TenantID, strings.TrimPrefix(part, "role:")) {
				add(userID)
			}
		case strings.HasPrefix(part, "team:"):
			for _, userID := range s.usersInTeam(ctx, event.TenantID, strings.TrimPrefix(part, "team:")) {
				add(userID)
			}
		case strings.HasPrefix(part, "user:"):
			add(strings.TrimPrefix(part, "user:"))
		default:
			add(part)
		}
	}
	return out
}

// usersWithRole resolves a role id to the tenant's users holding it.
//
// A role's name is what a built-in approver names (`role:tenant_admin`), while
// rgx_user_role points at the role's id, so the two shapes are both accepted:
// when the value matches a role id the holders of that id are returned, when it
// matches the denormalized primary-role column those users are returned.
func (s *Service) usersWithRole(ctx context.Context, tenantID, roleID string) []string {
	users, _, err := s.Store.ListUsersByTenant(ctx, tenantID, 1, 1000, repository.UserFilter{Role: roleID})
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(users))
	for _, user := range users {
		out = append(out, user.ID)
	}
	return out
}

// usersInTeam resolves a team id to its members.
func (s *Service) usersInTeam(ctx context.Context, tenantID, teamID string) []string {
	users, err := s.Store.ListTeamUsers(ctx, tenantID, teamID)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(users))
	for _, user := range users {
		out = append(out, user.ID)
	}
	return out
}

// reportNotificationRecipients returns the report owner for a finished report.
func (s *Service) reportNotificationRecipients(ctx context.Context, event notificationEvent) []string {
	if event.ResourceID == "" {
		return nil
	}
	report, err := s.Store.GetReport(ctx, event.TenantID, event.ResourceID)
	if err != nil || report == nil {
		return nil
	}
	if strings.TrimSpace(report.OwnerUserID) == "" {
		return nil
	}
	return []string{report.OwnerUserID}
}

// syncNotificationRecipients returns the connector owner plus the tenant's
// admins: a sync failure is both "the person who configured this needs to know"
// and "the workspace operations need to know".
func (s *Service) syncNotificationRecipients(ctx context.Context, event notificationEvent) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 3)
	add := func(userID string) {
		if userID == "" || seen[userID] {
			return
		}
		seen[userID] = true
		out = append(out, userID)
	}
	if event.ResourceID != "" {
		connector, err := s.Store.GetConnector(ctx, event.TenantID, event.ResourceID)
		if err == nil && connector != nil {
			add(connector.CreatedBy)
		}
	}
	for _, userID := range s.tenantAdminUserIDs(ctx, event.TenantID) {
		add(userID)
	}
	return out
}

// tenantAdminUserIDs returns the tenant's admin users.
func (s *Service) tenantAdminUserIDs(ctx context.Context, tenantID string) []string {
	out := make([]string, 0, 2)
	for _, role := range []string{model.RoleTenantAdmin, model.RolePlatformAdmin} {
		users, _, err := s.Store.ListUsersByTenant(ctx, tenantID, 1, 1000, repository.UserFilter{Role: role})
		if err != nil {
			continue
		}
		for _, user := range users {
			out = append(out, user.ID)
		}
	}
	return out
}

// DigestRun sends the daily digest for one tenant at one time. It is the
// caller (the scheduled task / cmd tool) that decides when it runs; this
// function decides who gets mail and how many unread notifications each has.
//
// It returns a summary rather than sending: the actual SMTP send belongs to the
// notify email notifier, and a digest with no mailer configured is reported as
// "0 sent" rather than an error.
func (s *Service) DigestRun(ctx context.Context, tenantID string, since time.Time) (map[string]int, error) {
	summary := map[string]int{}
	for _, category := range model.NotificationCategories() {
		candidates, err := s.Store.ListDigestCandidates(ctx, tenantID, category, since)
		if err != nil {
			return summary, err
		}
		summary["candidates:"+category] = len(candidates)
		for _, candidate := range candidates {
			if _, err := s.newUnsubscribeToken(ctx, tenantID, candidate.UserID, category); err != nil {
				return summary, err
			}
			summary["tokens:"+category]++
		}
	}
	return summary, nil
}

// SetModelProviderEgressClass sets one model provider's egress class. The value
// is validated here rather than in the handler so every caller goes through the
// same closed set.
func (s *Service) SetModelProviderEgressClass(ctx context.Context, tenantID, providerID, class string) (*model.ModelProvider, error) {
	provider, err := s.Store.GetModelProvider(ctx, tenantID, providerID)
	if err != nil {
		return nil, err
	}
	if provider == nil {
		return nil, httperr.NotFound("model provider not found")
	}
	normalized := strings.ToLower(strings.TrimSpace(class))
	if normalized != "" && normalized != model.EgressClassLocal && normalized != model.EgressClassExternal {
		return nil, httperr.BadRequest(40000, "egress_class must be local, external or empty")
	}
	provider.EgressClass = normalized
	if err := s.Store.UpdateModelProvider(ctx, provider); err != nil {
		return nil, err
	}
	return provider, nil
}

// NotificationRetentionCutoff is the 90-day retention boundary for the janitor.
func NotificationRetentionCutoff(now time.Time) time.Time {
	return now.AddDate(0, 0, -model.NotificationRetentionDays)
}

// PruneNotifications removes notifications older than the retention cutoff and
// reports how many rows were removed. It is the janitor's one call.
func (s *Service) PruneNotifications(ctx context.Context, now time.Time) (int64, error) {
	return s.Store.PruneNotificationsBefore(ctx, NotificationRetentionCutoff(now))
}

// notificationFanoutDescription reports the event types the fanout accepts,
// read from the model's mapping rather than a second hand-maintained list.
// TestNotificationEventTypesMatchFanoutDescription pins it, so a change to the
// mapping surfaces here with the closed set the fanout actually serves.
func notificationFanoutDescription() string {
	return fmt.Sprintf("types=%s", strings.Join(model.NotificationEventTypes(), ","))
}
