package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// probeStub is discoveryStub plus the probe capability. It records the spec and
// limits it was handed, because half of the endpoint's contract is *what it asks
// the source*: a probe that reads different columns than the run will read proves
// the wrong thing.
type probeStub struct {
	discoveryStub
	result connectorpkg.TableProbeResult
	err    error
	specs  []map[string]any
	limits []connectorpkg.ProbeLimits
	calls  int
}

// Type overrides the embedded stub's: the registry keys on this string, so a stub
// that inherits it would register under the wrong name and every test here would
// fail with "unsupported provider" instead of testing anything.
func (p *probeStub) Type() string { return "probe-stub" }

func (p *probeStub) ProbeTable(_ context.Context, spec map[string]any, _ map[string]string, limits connectorpkg.ProbeLimits) (connectorpkg.TableProbeResult, error) {
	p.calls++
	p.specs = append(p.specs, spec)
	p.limits = append(p.limits, limits)
	if p.err != nil {
		return connectorpkg.TableProbeResult{}, p.err
	}
	return p.result, nil
}

func validateFixture() []connectorpkg.TableInfo {
	return []connectorpkg.TableInfo{
		{Name: "kb_articles", Kind: "table", EstimatedRows: 186400,
			Columns: []connectorpkg.ColumnInfo{
				{Name: "id", Type: "bigint"}, {Name: "title", Type: "text"},
				{Name: "body", Type: "text"}, {Name: "updated_at", Type: "timestamptz"},
			},
			PrimaryKey: []string{"id"}},
	}
}

func validateMapping() connectorpkg.TableMapping {
	return connectorpkg.TableMapping{
		PrimaryKey:      []string{"id"},
		ContentColumns:  []string{"title", "body"},
		TimestampColumn: "updated_at",
	}
}

func newValidateTestService(t *testing.T, withProbe bool) (*Service, *probeStub) {
	t.Helper()
	svc := newScanBatchTestService(t)
	svc.connectorRegistry = connectorpkg.NewRegistry()
	stub := &probeStub{discoveryStub: discoveryStub{tables: validateFixture()}}
	svc.connectorRegistry.Register(func() connectorpkg.Provider { return stub }, connectorpkg.Meta{
		Type: "probe-stub", Label: "probe stub",
	})
	return svc, stub
}

func validateInput(probe bool) ConnectorValidateInput {
	return ConnectorValidateInput{
		Provider:       "probe-stub",
		SpecJSON:       `{"host":"db.internal","database":"kb","schema":"public"}`,
		CredentialJSON: `{"username":"ro","password":"secret"}`,
		Tables:         []ConnectorValidateMapping{{Table: "kb_articles", Mapping: validateMapping()}},
		Probe:          probe,
	}
}

// TestValidateConnectorTablesStopsBeforeProbingWhenProbeIsFalse: the wizard runs
// this on every edit, so `probe:false` must be cheap *and* must prove it — a static
// pass that quietly probes anyway would make the fast path as slow as the slow one.
func TestValidateConnectorTablesStopsBeforeProbingWhenProbeIsFalse(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	res, err := svc.ValidateConnectorTables(context.Background(), validateInput(false))
	if err != nil {
		t.Fatalf("ValidateConnectorTables: %v", err)
	}
	if !res.OK || res.Summary.Passed != 1 || res.Summary.Failed != 0 {
		t.Fatalf("result = %+v", res)
	}
	if stub.calls != 0 {
		t.Fatalf("probe ran %d time(s) with probe:false", stub.calls)
	}
	if len(res.Tables[0].Probes) != 0 {
		t.Fatalf("probes = %+v, want none", res.Tables[0].Probes)
	}
	if res.Tables[0].EstimatedRows != 186400 {
		t.Fatalf("estimated rows = %d, want the catalog's number", res.Tables[0].EstimatedRows)
	}
}

// TestValidateConnectorTablesReportsStaticProblemsAsOneFailure: a form that reports
// one error per save makes the operator click "validate" once per fix. The response
// must arrive with every problem, all rule-coded, and the same payload on the 400.
func TestValidateConnectorTablesReportsStaticProblemsAsOneFailure(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	in := validateInput(true)
	in.Tables[0].Mapping = connectorpkg.TableMapping{
		TimestampColumn: "updated_at", // S6-safe but S3/S4 broken
		ContentColumns:  []string{"nope"},
	}
	_, err := svc.ValidateConnectorTables(context.Background(), in)
	he := httpErrOf(t, err)
	if he.Status != 400 || he.Code != 40341 {
		t.Fatalf("status/code = %d/%d, want 400/40341", he.Status, he.Code)
	}
	res, ok := he.Data.(*ConnectorValidateResult)
	if !ok || res == nil {
		t.Fatalf("data = %T, want the full result", he.Data)
	}
	rules := make([]string, len(res.Tables[0].Errors))
	for i, e := range res.Tables[0].Errors {
		rules[i] = e.Rule
	}
	for _, want := range []string{connectorpkg.RuleColumnMissing, connectorpkg.RulePrimaryKeyEmpty} {
		if !containsString(rules, want) {
			t.Fatalf("rules = %v, want %s among them", rules, want)
		}
	}
	if stub.calls != 0 {
		t.Fatalf("probe ran on a mapping the catalog already rejects")
	}
	if res.Summary.Failed != 1 || res.Summary.StaticFails == 0 {
		t.Fatalf("summary = %+v", res.Summary)
	}
}

