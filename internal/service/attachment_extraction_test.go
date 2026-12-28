package service

import (
	"archive/zip"
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func buildDocxWithDocumentXML(t *testing.T, documentXML []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(documentXML); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildDocxWithoutDocumentXML(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("word/styles.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("<w:styles/>")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAnalyzeAttachmentTextClosedStates(t *testing.T) {
	t.Run("extracted", func(t *testing.T) {
		got := analyzeAttachmentText("notes.txt", []byte("hello"))
		if got.State != model.AttachmentExtractionExtracted || got.Text != "hello" ||
			got.Version != attachmentExtractionVersion || got.Digest != extractionDigest("hello") {
			t.Fatalf("unexpected extraction result: %+v", got)
		}
	})
	t.Run("partial truncates to rune budget", func(t *testing.T) {
		content := strings.Repeat("a", maxAttachmentExtractedRunes+1)
		got := analyzeAttachmentText("long.txt", []byte(content))
		if got.State != model.AttachmentExtractionPartial {
			t.Fatalf("state = %q, want partial", got.State)
		}
		if got.Text != strings.Repeat("a", maxAttachmentExtractedRunes)+"\n[truncated]" {
			t.Fatalf("unexpected truncated text length %d", len(got.Text))
		}
		if got.Digest != extractionDigest(got.Text) {
			t.Fatal("digest must cover the exactly-extracted text")
		}
	})
	t.Run("unsupported clamps extension", func(t *testing.T) {
		got := analyzeAttachmentText("scan.PDF", []byte("%PDF"))
		if got.State != model.AttachmentExtractionUnsupported {
			t.Fatalf("state = %q, want unsupported", got.State)
		}
	})
	t.Run("corrupt text bytes", func(t *testing.T) {
		got := analyzeAttachmentText("bad.txt", []byte{0xff, 0x00, 0xfe})
		if got.State != model.AttachmentExtractionCorrupt {
			t.Fatalf("state = %q, want corrupt", got.State)
		}
	})
	t.Run("no usable text", func(t *testing.T) {
		got := analyzeAttachmentText("blank.md", []byte(" \n\t "))
		if got.State != model.AttachmentExtractionNoUsableText {
			t.Fatalf("state = %q, want no_usable_text", got.State)
		}
	})
	t.Run("corrupt docx package", func(t *testing.T) {
		got := analyzeAttachmentText("broken.docx", []byte("not a zip"))
		if got.State != model.AttachmentExtractionCorrupt {
			t.Fatalf("state = %q, want corrupt", got.State)
		}
	})
	t.Run("docx missing document part is corrupt", func(t *testing.T) {
		got := analyzeAttachmentText("missing.docx", buildDocxWithoutDocumentXML(t))
		if got.State != model.AttachmentExtractionCorrupt {
			t.Fatalf("state = %q, want corrupt", got.State)
		}
	})
	t.Run("docx with empty document is no usable text", func(t *testing.T) {
		got := analyzeAttachmentText("empty.docx", buildDocxWithDocumentXML(t, []byte("<w:document><w:body/></w:document>")))
		if got.State != model.AttachmentExtractionNoUsableText {
			t.Fatalf("state = %q, want no_usable_text", got.State)
		}
	})
	t.Run("docx over decompressed budget is too large", func(t *testing.T) {
		// The compressed package stays far below the 20MB upload limit, but its
		// XML expands past the decompression budget.
		document := bytes.Repeat([]byte("a"), maxAttachmentDocxXMLBytes+1)
		docx := buildDocxWithDocumentXML(t, document)
		if len(docx) >= maxChatAttachmentBytes {
			t.Fatalf("fixture compressed size %d must stay under upload limit", len(docx))
		}
		got := analyzeAttachmentText("bomb.docx", docx)
		if got.State != model.AttachmentExtractionTooLarge {
			t.Fatalf("state = %q, want too_large", got.State)
		}
	})
}

func TestAttachmentExtractionSendableTable(t *testing.T) {
	cases := []struct {
		state string
		want  bool
	}{
		{model.AttachmentExtractionExtracted, true},
		{model.AttachmentExtractionPartial, true},
		{model.AttachmentExtractionNoUsableText, false},
		{model.AttachmentExtractionUnsupported, false},
		{model.AttachmentExtractionCorrupt, false},
		{model.AttachmentExtractionTooLarge, false},
		{model.AttachmentExtractionFailed, false},
	}
	for _, tc := range cases {
		if got := attachmentExtractionSendable(tc.state); got != tc.want {
			t.Errorf("attachmentExtractionSendable(%q) = %v, want %v", tc.state, got, tc.want)
		}
	}
}

func TestAttachmentConsumeRejectsEveryUnsendableExtractionState(t *testing.T) {
	ctx := context.Background()
	svc, gdb := newAttachmentPhase2Service(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{
		model.AttachmentExtractionNoUsableText,
		model.AttachmentExtractionUnsupported,
		model.AttachmentExtractionCorrupt,
		model.AttachmentExtractionTooLarge,
		model.AttachmentExtractionFailed,
	} {
		t.Run(state, func(t *testing.T) {
			uploaded := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, state+".txt", []byte("sendable before tampering"))
			if err := gdb.Model(&model.AttachmentTicket{}).
				Where("tenant_id = ? AND purpose = ? AND file_id = ?", tenant.ID, model.AttachmentPurposeChat, uploaded.ID).
				Update("extraction_state", state).Error; err != nil {
				t.Fatal(err)
			}
			var count int64
			if err := gdb.Model(&model.AttachmentConsumeRequest{}).
				Where("tenant_id = ? AND actor_id = ?", tenant.ID, "user-1").Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			before := count
			_, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "unsendable-" + state}), AttachmentConsumeInput{
				TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
				AppID: chat.ID, SessionID: session.ID, Question: "q",
				Files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}},
			})
			if err == nil {
				t.Fatalf("state %q must not be sendable", state)
			}
			requireAttachmentError(t, err, 400, httperr.CodeAttachmentReferenceInvalid)
			if err := gdb.Model(&model.AttachmentConsumeRequest{}).
				Where("tenant_id = ? AND actor_id = ?", tenant.ID, "user-1").Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != before {
				t.Fatalf("rejected request must not create a consume request: before=%d after=%d", before, count)
			}
		})
	}
}

func TestUploadChatFileRejectsDocxNoUsableTextAndDecompressionBomb(t *testing.T) {
	svc, tenantID, chatID := newUploadTestService(t)
	ctx := context.Background()
	empty := buildDocxWithDocumentXML(t, []byte("<w:document><w:body/></w:document>"))
	bomb := buildDocxWithDocumentXML(t, bytes.Repeat([]byte("a"), maxAttachmentDocxXMLBytes+1))
	cases := []struct {
		name     string
		content  []byte
		wantCode int
	}{
		{name: "empty document", content: empty, wantCode: httperr.CodeAttachmentNoUsableText},
		{name: "decompression bomb", content: bomb, wantCode: httperr.CodeAttachmentTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
				TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
				Filename: "report.docx", Content: tc.content,
			})
			he, ok := err.(*httperr.Error)
			if !ok || he.Status != 400 || he.Code != tc.wantCode {
				t.Fatalf("expected 400/%d, got %#v", tc.wantCode, err)
			}
		})
	}
}
