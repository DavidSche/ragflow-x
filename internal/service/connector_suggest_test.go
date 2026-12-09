package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// suggestTablesFixture is the shape the endpoint exists for: a table whose
// identity the catalog already knows, one that needs a probe, and a view.
func suggestTablesFixture() []connectorpkg.TableInfo {
	return []connectorpkg.TableInfo{
		{Name: "kb_articles", Kind: "table", EstimatedRows: 186400,
			Columns: []connectorpkg.ColumnInfo{
				{Name: "id", Type: "bigint"}, {Name: "title", Type: "text"},
				{Name: "body", Type: "text"}, {Name: "updated_at", Type: "timestamptz"},
			},
			PrimaryKey: []string{"id"}},
		{Name: "kb_legacy", Kind: "table", EstimatedRows: 1200,
			Columns: []connectorpkg.ColumnInfo{
				{Name: "doc_id", Type: "bigint"}, {Name: "body", Type: "text"},
			}},
		{Name: "v_kb_search", Kind: "view",
			Columns: []connectorpkg.ColumnInfo{{Name: "id", Type: "uuid"}, {Name: "body", Type: "text"}}},
	}
}

// TestSuggestConnectorTablesAnswersEachTable: the endpoint's whole value is that a
// table with a primary key arrives `ready` and a table without one does not arrive
// `ready` pretending otherwise — the suggestion list must show which rows a human
// still has to decide (doc/410 §6.6).
func TestSuggestConnectorTablesAnswersEachTable(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.tables = suggestTablesFixture()

	res, err := svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "discovery-stub",
		SpecJSON: `{"host":"db.internal","database":"kb","schema":"public"}`,
	})
	if err != nil {
		t.Fatalf("SuggestConnectorTables: %v", err)
	}
	if len(res.Tables) != 3 {
		t.Fatalf("tables = %d, want 3", len(res.Tables))
	}
	ready := res.Tables[0]
	if ready.Table != "kb_articles" || ready.Status != connectorpkg.SuggestionReady {
		t.Fatalf("kb_articles = %+v", ready)
	}
	if got := ready.Mapping.PrimaryKey; len(got) != 1 || got[0] != "id" {
		t.Fatalf("primary key = %#v", got)
	}
	if got := ready.Mapping.ContentColumns; len(got) != 2 || got[1] != "body" {
		t.Fatalf("content = %#v", got)
	}
	// The estimate travels with the answer: "warn before the scan" is the only
	// reason discovery reads it, and a suggestion list without it cannot warn.
	if ready.EstimatedRows != 186400 {
		t.Fatalf("estimated rows = %d", ready.EstimatedRows)
	}

	legacy := res.Tables[1]
	if legacy.Status != connectorpkg.SuggestionUnverified {
		t.Fatalf("kb_legacy status = %s, want unverified (no constraint, heuristic only)", legacy.Status)
	}
	if res.Tables[2].Status != connectorpkg.SuggestionUnverified {
		t.Fatalf("view status = %s, want unverified", res.Tables[2].Status)
	}

	if res.Discovered.Tables != 2 || res.Discovered.Views != 1 || res.Discovered.Blocked != 0 || res.Discovered.Truncated {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
}

// TestSuggestConnectorTablesPassesTheNamedSubsetThrough: `tables` narrows the
// answer, but `discovered` keeps describing the schema — a UI that shows "1 张表"
// after a filter would be telling the operator the source is smaller than it is.
func TestSuggestConnectorTablesPassesTheNamedSubsetThrough(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.tables = suggestTablesFixture()

	res, err := svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "discovery-stub", SpecJSON: `{"host":"db.internal"}`,
		Tables: []string{"kb_legacy"},
	})
	if err != nil {
		t.Fatalf("SuggestConnectorTables: %v", err)
	}
	if len(res.Tables) != 1 || res.Tables[0].Table != "kb_legacy" {
		t.Fatalf("tables = %+v", res.Tables)
	}
	if res.Discovered.Tables != 2 || res.Discovered.Views != 1 {
		t.Fatalf("discovered = %+v, want the whole schema", res.Discovered)
	}
}

// TestSuggestConnectorTablesRefusesANamedTableItDidNotFind: silently skipping the
// name would answer a smaller suggestion list that looks complete, and the wizard
// would save a connector missing the table the operator asked for.
func TestSuggestConnectorTablesRefusesANamedTableItDidNotFind(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.tables = suggestTablesFixture()

	_, err := svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "discovery-stub", SpecJSON: `{"host":"db.internal"}`,
		Tables: []string{"kb_articles", "kb_typo"},
	})
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != 400 || he.Code != 40341 {
		t.Fatalf("missing table = %v, want 400/40341", err)
	}
	if !strings.Contains(he.Message, "kb_typo") {
		t.Fatalf("message = %q, want it to name the table", he.Message)
	}
}

