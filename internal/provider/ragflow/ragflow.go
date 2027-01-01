// Package ragflow is the engine integration boundary. RAGFlow-X talks to the
// RAGFlow engine exclusively through this provider so that a mock can be used
// in development and tests without changing the services.
package ragflow

import (
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

// Client is the RAGFlow provider contract. It is intentionally small for M1
// and grows as more engine capabilities are wired up.
type Client interface {
	// EngineVersion returns the RAGFlow engine version for capability and
	// compatibility verification.
	EngineVersion(ctx context.Context) (string, error)
	// CreateDataset creates a dataset (knowledge base) in RAGFlow.
	CreateDataset(ctx context.Context, req CreateDatasetRequest) (*Dataset, error)
	// ListDatasets lists datasets belonging to the contract scope.
	ListDatasets(ctx context.Context) ([]Dataset, error)
	// DeleteDataset deletes a dataset by its RAGFlow id.
	DeleteDataset(ctx context.Context, id string) error
	// CreateDocument uploads a single document into a dataset.
	CreateDocument(ctx context.Context, datasetID string, doc *DocumentUpload) (*Document, error)
	// ListDocuments lists documents of a dataset.
	ListDocuments(ctx context.Context, datasetID string) ([]Document, error)
	// ParseDocuments triggers parsing for the given document ids.
	ParseDocuments(ctx context.Context, datasetID string, documentIDs []string) error
	// IngestDocuments starts a deletion-safe ingestion run using RAGFlow's
	// pipeline ingest API; it is required for pipeline-bound documents.
	IngestDocuments(ctx context.Context, documentIDs []string) error
	// UpdateDocumentParseConfig switches one document between builtin and
	// pipeline parse modes and optionally updates its parser config.
	UpdateDocumentParseConfig(ctx context.Context, datasetID, documentID string, update DocumentParseConfigUpdate) error
	// StopDocuments stops in-flight parsing for the given document ids.
	StopDocuments(ctx context.Context, datasetID string, documentIDs []string) error
	// DeleteDocuments removes the given documents from a dataset.
	DeleteDocuments(ctx context.Context, datasetID string, documentIDs []string) error
	// SetDocumentsStatus enables (status "1") or disables (status "0") documents.
	SetDocumentsStatus(ctx context.Context, datasetID string, documentIDs []string, enabled bool) error
	// UpdateDocumentMetadata applies a complete metadata map by sending the
	// current-versus-desired changes to RAGFlow's batch metadata API.
	UpdateDocumentMetadata(ctx context.Context, datasetID, documentID string, metadata map[string]interface{}) error
	// GetDatasetDocumentMetadata reads one document's complete metadata from
	// the document list response. RAGFlow's per-document GET downloads the file,
	// so the list endpoint is the only metadata read contract.
	GetDatasetDocumentMetadata(ctx context.Context, datasetID, documentID string) (map[string]interface{}, error)
	// ReplaceDatasetDocumentMetadata sends the complete map to the document
	// PATCH meta_fields API. This is the atomic replacement channel required by
	// version publish and rollback; batch metadata APIs are not a substitute.
	ReplaceDatasetDocumentMetadata(ctx context.Context, datasetID, documentID string, metadata map[string]interface{}) error
	// RenameDocument sets one document's engine name. It is not cosmetic: the
	// engine rewrites the chunk fields derived from the name in the same request
	// (docnm_kwd, title_tks, title_sm_tks), so it is the only call that cannot
	// leave the chunks answering to the old name (doc/411 T13).
	RenameDocument(ctx context.Context, datasetID, documentID, name string) error
	// BatchUpdateDatasetMetadata replaces one metadata key on the given
	// documents via the documented POST /datasets/{id}/metadata/update API.
	BatchUpdateDatasetMetadata(ctx context.Context, datasetID string, documentIDs []string, updates []MetadataUpdate) error
	// ListDocumentChunks lists the parsed chunks of a document.
	ListDocumentChunks(ctx context.Context, datasetID, documentID string, page, pageSize int) ([]Chunk, int64, error)
	// GetDocumentContent returns a document's raw file bytes and content type.
	GetDocumentContent(ctx context.Context, documentID string) ([]byte, string, error)
	// DownloadDocument returns a document's original bytes from the dataset download
	// route (`GET /datasets/{id}/documents/{doc_id}`, `application/octet-stream`).
	//
	// It exists beside GetDocumentContent because the two are not the same bytes:
	// that one asks the *preview* route, which serves what the engine extracted, and
	// a content hash taken from it would describe the parse rather than the document.
	// Any decision that has to prove "these are the bytes we recorded" — adopting a
	// pre-ledger document (doc/develop/419 row 19) — must read this one.
	DownloadDocument(ctx context.Context, datasetID, documentID string) ([]byte, error)
	// GetChunk fetches a single parsed chunk by RAGFlow dataset/doc/chunk ids.
	GetChunk(ctx context.Context, datasetID, documentID, chunkID string) (*Chunk, error)
	// DeleteChunks deletes the given chunks of a document.
	DeleteChunks(ctx context.Context, datasetID, documentID string, chunkIDs []string) error
	// SetChunksAvailable enables (1) or disables (0) the given chunks of a document.
	SetChunksAvailable(ctx context.Context, datasetID, documentID string, chunkIDs []string, enabled bool) error
	// AddChunk appends a manually authored chunk to a parsed document.
	AddChunk(ctx context.Context, datasetID, documentID string, input AddChunkInput) (Chunk, error)
	// UpdateChunk rewrites an existing chunk's editable fields.
	UpdateChunk(ctx context.Context, datasetID, documentID, chunkID string, input UpdateChunkInput) error
	// GetDatasetConfig returns a dataset's parsing/embedding/permission config.
	GetDatasetConfig(ctx context.Context, datasetID string) (*DatasetConfig, error)
	GetDatasetGraph(ctx context.Context, datasetID string) (*DatasetKnowledgeGraph, error)
	// UpdateDatasetConfig updates a dataset's config (parser, embedding, permission...).
	UpdateDatasetConfig(ctx context.Context, datasetID string, cfg DatasetConfigUpdate) error
	// Health probes connectivity with the engine.
	Health(ctx context.Context) (*Health, error)
	// GetAgentTemplate reads one canvas template with its DSL, for skeleton
	// import (doc/276 §8.4). The list endpoint may omit the DSL.
	GetAgentTemplate(ctx context.Context, id string) (AgentTemplate, error)
	// ListPipelines reads the RAGFlow builtin ingestion pipeline catalog.
	ListPipelines(ctx context.Context) ([]PipelineTemplate, error)
	// ListAgentTemplates reads the RAGFlow canvas template catalogue
	// (`GET /agents/templates`). Scenario Pack 2.0 exposes these rows as
	// read-only "upstream skeletons" (doc/276 §8.4): they can be previewed and
	// imported into a draft, never instantiated directly.
	ListAgentTemplates(ctx context.Context) ([]AgentTemplate, error)
	// GetPipeline reads one builtin ingestion pipeline DSL for validation.
	GetPipeline(ctx context.Context, pipelineID string) (*PipelineTemplateDetail, error)
	// UpsertModelProvider registers an LLM provider (factory + instance + model)
	// into the engine so chat configurations can use it.
	UpsertModelProvider(ctx context.Context, req RegisterModelProviderRequest) error
	// Name returns the provider implementation name (http|mock); it performs
	// no upstream call, so it has no endpoint registry entry by design.
	Name() string

	// ListProviders lists all available system factories (available=true) or the
	// tenant-configured providers, mirroring RAGFlow's provider API.
	ListProviders(ctx context.Context, available bool) ([]ProviderInfo, error)
	// AddProvider registers a factory for the tenant in RAGFlow.
	AddProvider(ctx context.Context, providerName string) error
	// DeleteProvider removes a factory and all its instances/models from RAGFlow.
	DeleteProvider(ctx context.Context, providerName string) error
	// ListProviderModels returns the models the provider exposes (static catalog
	// plus remote discovery when api key/base url are provided).
	ListProviderModels(ctx context.Context, providerName, apiKey, baseURL string) ([]ProviderModel, error)
	// ListProviderInstances lists a provider's instances.
	ListProviderInstances(ctx context.Context, providerName string) ([]ProviderInstance, error)
	// CreateProviderInstance creates an instance (api key/base url/region) and its
	// models in RAGFlow.
	CreateProviderInstance(ctx context.Context, req RegisterModelProviderRequest) (*ProviderInstance, error)
	// UpdateProviderInstance updates an instance and reconciles its models.
	UpdateProviderInstance(ctx context.Context, providerName, instanceName string, req RegisterModelProviderRequest) error
	// DeleteProviderInstances drops the named instances of a provider.
	DeleteProviderInstances(ctx context.Context, providerName string, instanceIDs []string) error
	// ListInstanceModels lists models configured on an instance (supported-only when
	// supported is true).
	ListInstanceModels(ctx context.Context, providerName, instanceName string, supported bool) ([]ProviderModel, error)
	// AddModelToInstance adds a model to an instance.
	AddModelToInstance(ctx context.Context, providerName, instanceName string, model ModelInfo) error
	// UpdateModel alters a model's status/max_tokens/model_type/extra.
	UpdateModel(ctx context.Context, providerName, instanceName, modelName string, update ModelUpdate) error
	// DeleteModelsFromInstance removes models from an instance.
	DeleteModelsFromInstance(ctx context.Context, providerName, instanceName string, modelNames []string) error
	// VerifyConnection validates an api key/base url and returns per-model verify
	// status for the given model info.
	VerifyConnection(ctx context.Context, providerName, apiKey, baseURL, region string, modelInfo []ModelInfo) (map[string]string, error)
	// ChatToModel sends a test message to a configured model on an instance.
	ChatToModel(ctx context.Context, providerName, instanceName, modelName, message string, stream, thinking bool) (string, error)
	// ListChats lists the authenticated tenant's chat assistants.
	ListChats(ctx context.Context) ([]Chat, error)
	// GetChat returns a single chat assistant.
	GetChat(ctx context.Context, chatID string) (*Chat, error)
	// CreateChat creates a chat assistant bound to datasets.
	CreateChat(ctx context.Context, req CreateChatRequest) (*Chat, error)
	// UpdateChat updates a chat assistant's mutable fields.
	UpdateChat(ctx context.Context, chatID string, req UpdateChatRequest) (*Chat, error)
	// DeleteChat deletes a chat assistant.
	DeleteChat(ctx context.Context, chatID string) error
	// ListChatSessions lists the conversation sessions of a chat assistant.
	ListChatSessions(ctx context.Context, chatID string, opts SessionListOptions) ([]Session, error)
	// GetChatSession returns a session including its messages.
	GetChatSession(ctx context.Context, chatID, sessionID string) (*Session, error)
	// ListChatSessionMessages returns a bounded page of session messages.
	ListChatSessionMessages(ctx context.Context, chatID, sessionID string, opts SessionMessagePageOptions) ([]Message, string, error)
	// CreateChatSession creates a new session under a chat assistant.
	CreateChatSession(ctx context.Context, chatID, name string) (*Session, error)
	// DeleteChatSessions deletes the given sessions of a chat assistant.
	DeleteChatSessions(ctx context.Context, chatID string, sessionIDs []string) error
	// UpdateChatSession renames a session of a chat assistant.
	UpdateChatSession(ctx context.Context, chatID, sessionID, name string) (*Session, error)
	// ListSessionMessages returns the messages of a session.
	ListSessionMessages(ctx context.Context, chatID, sessionID string) ([]Message, error)
	// ChatCompletion runs a non-streaming completion against a chat assistant.
	ChatCompletion(ctx context.Context, chatID string, req CompletionRequest) (*CompletionResponse, error)
	// ListSearchApps lists the authenticated tenant's Search Apps.
	ListSearchApps(ctx context.Context, f ListSearchAppsFilter) ([]SearchAppListItem, int64, error)
	// GetSearchApp returns a single Search App.
	GetSearchApp(ctx context.Context, searchAppID string) (*SearchApp, error)
	// CreateSearchApp creates a Search App bound to datasets.
	CreateSearchApp(ctx context.Context, req CreateSearchAppRequest) (string, error)
	// UpdateSearchApp updates a Search App's mutable fields.
	UpdateSearchApp(ctx context.Context, searchAppID string, req UpdateSearchAppRequest) (*SearchApp, error)
	// DeleteSearchApp deletes a Search App.
	DeleteSearchApp(ctx context.Context, searchAppID string) error
	// SearchAppCompletion runs a retrieval against a Search App for debugging.
	SearchAppCompletion(ctx context.Context, searchAppID string, req SearchAppCompletionRequest) (*SearchAppCompletionResult, error)
	// RetrieveDatasets executes the provider's generic multi-dataset retrieval
	// contract with explicit metadata-condition pushdown.
	RetrieveDatasets(ctx context.Context, req RetrieveDatasetsRequest) (*RetrieveDatasetsResult, error)
	// RetrievalTesting executes the retrieval-testing surface of /retrieval and
	// returns normalized hits for panels, quick checks and impact prechecks.
	RetrievalTesting(ctx context.Context, req RetrievalTestingRequest) (*RetrievalTestingResult, error)
	SearchDataset(ctx context.Context, datasetID string, req SearchDatasetRequest) (*SearchDatasetResult, error)
	// ListDatasetArtifacts lists compiled dataset artifacts for probe cross-validation.
	ListDatasetArtifacts(ctx context.Context, datasetID string, filter DatasetArtifactFilter) ([]DatasetArtifact, int64, error)
	// GetDatasetArtifact reads one artifact payload and its source bindings.
	GetDatasetArtifact(ctx context.Context, datasetID, pageType, slug string) (*DatasetArtifactDetail, error)
	// GetCompilationStatus reads the dataset compilation lifecycle state.
	GetCompilationStatus(ctx context.Context, datasetID string) (*CompilationStatus, error)
	// GetCompilationStatusForKind reads state scoped to a compilation kind.
	GetCompilationStatusForKind(ctx context.Context, datasetID, kind string) (*CompilationStatus, error)
	// ListCompilationTemplates reads built-in templates or wiki presets.
	ListCompilationTemplates(ctx context.Context, source CompilationTemplateSource) ([]CompilationTemplate, error)
	// ListCompilationTemplateGroups reads governed compilation template groups.
	ListCompilationTemplateGroups(ctx context.Context, filter CompilationTemplateGroupFilter) ([]CompilationTemplateGroup, int64, error)
	// GetCompilationTemplateGroup reads one governed compilation template group.
	GetCompilationTemplateGroup(ctx context.Context, groupID string) (*CompilationTemplateGroup, error)
	// SaveCompilationTemplateGroup creates a governed compilation template group.
	SaveCompilationTemplateGroup(ctx context.Context, request CompilationTemplateGroupRequest) (*CompilationTemplateGroup, error)
	// UpdateCompilationTemplateGroup updates a governed compilation template group.
	UpdateCompilationTemplateGroup(ctx context.Context, groupID string, request CompilationTemplateGroupRequest) (*CompilationTemplateGroup, error)
	// DeleteCompilationTemplateGroup soft-deletes a governed compilation template group.
	DeleteCompilationTemplateGroup(ctx context.Context, groupID string) (bool, error)
	// StreamSearchAppCompletion proxies the Search App SSE completion to w.
	StreamSearchAppCompletion(ctx context.Context, searchAppID string, req SearchAppCompletionRequest, w io.Writer) error
	// ListMemories lists the accessible memories.
	ListMemories(ctx context.Context, f ListMemoriesFilter) ([]Memory, int64, error)
	// GetMemoryConfig returns a memory's live configuration.
	GetMemoryConfig(ctx context.Context, memoryID string) (*Memory, error)
	// CreateMemory creates a memory and returns its id.
	CreateMemory(ctx context.Context, req CreateMemoryRequest) (string, error)
	// UpdateMemory updates a memory's settings.
	UpdateMemory(ctx context.Context, memoryID string, req UpdateMemoryRequest) (*Memory, error)
	// DeleteMemory deletes a memory.
	DeleteMemory(ctx context.Context, memoryID string) error
	// ListMemoryMessages lists a memory's messages.
	ListMemoryMessages(ctx context.Context, memoryID string) ([]MemoryMessage, error)
	// ListMemoryMessagesFiltered lists raw-message metadata for exact
	// compensation discovery. It must never be used to read content into logs.
	ListMemoryMessagesFiltered(
		ctx context.Context, memoryID string, filter MemoryMessageListFilter,
	) ([]MemoryMessage, error)
	// AddMemoryMessage stores a memory message.
	AddMemoryMessage(ctx context.Context, req AddMessageRequest) error
	// DeleteMemoryMessage forgets a memory message.
	DeleteMemoryMessage(ctx context.Context, memoryID string, messageID int64) error
	// UpdateMemoryMessageStatus sets a message's status.
	UpdateMemoryMessageStatus(ctx context.Context, memoryID string, messageID int64, status bool) error
	// SearchMemoryMessages runs a semantic retrieval against a memory.
	SearchMemoryMessages(ctx context.Context, memoryID string, p MemorySearchParams) ([]MemoryMessage, error)
	// GetMemoryMessageContent returns a message's full content.
	GetMemoryMessageContent(ctx context.Context, memoryID string, messageID int64) (json.RawMessage, error)
	// ListAgents lists the caller's agents.
	ListAgents(ctx context.Context, f ListAgentsFilter) ([]Agent, int64, error)
	// GetAgent returns a single agent canvas.
	GetAgent(ctx context.Context, agentID string) (*Agent, error)
	// CreateAgent creates an agent.
	CreateAgent(ctx context.Context, req CreateAgentRequest) (*Agent, error)
	// UpdateAgent updates an agent (title/dsl/release).
	UpdateAgent(ctx context.Context, agentID string, req UpdateAgentRequest) error
	// DeleteAgent deletes an agent.
	DeleteAgent(ctx context.Context, agentID string) error
	// PublishAgentVersion publishes the canvas as a new immutable version row and
	// marks the agent released (the only call that writes version history).
	PublishAgentVersion(ctx context.Context, agentID string) (*AgentVersion, error)
	// ListAgentVersions lists the saved versions of an agent.
	ListAgentVersions(ctx context.Context, agentID string) ([]AgentVersion, error)
	// GetAgentVersion returns a single version of an agent by its ID.
	GetAgentVersion(ctx context.Context, agentID, versionID string) (*AgentVersion, error)
	// RollbackAgentVersion restores an agent's DSL from a saved version.
	RollbackAgentVersion(ctx context.Context, agentID, versionID string) error
	// ListAgentSessions lists an agent's sessions.
	ListAgentSessions(ctx context.Context, agentID string, opts SessionListOptions) ([]AgentSession, int64, error)
	// CreateAgentSession creates an agent session.
	CreateAgentSession(ctx context.Context, agentID, name string) (*AgentSession, error)
	// GetAgentSession returns an agent session with messages.
	GetAgentSession(ctx context.Context, agentID, sessionID string) (*AgentSession, error)
	// ListAgentSessionMessages returns a bounded page of agent session messages.
	ListAgentSessionMessages(ctx context.Context, agentID, sessionID string, opts SessionMessagePageOptions) ([]Message, string, error)
	// DeleteAgentSession deletes an agent session.
	DeleteAgentSession(ctx context.Context, agentID, sessionID string) error
	// AgentChatCompletion runs a non-streaming agent chat completion.
	AgentChatCompletion(ctx context.Context, req CompletionRequest) (*CompletionResponse, error)
	// StreamAgentChatCompletion proxies an agent chat completion (SSE).
	StreamAgentChatCompletion(ctx context.Context, req CompletionRequest, w io.Writer) error
	// StreamChatCompletion streams a completion (SSE) to w.
	StreamChatCompletion(ctx context.Context, chatID string, req CompletionRequest, w io.Writer) error
	// UploadChatFile uploads a temporary chat attachment blob.
	UploadChatFile(ctx context.Context, filename string, content []byte) (*UploadedFile, error)
	// UploadAgentFile uploads a temporary attachment into an Agent's RAGFlow file context.
	UploadAgentFile(ctx context.Context, agentID, filename string, content []byte) (*UploadedFile, error)
	GetChunkImage(ctx context.Context, imageID string) ([]byte, string, error)
	// ListModels returns the tenant's added models for a type (chat, rerank...).
	ListModels(ctx context.Context, modelType string) ([]AddedModel, error)
	// ListDefaultModels returns the tenant's RAGFlow default model settings.
	ListDefaultModels(ctx context.Context) ([]DefaultModel, error)
	// SetDefaultModel upserts the tenant default for a model type (doc/269).
	//   - req with ModelID set  -> set default to that model
	//   - req all-empty (ModelID "") -> clear the default (RAGFlow's correct clear
	//     path; the all-empty body is what clears, see doc/269 §3.2).
	// RAGFlow business errors (code != 0) surface as *Error with
	// ErrorTypeBusiness; transport failures keep their own ErrorType.
	SetDefaultModel(ctx context.Context, req SetDefaultModelRequest) error
}

// RegisterModelProviderRequest carries everything needed to register an LLM
// provider instance and one or more models into RAGFlow.
type RegisterModelProviderRequest struct {
	FactoryName  string
	InstanceName string
	APIKey       string
	BaseURL      string
	ModelName    string
	MaxTokens    int
	ModelTypes   []string
	IsTools      bool
	Thinking     bool
	// Region is the provider region (e.g. default / intl).
	Region string
	// Models is the full list of models to configure on the instance. When empty the
	// instance is created/updated without explicit model selection.
	Models []ModelInfo
}

// ProviderInfo describes a system or tenant-configured provider factory.
type ProviderInfo struct {
	Name        string          `json:"name"`
	URL         ProviderURLs    `json:"url"`
	ModelTypes  []string        `json:"model_types"`
	HasInstance bool            `json:"has_instance,omitempty"`
	Extra       json.RawMessage `json:"extra,omitempty"`
}

// ProviderURLs carries the default (and optional intl) base URLs of a factory.
type ProviderURLs struct {
	Default string `json:"default"`
	Intl    string `json:"intl,omitempty"`
}

// ProviderModel is a model as reported by RAGFlow (static catalog or remote).
type ProviderModel struct {
	Name       string                 `json:"name"`
	MaxTokens  int                    `json:"max_tokens"`
	ModelTypes []string               `json:"model_types"`
	Features   []string               `json:"features"`
	Status     string                 `json:"status,omitempty"`
	Verify     string                 `json:"verify,omitempty"`
	Extra      map[string]interface{} `json:"extra,omitempty"`
}

// ProviderInstance is a named configuration unit under a provider.
type ProviderInstance struct {
	ID           string `json:"id"`
	InstanceName string `json:"instance_name"`
	ProviderID   string `json:"provider_id"`
	Region       string `json:"region"`
	BaseURL      string `json:"base_url,omitempty"`
	APIKey       string `json:"api_key,omitempty"`
	Status       string `json:"status"`
}

// ModelInfo describes a single model within a model_info list.
type ModelInfo struct {
	ModelType []string               `json:"model_type"`
	ModelName string                 `json:"model_name"`
	MaxTokens int                    `json:"max_tokens,omitempty"`
	Extra     map[string]interface{} `json:"extra,omitempty"`
}

// ModelUpdate carries the patchable fields of a model.
type ModelUpdate struct {
	Status    string                 `json:"status,omitempty"`
	MaxTokens int                    `json:"max_tokens,omitempty"`
	ModelType []string               `json:"model_type,omitempty"`
	Extra     map[string]interface{} `json:"extra,omitempty"`
}

// AddedModel is a model the RAGFlow tenant has added/configured, as returned
// by GET /models.
type AddedModel struct {
	ModelID  string   `json:"model_id"`
	Name     string   `json:"name"`
	Type     []string `json:"model_type"`
	Provider string   `json:"provider_name"`
	Instance string   `json:"instance_name"`
}

// DefaultModel is a tenant default model setting returned by /models/default.
//
// The engine answers this endpoint with the `ModelItem` shape
// (`model_provider` / `model_instance` / `model_name` / `model_id` /
// `model_type`), not with the `/models` `name` key, so the identity fields are
// decoded here explicitly. Without them a canvas LLM node cannot name its
// tenant default (it would show a bare id) and the chat editor's "default:
// <name>" hint stays blank.
type DefaultModel struct {
	ModelID   string `json:"model_id"`
	Name      string `json:"name"`
	ModelName string `json:"model_name"`
	Provider  string `json:"model_provider"`
	Instance  string `json:"model_instance"`
	Type      string `json:"model_type"`
}

// SetDefaultModelRequest mirrors RAGFlow's tenant default-model write contract
// (SetModelRequest in ragflow/internal/handler/tenant.go, doc/269 §3.1).
// model_type uses the canonical provider vocabulary (chat | embedding | rerank |
// speech2text | image2text | tts | ocr | decision); alias normalisation happens
// at the provider boundary, not in callers.
type SetDefaultModelRequest struct {
	ModelProvider string `json:"model_provider,omitempty"`
	ModelInstance string `json:"model_instance,omitempty"`
	ModelName     string `json:"model_name,omitempty"`
	ModelID       string `json:"model_id,omitempty"`
	ModelType     string `json:"model_type"`
}

// MetadataCondition mirrors RAGFlow's retrieval metadata filter
// (docs v0.27.2 §Retrieve chunks / OpenAI-Compatible chat completions
// extra_body.metadata_condition / §Update or delete metadata selector).
type MetadataCondition struct {
	// Logic is "and" (default) or "or".
	Logic      string                `json:"logic,omitempty"`
	Conditions []MetadataConditionOp `json:"conditions,omitempty"`
}

// MetadataConditionOp is a single metadata filter condition.
type MetadataConditionOp struct {
	Name               string `json:"name"`
	ComparisonOperator string `json:"comparison_operator"`
	Value              string `json:"value,omitempty"`
}

// Empty reports whether the condition carries no operator, so callers can
// omit it from requests entirely.
func (m *MetadataCondition) Empty() bool {
	return m == nil || len(m.Conditions) == 0
}

// Dataset mirrors the RAGFlow dataset fields used by RAGFlow-X.
type Dataset struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ChunkCount    int64  `json:"chunk_count"`
	DocumentCount int64  `json:"document_count"`
	CreateTime    int64  `json:"create_time"`
	UpdateTime    int64  `json:"update_time"`
}

