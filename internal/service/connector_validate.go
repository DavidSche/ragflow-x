package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// connectorValidateMaxTables mirrors `connector.max_tables` (doc/410 §8.8): the
// number of tables one connector may hold. It is a constant here rather than a
// config read because nothing else in the product enforces it yet — when the
// create path lands it becomes the one place both paths read.
const connectorValidateMaxTables = 100

// ConnectorValidateMapping is one row of the validate request: a table and the
// mapping the wizard is about to save for it.
type ConnectorValidateMapping struct {
	Table   string                    `json:"table"`
	Mapping connectorpkg.TableMapping `json:"mapping"`
}

// ConnectorValidateInput is the validate request after the handler has flattened
// spec/credential to JSON.
type ConnectorValidateInput struct {
	Provider       string
	SpecJSON       string
	CredentialJSON string
	Tables         []ConnectorValidateMapping
	Probe          bool
}

// ConnectorValidatedTable is one table's verdict. `Errors` and `Probes` are
// separate lists because they are different objects: an error names a rule the
// form must block on, a probe reports what was measured — and a probe that says
// `not_checked` is not an error.
type ConnectorValidatedTable struct {
	Table         string                        `json:"table"`
	OK            bool                          `json:"ok"`
	EstimatedRows int64                         `json:"estimated_rows,omitempty"`
	PrimaryKey    []string                      `json:"primary_key,omitempty"`
	Warnings      []string                      `json:"warnings,omitempty"`
	Errors        []connectorpkg.MappingProblem `json:"errors,omitempty"`
	Probes        []connectorpkg.ProbeCheck     `json:"probes,omitempty"`
}

// ConnectorValidateSummary is the tally the wizard shows at the top of the step:
// "12 tables checked, 2 need attention, 9 proven unique, 3 sampled".
type ConnectorValidateSummary struct {
	Tables      int `json:"tables"`
	Passed      int `json:"passed"`
	Failed      int `json:"failed"`
	Probed      int `json:"probed"`
	Proven      int `json:"proven"`
	Sampled     int `json:"sampled"`
	NotChecked  int `json:"not_checked"`
	StaticFails int `json:"static_failures"`
	ProbeFails  int `json:"probe_failures"`
}

// ConnectorValidateResult is the answer of POST /connectors/tables/validate. It is
// returned in the success envelope on 200 and, unchanged, as the error's `data`
// on 400: the wizard renders one shape and only the status decides whether the
// save button stays disabled.
type ConnectorValidateResult struct {
	OK      bool                      `json:"ok"`
	Probe   bool                      `json:"probe"`
	Tables  []ConnectorValidatedTable `json:"tables"`
	Summary ConnectorValidateSummary  `json:"summary"`
}

