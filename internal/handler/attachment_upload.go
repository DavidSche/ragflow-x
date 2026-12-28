package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

const (
	// maxAttachmentUploadBytes is the G2 temporary attachment ceiling (20 MB).
	maxAttachmentUploadBytes = 20 << 20
	// attachmentMultipartOverheadBytes leaves room for multipart boundaries and
	// part headers while keeping the request body close to the file ceiling.
	attachmentMultipartOverheadBytes = 1 << 20
)

// limitAttachmentUploadBody bounds the multipart body before FormFile parses it,
// so an oversized upload cannot be spooled to disk before the file-size check.
func limitAttachmentUploadBody(c *gin.Context) {
	if c.Request.Body != nil {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAttachmentUploadBytes+attachmentMultipartOverheadBytes)
	}
}

// attachmentUploadReadError maps multipart read failures to attachment codes:
// an oversized body is 41403 too_large, not a misleading "file is required".
func attachmentUploadReadError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) ||
		strings.Contains(err.Error(), "request body too large") ||
		strings.Contains(err.Error(), "message too large") {
		return httperr.BadRequest(httperr.CodeAttachmentTooLarge, "too_large: file too large (max 20MB)")
	}
	if errors.Is(err, http.ErrNotMultipart) ||
		strings.Contains(err.Error(), "multipart:") ||
		strings.Contains(err.Error(), "multipart/form-data") {
		return httperr.BadRequest(40000, "upload must be a multipart form with a file field")
	}
	return httperr.BadRequest(40000, "file is required")
}
