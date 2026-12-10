package connector

import (
	"strings"
	"testing"
)

func probeTable() TableInfo {
	return TableInfo{
		Name: "kb_articles",
		Kind: "table",
		Columns: []ColumnInfo{
			{Name: "id", Type: "bigint"},
			{Name: "title", Type: "text"},
			{Name: "body", Type: "text"},
			{Name: "updated_at", Type: "timestamp without time zone"},
			{Name: "category", Type: "varchar"},
			{Name: "avatar", Type: "bytea"},
			{Name: "geo", Type: "geometry"},
			{Name: "edited", Type: "varchar"},
		},
		PrimaryKey:    []string{"id"},
		EstimatedRows: 1200,
	}
}

func goodMapping() TableMapping {
	return TableMapping{
		PrimaryKey:      []string{"id"},
		ContentColumns:  []string{"title", "body"},
		TimestampColumn: "updated_at",
		MetadataColumns: []string{"category"},
	}
}

// rulesOf is the assertion vocabulary: a message is identified by its rule code,
// which is what the wizard keys on, so a test that passes here also pins the
// contract the UI reads.
func rulesOf(problems []MappingProblem) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		out[i] = p.Rule
	}
	return out
}

func TestValidateMappingAcceptsAProvenMapping(t *testing.T) {
	if problems := ValidateMapping(probeTable(), goodMapping()); len(problems) != 0 {
		t.Fatalf("a mapping built from catalog facts reported %v", rulesOf(problems))
	}
}

func TestValidateMappingReportsEveryProblemAtOnce(t *testing.T) {
	m := TableMapping{
		// S3 empty key, S4 empty content, S6 varchar timestamp, S2 unknown metadata.
		TimestampColumn: "edited",
		MetadataColumns: []string{"nope"},
	}
	problems := ValidateMapping(probeTable(), m)
	rules := rulesOf(problems)
	for _, want := range []string{RuleColumnMissing, RulePrimaryKeyEmpty, RuleContentEmpty} {
		if !contains(rules, want) {
			t.Fatalf("rules = %v, want %s: a 50-table form cannot report one error per save", rules, want)
		}
	}
	// S6 must not fire while a name is unresolved: the column does not exist, so
	// its type is not a fact yet.
	if contains(rules, RuleTimestampType) {
		t.Fatalf("rules = %v: S6 fired on a column that S2 already rejected", rules)
	}
	if !strings.Contains(problems[0].Message, "nope") {
		t.Fatalf("first message %q does not name the column", problems[0].Message)
	}
}

func TestValidateMappingNamesTheMissingColumnAndTheExistingOnes(t *testing.T) {
	m := goodMapping()
	m.ContentColumns = []string{"titel"}
	problems := ValidateMapping(probeTable(), m)
	if len(problems) != 1 || problems[0].Rule != RuleColumnMissing {
		t.Fatalf("problems = %v, want exactly one S2", rulesOf(problems))
	}
	if !strings.Contains(problems[0].Message, "titel") || !strings.Contains(problems[0].Message, "title") {
		t.Fatalf("message %q must name the typo and offer the real columns", problems[0].Message)
	}
	if problems[0].Field != "content_columns" {
		t.Fatalf("field = %q, want content_columns", problems[0].Field)
	}
}

func TestValidateMappingRejectsATypeThatCannotRender(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*TableMapping)
		rule   string
		field  string
	}{
		{"binary content", func(m *TableMapping) { m.ContentColumns = []string{"title", "avatar"} }, RuleContentType, "content_columns"},
		{"geometry identity", func(m *TableMapping) { m.PrimaryKey = []string{"geo"} }, RuleIdentityType, "primary_key"},
		{"varchar timestamp", func(m *TableMapping) { m.TimestampColumn = "edited" }, RuleTimestampType, "timestamp_column"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := goodMapping()
			c.mutate(&m)
			problems := ValidateMapping(probeTable(), m)
			if len(problems) != 1 || problems[0].Rule != c.rule || problems[0].Field != c.field {
				t.Fatalf("problems = %+v, want exactly %s on %s", problems, c.rule, c.field)
			}
		})
	}
	// A wildcard content spec cannot be judged per column: S8 would fire on every
	// binary column of the table, which is the exclusion list's job.
	all := goodMapping()
	all.ContentAll = true
	all.ContentColumns = nil
	all.ExcludeColumns = []string{"avatar"}
	if problems := ValidateMapping(probeTable(), all); len(problems) != 0 {
		t.Fatalf("content_all with an exclusion reported %v", rulesOf(problems))
	}
}