// CreateDatasetRequest carries dataset creation parameters.
// DatasetConfig mirrors a dataset's parse/embedding/permission configuration.
//
// RAGFlow v1.0.0 answers the read side with `parser_id` (e.g. "general") and
// never with `chunk_method`, while the write side takes `parse_type`+`parser_id`.
// The platform vocabulary is chunk_method, so both names are decoded and
// ParseMethod picks whichever upstream sent.
type DatasetConfig struct {
	ID             string                 `json:"id"`
	Name           string                 `json:"name"`
	Description    string                 `json:"description"`
	ChunkMethod    string                 `json:"chunk_method"`
	ParserID       string                 `json:"parser_id"`
	EmbeddingModel string                 `json:"embedding_model"`
	Permission     string                 `json:"permission"`
	ParserConfig   map[string]interface{} `json:"parser_config"`
}

// ParseMethod returns the dataset's built-in chunk method under either upstream
// field name (`chunk_method` on older engines, `parser_id` on v1.0.0).
func (c DatasetConfig) ParseMethod() string {
	if strings.TrimSpace(c.ChunkMethod) != "" {
		return c.ChunkMethod
	}
	return strings.TrimSpace(c.ParserID)
}

// DatasetConfigUpdate carries optional dataset config fields to update.
//
// ChunkMethod is the platform-facing knob but it is never sent as-is: v1.0.0
// silently ignores a `chunk_method` body field (it answers 102 "no properties
// were modified"), so the client translates it into the discriminated
// `{"parse_type": 1, "parser_id": ...}` form the engine actually applies.
type DatasetConfigUpdate struct {
	Name           *string                `json:"name,omitempty"`
	Description    *string                `json:"description,omitempty"`
	ChunkMethod    *string                `json:"-"`
	EmbeddingModel *string                `json:"embedding_model,omitempty"`
	Permission     *string                `json:"permission,omitempty"`
	ParserConfig   map[string]interface{} `json:"parser_config,omitempty"`
}

