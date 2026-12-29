package main

import "testing"

// TestRecordScanVisitKeepsTheShallowestDepth pins the analyzer rule that a shared callee
// visited at the depth boundary (3) can still be expanded by a later, shallower path.
// Before this rule the second visit was skipped and the error codes only the shallow path
// could see vanished from the published contract (regressed GET /knowledge-ops/trace-runs/{id}
// losing 401).
func TestRecordScanVisitKeepsTheShallowestDepth(t *testing.T) {
	first := &funcUnit{}
	second := &funcUnit{}
	visited := map[*funcUnit]int{}

	if !recordScanVisit(visited, first, 3) {
		t.Fatal("first visit at the depth boundary must be allowed")
	}
	if recordScanVisit(visited, first, 3) {
		t.Fatal("revisiting at the same depth must be pruned")
	}
	if recordScanVisit(visited, first, 4) {
		t.Fatal("revisiting deeper must be pruned")
	}
	if !recordScanVisit(visited, first, 2) {
		t.Fatal("a shallower revisit must be allowed to expand the function")
	}
	if visited[first] != 2 {
		t.Fatalf("recorded depth = %d, want the shallowest 2", visited[first])
	}
	if recordScanVisit(visited, first, 2) {
		t.Fatal("a second visit at the new shallowest depth must be pruned again")
	}
	if !recordScanVisit(visited, second, 0) {
		t.Fatal("a different function must be independent of the first")
	}
}