// TestValidateConnectorTablesRejectsDuplicateKeysWithTheValues: P1's whole point is
// that "not unique" is actionable — the operator needs a key to go and look at.
func TestValidateConnectorTablesRejectsDuplicateKeysWithTheValues(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	stub.result = connectorpkg.TableProbeResult{
		Table: "kb_articles",
		Identity: connectorpkg.ProbeCheck{
			Field: "primary_key", Verdict: connectorpkg.ProbeProven,
			ExaminedRows: 5, Duplicates: []string{"1", "3"},
		},
		Content: &connectorpkg.ProbeCheck{Field: "content_columns", Verdict: connectorpkg.ProbeProven, ExaminedRows: 1},
	}
	_, err := svc.ValidateConnectorTables(context.Background(), validateInput(true))
	he := httpErrOf(t, err)
	if he.Status != 400 || he.Code != 40342 {
		t.Fatalf("status/code = %d/%d, want 400/40342", he.Status, he.Code)
	}
	res := he.Data.(*ConnectorValidateResult)
	problems := res.Tables[0].Errors
	if len(problems) != 1 || problems[0].Rule != connectorpkg.RuleProbeUnique {
		t.Fatalf("problems = %+v, want one P1", problems)
	}
	if !strings.Contains(problems[0].Message, "1; 3") {
		t.Fatalf("message %q does not name the duplicate keys", problems[0].Message)
	}
	if len(res.Tables[0].Probes) != 2 || res.Tables[0].Probes[0].Verdict != connectorpkg.ProbeProven {
		t.Fatalf("probes = %+v, want identity+content", res.Tables[0].Probes)
	}
	if res.Summary.ProbeFails != 1 || res.Summary.Proven != 1 {
		t.Fatalf("summary = %+v", res.Summary)
	}
}

// TestValidateConnectorTablesRejectsNullKeys: a unique-but-NULLable key identifies
// nothing — a NULL key renders as "id=" and the next run treats the row as new.
func TestValidateConnectorTablesRejectsNullKeys(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	stub.result = connectorpkg.TableProbeResult{
		Table:    "kb_articles",
		Identity: connectorpkg.ProbeCheck{Field: "primary_key", Verdict: connectorpkg.ProbeProven, ExaminedRows: 40, NullRows: 2},
	}
	_, err := svc.ValidateConnectorTables(context.Background(), validateInput(true))
	he := httpErrOf(t, err)
	if he.Code != 40342 {
		t.Fatalf("code = %d, want 40342", he.Code)
	}
	res := he.Data.(*ConnectorValidateResult)
	if len(res.Tables[0].Errors) != 1 || res.Tables[0].Errors[0].Rule != connectorpkg.RuleProbeNull {
		t.Fatalf("problems = %+v, want one P2", res.Tables[0].Errors)
	}
}

// TestValidateConnectorTablesAcceptsAnUncheckedProbe: three-valued verdicts exist so
// that "we could not prove it in time" is not the same answer as "it is wrong". A
// save must still be allowed — the run-time guards are the fallback (doc/410 §7.5).
func TestValidateConnectorTablesAcceptsAnUncheckedProbe(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	stub.result = connectorpkg.TableProbeResult{
		Table: "kb_articles",
		Identity: connectorpkg.ProbeCheck{
			Field: "primary_key", Verdict: connectorpkg.ProbeNotChecked,
			Note: "探测超时，未验证唯一性（保存后由运行期兜底）",
		},
	}
	res, err := svc.ValidateConnectorTables(context.Background(), validateInput(true))
	if err != nil {
		t.Fatalf("an unproven probe refused the save: %v", err)
	}
	if !res.OK || res.Summary.NotChecked != 1 || res.Summary.Proven != 0 {
		t.Fatalf("result = %+v", res)
	}
	if res.Tables[0].Probes[0].Note == "" {
		t.Fatalf("an unchecked probe must say why")
	}
}

// TestValidateConnectorTablesProbesWhatTheRunWillRead: the probe receives the same
// field names a scan uses, and the estimate it was given decides proof vs sample.
func TestValidateConnectorTablesProbesWhatTheRunWillRead(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	if _, err := svc.ValidateConnectorTables(context.Background(), validateInput(true)); err != nil {
		t.Fatalf("ValidateConnectorTables: %v", err)
	}
	if stub.calls != 1 {
		t.Fatalf("probe calls = %d, want 1", stub.calls)
	}
	spec := stub.specs[0]
	if spec["table"] != "kb_articles" || spec["primary_key"] != "id" {
		t.Fatalf("probe spec = %v", spec)
	}
	if spec["content_columns"] != "title,body" || spec["timestamp_column"] != "updated_at" {
		t.Fatalf("probe spec = %v", spec)
	}
	if spec["host"] != "db.internal" {
		t.Fatalf("probe spec lost the connection half: %v", spec)
	}
	if stub.limits[0].EstimatedRows != 186400 {
		t.Fatalf("estimate = %d, want the discovered one", stub.limits[0].EstimatedRows)
	}
	if stub.limits[0].Timeout <= 0 || stub.limits[0].SampleRows <= 0 {
		t.Fatalf("limits = %+v, want configured bounds", stub.limits[0])
	}
}