// ValidateConnectorTables checks a set of table mappings against a live source
// before anything is saved (doc/410 §7, §8.3).
//
// The order is the point:
//  1. Request shape (S9) — no connection, so a bad request costs no round trip.
//  2. Discovery — one catalog read, which is also where S1's facts come from.
//  3. Static rules (S1–S8) — no data touched.
//  4. Probes (P1/P2/P4) — only for the tables that passed step 3, because a probe
//     of a mapping the catalog already rejects would spend money to learn nothing.
//
// Nothing is persisted. `probe:false` stops after step 3, which is what makes the
// same endpoint usable as the wizard's fast feedback.
func (s *Service) ValidateConnectorTables(ctx context.Context, in ConnectorValidateInput) (*ConnectorValidateResult, error) {
	p := s.connectorProviders().New(in.Provider)
	if p == nil {
		return nil, httperr.BadRequest(40333, errConnectorProviderUnsup)
	}
	defer connectorpkg.CloseProvider(p)

	result := &ConnectorValidateResult{Probe: in.Probe}
	// The count ceiling is its own code: "you asked for 240 tables" is a budget
	// question the caller can fix by trimming the list, not a bad mapping.
	if len(in.Tables) > connectorValidateMaxTables {
		result.Tables = shapeFailureRows(in.Tables, connectorpkg.ValidateTableCount(len(in.Tables), connectorValidateMaxTables))
		result.Summary = summarizeValidate(result.Tables)
		return nil, httperr.BadRequest(40344, errConnectorTableLimit).WithData(result)
	}
	if problems := validateTableShape(in.Tables); len(problems) > 0 {
		// The rows are echoed as failed entries so the wizard can put the message
		// under the right input instead of in a toast.
		result.Tables = shapeFailureRows(in.Tables, problems)
		result.Summary = summarizeValidate(result.Tables)
		return nil, httperr.BadRequest(40341, errConnectorTableMapping).WithData(result)
	}

	spec, err := parseConnectorSpec(in.SpecJSON)
	if err != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+err.Error())
	}
	// Connection half only: validate is called before a connector exists, so
	// requiring one table in the spec would answer 40333 to the question this
	// endpoint exists for (same reasoning as suggest, doc/410 §8.2).
	if verr := connectorpkg.ValidateConnSpecOf(p, spec); verr != nil {
		return nil, httperr.BadRequest(40333, errConnectorSpecInvalid+": "+verr.Error())
	}
	cred, cerr := parseConnectorCred(in.CredentialJSON)
	if cerr != nil {
		return nil, httperr.BadRequest(40333, "invalid connector credential: "+cerr.Error())
	}

	dctx, cancel := context.WithTimeout(ctx, connectorDiscoveryTimeout)
	defer cancel()
	tables, ok, derr := connectorpkg.ListTablesOf(dctx, p, spec, cred)
	if !ok {
		return nil, httperr.BadRequest(40333, errConnectorDiscoveryUnsup)
	}
	if derr != nil {
		return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+derr.Error())
	}
	catalog := make(map[string]connectorpkg.TableInfo, len(tables))
	for _, t := range tables {
		catalog[t.Name] = t
	}

	// Static pass over every requested table, collecting all problems: a form that
	// reports one error per save makes the operator click "validate" once per fix.
	staticFailed := 0
	for _, row := range in.Tables {
		row := row
		entry := ConnectorValidatedTable{Table: row.Table}
		if info, found := catalog[row.Table]; found {
			entry.EstimatedRows = info.EstimatedRows
			entry.PrimaryKey = info.PrimaryKey
		}
		entry.Errors = connectorpkg.ValidateTableMapping(tables, row.Table, row.Mapping)
		entry.OK = len(entry.Errors) == 0
		if !entry.OK {
			staticFailed++
		}
		result.Tables = append(result.Tables, entry)
	}
	if staticFailed > 0 {
		result.Summary = summarizeValidate(result.Tables)
		// Static failures are answered before any probe runs: the mapping is wrong,
		// and data would not change that.
		return nil, httperr.BadRequest(40341, errConnectorTableMapping).WithData(result)
	}
	if !in.Probe {
		result.OK = true
		result.Summary = summarizeValidate(result.Tables)
		return result, nil
	}

	// Probe pass. The limits come from config so an operator can trade proof for
	// time without touching code (doc/410 §8.8).
	cfg, _ := s.connectorSettings()
	limits := connectorpkg.ProbeLimits{
		SampleRows:      cfg.TableProbeSampleRows,
		FullScanMaxRows: int64(cfg.TableProbeFullScanMaxRows),
		Timeout:         time.Duration(cfg.TableProbeTimeoutMs) * time.Millisecond,
	}
	probeFailed := 0
	for i := range result.Tables {
		entry := &result.Tables[i]
		row := in.Tables[i]
		limits.EstimatedRows = entry.EstimatedRows
		probeSpec := connectorProbeSpec(spec, row.Table, row.Mapping)
		probes, probeProblems, perr := runTableProbe(ctx, p, row, probeSpec, cred, limits)
		entry.Probes = probes
		if perr != nil {
			// A probe that could not run is not a mapping error: the source was
			// unreachable or the table vanished between discovery and probe. Saying
			// "unreachable" beats saying "your key is wrong".
			result.Summary = summarizeValidate(result.Tables)
			return nil, httperr.New(502, 40332, errConnectorUnreachable+": "+perr.Error()).WithData(result)
		}
		if len(probeProblems) > 0 {
			entry.Errors = append(entry.Errors, probeProblems...)
			entry.OK = false
			probeFailed++
		}
	}
	result.Summary = summarizeValidate(result.Tables)
	result.OK = probeFailed == 0
	if !result.OK {
		return nil, httperr.BadRequest(40342, errConnectorTableProbe).WithData(result)
	}
	return result, nil
}

