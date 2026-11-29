package engdocs

// ScenarioID: SC-DOC-004
//
// doc/specification/16 §5 freezes the S-6 seam (doc/319 §5): the frontend's view of the API
// has exactly one generation chain —
//
//     版本化 OpenAPI (internal/docs/swagger.json)  →  web/scripts/api-types.mjs
//       →  web/src/types/openapi.d.ts (受控基线)  →  web/src/types/api.ts (唯一别名层)
//
// The failure this prevents is not "types are wrong"; it is **two answers to one question**.
// A second script that also writes `openapi.d.ts` (a quick fix, a different flag set, a
// "temporary" generator in a test setup) leaves the repo with two producers whose outputs
// disagree only sometimes — and `--check` then goes red for reasons nobody can reproduce,
// which is how a real check gets commented out.
//
// The same lesson as doc/322 R-04, stated for build tooling: one assembly point, and the
// guard has to consume the production one (the package.json script and the file on disk),
// not a copy the test keeps in sync by hand.
//
// What this gate is not: it does not run Node. `--check` in CI (`s35.fe-types-fresh`) is the
// thing that compares bytes; this test is what stops a *second* chain from existing before
// anyone notices — and, since 2026-11-29, what stops the compare verb from existing without a
// caller. That incident is the reason for S-6-b's second half: the verb was there, the baseline
// was 474 lines stale, and the static suite reported 33/33 because no row invoked it. A verb
// with no caller is a comment.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	newlineChar = "\n"
	tabChar     = "\t"
	commentChar = "#"
	emptyStr    = ""

	apiTypeGeneratorScript   = "web/scripts/api-types.mjs"
	apiTypeControlledBase    = "web/src/types/openapi.d.ts"
	apiTypeAliasLayer        = "web/src/types/api.ts"
	apiTypeSpecSource        = "internal/docs/swagger.json"
	apiTypePackageJSON       = "web/package.json"
	apiTypeGeneratorModule   = "openapi-typescript"
	apiTypeSkipDirsMarkerTxt = "node_modules"
)

