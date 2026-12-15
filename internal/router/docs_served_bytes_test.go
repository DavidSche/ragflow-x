package router_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
)

// The equation a release depends on is exact: the document a caller can fetch from
// the API is the document this commit carries. Until this test existed, that
// equation was only ever checked one way — by building a container image and
// comparing the served bytes against the git index (`s31.release-image-spec`). That
// put a content question ("is the committed spec the one being served?") behind a
// 30–160 s machine question ("can this laptop build a multi-stage image today?")
// and made a dead registry mirror look like a broken contract. It is the wrong door
// for this question: the bytes never leave the binary, `//go:embed` copies them at
// compile time, and the route writes them verbatim — so one HTTP request in the
// test process answers it in about a second, on any tree, with no daemon.
//
// What stays with the image (`s31`) is the transport claim this test cannot make:
// the recipe builds, the embedded web assets do not shadow /docs, and the runtime
// image serves what its own binary carries.
//
// The assertion is byte equality, not "it parses as a spec". A spec that parses is
// not the committed spec: v0.6.5 shipped an image whose /docs/openapi.json answered
// 200 with a 1230-byte text/html SPA shell, and every parse-free check in the gate
// read that as fine because the wire only has to carry *some* document. Equality
// also catches the SPA fallback (`NoRoute` → index.html) answering here, which is
// why the content type is asserted separately: a renamed or shadowed route would
// otherwise only be visible as a confusing byte mismatch.
func TestDocsServesCommittedBytes(t *testing.T) {
	app := newTestAppWith(t, func(cfg *config.Config) {
		cfg.Docs = config.Docs{Enabled: true, RequireAdmin: true}
	})
	defer app.close()

	admin := app.login(t)

	cases := []struct {
		route     string
		committed string
		wantType  string
	}{
		{"/docs/openapi.json", "swagger.json", "application/json"},
		{"/docs/openapi.yaml", "swagger.yaml", "application/yaml"},
	}
	for _, tc := range cases {
		// The committed file, read from this checkout rather than through the
		// embedded copy: comparing the binary against itself would assert nothing.
		want, err := os.ReadFile(filepath.Join("..", "docs", tc.committed))
		if err != nil {
			t.Fatalf("read the committed %s: %v", tc.committed, err)
		}
		if len(want) == 0 {
			t.Fatalf("%s is empty: the embedded copy would be empty too", tc.committed)
		}

		resp, body := app.doAuth(t, http.MethodGet, tc.route, admin, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: want 200 for a platform admin, got %d (%s)",
				tc.route, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		// Separate from the byte comparison on purpose: the SPA fallback answers 200
		// with a different content type, and "the shell is not the spec" is the
		// sentence a reader of a red build needs most.
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, tc.wantType) {
			t.Fatalf("%s: want Content-Type %q, got %q — something other than the handler "+
				"answered (the SPA fallback serves index.html with 200)", tc.route, tc.wantType, ct)
		}
		if !bytes.Equal(body, want) {
			t.Fatalf("%s: served bytes != internal/docs/%s (served %d bytes, committed %d bytes; "+
				"first difference at %d — regenerate with `make swagger` if the committed file is "+
				"the stale side)", tc.route, tc.committed, len(body), len(want), firstDiff(body, want))
		}
	}
}

// firstDiff names the byte offset where two documents part ways, so a red build
// points at the line instead of at "they differ".
func firstDiff(a, b []byte) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}
