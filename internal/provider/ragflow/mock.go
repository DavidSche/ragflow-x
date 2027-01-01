package ragflow

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// Mock is an in-memory RAGFlow provider used for local development and tests.
// It is NOT safe for production; it exists so the full service flow can run
// without a live RAGFlow instance.
type Mock struct {
	mu                              sync.Mutex
	datasets                        map[string]*mockDataset
	datasetConfigs                  map[string]DatasetConfig
	documents                       map[string][]*mockDocument
	providers                       map[string]*mockProvider
	metadata                        map[string]map[string]map[string]interface{}
	chunks                          map[string][]*mockChunk
	searchApps                      map[string]*mockSearchApp
	memories                        map[string]*mockMemory
	defaults                        map[string]DefaultModel
	agents                          map[string]*mockAgent
	pipelines                       map[string]PipelineTemplateDetail
	agentTemplates                  map[string]AgentTemplate
	agentTemplateOrder              []string
	pipelineOrder                   []string
	lastPipelineID                  string
	engineVersion                   string
	chatCreateRequests              []CreateChatRequest
	lastChatCondition               *MetadataCondition
	lastChatMessages                []Message
	lastChatFiles                   []map[string]interface{}
	lastSearchCondition             *MetadataCondition
	lastRetrieval                   *RetrieveDatasetsRequest
	lastRetrievalTesting            *RetrievalTestingRequest
	retrievalTestingCalls           int
	lastSearchDataset               *SearchDatasetRequest
	artifacts                       map[string][]DatasetArtifact
	lastArtifacts                   *DatasetArtifactFilter
	artifactDetails                 map[string]map[string]map[string]DatasetArtifactDetail
	lastArtifactDetail              *DatasetArtifactDetail
	compilationStatuses             map[string]CompilationStatus
	lastCompilationStatusDataset    string
	compilationTemplates            map[CompilationTemplateSource][]CompilationTemplate
	compilationTemplateGroups       map[string]CompilationTemplateGroup
	compilationTemplateOrder        []string
	lastTemplateGroupListFilter     *CompilationTemplateGroupFilter
	lastTemplateGroupSaved          *CompilationTemplateGroupRequest
	lastTemplateGroupUpdatedID      string
	lastTemplateGroupUpdate         *CompilationTemplateGroupRequest
	lastTemplateGroupDeletedID      string
	lastDocumentParseConfig         *DocumentParseConfigUpdate
	lastParseDocumentIDs            []string
	lastIngestDocumentIDs           []string
	renameCalls                     int
	memorySearchCalls               int
	lastMemorySearchParams          *MemorySearchParams
	lastAgentMessages               []Message
	memoryAddCalls                  int
	lastMemoryAddRequest            *AddMessageRequest
	nextMemoryMessageContent        string
	memoryAddError                  error
	memoryListMessagesFilteredCalls int
	memoryListMessagesError         error
	suppressNextMemoryMessages      bool
	listDatasetsGate                *ListDatasetsGate
	streamFault                     StreamFault
	streamFaultCalls                int
	chatCompletionCalls             int
	streamChatCompletionCalls       int
	agentChatCompletionCalls        int
	searchAppCompletionCalls        int
}

// StreamFault describes a deterministic mid-stream failure that the mock
// provider must reproduce. It exists so the streaming error contract can be
// tested without a live upstream (doc/227 C3.3).
//
// The zero value is "no fault", which keeps every existing test unchanged.
type StreamFault struct {
	// ContentBeforeFault is written as one assistant delta before the fault.
	ContentBeforeFault string
	// ErrorFrame makes the mock emit an in-band OpenAI-compatible error frame
	// (`data: {"error": {...}}`) and then close the stream cleanly, which is
	// what RAGFlow does when retrieval or generation fails after the first
	// content frame.
	ErrorFrame bool
	// ErrorCode is the code carried by ErrorFrame. Defaults to 500.
	ErrorCode int
	// ErrorMessage is the message carried by ErrorFrame.
	ErrorMessage string
	// TransportError makes the mock fail the write path instead of writing an
	// error frame, modelling a dropped upstream connection.
	TransportError string
}

// ListDatasetsGate parks the next ListDatasets call between its data read and
// its return, so a caller (a resource scan, in practice) can be held open at a
// point where its side effects are committed but its run is still active.
//
// Concurrency contracts such as "a second scan must be rejected while one is
// running" would otherwise depend on goroutine scheduling: on a fast machine the
// first scan finishes before the second one starts, and the second scan is then
// legitimately accepted. Entered and Release make the interleaving explicit.
type ListDatasetsGate struct {
	// Entered receives one value when ListDatasets reaches the gate.
	Entered chan struct{}
	// Release unblocks ListDatasets once the test has observed the interleaving.
	Release chan struct{}
}

// ConfigureListDatasetsGate installs the gate for the next ListDatasets call and
// returns the previous one so tests can restore it.
func (m *Mock) ConfigureListDatasetsGate(gate *ListDatasetsGate) *ListDatasetsGate {
	m.mu.Lock()
	defer m.mu.Unlock()
	previous := m.listDatasetsGate
	m.listDatasetsGate = gate
	return previous
}

// ConfigureStreamFault installs the fault the next streaming calls reproduce
// and returns the previous configuration so tests can restore it.
func (m *Mock) ConfigureStreamFault(fault StreamFault) StreamFault {
	m.mu.Lock()
	defer m.mu.Unlock()
	previous := m.streamFault
	m.streamFault = fault
	return previous
}

