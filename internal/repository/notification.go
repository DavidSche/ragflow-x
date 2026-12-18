package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// NotificationRepo stores the user-level notification centre
// (doc/develop/419 row 6). It is deliberately shaped around the four questions
// the surface asks: "what is in my inbox", "how many are unread", "what are my
// switches", "which notifications has the digest not yet mailed".
type NotificationRepo interface {
	// CreateNotificationIfAbsent inserts a notification unless one with the same
	// (user_id, dedupe_key) already exists. It reports whether a row was written,
	// so the fanout can count what it actually delivered instead of counting
	// attempts. The dedupe is what makes a retried emit harmless.
	CreateNotificationIfAbsent(ctx context.Context, row *model.Notification) (bool, error)
	// ListNotifications returns one user's inbox newest first, optionally
	// filtered by category and/or unread-only.
	ListNotifications(ctx context.Context, tenantID, userID string, filter NotificationFilter) ([]model.Notification, int64, error)
	// CountUnreadNotifications returns how many of a user's notifications have no
	// read_at. It backs the sidebar badge, so it must be a cheap indexed count.
	CountUnreadNotifications(ctx context.Context, tenantID, userID string) (int64, error)
	// MarkNotificationRead stamps read_at on one row owned by the user. It
	// reports whether the row was found; an already-read row is a no-op that still
	// reports true.
	MarkNotificationRead(ctx context.Context, tenantID, userID, id string, readAt time.Time) (bool, error)
	// MarkAllNotificationsRead stamps read_at on every unread row of the user and
	// returns how many rows changed.
	MarkAllNotificationsRead(ctx context.Context, tenantID, userID string, readAt time.Time) (int64, error)
	// ListNotificationSubscriptions returns the explicit switch rows of a user.
	// Rows that were never written are absent; the caller applies the default.
	ListNotificationSubscriptions(ctx context.Context, tenantID, userID string) ([]model.NotificationSubscription, error)
	// UpsertNotificationSubscription writes one switch.
	UpsertNotificationSubscription(ctx context.Context, row *model.NotificationSubscription) error
	// CreateNotificationDigestToken stores a one-click unsubscribe capability.
	CreateNotificationDigestToken(ctx context.Context, row *model.NotificationDigestToken) error
	// ConsumeNotificationDigestToken reads a token and, if unused, stamps used_at
	// and reports it. An already-used token returns the row with UsedAt set and
	// found=true (so the page can say "already handled"); an unknown token is
	// found=false.
	ConsumeNotificationDigestToken(ctx context.Context, token string, at time.Time) (*model.NotificationDigestToken, bool, error)
	// ListDigestCandidates returns users with at least one unread notification in
	// the given window and the digest channel enabled for the category. It is the
	// daily digest task's read side.
	ListDigestCandidates(ctx context.Context, tenantID string, category string, since time.Time) ([]DigestCandidate, error)
	// ListNotificationOwnersForReport is a small helper the fanout uses: a report's
	// owner id (the report row's owner), or "" when the report is gone.
	// PruneNotificationsBefore removes rows created before the cutoff and returns
	// the number removed. It is the 90-day retention rule.
	PruneNotificationsBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

// NotificationFilter narrows an inbox listing.
type NotificationFilter struct {
	Category string
	Unread   bool
	Page     int
	PageSize int
}

// DigestCandidate is one user the daily digest task should consider.
type DigestCandidate struct {
	UserID string
	Count  int64
}

func (s *store) CreateNotificationIfAbsent(ctx context.Context, row *model.Notification) (bool, error) {
	result := s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "dedupe_key"}},
		DoNothing: true,
	}).Create(row)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func (s *store) ListNotifications(ctx context.Context, tenantID, userID string, filter NotificationFilter) ([]model.Notification, int64, error) {
	query := s.WithContext(ctx).Model(&model.Notification{}).
		Where("tenant_id = ? AND user_id = ?", tenantID, userID)
	if filter.Category != "" {
		query = query.Where("category = ?", filter.Category)
	}
	if filter.Unread {
		query = query.Where("read_at IS NULL")
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	page, pageSize := filter.Page, filter.PageSize
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	rows := make([]model.Notification, 0)
	err := query.Order("created_at DESC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&rows).Error
	return rows, total, err
}

func (s *store) CountUnreadNotifications(ctx context.Context, tenantID, userID string) (int64, error) {
	var count int64
	err := s.WithContext(ctx).Model(&model.Notification{}).
		Where("tenant_id = ? AND user_id = ? AND read_at IS NULL", tenantID, userID).
		Count(&count).Error
	return count, err
}

func (s *store) MarkNotificationRead(ctx context.Context, tenantID, userID, id string, readAt time.Time) (bool, error) {
	result := s.WithContext(ctx).Model(&model.Notification{}).
		Where("tenant_id = ? AND user_id = ? AND id = ?", tenantID, userID, id).
		Updates(map[string]interface{}{"read_at": readAt})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func (s *store) MarkAllNotificationsRead(ctx context.Context, tenantID, userID string, readAt time.Time) (int64, error) {
	result := s.WithContext(ctx).Model(&model.Notification{}).
		Where("tenant_id = ? AND user_id = ? AND read_at IS NULL", tenantID, userID).
		Updates(map[string]interface{}{"read_at": readAt})
	return result.RowsAffected, result.Error
}

func (s *store) ListNotificationSubscriptions(ctx context.Context, tenantID, userID string) ([]model.NotificationSubscription, error) {
	rows := make([]model.NotificationSubscription, 0)
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND user_id = ?", tenantID, userID).
		Find(&rows).Error
	return rows, err
}

func (s *store) UpsertNotificationSubscription(ctx context.Context, row *model.NotificationSubscription) error {
	// `enabled` is `default:true`, and GORM replaces a false zero value with the
	// column default on insert — a switch turned off would come back on. The
	// value is captured before Create and written through a map update when it is
	// false, the same workaround the sensitivity routing table uses.
	wantEnabled := row.Enabled
	err := s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "category"}, {Name: "channel"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"enabled":    wantEnabled,
			"updated_at": row.UpdatedAt,
		}),
	}).Create(row).Error
	if err != nil {
		return err
	}
	if !wantEnabled {
		return s.WithContext(ctx).Model(&model.NotificationSubscription{}).
			Where("user_id = ? AND category = ? AND channel = ?", row.UserID, row.Category, row.Channel).
			Update("enabled", false).Error
	}
	return nil
}

