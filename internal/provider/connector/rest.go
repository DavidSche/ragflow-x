package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RESTProvider scans a JSON collection endpoint (doc/306 §6.2.2, P2b). It is a
// full-enumeration source: every run lists the collection with a bounded page
// count and the runtime's cursor diff decides what actually changed, so a REST
// source never needs a `since` watermark to stay correct (doc/306 §6.2.2 allows
// either, and refuses an unbounded pull — MaxPages is that refusal).
//
// Identity is the business id field, not the position in the page: a shifted
// page window must not look like a delete-plus-add. Revision is either the
// source's own `updated_at`/ETag-ish value or a content hash of the record, so
// an upstream that mutates a field without touching a timestamp is still seen.
type RESTProvider struct {
	once   sync.Once
	client *http.Client

	// cache keeps the rendered record of the current listing so Download does
	// not re-fetch an object the scan just saw.
	cache renderedCache

	// paceMu guards lastReq; stMu guards st. They are separate because the pace
	// decision and the accounting should not queue behind each other.
	paceMu  sync.Mutex
	lastReq time.Time
	stMu    sync.Mutex
	st      ScanStats
}

const (
	// restDefaultPageSize is the page size used when the spec does not say.
	restDefaultPageSize = 100
	// restDefaultMaxPages bounds one scan so a hostile/looping endpoint cannot
	// become an unbounded pull (doc/306 §6.2.2).
	restDefaultMaxPages = 200
	// restCacheMaxBytes bounds the rendered-content cache of one provider
	// instance (one sync run).
	restCacheMaxBytes = 32 << 20
	// restMaxBodyBytes bounds a single response read.
	restMaxBodyBytes = 32 << 20
	// restMaxPagesCeiling is the hard ceiling for the spec's max_pages.
	restMaxPagesCeiling = 5000
	// restScanTimeout bounds one HTTP request of the scan.
	restScanTimeout = 60 * time.Second
	// restMaxIntervalMS is the ceiling for the spec's min_interval_ms. It exists
	// so a typo of 60000 vs 600000 cannot silently turn one sync into an hour of
	// sleeping; a source that truly needs slower polling should be polled less
	// often, not paced inside a 30-minute run.
	restMaxIntervalMS = 60000
)

func (p *RESTProvider) Type() string { return "rest_json" }

func (p *RESTProvider) httpClient() *http.Client {
	p.once.Do(func() {
		p.client = newConnectorHTTPClient(restScanTimeout)
		p.cache.max = restCacheMaxBytes
	})
	return p.client
}

type restSpec struct {
	BaseURL      string
	ItemsPath    string
	IDField      string
	UpdatedField string
	Content      []string
	Metadata     []string
	Exclude      []string
	PageParam    string
	PageSizeParm string
	PageSize     int
	NextPath     string
	TokenParam   string
	ItemURL      string
	MaxPages     int
	// MinIntervalMS paces consecutive requests of one run (doc/408 §7「P2b 限流」).
	// It is enforced per provider instance, which is one run, so two runs of the
	// same connector can still overlap: the limit protects the source from our
	// paging loop, not from our scheduler.
	MinIntervalMS int
}

func (p *RESTProvider) ValidateSpec(spec map[string]any) error {
	_, err := parseRESTSpec(spec)
	return err
}