// TestApiTypeChainHasOneGenerator asserts S-6-a/c/d: one generator, one controlled baseline,
// one alias layer.
func TestApiTypeChainHasOneGenerator(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Skipf("module root not found: %v", err)
	}

	// S-6-a: the generator exists and still reads the versioned document. If either string
	// moves, the chain changed shape and this freeze needs a deliberate edit rather than a
	// quiet pass.
	generatorPath := filepath.Join(root, filepath.FromSlash(apiTypeGeneratorScript))
	generator, err := os.ReadFile(generatorPath)
	if err != nil {
		t.Fatalf("read %s: %v — S-6-a names this file as the only generator", apiTypeGeneratorScript, err)
	}
	if !strings.Contains(string(generator), apiTypeSpecSource) {
		t.Fatalf("%s no longer reads %s: either the chain's input moved (update doc/specification/16 §5) "+
			"or the generator was replaced", apiTypeGeneratorScript, apiTypeSpecSource)
	}
	// S-6-b: the compare-only mode must exist. Without it, "is the baseline current" can
	// only be answered by regenerating and looking at `git diff`, which is a habit, not a gate.
	if !strings.Contains(string(generator), `"--check"`) {
		t.Fatalf("%s lost its --check mode (S-6-b): a baseline that can only be refreshed, "+
			"never compared, is not a controlled baseline", apiTypeGeneratorScript)
	}

	// S-6-a, the "one" half: no second file under web/ may produce the same artifact.
	// The scan looks for the *module import* rather than a filename, because a second chain
	// is free to write from anywhere — what it cannot do without `openapi-typescript` is
	// produce the same output.
	var secondChain []string
	webRoot := filepath.Join(root, "web")
	err = filepath.Walk(webRoot, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := info.Name()
		if info.IsDir() {
			if name == apiTypeSkipDirsMarkerTxt || name == ".next" || name == "dist" ||
				name == "coverage" || name == "test-results" {
				return filepath.SkipDir
			}
			return nil
		}
		// Only source-ish files: a lockfile legitimately names the module.
		switch filepath.Ext(name) {
		case ".mjs", ".js", ".cjs", ".ts", ".tsx", ".mts", ".cts":
		default:
			return nil
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if relative == apiTypeGeneratorScript || strings.HasSuffix(relative, ".d.ts") {
			return nil
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		text := string(body)
		if strings.Contains(text, `from "`+apiTypeGeneratorModule+`"`) ||
			strings.Contains(text, `from "`+apiTypeGeneratorModule+`/`) ||
			strings.Contains(text, `require("`+apiTypeGeneratorModule+`")`) {
			secondChain = append(secondChain, relative)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk web/: %v", err)
	}
	if len(secondChain) > 0 {
		t.Fatalf("a second OpenAPI→TypeScript chain exists: %v\n"+
			"S-6-a allows one (%s). Two generators produce two answers to one question, and the "+
			"`--check` red that follows is unreproducible — which is how the check gets disabled.",
			secondChain, apiTypeGeneratorScript)
	}

	// S-6-c: the controlled baseline is in the repository. A generated file that is not
	// committed cannot be diffed, and a diff is the only thing that makes a rename visible.
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(apiTypeControlledBase))); err != nil {
		t.Fatalf("%s is missing: S-6-c requires the generated artifact to be committed so a "+
			"backend rename shows up as a diff instead of a runtime surprise", apiTypeControlledBase)
	}

	// S-6-d: exactly one alias layer. `api.ts` is allowed to give the Go-qualified schema
	// keys readable names; nothing else in web/src may import the raw artifact, or the
	// renames would be applied twice, in two vocabularies.
	importers, err := apiTypeImporters(t, root)
	if err != nil {
		t.Fatalf("scan web/src for importers of the raw artifact: %v", err)
	}
	if len(importers) != 1 || importers[0] != apiTypeAliasLayer {
		t.Fatalf("the generated artifact is imported by %v, want exactly [%s]\n"+
			"S-6-d: one alias layer, otherwise a schema key gets two readable names and the one "+
			"that wins depends on the import graph.", importers, apiTypeAliasLayer)
	}

	// S-6-a, wiring half: package.json may have exactly two entries that touch the chain —
	// `gen:types` (write) and `check:types` (compare only) — and both must call *this*
	// generator. Two entry points are fine because they are one chain with two verbs; a
	// third, or one that calls another file, is the two-answers defect in package.json form.
	scripts, err := apiTypePackageScripts(t, root)
	if err != nil {
		t.Fatalf("%v", err)
	}
	allowed := map[string]bool{"gen:types": true, "check:types": true}
	var unexpected []string
	for name, command := range scripts {
		if !strings.Contains(command, "api-types") {
			continue
		}
		if !allowed[name] {
			unexpected = append(unexpected, name+" = "+command)
			continue
		}
		if !strings.Contains(command, "scripts/api-types.mjs") {
			t.Fatalf("web/package.json %q runs %q; it must call %s",
				name, command, apiTypeGeneratorScript)
		}
	}
	if len(unexpected) > 0 {
		t.Fatalf("web/package.json has API-type scripts beyond gen:types/check:types: %v\n"+
			"S-6-a: write and compare are two verbs of one chain, not two chains.", unexpected)
	}
	// S-6-b, the caller half: the compare verb must be reachable from the release gate, and the
	// writer must not be. Two independent ways to lose this — deleting the row (nothing compares
	// the baseline) or pointing a row at the writer (the row repairs the drift it reports, so it
	// is green on a tree that shipped stale). Both are checked here rather than in the shell,
	// because a shell row cannot report that it is the only caller.
	gateScript := filepath.Join(root, "scripts", "release-gate.sh")
	var gateBody []byte
	if gateBody, err = os.ReadFile(gateScript); err != nil {
		t.Fatalf("read scripts/release-gate.sh: %v — S-6-b names the caller as part of the freeze", err)
	}
	// Read the row *commands*, not the file: the rows carry long prose descriptions that name
	// both verbs (this freeze explains itself), and a claim about what the gate runs must not be
	// satisfied — or broken — by a sentence. Same distinction the log-delta gate had to make
	// between a path in a message and a command in a shell (doc/325).
	rows := gateRowCommands(string(gateBody))
	if len(rows) < 20 {
		t.Fatalf("parsed only %d run_check row(s) out of scripts/release-gate.sh: a parser that lost "+
			"the rows would report zero callers and no caller identically, so the floor is part of "+
			"the claim", len(rows))
	}
	callers, writers := 0, 0
	for _, row := range rows {
		if strings.Contains(row.command, "check:types") {
			callers++
		}
		if strings.Contains(row.command, "gen:types") {
			writers++
		}
	}
	if writers != 0 {
		t.Fatalf("%d release-gate row(s) invoke `gen:types`: a gate that regenerates its own baseline "+
			"reports green on the drift it was meant to catch (S-6-b: compare, never repair)", writers)
	}
	if callers == 0 {
		t.Fatalf("no release-gate row invokes `check:types` (parsed %d row(s)): the compare verb exists "+
			"but has no caller, so a stale %s passes every static check — that is exactly what happened "+
			"before 2026-11-29, 474 lines of drift behind a 33/33 PASS. A compare nobody runs is a comment.",
			len(rows), apiTypeControlledBase)
	}

	for name, wantCheck := range map[string]bool{"gen:types": false, "check:types": true} {
		command, ok := scripts[name]
		if !ok {
			t.Fatalf("web/package.json lost the %q script", name)
		}
		// The verbs must stay distinct: a `check:types` that writes is a check nobody can
		// trust (it would repair the very drift it reports), and a `gen:types` that only
		// compares would never produce the baseline.
		if gotCheck := strings.Contains(command, "--check"); gotCheck != wantCheck {
			t.Fatalf("web/package.json %q = %q: --check presence must be %v", name, command, wantCheck)
		}
	}
}