// StreamFaultCalls reports how many streaming calls consumed the fault.
func (m *Mock) StreamFaultCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.streamFaultCalls
}

// LastChatMetadataCondition returns the metadata condition received by the
// most recent mock chat completion (doc/123 contract assertions).
func (m *Mock) LastChatMetadataCondition() *MetadataCondition {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastChatCondition
}

// LastChatCompletionMessages returns messages sent to the latest chat
// completion, including governance-injected system context.
func (m *Mock) LastChatCompletionMessages() []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Message(nil), m.lastChatMessages...)
}

// LastChatCompletionFiles returns the top-level files sent to the latest chat
// completion. Callers must route attachment descriptors on the last user
// message instead (doc/develop/456 §2.3).
func (m *Mock) LastChatCompletionFiles() []map[string]interface{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]interface{}(nil), m.lastChatFiles...)
}

// LastSearchMetadataCondition returns the metadata condition received by the
// most recent mock search completion.
func (m *Mock) LastSearchMetadataCondition() *MetadataCondition {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastSearchCondition
}

// LastAgentCompletionMessages returns messages sent to the latest agent
// completion, including governance-injected system context.
func (m *Mock) LastAgentCompletionMessages() []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Message(nil), m.lastAgentMessages...)
}

// LastRetrievalRequest returns the latest generic retrieval request received
// by the mock. It is used by capability and pushdown contract tests.
func (m *Mock) LastRetrievalRequest() *RetrieveDatasetsRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastRetrieval == nil {
		return nil
	}
	captured := *m.lastRetrieval
	return &captured
}

// LastRetrievalTestingRequest returns the latest retrieval-testing request.
func (m *Mock) LastRetrievalTestingRequest() *RetrievalTestingRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastRetrievalTesting == nil {
		return nil
	}
	captured := *m.lastRetrievalTesting
	return &captured
}

// RetrievalTestingCalls returns how many times RetrievalTesting was invoked.
func (m *Mock) RetrievalTestingCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.retrievalTestingCalls
}

func (m *Mock) LastSearchDatasetRequest() *SearchDatasetRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastSearchDataset == nil {
		return nil
	}
	captured := *m.lastSearchDataset
	return &captured
}

// SetMemoryAddError injects a deterministic provider failure for Memory write
// dispatch tests. It does not change the message store.
func (m *Mock) SetMemoryAddError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.memoryAddError = err
}

// SetMemoryListMessagesFilteredError injects a deterministic filtered-list
// failure for Memory dispatch and compensation tests.
func (m *Mock) SetMemoryListMessagesFilteredError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.memoryListMessagesError = err
}

// SetMemoryListMessagesSuppressNext makes the next filtered list return an
// empty page after a successful write, simulating RAGFlow visibility delay.
func (m *Mock) SetMemoryListMessagesSuppressNext(suppress bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.suppressNextMemoryMessages = suppress
}

// MemoryAddCalls returns the number of POST /messages dispatch attempts.
func (m *Mock) MemoryAddCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.memoryAddCalls
}

// MemoryListMessagesFilteredCalls returns the number of filtered list attempts.
func (m *Mock) MemoryListMessagesFilteredCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.memoryListMessagesFilteredCalls
}

// LastMemoryAddRequest returns the latest Memory write request.
func (m *Mock) LastMemoryAddRequest() *AddMessageRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastMemoryAddRequest == nil {
		return nil
	}
	captured := *m.lastMemoryAddRequest
	return &captured
}

// Compile-time assertion that Mock implements Client.
// SetDatasetArtifacts installs deterministic compiled artifacts for contract
// and local capability tests.
func (m *Mock) SetDatasetArtifacts(datasetID string, artifacts []DatasetArtifact) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.artifacts[datasetID] = append([]DatasetArtifact(nil), artifacts...)
}

// SetDatasetArtifactDetail installs one deterministic artifact payload.
func (m *Mock) SetDatasetArtifactDetail(datasetID string, detail DatasetArtifactDetail) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pageType := strings.TrimSpace(detail.PageType)
	slug := strings.TrimSpace(detail.Slug)
	if m.artifactDetails[datasetID] == nil {
		m.artifactDetails[datasetID] = map[string]map[string]DatasetArtifactDetail{}
	}
	if m.artifactDetails[datasetID][pageType] == nil {
		m.artifactDetails[datasetID][pageType] = map[string]DatasetArtifactDetail{}
	}
	m.artifactDetails[datasetID][pageType][slug] = detail
}

// LastDatasetArtifactDetail returns the artifact payload last returned by Mock.
func (m *Mock) LastDatasetArtifactDetail() *DatasetArtifactDetail {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastArtifactDetail == nil {
		return nil
	}
	captured := *m.lastArtifactDetail
	return &captured
}

// LastDatasetArtifactFilter returns the latest artifact list request.
func (m *Mock) LastDatasetArtifactFilter() *DatasetArtifactFilter {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastArtifacts == nil {
		return nil
	}
	captured := *m.lastArtifacts
	return &captured
}

var _ Client = (*Mock)(nil)

type mockDataset struct {
	id   string
	name string
	docs []*mockDocument
}

type mockDocument struct {
	id           string
	name         string
	status       string
	parserID     string
	pipelineID   string
	chunkCount   int64
	parserConfig map[string]interface{}
	createTime   int64
	updateTime   int64
	size         int64
	// content is the file as it was uploaded, so DownloadDocument can answer with
	// the same bytes the engine would. CreateDocument used to read the stream and
	// throw it away, which made every content hash in a test a guess: the only
	// digits a test could check were `size`, and two different files of equal length
	// were indistinguishable (doc/develop/419 row 19 adopts documents *by* hash).
	content []byte
}

