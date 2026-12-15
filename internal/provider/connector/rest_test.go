package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// restFixture serves a collection the way a business API does: page-numbered,
// with a nested data array and an updated_at the source owns.
type restFixture struct {
	records []map[string]any
	calls   atomic.Int64
	pageLog []string
}

func (f *restFixture) handler(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"no"}`))
			return
		}
		f.pageLog = append(f.pageLog, r.URL.RawQuery)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if limit <= 0 {
			limit = 10
		}
		if page <= 0 {
			page = 1
		}
		start := (page - 1) * limit
		end := start + limit
		if start > len(f.records) {
			start = len(f.records)
		}
		if end > len(f.records) {
			end = len(f.records)
		}
		body := map[string]any{
			"code": 0,
			"data": map[string]any{"items": f.records[start:end]},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	})
}

func restSpecFor(t *testing.T, baseURL string, extra map[string]any) map[string]any {
	t.Helper()
	spec := map[string]any{
		"base_url":       baseURL,
		"items_path":     "data.items",
		"id_field":       "id",
		"updated_field":  "updated_at",
		"content_fields": "title,body",
		"page_size":      2,
	}
	for k, v := range extra {
		spec[k] = v
	}
	if err := (&RESTProvider{}).ValidateSpec(spec); err != nil {
		t.Fatalf("spec rejected: %v", err)
	}
	return spec
}

func restCollect(t *testing.T, p *RESTProvider, spec map[string]any, cred map[string]string) ([]Entry, []string) {
	t.Helper()
	var all []Entry
	var pages []string
	token := ""
	for i := 0; i < 50; i++ {
		entries, next, err := p.List(context.Background(), spec, cred, token)
		if err != nil {
			t.Fatalf("list page %d: %v", i+1, err)
		}
		all = append(all, entries...)
		pages = append(pages, next)
		if next == "" {
			return all, pages
		}
		token = next
	}
	t.Fatal("list did not terminate")
	return nil, nil
}

func TestRESTPagingAndIdentity(t *testing.T) {
	fx := &restFixture{records: []map[string]any{
		{"id": "A-1", "title": "一", "body": "正文一", "updated_at": "2026-12-01T00:00:00Z"},
		{"id": "A-2", "title": "二", "body": "正文二", "updated_at": "2026-12-02T00:00:00Z"},
		{"id": "A-3", "title": "三", "body": "正文三", "updated_at": "2026-12-03T00:00:00Z"},
	}}
	srv := httptest.NewServer(fx.handler(t))
	defer srv.Close()

	p := &RESTProvider{}
	spec := restSpecFor(t, srv.URL+"/v1/articles", nil)
	if err := p.Test(context.Background(), spec, map[string]string{"token": "s3cret"}); err != nil {
		t.Fatalf("test: %v", err)
	}
	fx.calls.Store(0)

	entries, pages := restCollect(t, p, spec, map[string]string{"token": "s3cret"})
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	// A page size of 2 over 3 records must be two pages then an empty next.
	if len(pages) < 2 || pages[len(pages)-1] != "" {
		t.Fatalf("page tokens = %v, want a terminating empty token", pages)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Key, "rest:") || !strings.HasSuffix(e.Key, ".md") {
			t.Fatalf("key %q must be rest:<id>.md", e.Key)
		}
		if !strings.HasPrefix(e.Revision, "upd:") {
			t.Fatalf("revision %q must come from updated_field", e.Revision)
		}
		if e.Size <= 0 {
			t.Fatalf("entry %s has no size", e.Key)
		}
	}
	if entries[0].Key != "rest:A-1.md" {
		t.Fatalf("key = %q, want rest:A-1.md", entries[0].Key)
	}
	// The second page must not re-request page 1.
	if fx.calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2", fx.calls.Load())
	}
}

func TestRESTRevisionSeesContentWithoutTimestamp(t *testing.T) {
	fx := &restFixture{records: []map[string]any{
		{"id": "1", "title": "旧标题", "body": "正文"},
	}}
	srv := httptest.NewServer(fx.handler(t))
	defer srv.Close()
	spec := restSpecFor(t, srv.URL, map[string]any{"updated_field": ""})
	cred := map[string]string{"token": "s3cret"}

	p := &RESTProvider{}
	first, _, err := p.List(context.Background(), spec, cred, "")
	if err != nil || len(first) != 1 {
		t.Fatalf("first list: %v %d", err, len(first))
	}
	if !strings.HasPrefix(first[0].Revision, "sha:") {
		t.Fatalf("revision %q must be a content hash", first[0].Revision)
	}

	fx.records[0]["title"] = "新标题"
	p2 := &RESTProvider{}
	second, _, err := p2.List(context.Background(), spec, cred, "")
	if err != nil || len(second) != 1 {
		t.Fatalf("second list: %v %d", err, len(second))
	}
	if first[0].Revision == second[0].Revision {
		t.Fatal("a changed record kept its revision: the diff would skip it")
	}
	if first[0].Key != second[0].Key {
		t.Fatalf("key moved from %q to %q; identity must be the business id", first[0].Key, second[0].Key)
	}
}

func TestRESTDownloadUsesTheListing(t *testing.T) {
	fx := &restFixture{records: []map[string]any{
		{"id": "7", "title": "标题", "body": "第一行\n第二行", "updated_at": "2026-12-04T10:00:00Z"},
	}}
	srv := httptest.NewServer(fx.handler(t))
	defer srv.Close()
	p := &RESTProvider{}
	spec := restSpecFor(t, srv.URL, nil)
	cred := map[string]string{"token": "s3cret"}
	entries, _, err := p.List(context.Background(), spec, cred, "")
	if err != nil || len(entries) != 1 {
		t.Fatalf("list: %v %d", err, len(entries))
	}
	content, err := p.Download(context.Background(), spec, cred, entries[0].Key)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	text := string(content)
	for _, want := range []string{"# 7", "## title", "标题", "## body", "第二行"} {
		if !strings.Contains(text, want) {
			t.Fatalf("rendered document missing %q:\n%s", want, text)
		}
	}
	if int64(len(content)) != entries[0].Size {
		t.Fatalf("size %d != rendered %d", entries[0].Size, len(content))
	}
	// Rendering twice must be byte-identical: the engine must not re-parse an
	// unchanged record because a map iteration reordered its sections.
	p2 := &RESTProvider{}
	if _, _, err := p2.List(context.Background(), spec, cred, ""); err != nil {
		t.Fatal(err)
	}
	again, err := p2.Download(context.Background(), spec, cred, entries[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != text {
		t.Fatalf("rendering is not deterministic:\n%s\n---\n%s", text, again)
	}
}

func TestRESTDownloadColdUsesItemURL(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch {
		case r.URL.Path == "/v1/articles":
			_, _ = w.Write([]byte(`{"data":{"items":[{"id":"9","title":"九"}]}}`))
		case r.URL.Path == "/v1/articles/9":
			_, _ = w.Write([]byte(`{"id":"9","title":"九","body":"单条"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	spec := restSpecFor(t, srv.URL+"/v1/articles", map[string]any{
		"item_url": srv.URL + "/v1/articles/{id}",
	})
	cred := map[string]string{"token": "s3cret"}
	// A cold provider (no listing in this instance) can still materialize the
	// record, and the id it fetched is checked against the key.
	p := &RESTProvider{}
	content, err := p.Download(context.Background(), spec, cred, "rest:9.md")
	if err != nil {
		t.Fatalf("cold download: %v", err)
	}
	if !strings.Contains(string(content), "单条") {
		t.Fatalf("cold download rendered %q", content)
	}
	// A key whose id was sanitized cannot be recovered byte-for-byte; fetching a
	// guess and rendering it would publish the wrong row.
	if _, err := p.Download(context.Background(), spec, cred, "rest:a_b-0badf00d.md"); err == nil {
		t.Fatal("a sanitized key must not be turned into a guess")
	}
}

