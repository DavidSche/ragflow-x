package service

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func TestParseAnswerContentStructuredBlocks(t *testing.T) {
	content := "# Result\n\nParagraph\n- evidence\n\n| Field | Value |\n| --- | --- |\n| Owner | Finance |\n\n```go\nfmt.Println(\"answer\")\n```\n\n![diagram](https://example.com/diagram.png)\n\n$$E=mc^2$$"
	blocks := parseAnswerContent(content)
	kinds := make([]string, 0, len(blocks))
	for _, block := range blocks {
		kinds = append(kinds, string(block.kind))
	}
	expected := []string{"heading1", "paragraph", "bullet", "table", "code", "image", "formula"}
	if strings.Join(kinds, ",") != strings.Join(expected, ",") {
		t.Fatalf("unexpected blocks: %v", kinds)
	}
	if len(blocks[3].rows) != 2 || blocks[3].rows[1][0] != "Owner" || blocks[3].rows[1][1] != "Finance" {
		t.Fatalf("unexpected table rows: %+v", blocks[3].rows)
	}
}

func TestParseAnswerContentChartBlock(t *testing.T) {
	content := "```chart\n{\"type\":\"bar\",\"title\":\"季度收入\",\"labels\":[\"Q1\",\"Q2\"],\"datasets\":[{\"name\":\"收入\",\"data\":[12.5,18]}]}\n```\n\n```chart\n{\"type\":\"radar\",\"labels\":[\"a\"],\"series\":[{\"data\":[1]}]}\n```\n\n```chart\n{\"type\":\"bar\",\"labels\":[\"a\"],\"series\":[{\"data\":[1]}],\"script\":\"alert(1)\"}\n```\n\n```chart\n{\"type\":\"pie\",\"labels\":[\"a\",\"b\"],\"series\":[{\"data\":[1,2]},{\"data\":[3,4]}]}\n```"
	blocks := parseAnswerContent(content)
	if len(blocks) != 4 {
		t.Fatalf("unexpected block count: %d", len(blocks))
	}
	if blocks[0].kind != exportBlockChart || blocks[0].chart == nil {
		t.Fatalf("valid chart was not parsed: %+v", blocks[0])
	}
	if blocks[0].chart.Type != "bar" || blocks[0].chart.Title != "季度收入" ||
		len(blocks[0].chart.Labels) != 2 || len(blocks[0].chart.Series) != 1 ||
		blocks[0].chart.Series[0].Name != "收入" || blocks[0].chart.Series[0].Data[1] != 18 {
		t.Fatalf("unexpected chart spec: %+v", blocks[0].chart)
	}
	for index := 1; index < len(blocks); index++ {
		if blocks[index].kind != exportBlockCode || blocks[index].chart != nil {
			t.Fatalf("invalid chart %d must degrade to code, got %+v", index, blocks[index])
		}
	}
	rows := exportChartRows(*blocks[0].chart)
	if len(rows) != 3 || rows[0][1] != "收入" || rows[1][1] != "12.5" || rows[2][1] != "18" {
		t.Fatalf("unexpected chart rows: %+v", rows)
	}
}

func TestParseAnswerContentDeepHeadings(t *testing.T) {
	blocks := parseAnswerContent("### Question\n#### Evidence\n####### Not A Heading\n#NoSpace")
	kinds := make([]string, 0, len(blocks))
	for _, block := range blocks {
		kinds = append(kinds, string(block.kind))
	}
	if strings.Join(kinds, ",") != "heading3,heading3,paragraph,paragraph" {
		t.Fatalf("unexpected deep heading blocks: %v", kinds)
	}
}

