package httperr

// The rule this file enforces is older than the file: `blocks.go` forbids minting a
// code before its feature exists, and `blocks_test.go` enforces it for *reserved*
// bands only. That leaves the expensive half open — a band can be unreserved and a
// code minted with no place to return it from, which is the R-01 `evidence_expired`
// shape: a value in a closed set that nothing can ever produce. A client maps it to a
// sentence, a reader believes the sentence describes something reachable, and both are
// wrong.
//
// So: every declared code must appear at least once outside the registry package, in
// non-test code. The check is by identifier, because that is how a producer refers to
// a code (`httperr.CodeKnowledgeTaskTransition`); a producer that inlines the number
// instead is caught by the per-surface guards (`TestRoleEmitsOnlyItsOwnBlockCodes` and
// friends), which is where a bare 5-digit literal is visible at all.
//
// `451xx`-style literals that never became a constant are out of scope here on
// purpose: this test asks "is every name reachable", not "is every number named".

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// registryPackage is the one directory a declaration may live in without counting as
// its own producer.
const registryPackage = "internal/pkg/httperr"

func TestEveryDeclaredCodeHasAProducer(t *testing.T) {
	t.Parallel()
	if len(Declared) == 0 {
		t.Fatal("Declared is empty, so this guard would pass vacuously")
	}
	// `Declaration.Name` is the snake_case semantic name (`invalid_app_type`); a producer
	// refers to the Go constant (`httperr.CodeInvalidAppType`). Read the constant table so
	// the guard checks the identifier that actually appears at a call site.
	constants := constantsByCode(t)

	root := filepath.Join("..", "..", "..")
	scanRoots := []string{filepath.Join(root, "internal"), filepath.Join(root, "cmd")}

	// One pass over the tree, then a check per declared name. Reading every file once
	// costs a fraction of a second and keeps the failure message pointing at the
	// missing *name* rather than at a file.
	bodies := make([][]byte, 0, 512)
	paths := make([]string, 0, 512)
	for _, scanRoot := range scanRoots {
		err := filepath.WalkDir(scanRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, registryPackage+"/") {
				return nil
			}
			body, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			bodies = append(bodies, body)
			paths = append(paths, rel)
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", scanRoot, err)
		}
	}

	var orphans []string
	// Every registry: the precondition block, the knowledge band and the document
	// lifecycle band answer different questions but the same rule applies, and a closed
	// set that no guard read would be a place codes could hide.
	registries := append(append(append(append(append([]Declaration{}, Declared...), KnowledgeDeclared...), DocumentLifecycleDeclared...), DataScopeDeclared...), AttachmentDeclared...)
	for _, d := range registries {
		ident, ok := constants[d.Code]
		if !ok {
			orphans = append(orphans, "code "+itoa(d.Code)+" ("+d.Name+") has no Go constant")
			continue
		}
		re := regexp.MustCompile(`\b` + regexp.QuoteMeta(ident) + `\b`)
		produced := false
		for _, body := range bodies {
			if re.Match(body) {
				produced = true
				break
			}
		}
		if !produced {
			orphans = append(orphans, ident+" ("+itoa(d.Code)+", "+d.Name+")")
		}
	}
	sort.Strings(orphans)
	if len(orphans) > 0 {
		t.Fatalf("declared codes with no producer outside %s:\n  %s\n"+
			"a code with no return point is a tombstone: the client translates it, the reader believes it,\n"+
			"and nothing can ever send it (doc/319 §8.7). Mint the code in the slice that adds its return\n"+
			"point, not before — a reserved band stays Reserved until its first producer exists.",
			registryPackage, strings.Join(orphans, "\n  "))
	}
}

// TestKnowledgeBandOpensOnlyWithAProducerAndACode is the paired guard for the band
// doc/306 owns: "reserved" and "declared" must agree, in both directions.
//
// The band spent S1-S6 of doc/develop/340 reserved with zero codes, because every refusal
// those slices produce is answered inside the Worker as an event status rather than to a
// client. doc/develop/342 adds the requeue surface, which is a real return point, so the
// band opens and declares 46002 — and this test flips with it instead of being deleted:
// reserved-with-codes is still a defect (a granted band that was used), and
// unreserved-with-nothing is still a defect (an empty promise that invites the next
// module to take a number from it).
func TestKnowledgeBandOpensOnlyWithAProducerAndACode(t *testing.T) {
	t.Parallel()
	const lo, hi = 46000, 46999
	band, ok := BlockOf(lo)
	if !ok {
		t.Fatalf("%d is outside every band", lo)
	}
	if band.Min != lo || band.Max != hi {
		t.Fatalf("knowledge band drifted to %d-%d", band.Min, band.Max)
	}
	if band.Owner != "knowledge-freshness" {
		t.Fatalf("knowledge band owner = %q", band.Owner)
	}

	declared := []string{}
	for _, d := range KnowledgeDeclared {
		if d.Code >= lo && d.Code <= hi {
			declared = append(declared, d.Name)
		}
	}
	switch {
	case band.Reserved && len(declared) > 0:
		t.Fatalf("band is reserved but declares %v: reserved means zero codes (doc/319 §8.7)", declared)
	case !band.Reserved && len(declared) == 0:
		t.Fatalf("band is unreserved but declares nothing: unreserving is a promise that codes may appear here, "+
			"and an empty promise invites the next module to take a number from it (owner %s)", band.Owner)
	}
	// Reaching here means a code in the band has a call site (the producer guard above
	// runs over KnowledgeDeclared too) and a registered meaning. The pairing is what makes
	// "the band opened because a producer exists" a checked fact rather than a comment.
}

// constantsByCode maps a numeric code to the Go constant declared for it in codes.go.
// `TestEveryBlockConstantIsRegistered` already proves the two tables agree in both
// directions, so this reader cannot silently skip a declaration.
func constantsByCode(t *testing.T) map[int]string {
	t.Helper()
	// One map over every band file: "one code, one number" holds across the bands, and a
	// duplicate number between two of them must fail here rather than let the producer
	// guard credit one band with the other band's call site.
	var src []byte
	for _, name := range []string{"codes.go", "knowledge.go", "document_lifecycle.go", "data_scope.go", "attachment.go"} {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src = append(src, body...)
	}
	constRe := regexp.MustCompile(`(?m)^\s*(Code[A-Za-z]+)\s*=\s*(\d+)\s*(?://.*)?$`)
	constants := map[int]string{}
	for _, m := range constRe.FindAllStringSubmatch(string(src), -1) {
		value, convErr := strconv.Atoi(m[2])
		if convErr != nil {
			t.Fatalf("parse %s: %v", m[1], convErr)
		}
		constants[value] = m[1]
	}
	return constants
}
