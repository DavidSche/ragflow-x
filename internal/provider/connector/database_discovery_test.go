package connector

import "testing"

// TestTableKindSpeaksTheDocumentedVocabulary pins the translation the API contract
// depends on (`interface.go` TableInfo.Kind: "table" | "view"). The provider used to
// lower-case the source's own wording, which shipped "base table" to every client —
// a value no consumer switching on the documented kind matches. This runs without a
// database because the defect was in the translation, not in the catalog.
func TestTableKindSpeaksTheDocumentedVocabulary(t *testing.T) {
	cases := []struct {
		reported string
		want     string
		ok       bool
	}{
		// Both dialects spell an ordinary table 'BASE TABLE' in information_schema.
		{"BASE TABLE", "table", true},
		{"base table", "table", true},
		{" TABLE ", "table", true},
		{"VIEW", "view", true},
		{"view", "view", true},
		// A word we cannot classify must not become a kind on the wire.
		{"FOREIGN TABLE", "", false},
		{"SYSTEM VIEW", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := tableKind(c.reported)
		if got != c.want || ok != c.ok {
			t.Fatalf("tableKind(%q) = %q/%v, want %q/%v", c.reported, got, ok, c.want, c.ok)
		}
	}
}