type mockChunk struct {
	id         string
	content    string
	documentID string
	docName    string
	imageID    string
	available  bool
	keywords   []string
	questions  []string
}

// NewMock creates an empty Mock.
func NewMock() *Mock {
	mock := &Mock{
		datasets:                  map[string]*mockDataset{},
		datasetConfigs:            map[string]DatasetConfig{},
		documents:                 map[string][]*mockDocument{},
		providers:                 map[string]*mockProvider{},
		metadata:                  map[string]map[string]map[string]interface{}{},
		chunks:                    map[string][]*mockChunk{},
		searchApps:                map[string]*mockSearchApp{},
		memories:                  map[string]*mockMemory{},
		agents:                    map[string]*mockAgent{},
		defaults:                  map[string]DefaultModel{},
		pipelines:                 map[string]PipelineTemplateDetail{},
		agentTemplates:            map[string]AgentTemplate{},
		artifacts:                 map[string][]DatasetArtifact{},
		artifactDetails:           map[string]map[string]map[string]DatasetArtifactDetail{},
		compilationStatuses:       map[string]CompilationStatus{},
		compilationTemplates:      map[CompilationTemplateSource][]CompilationTemplate{},
		compilationTemplateGroups: map[string]CompilationTemplateGroup{},
	}
	mock.SetCompilationTemplates(CompilationTemplateSourceBuiltins, []CompilationTemplate{
		{ID: "graph", Kind: "graph", DisplayName: "Graph"},
		{ID: "tree", Kind: "tree", DisplayName: "Tree"},
		{ID: "page_index", Kind: "page_index", DisplayName: "Page Index"},
		{ID: "wiki", Kind: "wiki", DisplayName: "Wiki"},
	})
	return mock
}

// Name implements the Client interface.
func (m *Mock) Name() string { return "mock" }

// ChatCreateRequests exposes captured chat create calls for service tests.
func (m *Mock) ChatCreateRequests() []CreateChatRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	requests := make([]CreateChatRequest, len(m.chatCreateRequests))
	copy(requests, m.chatCreateRequests)
	return requests
}

func (m *Mock) EngineVersion(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.engineVersion != "" {
		return m.engineVersion, nil
	}
	// Default to the pinned baseline, not a literal: an engine below the
	// verified band degrades the version gate, so a hardcoded older default
	// turns every mock-backed E2E into a "blocked version" test the moment the
	// pin is raised (doc/262 §抬版钉).
	return PinnedBaselineVersion(), nil
}

// SetEngineVersion pins the version the mock reports through EngineVersion so
// version-band behaviour (compilation engine kind mapping, capability matrix)
// can be exercised per band. Empty restores the default pinned baseline.
func (m *Mock) SetEngineVersion(version string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.engineVersion = version
}

func (m *Mock) CreateDataset(ctx context.Context, req CreateDatasetRequest) (*Dataset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ds := &mockDataset{id: id.New(), name: req.Name}
	m.datasets[ds.id] = ds
	return &Dataset{ID: ds.id, Name: ds.name}, nil
}

func (m *Mock) ListDatasets(ctx context.Context) ([]Dataset, error) {
	m.mu.Lock()
	gate := m.listDatasetsGate
	m.listDatasetsGate = nil
	out := make([]Dataset, 0, len(m.datasets))
	for _, ds := range m.datasets {
		out = append(out, Dataset{ID: ds.id, Name: ds.name, DocumentCount: int64(len(ds.docs))})
	}
	m.mu.Unlock()
	if gate != nil {
		if gate.Entered != nil {
			gate.Entered <- struct{}{}
		}
		if gate.Release != nil {
			select {
			case <-gate.Release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return out, nil
}

func (m *Mock) DeleteDataset(ctx context.Context, idStr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.datasets[idStr]; !ok {
		return fmt.Errorf("dataset not found: %s", idStr)
	}
	delete(m.datasets, idStr)
	delete(m.documents, idStr)
	return nil
}

func (m *Mock) CreateDocument(ctx context.Context, datasetID string, doc *DocumentUpload) (*Document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ds, ok := m.datasets[datasetID]
	if !ok {
		return nil, fmt.Errorf("dataset not found: %s", datasetID)
	}
	now := time.Now().UTC().Unix()
	// The mock is a stand-in for the engine, and the engine accepts both forms of
	// DocumentUpload. Tests that stream must be able to reach the same assertions,
	// so the streamed bytes are materialised here — the point of streaming is the
	// server's heap and socket, not the mock's.
	size := doc.Size
	var content []byte
	if doc.Reader != nil {
		body, err := io.ReadAll(doc.Reader)
		if err != nil {
			return nil, err
		}
		content = body
		size = int64(len(body))
	} else if doc.Content != nil {
		content = doc.Content
		size = int64(len(content))
	}
	d := &mockDocument{id: id.New(), name: doc.Name, status: "pending", createTime: now, updateTime: now, size: size, content: content}
	ds.docs = append(ds.docs, d)
	m.documents[datasetID] = ds.docs
	return &Document{ID: d.id, Name: d.name, Status: d.status, Enabled: "1"}, nil
}

func (m *Mock) ListDocuments(ctx context.Context, datasetID string) ([]Document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	docs := m.documents[datasetID]
	out := make([]Document, 0, len(docs))
	for _, d := range docs {
		metadata := m.metadata[datasetID][d.id]
		if metadata == nil {
			metadata = map[string]interface{}{}
		}
		out = append(out, Document{ID: d.id, Name: d.name, Status: d.status, Enabled: "1", ParserID: d.parserID, PipelineID: d.pipelineID, ChunkCount: d.chunkCount, CreateTime: d.createTime, UpdateTime: d.updateTime, Size: d.size, Metadata: metadata})
	}
	return out, nil
}

func (m *Mock) ParseDocuments(ctx context.Context, datasetID string, documentIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	docs := m.documents[datasetID]
	idset := make(map[string]bool, len(documentIDs))
	for _, docID := range documentIDs {
		idset[docID] = true
	}
	changed := false
	lastIDs := make([]string, 0, len(documentIDs))
	for _, d := range docs {
		if idset[strings.TrimSpace(d.id)] {
			d.status = "parsed"
			changed = true
		}
	}
	if changed {
		m.lastParseDocumentIDs = append(lastIDs, documentIDs...)
	}
	if !changed {
		return fmt.Errorf("no matching documents to parse in dataset %s", datasetID)
	}
	return nil
}

func (m *Mock) IngestDocuments(ctx context.Context, documentIDs []string) error {
	if len(documentIDs) == 0 {
		return fmt.Errorf("document_ids is required")
	}
	m.lastIngestDocumentIDs = append([]string(nil), documentIDs...)
	return nil
}

// LastDocumentParseConfigUpdate exposes the latest document-level parse
// configuration accepted by the mock.
func (m *Mock) LastDocumentParseConfigUpdate() *DocumentParseConfigUpdate {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastDocumentParseConfig == nil {
		return nil
	}
	config := *m.lastDocumentParseConfig
	return &config
}

// LastParseDocumentIDs returns document IDs accepted by the latest parse call.
func (m *Mock) LastParseDocumentIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.lastParseDocumentIDs...)
}

func (m *Mock) LastIngestDocumentIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.lastIngestDocumentIDs...)
}

