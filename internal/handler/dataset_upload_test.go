package handler

import (
	"bytes"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// uploadDoc posts one file to the dataset upload endpoint and returns the
// recorder, so each test reads the status the way the browser would.
func (e *testEnv) uploadDoc(t *testing.T, datasetID, name string, content []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	file, err := writer.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/datasets/"+datasetID+"/documents", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

// TestUploadOverLimitIs413NotFileIsRequired is the regression test for the field
// 400: a body the server refused to read was reported as "file is required",
// which is a lie the caller cannot act on. 413/41300 names the real problem.
func TestUploadOverLimitIs413NotFileIsRequired(t *testing.T) {
	env := setupTestEnv(t)
	security := env.svc.CurrentSecurityConfig()
	security.MaxUploadBytes = 1 << 20
	env.svc.SetSecurityConfig(security)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	dataset, err := env.svc.CreateDataset(t.Context(), env.tenantID, "upload limit")
	if err != nil {
		t.Fatal(err)
	}

	rec := env.uploadDoc(t, dataset.ID, "big.md", bytes.Repeat([]byte("a"), (1<<20)+1024), token)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d: %s", rec.Code, rec.Body.String())
	}
	body := jsonResponse(t, rec)
	if code, _ := body["code"].(float64); code != 41300 {
		t.Fatalf("expected code 41300, got %v (%s)", body["code"], rec.Body.String())
	}
	if msg, _ := body["message"].(string); strings.Contains(msg, "file is required") {
		t.Fatalf("an oversized body must not be reported as a missing file: %q", msg)
	}
}

// TestUploadUnderLimitSucceeds proves the ceiling is the document limit, not the
// JSON body limit. With the old shared 25 MiB cap this request never reached the
// handler at all.
func TestUploadUnderLimitSucceeds(t *testing.T) {
	env := setupTestEnv(t)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	dataset, err := env.svc.CreateDataset(t.Context(), env.tenantID, "upload ok")
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("b"), (8<<20)+7)
	rec := env.uploadDoc(t, dataset.ID, "notes.md", payload, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("an 8 MiB upload must be accepted, got %d: %s", rec.Code, rec.Body.String())
	}
	docs, err := env.svc.RAGFlow.ListDocuments(t.Context(), dataset.RAGFlowDatasetID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Size != int64(len(payload)) {
		t.Fatalf("the engine must receive the whole file: %+v", docs)
	}
}

// TestUploadFormErrorSeparatesBodyLimitFromMissingFile pins the classification
// itself, because the two branches read the same `err` and one of them used to
// swallow the other.
func TestUploadFormErrorSeparatesBodyLimitFromMissingFile(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   int
	}{
		{"body limit", &http.MaxBytesError{Limit: 1024}, 413, 41300},
		{"multipart message too large", errString("multipart: message too large"), 413, 41300},
		{"no file field", errString("http: no such file"), 400, 40000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apiErr := uploadFormError(nil, tc.err)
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

type errString string

func (e errString) Error() string { return string(e) }

// TestEffectiveBodyLimitTracksBothKnobs keeps the transport limit and the
// validation limit on the same number: a body allowed through the middleware but
// refused by the spool would still answer inconsistently.
func TestEffectiveBodyLimitTracksBothKnobs(t *testing.T) {
	env := setupTestEnv(t)
	security := config.Security{MaxRequestBytes: 4 << 20, MaxUploadBytes: 50 << 20}
	env.svc.SetSecurityConfig(security)
	want := int64(50<<20) + (8 << 20)
	if got := env.svc.EffectiveBodyLimit(); got != want {
		t.Fatalf("effective body limit = %d, want %d", got, want)
	}
	security = config.Security{MaxRequestBytes: 90 << 20, MaxUploadBytes: 10 << 20}
	env.svc.SetSecurityConfig(security)
	if got := env.svc.EffectiveBodyLimit(); got != 90<<20 {
		t.Fatalf("the larger cap must win, got %d", got)
	}
}
