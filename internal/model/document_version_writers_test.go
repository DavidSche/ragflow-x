package model

// The gate behind doc/419 row 8: DocumentVersionColumnWriters is only worth having if it
// is checked against the code, in both directions.
//
// Both directions matter, and they fail differently:
//
//   - a column that gains a writer and is still declared `deferred` means the manifest is
//     understating what works — someone reading it would re-do the work;
//   - a column declared `written` whose writer was removed means the manifest is
//     overstating it — the column now returns empty and the manifest says otherwise,
//     which is the "hardcoded value pretending to be data" failure with extra steps.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// documentVersionColumn is one parsed struct field.
type documentVersionColumn struct {
	Field    string
	HasTag   bool
	Computed bool // gorm:"-"
}

// parseDocumentVersionColumns reads the struct's fields and their gorm tags.
func parseDocumentVersionColumns(t *testing.T) []documentVersionColumn {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "document_version.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse document_version.go: %v", err)
	}
	var columns []documentVersionColumn
	for _, declaration := range file.Decls {
		generic, ok := declaration.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range generic.Specs {
			typeSpec, isType := spec.(*ast.TypeSpec)
			if !isType || typeSpec.Name.Name != "DocumentVersion" {
				continue
			}
			structType, isStruct := typeSpec.Type.(*ast.StructType)
			if !isStruct {
				t.Fatal("DocumentVersion is no longer a struct: this gate has nothing to check")
			}
			for _, field := range structType.Fields.List {
				if len(field.Names) == 0 {
					continue
				}
				tag := ""
				if field.Tag != nil {
					tag = field.Tag.Value
				}
				for _, name := range field.Names {
					columns = append(columns, documentVersionColumn{
						Field:    name.Name,
						HasTag:   tag != "",
						Computed: strings.Contains(tag, `gorm:"-"`),
					})
				}
			}
		}
	}
	if len(columns) == 0 {
		t.Fatal("no columns were parsed out of DocumentVersion: the gate would pass vacuously")
	}
	return columns
}

// documentVersionSources returns every non-test Go file under internal/ and cmd/, so the
// scan sees the whole product rather than the one package it lives in.
func documentVersionSources(t *testing.T) map[string]*ast.File {
	t.Helper()
	root := filepath.Join("..", "..")
	files := map[string]*ast.File{}
	fset := token.NewFileSet()
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.Walk(filepath.Join(root, top), func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			parsed, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if parseErr != nil {
				return parseErr
			}
			relative, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			files[filepath.ToSlash(relative)] = parsed
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", top, err)
		}
	}
	if len(files) < 50 {
		t.Fatalf("the scan found only %d files; it is not scanning the tree", len(files))
	}
	return files
}

// documentVersionLiteralKeys returns, per field, the files that set it in a
// `DocumentVersion{…}` composite literal. The type expression is checked, so a
// same-named field on another struct is not a match.
func documentVersionLiteralKeys(files map[string]*ast.File) map[string][]string {
	keys := map[string][]string{}
	for path, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok || !isDocumentVersionType(literal.Type) {
				return true
			}
			for _, element := range literal.Elts {
				kv, isKV := element.(*ast.KeyValueExpr)
				if !isKV {
					continue
				}
				ident, isIdent := kv.Key.(*ast.Ident)
				if !isIdent {
					continue
				}
				keys[ident.Name] = append(keys[ident.Name], path)
			}
			return true
		})
	}
	return keys
}

func isDocumentVersionType(expr ast.Expr) bool {
	switch typed := expr.(type) {
	case *ast.Ident:
		return typed.Name == "DocumentVersion"
	case *ast.SelectorExpr:
		return typed.Sel != nil && typed.Sel.Name == "DocumentVersion"
	}
	return false
}

// documentVersionAssignments returns, per field, the files that assign it through a
// selector (`version.Status = …`) or a map update (`"status": …` is not this — see the
// test's note on what the scan cannot prove).
func documentVersionAssignments(files map[string]*ast.File) map[string][]string {
	assignments := map[string][]string{}
	for path, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			stmt, ok := node.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, lhs := range stmt.Lhs {
				selector, isSelector := lhs.(*ast.SelectorExpr)
				if !isSelector {
					continue
				}
				assignments[selector.Sel.Name] = append(assignments[selector.Sel.Name], path)
			}
			return true
		})
	}
	return assignments
}