// ParseTypeBuiltIn selects the built-in parser (`parser_id`) in the engine's
// parse_type discriminator; 2 means "run an ingestion pipeline".
const ParseTypeBuiltIn = 1

// body renders the wire payload: a chunk-method change always travels as
// parse_type=builtin + parser_id, which is what RAGFlow v1.0.0 validates.
func (u DatasetConfigUpdate) body() (map[string]interface{}, error) {
	raw, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	body := map[string]interface{}{}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	if u.ChunkMethod != nil {
		body["parse_type"] = ParseTypeBuiltIn
		body["parser_id"] = *u.ChunkMethod
	}
	return body, nil
}

// DatasetKnowledgeGraphNode / Edge mirror the RAGFlow knowledge graph payload
// returned by GET /datasets/{id}/graph (C6 read-only view). The native response
// is {"code":0,"data":{"graph":{"nodes":[...],"edges":[...]},"mind_map":{...}}};
// node ids/labels are engine-specific strings, positions are optional.
type DatasetKnowledgeGraphNode struct {
	ID     string   `json:"id"`
	Labels []string `json:"labels,omitempty"`
	Type   string   `json:"type,omitempty"`
	X      *float64 `json:"x,omitempty"`
	Y      *float64 `json:"y,omitempty"`
}

// DatasetKnowledgeGraphEdge is a directed, weighted relation between two nodes.
type DatasetKnowledgeGraphEdge struct {
	From        string  `json:"source"`
	To          string  `json:"target"`
	Weight      float64 `json:"weight,omitempty"`
	Description string  `json:"description,omitempty"`
}