func TestSuggestConnectorTablesRefusesAnOversizedLimit(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.tables = suggestTablesFixture()

	_, err := svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "discovery-stub", SpecJSON: `{"host":"db.internal"}`,
		Limit: connectorSuggestMaxLimit + 1,
	})
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != 400 || he.Code != 40341 {
		t.Fatalf("oversized limit = %v, want 400/40341", err)
	}
	// The refusal must happen before the source is read: a limit nobody can honour
	// should not cost a connection.
	if len(stub.specs) != 0 {
		t.Fatalf("provider was called %d time(s) for a refused limit", len(stub.specs))
	}
}

// TestSuggestConnectorTablesTruncatesAndSaysSo: a truncated answer is allowed
// (unlike discovery, which refuses over 500) because this is a page of *suggestions*,
// but it must say so — otherwise the wizard cannot tell "two tables here" from
// "two of five".
func TestSuggestConnectorTablesTruncatesAndSaysSo(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.tables = suggestTablesFixture()

	res, err := svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "discovery-stub", SpecJSON: `{"host":"db.internal"}`, Limit: 2,
	})
	if err != nil {
		t.Fatalf("SuggestConnectorTables: %v", err)
	}
	if len(res.Tables) != 2 || !res.Discovered.Truncated {
		t.Fatalf("tables = %d truncated = %v", len(res.Tables), res.Discovered.Truncated)
	}
	// The default limit is the wizard's page, and 100 is above the fixture.
	res, err = svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "discovery-stub", SpecJSON: `{"host":"db.internal"}`,
	})
	if err != nil || res.Discovered.Truncated {
		t.Fatalf("default limit truncated: %+v err=%v", res, err)
	}
}

// TestSuggestConnectorTablesRefusesAProviderWithoutDiscovery pins the same 40333 as
// the persisted discovery endpoint: "this source cannot be enumerated" is not "this
// source has no tables", and the wizard needs the first sentence.
func TestSuggestConnectorTablesRefusesAProviderWithoutDiscovery(t *testing.T) {
	svc, _ := newDiscoveryTestService(t, false)

	_, err := svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "plain-stub", SpecJSON: `{"root":"/srv/kb"}`,
	})
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != 400 || he.Code != 40333 {
		t.Fatalf("unsupported discovery = %v, want 400/40333", err)
	}
}

func TestSuggestConnectorTablesReportsAnUnreachableSource(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.err = errTestDiscoveryUnreachable{}

	_, err := svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "discovery-stub", SpecJSON: `{"host":"db.internal"}`,
	})
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != 502 || he.Code != 40332 {
		t.Fatalf("unreachable = %v, want 502/40332", err)
	}
	if !strings.Contains(he.Message, "no_such_table") {
		t.Fatalf("message = %q, want the provider's own sentence", he.Message)
	}
}

// TestSuggestConnectorTablesValidatesTheSpecBeforeConnecting: the suggestion is an
// unsaved triple, so nothing else in the request path has checked the spec yet — a
// typo'd field must be 40333 with the validator's sentence, not a connection
// attempt to a host named "".
func TestSuggestConnectorTablesValidatesTheSpecBeforeConnecting(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.specErr = errors.New("host is required")

	_, err := svc.SuggestConnectorTables(context.Background(), ConnectorSuggestInput{
		Provider: "discovery-stub", SpecJSON: `{}`,
	})
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != 400 || he.Code != 40333 {
		t.Fatalf("invalid spec = %v, want 400/40333", err)
	}
	if !strings.Contains(he.Message, "host is required") {
		t.Fatalf("message = %q", he.Message)
	}
	if len(stub.specs) != 0 {
		t.Fatalf("discovery ran on an invalid spec")
	}
}

// TestBuildConnectorSuggestionsCountsBlockedRows: `blocked` is the number the wizard
// puts on the disabled "next" button, so it counts returned rows only.
func TestBuildConnectorSuggestionsCountsBlockedRows(t *testing.T) {
	tables := []connectorpkg.TableInfo{
		{Name: "kb_audit", Kind: "table", Columns: []connectorpkg.ColumnInfo{{Name: "body", Type: "text"}}},
		{Name: "kb_docs", Kind: "table", PrimaryKey: []string{"id"},
			Columns: []connectorpkg.ColumnInfo{{Name: "id", Type: "bigint"}, {Name: "body", Type: "text"}}},
	}
	res, err := buildConnectorSuggestions(tables, nil, 100)
	if err != nil {
		t.Fatalf("buildConnectorSuggestions: %v", err)
	}
	if res.Discovered.Blocked != 1 || res.Tables[0].Status != connectorpkg.SuggestionBlocked {
		t.Fatalf("blocked = %d, first = %s", res.Discovered.Blocked, res.Tables[0].Status)
	}
}
