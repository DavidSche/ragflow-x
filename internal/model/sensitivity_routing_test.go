package model

import "testing"

// TestCanonicalSensitivityRankFreezesFiveLevelVocabulary pins doc/develop/434
// F3-01: one canonical five-level rank function, exact canonical spellings
// (trimmed, case-insensitive), and ok=false for empty/unknown/legacy values.
func TestCanonicalSensitivityRankFreezesFiveLevelVocabulary(t *testing.T) {
	cases := []struct {
		raw  string
		rank int
	}{
		{"public", 0},
		{" internal ", 1},
		{"RESTRICTED", 2},
		{"Confidential", 3},
		{"top_secret", 4},
	}
	for _, tc := range cases {
		rank, ok := CanonicalSensitivityRank(tc.raw)
		if !ok || rank != tc.rank {
			t.Errorf("CanonicalSensitivityRank(%q) = %d,%v want %d,true", tc.raw, rank, ok, tc.rank)
		}
	}
	for _, raw := range []string{"", "   ", "default", "secret", "top-secret", "internal(1)"} {
		if rank, ok := CanonicalSensitivityRank(raw); ok {
			t.Errorf("CanonicalSensitivityRank(%q) = %d,true want ok=false", raw, rank)
		}
	}
}

// TestSensitivityAdaptersFailClosedAtTopSecret pins F3-02: the routing and
// document-governance rank adapters converge on CanonicalSensitivityRank and
// fail closed at rank 4 (never the old fail-open rank 0).
func TestSensitivityAdaptersFailClosedAtTopSecret(t *testing.T) {
	for _, raw := range []string{"", "  ", "mystery", "legacy-level"} {
		if got := SensitivityRank(raw); got != 4 {
			t.Errorf("SensitivityRank(%q) = %d, want 4", raw, got)
		}
		if got := GovernanceLevelRank(raw); got != 4 {
			t.Errorf("GovernanceLevelRank(%q) = %d, want 4", raw, got)
		}
	}
	// Legacy stored public/restricted document values remain readable through
	// the canonical five-level scale.
	if got := GovernanceLevelRank("public"); got != 0 {
		t.Errorf("GovernanceLevelRank(public) = %d, want 0", got)
	}
	if got := GovernanceLevelRank("restricted"); got != 2 {
		t.Errorf("GovernanceLevelRank(restricted) = %d, want 2", got)
	}
	if got := GovernanceLevelRank("top_secret"); got != 4 {
		t.Errorf("GovernanceLevelRank(top_secret) = %d, want 4", got)
	}
}

// TestSensitivityRoutingPolicyVersionIsV2 pins F3-04: new evidence carries
// sensitivity-routing.v2.
func TestSensitivityRoutingPolicyVersionIsV2(t *testing.T) {
	if SensitivityRoutingPolicyVersion != "sensitivity-routing.v2" {
		t.Fatalf("SensitivityRoutingPolicyVersion = %q, want sensitivity-routing.v2", SensitivityRoutingPolicyVersion)
	}
}