func TestRESTNextTokenContract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		switch cursor {
		case "":
			_, _ = w.Write([]byte(`{"items":[{"id":"1","title":"a"}],"next":"p2"}`))
		case "p2":
			_, _ = w.Write([]byte(`{"items":[{"id":"2","title":"b"}],"next":""}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	spec := map[string]any{
		"base_url":       srv.URL,
		"next_path":      "next",
		"page_size":      5,
		"content_fields": "title",
	}
	if err := (&RESTProvider{}).ValidateSpec(spec); err != nil {
		t.Fatalf("spec: %v", err)
	}
	p := &RESTProvider{}
	entries, pages := restCollect(t, p, spec, nil)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if len(pages) != 2 || pages[1] != "" {
		t.Fatalf("tokens = %v, want one page token then empty", pages)
	}
}

func TestRESTMaxPagesRefusesToTruncate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"id":"1","title":"a"},{"id":"2","title":"b"}]}`))
	}))
	defer srv.Close()
	spec := map[string]any{
		"base_url":       srv.URL,
		"page_size":      2,
		"max_pages":      2,
		"content_fields": "title",
	}
	p := &RESTProvider{}
	entries, next, err := p.List(context.Background(), spec, nil, "")
	if err != nil {
		t.Fatalf("first page should succeed: %v", err)
	}
	if len(entries) != 2 || next == "" {
		t.Fatalf("first page = %d entries, token %q", len(entries), next)
	}
	// The endpoint keeps answering "there are more". At max_pages the scan must
	// refuse rather than report the collection as complete: a complete-looking
	// truncated scan tombstones every row past the ceiling.
	if _, _, err := p.List(context.Background(), spec, nil, next); err == nil {
		t.Fatal("reaching max_pages with data left must fail, not look complete")
	} else if !strings.Contains(err.Error(), "max_pages") {
		t.Fatalf("error should name max_pages: %v", err)
	}
}

