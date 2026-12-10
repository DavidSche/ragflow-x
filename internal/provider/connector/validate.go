package connector

import (
	"fmt"
	"strings"
)

// MappingProblem is one field-level reason a mapping cannot be saved. `Rule` is
// the stable code the wizard keys its inline error on (doc/410 §7.1), `Message`
// is the sentence a human reads, and both are returned for *every* problem at
// once: a 50-table form that reports one error per save makes the operator click
// 50 times.
type MappingProblem struct {
	Table   string `json:"table"`
	Field   string `json:"field"` // primary_key | content_columns | timestamp_column | metadata_columns | soft_delete_column | exclude_columns
	Rule    string `json:"rule"`  // S1..S9 (static), P1..P4 (probe)
	Message string `json:"message"`
}

// Rule codes for the static half (doc/410 §7.1). They are part of the contract:
// the wizard puts them in `data-rule` and the e2e suite locates the message by
// them, so they must never be renumbered to mean something else.
const (
	RuleTableMissing    = "S1"
	RuleColumnMissing   = "S2"
	RulePrimaryKeyEmpty = "S3"
	RuleContentEmpty    = "S4"
	RuleColumnOverlap   = "S5"
	RuleTimestampType   = "S6"
	RuleIdentityType    = "S7"
	RuleContentType     = "S8"
	RuleTableCount      = "S9"
	RuleExcludeNoAll    = "S10"
)

// Probe rule codes (doc/410 §7.2), same stability rule as above.
const (
	RuleProbeUnique = "P1"
	RuleProbeNull   = "P2"
	RuleProbeTime   = "P3"
	RuleProbeRead   = "P4"
)

// maxReportedColumns bounds the "existing columns are …" hint. A table with 80
// columns must not turn one error into a wall of text; the first ten are enough
// to find the typo.
const maxReportedColumns = 10

// ValidateMapping applies the static rules to one table's mapping. It reads only
// the catalog facts discovery already returned, so it needs no connection: that
// is what makes it the "边改边校验" half of doc/410 §7.3, cheap enough to run on
// every keystroke and testable without a database.
//
// The returned problems are ordered by the rule's appearance order in §7.1, not
// by field, so the first message is always the most fundamental one: "this table
// does not exist" before "this column is not text".
func ValidateMapping(t TableInfo, m TableMapping) []MappingProblem {
	var problems []MappingProblem
	add := func(field, rule, format string, args ...any) {
		problems = append(problems, MappingProblem{
			Table:   t.Name,
			Field:   field,
			Rule:    rule,
			Message: fmt.Sprintf(format, args...),
		})
	}

	columns := make(map[string]ColumnInfo, len(t.Columns))
	for _, c := range t.Columns {
		columns[c.Name] = c
	}
	// S2 is checked first and its verdict gates the type rules: a typo'd column
	// name cannot also be judged on its type, and reporting both would tell the
	// operator to fix a column they got wrong twice.
	missing := false
	checkColumns := func(field string, names []string) {
		for _, name := range names {
			if _, ok := columns[name]; ok || name == "*" {
				continue
			}
			missing = true
			add(field, RuleColumnMissing, "列 %s 不在表 %s 里（现有列：%s）",
				name, t.Name, columnHint(t.Columns))
		}
	}
	checkColumns("primary_key", m.PrimaryKey)
	checkColumns("content_columns", m.ContentColumns)
	checkColumns("timestamp_column", nonEmpty(m.TimestampColumn))
	checkColumns("metadata_columns", m.MetadataColumns)
	checkColumns("soft_delete_column", nonEmpty(m.SoftDeleteColumn))
	checkColumns("exclude_columns", m.ExcludeColumns)

	// S3
	if len(m.PrimaryKey) == 0 {
		add("primary_key", RulePrimaryKeyEmpty,
			"主键不能为空：文档身份由主键决定，没有主键的表无法判定「同一条记录」")
	}
	// S10: `exclude_columns` only subtracts from `content_columns: "*"`. Next to an
	// explicit column list the provider refuses the pair (40333), so the static
	// pass has to say it before the operator meets it at submit time.
	if len(m.ExcludeColumns) > 0 && !m.ContentAll && !containsString(m.ContentColumns, "*") {
		add("exclude_columns", RuleExcludeNoAll,
			"排除列只在内容列为 * 时生效；已指定内容列时，把不要的列从内容列里去掉即可")
	}
	// S4
	if len(m.ContentColumns) == 0 && !m.ContentAll {
		add("content_columns", RuleContentEmpty, "内容列不能为空；若要整行渲染请填 *")
	}
	// S5: a column in two roles is a contradiction the scan cannot resolve — it is
	// either the identity or the body, and a scan that guesses produces documents
	// that are either duplicated or empty.
	for _, overlap := range overlappingRoles(m) {
		add(overlap.field, RuleColumnOverlap,
			"列 %s 同时出现在%s里，请二选一", overlap.column, overlap.roles)
	}

	if !missing {
		// S7/S8/S6 only make sense once every name resolves.
		for _, name := range m.PrimaryKey {
			c := columns[name]
			if !stableIdentityType(c.Type) {
				add("primary_key", RuleIdentityType,
					"主键 %s 的类型 %s 不能作为文档身份（需要可稳定渲染为文本的类型）", name, displayType(c.Type))
			}
		}
		if !m.ContentAll {
			for _, name := range m.ContentColumns {
				if name == "*" {
					continue
				}
				c := columns[name]
				if !textType(c.Type) {
					add("content_columns", RuleContentType,
						"内容列 %s 是 %s，无法渲染为文本", name, displayType(c.Type))
				}
			}
		}
		if m.TimestampColumn != "" {
			c := columns[m.TimestampColumn]
			if !temporalType(c.Type) {
				add("timestamp_column", RuleTimestampType,
					"时间列必须是时间类型，%s 当前是 %s", m.TimestampColumn, displayType(c.Type))
			}
		}
	}
	return problems
}

