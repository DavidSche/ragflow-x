package ragflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/pkg/requestid"
)

// StreamHeaderDeadline bounds the wait for SSE response *headers* only.
//
// It is not a cap on the answer. `/chat/completions` on the live engine returns
// headers once the first token is ready (6.8 s to 21.2 s observed on 2026-11-27
// under load) and then keeps the body open for as long as generation takes, so the
// only bound a stream may have on its body is the client's own connection. See
// `stream` in HTTPClient for what went wrong when it did not.
const StreamHeaderDeadline = 60 * time.Second

// HTTPClient talks to a real RAGFlow instance over its HTTP API (/api/v1).
type HTTPClient struct {
	baseURL string
	apiKey  string
	// http carries the configured whole-request budget and is used for every
	// call that reads one response and returns.
	http *http.Client
	// proxy is the client used for byte-for-byte forwarding (agent webhooks).
	// It has no whole-request budget and no header bound at all: the engine's
	// answer is the run, and a webhook that blocks until the workflow finishes
	// can legitimately outlive every interactive number in this file. The
	// caller's own connection is the bound, exactly as argued below for the
	// streaming body.
	proxy *http.Client
	// stream is the SSE client: **no** whole-request budget, only a bounded
	// wait for headers.
	//
	// Why the two clients exist. `http.Client.Timeout` covers reading the
	// response body, so putting the interactive budget on the one client that
	// also proxies SSE truncated every console answer in the middle of the
	// sentence. Storage review of 2026-11-27: 6 of 6 `/api/v1/chat/completions`
	// streams died at exactly 30.000 s (`context deadline exceeded` before
	// headers → 502; `context canceled` mid-body → a truncated answer), which is
	// `ragflow.timeout`'s default. `ChatToModelDeadline` below is the same
	// lesson learned once for long-form report sections; this one is learned for
	// streams, and has to hold for every streaming route, not one caller.
	stream *http.Client
	catalogCache
}

// NewHTTPClient builds a client with a default LoggingMiddleware.
// Signature unchanged for backward compatibility.
func NewHTTPClient(baseURL, apiKey string, timeout time.Duration, maxConns int) *HTTPClient {
	return newHTTPClient(baseURL, apiKey, timeout, StreamHeaderDeadline, maxConns,
		LoggingMiddleware("/providers/"))
}

// newHTTPClient is the one place the two clients and their transports are built.
// `streamHeaderDeadline` is a parameter rather than the constant directly so a
// test can prove the bound exists without waiting a minute for it.
func newHTTPClient(baseURL, apiKey string, timeout, streamHeaderDeadline time.Duration,
	maxConns int, middlewares ...RoundTripperMiddleware) *HTTPClient {

	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if maxConns <= 0 {
		maxConns = 20
	}
	if streamHeaderDeadline <= 0 {
		streamHeaderDeadline = StreamHeaderDeadline
	}
	// One transport per client class: the header bound belongs to the streaming
	// one only. Putting it on the interactive transport would refuse
	// `/chat/completions`-style calls that legitimately answer headers late,
	// which is exactly what `ChatToModel` does (it waits for the whole answer
	// before the first byte, up to `ChatToModelDeadline`).
	interactive := newProviderTransport(maxConns, 0)
	streaming := newProviderTransport(maxConns, streamHeaderDeadline)

	return &HTTPClient{
		baseURL: baseURL,
		apiKey:  apiKey,
		http: &http.Client{
			Timeout:       timeout,
			Transport:     chainRoundTrippers(interactive, middlewares...),
			CheckRedirect: providerRedirectPolicy,
		},
		stream: &http.Client{
			// Timeout 0 = no whole-request budget. The body lives as long as
			// the engine generates and the client keeps reading.
			Transport:     chainRoundTrippers(streaming, middlewares...),
			CheckRedirect: providerRedirectPolicy,
		},
		proxy: &http.Client{
			// Timeout 0 and no response-header bound: a webhook is a whole
			// workflow, not a request/response pair.
			Transport:     chainRoundTrippers(newProviderTransport(maxConns, 0), middlewares...),
			CheckRedirect: providerRedirectPolicy,
		},
	}
}

func newProviderTransport(maxConns int, responseHeaderTimeout time.Duration) *http.Transport {
	return &http.Transport{
		MaxIdleConns:          maxConns,
		MaxConnsPerHost:       maxConns,
		DialContext:           pinnedDialer{}.DialContext,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
}

// streamClient returns the SSE client, falling back to the interactive one for
// an HTTPClient built as a struct literal (tests, and any future constructor that
// predates `stream`): a nil pointer is a slow answer, not a panic.
func (c *HTTPClient) streamClient() *http.Client {
	if c.stream != nil {
		return c.stream
	}
	return c.http
}

// proxyClient returns the forwarding client, falling back to the streaming one
// for an HTTPClient built as a struct literal (tests, and any constructor that
// predates `proxy`): a nil pointer must be a slow answer, not a panic.
func (c *HTTPClient) proxyClient() *http.Client {
	if c.proxy != nil {
		return c.proxy
	}
	return c.streamClient()
}

type pinnedDialer struct{}

func (pinnedDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("provider address is invalid")
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("provider host cannot be resolved")
	}
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
}

func providerRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 3 {
		return errors.New("stopped after 3 redirects")
	}
	if len(via) > 0 && req.URL.Host != via[0].URL.Host {
		return errors.New("provider redirects must remain on the configured host")
	}
	return nil
}

// NewHTTPClientWithMiddleware builds a client with an explicit middleware chain.
// Unlike NewHTTPClient it does NOT attach a default LoggingMiddleware: callers
// must pass one explicitly if request/response logging is required. Sensitive
// request bodies (e.g. /providers/<name>/connection carrying an api_key) are
// redacted by LoggingMiddleware regardless of how many middlewares are stacked.
func NewHTTPClientWithMiddleware(baseURL, apiKey string, timeout time.Duration,
	maxConns int, middlewares ...RoundTripperMiddleware) *HTTPClient {

	return newHTTPClient(baseURL, apiKey, timeout, StreamHeaderDeadline, maxConns, middlewares...)
}

// Name implements the Client interface.
func (c *HTTPClient) Name() string { return "http" }

// EngineVersion reuses the version probe's HTTP contract.
func (c *HTTPClient) EngineVersion(ctx context.Context) (string, error) {
	return NewVersionProbe(c).ProbeVersion(ctx)
}