func TestRESTUpstreamErrorDoesNotLeakBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"secret":"customer-list"}`))
	}))
	defer srv.Close()
	spec := map[string]any{"base_url": srv.URL, "content_fields": "title"}
	_, _, err := (&RESTProvider{}).List(context.Background(), spec, nil, "")
	if err == nil {
		t.Fatal("a 403 must fail the scan")
	}
	if strings.Contains(err.Error(), "customer-list") {
		t.Fatalf("error leaked the response body: %v", err)
	}
	if !strings.Contains(err.Error(), "403") {
		t.Fatalf("error should name the status: %v", err)
	}
}

// A half-filled custom auth header must refuse before the request, not after a 401.
//
// The drill hit this from the other side: it passed `token` (which this provider sends as
// `Authorization: Bearer ...`) plus a bare `header_name`, and the mock answered 401 — a
// fixture mistake that looked exactly like a platform bug. Naming the missing half is what
// makes that minute cheap.
func TestRESTCustomHeaderNeedsBothHalves(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	spec := map[string]any{"base_url": srv.URL, "content_fields": "title"}
	_, _, err := (&RESTProvider{}).List(context.Background(), spec,
		map[string]string{"header_name": "X-API-Key"}, "")
	if err == nil || !strings.Contains(err.Error(), "header_value") {
		t.Fatalf("a header_name without header_value must refuse and name the missing half: %v", err)
	}
	// The pair as a pair still works, and the value goes out trimmed.
	var seen string
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("X-API-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv2.Close()
	spec2 := map[string]any{"base_url": srv2.URL, "content_fields": "title"}
	if _, _, err := (&RESTProvider{}).List(context.Background(), spec2,
		map[string]string{"header_name": "X-API-Key", "header_value": " k1 "}, ""); err != nil {
		t.Fatalf("a complete header pair must be accepted: %v", err)
	}
	if seen != "k1" {
		t.Fatalf("custom header value = %q, want k1", seen)
	}
}

func TestRESTSpecValidation(t *testing.T) {
	cases := []struct {
		name string
		spec map[string]any
		want string
	}{
		{"no base", map[string]any{}, "base_url"},
		{"relative base", map[string]any{"base_url": "/v1/x"}, "http"},
		{"bad page size", map[string]any{"base_url": "http://x.example", "page_size": "0"}, "page_size"},
		{"item url without placeholder", map[string]any{"base_url": "http://x.example", "item_url": "http://x.example/1"}, "{id}"},
		{"max pages over ceiling", map[string]any{"base_url": "http://x.example", "max_pages": 999999}, "max_pages"},
		{"negative interval", map[string]any{"base_url": "http://x.example", "min_interval_ms": -1}, "min_interval_ms"},
		{"interval over ceiling", map[string]any{"base_url": "http://x.example", "min_interval_ms": 60001}, "min_interval_ms"},
		{"exclude with explicit content", map[string]any{"base_url": "http://x.example", "content_fields": "title", "exclude_fields": "memo"}, "exclude_fields"},
	}
	for _, c := range cases {
		err := (&RESTProvider{}).ValidateSpec(c.spec)
		if err == nil {
			t.Fatalf("%s: expected a rejection", c.name)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: error %q does not mention %q", c.name, err, c.want)
		}
	}
	// The comma-string form the wizard sends must be accepted as a list.
	ok := map[string]any{"base_url": "http://x.example", "content_fields": "title, body ,"}
	rs, err := parseRESTSpec(ok)
	if err != nil {
		t.Fatalf("comma list rejected: %v", err)
	}
	if fmt.Sprint(rs.Content) != "[title body]" {
		t.Fatalf("content = %v", rs.Content)
	}
	if rs.IDField != "id" || rs.PageParam != "page" || rs.PageSize != restDefaultPageSize {
		t.Fatalf("defaults not applied: %+v", rs)
	}
}

func TestRESTExcludeFieldsDropsThemFromTheDocument(t *testing.T) {
	fx := &restFixture{records: []map[string]any{
		{"id": "A-1", "title": "一", "body": "正文", "internal_memo": "只有内部看", "updated_at": "2026-12-01T00:00:00Z"},
	}}
	srv := httptest.NewServer(fx.handler(t))
	defer srv.Close()

	p := &RESTProvider{}
	spec := restSpecFor(t, srv.URL+"/v1/articles", map[string]any{"content_fields": nil, "exclude_fields": "internal_memo"})
	entries, _, err := p.List(context.Background(), spec, map[string]string{"token": "s3cret"}, "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	body, err := p.Download(context.Background(), spec, map[string]string{"token": "s3cret"}, entries[0].Key)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	text := string(body)
	if strings.Contains(text, "internal_memo") || strings.Contains(text, "只有内部看") {
		t.Fatalf("excluded field leaked into the document:\n%s", text)
	}
	// Everything not excluded is still there: exclusion must not become a
	// whitelist by accident.
	if !strings.Contains(text, "正文") || !strings.Contains(text, "title") {
		t.Fatalf("exclusion dropped a field it was not asked to drop:\n%s", text)
	}
}

func TestRESTMinIntervalIsEnforcedAndCounted(t *testing.T) {
	fx := &restFixture{records: []map[string]any{
		{"id": "A-1"}, {"id": "A-2"}, {"id": "A-3"},
	}}
	srv := httptest.NewServer(fx.handler(t))
	defer srv.Close()

	p := &RESTProvider{}
	spec := restSpecFor(t, srv.URL+"/v1/articles", map[string]any{"page_size": 2, "min_interval_ms": 120})
	started := time.Now()
	entries, _ := restCollect(t, p, spec, map[string]string{"token": "s3cret"})
	elapsed := time.Since(started)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	// Two calls means one enforced gap of at least 120ms.
	if elapsed < 100*time.Millisecond {
		t.Fatalf("two paged calls under a 120ms floor took %v", elapsed)
	}
	st := p.ScanStats()
	if st.Pages != 2 || st.Requests != 2 || st.Rows != 3 {
		t.Fatalf("scan accounting = %+v, want 2 pages / 2 requests / 3 rows", st)
	}
	if st.ThrottleMillis < 90 {
		t.Fatalf("throttle_ms = %d, want the deliberate wait to be reported", st.ThrottleMillis)
	}
}

func TestRESTMinIntervalIsBoundedByContext(t *testing.T) {
	fx := &restFixture{records: []map[string]any{{"id": "A-1"}, {"id": "A-2"}}}
	srv := httptest.NewServer(fx.handler(t))
	defer srv.Close()

	p := &RESTProvider{}
	spec := restSpecFor(t, srv.URL+"/v1/articles", map[string]any{"page_size": 1, "min_interval_ms": 5000})
	_, next, err := p.List(context.Background(), spec, map[string]string{"token": "s3cret"}, "")
	if err != nil || next == "" {
		t.Fatalf("first page: next=%q err=%v", next, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	if _, _, err := p.List(ctx, spec, map[string]string{"token": "s3cret"}, next); err == nil {
		t.Fatal("a cancelled scan waited out its rate limit and succeeded")
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if took := time.Since(started); took > time.Second {
		t.Fatalf("cancellation took %v: the interval sleep is not interruptible", took)
	}
}

// doc/411 T11: the drill fixture only ever exercised page-number paging, so the
// cursor half of the REST provider had exactly one test — the default parameter
// name. A source that pages by `?after=<id>` is the common case for a business
// API, and `token_param` was parsed but never offered in the provider metadata.
func TestRESTCursorParamIsConfigurable(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		switch r.URL.Query().Get("after") {
		case "":
			_, _ = w.Write([]byte(`{"items":[{"id":"1","title":"a"}],"next":"a2"}`))
		case "a2":
			_, _ = w.Write([]byte(`{"items":[{"id":"2","title":"b"}],"next":""}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	spec := map[string]any{
		"base_url":       srv.URL,
		"next_path":      "next",
		"token_param":    "after",
		"page_size":      5,
		"content_fields": "title",
	}
	p := &RESTProvider{}
	entries, pages := restCollect(t, p, spec, nil)
	if len(entries) != 2 || len(pages) != 2 || pages[1] != "" {
		t.Fatalf("entries=%d tokens=%v, want 2 entries and one page token", len(entries), pages)
	}
	// The cursor goes out under the configured name, and the page parameters of
	// the other mode stay out of the request: sending `page=2&cursor=` to a
	// cursor API asks a question it never agreed to answer.
	if len(queries) != 2 {
		t.Fatalf("requests = %d, want 2: %v", len(queries), queries)
	}
	if strings.Contains(queries[0], "after=") || !strings.Contains(queries[0], "limit=5") {
		t.Fatalf("first request = %q, want limit only", queries[0])
	}
	if !strings.Contains(queries[1], "after=a2") {
		t.Fatalf("second request = %q, want after=a2", queries[1])
	}
	for _, q := range queries {
		if strings.Contains(q, "page=") || strings.Contains(q, "cursor=") {
			t.Fatalf("request %q carries a parameter from the other paging mode", q)
		}
	}
}

