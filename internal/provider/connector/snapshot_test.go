package connector

import (
	"strings"
	"testing"
)

// TestKeyTupleEncodingDoesNotCollide pins the collision the length prefix exists
// to prevent (doc/306 §8.6 rule 2): concatenating primary keys without one makes
// ("ab","c") and ("a","bc") the same bytes, so a scan of one row would satisfy the
// proof of another row's existence.
func TestKeyTupleEncodingDoesNotCollide(t *testing.T) {
	left := EncodeKeyTuple([]KeyValue{{Type: "string", Value: "ab"}, {Type: "string", Value: "c"}})
	right := EncodeKeyTuple([]KeyValue{{Type: "string", Value: "a"}, {Type: "string", Value: "bc"}})
	if left == right {
		t.Fatalf("primary key tuples collided: %q", left)
	}
	// The type tag participates too: the string "42" and the int64 42 are different
	// rows in a source that has both, and a proof that merged them would under-count.
	if EncodeKeyTuple([]KeyValue{{Type: "string", Value: "42"}}) == EncodeKeyTuple([]KeyValue{{Type: "int64", Value: "42"}}) {
		t.Fatal("a type change did not change the tuple encoding")
	}
}

// TestPrimaryKeySetHashIsOrderIndependentButContentSensitive pins the two halves
// that matter: the same set in a different order is the same proof (pages can be
// de-duplicated in any order), while adding, dropping or swapping a key is not.
func TestPrimaryKeySetHashIsOrderIndependentButContentSensitive(t *testing.T) {
	scope := ScopeHash(SnapshotScope{Provider: "postgresql", Target: "ds", Object: "kb_articles"})
	a := []string{"s:1:1", "s:1:2", "s:1:3"}
	b := []string{"s:1:3", "s:1:1", "s:1:2"}
	if PrimaryKeySetHash(scope, a) != PrimaryKeySetHash(scope, b) {
		t.Fatal("the same set in a different page order produced a different hash")
	}
	if PrimaryKeySetHash(scope, a) == PrimaryKeySetHash(scope, []string{"s:1:1", "s:1:2"}) {
		t.Fatal("a missing key did not change the set hash")
	}
	if PrimaryKeySetHash(scope, a) == PrimaryKeySetHash(scope, []string{"s:1:1", "s:1:2", "s:1:3", "s:1:4"}) {
		t.Fatal("an extra key did not change the set hash")
	}
	// The scope is part of the input: the same rows under a different object must
	// never be able to answer the other object's completeness question.
	other := ScopeHash(SnapshotScope{Provider: "postgresql", Target: "ds", Object: "kb_links"})
	if PrimaryKeySetHash(scope, a) == PrimaryKeySetHash(other, a) {
		t.Fatal("the same key set under a different object produced the same hash")
	}
	// No scope, no proof: a hash without a promise would be a number that always
	// looks comparable.
	if PrimaryKeySetHash("", a) != "" {
		t.Fatal("a key set hash was produced without a scope hash")
	}
}

// TestScopeHashIgnoresEnumerationOrder pins that two runs covering the same scope
// agree even when they listed shards or filters in a different order — otherwise
// every run would produce a new scope and no snapshot could ever be compared.
func TestScopeHashIgnoresEnumerationOrder(t *testing.T) {
	one := ScopeHash(SnapshotScope{
		Provider: "mysql", Target: "ds", Object: "orders",
		Filters: map[string]string{"where": "status <> 'void'", "prefix": "eu/"},
		Shards:  []ScopeShard{{ID: "b", Predicate: "id >= 100"}, {ID: "a", Predicate: "id < 100"}},
	})
	two := ScopeHash(SnapshotScope{
		Provider: "mysql", Target: "ds", Object: "orders",
		Filters: map[string]string{"prefix": "eu/", "where": "status <> 'void'"},
		Shards:  []ScopeShard{{ID: "a", Predicate: "id < 100"}, {ID: "b", Predicate: "id >= 100"}},
	})
	if one != two {
		t.Fatalf("scope hash depends on enumeration order: %s vs %s", one, two)
	}
	if !strings.HasPrefix(one, "snap/v1:") {
		t.Fatal("scope hash is not version-prefixed")
	}
	// A changed predicate but the same shard ids is a different scope: the ids alone
	// are a label, not the coverage.
	three := ScopeHash(SnapshotScope{
		Provider: "mysql", Target: "ds", Object: "orders",
		Filters: map[string]string{"where": "status <> 'void'", "prefix": "eu/"},
		Shards:  []ScopeShard{{ID: "a", Predicate: "id < 50"}, {ID: "b", Predicate: "id >= 100"}},
	})
	if one == three {
		t.Fatal("a changed shard predicate did not change the scope hash")
	}
}
