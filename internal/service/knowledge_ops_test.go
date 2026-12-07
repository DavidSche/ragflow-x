package service

import (
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

func TestKnowledgeOpsQuestionAndStatusHelpers(t *testing.T) {
	question := lastUserQuestion([]ragflow.Message{
		{Role: "system", Content: "ignored"},
		{Role: "assistant", Content: "old answer"},
		{Role: "user", Content: "  报销  流程  "},
	})
	if question != "  报销  流程  " {
		t.Fatalf("unexpected user question: %q", question)
	}
	if knowledgeStatus("") != model.KnowledgeOpsNoAnswer {
		t.Fatal("empty answer must be classified as no_answer")
	}
	if knowledgeStatus("有依据的答案") != model.KnowledgeOpsCompleted {
		t.Fatal("non-empty answer must be classified as completed")
	}
	if normalized := normalizeKnowledgeQuestion("  报销\n流程  "); len(normalized) != 64 {
		t.Fatalf("expected sha256 hex, got %q", normalized)
	}
	long := strings.Repeat("长", 1200)
	if got := truncateKnowledgeText(long, 1024); len([]rune(got)) != 1024 || !strings.HasSuffix(got, "...") {
		t.Fatalf("unexpected truncation rune count: %d", len([]rune(got)))
	}
	if got := truncateKnowledgeText("  x  ", 2); got != "x" {
		t.Fatalf("unexpected short truncation: %q", got)
	}
}

func TestKnowledgeEventRespectsDatabasePayloadBudgets(t *testing.T) {
	event := knowledgeEvent(
		"t1", "u1", "chat", "chat-1", "session-1", "request-1",
		strings.Repeat("题", 3000), strings.Repeat("答", 3000), 2, 10, 20, 350,
	)
	if len([]rune(event.Question)) != 2048 || !strings.HasSuffix(event.Question, "...") {
		t.Fatalf("question payload budget violated: %d", len([]rune(event.Question)))
	}
	if len([]rune(event.AnswerExcerpt)) != 1024 || !strings.HasSuffix(event.AnswerExcerpt, "...") {
		t.Fatalf("answer payload budget violated: %d", len([]rune(event.AnswerExcerpt)))
	}
}

func TestKnowledgeEventCapturesLatency(t *testing.T) {
	event := knowledgeEvent("t1", "u1", "chat", "chat-1", "session-1", "request-1", "问题", "答案", 2, 10, 20, 350)
	if event.DurationMs != 350 {
		t.Fatalf("unexpected duration: %+v", event)
	}
	if event.RequestID != "request-1" || event.CitationsCount != 2 || event.Status != model.KnowledgeOpsCompleted {
		t.Fatalf("unexpected event core fields: %+v", event)
	}
}

func TestKnowledgeOpsStreamCaptureAccumulatesSSE(t *testing.T) {
	var output strings.Builder
	capture := &knowledgeOpsStreamCapture{w: &output}
	frames := []string{
		`data: {"data":{"content":"答案","reference":[{"chunk":1}]}}` + "\n\n",
		`data: {"usage":{"prompt_tokens":12,"completion_tokens":8}}` + "\n\n",
		"data: [DONE]\n\n",
	}
	for _, frame := range frames {
		if _, err := capture.Write([]byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	if output.String() != strings.Join(frames, "") {
		t.Fatalf("SSE passthrough changed: %q", output.String())
	}
	if capture.answer.String() != "答案" {
		t.Fatalf("unexpected captured answer: %q", capture.answer.String())
	}
	if capture.citations != 1 || capture.tokensIn != 12 || capture.tokensOut != 8 {
		t.Fatalf("unexpected captured metadata: %+v", capture)
	}
}

// flushSpy is an io.Writer that also implements Flush, the way the handler's SSE
// writer does. One flush per provider chunk is the 2026-12-07 fix: without it the
// frames waited in the writer and a long answer looked like a silent stream until
// the handler returned.
type flushSpy struct {
	strings.Builder
	flushes int
}

func (s *flushSpy) Flush() { s.flushes++ }

func TestKnowledgeOpsStreamCaptureFlushesEveryProviderChunk(t *testing.T) {
	writer := &flushSpy{}
	capture := &knowledgeOpsStreamCapture{w: writer}

	first := `data: {"data":{"answer":"第一段","session_id":"session-1"}}` + "\n\n"
	if _, err := capture.Write([]byte(first)); err != nil {
		t.Fatal(err)
	}
	if writer.flushes != 1 {
		t.Fatalf("each provider chunk must reach the client as it arrives, got %d flushes", writer.flushes)
	}
	if !strings.Contains(writer.String(), "第一段") {
		t.Fatalf("first chunk was not written before the next one: %q", writer.String())
	}

	second := `data: {"data":{"answer":"第二段"}}` + "\n\n"
	if _, err := capture.Write([]byte(second)); err != nil {
		t.Fatal(err)
	}
	if writer.flushes != 2 {
		t.Fatalf("the second chunk must be flushed too, got %d flushes", writer.flushes)
	}

	// The handler's closing Flush is the last chance for whatever was already
	// delivered; it must not be the only flush.
	if err := capture.Flush(); err != nil {
		t.Fatal(err)
	}
	if writer.flushes != 3 {
		t.Fatalf("the terminal Flush must also forward, got %d flushes", writer.flushes)
	}
	if capture.answer.String() != "第一段第二段" {
		t.Fatalf("flush bookkeeping changed the captured answer: %q", capture.answer.String())
	}
}

func TestKnowledgeOpsStreamCaptureSuppressesThinkingSSE(t *testing.T) {
	var output strings.Builder
	capture := &knowledgeOpsStreamCapture{w: &output}
	frames := []string{
		`data: {"data":{"start_to_think":true,"answer":""}}` + "\n",
		`data: {"data":{"answer":"private reasoning"}}` + "\n",
		`data: {"data":{"end_to_think":true,"answer":""}}` + "\n",
		`data: {"data":{"answer":"最终答案","reference":[{"chunk":1}]}}` + "\n",
		"data: [DONE]\n",
	}
	for _, frame := range frames {
		if _, err := capture.Write([]byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	if err := capture.Flush(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "private reasoning") {
		t.Fatalf("stream retained thinking: %q", output.String())
	}
	if !strings.Contains(output.String(), `data: {"data":{"answer":"最终答案","reference":[{"chunk":1}]}}`+"\n") {
		t.Fatalf("visible stream answer changed: %q", output.String())
	}
	if capture.answer.String() != "最终答案" {
		t.Fatalf("unexpected captured answer: %q", capture.answer.String())
	}
	if capture.citations != 1 {
		t.Fatalf("unexpected citations: %+v", capture)
	}
}

func TestKnowledgeOpsStreamCaptureSuppressesOpenAIThinkingSSE(t *testing.T) {
	var output strings.Builder
	capture := &knowledgeOpsStreamCapture{w: &output}
	frames := []string{
		`data: {"start_to_think":true}` + "\n",
		`data: {"choices":[{"delta":{"content":"private reasoning"}}]}` + "\n",
		`data: {"end_to_think":true}` + "\n",
		`data: {"choices":[{"delta":{"content":"最终答案"}}]}` + "\n",
	}
	for _, frame := range frames {
		if _, err := capture.Write([]byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	if err := capture.Flush(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "private reasoning") {
		t.Fatalf("stream retained thinking: %q", output.String())
	}
	if !strings.Contains(output.String(), `data: {"choices":[{"delta":{"content":"最终答案"}}]}`+"\n") {
		t.Fatalf("visible stream answer changed: %q", output.String())
	}
	if capture.answer.String() != "最终答案" {
		t.Fatalf("unexpected captured answer: %q", capture.answer.String())
	}
}

func TestKnowledgeOpsStreamCaptureFlushDropsIncompleteThinking(t *testing.T) {
	var output strings.Builder
	capture := &knowledgeOpsStreamCapture{w: &output}
	if _, err := capture.Write([]byte(`data: {"data":{"start_to_think":true,"answer":"private`)); err != nil {
		t.Fatal(err)
	}
	if err := capture.Flush(); err != nil {
		t.Fatal(err)
	}
	if output.String() != "" || capture.answer.String() != "" {
		t.Fatalf("incomplete thinking leaked: output=%q answer=%q", output.String(), capture.answer.String())
	}
}