// apiTypeImporters returns the repo-relative files under web/src that import the generated
// artifact. Both the extensionless and the explicit-extension spellings count: a chain that
// escaped through the other spelling is still a second chain.
func apiTypeImporters(t *testing.T, root string) ([]string, error) {
	t.Helper()
	var importers []string
	srcRoot := filepath.Join(root, "web", "src")
	err := filepath.Walk(srcRoot, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		switch filepath.Ext(info.Name()) {
		case ".ts", ".tsx", ".mts", ".cts":
		default:
			return nil
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if relative == apiTypeControlledBase {
			return nil
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		text := string(body)
		if strings.Contains(text, `from "./openapi"`) || strings.Contains(text, `from "./openapi.d.ts"`) ||
			strings.Contains(text, `from "./types/openapi"`) || strings.Contains(text, `from "../types/openapi"`) ||
			strings.Contains(text, `from "@/types/openapi"`) || strings.Contains(text, `types/openapi.d.ts`) {
			importers = append(importers, relative)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Sorted for a stable message; the walk order is filesystem-dependent.
	for i := 1; i < len(importers); i++ {
		for j := i; j > 0 && importers[j] < importers[j-1]; j-- {
			importers[j], importers[j-1] = importers[j-1], importers[j]
		}
	}
	return importers, nil
}

func apiTypePackageScripts(t *testing.T, root string) (map[string]string, error) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(apiTypePackageJSON)))
	if err != nil {
		return nil, err
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return nil, err
	}
	return pkg.Scripts, nil
}

// gateRowCommands splits scripts/release-gate.sh into its `run_check` rows and returns each
// row's identifier and command text. The row grammar is
// `run_check "<id>" "<tier>" <n> "<description>" <command>`, so the four declarative fields are
// skipped and everything up to the next row is the command — including the continuation lines a
// multi-line command uses. Prose is therefore never part of the claim, which is the whole point:
// `check:types` may be *described* anywhere, but it only has a caller if it is *run* somewhere.
func gateRowCommands(body string) []struct{ id, command string } {
	var rows []struct{ id, command string }
	const marker = `run_check "`
	for offset := 0; ; {
		start := strings.Index(body[offset:], marker)
		if start < 0 {
			return rows
		}
		start += offset
		// A commented-out row is not a row. Comparing against the shell's *effective* text is the
		// difference between "the gate runs it" and "the gate mentions it on a line starting with #"
		// — the failure mode this whole reader exists to prevent, one level up.
		if !gateRowStartsLine(body, start) {
			offset = start + len(marker)
			continue
		}
		end := len(body)
		if next := strings.Index(body[start+len(marker):], marker); next >= 0 {
			end = start + len(marker) + next
		}
		row := body[start:end]
		rows = append(rows, struct{ id, command string }{
			id:      gateRowID(row),
			command: gateRowCommand(row),
		})
		offset = end
	}
}

// gateRowID returns the row's identifier (`s35.fe-types-fresh`) so a failure names the row a
// reader has to look at.
func gateRowID(row string) string {
	first := strings.Index(row, `"`)
	if first < 0 {
		return "?"
	}
	rest := row[first+1:]
	second := strings.Index(rest, `"`)
	if second < 0 {
		return "?"
	}
	return rest[:second]
}

// gateRowCommand drops the four declarative fields (id, tier, required flag, description) and
// returns the remainder. Quoted fields are consumed one at a time rather than by splitting on
// whitespace, so a description containing spaces cannot shift the split by a field and hand back
// prose as if it were the command.
func gateRowCommand(row string) string {
	rest := strings.TrimLeft(row, " \\t\\r\\n")
	for field := 0; field < 4; field++ {
		rest = strings.TrimLeft(rest, " \\t\\r\\n")
		quote := ""
		switch {
		case strings.HasPrefix(rest, `"`):
			quote = `"`
		case strings.HasPrefix(rest, `'`):
			quote = `'`
		}
		if quote == "" {
			// An unquoted field: the required flag. A command that starts unquoted also lands
			// here on the last iteration, which is why the loop keeps going instead of eating it.
			if space := strings.IndexAny(rest, " \\t\\r\\n"); space >= 0 {
				rest = rest[space+1:]
				continue
			}
			return rest
		}
		closing := gateClosingQuote(rest[1:], quote[0])
		if closing < 0 {
			return ""
		}
		rest = rest[closing+2:]
	}
	return gateContinuationLines(rest)
}

// gateContinuationLines keeps a row's first line and the indented continuation lines that belong
// to it (`run_check ... \` shapes), and stops at the first blank line or comment. Without the
// stop, the comment block that documents the *next* row would be read as this row's command — and
// a prose sentence naming a verb would then count as an invocation, which is the exact confusion
// this reader exists to avoid.
func gateContinuationLines(rest string) string {
	lines := strings.Split(rest, newlineChar)
	var out strings.Builder
	out.WriteString(lines[0])
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == emptyStr || strings.HasPrefix(trimmed, commentChar) {
			break
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, tabChar) {
			break
		}
		out.WriteString(" ")
		out.WriteString(trimmed)
	}
	return out.String()
}

// gateClosingQuote returns the index of the quote that ends the field, honouring backslash
// escapes for double-quoted fields. Shell single quotes do not escape, so they end at the first
// match — a command wrapped in single quotes therefore keeps its own quotes intact.
func gateClosingQuote(body string, quote byte) int {
	for i := 0; i < len(body); i++ {
		switch {
		case quote == '"' && body[i] == '\\':
			i++
		case body[i] == quote:
			return i
		}
	}
	return -1
}

// gateRowStartsLine reports whether the marker at index starts a line (only whitespace before it).
// `run_check "x" ...` inside a comment or an `if` arm is prose, not a row.
func gateRowStartsLine(body string, index int) bool {
	lineStart := strings.LastIndex(body[:index], newlineChar)
	if lineStart < 0 {
		lineStart = 0
	} else {
		lineStart++
	}
	return strings.TrimSpace(body[lineStart:index]) == emptyStr
}