// runTableProbe runs the probes for one table and turns the measurements into
// rule-coded problems. Keeping the translation here — not in the provider — is
// what lets the provider report `duplicates: [1, 3]` without knowing what a 400
// response looks like.
func runTableProbe(ctx context.Context, p connectorpkg.Provider, row ConnectorValidateMapping, spec map[string]any, cred map[string]string, limits connectorpkg.ProbeLimits) ([]connectorpkg.ProbeCheck, []connectorpkg.MappingProblem, error) {
	res, ok, err := connectorpkg.ProbeTableOf(ctx, p, spec, cred, limits)
	if !ok {
		// A provider with no probe capability simply has nothing to add; the static
		// rules already covered what can be known without data.
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	probes := []connectorpkg.ProbeCheck{res.Identity}
	if res.Content != nil {
		probes = append(probes, *res.Content)
	}
	var problems []connectorpkg.MappingProblem
	if len(res.Identity.Duplicates) > 0 {
		problems = append(problems, connectorpkg.MappingProblem{
			Table: row.Table,
			Field: "primary_key",
			Rule:  connectorpkg.RuleProbeUnique,
			Message: fmt.Sprintf("主键 %s 有重复值：%s（共检查 %d 行）；文档身份必须唯一，否则同一行会被当成两篇文档",
				strings.Join(row.Mapping.PrimaryKey, ","),
				strings.Join(res.Identity.Duplicates, "; "),
				res.Identity.ExaminedRows),
		})
	}
	if res.Identity.NullRows > 0 {
		problems = append(problems, connectorpkg.MappingProblem{
			Table: row.Table,
			Field: "primary_key",
			Rule:  connectorpkg.RuleProbeNull,
			Message: fmt.Sprintf("主键有 %d 行存在空值（共检查 %d 行）；空主键无法生成稳定的文档身份",
				res.Identity.NullRows, res.Identity.ExaminedRows),
		})
	}
	return probes, problems, nil
}

// connectorProbeSpec builds the spec the provider's scan already understands from
// the mapping under test. Going through the same field names means the probe reads
// exactly the columns, timestamp and soft-delete predicate the run will read.
func connectorProbeSpec(base map[string]any, table string, m connectorpkg.TableMapping) map[string]any {
	spec := make(map[string]any, len(base)+8)
	for k, v := range base {
		spec[k] = v
	}
	spec["table"] = table
	spec["primary_key"] = strings.Join(m.PrimaryKey, ",")
	if m.ContentAll {
		spec["content_columns"] = "*"
	} else {
		spec["content_columns"] = strings.Join(m.ContentColumns, ",")
	}
	if len(m.MetadataColumns) > 0 {
		spec["metadata_columns"] = strings.Join(m.MetadataColumns, ",")
	}
	if m.TimestampColumn != "" {
		spec["timestamp_column"] = m.TimestampColumn
	}
	if m.SoftDeleteColumn != "" {
		spec["soft_delete_column"] = m.SoftDeleteColumn
	}
	if len(m.SoftDeleteValues) > 0 {
		spec["soft_delete_values"] = strings.Join(m.SoftDeleteValues, ",")
	}
	if len(m.ExcludeColumns) > 0 {
		spec["exclude_columns"] = strings.Join(m.ExcludeColumns, ",")
	}
	return spec
}

// validateTableShape checks the request's own shape: a table name must be present
// and unique, and the count must fit the connector's ceiling (S9). All of it is
// answerable without a connection.
func validateTableShape(rows []ConnectorValidateMapping) []connectorpkg.MappingProblem {
	var problems []connectorpkg.MappingProblem
	if len(rows) == 0 {
		problems = append(problems, connectorpkg.MappingProblem{
			Table: "", Field: "tables", Rule: connectorpkg.RuleTableCount, Message: "至少需要一张表，否则没有可校验的映射",
		})
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		name := strings.TrimSpace(row.Table)
		if name == "" {
			problems = append(problems, connectorpkg.MappingProblem{
				Table: "", Field: "table", Rule: connectorpkg.RuleTableMissing, Message: "表名不能为空",
			})
			continue
		}
		if seen[name] {
			problems = append(problems, connectorpkg.MappingProblem{
				Table: name, Field: "table", Rule: connectorpkg.RuleTableCount,
				Message: fmt.Sprintf("表 %s 在请求里出现了两次", name),
			})
			continue
		}
		seen[name] = true
	}
	problems = append(problems, connectorpkg.ValidateTableCount(len(seen), connectorValidateMaxTables)...)
	return problems
}

// shapeFailureRows echoes the offending tables so the client can render the
// message in place even when the request never reached discovery.
func shapeFailureRows(rows []ConnectorValidateMapping, problems []connectorpkg.MappingProblem) []ConnectorValidatedTable {
	out := make([]ConnectorValidatedTable, 0, len(rows))
	for _, row := range rows {
		entry := ConnectorValidatedTable{Table: row.Table}
		for _, problem := range problems {
			if problem.Table == row.Table || problem.Table == "" {
				entry.Errors = append(entry.Errors, problem)
			}
		}
		entry.OK = len(entry.Errors) == 0
		out = append(out, entry)
	}
	return out
}

// summarizeValidate is the tally the wizard's header reads. `Proven`/`Sampled`/
// `NotChecked` count identity probes only — they answer the one question the
// operator is looking for.
func summarizeValidate(tables []ConnectorValidatedTable) ConnectorValidateSummary {
	summary := ConnectorValidateSummary{Tables: len(tables)}
	for _, t := range tables {
		if t.OK {
			summary.Passed++
		} else {
			summary.Failed++
		}
		for _, problem := range t.Errors {
			if strings.HasPrefix(problem.Rule, "P") {
				summary.ProbeFails++
			} else {
				summary.StaticFails++
			}
		}
		for _, probe := range t.Probes {
			if probe.Field != "primary_key" {
				continue
			}
			summary.Probed++
			switch probe.Verdict {
			case connectorpkg.ProbeProven:
				summary.Proven++
			case connectorpkg.ProbeSampled:
				summary.Sampled++
			default:
				summary.NotChecked++
			}
		}
	}
	return summary
}