// SetDocumentExecutionState simulates mutable ingestion fields reported by a
// real upstream while source identity remains unchanged.
func (m *Mock) SetDocumentExecutionState(_ context.Context, datasetID, documentID, status string, chunkCount int64, updateTime int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.documents[datasetID] {
		if d.id == documentID {
			d.status = status
			d.chunkCount = chunkCount
			d.updateTime = updateTime
			return nil
		}
	}
	return fmt.Errorf("document not found: %s", documentID)
}

func (m *Mock) UpdateDocumentParseConfig(_ context.Context, datasetID, documentID string, update DocumentParseConfigUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	docs, ok := m.documents[datasetID]
	if !ok {
		return fmt.Errorf("dataset not found: %s", datasetID)
	}
	found := false
	for _, doc := range docs {
		if doc.id == documentID {
			found = true
			if update.Pipeline {
				doc.pipelineID = update.PipelineID
				doc.parserID = ""
			} else {
				doc.parserID = update.BuiltinParserID
				doc.pipelineID = ""
			}
			doc.parserConfig = nil
			if len(update.ParserConfig) > 0 {
				config := map[string]interface{}{}
				for key, value := range update.ParserConfig {
					config[key] = value
				}
				doc.parserConfig = config
			}
			if update.MetaFields != nil {
				if m.metadata[datasetID] == nil {
					m.metadata[datasetID] = map[string]map[string]interface{}{}
				}
				metadata := map[string]interface{}{}
				for key, value := range update.MetaFields {
					metadata[key] = value
				}
				m.metadata[datasetID][documentID] = metadata
			}
			break
		}
	}
	if !found {
		return fmt.Errorf("document not found: %s", documentID)
	}
	captured := update
	m.lastDocumentParseConfig = &captured
	return nil
}

func (m *Mock) StopDocuments(ctx context.Context, datasetID string, documentIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = datasetID
	_ = documentIDs
	return nil
}

func (m *Mock) DeleteDocuments(ctx context.Context, datasetID string, documentIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	docs := m.documents[datasetID]
	idset := make(map[string]bool, len(documentIDs))
	for _, id := range documentIDs {
		idset[id] = true
	}
	kept := make([]*mockDocument, 0, len(docs))
	for _, d := range docs {
		if !idset[d.id] {
			kept = append(kept, d)
		}
	}
	m.documents[datasetID] = kept
	if ds, ok := m.datasets[datasetID]; ok {
		ds.docs = kept
	}
	return nil
}

func (m *Mock) SetDocumentsStatus(ctx context.Context, datasetID string, documentIDs []string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return nil
}

func (m *Mock) UpdateDocumentMetadata(ctx context.Context, datasetID, documentID string, metadata map[string]interface{}) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.documents[datasetID]; !ok {
		return fmt.Errorf("dataset not found: %s", datasetID)
	}
	found := false
	for _, doc := range m.documents[datasetID] {
		if doc.id == documentID {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("document not found: %s", documentID)
	}
	if m.metadata[datasetID] == nil {
		m.metadata[datasetID] = map[string]map[string]interface{}{}
	}
	m.metadata[datasetID][documentID] = metadata
	return nil
}

func (m *Mock) GetDatasetDocumentMetadata(ctx context.Context, datasetID, documentID string) (map[string]interface{}, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	docs, ok := m.documents[datasetID]
	if !ok {
		return nil, fmt.Errorf("dataset not found: %s", datasetID)
	}
	for _, doc := range docs {
		if doc.id == documentID {
			metadata := m.metadata[datasetID][documentID]
			if metadata == nil {
				return map[string]interface{}{}, nil
			}
			return metadata, nil
		}
	}
	return nil, fmt.Errorf("document not found: %s", documentID)
}