// TestDocumentVersionColumnWritersMatchTheCode is doc/419 row 8's gate.
func TestDocumentVersionColumnWritersMatchTheCode(t *testing.T) {
	columns := parseDocumentVersionColumns(t)
	declared := map[string]DocumentVersionColumnWriter{}
	var order []string
	for _, writer := range DocumentVersionColumnWriters {
		if _, duplicate := declared[writer.Column]; duplicate {
			t.Fatalf("%s is declared twice", writer.Column)
		}
		declared[writer.Column] = writer
		order = append(order, writer.Column)
	}

	// 1. The manifest is exactly the struct: no column left unclassified, nothing stale.
	fields := make([]string, 0, len(columns))
	for _, column := range columns {
		fields = append(fields, column.Field)
		if _, ok := declared[column.Field]; !ok {
			t.Errorf("%s has no entry in DocumentVersionColumnWriters: classify it (written, deferred with a reason, or computed)", column.Field)
		}
	}
	if len(order) != len(fields) {
		sort.Strings(fields)
		t.Errorf("the manifest declares %d columns and DocumentVersion has %d: %v", len(order), len(fields), fields)
	}

	files := documentVersionSources(t)
	keys := documentVersionLiteralKeys(files)
	assignments := documentVersionAssignments(files)

	// 2. Per-entry rules, including that a declared writer really exists.
	computedByField := map[string]bool{}
	for _, column := range columns {
		computedByField[column.Field] = column.Computed
	}
	for _, writer := range DocumentVersionColumnWriters {
		switch writer.Origin {
		case DocumentVersionColumnWritten:
			if writer.Reason != "" {
				t.Errorf("%s is written but carries a deferral reason: %q", writer.Column, writer.Reason)
			}
			if len(writer.Sites) == 0 {
				t.Errorf("%s is declared written with no site", writer.Column)
				continue
			}
			sawWrite := false
			for _, site := range writer.Sites {
				file, ok := files[site]
				if !ok {
					t.Errorf("%s names %s as its writer, and that file does not exist", writer.Column, site)
					continue
				}
				if fileWritesColumn(file, writer.Column) {
					sawWrite = true
				}
			}
			if !sawWrite {
				t.Errorf("%s is declared written, but none of %v writes it any more", writer.Column, writer.Sites)
			}
			if computedByField[writer.Column] {
				t.Errorf("%s is declared written but is gorm:\"-\" (computed per read)", writer.Column)
			}
		case DocumentVersionColumnDeferred:
			if strings.TrimSpace(writer.Reason) == "" {
				t.Errorf("%s is deferred and must say why", writer.Column)
			}
			if sites := keys[writer.Column]; len(sites) > 0 {
				t.Errorf("%s is declared deferred, but %v sets it in a DocumentVersion literal", writer.Column, sites)
			}
			if computedByField[writer.Column] {
				t.Errorf("%s is deferred but has no column at all (gorm:\"-\")", writer.Column)
			}
		case DocumentVersionColumnComputed:
			if !computedByField[writer.Column] {
				t.Errorf("%s is declared computed but carries a gorm column", writer.Column)
			}
			if sites := keys[writer.Column]; len(sites) > 0 {
				t.Errorf("%s is computed per read, but %v sets it in a DocumentVersion literal", writer.Column, sites)
			}
		default:
			t.Errorf("%s has an unknown origin %q", writer.Column, writer.Origin)
		}
	}

	// 3. The scan itself must be finding the writes it claims to detect, otherwise every
	// deferred column would pass rule 2 for the wrong reason.
	if len(keys["ContentHash"]) == 0 {
		t.Fatal("the literal scan found no ContentHash key: it is not reading DocumentVersion literals")
	}
	if len(assignments["Status"]) == 0 {
		t.Fatal("the assignment scan found no Status assignment: it is not reading the tree")
	}
}

// fileWritesColumn reports whether a file sets the column, by literal key or by a
// selector assignment.
//
// What this deliberately does not do: resolve the receiver's type. Without a type checker
// it cannot, and a name-based guess would flag `timeline.VerifiedAt` as a write to the
// revision's column. The rule the gate therefore enforces is "the file the manifest names
// really contains this assignment, and a deferred column is never set in a
// DocumentVersion literal". A deferred column could still be assigned through a selector;
// that write would have to land in a file this list already names for other columns, and
// the reviewer of that change is the second half of the check.
func fileWritesColumn(file *ast.File, column string) bool {
	found := false
	ast.Inspect(file, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.CompositeLit:
			if !isDocumentVersionType(typed.Type) {
				return true
			}
			for _, element := range typed.Elts {
				if kv, ok := element.(*ast.KeyValueExpr); ok {
					if ident, isIdent := kv.Key.(*ast.Ident); isIdent && ident.Name == column {
						found = true
					}
				}
			}
		case *ast.AssignStmt:
			for _, lhs := range typed.Lhs {
				if selector, ok := lhs.(*ast.SelectorExpr); ok && selector.Sel.Name == column {
					found = true
				}
			}
		}
		return true
	})
	return found
}

// TestDocumentVersionColumnWritersAreCountable keeps the manifest's own arithmetic honest:
// the doc has been quoting a number ("19 columns with no writer") that a field scan does
// not reproduce. The number is derived here instead of written down.
func TestDocumentVersionColumnWritersAreCountable(t *testing.T) {
	counts := map[DocumentVersionColumnOrigin]int{}
	for _, writer := range DocumentVersionColumnWriters {
		counts[writer.Origin]++
	}
	if counts[DocumentVersionColumnDeferred] == 0 {
		t.Fatal("a manifest with no deferred column has been silently filled in; delete this test only with a new count")
	}
	if got := len(parseDocumentVersionColumns(t)); got != counts[DocumentVersionColumnWritten]+
		counts[DocumentVersionColumnDeferred]+counts[DocumentVersionColumnComputed] {
		t.Fatalf("%d columns are parsed but the manifest classifies %v", got, counts)
	}
	t.Logf("columns: written=%d deferred=%d computed=%d",
		counts[DocumentVersionColumnWritten], counts[DocumentVersionColumnDeferred], counts[DocumentVersionColumnComputed])
}
