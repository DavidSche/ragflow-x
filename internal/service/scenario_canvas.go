package service

import (
	"strconv"
	"strings"
)

// A scenario template's agent form ships a canvas that answers from the knowledge
// base the user picks in the wizard. The canvas is authored per template
// (doc/276 §8.3), so its knowledge nodes cannot hard-code dataset ids: the ids
// only exist once a workspace selected its scope. These helpers find those nodes
// and point them at the caller's selection at instantiation time.
//
// Only the template path uses them. A caller that passes its own `agent_dsl` owns
// its kb_ids and is never rewritten.

// scenarioCanvasKnowledgeComponents is the set of node types that read from a
// dataset, spelled the way engine canvases spell them (aliases included); it is
// the same set validateCanvasDSL whitelists.
var scenarioCanvasKnowledgeComponents = map[string]bool{
	"retrieval":         true,
	"searchmydataset":   true,
	"search_my_dataset": true,
	"search_my_dateset": true, // upstream compatibility alias (sic)
}

// scenarioCanvasLLMComponents is the set of node types that call a chat model.
var scenarioCanvasLLMComponents = map[string]bool{
	"llm": true,
}

// scenarioCanvasNode is one node of a canvas DSL pulled out of its container, with
// its params map kept by reference so callers can write through it.
type scenarioCanvasNode struct {
	ID        string
	Component string
	Params    map[string]interface{}
}

// scenarioCanvasNodes enumerates the nodes of a canvas. `components` is an
// id-keyed object in the fixture canvases and an array in some imported ones;
// validateCanvasDSL accepts both, so both are walked here.
func scenarioCanvasNodes(dsl map[string]interface{}) []scenarioCanvasNode {
	switch components := dsl["components"].(type) {
	case []interface{}:
		nodes := make([]scenarioCanvasNode, 0, len(components))
		for i, entry := range components {
			if node, ok := scenarioCanvasNodeAt(strconv.Itoa(i), entry); ok {
				nodes = append(nodes, node)
			}
		}
		return nodes
	case map[string]interface{}:
		nodes := make([]scenarioCanvasNode, 0, len(components))
		for id, entry := range components {
			if node, ok := scenarioCanvasNodeAt(id, entry); ok {
				nodes = append(nodes, node)
			}
		}
		return nodes
	}
	return nil
}

func scenarioCanvasNodeAt(id string, entry interface{}) (scenarioCanvasNode, bool) {
	value, ok := entry.(map[string]interface{})
	if !ok {
		return scenarioCanvasNode{}, false
	}
	obj, ok := value["obj"].(map[string]interface{})
	if !ok {
		return scenarioCanvasNode{}, false
	}
	name, _ := obj["component_name"].(string)
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return scenarioCanvasNode{}, false
	}
	params, _ := obj["params"].(map[string]interface{})
	return scenarioCanvasNode{ID: id, Component: name, Params: params}, true
}

// scenarioCanvasKnowledgeNodes returns the knowledge readers of a canvas.
func scenarioCanvasKnowledgeNodes(dsl map[string]interface{}) []scenarioCanvasNode {
	all := scenarioCanvasNodes(dsl)
	out := make([]scenarioCanvasNode, 0, len(all))
	for _, node := range all {
		if scenarioCanvasKnowledgeComponents[node.Component] {
			out = append(out, node)
		}
	}
	return out
}

// scenarioCanvasReadsKnowledge reports whether the canvas answers from a dataset
// at all. A canvas that never reads knowledge needs no dataset, so the
// instantiation path must not demand one.
func scenarioCanvasReadsKnowledge(dsl map[string]interface{}) bool {
	return len(scenarioCanvasKnowledgeNodes(dsl)) > 0
}

// scenarioCanvasDatasetIDs reads a knowledge node's `kb_ids`, however it was
// authored: JSON decoding yields []interface{}, Go-authored canvases use []string,
// and a legacy single id is a plain string.
func scenarioCanvasDatasetIDs(params map[string]interface{}) []string {
	if params == nil {
		return nil
	}
	var raw []string
	switch value := params["kb_ids"].(type) {
	case []interface{}:
		for _, item := range value {
			if text, ok := item.(string); ok {
				raw = append(raw, text)
			}
		}
	case []string:
		raw = value
	case string:
		raw = []string{value}
	}
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		if strings.TrimSpace(id) != "" {
			out = append(out, id)
		}
	}
	return out
}

// bindScenarioCanvasDatasets writes the caller's dataset ids into every knowledge
// node that has none, and returns the ids of the nodes it wrote. An id list the
// template author already wrote is left alone: the author named a specific dataset
// on purpose, and silently replacing it is the "caller overrides the template"
// drift doc/228 T7.0 forbids.
func bindScenarioCanvasDatasets(dsl map[string]interface{}, datasetIDs []string) []string {
	if len(datasetIDs) == 0 {
		return nil
	}
	bound := make([]string, 0, 4)
	for _, node := range scenarioCanvasKnowledgeNodes(dsl) {
		if node.Params == nil || len(scenarioCanvasDatasetIDs(node.Params)) > 0 {
			continue
		}
		node.Params["kb_ids"] = scenarioCanvasStringList(datasetIDs)
		bound = append(bound, node.ID)
	}
	bindScenarioCanvasGraphDatasets(dsl, bound, datasetIDs)
	return bound
}