func parseRESTSpec(spec map[string]any) (restSpec, error) {
	out := restSpec{
		BaseURL:      strings.TrimSpace(specString(spec, "base_url")),
		ItemsPath:    strings.TrimSpace(specString(spec, "items_path")),
		IDField:      strings.TrimSpace(specString(spec, "id_field")),
		UpdatedField: strings.TrimSpace(specString(spec, "updated_field")),
		Content:      specList(spec, "content_fields"),
		Metadata:     specList(spec, "metadata_fields"),
		Exclude:      specList(spec, "exclude_fields"),
		PageParam:    strings.TrimSpace(specString(spec, "page_param")),
		PageSizeParm: strings.TrimSpace(specString(spec, "page_size_param")),
		NextPath:     strings.TrimSpace(specString(spec, "next_path")),
		TokenParam:   strings.TrimSpace(specString(spec, "token_param")),
		ItemURL:      strings.TrimSpace(specString(spec, "item_url")),
	}
	if out.BaseURL == "" {
		return out, errors.New("base_url is required")
	}
	u, err := url.Parse(out.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return out, errors.New("base_url must be an absolute http(s) URL")
	}
	if out.IDField == "" {
		out.IDField = "id"
	}
	if out.PageParam == "" {
		out.PageParam = "page"
	}
	if out.PageSizeParm == "" {
		out.PageSizeParm = "limit"
	}
	if out.TokenParam == "" {
		out.TokenParam = "cursor"
	}
	size, err := specInt(spec, "page_size", restDefaultPageSize)
	if err != nil {
		return out, err
	}
	if size < 1 || size > 1000 {
		return out, fmt.Errorf("page_size must be between 1 and 1000, got %d", size)
	}
	out.PageSize = size
	pages, err := specInt(spec, "max_pages", restDefaultMaxPages)
	if err != nil {
		return out, err
	}
	if pages < 1 || pages > restMaxPagesCeiling {
		return out, fmt.Errorf("max_pages must be between 1 and %d, got %d", restMaxPagesCeiling, pages)
	}
	out.MaxPages = pages
	interval, err := specInt(spec, "min_interval_ms", 0)
	if err != nil {
		return out, err
	}
	if interval < 0 || interval > restMaxIntervalMS {
		return out, fmt.Errorf("min_interval_ms must be between 0 and %d, got %d", restMaxIntervalMS, interval)
	}
	out.MinIntervalMS = interval
	// The exclusion set is the subtraction half of "no content fields": it has
	// nothing to subtract from when the list is explicit, so saying both is a
	// spec that cannot be read the way its author read it. `specList` already
	// trims and drops empties.
	if len(out.Exclude) > 0 && len(out.Content) > 0 {
		return out, errors.New("exclude_fields only applies when content_fields is empty (all fields)")
	}
	if out.NextPath != "" && out.NextPath == out.PageParam {
		return out, errors.New("next_path must point at a response field, not the request page parameter")
	}
	if out.ItemURL != "" && !strings.Contains(out.ItemURL, "{id}") {
		return out, errors.New(`item_url must contain the {id} placeholder`)
	}
	return out, nil
}

// Test is one page of the real scan. An empty collection is a valid source, so
// success means "the URL, the credential and the array path all decoded" rather
// than "there was data" — but it is the real request, not a reachability ping.
func (p *RESTProvider) Test(ctx context.Context, spec map[string]any, cred map[string]string) error {
	_, _, err := p.List(ctx, spec, cred, "")
	return err
}

func (p *RESTProvider) List(ctx context.Context, spec map[string]any, cred map[string]string, token string) ([]Entry, string, error) {
	rs, err := parseRESTSpec(spec)
	if err != nil {
		return nil, "", err
	}
	st := restCursor{}
	if strings.TrimSpace(token) != "" {
		if err := json.Unmarshal([]byte(token), &st); err != nil {
			return nil, "", fmt.Errorf("invalid rest cursor: %w", err)
		}
	}
	if st.Page <= 0 {
		st.Page = 1
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}

	body, err := p.fetchPage(ctx, rs, cred, st)
	if err != nil {
		return nil, "", err
	}
	items, err := restExtractItems(body, rs.ItemsPath)
	if err != nil {
		return nil, "", err
	}
	entries := make([]Entry, 0, len(items))
	for _, item := range items {
		e, content, rerr := restEntry(rs, item)
		if rerr != nil {
			return nil, "", rerr
		}
		p.cache.remember(e.Key, content)
		entries = append(entries, e)
	}
	p.notePage(len(entries))

	// The next page is only reported when the ceiling allows it. Reaching the
	// ceiling with more data left is an error, not a silent truncation: a
	// truncated scan would tombstone every record the scan did not see.
	nextPage := st.Page + 1
	nextTok := ""
	more := false
	if rs.NextPath != "" {
		if raw, ok := jsonPathLookup(body, rs.NextPath); ok {
			nextTok = restScalarString(raw)
			more = nextTok != ""
		}
	} else if len(items) >= rs.PageSize {
		more = true
	}
	if more && nextPage > rs.MaxPages {
		return nil, "", fmt.Errorf("max_pages=%d reached before the collection ended; raise max_pages or narrow the endpoint", rs.MaxPages)
	}
	next := ""
	if more {
		next = mustJSON(restCursor{Page: nextPage, Tok: nextTok})
	}
	return entries, next, nil
}

