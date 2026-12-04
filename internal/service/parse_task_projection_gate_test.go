package service

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The convergence doc/369 describes is a shape, not a behaviour, and shapes decay
// silently: the next feature that needs "the queue to say something now" will add
// a fourth UpdateTask call, and every test above will still be green because none
// of them can see a writer it does not know about. This file is what fails then.
//
// It is deliberately lexical. A behavioural test would have to guess which future
// writer to exercise; a scan of the tree fails for *any* new writer, and its
// message names the rule the new one has to belong to.

// queueRowWriter is one function that is allowed to write a queue row, with the
// rule it implements. Every entry is a writer that is *not* a projection of engine
// facts and ledger verdicts — those go through projectParseTasks only.
var queueRowWriter = map[string]map[string]string{
	"parse_task_projection.go": {
		"projectParseTasks": "the projection: engine facts + ledger verdict, derived once (doc/369 §3)",
	},
	"dataset_incremental.go": {
		"uploadDocumentWithDatasetConfig": "the upload path recording that the engine refused the parse it just asked for",
	},
	"tasks.go": {
		"markTasksWithoutDatasetLink": "the verdict \"the dataset link this row belongs to is gone\"",
	},
}

// enclosingFunc returns the name of the function a line belongs to, assuming Go's
// layout of one top-level `func` per block and no method-value tricks in these
// files. It is enough to attribute a call site to a rule.
func enclosingFunc(lines []string, at int) string {
	for index := at; index >= 0; index-- {
		line := strings.TrimSpace(lines[index])
		if !strings.HasPrefix(line, "func ") {
			continue
		}
		rest := strings.TrimPrefix(line, "func ")
		if strings.HasPrefix(rest, "(") {
			if close := strings.Index(rest, ")"); close >= 0 {
				rest = strings.TrimSpace(rest[close+1:])
			}
		}
		if open := strings.Index(rest, "("); open >= 0 {
			rest = rest[:open]
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

func goSourceFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if len(files) == 0 {
		t.Fatalf("no Go sources under %s: the gate would pass vacuously", root)
	}
	return files
}

// TestQueueRowsHaveOneWriter fails for a new writer, a moved writer, and for the
// old per-document UPDATE coming back.
func TestQueueRowsHaveOneWriter(t *testing.T) {
	allowed := map[string]map[string]string{
		"internal/service/parse_task_projection.go": queueRowWriter["parse_task_projection.go"],
		"internal/service/dataset_incremental.go":   queueRowWriter["dataset_incremental.go"],
		"internal/service/tasks.go":                 queueRowWriter["tasks.go"],
	}
	sites := 0
	for _, path := range goSourceFiles(t, "../../internal") {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		source := string(raw)
		if strings.Contains(source, "SyncParseTask") {
			t.Errorf("%s mentions SyncParseTask: the per-document writer was removed in doc/369 §3 because a writer keyed by doc_id cannot know which rows it may touch. Rows are projected from docs/369's single derivation instead.", path)
		}
		if !strings.Contains(source, "Store.UpdateTask(") {
			continue
		}
		lines := strings.Split(source, "\n")
		slashed := strings.ReplaceAll(path, "\\", "/")
		relative := slashed
		if index := strings.Index(slashed, "internal/"); index >= 0 {
			relative = slashed[index:]
		}
		for index, line := range lines {
			if !strings.Contains(line, "Store.UpdateTask(") {
				continue
			}
			sites++
			function := enclosingFunc(lines, index)
			byFile, ok := allowed[relative]
			if !ok {
				t.Errorf("%s:%d writes a queue row from %s: a queue row is written by %s only (doc/369 §3)", relative, index+1, function, describeAllowedWriters(allowed))
				continue
			}
			rule, ok := byFile[function]
			if !ok {
				t.Errorf("%s:%d writes a queue row from %s: inside this file only %s may write, because %s", relative, index+1, function, describeFunctions(byFile), describeRules(byFile))
				continue
			}
			t.Logf("%s:%d %s — %s", relative, index+1, function, rule)
		}
	}
	if sites != 3 {
		t.Fatalf("found %d queue-row writes across internal/, want exactly 3: one projection, one upload failure, one removed link. If this number moved, say which rule the new writer belongs to.", sites)
	}
}

func describeAllowedWriters(allowed map[string]map[string]string) string {
	names := make([]string, 0, len(allowed))
	for path := range allowed {
		names = append(names, path)
	}
	return strings.Join(names, ", ")
}

func describeFunctions(byFile map[string]string) string {
	names := make([]string, 0, len(byFile))
	for name := range byFile {
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

func describeRules(byFile map[string]string) string {
	lines := make([]string, 0, len(byFile))
	for name, rule := range byFile {
		lines = append(lines, name+" = "+rule)
	}
	return strings.Join(lines, "; ")
}

// TestParseTaskProjectionDerivesOnce pins the second half of the shape: the writer
// copies a verdict, it does not compute one. A `model.TaskStatus` constant appearing
// below the writer's signature means a second derivation was reintroduced next to
// the writer, which is precisely the drift this file exists to prevent.
func TestParseTaskProjectionDerivesOnce(t *testing.T) {
	raw, err := os.ReadFile("parse_task_projection.go")
	if err != nil {
		t.Fatalf("read parse_task_projection.go: %v", err)
	}
	source := string(raw)
	corpus, err := serviceCorpus()
	if err != nil {
		t.Fatalf("read the service package: %v", err)
	}
	writer := strings.Index(source, "func (s *Service) projectParseTasks(")
	if writer < 0 {
		t.Fatal("projectParseTasks is gone: the projection has no writer")
	}
	if tail := source[writer:]; strings.Contains(tail, "model.TaskStatus") {
		t.Error("the projection writer mentions a model.TaskStatus constant: statuses are derived by projectParseTask, and the writer only copies the result (doc/369 §2)")
	}
	calls := strings.Count(source, "projectParseTask(") - strings.Count(source, "func projectParseTask(")
	if calls != 1 {
		t.Errorf("projectParseTask is called %d times from the projection file, want exactly 1: one derivation, one writer", calls)
	}
	// The open set is a model function, and the query that selects rows must use
	// it: an inline IN ('queued','running') is the same drift one level down, and
	// it would let the reader and the writer disagree again.
	repository, err := os.ReadFile("../repository/m2.go")
	if err != nil {
		t.Fatalf("read ../repository/m2.go: %v", err)
	}
	query := functionBody(string(repository), "func (s *store) ListOpenParseTasksByDataset(")
	if query == "" {
		t.Fatal("ListOpenParseTasksByDataset is gone from the repository: the projection has nothing to read")
	}
	if !strings.Contains(query, "model.OpenTaskStatuses()") {
		t.Error("ListOpenParseTasksByDataset does not filter by model.OpenTaskStatuses(): a terminal row is somebody's verdict and the projection may not move it")
	}
	// Every sentence in the closed set must be produced by a branch that uses its
	// constant, not by a literal that happens to match. A dead constant would mean a
	// branch was rewritten to inline prose. The corpus is the whole package, because
	// the link sweep's sentence lives in tasks.go — one closed set, two files.
	for _, constant := range []string{
		"parseTaskDetailDocumentMissing",
		"parseTaskDetailRetiredReplaced",
		"parseTaskDetailRetiredTombstoned",
		"parseTaskDetailRetiredDeleted",
		"parseTaskDetailFailedUnattributed",
		"parseTaskDetailNeedsReviewPrefix",
		"parseTaskDetailNeedsReviewUnattributed",
		"parseTaskDetailDatasetLinkRemoved",
	} {
		if strings.Count(corpus, constant) < 2 {
			t.Errorf("constant %s is declared but never used: the closed set of queue sentences must be spelled by its constants", constant)
		}
	}
}

// serviceCorpus concatenates the package's non-test sources, so a rule that is
// allowed to live in a second file is still counted once.
func serviceCorpus() (string, error) {
	entries, err := os.ReadDir(".")
	if err != nil {
		return "", err
	}
	var corpus strings.Builder
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			return "", err
		}
		corpus.WriteString(string(raw))
		corpus.WriteString("\n")
	}
	return corpus.String(), nil
}

// functionBody returns the source of one top-level function, from its signature to
// the closing brace at column zero, or "" when the function is not there.
func functionBody(source, signature string) string {
	start := strings.Index(source, signature)
	if start < 0 {
		return ""
	}
	lines := strings.Split(source[start:], "\n")
	for index, line := range lines {
		if index > 0 && line == "}" {
			return strings.Join(lines[:index+1], "\n")
		}
	}
	return ""
}
