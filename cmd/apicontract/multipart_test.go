package main

import (
	"strings"
	"testing"
)

func TestMultipartAnnotationDeclaresFileFieldInsteadOfFakeJSONBody(t *testing.T) {
	c := contract{
		Envelope:    "UploadChatFileEnvelope",
		Method:      "POST",
		Path:        "/api/v1/chat/upload",
		OperationID: "uploadChatFile",
		Summary:     "UploadChatFile uploads a chat attachment",
		Description: describeText(contract{Method: "POST", RequestFormFile: "file"}, "UploadChatFile uploads a chat attachment"),
		Tag:         "chat",
		Params: []param{
			{Name: "chat_id", In: "query", Type: "string", Desc: "查询参数 chat_id"},
			{Name: "source_key", In: "formData", Type: "string", Desc: "表单字段 source_key"},
		},
		RequestFormFile: "file",
		Success:         []success{{Status: 200, Kind: "json", Type: "*ragflow.UploadedFile"}},
	}
	out := annotation(c)
	for _, want := range []string{
		"// @Accept mpfd\n",
		"// @Param file formData file true ",
		"请求体为 multipart/form-data，文件字段名 file",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("annotation missing %q:\n%s", want, out)
		}
	}
	if fileAt, fieldAt := strings.Index(out, "// @Param file formData file"), strings.Index(out, "// @Param source_key formData"); fileAt < 0 || fieldAt < 0 || fileAt > fieldAt {
		t.Fatalf("the file param must precede non-file formData params so swag keeps one multipart body:\n%s", out)
	}
	for _, unwanted := range []string{
		"// @Accept json\n",
		"// @Param body body object",
		"本接口不接受请求体",
	} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("annotation still contains %q:\n%s", unwanted, out)
		}
	}
}
