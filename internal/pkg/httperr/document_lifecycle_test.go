package httperr

// The document revision lifecycle band's own half of the registry contract, written
// once here instead of as two more near-copies in codes_test.go: the *set* differs
// (41200-41299), so the bounds have to be asserted, and the questions are the same ones
// every band answers — unique codes, unique names, a meaning per code, every constant
// registered in both directions, and an open band that actually declares something.

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestDocumentLifecycleDeclaredCodesAreUniqueAndInsideBand(t *testing.T) {
	t.Parallel()
	seenCode := map[int]string{}
	seenName := map[string]int{}
	for _, d := range DocumentLifecycleDeclared {
		if d.Code < DocumentLifecycleBlockMin || d.Code > DocumentLifecycleBlockMax {
			t.Errorf("code %d (%s) is outside the %d-%d band", d.Code, d.Name,
				DocumentLifecycleBlockMin, DocumentLifecycleBlockMax)
		}
		if prev, ok := seenCode[d.Code]; ok {
			t.Errorf("code %d declared twice: %s and %s", d.Code, prev, d.Name)
		}
		seenCode[d.Code] = d.Name
		if prev, ok := seenName[d.Name]; ok {
			t.Errorf("name %s declared twice (codes %d and %d)", d.Name, prev, d.Code)
		}
		seenName[d.Name] = d.Code
		if strings.TrimSpace(d.Meaning) == "" {
			t.Errorf("code %d (%s) has no meaning", d.Code, d.Name)
		}
	}
	// The two tables are the same fact said twice on purpose (the constant is what code
	// reads, the row is what a client translates), so they must not drift apart.
	if len(DocumentLifecycleDeclared) != 2 {
		t.Fatalf("lifecycle band declares %d codes, want 2 (41201, 41202)", len(DocumentLifecycleDeclared))
	}
}

func TestEveryDocumentLifecycleConstantIsRegistered(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("document_lifecycle.go")
	if err != nil {
		t.Fatalf("read document_lifecycle.go: %v", err)
	}
	declared := map[int]bool{}
	for _, d := range DocumentLifecycleDeclared {
		declared[d.Code] = true
	}
	constRe := regexp.MustCompile(`(?m)^\s*(Code[A-Za-z]+)\s*=\s*(\d+)\s*(?://.*)?$`)
	found := 0
	for _, m := range constRe.FindAllStringSubmatch(string(src), -1) {
		value, err := strconv.Atoi(m[2])
		if err != nil {
			t.Fatalf("parse %s: %v", m[1], err)
		}
		found++
		if !declared[value] {
			t.Errorf("constant %s = %d is not registered in DocumentLifecycleDeclared", m[1], value)
		}
	}
	if found != len(DocumentLifecycleDeclared) {
		t.Errorf("document_lifecycle.go declares %d constants but DocumentLifecycleDeclared has %d rows",
			found, len(DocumentLifecycleDeclared))
	}
}

// TestDocumentLifecycleBlockIsGrantedAndOpen pins the registry row this band was granted:
// the owner has to be the module that emits the codes, and an open band that declares
// nothing (or a reserved one that declares something) is the defect blocks.go describes.
func TestDocumentLifecycleBlockIsGrantedAndOpen(t *testing.T) {
	t.Parallel()
	block, ok := BlockOf(DocumentLifecycleBlockMin)
	if !ok {
		t.Fatal("no band registered for 41200: the rollback refusals have nowhere to live")
	}
	if block.Owner != "document-lifecycle" {
		t.Fatalf("41200 belongs to %q, expected document-lifecycle", block.Owner)
	}
	if block.Min != DocumentLifecycleBlockMin || block.Max != DocumentLifecycleBlockMax {
		t.Fatalf("lifecycle band is %d-%d, expected %d-%d",
			block.Min, block.Max, DocumentLifecycleBlockMin, DocumentLifecycleBlockMax)
	}
	if block.Reserved {
		t.Fatal("lifecycle band is Reserved while declaring 41201/41202")
	}
	// A code in this band must resolve to this band, not to a neighbour that happens to
	// share the owner's file.
	for _, d := range DocumentLifecycleDeclared {
		owner, ok := BlockOf(d.Code)
		if !ok || owner.Owner != block.Owner {
			t.Fatalf("code %d (%s) resolves to %+v, want the document-lifecycle band", d.Code, d.Name, owner)
		}
	}
}
