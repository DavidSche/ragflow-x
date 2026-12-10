package connector

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// Snapshot scope and completeness hashes (doc/306 §6.2.1 / §8.6).
//
// Two hashes answer two different questions, and mixing them is how a proof turns
// into a number that looks like one:
//
//	scope_hash            "what did this run promise to cover?"
//	primary_key_set_hash  "which rows did it actually see, in that scope?"
//
// A deletion needs both, because either one alone can be satisfied by a run that
// scanned nothing at all.

// snapshotHashPrefix versions the encoding. A future change to the byte layout is
// a new prefix, so every stored hash becomes visibly stale instead of silently
// comparable with hashes produced by a different algorithm.
const snapshotHashPrefix = "snap/v1:"

// ScopeShard is one independently-scannable slice of a scope. The union of the
// shards must be exactly the scope: a shard that is missing, or one that overlaps
// without being de-duplicated, is a gap or a double count, and both make the
// primary-key set impossible to recompute.
type ScopeShard struct {
	ID        string `json:"id"`
	Predicate string `json:"predicate"`
}

// SnapshotScope is the promise side of the proof. `Filters` is a sorted-by-key map
// so the hash does not depend on Go map iteration, and `Shards` is hashed in ID
// order for the same reason: two runs covering the same scope must agree even if
// they enumerated it differently.
type SnapshotScope struct {
	Provider string            `json:"provider"`
	Target   string            `json:"target"`
	Object   string            `json:"object"`
	Filters  map[string]string `json:"filters,omitempty"`
	Shards   []ScopeShard      `json:"shards,omitempty"`
}

// KeyValue is one decoded source value of a primary key. `Type` is the value type
// the source reported (`int64`, `string`, `datetime`, `decimal`, `uuid`, `binary`),
// not a Go type: the hash must be recomputable by an operator reading the source.
type KeyValue struct {
	Type  string
	Value string
}

// EncodeKeyTuple renders one row's primary key as `type:length:value` per column,
// joined by `|`.
//
// The length prefix is the whole point: without it, the tuples ("ab", "c") and
// ("a", "bc") concatenate to the same bytes, so a scan that saw one row would
// satisfy the proof of the other. The separator is a byte that cannot appear in a
// length-prefixed segment, so the encoding is unambiguous by construction rather
// than by escaping rules.
func EncodeKeyTuple(values []KeyValue) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		parts = append(parts, fmt.Sprintf("%s:%d:%s", v.Type, len(v.Value), v.Value))
	}
	return strings.Join(parts, "|")
}

// PrimaryKeySetHash is `sha256(scope_hash || tuple_count || sorted_tuple_stream)`
// (doc/306 §8.6 rule 2).
//
// Sorting is by byte order, not by the database's collation: `ORDER BY` on a table
// with a locale-aware collation answers a different question than "are these the
// same set of keys", and the two disagree exactly on the sources where identity
// matters. Duplicates are *not* removed here — a duplicate tuple is a pagination
// defect, and silently de-duplicating it would hide the very failure the hash is
// meant to expose. The caller compares `DistinctPKCount` against its own row count.
func PrimaryKeySetHash(scopeHash string, tuples []string) string {
	if scopeHash == "" {
		return ""
	}
	sorted := make([]string, len(tuples))
	copy(sorted, tuples)
	sort.Strings(sorted)
	h := sha256.New()
	h.Write([]byte(snapshotHashPrefix))
	h.Write([]byte(scopeHash))
	_, _ = fmt.Fprintf(h, "\x00%d\x00", len(sorted))
	for _, t := range sorted {
		_, _ = fmt.Fprintf(h, "%d:%s", len(t), t)
	}
	return snapshotHashPrefix + hex.EncodeToString(h.Sum(nil))
}

// ScopeHash is the canonical hash of a scope. It is deliberately computed from the
// structured scope and not from the text of the SQL that happened to run: a query
// string contains the page size and the keyset position, so hashing it would make
// every page a different scope.
func ScopeHash(scope SnapshotScope) string {
	h := sha256.New()
	h.Write([]byte(snapshotHashPrefix))
	_, _ = fmt.Fprintf(h, "provider=%d:%s\x00", len(scope.Provider), scope.Provider)
	_, _ = fmt.Fprintf(h, "target=%d:%s\x00", len(scope.Target), scope.Target)
	_, _ = fmt.Fprintf(h, "object=%d:%s\x00", len(scope.Object), scope.Object)
	for _, k := range sortedKeys(scope.Filters) {
		v := scope.Filters[k]
		_, _ = fmt.Fprintf(h, "f=%d:%s=%d:%s\x00", len(k), k, len(v), v)
	}
	shards := make([]ScopeShard, len(scope.Shards))
	copy(shards, scope.Shards)
	sort.Slice(shards, func(i, j int) bool { return shards[i].ID < shards[j].ID })
	for _, s := range shards {
		_, _ = fmt.Fprintf(h, "s=%d:%s|%d:%s\x00", len(s.ID), s.ID, len(s.Predicate), s.Predicate)
	}
	return snapshotHashPrefix + hex.EncodeToString(h.Sum(nil))
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// PrimaryKeySetReporter is implemented by providers that can name the primary key
// of every row they published in this run.
//
// It is an optional interface for the same reason ScanStatsReporter is: a
// filesystem provider has no primary keys and must not be forced to invent them,
// and a provider that silently omits the method is visible as an empty set rather
// than as a compile error at a distance. An empty report from a provider that does
// implement it means "this source has no stable identity", which the runtime
// records as `primary_key_set_hash` absent — and an absent proof blocks deletion.
type PrimaryKeySetReporter interface {
	ScannedPrimaryKeys() []string
}

// ScannedPrimaryKeysOf returns the encoded primary key tuples of one run, or nil.
func ScannedPrimaryKeysOf(p Provider) []string {
	if r, ok := p.(PrimaryKeySetReporter); ok {
		return r.ScannedPrimaryKeys()
	}
	return nil
}

// SnapshotModeFor names what a run covers. Today every provider re-enumerates its
// whole scope each run — the cursor remembers revisions, not a keyset position —
// so the honest mode is `full` on the first run and `reconcile` afterwards: the
// run is re-reading the scope in order to decide what is gone.
//
// `incremental` is deliberately not chosen here. It will belong to the `since`
// watermarks of T18, which walk a window rather than the scope, and a windowed run
// must never produce deletions (doc/306 §8.6). Naming the mode from the truth of
// today's scan is what keeps that rule enforceable later.
func SnapshotModeFor(cursorKeys int) string {
	if cursorKeys == 0 {
		return model.SnapshotModeFull
	}
	return model.SnapshotModeReconcile
}