func (p *RESTProvider) Download(ctx context.Context, spec map[string]any, cred map[string]string, key string) ([]byte, error) {
	if cached, ok := p.cache.get(key); ok {
		return cached, nil
	}
	rs, err := parseRESTSpec(spec)
	if err != nil {
		return nil, err
	}
	if rs.ItemURL == "" {
		return nil, fmt.Errorf("rest object %q was not in the current listing and item_url is not configured", key)
	}
	id := restIDFromKey(key)
	target := strings.ReplaceAll(rs.ItemURL, "{id}", url.PathEscape(id))
	body, err := p.get(ctx, rs, cred, target)
	if err != nil {
		return nil, err
	}
	obj := body
	if rs.ItemsPath != "" {
		if v, found := jsonPathLookup(body, rs.ItemsPath); found {
			obj = v
		}
	}
	m, ok := obj.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("item_url response for %q is not a single object", id)
	}
	// Prove it is the record the key names: a sanitized id cannot be recovered
	// from the key, so a mismatch is reported instead of rendering the wrong row.
	if gotID, found := jsonPathLookup(m, rs.IDField); found && sourceDocKey(rs.TypePrefix(), restScalarString(gotID)) == key {
		_, content, rerr := restEntry(rs, m)
		if rerr != nil {
			return nil, rerr
		}
		return content, nil
	}
	return nil, fmt.Errorf("item_url response does not match key %q (id %q needs a safe id or a listing scan)", key, restScalarString(mustLookup(m, rs.IDField)))
}

// fetchPage issues one listing request. Both the page-number contract and the
// next-token contract are expressed through the same two parameters so a source
// only needs to declare which one it speaks.
func (p *RESTProvider) fetchPage(ctx context.Context, rs restSpec, cred map[string]string, st restCursor) (any, error) {
	u, err := url.Parse(rs.BaseURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if rs.NextPath != "" {
		if st.Tok != "" {
			q.Set(rs.TokenParam, st.Tok)
		}
	} else {
		q.Set(rs.PageParam, strconv.Itoa(st.Page))
	}
	q.Set(rs.PageSizeParm, strconv.Itoa(rs.PageSize))
	u.RawQuery = q.Encode()
	return p.get(ctx, rs, cred, u.String())
}

func (p *RESTProvider) get(ctx context.Context, rs restSpec, cred map[string]string, target string) (any, error) {
	if err := p.pace(ctx, time.Duration(rs.MinIntervalMS)*time.Millisecond); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if tok := strings.TrimSpace(cred["token"]); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	// The custom header is a pair. Sending `X-API-Key: ` (empty) because only the name
	// was filled in produces an upstream 401 that reads as "the platform sent nothing",
	// which is the wrong sentence to debug from: the credential is half-configured and
	// the scan should say so before it spends a request.
	if name := strings.TrimSpace(cred["header_name"]); name != "" {
		value := strings.TrimSpace(cred["header_value"])
		if value == "" {
			return nil, fmt.Errorf("credential header_name is set to %q but header_value is empty", name)
		}
		req.Header.Set(name, value)
	}
	respStart := time.Now()
	resp, err := p.httpClient().Do(req)
	if err != nil {
		p.noteRequest(time.Since(respStart))
		return nil, err
	}
	defer func() { p.noteRequest(time.Since(respStart)) }()
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, restMaxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > restMaxBodyBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes", restMaxBodyBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Never echo the body: a misconfigured endpoint can answer with a page
		// of someone else's data, and this string ends up in run history.
		return nil, fmt.Errorf("upstream answered HTTP %d for %s", resp.StatusCode, redactURL(target))
	}
	var out any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("upstream body is not JSON: %w", err)
	}
	return out, nil
}

