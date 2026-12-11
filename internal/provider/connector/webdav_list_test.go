package connector

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// davLabServer is a minimal read-only DAV endpoint whose multistatus answers put
// the children BEFORE the collection itself. RFC 4918 does not order the
// responses, so a client that assumes "the first href is the collection" works
// against one server and silently returns zero objects against the next.
func davLabServer(t *testing.T, order string) *httptest.Server {
	t.Helper()
	self := `<D:response><D:href>/</D:href><D:propstat><D:prop>` +
		`<D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>`
	archive := `<D:response><D:href>/archive/</D:href><D:propstat><D:prop>` +
		`<D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>`
	policy := `<D:response><D:href>/policies/</D:href><D:propstat><D:prop>` +
		`<D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>`
	doc := `<D:response><D:href>/01-restricted-space.md</D:href><D:propstat><D:prop>` +
		`<D:resourcetype/><D:getetag>"r1"</D:getetag><D:getcontentlength>429</D:getcontentlength>` +
		`<D:getlastmodified>Thu, 11 Dec 2026 10:29:40 GMT</D:getlastmodified></D:prop></D:propstat></D:response>`

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		var parts []string
		switch strings.TrimSuffix(r.URL.Path, "/") {
		case "": // the root
			if order == "children-first" {
				parts = []string{archive, doc, policy, self}
			} else {
				parts = []string{self, archive, doc, policy}
			}
		case "/archive":
			parts = []string{
				`<D:response><D:href>/archive/README.md</D:href><D:propstat><D:prop><D:resourcetype/>` +
					`<D:getetag>"r2"</D:getetag><D:getcontentlength>52</D:getcontentlength></D:prop></D:propstat></D:response>`,
				`<D:response><D:href>/archive/</D:href><D:propstat><D:prop>` +
					`<D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>`,
			}
		case "/policies":
			parts = []string{
				`<D:response><D:href>/policies/02-hot-work.md</D:href><D:propstat><D:prop><D:resourcetype/>` +
					`<D:getetag>"r3"</D:getetag><D:getcontentlength>411</D:getcontentlength></D:prop></D:propstat></D:response>`,
				`<D:response><D:href>/policies/</D:href><D:propstat><D:prop>` +
					`<D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>`,
			}
		}
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="utf-8"?>`+
			`<D:multistatus xmlns:D="DAV:">`+strings.Join(parts, "")+`</D:multistatus>`)
	}))
}

// TestWebDAVListReadsAFoldedTreeWhoseSelfEntryComesLast is the regression for the
// silent zero: with the collection's own href ("/") delivered after its children,
// the root's children were dropped and a DAV server holding three documents read
// as an empty source — no error, just "0 objects", which looks like an answer.
func TestWebDAVListReadsAFoldedTreeWhoseSelfEntryComesLast(t *testing.T) {
	for _, order := range []string{"self-first", "children-first"} {
		t.Run(order, func(t *testing.T) {
			srv := davLabServer(t, order)
			defer srv.Close()

			p := &WebDAVProvider{}
			spec := map[string]any{"base_url": srv.URL, "path": "/"}
			cred := map[string]string{"username": "rgx", "password": "rgx-dav-pw"}

			var keys []string
			token := ""
			for page := 0; page < 20; page++ {
				entries, next, err := p.List(context.Background(), spec, cred, token)
				if err != nil {
					t.Fatalf("List: %v", err)
				}
				for _, e := range entries {
					keys = append(keys, e.Key)
				}
				if next == "" {
					break
				}
				token = next
			}

			want := []string{"01-restricted-space.md", "archive/README.md", "policies/02-hot-work.md"}
			if strings.Join(keys, ",") != strings.Join(want, ",") {
				t.Fatalf("keys = %v, want %v", keys, want)
			}
		})
	}
}

// TestWebDAVListStartsAtTheConfiguredFolder checks the other half of the same
// contract: when the operator points the connector at a subfolder, keys are
// relative to that folder and its parent's files are not swept in.
func TestWebDAVListStartsAtTheConfiguredFolder(t *testing.T) {
	srv := davLabServer(t, "children-first")
	defer srv.Close()

	p := &WebDAVProvider{}
	spec := map[string]any{"base_url": srv.URL, "path": "/policies"}
	cred := map[string]string{"username": "rgx", "password": "rgx-dav-pw"}

	entries, next, err := p.List(context.Background(), spec, cred, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if next != "" {
		t.Fatalf("one small folder must not need a second page, got token %q", next)
	}
	if len(entries) != 1 || entries[0].Key != "02-hot-work.md" {
		t.Fatalf("entries = %+v, want the single file relative to /policies", entries)
	}
	if entries[0].Revision != "r3" || entries[0].Size != 411 {
		t.Fatalf("entry = %+v, want revision r3 and size 411", entries[0])
	}
}
