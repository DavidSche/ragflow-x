// Package engdocs answers one question: is the internal engineering
// documentation tree (doc/develop, doc/operations/runbooks, doc/<NNN>-*.md) present next to
// this repository?
//
// What ships is the long-lived contracts (doc/specification/**) and the user
// manual (doc/user/**); the implementation archive and the runbooks stay on the
// author's machine (2026-11-28 policy, doc/specification/00 §6). Gates that read
// the engineering tree therefore have to degrade to an explicit skip on a
// checkout of the published repository, instead of turning into a permanent red
// build that nobody can fix without widening the shipped surface. A skip is
// loud: every helper here returns a reason the test is expected to log.
package engdocs

import (
	"fmt"
	"os"
	"path/filepath"
)

// RepoRoot walks up from the working directory until it finds the module root
// (go.mod). It is independent of the engineering docs, which may be absent.
func RepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("engdocs: module root (go.mod) not found from %s", dir)
		}
		dir = parent
	}
}

// Present reports whether the engineering doc tree exists at root.
//
// "Exists" means both directories this package documents are there: doc/develop
// and doc/operations/runbooks. (The package comment also lists doc/<NNN>-*.md,
// but those are not a stable shape in this tree, so they are not the sentinel.) Checking only
// doc/develop was wrong as soon as single documents started being admitted to
// the published repository (2026-11-28 policy): a checkout carrying doc/develop/353
// and doc/develop/README.md has the directory — so the old check said "the
// author's tree is here" and six gates went red on a clean clone instead of
// skipping (2026-12-02, doc/354).
func Present(root string) bool {
	for _, rel := range []string{
		filepath.Join("doc", "develop"),
		filepath.Join("doc", "operations", "runbooks"),
	} {
		info, err := os.Stat(filepath.Join(root, rel))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// PresentFromWorkingDirectory is Present for callers that only have a package
// directory. It returns false (never an error) when the module root cannot be
// located, because that only happens outside a source checkout.
func PresentFromWorkingDirectory() bool {
	root, err := RepoRoot()
	if err != nil {
		return false
	}
	return Present(root)
}

// SkipReason is the message tests log when they skip because the engineering
// docs are not shipped: it names the boundary so the skip is not mistaken for a
// silently weakened gate.
const SkipReason = "engineering docs (doc/develop, doc/operations/runbooks, doc/<NNN>-*.md) are not part of the published repository; only doc/specification/** and doc/user/** ship"