// restEntry turns one collection item into a scan entry plus its rendered
// document, so the same normalization feeds identity, size and content.
func restEntry(rs restSpec, item map[string]any) (Entry, []byte, error) {
	rawID, ok := jsonPathLookup(item, rs.IDField)
	if !ok {
		return Entry{}, nil, fmt.Errorf("record is missing the id field %q", rs.IDField)
	}
	id := restScalarString(rawID)
	if id == "" {
		return Entry{}, nil, fmt.Errorf("record has an empty id field %q", rs.IDField)
	}
	rev, mtime := restRevision(rs, item)
	content := restRender(rs, id, item)
	key := sourceDocKey(rs.TypePrefix(), id)
	return Entry{
		Key:      key,
		Size:     int64(len(content)),
		MTime:    mtime,
		Revision: rev,
		Kind:     "record",
	}, content, nil
}

func (rs restSpec) TypePrefix() string { return "rest" }

// restRevision prefers the source's own change marker over a content hash: a
// timestamp survives a field-reordering or a re-serialization change that would
// otherwise look like a content edit.
func restRevision(rs restSpec, item map[string]any) (string, time.Time) {
	if rs.UpdatedField != "" {
		if v, ok := jsonPathLookup(item, rs.UpdatedField); ok {
			if s := restScalarString(v); s != "" {
				if t, err := time.Parse(time.RFC3339, s); err == nil {
					return "upd:" + t.UTC().Format(time.RFC3339Nano), t.UTC()
				}
				if t, err := time.Parse("2006-01-02 15:04:05", s); err == nil {
					return "upd:" + t.UTC().Format(time.RFC3339Nano), t.UTC()
				}
				return "upd:" + s, time.Time{}
			}
		}
	}
	sum := sha256.Sum256(canonicalJSONBytes(item))
	return "sha:" + hex.EncodeToString(sum[:16]), time.Time{}
}

// restRender writes the typed record as deterministic Markdown. Field order is
// the configured order (or sorted field names), so an unchanged record always
// renders to the same bytes — the engine then sees no spurious re-parse.
func restRender(rs restSpec, id string, item map[string]any) []byte {
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(id)
	b.WriteString("\n\n- source: ")
	b.WriteString(rs.TypePrefix())
	b.WriteString(":")
	b.WriteString(rs.BaseURL)
	b.WriteString("\n- id: ")
	b.WriteString(id)
	if rs.UpdatedField != "" {
		if v, ok := jsonPathLookup(item, rs.UpdatedField); ok {
			b.WriteString("\n- ")
			b.WriteString(rs.UpdatedField)
			b.WriteString(": ")
			b.WriteString(restScalarString(v))
		}
	}
	for _, f := range rs.Metadata {
		if v, ok := jsonPathLookup(item, f); ok {
			b.WriteString("\n- ")
			b.WriteString(f)
			b.WriteString(": ")
			b.WriteString(restValueString(v))
		}
	}
	b.WriteString("\n")
	fields := rs.Content
	if len(fields) == 0 {
		fields = make([]string, 0, len(item))
		for k := range item {
			if k == rs.IDField || k == rs.UpdatedField || containsString(rs.Metadata, k) || containsString(rs.Exclude, k) {
				continue
			}
			fields = append(fields, k)
		}
		sort.Strings(fields)
	}
	for _, f := range fields {
		v, ok := jsonPathLookup(item, f)
		if !ok {
			continue
		}
		b.WriteString("\n## ")
		b.WriteString(f)
		b.WriteString("\n\n")
		b.WriteString(restValueString(v))
		b.WriteString("\n")
	}
	return []byte(b.String())
}