func TestDOCXRendererStructuredBlocks(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Structured Export Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "structured-export-admin", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	content := "| Field | Value |\n| --- | --- |\n| Owner | Contract Team |\n\n```sql\nSELECT policy FROM documents\n```\n\n```chart\n{\"type\":\"line\",\"title\":\"支出趋势\",\"labels\":[\"Jan\",\"Feb\"],\"series\":[{\"name\":\"金额\",\"data\":[10,20]}]}\n```\n\n![architecture](https://example.com/architecture.png)\n\n$$confidence = support \\times evidence$$"
	answer, err := svc.FinalizeAnswerDelivery(ctx, AnswerDeliveryInput{
		TenantID: tenant.ID, SessionID: "structured-session", AssistantID: "assistant-1",
		PrincipalID: admin.ID, Question: "structured export", RequestID: "request-structured-export",
		AnswerStatus: model.AnswerStatusAnswered, CompletionReason: model.CompletionReasonNormal,
		ReasonCode: "TEST_ANSWERED", Content: content,
	})
	if err != nil {
		t.Fatal(err)
	}
	exported, err := svc.CreateExportForAnswer(ctx, admin.ID, tenant.ID, ExportRequest{
		AnswerSnapshotID: answer.Snapshot.ID, Format: model.ExportFormatDOCX,
		IdempotencyKey: "structured-export-key", TraceID: "trace-structured-export",
	})
	if err != nil || exported.Job.Status != model.ExportJobSucceeded {
		t.Fatalf("structured export: job=%+v err=%v", exported.Job, err)
	}
	contentBytes, err := os.ReadFile(exported.Artifact.FileRef)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(contentBytes), int64(len(contentBytes)))
	if err != nil {
		t.Fatal(err)
	}
	var documentXML string
	for _, file := range reader.File {
		if file.Name != "word/document.xml" {
			continue
		}
		entry, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(entry)
		_ = entry.Close()
		if err != nil {
			t.Fatal(err)
		}
		documentXML = string(data)
	}
	for _, required := range []string{"<w:tbl>", "Contract Team", "SELECT policy", "Chart (line): 支出趋势", "金额", "architecture", "confidence = support"} {
		if !strings.Contains(documentXML, required) {
			t.Fatalf("structured DOCX is missing %q", required)
		}
	}
	if !strings.Contains(documentXML, "structured blocks") {
		t.Fatalf("structured DOCX capability notice is missing")
	}
	if _, err := os.Stat(filepath.Join(svc.DataDir, "exports", tenant.ID)); err != nil {
		t.Fatalf("artifact directory missing: %v", err)
	}
}

func TestExportRendererRejectsUnsupportedSchema(t *testing.T) {
	snapshot := &model.AnswerSnapshot{AnswerSchemaVersion: "answer.v999", Content: "answer"}
	projection := &model.AuthorizationProjection{
		AnswerVisibility:  model.AuthorizationVisibilityVisible,
		ContentVisibility: model.AuthorizationVisibilityVisible,
	}
	job := &model.ExportJob{Format: model.ExportFormatMarkdown}
	_, err := renderExport(snapshot, projection, job, "export-snapshot")
	var expected *httperr.Error
	if !errors.As(err, &expected) || expected.Code != 40134 {
		t.Fatalf("unsupported schema error: %v", err)
	}
}

func TestReportRenderersChartBlocks(t *testing.T) {
	content := "```chart\n{\"type\":\"pie\",\"title\":\"来源占比\",\"labels\":[\"制度\",\"合同\"],\"series\":[{\"data\":[60,40]}]}\n```"
	blocks := parseAnswerContent(content)
	if len(blocks) != 1 || blocks[0].kind != exportBlockChart {
		t.Fatalf("chart block missing: %+v", blocks)
	}
	htmlBody := reportHTMLBlocks(content)
	for _, required := range []string{
		`<figure class="chart" data-chart-type="pie">`,
		"Chart (pie): 来源占比",
		"<table>",
		"制度",
		"language-chart",
	} {
		if !strings.Contains(htmlBody, required) {
			t.Fatalf("report HTML missing %q: %s", required, htmlBody)
		}
	}
	if strings.Contains(htmlBody, "<svg") || strings.Contains(htmlBody, "<script") {
		t.Fatalf("report HTML must stay declarative: %s", htmlBody)
	}
	plain := reportPlainText(content)
	for _, required := range []string{"Chart (pie): 来源占比", "制度 | 60", "合同 | 40"} {
		if !strings.Contains(plain, required) {
			t.Fatalf("report plain text missing %q: %s", required, plain)
		}
	}
}