// TestValidateConnectorTablesRejectsAMissingTable: binding a table the source no
// longer has must fail with S1 before anything is probed — that is the "someone
// dropped it" case the wizard has to say out loud.
func TestValidateConnectorTablesRejectsAMissingTable(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	in := validateInput(true)
	in.Tables[0].Table = "kb_gone"
	_, err := svc.ValidateConnectorTables(context.Background(), in)
	he := httpErrOf(t, err)
	if he.Code != 40341 {
		t.Fatalf("code = %d, want 40341", he.Code)
	}
	res := he.Data.(*ConnectorValidateResult)
	if len(res.Tables[0].Errors) != 1 || res.Tables[0].Errors[0].Rule != connectorpkg.RuleTableMissing {
		t.Fatalf("problems = %+v, want one S1", res.Tables[0].Errors)
	}
	if stub.calls != 0 {
		t.Fatalf("probed a table that does not exist")
	}
}

// TestValidateConnectorTablesEnforcesTheCountCeiling: 240 tables is a budget
// question, answered with 40344 before a connection is opened.
func TestValidateConnectorTablesEnforcesTheCountCeiling(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	in := validateInput(true)
	in.Tables = make([]ConnectorValidateMapping, connectorValidateMaxTables+1)
	for i := range in.Tables {
		in.Tables[i] = ConnectorValidateMapping{Table: "kb_" + string(rune('a'+i%26)), Mapping: validateMapping()}
	}
	_, err := svc.ValidateConnectorTables(context.Background(), in)
	he := httpErrOf(t, err)
	if he.Status != 400 || he.Code != 40344 {
		t.Fatalf("status/code = %d/%d, want 400/40344", he.Status, he.Code)
	}
	if stub.calls != 0 {
		t.Fatalf("probe ran for a request that exceeded the ceiling")
	}
}

func TestValidateConnectorTablesRejectsDuplicateOrEmptyTableNames(t *testing.T) {
	svc, _ := newValidateTestService(t, true)
	for name, tables := range map[string][]ConnectorValidateMapping{
		"empty list": nil,
		"duplicate":  {{Table: "kb_articles", Mapping: validateMapping()}, {Table: "kb_articles", Mapping: validateMapping()}},
		"blank name": {{Table: "  ", Mapping: validateMapping()}},
	} {
		t.Run(name, func(t *testing.T) {
			in := validateInput(false)
			in.Tables = tables
			_, err := svc.ValidateConnectorTables(context.Background(), in)
			he := httpErrOf(t, err)
			if he.Status != 400 || he.Code != 40341 {
				t.Fatalf("status/code = %d/%d, want 400/40341", he.Status, he.Code)
			}
		})
	}
}

// TestValidateConnectorTablesWithoutProbeCapability: a provider that cannot probe
// is not a failure — the static rules already answered what can be known without
// data, and inventing a verdict would be worse than having none.
func TestValidateConnectorTablesWithoutProbeCapability(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.connectorRegistry.Register(func() connectorpkg.Provider { return &stub.discoveryStub }, connectorpkg.Meta{
		Type: "discovery-stub", Label: "discovery stub",
	})
	in := validateInput(true)
	in.Provider = "discovery-stub"
	res, err := svc.ValidateConnectorTables(context.Background(), in)
	if err != nil {
		t.Fatalf("ValidateConnectorTables: %v", err)
	}
	if !res.OK || len(res.Tables[0].Probes) != 0 || res.Summary.Probed != 0 {
		t.Fatalf("result = %+v", res)
	}
}

// TestValidateConnectorTablesReportsAProbeThatCouldNotRun: a source that dies
// between discovery and probe is a 502 — telling the operator "your key is wrong"
// for an unreachable database sends them to fix the wrong thing.
func TestValidateConnectorTablesReportsAProbeThatCouldNotRun(t *testing.T) {
	svc, stub := newValidateTestService(t, true)
	stub.err = errors.New("dial tcp db.test:5432: connect: connection refused")
	_, err := svc.ValidateConnectorTables(context.Background(), validateInput(true))
	he := httpErrOf(t, err)
	if he.Status != 502 || he.Code != 40332 {
		t.Fatalf("status/code = %d/%d, want 502/40332", he.Status, he.Code)
	}
	if !strings.Contains(he.Message, "connection refused") {
		t.Fatalf("message %q hides the cause", he.Message)
	}
}

func httpErrOf(t *testing.T, err error) *httperr.Error {
	t.Helper()
	var he *httperr.Error
	if !errors.As(err, &he) {
		t.Fatalf("err = %v, want an *httperr.Error with a status and code", err)
	}
	return he
}