// restValueString renders one JSON value in a way that round-trips: scalars as
// their text form, containers as stable pretty JSON (sorted keys).
func restValueString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case map[string]any, []any:
		b, err := canonicalJSONIndent(t)
		if err != nil {
			return fmt.Sprint(t)
		}
		return strings.TrimRight(string(b), "\n")
	default:
		return fmt.Sprint(t)
	}
}

func restScalarString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case json.Number:
		return t.String()
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	default:
		return ""
	}
}

// restExtractItems finds the collection array. An empty path accepts either a
// bare array or an object holding exactly one array field, because "the JSON
// endpoint" is written both ways in practice.
func restExtractItems(body any, path string) ([]map[string]any, error) {
	raw := body
	if path != "" {
		v, ok := jsonPathLookup(body, path)
		if !ok {
			return nil, fmt.Errorf("response has no %q", path)
		}
		raw = v
	}
	arr, ok := raw.([]any)
	if !ok {
		if m, isObj := raw.(map[string]any); isObj && path == "" {
			var only []any
			for _, v := range m {
				if a, isArr := v.([]any); isArr {
					if only != nil {
						return nil, errors.New("response has more than one array field; set items_path")
					}
					only = a
				}
			}
			if only == nil {
				return nil, errors.New("response is an object with no array field; set items_path")
			}
			arr = only
		} else {
			return nil, fmt.Errorf("response at %q is not an array", path)
		}
	}
	out := make([]map[string]any, 0, len(arr))
	for i, v := range arr {
		m, isObj := v.(map[string]any)
		if !isObj {
			return nil, fmt.Errorf("item %d is not a JSON object", i)
		}
		out = append(out, m)
	}
	return out, nil
}

// restCursor is the opaque pagination token of one REST scan.
type restCursor struct {
	Page int    `json:"page"`
	Tok  string `json:"tok,omitempty"`
}

// sourceDocKey turns a provider-side record id into a document key that is
// stable, unique and carries a Markdown extension (the engine picks its parser
// from the name). Ids that are already filename-safe are used as-is; anything
// else is sanitized and given a short hash of the original id so two different
// ids can never collapse into one key (and thus one ledger identity).
func sourceDocKey(prefix, id string) string {
	safe := sanitizeKeySegment(id)
	if safe == id {
		return prefix + ":" + id + ".md"
	}
	sum := sha256.Sum256([]byte(id))
	return prefix + ":" + safe + "-" + hex.EncodeToString(sum[:4]) + ".md"
}

func sanitizeKeySegment(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		// Path separators would move the object out of its flat namespace, and
		// the rest are the characters a document name cannot carry everywhere.
		// Everything printable stays: `id=10086` and `code=A-7` are readable keys.
		case r == '/', r == '\\', r == ':', r == '*', r == '?', r == '"', r == '<', r == '>', r == '|':
			b.WriteRune('_')
		case r < 0x20, r == 0x7f:
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "item"
	}
	if len(out) > 160 {
		out = out[:160]
	}
	return out
}