// scenarioCanvasStringList widens an id list into the []interface{} shape a JSON
// canvas carries, so every binding writes the same JSON type.
func scenarioCanvasStringList(values []string) []interface{} {
	out := make([]interface{}, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

// bindScenarioCanvasGraphDatasets mirrors the bound ids into the canvas editor's
// copy of the same node (see scenarioCanvasGraphForms for why both copies exist).
func bindScenarioCanvasGraphDatasets(dsl map[string]interface{}, bound []string, datasetIDs []string) {
	if len(datasetIDs) == 0 {
		return
	}
	for _, form := range scenarioCanvasGraphForms(dsl, bound) {
		if len(scenarioCanvasDatasetIDs(form)) > 0 {
			continue
		}
		form["kb_ids"] = scenarioCanvasStringList(datasetIDs)
	}
}

// bindScenarioCanvasModel writes the tenant's chat model into every LLM node that
// names none, and returns the ids of the nodes it wrote.
//
// A built-in canvas cannot author a model: which chat model a workspace runs on is
// a tenant setting, and the shipped document is shared by every deployment. The
// engine does not fall back to that setting for an agent canvas — it rejects the
// run with `invalid param "model_id": required`, which reaches the user as an
// error bubble on the first question (live 151, 2026-12-12). An llm_id the author
// (or the caller's own agent_dsl) already wrote is left alone, same rule as kb_ids.
func bindScenarioCanvasModel(dsl map[string]interface{}, modelID string) []string {
	if strings.TrimSpace(modelID) == "" {
		return nil
	}
	bound := make([]string, 0, 2)
	for _, node := range scenarioCanvasNodes(dsl) {
		if !scenarioCanvasLLMComponents[node.Component] || node.Params == nil {
			continue
		}
		if existing, _ := node.Params["llm_id"].(string); strings.TrimSpace(existing) != "" {
			continue
		}
		node.Params["llm_id"] = modelID
		bound = append(bound, node.ID)
	}
	for _, form := range scenarioCanvasGraphForms(dsl, bound) {
		if existing, _ := form["llm_id"].(string); strings.TrimSpace(existing) != "" {
			continue
		}
		form["llm_id"] = modelID
	}
	return bound
}

// scenarioCanvasGraphForms returns the canvas editor's copy of each named node's
// params, creating `data.form` where the document has none.
//
// A canvas document carries its params twice: `components` is what the runtime
// executes, `graph.nodes[].data.form` is what the canvas editor draws and writes
// back. Writing only the first showed an agent that answers from a knowledge base
// next to a Knowledge node with no dataset selected — and the editor roundtrip
// would then persist that empty scope. Matching is by node id: a canvas whose
// graph ids differ from its component keys is left alone, because guessing a
// pairing is worse than the stale copy.
func scenarioCanvasGraphForms(dsl map[string]interface{}, ids []string) []map[string]interface{} {
	if len(ids) == 0 {
		return nil
	}
	graph, _ := dsl["graph"].(map[string]interface{})
	nodes, _ := graph["nodes"].([]interface{})
	if len(nodes) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make([]map[string]interface{}, 0, len(ids))
	for _, entry := range nodes {
		node, _ := entry.(map[string]interface{})
		id, _ := node["id"].(string)
		if !wanted[id] {
			continue
		}
		data, _ := node["data"].(map[string]interface{})
		if data == nil {
			data = map[string]interface{}{}
			node["data"] = data
		}
		form, _ := data["form"].(map[string]interface{})
		if form == nil {
			form = map[string]interface{}{}
			data["form"] = form
		}
		out = append(out, form)
	}
	return out
}

// unboundScenarioCanvasNodes lists the knowledge nodes that still have no dataset
// after binding — the canvases that would reach the engine with an empty knowledge
// scope and fail there with a message the operator cannot act on.
func unboundScenarioCanvasNodes(dsl map[string]interface{}) []string {
	out := make([]string, 0, 4)
	for _, node := range scenarioCanvasKnowledgeNodes(dsl) {
		if len(scenarioCanvasDatasetIDs(node.Params)) > 0 {
			continue
		}
		out = append(out, node.ID)
	}
	return out
}

// cloneScenarioJSON deep-copies a JSON value tree. The builtin canvases are
// decoded once and shared by every workspace, and instantiation writes the
// caller's dataset ids into the knowledge nodes, so a shared tree must be copied
// before anyone writes through it (otherwise the first workspace's selection
// leaks into the next).
func cloneScenarioJSON(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			out[key] = cloneScenarioJSON(item)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(typed))
		for index, item := range typed {
			out[index] = cloneScenarioJSON(item)
		}
		return out
	default:
		return value
	}
}

// cloneScenarioCanvas copies a canvas DSL document.
func cloneScenarioCanvas(dsl map[string]interface{}) map[string]interface{} {
	if dsl == nil {
		return nil
	}
	cloned, _ := cloneScenarioJSON(dsl).(map[string]interface{})
	return cloned
}
