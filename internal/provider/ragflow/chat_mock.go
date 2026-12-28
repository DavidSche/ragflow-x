package ragflow

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// mockChat and mockSession model the in-memory chat state for the Mock
// provider. State is keyed per Mock instance so tests never share data.
type mockChat struct {
	id         string
	name       string
	status     string
	datasetIDs []string
	created    int64
}

type mockSession struct {
	id       string
	name     string
	messages []Message
}

type mockChatDB struct {
	chats    map[string]*mockChat
	sessions map[string]map[string]*mockSession
}

var (
	mockStateMu sync.Mutex
	mockChatMap = map[*Mock]*mockChatDB{}
)

func (m *Mock) chatDB() *mockChatDB {
	mockStateMu.Lock()
	defer mockStateMu.Unlock()
	if d := mockChatMap[m]; d != nil {
		return d
	}
	d := &mockChatDB{
		chats:    map[string]*mockChat{},
		sessions: map[string]map[string]*mockSession{},
	}
	mockChatMap[m] = d
	return d
}

func (m *Mock) ListChats(ctx context.Context) ([]Chat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	out := make([]Chat, 0, len(db.chats))
	for _, ch := range db.chats {
		out = append(out, Chat{ID: ch.id, Name: ch.name, Status: ch.status, DatasetIDs: append([]string(nil), ch.datasetIDs...), CreateTime: ch.created})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Mock) GetChat(ctx context.Context, chatID string) (*Chat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	ch, ok := db.chats[chatID]
	if !ok {
		return nil, fmt.Errorf("chat not found: %s", chatID)
	}
	return &Chat{ID: ch.id, Name: ch.name, Status: ch.status, DatasetIDs: append([]string(nil), ch.datasetIDs...), CreateTime: ch.created}, nil
}

func (m *Mock) CreateChat(ctx context.Context, req CreateChatRequest) (*Chat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.chatCreateRequests = append(m.chatCreateRequests, req)
	db := m.chatDB()
	ch := &mockChat{id: id.New(), name: req.Name, status: "active", datasetIDs: append([]string(nil), req.DatasetIDs...), created: time.Now().Unix()}
	db.chats[ch.id] = ch
	db.sessions[ch.id] = map[string]*mockSession{}
	return &Chat{ID: ch.id, Name: ch.name, Status: ch.status, DatasetIDs: append([]string(nil), ch.datasetIDs...), CreateTime: ch.created}, nil
}

func (m *Mock) UpdateChat(ctx context.Context, chatID string, req UpdateChatRequest) (*Chat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	ch, ok := db.chats[chatID]
	if !ok {
		return nil, fmt.Errorf("chat not found: %s", chatID)
	}
	if req.Name != "" {
		ch.name = req.Name
	}
	if req.DatasetIDs != nil {
		ch.datasetIDs = append([]string(nil), req.DatasetIDs...)
	}
	return &Chat{ID: ch.id, Name: ch.name, Status: ch.status, DatasetIDs: append([]string(nil), ch.datasetIDs...), CreateTime: ch.created}, nil
}

func (m *Mock) DeleteChat(ctx context.Context, chatID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	if _, ok := db.chats[chatID]; !ok {
		return fmt.Errorf("chat not found: %s", chatID)
	}
	delete(db.chats, chatID)
	delete(db.sessions, chatID)
	return nil
}

func (m *Mock) ListChatSessions(ctx context.Context, chatID string, opts SessionListOptions) ([]Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	if _, ok := db.chats[chatID]; !ok {
		return nil, fmt.Errorf("chat not found: %s", chatID)
	}
	out := make([]Session, 0, len(db.sessions[chatID]))
	for _, s := range db.sessions[chatID] {
		out = append(out, Session{ID: s.id, ChatID: chatID, Name: s.name, Messages: append([]Message(nil), s.messages...)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Mock) GetChatSession(ctx context.Context, chatID, sessionID string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	s, ok := db.sessions[chatID][sessionID]
	if !ok {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	return &Session{ID: s.id, ChatID: chatID, Name: s.name, Messages: append([]Message(nil), s.messages...)}, nil
}

func (m *Mock) CreateChatSession(ctx context.Context, chatID, name string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	if _, ok := db.chats[chatID]; !ok {
		return nil, fmt.Errorf("chat not found: %s", chatID)
	}
	s := &mockSession{id: id.New(), name: name}
	if db.sessions[chatID] == nil {
		db.sessions[chatID] = map[string]*mockSession{}
	}
	db.sessions[chatID][s.id] = s
	return &Session{ID: s.id, ChatID: chatID, Name: s.name}, nil
}

func (m *Mock) DeleteChatSessions(ctx context.Context, chatID string, sessionIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	byID := map[string]bool{}
	for _, sid := range sessionIDs {
		byID[sid] = true
	}
	for sid := range db.sessions[chatID] {
		if byID[sid] {
			delete(db.sessions[chatID], sid)
		}
	}
	return nil
}

func (m *Mock) ListSessionMessages(ctx context.Context, chatID, sessionID string) ([]Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	s, ok := db.sessions[chatID][sessionID]
	if !ok {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	return append([]Message(nil), s.messages...), nil
}

func (m *Mock) ListChatSessionMessages(ctx context.Context, chatID, sessionID string, opts SessionMessagePageOptions) ([]Message, string, error) {
	s, err := m.GetChatSession(ctx, chatID, sessionID)
	if err != nil {
		return nil, "", err
	}
	items, next := pageSessionMessages(s.Messages, opts)
	return items, next, nil
}

// effectiveMetadataCondition resolves the condition a request carries:
// extra_body.metadata_condition wins over the top-level field (OpenAI-
// compatible semantics, doc/123 §6.1).
func effectiveMetadataCondition(req CompletionRequest) *MetadataCondition {
	if req.ExtraBody != nil && req.ExtraBody.MetadataCondition != nil {
		return req.ExtraBody.MetadataCondition
	}
	return req.MetadataCondition
}

// ChatCompletionCalls reports how many non-streaming provider chat calls were
// actually dispatched. Service tests use it to prove an admission gate refused
// before any provider request.
func (m *Mock) ChatCompletionCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.chatCompletionCalls
}

// StreamChatCompletionCalls reports how many streaming provider chat calls were
// actually dispatched.
func (m *Mock) StreamChatCompletionCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.streamChatCompletionCalls
}

// AgentChatCompletionCalls reports how many agent completion calls reached the
// provider (the streaming path delegates to the non-streaming call).
func (m *Mock) AgentChatCompletionCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.agentChatCompletionCalls
}

// SearchAppCompletionCalls reports how many search-app completion calls reached
// the provider (the streaming path delegates to the non-streaming call).
func (m *Mock) SearchAppCompletionCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.searchAppCompletionCalls
}

func (m *Mock) ChatCompletion(ctx context.Context, chatID string, req CompletionRequest) (*CompletionResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.chatCompletionCalls++
	m.lastChatCondition = effectiveMetadataCondition(req)
	m.lastChatMessages = append([]Message(nil), req.Messages...)
	m.lastChatFiles = append([]map[string]interface{}(nil), req.Files...)
	db := m.chatDB()
	if _, ok := db.chats[chatID]; !ok {
		return nil, fmt.Errorf("chat not found: %s", chatID)
	}
	s := m.mockEnsureSessionLocked(db, chatID, req.SessionID)
	s.messages = append(s.messages, req.Messages...)
	return &CompletionResponse{
		ID:        "mock-cmpl-" + chatID,
		SessionID: s.id,
		Choices:   []CompletionChoice{{Message: Message{Role: "assistant", Content: "ok (mock chat)"}}},
		Usage:     &CompletionUsage{PromptTokens: 10, CompletionTokens: 5},
		// Non-streaming completions mirror the streaming citation contract so
		// answer snapshots carry the same evidence (doc/118 F-10).
		Reference: []map[string]interface{}{{
			"id": "mock-citation-1", "content": "mock citation evidence",
			"document_name": "mock-doc", "dataset_id": "mock-dataset",
			"document_id": "mock-document", "chunk_id": "mock-chunk",
		}},
	}, nil
}

func (m *Mock) StreamChatCompletion(ctx context.Context, chatID string, req CompletionRequest, w io.Writer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.streamChatCompletionCalls++
	m.lastChatCondition = effectiveMetadataCondition(req)
	m.lastChatMessages = append([]Message(nil), req.Messages...)
	m.lastChatFiles = append([]map[string]interface{}(nil), req.Files...)
	db := m.chatDB()
	if _, ok := db.chats[chatID]; !ok {
		return fmt.Errorf("chat not found: %s", chatID)
	}
	fault := m.streamFault
	if fault != (StreamFault{}) {
		m.streamFaultCalls++
		m.streamFault = StreamFault{}
	}
	if handled, err := writeStreamFault(w, fault); handled {
		return err
	}
	_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"role":"assistant","content":"ok (mock stream)"}}]}`+"\n\n")
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	return nil
}

func (m *Mock) mockEnsureSessionLocked(db *mockChatDB, chatID, sessionID string) *mockSession {
	if s := db.sessions[chatID][sessionID]; s != nil {
		return s
	}
	if db.sessions[chatID] == nil {
		db.sessions[chatID] = map[string]*mockSession{}
	}
	name := "New session"
	if sessionID == "" {
		sessionID = id.New()
	}
	s := &mockSession{id: sessionID, name: name}
	db.sessions[chatID][sessionID] = s
	return s
}

func (m *Mock) UpdateChatSession(ctx context.Context, chatID, sessionID, name string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db := m.chatDB()
	s, ok := db.sessions[chatID][sessionID]
	if !ok {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	s.name = name
	return &Session{ID: s.id, ChatID: chatID, Name: s.name, Messages: append([]Message(nil), s.messages...)}, nil
}

func (m *Mock) GetChunk(ctx context.Context, datasetID, documentID, chunkID string) (*Chunk, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, chunk := range m.chunks[datasetID] {
		if chunk.id == chunkID && chunk.documentID == documentID {
			return &Chunk{
				ID: chunk.id, Content: chunk.content, DocumentID: chunk.documentID,
				DocName: chunk.docName, ImageID: chunk.imageID, Available: chunk.available,
			}, nil
		}
	}
	for _, d := range m.datasets {
		if d.id != datasetID {
			continue
		}
		for _, doc := range d.docs {
			if doc.id == documentID {
				return &Chunk{ID: chunkID, DocumentID: documentID, DocName: doc.name, Content: "mock chunk content for " + doc.name}, nil
			}
		}
	}
	return nil, fmt.Errorf("chunk not found")
}

// ListModels mirrors an engine that has one model registered per writable type.
// Returning an empty list used to be harmless, but dataset creation now refuses
// to invent an embedding model (RAGFlow substitutes the literal "0" and fails),
// so the mock must look like a configured engine or every dataset-creating test
// would trip the guard instead of testing its own subject.
func (m *Mock) ListModels(ctx context.Context, modelType string) ([]AddedModel, error) {
	if modelType != "" && !validDefaultModelType(modelType) {
		return nil, nil
	}
	types := []string{"embedding", "chat"}
	if modelType != "" {
		types = []string{modelType}
	}
	out := make([]AddedModel, 0, len(types))
	for _, modelKind := range types {
		out = append(out, AddedModel{
			ModelID:  "mock-" + modelKind + "-model",
			Name:     "mock-" + modelKind + "-model",
			Type:     []string{modelKind},
			Provider: "Mock",
			Instance: "mock-instance",
		})
	}
	return out, nil
}

func (m *Mock) ListDefaultModels(ctx context.Context) ([]DefaultModel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]DefaultModel, 0, len(m.defaults))
	for _, dm := range m.defaults {
		out = append(out, dm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out, nil
}

// SetDefaultModel implements the Client interface for the Mock provider. It
// validates the model type against the v1.0.0 vocabulary (doc/269 §3.1): every
// type except decision is accepted, so decision is rejected with the upstream
// "model type %s is invalid" business error (doc/269 §3.2). Accepted writes are
// recorded so tests can assert the all-empty clear path.
func (m *Mock) SetDefaultModel(ctx context.Context, req SetDefaultModelRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validDefaultModelType(req.ModelType) {
		return &Error{
			Type:       ErrorTypeBusiness,
			HTTPStatus: http.StatusOK,
			Message:    fmt.Sprintf("model type %s is invalid", req.ModelType),
		}
	}
	if req.ModelID != "" {
		m.defaults[req.ModelType] = DefaultModel{ModelID: req.ModelID, Type: req.ModelType}
	} else {
		delete(m.defaults, req.ModelType)
	}
	return nil
}

// validDefaultModelType reports whether modelType belongs to the RAGFlow v1.0.0
// default-model vocabulary (doc/269 §3.1): 7 types, decision absent.
func validDefaultModelType(modelType string) bool {
	switch modelType {
	case "chat", "embedding", "rerank", "speech2text", "image2text", "tts", "ocr":
		return true
	default:
		return false
	}
}