// restIDFromKey recovers the record id from a key produced by sourceDocKey.
// Only ids that needed no sanitizing survive the round trip; Download verifies
// the fetched record against the key and refuses on a mismatch.
func restIDFromKey(key string) string {
	base := key
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	base = strings.TrimSuffix(base, ".md")
	if i := strings.LastIndex(base, ":"); i >= 0 {
		base = base[i+1:]
	}
	return base
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// jsonPathLookup walks a dot path ("data.items", "id") through decoded JSON.
// A path of "" returns the value itself.
func jsonPathLookup(root any, path string) (any, bool) {
	if path == "" {
		return root, true
	}
	cur := root
	for _, seg := range strings.Split(path, ".") {
		switch t := cur.(type) {
		case map[string]any:
			v, ok := t[seg]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(t) {
				return nil, false
			}
			cur = t[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

// canonicalJSONBytes marshals decoded JSON with sorted object keys and numbers
// kept as written, so a hashed fingerprint is stable across decoders.
func canonicalJSONBytes(v any) []byte {
	b, err := canonicalJSONIndent(v)
	if err != nil {
		return []byte(fmt.Sprint(v))
	}
	return b
}

func canonicalJSONIndent(v any) ([]byte, error) {
	norm := normalizeJSONNumbers(v)
	return json.MarshalIndent(norm, "", "  ")
}

func normalizeJSONNumbers(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = normalizeJSONNumbers(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = normalizeJSONNumbers(val)
		}
		return out
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return json.Number(strconv.FormatInt(i, 10))
		}
		if f, err := t.Float64(); err == nil {
			return json.Number(strconv.FormatFloat(f, 'g', -1, 64))
		}
		return t.String()
	default:
		return v
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// specString reads a string-ish spec value; []any and []string fold to their
// comma-joined form so a list field can also be edited as one text input.
func specString(spec map[string]any, key string) string {
	v, ok := spec[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case bool:
		return strconv.FormatBool(t)
	default:
		return ""
	}
}

// specList reads a list-ish spec value: a real list, or a comma-separated text
// field (the wizard renders one text input per FieldSpec).
func specList(spec map[string]any, key string) []string {
	v, ok := spec[key]
	if !ok || v == nil {
		return nil
	}
	var raw []string
	switch t := v.(type) {
	case []string:
		raw = t
	case []any:
		for _, item := range t {
			raw = append(raw, fmt.Sprint(item))
		}
	case string:
		raw = strings.Split(t, ",")
	default:
		raw = []string{fmt.Sprint(v)}
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func specInt(spec map[string]any, key string, def int) (int, error) {
	raw := strings.TrimSpace(specString(spec, key))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	return n, nil
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// pace enforces the spec's minimum gap between two requests of one run. It
// measures start-to-start, so a slow response already counts toward the gap and
// a fast one is the only case that sleeps. Cancellation is checked inside the
// wait: a sync that is being stopped must not finish its sleep first.
func (p *RESTProvider) pace(ctx context.Context, every time.Duration) error {
	if every <= 0 {
		return nil
	}
	p.paceMu.Lock()
	last := p.lastReq
	p.paceMu.Unlock()
	if !last.IsZero() {
		if wait := every - time.Since(last); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
			p.stMu.Lock()
			p.st.ThrottleMillis += wait.Milliseconds()
			p.stMu.Unlock()
		}
	}
	p.paceMu.Lock()
	p.lastReq = time.Now()
	p.paceMu.Unlock()
	return nil
}

// noteRequest / notePage / ScanStats are the run's accounting. Requests counts
// HTTP round trips (a listing plus any item_url fetch), pages counts List calls:
// the two differ exactly when a record is fetched individually.
func (p *RESTProvider) noteRequest(took time.Duration) {
	p.stMu.Lock()
	p.st.Requests++
	p.st.QueryMillis += took.Milliseconds()
	p.stMu.Unlock()
}

func (p *RESTProvider) notePage(n int) {
	p.stMu.Lock()
	p.st.Pages++
	p.st.Rows += n
	p.stMu.Unlock()
}

// ScanStats implements ScanStatsReporter.
func (p *RESTProvider) ScanStats() ScanStats {
	p.stMu.Lock()
	defer p.stMu.Unlock()
	return p.st
}

func mustLookup(m map[string]any, path string) any {
	if v, ok := jsonPathLookup(m, path); ok {
		return v
	}
	return nil
}