// DatasetKnowledgeGraph is the read-only graph payload surfaced to the UI.
type DatasetKnowledgeGraph struct {
	Nodes   []DatasetKnowledgeGraphNode `json:"nodes"`
	Edges   []DatasetKnowledgeGraphEdge `json:"edges"`
	MindMap map[string]any              `json:"mind_map,omitempty"`
}
type CreateDatasetRequest struct {
	Name           string `json:"name"`
	ChunkMethod    string `json:"chunk_method,omitempty"`
	EmbeddingModel string `json:"embedding_model,omitempty"`
	ParseType      int    `json:"parse_type,omitempty"`
	ParserID       string `json:"parser_id,omitempty"`
	PipelineID     string `json:"pipeline_id,omitempty"`
	// PipelineVersionID pins the canvas snapshot a Pipeline-mode dataset runs.
	// RAGFlow v1.0.0 rejects Pipeline-mode creation when it is empty
	// ("version information is missing") instead of silently binding latest;
	// publish the canvas via PublishPipelineVersion first.
	PipelineVersionID string `json:"pipeline_version_id,omitempty"`
}

// Document mirrors RAGFlow document fields used by RAGFlow-X.
type Document struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	ParserID        string     `json:"parser_id"`
	PipelineID      string     `json:"pipeline_id,omitempty"`
	Status          string     `json:"run"`
	Enabled         flexString `json:"status"`
	IngestionStatus string     `json:"ingestion_status,omitempty"`
	ChunkCount      int64      `json:"chunk_count"`
	TokenCount      int64      `json:"token_count"`

	ProcessBeginAt       flexString              `json:"process_begin_at"`
	ProcessDuration      flexString              `json:"process_duration"`
	Progress             float64                 `json:"progress"`
	ProgressMsg          string                  `json:"progress_msg"`
	Metadata             map[string]interface{}  `json:"meta_fields"`
	CreateTime           int64                   `json:"create_time"`
	UpdateTime           int64                   `json:"update_time"`
	Size                 int64                   `json:"size"`
	LatestIngestionEvent *DocumentIngestionEvent `json:"latest_ingestion_event,omitempty"`
}

