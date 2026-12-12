package service

import (
	"math"
	"testing"
)

// canvasWithNodes builds the id-keyed canvas shape the engine returns.
func canvasWithNodes(nodes map[string]map[string]interface{}) map[string]interface{} {
	components := map[string]interface{}{}
	for id, node := range nodes {
		components[id] = map[string]interface{}{"obj": node}
	}
	return map[string]interface{}{"components": components}
}

func knowledgeNode(componentName string, kbIDs interface{}) map[string]interface{} {
	params := map[string]interface{}{"retrieval_from": "dataset", "top_n": 8}
	if kbIDs != nil {
		params["kb_ids"] = kbIDs
	}
	return map[string]interface{}{"component_name": componentName, "params": params}
}

// TestScenarioCanvasNodesReadsBothContainerShapes keeps the walker honest: the
// fixture canvases key `components` by node id, imported ones use an array, and
// both reach the same knowledge node.
func TestScenarioCanvasNodesReadsBothContainerShapes(t *testing.T) {
	keyed := canvasWithNodes(map[string]map[string]interface{}{
		"begin": {"component_name": "Begin", "params": map[string]interface{}{}},
		"retr":  knowledgeNode("Retrieval", nil),
	})
	if nodes := scenarioCanvasKnowledgeNodes(keyed); len(nodes) != 1 || nodes[0].ID != "retr" {
		t.Fatalf("keyed canvas knowledge nodes=%v, want [retr]", nodes)
	}

	arrayed := map[string]interface{}{"components": []interface{}{
		map[string]interface{}{"obj": map[string]interface{}{"component_name": "Begin", "params": map[string]interface{}{}}},
		map[string]interface{}{"obj": map[string]interface{}{"component_name": "SearchMyDataset", "params": map[string]interface{}{}}},
	}}
	if nodes := scenarioCanvasKnowledgeNodes(arrayed); len(nodes) != 1 || nodes[0].ID != "1" {
		t.Fatalf("array canvas knowledge nodes=%v, want the node at index 1", nodes)
	}
	if !scenarioCanvasReadsKnowledge(arrayed) {
		t.Fatal("an array canvas with a knowledge node must read knowledge")
	}
	if scenarioCanvasReadsKnowledge(map[string]interface{}{"components": map[string]interface{}{
		"begin": map[string]interface{}{"obj": map[string]interface{}{"component_name": "Begin"}},
		"llm": map[string]interface{}{"obj": map[string]interface{}{
			"component_name": "llm", "params": map[string]interface{}{"prompt": "{sys.query}"},
		}},
	}}) {
		t.Fatal("a canvas without a knowledge node must not require a dataset")
	}
}

// TestBindScenarioCanvasDatasetsFillsEmptyScopesOnly is the author-vs-caller
// boundary: an empty kb_ids is the template saying "the caller decides", while a
// written list is a decision the caller must not silently overwrite.
func TestBindScenarioCanvasDatasetsFillsEmptyScopesOnly(t *testing.T) {
	dsl := canvasWithNodes(map[string]map[string]interface{}{
		"retr-empty": knowledgeNode("Retrieval", []interface{}{}),
		"retr-blank": knowledgeNode("Retrieval", []interface{}{"  "}),
		"retr-own":   knowledgeNode("Retrieval", []interface{}{"kb-authored"}),
		"llm":        {"component_name": "llm", "params": map[string]interface{}{"llm_id": ""}},
	})
	bound := bindScenarioCanvasDatasets(dsl, []string{"kb-1", "kb-2"})
	if len(bound) != 2 {
		t.Fatalf("bound nodes=%v, want the two empty scopes", bound)
	}
	if got := unboundScenarioCanvasNodes(dsl); len(got) != 0 {
		t.Fatalf("unbound nodes after binding=%v, want none", got)
	}
	nodes := map[string]scenarioCanvasNode{}
	for _, node := range scenarioCanvasKnowledgeNodes(dsl) {
		nodes[node.ID] = node
	}
	if ids := scenarioCanvasDatasetIDs(nodes["retr-empty"].Params); len(ids) != 2 || ids[0] != "kb-1" {
		t.Fatalf("empty scope not bound: %v", ids)
	}
	if ids := scenarioCanvasDatasetIDs(nodes["retr-own"].Params); len(ids) != 1 || ids[0] != "kb-authored" {
		t.Fatalf("authored scope was overwritten: %v", ids)
	}
	if got := scenarioCanvasDatasetIDs(nodes["llm"].Params); got != nil {
		t.Fatalf("a non-knowledge node must not gain kb_ids: %v", got)
	}
}