func (m *Mock) ReplaceDatasetDocumentMetadata(ctx context.Context, datasetID, documentID string, metadata map[string]interface{}) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.documents[datasetID]; !ok {
		return fmt.Errorf("dataset not found: %s", datasetID)
	}
	found := false
	for _, doc := range m.documents[datasetID] {
		if doc.id == documentID {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("document not found: %s", documentID)
	}
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	if m.metadata[datasetID] == nil {
		m.metadata[datasetID] = map[string]map[string]interface{}{}
	}
	m.metadata[datasetID][documentID] = metadata
	return nil
}

// RenameDocument mirrors the engine's rename for the in-memory store: the name is
// validated the way the engine validates it (non-empty, not taken by another
// document in the same dataset) and the previous name stops being servable. The
// mock holds no chunk name field, so there is nothing else to rewrite here.
//
// The call count is kept because a test that asks "did the system write to the engine"
// must not answer it from the system's own intentions: a rename that was planned and
// skipped and a rename that never ran are the same absence of an effect, and only the
// engine-side count tells them apart (doc/develop/419 row 21).
func (m *Mock) RenameDocument(ctx context.Context, datasetID, documentID, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	docs, ok := m.documents[datasetID]
	if !ok {
		return fmt.Errorf("dataset not found: %s", datasetID)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("rename document: empty name")
	}
	for _, doc := range docs {
		if doc.id != documentID && strings.EqualFold(doc.name, name) {
			return fmt.Errorf("duplicated document name in the same dataset")
		}
	}
	for _, doc := range docs {
		if doc.id == documentID {
			doc.name = name
			m.renameCalls++
			return nil
		}
	}
	return fmt.Errorf("document not found: %s", documentID)
}

// RenameDocumentCalls reports how many renames this mock has carried out, which is the
// only honest answer to "did the system touch the engine's names" in a test.
func (m *Mock) RenameDocumentCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.renameCalls
}

// BatchUpdateDatasetMetadata mirrors the documented
// POST /datasets/{id}/metadata/update endpoint.
func (m *Mock) BatchUpdateDatasetMetadata(ctx context.Context, datasetID string, documentIDs []string, updates []MetadataUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.documents[datasetID]; !ok {
		return fmt.Errorf("dataset not found: %s", datasetID)
	}
	if len(documentIDs) == 0 || len(updates) == 0 {
		return nil
	}
	if m.metadata[datasetID] == nil {
		m.metadata[datasetID] = map[string]map[string]interface{}{}
	}
	for _, docID := range documentIDs {
		found := false
		for _, doc := range m.documents[datasetID] {
			if doc.id == docID {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		if m.metadata[datasetID][docID] == nil {
			m.metadata[datasetID][docID] = map[string]interface{}{}
		}
		for _, u := range updates {
			m.metadata[datasetID][docID][u.Key] = u.Value
		}
	}
	return nil
}

func (m *Mock) ListDocumentChunks(ctx context.Context, datasetID, documentID string, page, pageSize int) ([]Chunk, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if page < 1 || pageSize < 1 {
		return nil, 0, fmt.Errorf("invalid pagination")
	}
	// Filter first, then paginate. The HTTP client pages one document's chunks
	// (`/datasets/{id}/documents/{doc}/chunks`), so a mock that sliced the whole
	// dataset and filtered afterwards would hand back short pages and a total that
	// counted *other* documents' chunks. A caller that checks completeness against
	// that total (the publish diff does) would then see a false short read.
	scoped := make([]*mockChunk, 0, len(m.chunks[datasetID]))
	for _, chunk := range m.chunks[datasetID] {
		if chunk.documentID != documentID {
			continue
		}
		scoped = append(scoped, chunk)
	}
	start := (page - 1) * pageSize
	if start >= len(scoped) {
		return []Chunk{}, int64(len(scoped)), nil
	}
	end := start + pageSize
	if end > len(scoped) {
		end = len(scoped)
	}
	out := make([]Chunk, 0, end-start)
	for _, chunk := range scoped[start:end] {
		out = append(out, Chunk{
			ID: chunk.id, Content: chunk.content, DocumentID: chunk.documentID,
			DocName: chunk.docName, ImageID: chunk.imageID, Available: chunk.available,
			Keywords: chunk.keywords, Questions: chunk.questions,
		})
	}
	return out, int64(len(scoped)), nil
}

func (m *Mock) GetDocumentContent(ctx context.Context, documentID string) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return nil, "", nil
}

// DownloadDocument answers with the bytes the document was created from, which is what
// the engine's dataset download route serves.
func (m *Mock) DownloadDocument(ctx context.Context, datasetID, documentID string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, doc := range m.documents[datasetID] {
		if doc.id == documentID {
			if doc.content == nil {
				return nil, fmt.Errorf("document %s has no bytes in the mock", documentID)
			}
			return append([]byte(nil), doc.content...), nil
		}
	}
	return nil, fmt.Errorf("document not found: %s", documentID)
}

// SeedDocument puts a document into the engine with the given name and bytes, without
// going through the application's upload path. It is how a test builds the state a real
// engine is in after documents were ingested outside the ledger's knowledge: the rows
// exist, the bytes exist, and no ledger row points at them (doc/develop/419 row 19).
func (m *Mock) SeedDocument(datasetID, name string, content []byte) (Document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ds, ok := m.datasets[datasetID]
	if !ok {
		return Document{}, fmt.Errorf("dataset not found: %s", datasetID)
	}
	now := time.Now().UTC().Unix()
	d := &mockDocument{id: id.New(), name: name, status: "done", createTime: now, updateTime: now,
		size: int64(len(content)), content: append([]byte(nil), content...)}
	ds.docs = append(ds.docs, d)
	m.documents[datasetID] = ds.docs
	return Document{ID: d.id, Name: d.name, Status: d.status, Enabled: "1", Size: d.size}, nil
}

func (m *Mock) DeleteChunks(ctx context.Context, datasetID, documentID string, chunkIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	chunks := m.chunks[datasetID]
	remove := make(map[string]bool, len(chunkIDs))
	for _, chunkID := range chunkIDs {
		remove[chunkID] = true
	}
	kept := make([]*mockChunk, 0, len(chunks))
	for _, chunk := range chunks {
		if !remove[chunk.id] {
			kept = append(kept, chunk)
		}
	}
	m.chunks[datasetID] = kept
	return nil
}

func (m *Mock) SetChunksAvailable(ctx context.Context, datasetID, documentID string, chunkIDs []string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make(map[string]bool, len(chunkIDs))
	for _, chunkID := range chunkIDs {
		ids[chunkID] = true
	}
	for _, chunk := range m.chunks[datasetID] {
		if ids[chunk.id] && chunk.documentID == documentID {
			chunk.available = enabled
		}
	}
	return nil
}

// AddChunk appends a manually authored chunk to the in-memory mock engine.
func (m *Mock) AddChunk(ctx context.Context, datasetID, documentID string, input AddChunkInput) (Chunk, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	docName := documentID
	for _, doc := range m.documents[datasetID] {
		if doc.id == documentID {
			docName = doc.name
			break
		}
	}
	chunk := &mockChunk{
		id:         id.New(),
		content:    input.Content,
		documentID: documentID,
		docName:    docName,
		available:  true,
		keywords:   input.ImportantKeywords,
		questions:  input.Questions,
	}
	m.chunks[datasetID] = append(m.chunks[datasetID], chunk)
	return Chunk{
		ID:         chunk.id,
		Content:    chunk.content,
		DocumentID: documentID,
		DocName:    docName,
		Keywords:   append([]string(nil), input.ImportantKeywords...),
		Questions:  append([]string(nil), input.Questions...),
		Available:  true,
	}, nil
}

// UpdateChunk rewrites an existing chunk's editable fields in the mock engine.
func (m *Mock) UpdateChunk(ctx context.Context, datasetID, documentID, chunkID string, input UpdateChunkInput) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, chunk := range m.chunks[datasetID] {
		if chunk.id != chunkID || chunk.documentID != documentID {
			continue
		}
		if input.Content != nil {
			chunk.content = *input.Content
		}
		if input.ImportantKeywords != nil {
			chunk.keywords = append([]string(nil), input.ImportantKeywords...)
		}
		if input.Questions != nil {
			chunk.questions = append([]string(nil), input.Questions...)
		}
		return nil
	}
	return NewErrorFromResponse(http.StatusNotFound, []byte(`{"code":404,"message":"chunk not found"}`))
}