// ValidateTableMapping is ValidateMapping plus the two facts only the discovery
// list can supply: the table exists (S1) and the request does not ask for more
// tables than a connector may hold (S9 is checked by the caller, once, because it
// is a property of the request rather than of a table).
func ValidateTableMapping(tables []TableInfo, table string, m TableMapping) []MappingProblem {
	info, ok := findTable(tables, table)
	if !ok {
		return []MappingProblem{{
			Table:   table,
			Field:   "table",
			Rule:    RuleTableMissing,
			Message: fmt.Sprintf("表 %s 在源库中不存在（可能已被删除或改名）", table),
		}}
	}
	return ValidateMapping(info, m)
}

// ValidateTableCount enforces S9's count half. It is separate from the per-table
// rules because it answers a question about the whole request, and because the
// number that matters (`connector.max_tables`) belongs to the connector, not to a
// table.
func ValidateTableCount(n, max int) []MappingProblem {
	if max <= 0 || n <= max {
		return nil
	}
	return []MappingProblem{{
		Field:   "tables",
		Rule:    RuleTableCount,
		Message: fmt.Sprintf("单连接器最多 %d 张表，当前 %d 张", max, n),
	}}
}

type roleOverlap struct {
	column string
	field  string
	roles  string
}

// mappingRole is one field of a mapping with the Chinese role name the message
// uses, so a conflict reads like a sentence ("内容列与排除列") instead of a field
// list.
type mappingRole struct {
	field string
	name  string
	names []string
}

// overlappingRoles reports every column that plays two mutually exclusive roles.
// `content_all` is exempt on the content side: "*" plus an exclusion list is the
// documented way to say "everything except these", so a column in
// `exclude_columns` there is the rule working, not a conflict.
func overlappingRoles(m TableMapping) []roleOverlap {
	roleList := []mappingRole{
		{"primary_key", "主键", m.PrimaryKey},
	}
	if !m.ContentAll {
		roleList = append(roleList, mappingRole{"content_columns", "内容列", m.ContentColumns})
	}
	roleList = append(roleList,
		mappingRole{"metadata_columns", "元数据列", m.MetadataColumns},
		mappingRole{"soft_delete_column", "软删列", nonEmpty(m.SoftDeleteColumn)},
		mappingRole{"exclude_columns", "排除列", m.ExcludeColumns},
	)

	seen := map[string][]mappingRole{}
	order := make([]string, 0, 8)
	for _, role := range roleList {
		for _, name := range role.names {
			if name == "" || name == "*" {
				continue
			}
			if _, ok := seen[name]; !ok {
				order = append(order, name)
			}
			seen[name] = append(seen[name], role)
		}
	}
	var out []roleOverlap
	for _, name := range order {
		if len(seen[name]) < 2 {
			continue
		}
		parts := make([]string, len(seen[name]))
		for i, role := range seen[name] {
			parts[i] = role.name
		}
		out = append(out, roleOverlap{
			column: name,
			field:  seen[name][0].field,
			roles:  strings.Join(parts, "与"),
		})
	}
	return out
}

// stableIdentityType rejects the types whose text rendering is not a stable key:
// a `bytea`/`geometry` renders differently (or not at all) per driver and
// deployment, and the document identity is the one string that must not drift
// between two runs of the same row (doc/410 §7.1 S7).
func stableIdentityType(typ string) bool {
	return !hasTypePrefix(typ, "bytea", "blob", "geometry", "point", "polygon", "linestring",
		"json", "jsonb", "xml", "interval")
}

// displayType keeps the message readable: the catalog reports `character varying`
// for what an operator calls `varchar` in their DDL.
func displayType(typ string) string {
	if strings.TrimSpace(typ) == "" {
		return "(未知类型)"
	}
	return typ
}

func columnHint(columns []ColumnInfo) string {
	names := make([]string, 0, len(columns))
	for _, c := range columns {
		names = append(names, c.Name)
		if len(names) == maxReportedColumns {
			names = append(names, "…")
			break
		}
	}
	if len(names) == 0 {
		return "（无）"
	}
	return strings.Join(names, ", ")
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func findTable(tables []TableInfo, name string) (TableInfo, bool) {
	for _, t := range tables {
		if t.Name == name {
			return t, true
		}
	}
	return TableInfo{}, false
}
