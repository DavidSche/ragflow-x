package service

import (
	"embed"
	"encoding/json"
	"io/fs"
	"strings"
	"sync"

	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// The shipped agent canvases (doc/276 §8.3). One file per builtin scenario
// template, keyed by template key, authored from a canvas that ran on the target
// engine (begin -> retrieval -> llm -> message, execution graph plus the editor
// layout so the canvas opens editable instead of blank).
//
//go:embed scenario_canvas/agent-*.json
var builtinScenarioCanvasFiles embed.FS

var (
	builtinScenarioCanvasOnce  sync.Once
	builtinScenarioCanvasCache map[string]map[string]interface{}
)

// builtinScenarioCanvas returns a private copy of one shipped canvas, or nil when
// the template ships none. Callers may write through the result: instantiation
// binds the workspace's datasets into it.
func builtinScenarioCanvas(key string) map[string]interface{} {
	builtinScenarioCanvasOnce.Do(loadBuiltinScenarioCanvases)
	return cloneScenarioCanvas(builtinScenarioCanvasCache[key])
}

const builtinScenarioCanvasDir = "scenario_canvas"
const builtinScenarioCanvasPrefix = "agent-"

func loadBuiltinScenarioCanvases() {
	builtinScenarioCanvasCache = map[string]map[string]interface{}{}
	entries, err := fs.ReadDir(builtinScenarioCanvasFiles, builtinScenarioCanvasDir)
	if err != nil {
		logger.Warn("builtin scenario canvases are unreadable", "error", err)
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		key := strings.TrimSuffix(strings.TrimPrefix(name, builtinScenarioCanvasPrefix), ".json")
		raw, err := builtinScenarioCanvasFiles.ReadFile(builtinScenarioCanvasDir + "/" + name)
		if err != nil {
			logger.Warn("builtin scenario canvas is unreadable", "file", name, "error", err)
			continue
		}
		var canvas map[string]interface{}
		if err := json.Unmarshal(raw, &canvas); err != nil {
			// A broken canvas must not be silently dropped: validation refuses the
			// pack that references it, so the seed fails loudly instead of seeding
			// a template whose agent form is advertised but unusable.
			logger.Warn("builtin scenario canvas is not a valid JSON document", "file", name, "error", err)
			continue
		}
		builtinScenarioCanvasCache[key] = canvas
	}
}