// modelVerifySuccessLabel mirrors RAGFlow's ModelVerifyStatusEnum success value.
const modelVerifySuccessLabel = "success"

type envelope struct {
	Code    int             `json:"code"`
	Message interface{}     `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// buildRequest constructs an authenticated HTTP request with GetBody for retry replay.
func (c *HTTPClient) buildRequest(ctx context.Context, method, path string,
	body io.Reader, contentType string) (*http.Request, error) {

	u, err := url.Parse(c.baseURL + "/api/v1" + path)
	if err != nil {
		return nil, wrapError("parse ragflow url", err)
	}

	var bodyBytes []byte
	var contentLength int64
	if body != nil {
		bodyBytes, _ = io.ReadAll(body)
		contentLength = int64(len(bodyBytes))
		body = bytes.NewReader(bodyBytes)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.apiKey)
	if requestID := requestid.FromContext(ctx); requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	if bodyBytes != nil {
		req.ContentLength = contentLength
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bodyBytes)), nil
		}
	}

	return req, nil
}

// doStreaming posts a body whose length is already known but which must not be
// buffered: buildRequest reads the whole body into memory to set ContentLength,
// and the upload endpoint's job is precisely to avoid that copy.
func (c *HTTPClient) doStreaming(ctx context.Context, method, path string,
	body io.Reader, contentType string, length int64, out interface{}) error {

	u, err := url.Parse(c.baseURL + "/api/v1" + path)
	if err != nil {
		return wrapError("parse ragflow url", err)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return err
	}
	req.ContentLength = length
	req.Header.Set("Authorization", c.apiKey)
	req.Header.Set("Content-Type", contentType)
	if requestID := requestid.FromContext(ctx); requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var ragErr *Error
		if errors.As(err, &ragErr) {
			return ragErr
		}
		return transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return wrapError("read ragflow response", err)
	}
	if resp.StatusCode >= 300 {
		return NewErrorFromHTTPResponse(resp, raw)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return wrapError("decode ragflow response", err)
	}
	if env.Code != 0 {
		return NewErrorFromResponse(resp.StatusCode, raw)
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return &Error{Type: ErrorTypeProtocol, Message: "failed to decode response data", Cause: err}
		}
	}
	return nil
}

// doAndParse executes a request and parses the RAGFlow envelope into out.
func (c *HTTPClient) doAndParse(ctx context.Context, method, path string,
	body io.Reader, contentType string, out interface{}) error {

	return c.doAndParseWithClient(ctx, c.http, method, path, body, contentType, out)
}

// doAndParseWithClient is doAndParse with an explicit http.Client, so one call
// can use a longer deadline without cloning HTTPClient. Cloning it would copy
// the embedded catalog mutex — `go vet` rejects that ("assignment copies lock
// value"), and a duplicated mutex is a real data race, not a style nit.
func (c *HTTPClient) doAndParseWithClient(ctx context.Context, hc *http.Client, method, path string,
	body io.Reader, contentType string, out interface{}) error {

	req, err := c.buildRequest(ctx, method, path, body, contentType)
	if err != nil {
		return err
	}

	resp, err := hc.Do(req)
	if err != nil {
		// Pass through structured errors (e.g. from RetryMiddleware) without wrapping.
		var ragErr *Error
		if errors.As(err, &ragErr) {
			return ragErr
		}
		return transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return wrapError("read ragflow response", err)
	}

	if resp.StatusCode >= 300 {
		return NewErrorFromHTTPResponse(resp, raw)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return wrapError("decode ragflow response", err)
	}
	if env.Code != 0 {
		return NewErrorFromResponse(resp.StatusCode, raw)
	}

	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return &Error{
				Type:    ErrorTypeProtocol,
				Message: "failed to decode response data",
				Cause:   err,
			}
		}
	}
	return nil
}

// do is the legacy entry point that delegates to doAndParse.
func (c *HTTPClient) do(ctx context.Context, method, path string, body io.Reader, contentType string, out interface{}) error {
	return c.doAndParse(ctx, method, path, body, contentType, out)
}

// hopByHopHeaders and browserAuthHeaders are the request headers ProxyRaw will
// not forward to the engine.
//
//   - The hop-by-hop set is per RFC 7230 6.1: a proxy that forwards them
//     describes its own connection, not the caller's.
//   - `Authorization` is replaced by the engine API key inside buildRequest, so
//     forwarding the caller's would hand a ragflow-x JWT to the engine and, worse,
//     delete the only credential the engine accepts from ragflow-x.
//   - `Cookie` / `X-CSRF-Token` belong to the ragflow-x session. Forwarding them
//     would turn a public webhook route into a path where a platform session
//     cookie reaches a service that has no idea what it means.
//
// Everything else is forwarded, and that is not incidental: a webhook's
// `schema.headers` is matched against the headers the engine actually received,
// so dropping `X-Order-Id` on the way through turns a valid call into
// "headers missing required field: x-order-id".
//
// `Content-Type` and `X-Request-Id` are forwarded too, but not copied: the
// request builder already sets both, so copying them from the caller would put
// two values on one header. A caller's media type still wins, because it is the
// statement about the bytes; the request id stays ours, because it is the id a
// ragflow-x operator will search the engine logs for.
var hopByHopHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade", "Content-Length", "Host",
	"Content-Type", "X-Request-Id",
}

var browserAuthHeaders = []string{
	"Authorization", "Cookie", "X-Csrf-Token", "X-Xsrf-Token", "Origin", "Referer",
}

func headerDropped(name string) bool {
	for _, candidate := range hopByHopHeaders {
		if strings.EqualFold(candidate, name) {
			return true
		}
	}
	for _, candidate := range browserAuthHeaders {
		if strings.EqualFold(candidate, name) {
			return true
		}
	}
	return false
}

// ProxyRaw forwards one request to the engine and returns its answer untouched.
//
// Every line here is a decision, because a proxy is where a request quietly
// changes shape:
//
//   - `rawQuery` is assigned verbatim instead of parsed and re-encoded. The
//     engine owns the `credential` parameter (it strips it from the query before
//     the handler runs), and re-encoding a caller's query would rebuild values
//     this layer does not understand.
//   - the body travels as bytes. Unmarshalling and re-marshalling a payload turns
//     integers into float64 and rewrites number formatting — the engine already
//     documents that collision, and a proxy is the last place to reintroduce it.
//   - the caller's headers are copied minus the two lists above, because the
//     engine's schema validation reads the headers it receives.
//   - the response is returned as a live *http.Response rather than a decoded
//     envelope: `Immediately` mode answers a caller-chosen 200-399 status with a
//     caller-chosen Content-Type, and a detached run answers SSE. Decoding it
//     here would erase the contract the webhook exists to provide.
func (c *HTTPClient) ProxyRaw(ctx context.Context, method, path, rawQuery string, header http.Header, body []byte) (*http.Response, error) {
	// The media type is passed rather than copied: buildRequest Set()s it, and a
	// second copy from the loop below would send the header twice.
	req, err := c.buildRequest(ctx, method, path, bytes.NewReader(body), header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	req.URL.RawQuery = rawQuery
	for name, values := range header {
		if headerDropped(name) {
			continue
		}
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := c.proxyClient().Do(req)
	if err != nil {
		return nil, transportError(err)
	}
	return resp, nil
}

// doRawRequest executes a request without envelope parsing (for binary downloads).
func (c *HTTPClient) doRawRequest(ctx context.Context, method, path string,
	body io.Reader, contentType string) (*http.Response, error) {

	req, err := c.buildRequest(ctx, method, path, body, contentType)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(err)
	}
	return resp, nil
}

func transportError(err error) *Error {
	if errors.Is(err, context.Canceled) {
		return &Error{Type: ErrorTypeCancelled, Message: "request canceled", Cause: err}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Type: ErrorTypeTimeout, Message: "request deadline exceeded", Cause: err}
	}
	return wrapError("request ragflow", err)
}

func (c *HTTPClient) CreateDataset(ctx context.Context, req CreateDatasetRequest) (*Dataset, error) {
	b, _ := json.Marshal(req)
	var out Dataset
	if err := c.do(ctx, http.MethodPost, "/datasets", bytes.NewReader(b), "application/json", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *HTTPClient) ListDatasets(ctx context.Context) ([]Dataset, error) {
	const pageSize = 100
	var all []Dataset
	for page := 1; ; page++ {
		var out []Dataset
		path := fmt.Sprintf("/datasets?page=%d&page_size=%d", page, pageSize)
		if err := c.do(ctx, http.MethodGet, path, nil, "", &out); err != nil {
			return nil, err
		}
		all = append(all, out...)
		if len(out) < pageSize {
			break
		}
	}
	return all, nil
}

func (c *HTTPClient) DeleteDataset(ctx context.Context, id string) error {
	body, err := json.Marshal(map[string][]string{"ids": {id}})
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodDelete, "/datasets", bytes.NewReader(body), "application/json", nil)
}

func (c *HTTPClient) CreateDocument(ctx context.Context, datasetID string, doc *DocumentUpload) (*Document, error) {
	body, contentType, length, err := multipartDocumentBody(doc)
	if err != nil {
		return nil, err
	}

	path := "/datasets/" + url.PathEscape(datasetID) + "/documents"
	// RAGFlow returns an array of the uploaded document on success; the first
	// entry is the created document with its real id and processing status.
	var out []Document
	if err := c.doStreaming(ctx, http.MethodPost, path, body, contentType, length, &out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ragflow returned no document after upload")
	}
	return &out[0], nil
}

// multipartDocumentBody builds the multipart payload without holding the file in
// memory. The boundary, the part header and the closing delimiter are small, so
// they are captured exactly, which lets the caller keep a real Content-Length:
// chunked uploads are what some engine deployments reject, not large ones.
func multipartDocumentBody(doc *DocumentUpload) (io.Reader, string, int64, error) {
	// The status field is written before the file part and only when asked for:
	// an engine that predates it ignores an unknown part, but an empty "status"
	// part would be a third instruction ("say nothing, but say it loudly") that
	// the engine would have to guess at.
	writeStatus := func(writer *multipart.Writer) error {
		if doc.Status == "" {
			return nil
		}
		return writer.WriteField("status", doc.Status)
	}
	if doc.Reader == nil {
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		if err := writeStatus(writer); err != nil {
			return nil, "", 0, err
		}
		fw, err := writer.CreateFormFile("file", doc.Name)
		if err != nil {
			return nil, "", 0, err
		}
		if _, err := fw.Write(doc.Content); err != nil {
			return nil, "", 0, err
		}
		if err := writer.Close(); err != nil {
			return nil, "", 0, err
		}
		return &buf, writer.FormDataContentType(), int64(buf.Len()), nil
	}

	var head bytes.Buffer
	writer := multipart.NewWriter(&head)
	if err := writeStatus(writer); err != nil {
		return nil, "", 0, err
	}
	if _, err := writer.CreateFormFile("file", doc.Name); err != nil {
		return nil, "", 0, err
	}
	prelude := head.Bytes()

	// mime/multipart always terminates the body with CRLF + "--" + boundary +
	// "--", so the tail is known without a second writer.
	closing := []byte("\r\n--" + writer.Boundary() + "--\r\n")
	length := int64(len(prelude)) + doc.Size + int64(len(closing))
	return io.MultiReader(bytes.NewReader(prelude), io.LimitReader(doc.Reader, doc.Size), bytes.NewReader(closing)),
		writer.FormDataContentType(), length, nil
}

// UploadChatFile uploads a temporary chat attachment blob and returns its
// RAGFlow file metadata so it can be attached to a chat messages.files field.
func (c *HTTPClient) UploadChatFile(ctx context.Context, filename string, content []byte) (*UploadedFile, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	fw, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(content); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	var out UploadedFile
	if err := c.do(ctx, http.MethodPost, "/documents/upload", &buf, writer.FormDataContentType(), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UploadAgentFile uploads a temporary Agent attachment and returns RAGFlow's
// uploaded-file metadata for the request body's top-level `files` field.
func (c *HTTPClient) UploadAgentFile(ctx context.Context, agentID, filename string, content []byte) (*UploadedFile, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	fw, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(content); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	var out UploadedFile
	path := "/agents/" + url.PathEscape(agentID) + "/upload"
	if err := c.do(ctx, http.MethodPost, path, &buf, writer.FormDataContentType(), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *HTTPClient) ListDocuments(ctx context.Context, datasetID string) ([]Document, error) {
	const pageSize = 100
	var all []Document
	for page := 1; ; page++ {
		path := fmt.Sprintf(
			"/datasets/%s/documents?page=%d&page_size=%d",
			url.PathEscape(datasetID), page, pageSize,
		)
		var out struct {
			Docs  []Document `json:"docs"`
			Total int64      `json:"total"`
		}
		if err := c.do(ctx, http.MethodGet, path, nil, "", &out); err != nil {
			return nil, err
		}
		for i := range out.Docs {
			out.Docs[i].NormalizeParseStatus()
		}
		all = append(all, out.Docs...)
		if (out.Total > 0 && int64(len(all)) >= out.Total) || (out.Total <= 0 && len(out.Docs) < pageSize) {
			break
		}
	}
	return all, nil
}

func (c *HTTPClient) ParseDocuments(ctx context.Context, datasetID string, documentIDs []string) error {
	ids, _ := json.Marshal(documentIDs)
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/parse"
	payload := fmt.Sprintf(`{"document_ids":%s}`, ids)
	return c.do(ctx, http.MethodPost, path, bytes.NewReader([]byte(payload)), "application/json", nil)
}

func (c *HTTPClient) IngestDocuments(ctx context.Context, documentIDs []string) error {
	if len(documentIDs) == 0 {
		return protocolError("document_ids is required")
	}
	ids, _ := json.Marshal(documentIDs)
	payload := fmt.Sprintf(`{"doc_ids":%s,"run":"1","delete":true}`, ids)
	return c.do(ctx, http.MethodPost, "/documents/ingest", bytes.NewReader([]byte(payload)), "application/json", nil)
}

func (c *HTTPClient) StopDocuments(ctx context.Context, datasetID string, documentIDs []string) error {
	ids, _ := json.Marshal(documentIDs)
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/stop"
	payload := fmt.Sprintf(`{"document_ids":%s}`, ids)
	return c.do(ctx, http.MethodPost, path, bytes.NewReader([]byte(payload)), "application/json", nil)
}

func (c *HTTPClient) DeleteDocuments(ctx context.Context, datasetID string, documentIDs []string) error {
	ids, _ := json.Marshal(map[string]interface{}{"ids": documentIDs})
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents"
	return c.do(ctx, http.MethodDelete, path, bytes.NewReader(ids), "application/json", nil)
}

func (c *HTTPClient) SetDocumentsStatus(ctx context.Context, datasetID string, documentIDs []string, enabled bool) error {
	status := "0"
	if enabled {
		status = "1"
	}
	body, _ := json.Marshal(map[string]interface{}{"doc_ids": documentIDs, "status": status})
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/batch-update-status"
	return c.do(ctx, http.MethodPost, path, bytes.NewReader(body), "application/json", nil)
}

func (c *HTTPClient) UpdateDocumentMetadata(ctx context.Context, datasetID, documentID string, metadata map[string]interface{}) error {
	docs, err := c.ListDocuments(ctx, datasetID)
	if err != nil {
		return fmt.Errorf("read document metadata: %w", err)
	}
	var current map[string]interface{}
	for _, doc := range docs {
		if doc.ID == documentID {
			current = doc.Metadata
			break
		}
	}
	if current == nil {
		current = map[string]interface{}{}
	}
	if metadata == nil {
		metadata = map[string]interface{}{}
	}

	updates := make([]map[string]interface{}, 0, len(metadata))
	changedKeys := make([]string, 0, len(metadata))
	for key, value := range metadata {
		if !reflect.DeepEqual(current[key], value) {
			changedKeys = append(changedKeys, key)
		}
	}
	sort.Strings(changedKeys)
	for _, key := range changedKeys {
		updates = append(updates, map[string]interface{}{"key": key, "value": metadata[key]})
	}

	deletedKeys := make([]string, 0)
	for key := range current {
		if _, exists := metadata[key]; !exists {
			deletedKeys = append(deletedKeys, key)
		}
	}
	sort.Strings(deletedKeys)
	deletes := make([]map[string]interface{}, 0, len(deletedKeys))
	for _, key := range deletedKeys {
		deletes = append(deletes, map[string]interface{}{"key": key})
	}
	if len(updates) == 0 && len(deletes) == 0 {
		return nil
	}

	body, err := json.Marshal(map[string]interface{}{
		"selector": map[string]interface{}{"document_ids": []string{documentID}},
		"updates":  updates,
		"deletes":  deletes,
	})
	if err != nil {
		return fmt.Errorf("marshal document metadata update: %w", err)
	}
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/metadatas"
	return c.do(ctx, http.MethodPatch, path, bytes.NewReader(body), "application/json", nil)
}

func (c *HTTPClient) GetDatasetDocumentMetadata(ctx context.Context, datasetID, documentID string) (map[string]interface{}, error) {
	docs, err := c.ListDocuments(ctx, datasetID)
	if err != nil {
		return nil, fmt.Errorf("read document metadata: %w", err)
	}
	for _, doc := range docs {
		if doc.ID == documentID {
			if doc.Metadata == nil {
				return map[string]interface{}{}, nil
			}
			return doc.Metadata, nil
		}
	}
	return nil, fmt.Errorf("document not found: %s", documentID)
}

func (c *HTTPClient) ReplaceDatasetDocumentMetadata(ctx context.Context, datasetID, documentID string, metadata map[string]interface{}) error {
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	body, err := json.Marshal(map[string]interface{}{"meta_fields": metadata})
	if err != nil {
		return fmt.Errorf("marshal replace document metadata: %w", err)
	}
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/" + url.PathEscape(documentID)
	return c.do(ctx, http.MethodPatch, path, bytes.NewReader(body), "application/json", nil)
}

// RenameDocument sets a document's name through the dataset-scoped PATCH the
// metadata replacement already uses. The engine validates the extension and
// uniqueness inside the same handler that then re-tokenizes the chunk name
// fields, so a successful call has already rewritten docnm_kwd/title_tks —
// there is no second write to keep in sync (doc/411 T13).
//
// A name that is already taken by another document in the dataset is refused by
// the engine (`duplicated document name in the same dataset`); the caller has to
// free the name first, which is why the service renames retired revisions away
// before it renames the active one.
func (c *HTTPClient) RenameDocument(ctx context.Context, datasetID, documentID, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("rename document: empty name")
	}
	body, err := json.Marshal(map[string]interface{}{"name": name})
	if err != nil {
		return fmt.Errorf("marshal rename document: %w", err)
	}
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/" + url.PathEscape(documentID)
	return c.do(ctx, http.MethodPatch, path, bytes.NewReader(body), "application/json", nil)
}

// MetadataUpdate carries one key replacement for the documented
// POST /datasets/{id}/metadata/update API (docs v0.27.2 §Update or delete
// metadata). Match, when set, only replaces documents whose current value
// equals match.
type MetadataUpdate struct {
	Key   string
	Value string
	Match string
}

// BatchUpdateDatasetMetadata replaces one metadata key across the given
// documents via the documented POST /datasets/{id}/metadata/update endpoint.
// documentIDs must be non-empty; an empty slice would select the whole
// dataset, which this call must never do implicitly.
func (c *HTTPClient) BatchUpdateDatasetMetadata(ctx context.Context, datasetID string, documentIDs []string, updates []MetadataUpdate) error {
	if len(documentIDs) == 0 || len(updates) == 0 {
		return nil
	}
	payload := make([]map[string]interface{}, 0, len(updates))
	for _, u := range updates {
		item := map[string]interface{}{"key": u.Key, "value": u.Value}
		if u.Match != "" {
			item["match"] = u.Match
		}
		payload = append(payload, item)
	}
	body, err := json.Marshal(map[string]interface{}{
		"selector": map[string]interface{}{"document_ids": documentIDs},
		"updates":  payload,
	})
	if err != nil {
		return fmt.Errorf("marshal dataset metadata update: %w", err)
	}
	path := "/datasets/" + url.PathEscape(datasetID) + "/metadata/update"
	return c.do(ctx, http.MethodPost, path, bytes.NewReader(body), "application/json", nil)
}

func (c *HTTPClient) ListDocumentChunks(ctx context.Context, datasetID, documentID string, page, pageSize int) ([]Chunk, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 50
	} else if pageSize > 100 {
		pageSize = 100
	}
	path := fmt.Sprintf("/datasets/%s/documents/%s/chunks?page=%d&page_size=%d", url.PathEscape(datasetID), url.PathEscape(documentID), page, pageSize)
	var out struct {
		Chunks []Chunk `json:"chunks"`
		Total  int64   `json:"total"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, "", &out); err != nil {
		return nil, 0, err
	}
	for i := range out.Chunks {
		out.Chunks[i].Normalize(documentID)
	}
	return out.Chunks, out.Total, nil
}