// NormalizeParseStatus fills Status when the RAGFlow build no longer returns
// the legacy "run" field. RAGFlow 1.0 rc2 exposes parse progress through
// ingestion_status/latest_ingestion_event while "status" remains the enabled
// flag ("1"/"0"), so leaving Status empty makes every completed document look
// queued and keeps the incremental ledger stuck in "parsing".
func (d *Document) NormalizeParseStatus() {
	if strings.TrimSpace(d.Status) != "" {
		return
	}
	switch strings.ToUpper(strings.TrimSpace(d.IngestionStatus)) {
	case "COMPLETED", "DONE", "PARSED", "SUCCESS", "SUCCEEDED":
		d.Status = "3"
	case "FAILED", "FAIL", "ERROR":
		d.Status = "4"
	case "CANCELED", "CANCELLED", "STOPPED":
		d.Status = "2"
	case "PENDING", "QUEUED", "UNSTART", "NOT_STARTED":
		d.Status = "0"
	case "RUNNING", "PROCESSING", "STARTED":
		d.Status = "1"
	default:
		// Conservative fallback for unknown/older builds: a document with a
		// completed chunk set is done; partial progress is still running.
		if d.Progress >= 1 && d.ChunkCount > 0 {
			d.Status = "3"
		} else if d.Progress > 0 {
			d.Status = "1"
		} else {
			d.Status = "0"
		}
	}
}

