package ragflow

import (
	"context"
	"errors"
)

// ErrTemporaryAttachmentCleanupUnavailable is returned until the engine's
// temporary-upload blob contract provides a verified single-file delete
// operation. G2 keeps this explicit instead of misusing dataset/document
// deletion or destructive session deletion as a cleanup proof.
var ErrTemporaryAttachmentCleanupUnavailable = errors.New("temporary attachment cleanup is unavailable")

// TemporaryAttachmentCleaner is the optional provider capability used by the
// G2 attachment lifecycle cleanup path.
type TemporaryAttachmentCleaner interface {
	DeleteTemporaryAttachment(ctx context.Context, fileID string) error
}

// DeleteTemporaryAttachment is intentionally unavailable on the HTTP client:
// Phase 0 established that the documented file delete endpoint operates on the
// file table, not on temporary upload blobs, and no verified single-blob
// cleanup contract exists yet.
func (c *HTTPClient) DeleteTemporaryAttachment(ctx context.Context, fileID string) error {
	return ErrTemporaryAttachmentCleanupUnavailable
}

// DeleteTemporaryAttachment models a successful cleanup in unit tests that
// exercise the cleanup state machine; the HTTP provider stays fail-closed.
func (m *Mock) DeleteTemporaryAttachment(ctx context.Context, fileID string) error {
	return nil
}