func (c *HTTPClient) GetDatasetConfig(ctx context.Context, datasetID string) (*DatasetConfig, error) {
	var out DatasetConfig
	if err := c.do(ctx, http.MethodGet, "/datasets/"+url.PathEscape(datasetID), nil, "", &out); err != nil {
		return nil, err
	}
	// Normalise the engine's `parser_id` into the platform's chunk_method so every
	// consumer (config panel, capability check, parse-profile repair) reads one
	// field instead of re-deriving the fallback.
	out.ChunkMethod = out.ParseMethod()
	return &out, nil
}

// GetDatasetGraph fetches the read-only knowledge graph for one dataset
// (C6, upstream GET /datasets/{id}/graph). The native envelope wraps the graph
// under data.graph alongside data.mind_map.
func (c *HTTPClient) GetDatasetGraph(ctx context.Context, datasetID string) (*DatasetKnowledgeGraph, error) {
	var out struct {
		Graph   *DatasetKnowledgeGraph `json:"graph"`
		MindMap map[string]any         `json:"mind_map"`
	}
	if err := c.do(ctx, http.MethodGet, "/datasets/"+url.PathEscape(datasetID)+"/graph", nil, "", &out); err != nil {
		return nil, err
	}
	graph := out.Graph
	if graph == nil {
		graph = &DatasetKnowledgeGraph{}
	}
	graph.MindMap = out.MindMap
	return graph, nil
}