// SeedDocumentChunk adds a chunk to the in-memory mock engine for tests.
func (m *Mock) SeedDocumentChunk(datasetID, documentID, chunkID, content string, available bool) {
	m.SeedDocumentChunkWithImage(datasetID, documentID, chunkID, content, "", available)
}

// SeedDocumentChunkWithImage adds a chunk with its parsed image id for tests.
func (m *Mock) SeedDocumentChunkWithImage(datasetID, documentID, chunkID, content, imageID string, available bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	docName := documentID
	for _, doc := range m.documents[datasetID] {
		if doc.id == documentID {
			docName = doc.name
			break
		}
	}
	m.chunks[datasetID] = append(m.chunks[datasetID], &mockChunk{
		id: chunkID, content: content, documentID: documentID, docName: docName,
		imageID: imageID, available: available,
	})
}

func (m *Mock) GetDatasetConfig(ctx context.Context, datasetID string) (*DatasetConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	config := DatasetConfig{ID: datasetID, ChunkMethod: "naive", Permission: "team", ParserConfig: map[string]interface{}{}}
	// A seeded configuration overrides the bare default, so a caller can state what the
	// engine would really answer (an embedding model, a parser config) instead of testing
	// against an engine that has none. Merge, not replace: `ChunkMethod`/`Permission` are
	// answered for every dataset in this engine, and a seeded config is a statement about
	// the parse policy, not a licence to answer "no method".
	if seeded, ok := m.datasetConfigs[datasetID]; ok {
		if seeded.ChunkMethod != "" {
			config.ChunkMethod = seeded.ChunkMethod
		}
		if seeded.ParserID != "" {
			config.ParserID = seeded.ParserID
		}
		if seeded.EmbeddingModel != "" {
			config.EmbeddingModel = seeded.EmbeddingModel
		}
		if len(seeded.ParserConfig) > 0 {
			config.ParserConfig = seeded.ParserConfig
		}
	}
	return &config, nil
}

// SeedDatasetConfig makes GetDatasetConfig answer as a configured engine would. It exists
// for the provenance columns of a revision (doc/419 row 8): "what was this embedded and
// parsed under" can only be tested against an engine that states it.
func (m *Mock) SeedDatasetConfig(datasetID string, config DatasetConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.datasetConfigs == nil {
		m.datasetConfigs = map[string]DatasetConfig{}
	}
	m.datasetConfigs[datasetID] = config
}