// The mode is chosen by `next_path`, not by `token_param`: a spec that names a
// cursor parameter but declares no next-token path is still a page-numbered
// collection. Pinning this stops a half-flipped spec from silently paging by a
// parameter the source ignores — which would re-read page 1 forever.
func TestRESTTokenParamAloneKeepsPagePaging(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Query().Get("page") == "1" {
			_, _ = w.Write([]byte(`{"items":[{"id":"1","title":"a"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	spec := map[string]any{
		"base_url":       srv.URL,
		"token_param":    "after",
		"page_size":      1,
		"next_path":      "",
		"id_field":       "id",
		"content_fields": "title",
	}
	entries, _ := restCollect(t, &RESTProvider{}, spec, nil)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	if len(queries) < 2 || !strings.Contains(queries[1], "page=2") {
		t.Fatalf("queries = %v, want a second page request with page=2", queries)
	}
	for _, q := range queries {
		if strings.Contains(q, "after=") {
			t.Fatalf("request %q sent the cursor parameter while page paging", q)
		}
	}
}

// A source that keeps handing back the same cursor is a broken endpoint, but the
// scan has to stop rather than spin: `max_pages` is the ceiling that turns the
// loop into an error the run detail can show. The check existed and was never
// exercised — a regression here is an unstoppable scan, not a slow one.
func TestRESTRepeatedTokenStopsAtMaxPages(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"items":[{"id":"1","title":"a"}],"next":"stuck"}`))
	}))
	defer srv.Close()

	spec := map[string]any{
		"base_url":       srv.URL,
		"next_path":      "next",
		"page_size":      1,
		"max_pages":      3,
		"content_fields": "title",
	}
	token := ""
	var err error
	for i := 0; i < 10; i++ {
		var next string
		if _, next, err = (&RESTProvider{}).List(context.Background(), spec, nil, token); err != nil {
			break
		}
		token = next
	}
	if err == nil || !strings.Contains(err.Error(), "max_pages=3") {
		t.Fatalf("err = %v, want the max_pages ceiling", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("requests = %d, want 3 (one per allowed page, then stop)", got)
	}
}

// The panel is generated from the metadata, so a spec key the scan honours but
// the metadata omits is unreachable from the UI (doc/411 T11).
func TestRESTMetaOffersCursorPaging(t *testing.T) {
	meta, ok := NewRegistry().MetaFor("rest_json")
	if !ok {
		t.Fatal("no meta for rest_json")
	}
	seen := map[string]bool{}
	for _, f := range meta.SpecFields {
		seen[f.Key] = true
	}
	for _, key := range []string{"next_path", "token_param"} {
		if !seen[key] {
			t.Fatalf("rest_json metadata does not offer %q: %v", key, seen)
		}
	}
}