func (c *HTTPClient) UpdateDatasetConfig(ctx context.Context, datasetID string, cfg DatasetConfigUpdate) error {
	payload, err := cfg.body()
	if err != nil {
		return fmt.Errorf("marshal dataset config: %w", err)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal dataset config: %w", err)
	}
	path := "/datasets/" + url.PathEscape(datasetID)
	// RAGFlow can transiently fail concurrent writes (e.g. SQLite DB locks while a
	// parse task commits progress). Retry idempotent config replacements with backoff.
	const attempts = 4
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			time.Sleep(time.Duration(i) * 300 * time.Millisecond)
		}
		err := c.do(ctx, http.MethodPut, path, bytes.NewReader(body), "application/json", nil)
		if err == nil {
			return nil
		}
		// Writing the value the dataset already has is a success, not a failure:
		// RAGFlow answers 102 "no properties were modified" for an idempotent
		// update, and the caller asked for that state.
		if isNoopUpdate(err) {
			return nil
		}
		if !isTransientRAGFlowErr(err) {
			return err
		}
		lastErr = err
	}
	return fmt.Errorf("update dataset config failed after retries: %w", lastErr)
}

// isTransientRAGFlowErr reports whether a RAGFlow error is likely a transient DB
// lock / contention that a retry can clear, versus a persistent request error.
// isNoopUpdate reports RAGFlow's "the request is already satisfied" answer.
// The engine reuses code 102 for several business errors, so the message is part
// of the signal, not just the code.
func isNoopUpdate(err error) bool {
	var upstream *Error
	if !errors.As(err, &upstream) {
		return false
	}
	if upstream.HTTPStatus != http.StatusOK && upstream.HTTPStatus != 0 {
		return false
	}
	return upstream.Code == 102 && strings.Contains(strings.ToLower(upstream.Message), "no properties were modified")
}

