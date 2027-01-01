package ragflow

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

type RetrieveDatasetsRequest struct {
	DatasetIDs                  []string           `json:"dataset_ids"`
	Question                    string             `json:"question"`
	DocumentIDs                 []string           `json:"document_ids,omitempty"`
	MetadataCondition           *MetadataCondition `json:"metadata_condition,omitempty"`
	IncludeKnowledgeCompilation bool               `json:"include_knowledge_compilation"`
	Page                        int                `json:"page,omitempty"`
	PageSize                    int                `json:"page_size,omitempty"`
	// Interactive retrieval-test tuning knobs (221 §5.4 C2). Optional so the
	// existing callers (evaluation executor, knowledge strategy) keep sending
	// the exact same payload as before; zero values stay omitted.
	SimilarityThreshold    *float64 `json:"similarity_threshold,omitempty"`
	TopK                   int      `json:"top_k,omitempty"`
	VectorSimilarityWeight *float64 `json:"vector_similarity_weight,omitempty"`
	Keyword                bool     `json:"keyword,omitempty"`
	RerankID               string   `json:"rerank_id,omitempty"`
	CrossLanguages         []string `json:"cross_languages,omitempty"`
	Highlight              *bool    `json:"highlight,omitempty"`
}

type RetrieveDatasetsResult struct {
	Chunks []map[string]interface{} `json:"chunks"`
	Total  int64                    `json:"total"`
}

// RetrievalTestingRequest mirrors RetrieveDatasetsRequest for the dedicated
// retrieval-testing capability (C2). It keeps every field explicit so callers
// opt into the named provider method instead of overloading RetrieveDatasets.
type RetrievalTestingRequest struct {
	DatasetIDs                  []string           `json:"dataset_ids"`
	Question                    string             `json:"question"`
	DocumentIDs                 []string           `json:"document_ids,omitempty"`
	MetadataCondition           *MetadataCondition `json:"metadata_condition,omitempty"`
	IncludeKnowledgeCompilation bool               `json:"include_knowledge_compilation"`
	Page                        int                `json:"page,omitempty"`
	PageSize                    int                `json:"page_size,omitempty"`
	SimilarityThreshold         *float64           `json:"similarity_threshold,omitempty"`
	TopK                        int                `json:"top_k,omitempty"`
	VectorSimilarityWeight      *float64           `json:"vector_similarity_weight,omitempty"`
	Keyword                     bool               `json:"keyword,omitempty"`
	RerankID                    string             `json:"rerank_id,omitempty"`
	CrossLanguages              []string           `json:"cross_languages,omitempty"`
	Highlight                   *bool              `json:"highlight,omitempty"`
}

// RetrievalHit is the normalized chunk-level hit surface shared by the
// retrieval-testing panel, knowledge-task quick checks and impact prechecks.
type RetrievalHit struct {
	DatasetID    string  `json:"dataset_id"`
	DocumentID   string  `json:"document_id"`
	ChunkID      string  `json:"chunk_id"`
	DocumentName string  `json:"document_name"`
	Similarity   float64 `json:"similarity"`
}

type RetrievalTestingResult struct {
	Chunks []map[string]interface{} `json:"chunks"`
	Hits   []RetrievalHit           `json:"hits"`
	Total  int64                    `json:"total"`
}

func (r RetrievalTestingRequest) toRetrieveDatasetsRequest() RetrieveDatasetsRequest {
	return RetrieveDatasetsRequest(r)
}

// NormalizeRetrievalHits turns raw retrieval chunks into the normalized hit
// surface shared by every C2 consumer.
func NormalizeRetrievalHits(chunks []map[string]interface{}) []RetrievalHit {
	hits := make([]RetrievalHit, 0, len(chunks))
	for _, chunk := range chunks {
		chunkID := strings.TrimSpace(retrievalString(chunk["chunk_id"]))
		if chunkID == "" {
			chunkID = strings.TrimSpace(retrievalString(chunk["id"]))
		}
		documentName := retrievalString(chunk["document_name"])
		if strings.TrimSpace(documentName) == "" {
			documentName = retrievalString(chunk["doc_name"])
		}
		if strings.TrimSpace(documentName) == "" {
			documentName = retrievalString(chunk["docnm_kwd"])
		}
		if strings.TrimSpace(documentName) == "" {
			documentName = retrievalString(chunk["title"])
		}
		hits = append(hits, RetrievalHit{
			DatasetID:    strings.TrimSpace(retrievalString(chunk["dataset_id"])),
			DocumentID:   strings.TrimSpace(retrievalString(chunk["document_id"])),
			ChunkID:      chunkID,
			DocumentName: strings.TrimSpace(documentName),
			Similarity:   retrievalFloat(chunk["similarity"]),
		})
	}
	return hits
}