// canvasWithGraph adds the editor's copy of the same nodes: `graph.nodes[].data.form`
// duplicating each component's params, which is how the engine exports a canvas.
func canvasWithGraph(dsl map[string]interface{}, forms map[string]map[string]interface{}) map[string]interface{} {
	nodes := make([]interface{}, 0, len(forms))
	for id, form := range forms {
		nodes = append(nodes, map[string]interface{}{
			"id": id, "type": "retrievalNode",
			"data": map[string]interface{}{"form": form, "name": id},
		})
	}
	dsl["graph"] = map[string]interface{}{"nodes": nodes, "edges": []interface{}{}}
	return dsl
}

// TestBindScenarioCanvasDatasetsMirrorsTheEditorCopy pins the two-place write. The
// runtime executes `components`; the canvas editor draws and saves back
// `graph.nodes[].data.form`. Binding only the first left an agent answering from a
// knowledge base while its Knowledge node showed no dataset selected.
func TestBindScenarioCanvasDatasetsMirrorsTheEditorCopy(t *testing.T) {
	dsl := canvasWithGraph(
		canvasWithNodes(map[string]map[string]interface{}{
			"retr": knowledgeNode("Retrieval", []interface{}{}),
			"llm":  {"component_name": "llm", "params": map[string]interface{}{}},
		}),
		map[string]map[string]interface{}{
			"retr": {"kb_ids": []interface{}{}, "top_n": 8},
			"llm":  {"llm_id": ""},
		},
	)
	bindScenarioCanvasDatasets(dsl, []string{"kb-1"})

	graph := dsl["graph"].(map[string]interface{})
	forms := map[string]map[string]interface{}{}
	for _, entry := range graph["nodes"].([]interface{}) {
		node := entry.(map[string]interface{})
		forms[node["id"].(string)] = node["data"].(map[string]interface{})["form"].(map[string]interface{})
	}
	if ids := scenarioCanvasDatasetIDs(forms["retr"]); len(ids) != 1 || ids[0] != "kb-1" {
		t.Fatalf("editor copy not bound: %v", ids)
	}
	if _, ok := forms["llm"]["kb_ids"]; ok {
		t.Fatalf("a non-knowledge node must not gain kb_ids: %v", forms["llm"])
	}
}

// TestBindScenarioCanvasModelFillsOnlyTheEmptyLLMNodes pins the model half of the
// binding. The engine does not fall back to the tenant default chat model for an
// agent canvas: an LLM node with an empty llm_id answers the first question with
// `invalid param "model_id": required`. An llm_id the author already wrote stays
// untouched, and non-LLM nodes are never given one.
func TestBindScenarioCanvasModelFillsOnlyTheEmptyLLMNodes(t *testing.T) {
	dsl := canvasWithGraph(
		canvasWithNodes(map[string]map[string]interface{}{
			"llm":        {"component_name": "llm", "params": map[string]interface{}{}},
			"llm_pinned": {"component_name": "LLM", "params": map[string]interface{}{"llm_id": "author-model"}},
			"retr":       knowledgeNode("Retrieval", []interface{}{"kb-1"}),
		}),
		map[string]map[string]interface{}{
			"llm":        {"llm_id": ""},
			"llm_pinned": {"llm_id": "author-model"},
			"retr":       {"kb_ids": []interface{}{"kb-1"}},
		},
	)
	bound := bindScenarioCanvasModel(dsl, "tenant-chat-model")
	if len(bound) != 1 || bound[0] != "llm" {
		t.Fatalf("bound nodes = %v, want [llm]", bound)
	}

	params := map[string]map[string]interface{}{}
	for _, node := range scenarioCanvasNodes(dsl) {
		params[node.ID] = node.Params
	}
	if got := params["llm"]["llm_id"]; got != "tenant-chat-model" {
		t.Fatalf("llm node llm_id = %v, want the tenant model", got)
	}
	if got := params["llm_pinned"]["llm_id"]; got != "author-model" {
		t.Fatalf("authored llm_id was overwritten: %v", got)
	}
	if _, ok := params["retr"]["llm_id"]; ok {
		t.Fatalf("a knowledge node must not gain an llm_id: %v", params["retr"])
	}

	// The editor's copy of the same node is what the canvas editor shows and saves
	// back, so it has to carry the model too (see scenarioCanvasGraphForms).
	forms := map[string]map[string]interface{}{}
	for _, entry := range dsl["graph"].(map[string]interface{})["nodes"].([]interface{}) {
		node := entry.(map[string]interface{})
		forms[node["id"].(string)] = node["data"].(map[string]interface{})["form"].(map[string]interface{})
	}
	if got := forms["llm"]["llm_id"]; got != "tenant-chat-model" {
		t.Fatalf("editor copy llm_id = %v, want the tenant model", got)
	}
	if got := forms["llm_pinned"]["llm_id"]; got != "author-model" {
		t.Fatalf("editor copy overwrote an authored llm_id: %v", got)
	}
}

