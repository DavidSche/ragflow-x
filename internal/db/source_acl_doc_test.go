package db

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestSourceACLDocMirrorsModel pins the source-side ACL defaults to the two
// user-facing permission matrices a reader actually opens, in both languages.
//
// It deliberately does *not* read `doc/specification/11_权限控制规范.md`, whose
// §9.1 states the same defaults in engineering prose. That file is not tracked
// (`.gitignore` admits documents one at a time), so on a clone — CI included —
// the guard had nothing to read and failed the whole `internal/db` package
// instead: the shape of a checkout is not a drift in the documents. The
// reader-facing sentences below are the contract; the spec stays a record.
//
// Before this test the defaults lived only in `internal/model/source_acl.go`
// comments: `restricted` when a binding never declared an ACL, `restricted` for a
// historical empty value, "strictest wins" when one dataset mixes several
// connectors, and no `none` mode at all. Every one of those is a permission
// decision an operator has to be able to read *before* connecting a source, and
// every one of them is invisible in the UI until someone cannot read a document.
//
// The phrasing below is a contract on purpose: reworded prose fails here instead
// of silently escaping, because a doc that says the opposite of the gate is worse
// than a doc that says nothing.
func TestSourceACLDocMirrorsModel(t *testing.T) {
	modes := model.ACLModes()
	if len(modes) != 3 {
		t.Fatalf("ACLModes() has %d entries, this test documents three: %v", len(modes), modes)
	}

	cases := []struct {
		doc      string
		required []string
	}{
		{
			doc: filepath.Join("..", "..", "doc", "user", "zh-CN", "permission-matrix.md"),
			required: []string{
				"`restricted` 是缺省",
				"一个数据集里混用多个连接器时取**最严**",
				"不存在 `none`",
				"`acl_no_projection`",
			},
		},
		{
			doc: filepath.Join("..", "..", "doc", "user", "en", "permission-matrix.md"),
			required: []string{
				"`restricted` is the default",
				"resolve to the **strictest** one",
				"`none` does not exist",
				"`acl_no_projection`",
			},
		},
	}

	for _, c := range cases {
		c := c
		// One subtest per language, so a failure names the language that drifted.
		t.Run(filepath.Join(filepath.Base(filepath.Dir(c.doc)), filepath.Base(c.doc)), func(t *testing.T) {
			raw, err := os.ReadFile(c.doc)
			if err != nil {
				t.Fatalf("read %s: %v", c.doc, err)
			}
			doc := string(raw)
			for _, want := range c.required {
				if !strings.Contains(doc, want) {
					t.Errorf("%s no longer states %q — the source-side ACL defaults are documented nowhere else "+
						"(restricted by default, empty reads as restricted, strictest wins, no `none`)",
						filepath.Base(c.doc), want)
				}
			}
			// Every mode the code accepts must be named in every document, or a reader
			// can be told about two thirds of a closed set and never learn the third.
			for _, mode := range modes {
				if !strings.Contains(doc, "`"+mode+"`") {
					t.Errorf("%s never mentions mode %q from model.ACLModes()", filepath.Base(c.doc), mode)
				}
			}
		})
	}
}
