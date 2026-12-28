package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func (e *testEnv) uploadChatAttachment(t *testing.T, chatID, name string, content io.Reader, contentType string, token string) *httptest.ResponseRecorder {
	t.Helper()
	mux := gin.New()
	mux.Use(middleware.Auth(e.svc.JWT, e.svc))
	mux.POST("/api/v1/chat/upload", e.h.UploadChatFile)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/chat/upload?chat_id="+chatID, content)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func uploadRecorderCode(t *testing.T, rec *httptest.ResponseRecorder) (int, string) {
	t.Helper()
	var body struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, rec.Body.String())
	}
	return body.Code, body.Message
}

// TestChatUploadOverLimitIs41403NotFileIsRequired closes the same lie the dataset
// upload route fixed (doc/350 §3): an attachment the server refused to read used
// to come back 400/40000 "file is required" even though the file was sent.
func TestChatUploadOverLimitIs41403NotFileIsRequired(t *testing.T) {
	env := setupTestEnv(t)
	chat, err := env.svc.CreateChat(t.Context(), env.tenantID, "upload-limit-chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)

	content := bytes.Repeat([]byte("a"), (20<<20)+1024)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	file, err := writer.CreateFormFile("file", "big.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	rec := env.uploadChatAttachment(t, chat.ID, "big.txt", &body, writer.FormDataContentType(), token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	code, msg := uploadRecorderCode(t, rec)
	if code != httperr.CodeAttachmentTooLarge {
		t.Fatalf("expected code %d, got %d (%s)", httperr.CodeAttachmentTooLarge, code, msg)
	}
	if strings.Contains(msg, "file is required") {
		t.Fatalf("an oversized attachment must not be reported as a missing file: %q", msg)
	}
}

// TestChatUploadBodyCapMapsTo41403 streams a body past the multipart guard and
// proves the transport-level refusal is classified before the handler checks
// header.Size (so nothing is spooled and no misleading 40000 is returned).
func TestChatUploadBodyCapMapsTo41403(t *testing.T) {
	env := setupTestEnv(t)
	chat, err := env.svc.CreateChat(t.Context(), env.tenantID, "upload-body-cap-chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)

	const boundary = "rgx-upload-boundary"
	prefix := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"big.txt\"\r\nContent-Type: text/plain\r\n\r\n"
	suffix := "\r\n--" + boundary + "--\r\n"
	stream := io.MultiReader(
		strings.NewReader(prefix),
		io.LimitReader(zeroReader{}, maxAttachmentUploadBytes+attachmentMultipartOverheadBytes),
		strings.NewReader(suffix),
	)
	rec := env.uploadChatAttachment(t, chat.ID, "big.txt", stream, "multipart/form-data; boundary="+boundary, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	code, msg := uploadRecorderCode(t, rec)
	if code != httperr.CodeAttachmentTooLarge {
		t.Fatalf("expected code %d, got %d (%s)", httperr.CodeAttachmentTooLarge, code, msg)
	}
}

// TestChatUploadMissingFileStays40000 keeps the ordinary missing-field refusal.
func TestChatUploadMissingFileStays40000(t *testing.T) {
	env := setupTestEnv(t)
	chat, err := env.svc.CreateChat(t.Context(), env.tenantID, "upload-missing-chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("note", "no file here"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	rec := env.uploadChatAttachment(t, chat.ID, "", &body, writer.FormDataContentType(), token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	code, msg := uploadRecorderCode(t, rec)
	if code != 40000 || msg != "file is required" {
		t.Fatalf("expected 40000 file is required, got %d %q", code, msg)
	}
}

func TestAttachmentUploadReadErrorClassification(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   int
	}{
		{"body limit", &http.MaxBytesError{Limit: 1024}, 400, httperr.CodeAttachmentTooLarge},
		{"multipart message too large", errString("multipart: message too large"), 400, httperr.CodeAttachmentTooLarge},
		{"not multipart", http.ErrNotMultipart, 400, 40000},
		{"malformed multipart", errString("multipart: NextPart: EOF"), 400, 40000},
		{"missing file", errString("http: no such file"), 400, 40000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apiErr := attachmentUploadReadError(tc.err)
			var typed *httperr.Error
			if !errors.As(apiErr, &typed) {
				t.Fatalf("expected a typed error, got %v", apiErr)
			}
			if typed.Status != tc.status || typed.Code != tc.code {
				t.Fatalf("expected %d/%d, got %d/%d (%v)", tc.status, tc.code, typed.Status, typed.Code, apiErr)
			}
		})
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'z'
	}
	return len(p), nil
}
