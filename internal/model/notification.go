package model

import "time"

// User-level notification centre (doc/develop/419 row 6, G13 in doc/412).
//
// The existing alert worklist (rgx_alert_event) is a *tenant-level* operations
// surface: its `status ∈ open|read|claimed` is the operator's acknowledgement of
// an alert, it has no user column, and claiming is a workflow action. A user's
// inbox is a different object: one row per (recipient, event), read state is a
// per-user timestamp, and nothing about it is a claim.
//
// Four categories, two channels each, eight switches:
//
//	approval  — an approval step is waiting on you (or on your role/team)
//	report    — a report run finished (succeeded / partial / failed)
//	sync      — a connector sync failed or partially failed, or its credential
//	            could not be decrypted (a failure before the run starts)
//	quality   — a weekly quality report is ready
//
// A notification is always written per recipient, never broadcast: the fanout
// resolves who the event's stakeholders are and writes one row each. A recipient
// who has turned the `site` channel off for that category gets no row at all.

// Notification categories — the three the judging criterion names.
const (
	NotificationCategoryApproval = "approval"
	NotificationCategoryReport   = "report"
	NotificationCategorySync     = "sync"
	NotificationCategoryQuality  = "quality"
)

// Notification channels — the two switches per category.
const (
	NotificationChannelSite   = "site"
	NotificationChannelDigest = "digest"
)

// NotificationCategories returns the closed set of categories in display order.
func NotificationCategories() []string {
	return []string{NotificationCategoryApproval, NotificationCategoryReport, NotificationCategorySync, NotificationCategoryQuality}
}

// NotificationChannels returns the closed set of channels.
func NotificationChannels() []string {
	return []string{NotificationChannelSite, NotificationChannelDigest}
}

// Notification is one user's inbox row.
type Notification struct {
	ID       string `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID string `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	// UserID is the recipient. The unique index (user, dedupe_key) is what makes a
	// retried emit idempotent: the same event redelivered for the same user lands
	// on the same row instead of a second one.
	UserID     string `gorm:"column:user_id;size:32;not null;uniqueIndex:uk_rgx_notification_dedupe,priority:1" json:"user_id"`
	Category   string `gorm:"column:category;size:16;not null;index" json:"category"`
	EventType  string `gorm:"column:event_type;size:64;not null" json:"event_type"`
	Title      string `gorm:"column:title;size:256;not null" json:"title"`
	Body       string `gorm:"column:body;type:text" json:"body"`
	Resource   string `gorm:"column:resource;size:64;index" json:"resource"`
	ResourceID string `gorm:"column:resource_id;size:64;index" json:"resource_id"`
	// ActionURL is where the user should go to act on this (approval detail, the
	// report, the connector). Relative on purpose: the recipient may be reading
	// the digest email from another host.
	ActionURL string     `gorm:"column:action_url;size:512" json:"action_url"`
	DedupeKey string     `gorm:"column:dedupe_key;size:128;not null;uniqueIndex:uk_rgx_notification_dedupe,priority:2" json:"dedupe_key"`
	ReadAt    *time.Time `gorm:"column:read_at;index" json:"read_at"`
	CreatedAt time.Time  `gorm:"column:created_at;not null;index" json:"created_at"`
}

// TableName is the physical table name.
func (Notification) TableName() string { return "rgx_notification" }

// NotificationSubscription is one switch: (user, category, channel) → enabled.
// A missing row means "the default", which is enabled — a user who has never
// opened the subscription panel still gets the notifications the product
// promises. The panel writes explicit rows when a switch is turned off.
type NotificationSubscription struct {
	ID        string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID  string    `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	UserID    string    `gorm:"column:user_id;size:32;not null;uniqueIndex:uk_rgx_notification_subscription,priority:1" json:"user_id"`
	Category  string    `gorm:"column:category;size:16;not null;uniqueIndex:uk_rgx_notification_subscription,priority:2" json:"category"`
	Channel   string    `gorm:"column:channel;size:16;not null;uniqueIndex:uk_rgx_notification_subscription,priority:3" json:"channel"`
	Enabled   bool      `gorm:"column:enabled;not null;default:true" json:"enabled"`
	UpdatedAt time.Time `gorm:"column:updated_at;not null" json:"updated_at"`
}

// TableName is the physical table name.
func (NotificationSubscription) TableName() string { return "rgx_notification_subscription" }

// NotificationDigestToken is the one-click unsubscribe capability embedded in
// a digest email. It carries no session: the link has to work from a mail
// client that has never logged in, which is what "退订合规" asks for.
type NotificationDigestToken struct {
	Token     string     `gorm:"column:token;primaryKey;size:64" json:"token"`
	TenantID  string     `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	UserID    string     `gorm:"column:user_id;size:32;not null;index" json:"user_id"`
	Category  string     `gorm:"column:category;size:16;not null" json:"category"`
	CreatedAt time.Time  `gorm:"column:created_at;not null" json:"created_at"`
	UsedAt    *time.Time `gorm:"column:used_at" json:"used_at"`
}

// TableName is the physical table name.
func (NotificationDigestToken) TableName() string { return "rgx_notification_digest_token" }

// NotificationRetentionDays is how long a notification is kept before the
// janitor removes it (doc/develop/419 row 6: kept 90 days). Read rows go with
// the same rule; unread rows older than the window are removed too — a
// notification nobody opened in 90 days is not something to keep forever.
const NotificationRetentionDays = 90

// NotificationCategoryForEventType maps a notify.Event.Type onto a category.
// The empty string means "not a user-notification event". This is the single
// place the mapping lives: the fanout reads it, the tests read it, and adding a
// new user-facing event type means adding a row here rather than scattering
// prefix checks.
var notificationEventTypes = []string{
	"approval.pending",
	"approval.overdue",
	"report.job_finished",
	"connector.sync_failed",
	"connector.sync_partial",
	"connector.credential_failed",
	"governance.todo_open",
	"governance.review_overdue",
	"knowledge.case_action_required",
	"quality.weekly_report_ready",
	"quality.sample_assigned",
}

var notificationCategoryByEventType = map[string]string{
	"approval.pending":            NotificationCategoryApproval,
	"approval.overdue":            NotificationCategoryApproval,
	"report.job_finished":         NotificationCategoryReport,
	"connector.sync_failed":       NotificationCategorySync,
	"connector.sync_partial":      NotificationCategorySync,
	"connector.credential_failed": NotificationCategorySync,
	// E1-T5 governance todos/reminders ride the existing approval category:
	// M1 does not add notification categories or channels (429 §7.3); a sampled
	// turn assigned to an operator rides approval for the same reason.
	"governance.todo_open":           NotificationCategoryApproval,
	"governance.review_overdue":      NotificationCategoryApproval,
	"knowledge.case_action_required": NotificationCategoryApproval,
	"quality.weekly_report_ready":    NotificationCategoryQuality,
	"quality.sample_assigned":        NotificationCategoryApproval,
}

// NotificationEventTypes returns the closed set of user-notification event
// types in the order the mapping declares them. `connector.sync_succeeded` is
// deliberately absent: a successful sync is history on the connector, not an
// inbox item. Failures — including a credential that cannot be decrypted —
// are what the sync category exists for.
func NotificationEventTypes() []string {
	out := make([]string, len(notificationEventTypes))
	copy(out, notificationEventTypes)
	return out
}

func NotificationCategoryForEventType(eventType string) string {
	return notificationCategoryByEventType[eventType]
}