func isTransientRAGFlowErr(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "status 500") ||
		strings.Contains(msg, "lock") ||
		strings.Contains(msg, "busy") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "serialization")
}

func (c *HTTPClient) GetDocumentContent(ctx context.Context, documentID string) ([]byte, string, error) {
	resp, err := c.doRawRequest(ctx, http.MethodGet,
		"/documents/"+url.PathEscape(documentID)+"/preview", nil, "")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return nil, "", NewErrorFromHTTPResponse(resp, b)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", wrapError("read ragflow response", err)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// DownloadDocument reads the original bytes of one engine document.
//
// The route answers `application/octet-stream` with the file as it was uploaded. The
// `/download` suffix people reach for first is a 404 on the builds this project
// supports, and the `/preview` route behind GetDocumentContent serves what the engine
// extracted rather than the file, so neither may stand in for this one when the answer
// has to be "these are the bytes we recorded" (doc/develop/419 row 19).
func (c *HTTPClient) DownloadDocument(ctx context.Context, datasetID, documentID string) ([]byte, error) {
	resp, err := c.doRawRequest(ctx, http.MethodGet,
		"/datasets/"+url.PathEscape(datasetID)+"/documents/"+url.PathEscape(documentID), nil, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return nil, NewErrorFromHTTPResponse(resp, b)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, wrapError("read ragflow document bytes", err)
	}
	return data, nil
}

func (c *HTTPClient) DeleteChunks(ctx context.Context, datasetID, documentID string, chunkIDs []string) error {
	body, _ := json.Marshal(map[string]interface{}{"chunk_ids": chunkIDs})
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/" + url.PathEscape(documentID) + "/chunks"
	return c.do(ctx, http.MethodDelete, path, bytes.NewReader(body), "application/json", nil)
}

func (c *HTTPClient) SetChunksAvailable(ctx context.Context, datasetID, documentID string, chunkIDs []string, enabled bool) error {
	avail := 0
	if enabled {
		avail = 1
	}
	body, _ := json.Marshal(map[string]interface{}{"chunk_ids": chunkIDs, "available_int": avail})
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/" + url.PathEscape(documentID) + "/chunks"
	return c.do(ctx, http.MethodPatch, path, bytes.NewReader(body), "application/json", nil)
}

// AddChunk appends a manually authored chunk via the documented
// POST /datasets/{id}/documents/{doc_id}/chunks API and returns the stored chunk.
func (c *HTTPClient) AddChunk(ctx context.Context, datasetID, documentID string, input AddChunkInput) (Chunk, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return Chunk{}, fmt.Errorf("marshal add chunk input: %w", err)
	}
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/" + url.PathEscape(documentID) + "/chunks"
	var out struct {
		Chunk Chunk `json:"chunk"`
	}
	if err := c.do(ctx, http.MethodPost, path, bytes.NewReader(body), "application/json", &out); err != nil {
		return Chunk{}, err
	}
	return out.Chunk, nil
}