// TestScenarioCanvasDatasetIDsReadsAnyAuthoredShape covers the three shapes a
// kb_ids list arrives in (JSON, Go-authored, legacy single string).
func TestScenarioCanvasDatasetIDsReadsAnyAuthoredShape(t *testing.T) {
	cases := map[string]struct {
		value interface{}
		want  int
	}{
		"json":     {value: []interface{}{"kb-1", "", "kb-2"}, want: 2},
		"go":       {value: []string{"kb-1", " ", "kb-2"}, want: 2},
		"legacy":   {value: "kb-1", want: 1},
		"absent":   {value: nil, want: 0},
		"non-json": {value: 42, want: 0},
	}
	for name, tc := range cases {
		params := map[string]interface{}{}
		if tc.value != nil {
			params["kb_ids"] = tc.value
		}
		if got := scenarioCanvasDatasetIDs(params); len(got) != tc.want {
			t.Errorf("%s: kb_ids=%v, want %d ids", name, got, tc.want)
		}
	}
}

// TestBuiltinCanvasesMirrorTheirPackRetrievalProfile keeps the one copy rule the
// canvases cannot express in code: a canvas is authored next to the pack, but the
// pack's `parameters` is what the chat and search forms run with. When the two
// drift, one template answers from the body of a document in one form and reports
// "the fragments are only titles" in another — found live 2026-12-12, where the
// safe profile's six slots filled with six near-identical title chunks while the
// canvas beside it asked for eight.
func TestBuiltinCanvasesMirrorTheirPackRetrievalProfile(t *testing.T) {
	profiles := scenarioParameterProfiles
	for _, template := range builtinScenarioTemplates {
		template := template
		key := template.Key
		pack := template.Payload.Pack
		if pack == nil {
			t.Fatalf("%s: payload is not an authored pack", key)
		}
		profile, ok := profiles[pack.Application.ProfileSource]
		if !ok {
			t.Fatalf("%s: profileSource %q has no profile", key, pack.Application.ProfileSource)
		}
		nodes := scenarioCanvasKnowledgeNodes(builtinScenarioCanvas(key))
		if len(nodes) == 0 {
			t.Fatalf("%s: agent canvas reads no knowledge, so there is nothing to compare", key)
		}
		for _, node := range nodes {
			if got := nodeInt(node.Params, "top_n"); got != profile.topN {
				t.Errorf("%s/%s: canvas top_n=%d, profile %q says %d", key, node.ID, got, pack.Application.ProfileSource, profile.topN)
			}
			if got := nodeFloat(node.Params, "similarity_threshold"); got != profile.similarityThreshold {
				t.Errorf("%s/%s: canvas similarity_threshold=%v, profile %q says %v", key, node.ID, got, pack.Application.ProfileSource, profile.similarityThreshold)
			}
			if got := nodeFloat(node.Params, "vector_similarity_weight"); got != profile.vectorWeight {
				t.Errorf("%s/%s: canvas vector_similarity_weight=%v, profile %q says %v", key, node.ID, got, pack.Application.ProfileSource, profile.vectorWeight)
			}
			// The pack only carries the vector weight; the keyword side is its
			// complement, and a canvas that adds up to something else is measuring a
			// different retriever than the one the catalog advertises.
			if got := nodeFloat(node.Params, "keywords_similarity_weight"); math.Abs(got+profile.vectorWeight-1) > 1e-9 {
				t.Errorf("%s/%s: keywords_similarity_weight=%v does not complement vector=%v", key, node.ID, got, profile.vectorWeight)
			}
		}
		// The catalog reads the pack, so this pins the pair from the other side: the
		// declared topN a user sees is the one the canvas will actually run.
		if pack.Application.Parameters.TopN != profile.topN {
			t.Errorf("%s: pack parameters topN=%d, profile %q says %d", key, pack.Application.Parameters.TopN, pack.Application.ProfileSource, profile.topN)
		}
		if pack.Application.Parameters.SimilarityThreshold != profile.similarityThreshold {
			t.Errorf("%s: pack parameters similarityThreshold=%v, profile %q says %v", key, pack.Application.Parameters.SimilarityThreshold, pack.Application.ProfileSource, profile.similarityThreshold)
		}
		if pack.Application.Parameters.VectorSimilarityWeight != profile.vectorWeight {
			t.Errorf("%s: pack parameters vectorSimilarityWeight=%v, profile %q says %v", key, pack.Application.Parameters.VectorSimilarityWeight, pack.Application.ProfileSource, profile.vectorWeight)
		}
	}
}

func nodeInt(params map[string]interface{}, key string) int {
	switch value := params[key].(type) {
	case int:
		return value
	case float64:
		return int(value)
	}
	return 0
}

func nodeFloat(params map[string]interface{}, key string) float64 {
	switch value := params[key].(type) {
	case float64:
		return value
	case int:
		return float64(value)
	}
	return 0
}