// GetDatasetGraph serves a deterministic two-node graph so the read-only panel
// has renderable content in mock mode (C6).
func (m *Mock) GetDatasetGraph(ctx context.Context, datasetID string) (*DatasetKnowledgeGraph, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	x, y := 0.25, 0.5
	return &DatasetKnowledgeGraph{
		Nodes: []DatasetKnowledgeGraphNode{
			{ID: datasetID + "#entity-1", Labels: []string{"entity-1"}, Type: "entity", X: &x, Y: &y},
			{ID: datasetID + "#entity-2", Labels: []string{"entity-2"}, Type: "entity"},
		},
		Edges: []DatasetKnowledgeGraphEdge{
			{From: datasetID + "#entity-1", To: datasetID + "#entity-2", Weight: 1, Description: "mock relation"},
		},
	}, nil
}

func (m *Mock) UpdateDatasetConfig(ctx context.Context, datasetID string, cfg DatasetConfigUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return nil
}

func (m *Mock) Health(ctx context.Context) (*Health, error) {
	return &Health{Status: "green", DB: "ok", Redis: "ok", DocEngine: "ok"}, nil
}

func (m *Mock) UpsertModelProvider(ctx context.Context, req RegisterModelProviderRequest) error {
	return nil
}

type mockProvider struct {
	name      string
	instances map[string]*mockInstance // keyed by instance name
}

type mockInstance struct {
	id      string
	name    string
	apiKey  string
	baseURL string
	region  string
	status  string
	models  map[string]*mockModel // keyed by model name
}

type mockModel struct {
	id        string
	name      string
	modelType int
	status    string
	maxTokens int
	verify    string
}

func (m *Mock) providerMgr(providerName string, create bool) *mockProvider {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.providers[providerName]
	if p == nil && create {
		p = &mockProvider{name: providerName, instances: map[string]*mockInstance{}}
		m.providers[providerName] = p
	}
	return p
}

func mockModelTypeMaske(mods []ModelInfo) int {
	mask := 0
	for _, mod := range mods {
		for _, t := range mod.ModelType {
			switch t {
			case "chat":
				mask |= 1
			case "embedding":
				mask |= 2
			case "asr":
				mask |= 4
			case "vision":
				mask |= 8
			case "rerank":
				mask |= 16
			case "tts":
				mask |= 32
			case "ocr":
				mask |= 64
			}
		}
	}
	return mask
}

func (m *Mock) ListProviders(ctx context.Context, available bool) ([]ProviderInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if available {
		return []ProviderInfo{
			{Name: "OpenAI-API-Compatible", URL: ProviderURLs{Default: "https://api.openai.com/v1"}, ModelTypes: []string{"chat", "embedding", "vision"}},
			{Name: "Ollama", URL: ProviderURLs{Default: "http://localhost:11434/v1"}, ModelTypes: []string{"chat", "embedding"}},
			{Name: "VLLM", URL: ProviderURLs{Default: "http://localhost:8000/v1"}, ModelTypes: []string{"chat"}},
		}, nil
	}
	out := make([]ProviderInfo, 0, len(m.providers))
	for name, p := range m.providers {
		out = append(out, ProviderInfo{Name: name, HasInstance: len(p.instances) > 0})
	}
	return out, nil
}

func (m *Mock) AddProvider(ctx context.Context, providerName string) error {
	_ = m.providerMgr(providerName, true)
	return nil
}

func (m *Mock) DeleteProvider(ctx context.Context, providerName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.providers, providerName)
	return nil
}

func (m *Mock) ListProviderModels(ctx context.Context, providerName, apiKey, baseURL string) ([]ProviderModel, error) {
	if providerName == "Ollama" {
		return []ProviderModel{{Name: "llama3.1", ModelTypes: []string{"chat"}, MaxTokens: 8192}, {Name: "nomic-embed-text", ModelTypes: []string{"embedding"}, MaxTokens: 2048}}, nil
	}
	return []ProviderModel{{Name: "gpt-4o", ModelTypes: []string{"chat", "vision"}, MaxTokens: 128000, Features: []string{"is_tools", "thinking"}}}, nil
}