func TestValidateMappingRejectsExclusionNextToAnExplicitContentList(t *testing.T) {
	m := goodMapping()
	m.ExcludeColumns = []string{"category"}

	// The provider refuses the pair at parse time (40333); the static pass has to
	// say it first, or the wizard goes green and the create call fails.
	if rules := rulesOf(ValidateMapping(probeTable(), m)); !containsString(rules, RuleExcludeNoAll) {
		t.Fatalf("rules = %v, want %s", rules, RuleExcludeNoAll)
	}

	m.ContentAll = true
	m.ContentColumns = nil
	if rules := rulesOf(ValidateMapping(probeTable(), m)); containsString(rules, RuleExcludeNoAll) {
		t.Fatalf("rules = %v, want no %s in the whole-row mode", rules, RuleExcludeNoAll)
	}
}

func TestValidateMappingRejectsTwoRolesForOneColumn(t *testing.T) {
	// The overlap is built without `exclude_columns`: next to an explicit content
	// list that field is its own problem (S10), which would mask the one under test.
	m := goodMapping()
	m.MetadataColumns = append(m.MetadataColumns, "body")
	problems := ValidateMapping(probeTable(), m)
	if len(problems) != 1 || problems[0].Rule != RuleColumnOverlap {
		t.Fatalf("problems = %v, want exactly one S5", rulesOf(problems))
	}
	if !strings.Contains(problems[0].Message, "body") {
		t.Fatalf("message %q does not name the column", problems[0].Message)
	}
	// The highlighted field must be stable across runs, so the wizard's inline
	// error lands on the same input every time.
	if problems[0].Field != "content_columns" {
		t.Fatalf("field = %q, want the first role in mapping order", problems[0].Field)
	}

	// A primary key in the metadata list is the same conflict.
	m = goodMapping()
	m.MetadataColumns = []string{"id"}
	if problems := ValidateMapping(probeTable(), m); len(problems) != 1 || problems[0].Rule != RuleColumnOverlap {
		t.Fatalf("id as metadata + key = %v, want one S5", rulesOf(problems))
	}
}

func TestValidateTableMappingRejectsAMissingTable(t *testing.T) {
	tables := []TableInfo{probeTable()}
	problems := ValidateTableMapping(tables, "kb_gone", goodMapping())
	if len(problems) != 1 || problems[0].Rule != RuleTableMissing {
		t.Fatalf("problems = %v, want one S1", rulesOf(problems))
	}
	if !strings.Contains(problems[0].Message, "kb_gone") {
		t.Fatalf("message %q does not name the table", problems[0].Message)
	}
	if problems := ValidateTableMapping(tables, "kb_articles", goodMapping()); len(problems) != 0 {
		t.Fatalf("a good mapping on a present table reported %v", rulesOf(problems))
	}
}

func TestValidateTableCountSpeaksTheConfiguredBound(t *testing.T) {
	if problems := ValidateTableCount(3, 100); len(problems) != 0 {
		t.Fatalf("three tables under a hundred reported %v", rulesOf(problems))
	}
	problems := ValidateTableCount(137, 100)
	if len(problems) != 1 || problems[0].Rule != RuleTableCount {
		t.Fatalf("problems = %v, want one S9", rulesOf(problems))
	}
	if !strings.Contains(problems[0].Message, "137") || !strings.Contains(problems[0].Message, "100") {
		t.Fatalf("message %q must name both numbers", problems[0].Message)
	}
	// An unset bound means "no bound": a deployment that never configured it must
	// not refuse every request with "at most 0 tables".
	if problems := ValidateTableCount(500, 0); len(problems) != 0 {
		t.Fatalf("an unset bound refused a request: %v", rulesOf(problems))
	}
}

func TestColumnHintStopsAtTen(t *testing.T) {
	cols := make([]ColumnInfo, 30)
	for i := range cols {
		cols[i] = ColumnInfo{Name: "c" + strings.Repeat("x", i%3) + string(rune('a'+i%26)), Type: "text"}
	}
	hint := columnHint(cols)
	if strings.Count(hint, ",") > maxReportedColumns {
		t.Fatalf("hint lists more than %d columns: %q", maxReportedColumns, hint)
	}
	if !strings.HasSuffix(hint, "…") {
		t.Fatalf("hint %q does not say it was cut", hint)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
