package service

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

type failingChatUploadClient struct {
	ragflow.Mock
}

func (c *failingChatUploadClient) UploadChatFile(context.Context, string, []byte) (*ragflow.UploadedFile, error) {
	return nil, errors.New("upstream unavailable")
}

func newUploadTestService(t *testing.T) (*Service, string, string) {
	t.Helper()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(context.Background(), "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(context.Background(), tenant.ID, "upload-chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	return svc, tenant.ID, chat.ID
}

func TestUploadChatFileValidation(t *testing.T) {
	svc, tenantID, chatID := newUploadTestService(t)
	ctx := context.Background()

	cases := []struct {
		name     string
		filename string
		content  []byte
		code     int
	}{
		{name: "missing filename", filename: " ", content: []byte("data"), code: 41401},
		{name: "empty content", filename: "notes.txt", content: nil, code: 41402},
		{name: "oversized content", filename: "notes.txt", content: bytes.Repeat([]byte("a"), 20<<20+1), code: 41403},
		{name: "unsupported type", filename: "notes.exe", content: []byte("data"), code: 41404},
		{name: "unsupported pdf", filename: "notes.pdf", content: []byte("data"), code: 41404},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
				TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
				Filename: tc.filename, Content: tc.content,
			})
			httpErr, ok := err.(*httperr.Error)
			if !ok || httpErr.Code != tc.code {
				t.Fatalf("expected http error %d, got %#v", tc.code, err)
			}
		})
	}
}

func TestUploadChatFileExtractsPlainTextAndDocx(t *testing.T) {
	svc, tenantID, chatID := newUploadTestService(t)
	ctx := context.Background()

	txt, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
		Filename: "notes.txt", Content: []byte("plain body"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if txt.Content != "plain body" {
		t.Fatalf("plain text content was not preserved: %q", txt.Content)
	}
	if txt.UploadTicket == "" {
		t.Fatal("upload did not issue a G2 ticket")
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	file, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("<w:p><w:t>Hello</w:t></w:p><w:p><w:t>World</w:t></w:p>")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	docx, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
		Filename: "report.docx", Content: buf.Bytes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if docx.Content != "Hello\nWorld" {
		t.Fatalf("unexpected docx excerpt: %q", docx.Content)
	}
}

func TestUploadChatFileWrapsProviderFailure(t *testing.T) {
	svc, tenantID, chatID := newUploadTestService(t)
	svc.RAGFlow = &failingChatUploadClient{Mock: *ragflow.NewMock()}
	_, err := svc.UploadChatFile(context.Background(), AttachmentUploadInput{
		TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
		Filename: "notes.txt", Content: []byte("body"),
	})
	httpErr, ok := err.(*httperr.Error)
	if !ok || httpErr.Status != 502 || httpErr.Code != 50232 {
		t.Fatalf("expected upstream 502 error, got %#v", err)
	}
}