// DocumentIngestionEvent carries only the non-sensitive upstream event fields
// needed to fail a controlled live test quickly.
type DocumentIngestionEvent struct {
	ID        int64  `json:"id"`
	EventType int    `json:"event_type"`
	Component string `json:"component"`
	Phase     int    `json:"phase"`
	Message   string `json:"message"`
}

// flexString decodes either a JSON string or a number into a string, because
// RAGFlow versions differ in whether timestamp/duration fields are numbers.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		*f = flexString(n.String())
		return nil
	}
	return nil
}

// DocumentUpload carries a document's name and content for upload.
// Chunk mirrors a parsed chunk returned by RAGFlow.
type Chunk struct {
	ID         string   `json:"id"`
	Content    string   `json:"content"`
	DocumentID string   `json:"document_id"`
	DocName    string   `json:"docnm_kwd"`
	ImageID    string   `json:"image_id"`
	Keywords   []string `json:"important_keywords"`
	Questions  []string `json:"questions"`
	Available  bool     `json:"available"`

	// RAGFlow 1.0 rc2 returns the native chunk envelope with chunk_id /
	// content_with_weight instead of the legacy id / content fields. Keep
	// both shapes so the engine boundary remains version tolerant.
	ChunkID           string `json:"chunk_id,omitempty"`
	ContentWithWeight string `json:"content_with_weight,omitempty"`

	// Positions/PositionInt are the engine's locator for this chunk, kept verbatim
	// as JSON because the shape differs per backend (a page/bbox array on one, a
	// `"1-10"` range on another) and this build never reads inside it. The only
	// question asked of it is `HasLocator` — can a citation be pointed back into
	// the source document (doc/306 §8.4 引用完整性).
	//
	// Both names are kept because the engine's list endpoint renames
	// `position_int` to `positions` while a retrieval chunk carries whichever the
	// store holds; accepting only one would report "this parse has no locator" for
	// a parse that has one.
	Positions   json.RawMessage `json:"positions,omitempty"`
	PositionInt json.RawMessage `json:"position_int,omitempty"`
}

