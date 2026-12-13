package ragflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestLiveCompilationStateObservation pins the two halves of the compile-status
// contract against a live engine:
//
//  1. every kind the OSS engine vocabulary owns answers a readable status row;
//  2. `timeline` — an EE-only kind — is refused with code 102.
//
// Half 2 is the assertion that used to be missing. The probe enumerated a
// superset of kinds and called every refusal an error, so on 1.1.0 it reported
// 15 failures (one per dataset) that were in fact the engine correctly saying
// "this kind does not exist in OSS". Asserting the refusal makes both drifts
// visible: a kind silently disappearing (half 1 goes red) and the engine
// starting to accept timeline while X still fails closed (half 2 goes red).
func TestLiveCompilationStateObservation(t *testing.T) {
	baseURL := os.Getenv("RGX_RAGFLOW_LIVE_BASE_URL")
	if baseURL == "" {
		t.Skip("RGX_RAGFLOW_LIVE_BASE_URL is not set")
	}

	client := NewHTTPClient(baseURL, os.Getenv("RGX_RAGFLOW_LIVE_API_KEY"), 15*time.Second, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	datasets, err := client.ListDatasets(ctx)
	if err != nil {
		t.Fatalf("list live datasets: %v", err)
	}
	if len(datasets) == 0 {
		t.Skip("live compilation state drill requires at least one existing dataset")
	}

	kinds := []string{"", "wiki", "tree", "graph", "mindmap", "pageindex"}
	observedStates := map[string][]string{}
	for _, dataset := range datasets {
		for _, kind := range kinds {
			status, err := client.GetCompilationStatusForKind(ctx, dataset.ID, kind)
			if err != nil {
				t.Errorf("read compilation status dataset=%s kind=%q: %v", dataset.ID, kind, err)
				continue
			}
			key := fmt.Sprintf("state=%s kind=%q", status.State, status.Kind)
			observedStates[key] = append(observedStates[key], fmt.Sprintf(
				"dataset=%s progress=%.2f phase=%q msg=%q inflight=%d backlog=%d error=%q",
				dataset.ID, status.Progress, status.CurrentPhase, status.ProgressMsg,
				status.Inflight, status.Backlog, status.Error,
			))
		}
	}

	// Half 2: the OSS engine must keep refusing a kind it does not own. One
	// dataset is enough — the refusal is a vocabulary check, not a per-dataset
	// state.
	for _, kind := range []string{"timeline"} {
		status, err := client.GetCompilationStatusForKind(ctx, datasets[0].ID, kind)
		if err == nil {
			t.Fatalf("engine accepted kind %q (state=%q, kind=%q) — X still fails closed on it here; "+
				"when the OSS engine grows this kind, revisit compilationEngineOSSAcceptedKinds",
				kind, status.State, status.Kind)
		}
		var upstream *Error
		if !errors.As(err, &upstream) || upstream.Code != 102 {
			t.Fatalf("kind %q must be refused with code 102, got %v", kind, err)
		}
		if !strings.Contains(strings.ToLower(upstream.Message), "unsupported compilation kind") {
			t.Fatalf("kind %q refusal changed wording: %q", kind, upstream.Message)
		}
		t.Logf("live compilation kind boundary: %q refused with code 102 (%s)", kind, upstream.Message)
	}

	states := make([]string, 0, len(observedStates))
	for state := range observedStates {
		states = append(states, state)
	}
	sort.Strings(states)
	for _, state := range states {
		samples := observedStates[state]
		if len(samples) > 3 {
			samples = samples[:3]
		}
		for _, sample := range samples {
			t.Logf("live compilation observation %s; %s", state, sample)
		}
	}
	t.Logf("live compilation state observation complete: datasets=%d states=%d", len(datasets), len(states))
}