func (s *store) CreateNotificationDigestToken(ctx context.Context, row *model.NotificationDigestToken) error {
	return s.WithContext(ctx).Create(row).Error
}

func (s *store) ConsumeNotificationDigestToken(ctx context.Context, token string, at time.Time) (*model.NotificationDigestToken, bool, error) {
	var row model.NotificationDigestToken
	err := s.WithContext(ctx).Where("token = ?", token).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if row.UsedAt != nil {
		return &row, true, nil
	}
	result := s.WithContext(ctx).Model(&model.NotificationDigestToken{}).
		Where("token = ? AND used_at IS NULL", token).
		Updates(map[string]interface{}{"used_at": at})
	if result.Error != nil {
		return nil, false, result.Error
	}
	if result.RowsAffected == 0 {
		// Another request consumed it between the read and the update.
		return s.ConsumeNotificationDigestToken(ctx, token, at)
	}
	row.UsedAt = &at
	return &row, true, nil
}

func (s *store) ListDigestCandidates(ctx context.Context, tenantID, category string, since time.Time) ([]DigestCandidate, error) {
	rows := make([]DigestCandidate, 0)
	err := s.WithContext(ctx).Table("rgx_notification AS n").
		Select("n.user_id AS user_id, COUNT(*) AS count").
		Joins("LEFT JOIN rgx_notification_subscription AS s ON s.user_id = n.user_id AND s.category = n.category AND s.channel = ?", model.NotificationChannelDigest).
		Where("n.tenant_id = ? AND n.category = ? AND n.read_at IS NULL AND n.created_at >= ? AND (s.enabled IS NULL OR s.enabled = ?)",
			tenantID, category, since, true).
		Group("n.user_id").
		Scan(&rows).Error
	return rows, err
}

func (s *store) PruneNotificationsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	result := s.WithContext(ctx).Where("created_at < ?", cutoff).Delete(&model.Notification{})
	return result.RowsAffected, result.Error
}