// HasLocator reports whether the engine attached any in-document locator to this
// chunk. A present-but-empty container is not a locator: the engine emits `[]` and
// `""` for chunks it has no position for, and counting those as locatable would
// make the citation-integrity check agree with itself while citing nothing.
func (c *Chunk) HasLocator() bool {
	for _, raw := range []json.RawMessage{c.Positions, c.PositionInt} {
		switch text := strings.TrimSpace(string(raw)); text {
		case "", "null", `""`, "[]", "{}":
			continue
		default:
			return true
		}
	}
	return false
}

// Normalize fills the legacy aliases from the native rc2 shape. documentID is
// the query-scoped document id because rc2 chunks omit document_id.
func (c *Chunk) Normalize(documentID string) {
	if strings.TrimSpace(c.ID) == "" {
		c.ID = c.ChunkID
	}
	if strings.TrimSpace(c.Content) == "" {
		c.Content = c.ContentWithWeight
	}
	if strings.TrimSpace(c.DocumentID) == "" {
		c.DocumentID = documentID
	}
}

// AddChunkInput carries the fields for a manually authored chunk. Content is
// required by the upstream API; keyword and question lists are optional.
type AddChunkInput struct {
	Content           string   `json:"content"`
	ImportantKeywords []string `json:"important_keywords,omitempty"`
	Questions         []string `json:"questions,omitempty"`
}

// UpdateChunkInput carries editable chunk fields. Nil/empty slices leave the
// corresponding upstream field unchanged.
type UpdateChunkInput struct {
	Content           *string  `json:"content,omitempty"`
	ImportantKeywords []string `json:"important_keywords,omitempty"`
	Questions         []string `json:"questions,omitempty"`
}

// DocumentUpload is one document's bytes. Content is the in-memory form used by
// the connector path (a snapshot item is already a []byte); Reader+Size is the
// streamed form used by the upload endpoint, where a 100 MiB file must never be
// copied into the heap twice. When Reader is set it wins and Content is ignored.
type DocumentUpload struct {
	Name    string
	Content []byte
	Reader  io.Reader
	Size    int64
	// Status is the document's creation-time enable flag: "0" disabled, "1"
	// enabled, empty means the engine's default (enabled). "Create it disabled" is a
	// different instruction from "create it, then disable it" (doc/306 §8.2): the two
	// leave the same row behind, so nothing measured afterwards can tell them apart,
	// and only the request can say which one happened.
	Status string
}

// The two values DocumentUpload.Status may carry. They are strings because the
// engine's column is one, and a bool here would have to be omitted for the
// default case — an omitted bool and an explicit `false` would then be the same
// wire message, but they are not the same instruction.
const (
	DocumentStatusDisabled = "0"
	DocumentStatusEnabled  = "1"
)

// Health reflects engine and its dependencies' status.
type Health struct {
	Status    string `json:"status"`
	DB        string `json:"db"`
	Redis     string `json:"redis"`
	DocEngine string `json:"doc_engine"`
}

// Chat is an RAGFlow chat assistant (assistant configuration).
type Chat struct {
	ID                     string                 `json:"id"`
	Name                   string                 `json:"name"`
	Status                 string                 `json:"status,omitempty"`
	Language               string                 `json:"language,omitempty"`
	LLMID                  string                 `json:"llm_id,omitempty"`
	PromptConfig           map[string]interface{} `json:"prompt_config,omitempty"`
	DatasetIDs             []string               `json:"dataset_ids,omitempty"`
	KBNames                []string               `json:"kb_names,omitempty"`
	TopN                   int                    `json:"top_n,omitempty"`
	TopK                   int                    `json:"top_k,omitempty"`
	RerankID               string                 `json:"rerank_id,omitempty"`
	SimilarityThreshold    float64                `json:"similarity_threshold,omitempty"`
	VectorSimilarityWeight float64                `json:"vector_similarity_weight,omitempty"`
	CreateTime             int64                  `json:"create_time,omitempty"`
	UpdateTime             int64                  `json:"update_time,omitempty"`
}

// CreateChatRequest carries the fields to create a chat assistant.
type CreateChatRequest struct {
	Name       string   `json:"name"`
	DatasetIDs []string `json:"dataset_ids,omitempty"`
	Language   string   `json:"language,omitempty"`

	// Authoring fields passed through to RAGFlow so individuals can tune the
	// prompt engine, retrieval and model locally instead of only creating a shell.
	PromptConfig           map[string]interface{} `json:"prompt_config,omitempty"`
	LLMID                  string                 `json:"llm_id,omitempty"`
	RerankID               string                 `json:"rerank_id,omitempty"`
	TopN                   int                    `json:"top_n,omitempty"`
	TopK                   int                    `json:"top_k,omitempty"`
	SimilarityThreshold    float64                `json:"similarity_threshold,omitempty"`
	VectorSimilarityWeight float64                `json:"vector_similarity_weight,omitempty"`
}

// UpdateChatRequest carries the mutable fields of a chat assistant.
type UpdateChatRequest struct {
	Name         string                 `json:"name,omitempty"`
	DatasetIDs   []string               `json:"dataset_ids,omitempty"`
	Language     string                 `json:"language,omitempty"`
	PromptConfig map[string]interface{} `json:"prompt_config,omitempty"`

	LLMID                  string                 `json:"llm_id,omitempty"`
	RerankID               string                 `json:"rerank_id,omitempty"`
	TopN                   int                    `json:"top_n,omitempty"`
	TopK                   int                    `json:"top_k,omitempty"`
	SimilarityThreshold    float64                `json:"similarity_threshold,omitempty"`
	VectorSimilarityWeight float64                `json:"vector_similarity_weight,omitempty"`
	LLMSetting             map[string]interface{} `json:"llm_setting,omitempty"`
}

// Message is a chat message within a session.
type Message struct {
	Role      string                   `json:"role"`
	Content   string                   `json:"content"`
	Files     []map[string]interface{} `json:"files,omitempty"`
	Citations []map[string]interface{} `json:"citations,omitempty"`
}