// UpdateChunk rewrites an existing chunk via the documented
// PUT /datasets/{id}/documents/{doc_id}/chunks/{chunk_id} API.
func (c *HTTPClient) UpdateChunk(ctx context.Context, datasetID, documentID, chunkID string, input UpdateChunkInput) error {
	body, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("marshal update chunk input: %w", err)
	}
	path := "/datasets/" + url.PathEscape(datasetID) + "/documents/" + url.PathEscape(documentID) + "/chunks/" + url.PathEscape(chunkID)
	return c.do(ctx, http.MethodPut, path, bytes.NewReader(body), "application/json", nil)
}
func (c *HTTPClient) Health(ctx context.Context) (*Health, error) {
	resp, err := c.doRawRequest(ctx, http.MethodGet, "/system/healthz", nil, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, wrapError("read ragflow health", err)
	}
	var out Health
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, NewErrorFromResponse(resp.StatusCode, raw)
	}
	if resp.StatusCode >= 300 {
		return nil, NewErrorFromResponse(resp.StatusCode, raw)
	}
	return &out, nil
}

// UpsertModelProvider adds the factory (if missing), then creates/updates a
// provider instance carrying the requested model.
func (c *HTTPClient) UpsertModelProvider(ctx context.Context, req RegisterModelProviderRequest) error {
	provBody, _ := json.Marshal(map[string]string{"provider_name": req.FactoryName})
	if err := c.do(ctx, http.MethodPut, "/providers", bytes.NewReader(provBody), "application/json", nil); err != nil {
		if !strings.Contains(err.Error(), "already exists") {
			return err
		}
	}

	modelTypes := req.ModelTypes
	if len(modelTypes) == 0 {
		modelTypes = []string{"chat"}
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 8192
	}
	body := map[string]interface{}{
		"instance_name": req.InstanceName,
		"api_key":       req.APIKey,
		"base_url":      req.BaseURL,
		"region":        "",
		"model_info": []interface{}{
			map[string]interface{}{
				"model_type": modelTypes,
				"model_name": req.ModelName,
				"max_tokens": maxTokens,
				"extra":      map[string]interface{}{"is_tools": req.IsTools, "thinking": req.Thinking},
			},
		},
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	path := "/providers/" + url.PathEscape(req.FactoryName) + "/instances"
	return c.do(ctx, http.MethodPost, path, bytes.NewReader(b), "application/json", nil)
}

func (c *HTTPClient) ListProviders(ctx context.Context, available bool) ([]ProviderInfo, error) {
	path := "/providers"
	if available {
		path += "?available=true"
	}
	var out []ProviderInfo
	if err := c.do(ctx, http.MethodGet, path, nil, "", &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *HTTPClient) AddProvider(ctx context.Context, providerName string) error {
	b, _ := json.Marshal(map[string]string{"provider_name": providerName})
	if err := c.do(ctx, http.MethodPut, "/providers", bytes.NewReader(b), "application/json", nil); err != nil {
		if !strings.Contains(err.Error(), "already exists") {
			return err
		}
	}
	return nil
}

func (c *HTTPClient) DeleteProvider(ctx context.Context, providerName string) error {
	return c.do(ctx, http.MethodDelete, "/providers/"+url.PathEscape(providerName), nil, "", nil)
}

func (c *HTTPClient) ListProviderModels(ctx context.Context, providerName, apiKey, baseURL string) ([]ProviderModel, error) {
	path := "/providers/" + url.PathEscape(providerName) + "/models"
	q := url.Values{}
	if apiKey != "" {
		q.Set("api_key", apiKey)
	}
	if baseURL != "" {
		q.Set("base_url", baseURL)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out []ProviderModel
	if err := c.do(ctx, http.MethodGet, path, nil, "", &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *HTTPClient) ListProviderInstances(ctx context.Context, providerName string) ([]ProviderInstance, error) {
	path := "/providers/" + url.PathEscape(providerName) + "/instances"
	var out []ProviderInstance
	if err := c.do(ctx, http.MethodGet, path, nil, "", &out); err != nil {
		return nil, err
	}
	return out, nil
}

func instanceModelInfo(m []ModelInfo) []interface{} {
	if len(m) == 0 {
		return nil
	}
	modelTypes := []string{"chat"}
	out := make([]interface{}, 0, len(m))
	for _, mi := range m {
		mt := mi.ModelType
		if len(mt) == 0 {
			mt = modelTypes
		}
		maxTokens := mi.MaxTokens
		if maxTokens <= 0 {
			maxTokens = 8192
		}
		extra := mi.Extra
		if extra == nil {
			extra = map[string]interface{}{}
		}
		out = append(out, map[string]interface{}{
			"model_type": mt,
			"model_name": mi.ModelName,
			"max_tokens": maxTokens,
			"extra":      extra,
		})
	}
	return out
}

func (c *HTTPClient) CreateProviderInstance(ctx context.Context, req RegisterModelProviderRequest) (*ProviderInstance, error) {
	body := map[string]interface{}{
		"instance_name": req.InstanceName,
		"api_key":       req.APIKey,
		"base_url":      req.BaseURL,
		"region":        req.Region,
	}
	if info := instanceModelInfo(req.Models); info != nil {
		body["model_info"] = info
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	path := "/providers/" + url.PathEscape(req.FactoryName) + "/instances"
	if err := c.do(ctx, http.MethodPost, path, bytes.NewReader(b), "application/json", nil); err != nil {
		return nil, err
	}
	instances, err := c.ListProviderInstances(ctx, req.FactoryName)
	if err != nil {
		return &ProviderInstance{InstanceName: req.InstanceName}, nil
	}
	for index := range instances {
		if strings.EqualFold(strings.TrimSpace(instances[index].InstanceName), strings.TrimSpace(req.InstanceName)) {
			return &instances[index], nil
		}
	}
	return &ProviderInstance{InstanceName: req.InstanceName}, nil
}

func (c *HTTPClient) UpdateProviderInstance(ctx context.Context, providerName, instanceName string, req RegisterModelProviderRequest) error {
	body := map[string]interface{}{
		"instance_name": req.InstanceName,
		"api_key":       req.APIKey,
		"base_url":      req.BaseURL,
		"region":        req.Region,
		"verify":        true,
	}
	body["model_info"] = instanceModelInfo(req.Models)
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	path := "/providers/" + url.PathEscape(providerName) + "/instances/" + url.PathEscape(instanceName)
	return c.do(ctx, http.MethodPut, path, bytes.NewReader(b), "application/json", nil)
}

func (c *HTTPClient) DeleteProviderInstances(ctx context.Context, providerName string, instanceIDs []string) error {
	identifiers := append([]string(nil), instanceIDs...)
	if instances, err := c.ListProviderInstances(ctx, providerName); err == nil {
		identifiers = make([]string, 0, len(instanceIDs))
		for _, identifier := range instanceIDs {
			resolved := identifier
			for _, instance := range instances {
				if instance.ID == identifier || strings.EqualFold(strings.TrimSpace(instance.InstanceName), strings.TrimSpace(identifier)) {
					resolved = instance.ID
					break
				}
			}
			if resolved != "" {
				identifiers = append(identifiers, resolved)
			}
		}
	}
	body, _ := json.Marshal(map[string]interface{}{"instances": identifiers})
	path := "/providers/" + url.PathEscape(providerName) + "/instances"
	return c.do(ctx, http.MethodDelete, path, bytes.NewReader(body), "application/json", nil)
}

func (c *HTTPClient) ListInstanceModels(ctx context.Context, providerName, instanceName string, supported bool) ([]ProviderModel, error) {
	path := "/providers/" + url.PathEscape(providerName) + "/instances/" + url.PathEscape(instanceName) + "/models"
	if supported {
		path += "?supported=true"
	}
	var out []ProviderModel
	if err := c.do(ctx, http.MethodGet, path, nil, "", &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *HTTPClient) AddModelToInstance(ctx context.Context, providerName, instanceName string, model ModelInfo) error {
	modelTypes := model.ModelType
	if len(modelTypes) == 0 {
		modelTypes = []string{"chat"}
	}
	maxTokens := model.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 8192
	}
	body := map[string]interface{}{
		"model_name": model.ModelName,
		"model_type": modelTypes,
		"max_tokens": maxTokens,
	}
	if model.Extra != nil {
		body["extra"] = model.Extra
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	path := "/providers/" + url.PathEscape(providerName) + "/instances/" + url.PathEscape(instanceName) + "/models"
	return c.do(ctx, http.MethodPost, path, bytes.NewReader(b), "application/json", nil)
}

func (c *HTTPClient) UpdateModel(ctx context.Context, providerName, instanceName, modelName string, update ModelUpdate) error {
	body := map[string]interface{}{}
	if update.Status != "" {
		body["status"] = update.Status
	}
	if update.MaxTokens > 0 {
		body["max_tokens"] = update.MaxTokens
	}
	if update.ModelType != nil {
		body["model_type"] = update.ModelType
	}
	if update.Extra != nil {
		body["extra"] = update.Extra
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	path := "/providers/" + url.PathEscape(providerName) + "/instances/" + url.PathEscape(instanceName) + "/models/" + url.PathEscape(modelName)
	return c.do(ctx, http.MethodPatch, path, bytes.NewReader(b), "application/json", nil)
}

func (c *HTTPClient) DeleteModelsFromInstance(ctx context.Context, providerName, instanceName string, modelNames []string) error {
	body, _ := json.Marshal(map[string]interface{}{"model_name": modelNames})
	path := "/providers/" + url.PathEscape(providerName) + "/instances/" + url.PathEscape(instanceName) + "/models"
	return c.do(ctx, http.MethodDelete, path, bytes.NewReader(body), "application/json", nil)
}

func (c *HTTPClient) VerifyConnection(ctx context.Context, providerName, apiKey, baseURL, region string, modelInfo []ModelInfo) (map[string]string, error) {
	body := map[string]interface{}{
		"api_key":  apiKey,
		"base_url": baseURL,
		"region":   region,
	}
	if info := instanceModelInfo(modelInfo); info != nil {
		body["model_info"] = info
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	path := "/providers/" + url.PathEscape(providerName) + "/connection"
	if err := c.do(ctx, http.MethodPost, path, bytes.NewReader(b), "application/json", nil); err != nil {
		return nil, err
	}
	result := map[string]string{}
	for _, mi := range modelInfo {
		result[mi.ModelName] = modelVerifySuccessLabel
	}
	return result, nil
}

// ChatToModelDeadline is how long one long-form answer may take.
//
// The client-wide timeout is tuned for interactive calls (60 s in the test
// deployment). A report section that has to cite six documents routinely needs
// more: on 2026-11-18 the flagship section (`逐条符合性判定`) hit the 60 s client
// timeout on both attempts of two consecutive runs, so the template's key
// section was delivered as "生成失败" and the whole report as "部分章节未生成".
// The retry path was working exactly as designed — the deadline was the defect.
//
// This is a *ceiling*, not a wait: a caller that sets its own context deadline
// still wins, and a fast answer returns as soon as it arrives.
const ChatToModelDeadline = 180 * time.Second

// longFormClient returns an http.Client whose request timeout is at least
// ChatToModelDeadline. The interactive client is shared with every other call,
// so a copy of *http.Client is used — not of HTTPClient: the latter embeds the
// catalog cache, and copying its mutex is both a vet failure and a data race.
func (c *HTTPClient) longFormClient() *http.Client {
	if c.http.Timeout >= ChatToModelDeadline {
		return c.http
	}
	shared := *c.http
	shared.Timeout = ChatToModelDeadline
	return &shared
}

// ChatToModel asks the engine to answer one prompt with one named model, and
// returns the answer text (never a transport envelope).
//
// Why `/chat/completions` and not the per-model management route: RAGFlow
// v1.0.0's provider API has no "chat with this model" endpoint. The route this
// client used to call (`POST /providers/{p}/instances/{i}/models/{m}`) answers
// 404 on the live engine for every suffix tried (`/verify`, `/chat`, …; probed
// on 4.151 on 2026-11-18), and the engine binary registers only ID-based
// management paths under `/providers`. The single route that answers a bare
// prompt is the chat completion endpoint, which accepts `model` in place of
// `chat_id` and replies `{code:0,data:{answer}}` — verified live, same day.
//
// The provider/instance pair is kept in the signature because every caller has
// it and it belongs in the error message, and the model name is sent because a
// later engine version may honour it. On v1.0.0 it does not: the route answers
// the tenant's **default chat model** whatever `model` says, and the answer
// carries no model echo. Probed on 4.151 on 2026-11-24 with a deliberately
// unknown name (`{"model":"does-not-exist-xyz",…}` → 200 + a real answer to
// the prompt, no upstream log line for the ainet instance, one for the
// default's instance). Consequence for callers: "we called model X" is not
// observable here — see doc/304 §4 E125 — so a receipt that reports X describes
// the configuration, not the model that answered.
func (c *HTTPClient) ChatToModel(ctx context.Context, providerName, instanceName, modelName, message string, stream, thinking bool) (string, error) {
	if stream {
		// The streaming form answers raw SSE, which the envelope parser cannot
		// read. Every caller wants one complete answer; refusing is honest,
		// whereas silently downgrading would hand streaming callers frames.
		return "", &Error{Type: ErrorTypeProtocol, Message: "ragflow chat to model: streaming is not supported"}
	}
	body, err := json.Marshal(map[string]interface{}{
		"model":    modelName,
		"messages": []map[string]string{{"role": "user", "content": message}},
		"stream":   false,
		// `thinking` is declared as a **string** on this engine. Sending a JSON
		// bool answers HTTP 200 with an envelope error —
		// `code:400 json: cannot unmarshal bool into Go struct field
		// ChatCompletionsRequest.thinking of type string` — which every caller
		// (and the report writer) saw as a 100% section failure while the
		// transport log said only "200". The value itself is ignored by the
		// engine (probed 2026-11-18: "true", "false" and "bogus" all answer),
		// so sending the declared type is free; doc 44 §6 records the probe.
		"thinking": strconv.FormatBool(thinking),
	})
	if err != nil {
		return "", wrapError("encode ragflow chat request", err)
	}
	var out struct {
		Answer   string `json:"answer"`
		Content  string `json:"content"`
		Message  string `json:"message"`
		Response string `json:"response"`
		Choices  []struct {
			Text    string `json:"text"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	// Long-form answers get the longer ceiling; everything else keeps the
	// configured interactive timeout.
	if err := c.doAndParseWithClient(ctx, c.longFormClient(), http.MethodPost, "/chat/completions", bytes.NewReader(body), "application/json", &out); err != nil {
		return "", wrapError(fmt.Sprintf("chat to model %s via %s/%s", modelName, providerName, instanceName), err)
	}
	text := out.Answer
	for _, candidate := range []string{text, out.Content, out.Message, out.Response} {
		if strings.TrimSpace(candidate) != "" {
			text = candidate
			break
		}
	}
	if strings.TrimSpace(text) == "" {
		for _, choice := range out.Choices {
			if candidate := choice.Message.Content; strings.TrimSpace(candidate) != "" {
				text = candidate
				break
			}
			if candidate := choice.Text; strings.TrimSpace(candidate) != "" {
				text = candidate
				break
			}
		}
	}
	if strings.TrimSpace(text) == "" {
		// An answer envelope with no answer is a protocol break, not an empty
		// section: returning "" would make the writer publish a blank section.
		return "", &Error{Type: ErrorTypeProtocol, Message: "ragflow chat reply carries no answer"}
	}
	return text, nil
}

// truncateResponseLog caps a response body for logs so large list replies or
// chat payloads do not flood the logs.
func truncateResponseLog(b []byte) string {
	const max = 4096
	if len(b) > max {
		return fmt.Sprintf("%s…(%d bytes total)", string(b[:max]), len(b))
	}
	return string(b)
}

// GetChunkImage fetches a referenced chunk's image bytes from RAGFlow.
func (c *HTTPClient) GetChunkImage(ctx context.Context, imageID string) ([]byte, string, error) {
	resp, err := c.doRawRequest(ctx, http.MethodGet,
		"/documents/images/"+url.PathEscape(imageID), nil, "")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return nil, "", NewErrorFromHTTPResponse(resp, b)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", wrapError("read ragflow response", err)
	}
	return data, resp.Header.Get("Content-Type"), nil
}