func (m *Mock) ListProviderInstances(ctx context.Context, providerName string) ([]ProviderInstance, error) {
	p := m.providerMgr(providerName, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == nil {
		return nil, nil
	}
	out := make([]ProviderInstance, 0, len(p.instances))
	for _, inst := range p.instances {
		out = append(out, ProviderInstance{ID: inst.id, InstanceName: inst.name, Region: inst.region, BaseURL: inst.baseURL, APIKey: inst.apiKey, Status: inst.status})
	}
	return out, nil
}

func (m *Mock) CreateProviderInstance(ctx context.Context, req RegisterModelProviderRequest) (*ProviderInstance, error) {
	inst := &mockInstance{id: id.New(), name: req.InstanceName, apiKey: req.APIKey, baseURL: req.BaseURL, region: req.Region, status: "active", models: map[string]*mockModel{}}
	p := m.providerMgr(req.FactoryName, true)
	m.mu.Lock()
	defer m.mu.Unlock()
	p.instances[inst.name] = inst
	for _, model := range req.Models {
		maxTokens := model.MaxTokens
		if maxTokens <= 0 {
			maxTokens = 8192
		}
		inst.models[model.ModelName] = &mockModel{
			id: id.New(), name: model.ModelName,
			modelType: mockModelTypeMaske([]ModelInfo{model}),
			status:    "active", maxTokens: maxTokens, verify: "success",
		}
	}
	return &ProviderInstance{ID: inst.id, InstanceName: inst.name, Region: inst.region, BaseURL: inst.baseURL, APIKey: inst.apiKey, Status: inst.status}, nil
}

func (m *Mock) UpdateProviderInstance(ctx context.Context, providerName, instanceName string, req RegisterModelProviderRequest) error {
	p := m.providerMgr(providerName, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == nil {
		return fmt.Errorf("provider %s not found", providerName)
	}
	inst := p.instances[instanceName]
	if inst == nil {
		return fmt.Errorf("instance %s not found", instanceName)
	}
	inst.apiKey = req.APIKey
	inst.baseURL = req.BaseURL
	inst.region = req.Region
	submitted := make(map[string]ModelInfo, len(req.Models))
	for _, model := range req.Models {
		submitted[model.ModelName] = model
	}
	for name := range inst.models {
		if _, exists := submitted[name]; !exists {
			delete(inst.models, name)
		}
	}
	for name, model := range submitted {
		maxTokens := model.MaxTokens
		if maxTokens <= 0 {
			maxTokens = 8192
		}
		inst.models[name] = &mockModel{id: id.New(), name: name, modelType: mockModelTypeMaske([]ModelInfo{model}), status: "active", maxTokens: maxTokens, verify: "success"}
	}
	return nil
}

func (m *Mock) DeleteProviderInstances(ctx context.Context, providerName string, instanceIDs []string) error {
	p := m.providerMgr(providerName, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == nil {
		return nil
	}
	for _, id := range instanceIDs {
		for name, inst := range p.instances {
			if inst.id == id {
				delete(p.instances, name)
			}
		}
	}
	return nil
}

func (m *Mock) ListInstanceModels(ctx context.Context, providerName, instanceName string, supported bool) ([]ProviderModel, error) {
	p := m.providerMgr(providerName, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if supported {
		models, err := m.ListProviderModels(ctx, providerName, "", "")
		if err != nil {
			return nil, err
		}
		return models, nil
	}
	if p == nil {
		return nil, nil
	}
	inst := p.instances[instanceName]
	if inst == nil {
		return nil, fmt.Errorf("instance %s not found", instanceName)
	}
	out := make([]ProviderModel, 0, len(inst.models))
	for _, mod := range inst.models {
		out = append(out, ProviderModel{Name: mod.name, MaxTokens: mod.maxTokens, Status: mod.status, Verify: mod.verify})
	}
	return out, nil
}

func (m *Mock) AddModelToInstance(ctx context.Context, providerName, instanceName string, model ModelInfo) error {
	p := m.providerMgr(providerName, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == nil {
		return fmt.Errorf("provider %s not found", providerName)
	}
	inst := p.instances[instanceName]
	if inst == nil {
		return fmt.Errorf("instance %s not found", instanceName)
	}
	maxTokens := model.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 8192
	}
	inst.models[model.ModelName] = &mockModel{id: id.New(), name: model.ModelName, modelType: mockModelTypeMaske([]ModelInfo{model}), status: "active", maxTokens: maxTokens, verify: "success"}
	return nil
}

func (m *Mock) UpdateModel(ctx context.Context, providerName, instanceName, modelName string, update ModelUpdate) error {
	p := m.providerMgr(providerName, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == nil || p.instances[instanceName] == nil {
		return fmt.Errorf("instance not found")
	}
	mod := p.instances[instanceName].models[modelName]
	if mod == nil {
		return fmt.Errorf("model %s not found", modelName)
	}
	if update.Status != "" {
		mod.status = update.Status
	}
	if update.MaxTokens > 0 {
		mod.maxTokens = update.MaxTokens
	}
	if update.ModelType != nil {
		mod.modelType = mockModelTypeMaske(modelInfosFromUpdate(update))
	}
	return nil
}

func modelInfosFromUpdate(update ModelUpdate) []ModelInfo {
	return []ModelInfo{{ModelType: update.ModelType}}
}

func (m *Mock) DeleteModelsFromInstance(ctx context.Context, providerName, instanceName string, modelNames []string) error {
	p := m.providerMgr(providerName, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == nil || p.instances[instanceName] == nil {
		return nil
	}
	for _, name := range modelNames {
		delete(p.instances[instanceName].models, name)
	}
	return nil
}

func (m *Mock) VerifyConnection(ctx context.Context, providerName, apiKey, baseURL, region string, modelInfo []ModelInfo) (map[string]string, error) {
	out := map[string]string{}
	for _, mi := range modelInfo {
		out[mi.ModelName] = "success"
	}
	return out, nil
}

func (m *Mock) ChatToModel(ctx context.Context, providerName, instanceName, modelName, message string, stream, thinking bool) (string, error) {
	return fmt.Sprintf("{\"message\":\"ok (mock) %s\",\"model\":\"%s\"}", message, modelName), nil
}

func (m *Mock) UploadChatFile(ctx context.Context, filename string, content []byte) (*UploadedFile, error) {
	return &UploadedFile{
		ID:        "mock-upload-" + filename,
		Name:      filename,
		Size:      int64(len(content)),
		Extension: "txt",
		MimeType:  "text/plain",
	}, nil
}

func (m *Mock) UploadAgentFile(ctx context.Context, agentID, filename string, content []byte) (*UploadedFile, error) {
	return &UploadedFile{
		ID:        "mock-agent-upload-" + agentID + "-" + filename,
		Name:      filename,
		Size:      int64(len(content)),
		Extension: strings.TrimPrefix(path.Ext(filename), "."),
		MimeType:  "application/octet-stream",
		CreatedBy: agentID,
	}, nil
}

func (m *Mock) GetChunkImage(ctx context.Context, imageID string) ([]byte, string, error) {
	return []byte("mock-image-" + imageID), "image/png", nil
}