// UploadedFile is the metadata of a temporary chat attachment blob.
type UploadedFile struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Size         int64   `json:"size"`
	Extension    string  `json:"extension"`
	MimeType     string  `json:"mime_type"`
	PreviewURL   string  `json:"preview_url,omitempty"`
	CreatedAt    float64 `json:"created_at,omitempty"`
	CreatedBy    string  `json:"created_by,omitempty"`
	Content      string  `json:"content,omitempty"`
	UploadTicket string  `json:"upload_ticket,omitempty"`
	// G2 attachment extraction state and digest let the client display the
	// seven-state send matrix and bind a partial-extraction confirmation to the
	// authoritative extraction result.
	ExtractionState   string `json:"extraction_state,omitempty"`
	ExtractionDigest  string `json:"extraction_digest,omitempty"`
	ExtractionVersion string `json:"extraction_version,omitempty"`
}

// Session is a conversation under a chat assistant.
type Session struct {
	ID         string                   `json:"id"`
	ChatID     string                   `json:"chat_id"`
	Name       string                   `json:"name"`
	UserID     string                   `json:"user_id,omitempty"`
	Source     string                   `json:"source,omitempty"`
	Messages   []Message                `json:"messages,omitempty"`
	Reference  []map[string]interface{} `json:"reference,omitempty"`
	CreateTime int64                    `json:"create_time,omitempty"`
}

// SessionListOptions transparently maps platform pagination to RAGFlow
// session-list endpoints. It intentionally does not introduce a new storage
// model; RAGFlow remains the session source of truth.
type SessionListOptions struct {
	Page     int
	PageSize int
	Name     string
	Keywords string
}

// SessionMessagePageOptions controls the local message-page contract when the
// upstream session detail returns the full message array.
type SessionMessagePageOptions struct {
	Limit  int
	Cursor string
}

func (o SessionListOptions) normalized() (page, pageSize int) {
	if o.Page < 1 {
		page = 1
	} else {
		page = o.Page
	}
	if o.PageSize < 1 {
		pageSize = 20
	} else if o.PageSize > 100 {
		pageSize = 100
	} else {
		pageSize = o.PageSize
	}
	return page, pageSize
}

func pageSessionMessages(messages []Message, opts SessionMessagePageOptions) ([]Message, string) {
	limit := opts.Limit
	if limit < 1 {
		limit = 50
	} else if limit > 100 {
		limit = 100
	}
	cursor := 0
	if opts.Cursor != "" {
		value, err := strconv.Atoi(opts.Cursor)
		if err != nil || value < 1 || value > len(messages) {
			return []Message{}, ""
		}
		cursor = value
	} else if len(messages) > limit {
		cursor = len(messages)
	}
	end := cursor
	if end == 0 {
		end = len(messages)
	}
	start := max(0, end-limit)
	next := ""
	if start > 0 {
		next = strconv.Itoa(start)
	}
	return append([]Message(nil), messages[start:end]...), next
}

// attachSessionReferences pairs RAGFlow session-level references with assistant
// replies. The prologue precedes the first user turn and is therefore skipped.
func attachSessionReferences(messages []Message, references []map[string]interface{}) {
	referenceIndex := 0
	sawUser := false
	for index := range messages {
		switch messages[index].Role {
		case "user":
			sawUser = true
		case "assistant":
			if !sawUser || referenceIndex >= len(references) {
				continue
			}
			chunks, _ := references[referenceIndex]["chunks"].([]interface{})
			citations := make([]map[string]interface{}, 0, len(chunks))
			for _, chunk := range chunks {
				if item, ok := chunk.(map[string]interface{}); ok {
					citations = append(citations, item)
				}
			}
			if len(citations) > 0 {
				messages[index].Citations = citations
			}
			referenceIndex++
		}
	}
}

// CompletionRequest is an OpenAI-shaped completion request with an optional
// chat assistant and session id.
type CompletionRequest struct {
	ChatID    string                   `json:"chat_id,omitempty"`
	SessionID string                   `json:"session_id,omitempty"`
	Messages  []Message                `json:"messages"`
	Files     []map[string]interface{} `json:"files,omitempty"`
	Stream    bool                     `json:"stream"`
	// TopK / TopN / SimilarityThreshold carry the grading-driven depth caps
	// (doc/develop/419 row 11). They are optional and omitted when zero, so a
	// request without a rule serialises exactly as before and the engine keeps
	// using the chat's own configured retrieval depth.
	TopK                int     `json:"top_k,omitempty"`
	TopN                int     `json:"top_n,omitempty"`
	SimilarityThreshold float64 `json:"similarity_threshold,omitempty"`
	// ExtraBody carries OpenAI-compatible extension parameters
	// (docs: extra_body.metadata_condition). When nil, MetadataCondition is
	// serialized at the top level for the unified /chat/completions endpoint
	// (source-aligned behavior; see endpoint_registry.go note).
	ExtraBody         *CompletionExtraBody `json:"extra_body,omitempty"`
	MetadataCondition *MetadataCondition   `json:"metadata_condition,omitempty"`
}

// CompletionExtraBody mirrors the OpenAI-compatible extra_body object.
type CompletionExtraBody struct {
	MetadataCondition *MetadataCondition `json:"metadata_condition,omitempty"`
}

// CompletionResponse mirrors the OpenAI-shaped non-streaming completion.
// Reference carries RAGFlow's per-turn citation chunks so non-streaming
// answers feed the same citation pipeline as streaming ones (doc/118 F-10).
type CompletionResponse struct {
	ID        string                   `json:"id"`
	SessionID string                   `json:"session_id,omitempty"`
	Model     string                   `json:"model,omitempty"`
	Answer    string                   `json:"answer,omitempty"`
	Choices   []CompletionChoice       `json:"choices"`
	Usage     *CompletionUsage         `json:"usage,omitempty"`
	Reference []map[string]interface{} `json:"reference,omitempty"`
}

// CompletionChoice is a single completion choice.
type CompletionChoice struct {
	Message Message `json:"message"`
}

// CompletionUsage reports token usage.
type CompletionUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
}