func retrievalString(value interface{}) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(typed), 'f', -1, 32)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		return ""
	}
}

func retrievalFloat(value interface{}) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case json.Number:
		parsed, _ := typed.Float64()
		return parsed
	case string:
		parsed, _ := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return parsed
	default:
		return 0
	}
}

type retrievalResponse struct {
	Chunks []map[string]interface{} `json:"chunks"`
	Total  int64                    `json:"total"`
}

func validateRetrieveDatasetsRequest(req RetrieveDatasetsRequest) error {
	if len(req.DatasetIDs) == 0 {
		return protocolError("dataset_ids must not be empty")
	}
	for _, datasetID := range req.DatasetIDs {
		if strings.TrimSpace(datasetID) == "" {
			return protocolError("dataset_ids must not contain an empty id")
		}
	}
	if strings.TrimSpace(req.Question) == "" {
		return protocolError("question is required")
	}
	for _, documentID := range req.DocumentIDs {
		if strings.TrimSpace(documentID) == "" {
			return protocolError("document_ids must not contain an empty id")
		}
	}
	if req.VectorSimilarityWeight != nil &&
		(*req.VectorSimilarityWeight < 0 || *req.VectorSimilarityWeight > 1) {
		return protocolError("vector_similarity_weight must be between 0 and 1")
	}
	if req.SimilarityThreshold != nil &&
		(*req.SimilarityThreshold < 0 || *req.SimilarityThreshold > 1) {
		return protocolError("similarity_threshold must be between 0 and 1")
	}
	if req.TopK < 0 {
		return protocolError("top_k must not be negative")
	}
	for _, language := range req.CrossLanguages {
		if strings.TrimSpace(language) == "" {
			return protocolError("cross_languages must not contain an empty code")
		}
	}
	if strings.TrimSpace(req.RerankID) == "" && req.RerankID != "" {
		return protocolError("rerank_id must not be empty")
	}
	return nil
}

func protocolError(message string) error {
	return &Error{Type: ErrorTypeProtocol, Message: message}
}

func (c *HTTPClient) RetrieveDatasets(
	ctx context.Context, req RetrieveDatasetsRequest,
) (*RetrieveDatasetsResult, error) {
	if err := validateRetrieveDatasetsRequest(req); err != nil {
		return nil, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, wrapError("encode ragflow retrieval request", err)
	}
	var out retrievalResponse
	if err := c.do(ctx, http.MethodPost, "/retrieval", bytes.NewReader(body), "application/json", &out); err != nil {
		return nil, err
	}
	if out.Chunks == nil {
		out.Chunks = []map[string]interface{}{}
	}
	if out.Total == 0 {
		out.Total = int64(len(out.Chunks))
	}
	return &RetrieveDatasetsResult{Chunks: out.Chunks, Total: out.Total}, nil
}

// RetrievalTesting executes the retrieval-testing surface of /retrieval. It
// reuses RetrieveDatasets validation and encoding so both paths cannot drift,
// and returns normalized hits alongside the untouched raw chunks.
func (c *HTTPClient) RetrievalTesting(
	ctx context.Context, req RetrievalTestingRequest,
) (*RetrievalTestingResult, error) {
	result, err := c.RetrieveDatasets(ctx, req.toRetrieveDatasetsRequest())
	if err != nil {
		return nil, err
	}
	chunks := result.Chunks
	if chunks == nil {
		chunks = []map[string]interface{}{}
	}
	return &RetrievalTestingResult{
		Chunks: chunks,
		Hits:   NormalizeRetrievalHits(chunks),
		Total:  result.Total,
	}, nil
}
