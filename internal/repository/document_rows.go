package repository

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// The row plane's two reads/writes (doc/381).
//
// The table is content-addressed: `(tenant_id, content_hash)` is the identity, and the
// primary key is derived from it in the model. That is what makes the writer safe to
// call from the upload path, which has no revision id to hang the rows on — the
// revision row is created later by the engine's parse (doc/376 has the same shape for
// the snapshot bytes: the writer runs where the bytes are, not where the version is).

// CreateDocumentRowSnapshot stores one row plane. Inserting the same bytes twice is a
// no-op rather than an update: the plane is a pure function of the content hash, so a
// second write would either be identical (nothing to do) or a different parse of the
// same bytes, and overwriting the first would silently change the evidence an already
// stored diff was computed from.
func (s *store) CreateDocumentRowSnapshot(ctx context.Context, row *model.DocumentRowSnapshot) error {
	if row == nil {
		return nil
	}
	return s.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(row).Error
}

// GetDocumentRowSnapshotByContentHash reads the plane for one byte sequence, or nil
// when none was recorded — `nil` is the answer "no row plane was written for these
// bytes", which the diff reports as `not_tabular` rather than as an empty table.
func (s *store) GetDocumentRowSnapshotByContentHash(ctx context.Context, tenantID, contentHash string) (*model.DocumentRowSnapshot, error) {
	if tenantID == "" || contentHash == "" {
		return nil, nil
	}
	var row model.DocumentRowSnapshot
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND content_hash = ?", tenantID, contentHash).
		Take(&row).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}
