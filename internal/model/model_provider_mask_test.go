package model

import (
	"reflect"
	"testing"
)

// The live defect this pins (observed on 4.151, 2026-11-30): a caller registered a
// vision model by its canonical name `image2text`, and the stored row came back as
// chat. The mask table only knew the list-side spelling `vision`, so the name resolved
// to nothing and maskOrDefault fell back to chat.
func TestModelTypeMaskResolvesBothSpellings(t *testing.T) {
	vision := map[string]int{}
	for _, name := range []string{"vision", "image2text", "img2txt"} {
		vision[name] = ModelTypeMask([]string{name})
	}
	want := ModelTypeVision
	for name, got := range vision {
		if got != want {
			t.Errorf("%q resolved to %d, want %d (vision bit)", name, got, want)
		}
		if unknown := UnknownModelTypes([]string{name}); len(unknown) != 0 {
			t.Errorf("%q reported as unknown: %v", name, unknown)
		}
	}

	asr := map[string]int{}
	for _, name := range []string{"asr", "speech2text", "stt"} {
		asr[name] = ModelTypeMask([]string{name})
	}
	for name, got := range asr {
		if got != ModelTypeASR {
			t.Errorf("%q resolved to %d, want %d (asr bit)", name, got, ModelTypeASR)
		}
	}
}

// Control case: an unknown name must be reportable, not silently swallowed. This is
// what turns "stored as chat" from an invisible default into a refusal.
func TestUnknownModelTypesNamesWhatItDidNotUnderstand(t *testing.T) {
	if got := UnknownModelTypes([]string{"chat", "vision"}); len(got) != 0 {
		t.Fatalf("known names reported as unknown: %v", got)
	}
	got := UnknownModelTypes([]string{"chat", "vision2", "image-to-text"})
	if want := []string{"vision2", "image-to-text"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unknown names = %v, want %v", got, want)
	}
	if mask := ModelTypeMask([]string{"vision2"}); mask != 0 {
		t.Fatalf("an unknown name contributed mask %d, want 0", mask)
	}
	// An empty list is "unspecified", not a typo: it must not be reported as unknown.
	if got := UnknownModelTypes(nil); len(got) != 0 {
		t.Fatalf("nil reported as unknown: %v", got)
	}
}

// A mixed list keeps the known bits and still names the rest, so a caller that only
// checked the mask would see 8 and believe everything was understood.
func TestMixedListKeepsKnownBitsAndNamesTheRest(t *testing.T) {
	mask := ModelTypeMask([]string{"image2text", "nonsense"})
	if mask != ModelTypeVision {
		t.Fatalf("mask = %d, want %d", mask, ModelTypeVision)
	}
	if got := UnknownModelTypes([]string{"image2text", "nonsense"}); !reflect.DeepEqual(got, []string{"nonsense"}) {
		t.Fatalf("unknown = %v, want [nonsense]", got)
	}
}
