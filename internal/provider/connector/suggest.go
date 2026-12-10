package connector

import (
	"fmt"
	"sort"
	"strings"
)

// Table-suggestion statuses (doc/410 §6.7). They are four words rather than a
// boolean because the four remedies are different: `ready` needs nothing,
// `review` needs a human to look at one field, `unverified` needs a probe that
// only the runtime can run, and `blocked` needs a human to name an identity the
// catalog does not have.
const (
	SuggestionReady      = "ready"
	SuggestionReview     = "review"
	SuggestionUnverified = "unverified"
	SuggestionBlocked    = "blocked"
)

// Suggestion confidences. `proven` is a catalog fact (constraint, type),
// `probable` is a name or shape heuristic, `proven_after_probe` is a heuristic
// the runtime still has to verify (doc/410 §6.2 R4), `policy` is a decision this
// tree makes for the operator (sensitive columns), and `unverified` is "we have
// nothing to stand on".
const (
	confidenceProven     = "proven"
	confidenceProbable   = "probable"
	confidenceAfterProbe = "proven_after_probe"
	confidencePolicy     = "policy"
	confidenceUnverified = "unverified"
)

// SuggestionReason is one sentence of "why this default". Every field carries
// one, because a wizard that shows a default without a reason teaches the
// operator to accept defaults — and the first wrong one costs more than the time
// this text saves (doc/410 §6.6).
type SuggestionReason struct {
	Field      string `json:"field"`      // primary_key | content_columns | timestamp_column | metadata_columns | soft_delete_column | exclude_columns
	Rule       string `json:"rule"`       // stable rule code: R1..R6, C1..C4, T1..T5, M1, D1, S1
	Confidence string `json:"confidence"` // proven | probable | proven_after_probe | policy | unverified
	Text       string `json:"text"`       // one sentence for a human
}

// TableMapping is one table's spec half, in the field names `spec` already uses —
// so a wizard can copy a suggestion into the form (and post it back to validate)
// without a second vocabulary (doc/410 §8.2). The suggestion and the validator
// share this type on purpose: a mapping the wizard cannot validate, or one the
// validator does not recognise, would each be a bug of the same kind.
type TableMapping struct {
	PrimaryKey       []string `json:"primary_key"`
	ContentColumns   []string `json:"content_columns"`
	ContentAll       bool     `json:"content_all"`
	TimestampColumn  string   `json:"timestamp_column"`
	MetadataColumns  []string `json:"metadata_columns"`
	SoftDeleteColumn string   `json:"soft_delete_column"`
	SoftDeleteValues []string `json:"soft_delete_values"`
	ExcludeColumns   []string `json:"exclude_columns"`
}

// TableSuggestion is one table's answer. `Status` is derived from the reasons,
// never set by hand: a status that disagrees with its own reasons is the kind of
// drift an operator finds only after a run published something they did not want.
type TableSuggestion struct {
	Table         string             `json:"table"`
	Kind          string             `json:"kind"`
	EstimatedRows int64              `json:"estimated_rows,omitempty"`
	Columns       []ColumnInfo       `json:"columns"`
	Mapping       TableMapping       `json:"mapping"`
	Reasons       []SuggestionReason `json:"reasons"`
	Status        string             `json:"status"`
}

// SuggestTable derives one table's default mapping from its catalog facts alone.
//
// It is a pure function of TableInfo on purpose (doc/410 §6.7): the rules are the
// part that needs a table-driven test, and a rule that can only be exercised
// against a live database is a rule nobody tests. Nothing here connects to the
// source, and nothing here probes — the two rules that need data (R4's uniqueness,
// P1/P2 in the validate step) leave the status at `unverified` so the missing
// proof is visible instead of assumed.
func SuggestTable(t TableInfo) TableSuggestion {
	cols := make([]ColumnInfo, len(t.Columns))
	copy(cols, t.Columns)
	s := TableSuggestion{
		Table:         t.Name,
		Kind:          t.Kind,
		EstimatedRows: t.EstimatedRows,
		Columns:       cols,
	}

	pk, pkReason, pkHint := inferIdentity(t)
	taken := make(map[string]bool, len(pk)+4)
	for _, c := range pk {
		taken[c] = true
	}

	exclude := sensitiveColumns(t.Columns)
	for _, c := range exclude {
		taken[c] = true
	}

	ts, tsReason, tsHint := inferTimestamp(t, taken)
	if ts != "" {
		taken[ts] = true
	}
	meta, metaReason, metaHint := inferMetadata(t, taken)
	for _, c := range meta {
		taken[c] = true
	}
	soft, softReason, softHint := inferSoftDelete(t, taken)
	if soft != "" {
		taken[soft] = true
	}
	content, contentAll, contentReason, contentHint := inferContent(t, taken)

	// `exclude_columns` subtracts from `content_columns: "*"` and is refused next to
	// an explicit column list (40333), so recommending it there would hand the
	// operator a mapping the server rejects — the sensitive columns are dropped by
	// `taken` above, which is the same outcome without an illegal field.
	if !contentAll {
		exclude = nil
	}

	s.Mapping = TableMapping{
		PrimaryKey:       pk,
		ContentColumns:   content,
		ContentAll:       contentAll,
		TimestampColumn:  ts,
		MetadataColumns:  meta,
		SoftDeleteColumn: soft,
		ExcludeColumns:   exclude,
	}
	if soft != "" {
		// The values travel with the column, not with the reason text: the wizard
		// renders the mapping it would save, and "this row is deleted when
		// is_deleted is 1/true/t/yes/y" is the same default the scan applies when
		// the spec leaves `soft_delete_values` empty (dbDefaultSoftDeleteValues).
		s.Mapping.SoftDeleteValues = append([]string(nil), dbDefaultSoftDeleteValues...)
	}
	s.Reasons = []SuggestionReason{pkReason, contentReason, tsReason, metaReason, softReason}
	if len(exclude) > 0 {
		s.Reasons = append(s.Reasons, SuggestionReason{
			Field: "exclude_columns", Rule: "S1", Confidence: confidencePolicy,
			Text: "默认排除敏感列：" + strings.Join(exclude, ", ") + "（这些列一旦进知识库，会被检索当正文返回给所有有数据集权限的人）",
		})
	}
	s.Reasons = compactReasons(s.Reasons)
	s.Status = deriveStatus(pkHint, contentHint, tsHint, metaHint, softHint)
	return s
}

// SuggestTables answers for a whole schema, in the order discovery returned.
func SuggestTables(tables []TableInfo) []TableSuggestion {
	out := make([]TableSuggestion, 0, len(tables))
	for _, t := range tables {
		out = append(out, SuggestTable(t))
	}
	return out
}

// compactReasons drops the reasons a suggestion has nothing to say about (a
// table with no metadata column should not carry "metadata: none" in a list the
// wizard renders under the row).
func compactReasons(in []SuggestionReason) []SuggestionReason {
	out := make([]SuggestionReason, 0, len(in))
	for _, r := range in {
		if r.Field == "" || r.Rule == "" {
			continue
		}
		out = append(out, r)
	}
	return out
}

// deriveStatus folds the hints into one word, worst-first. `blocked` wins over
// `unverified` wins over `review`: a table with no identity is not "a table with
// a soft-delete guess to look at", and showing the weaker problem first is how a
// gate opens on a table that cannot produce a stable document key.
func deriveStatus(hints ...string) string {
	status := SuggestionReady
	rank := map[string]int{SuggestionReady: 0, SuggestionReview: 1, SuggestionUnverified: 2, SuggestionBlocked: 3}
	for _, h := range hints {
		if rank[h] > rank[status] {
			status = h
		}
	}
	return status
}

// ---------------------------------------------------------------------------
// Identity (doc/410 §6.2, rules R1–R6)
// ---------------------------------------------------------------------------

func inferIdentity(t TableInfo) ([]string, SuggestionReason, string) {
	if len(t.PrimaryKey) > 0 {
		return clone(t.PrimaryKey), SuggestionReason{
			Field: "primary_key", Rule: "R1", Confidence: confidenceProven,
			Text: "来自主键约束：" + strings.Join(t.PrimaryKey, ", "),
		}, SuggestionReady
	}
	if n := len(t.UniqueKeys); n == 1 {
		return clone(t.UniqueKeys[0]), SuggestionReason{
			Field: "primary_key", Rule: "R2", Confidence: confidenceProven,
			Text: "唯一索引，且每一列都是 NOT NULL：" + strings.Join(t.UniqueKeys[0], ", "),
		}, SuggestionReady
	} else if n > 1 {
		pick := t.UniqueKeys[0] // discovery orders fewest-columns-first
		return clone(pick), SuggestionReason{
			Field: "primary_key", Rule: "R3", Confidence: confidenceProbable,
			Text: fmt.Sprintf("有 %d 组可用的唯一索引，先取列数最少的一组：%s（另有 %d 组可选）",
				len(t.UniqueKeys), strings.Join(pick, ", "), len(t.UniqueKeys)-1),
		}, SuggestionReview
	}

	// R4/R6: no constraint at all. A view always lands here, and so does an old
	// table whose identity lives in a naming convention — the doc is explicit that
	// "no PRIMARY KEY" must not read as "unusable" (doc/410 §6.2).
	name, ok := heuristicIdentityColumn(t.Columns)
	if !ok {
		rule, text := "none", "没有主键约束、没有可用的唯一索引，也没有 id/code 这类身份列，需要人工指定"
		if t.Kind == "view" {
			rule, text = "R6", "视图没有约束，也没有 id/code 这类身份列，需要人工指定身份列"
		}
		return nil, SuggestionReason{
			Field: "primary_key", Rule: rule, Confidence: confidenceUnverified, Text: text,
		}, SuggestionBlocked
	}
	rule := "R4"
	text := "按列名推测身份列：" + name + "（唯一性还没校验，校验通过后才成立；若该列是外键，探测会因重复值拒绝它）"
	if t.Kind == "view" {
		rule, text = "R6", "视图没有约束；按列名推测身份列："+name+"（需要人工确认并实跑唯一性校验）"
	}
	return []string{name}, SuggestionReason{
		Field: "primary_key", Rule: rule, Confidence: confidenceAfterProbe, Text: text,
	}, SuggestionUnverified
}

// heuristicIdentityColumn looks for the column names real schemas use for
// identity when nobody declared a constraint. It deliberately does not look at
// every column called `*_id`: a foreign key (`owner_id`) is an identity of
// *another* row, and suggesting it would make every row with the same owner
// collapse into one document.
func heuristicIdentityColumn(cols []ColumnInfo) (string, bool) {
	best, bestRank := "", 0
	for _, c := range cols {
		name := strings.ToLower(c.Name)
		rank := 0
		switch {
		case name == "id":
			rank = 5
		case name == "uid" || name == "uuid":
			rank = 4
		case strings.HasSuffix(name, "_id") || strings.HasSuffix(name, "no"):
			rank = 3
		case name == "code" || name == "key" || strings.HasSuffix(name, "_code"):
			rank = 2
		}
		if rank == 0 || !identityType(c.Type) {
			continue
		}
		if rank > bestRank {
			best, bestRank = c.Name, rank
		}
	}
	return best, best != ""
}

// ---------------------------------------------------------------------------
// Content (doc/410 §6.3, rules C1–C4)
// ---------------------------------------------------------------------------

func inferContent(t TableInfo, taken map[string]bool) ([]string, bool, SuggestionReason, string) {
	candidates := make([]string, 0, len(t.Columns))
	for _, c := range t.Columns {
		if taken[c.Name] || !textType(c.Type) {
			continue
		}
		candidates = append(candidates, c.Name)
	}
	if len(candidates) == 0 {
		return nil, true, SuggestionReason{
			Field: "content_columns", Rule: "C2", Confidence: confidenceProbable,
			Text: "该表没有可读作文本的列，将按整行渲染（会带上 status 之类的噪声，但不会漏内容）",
		}, SuggestionReview
	}
	if len(candidates) > 12 {
		return candidates, false, SuggestionReason{
			Field: "content_columns", Rule: "C3", Confidence: confidenceProbable,
			Text: fmt.Sprintf("文本列有 %d 列，先全选；列数较多，建议排除内部字段", len(candidates)),
		}, SuggestionReview
	}
	return candidates, false, SuggestionReason{
		Field: "content_columns", Rule: "C1", Confidence: confidenceProven,
		Text: "文本列：" + strings.Join(candidates, ", "),
	}, ""
}

// ---------------------------------------------------------------------------
// Timestamp (doc/410 §6.4, rules T1–T5)
// ---------------------------------------------------------------------------

var (
	updatedNames = map[string]bool{
		"updated_at": true, "update_time": true, "modified_at": true, "last_modified": true,
		"gmt_modified": true, "mtime": true, "update_date": true,
	}
	createdNames = map[string]bool{
		"created_at": true, "create_time": true, "created": true, "gmt_create": true,
		"creation_time": true, "inserted_at": true,
	}
)

func inferTimestamp(t TableInfo, taken map[string]bool) (string, SuggestionReason, string) {
	var temporal []ColumnInfo
	for _, c := range t.Columns {
		if temporalType(c.Type) {
			temporal = append(temporal, c)
		}
	}
	for _, c := range temporal {
		if updatedNames[strings.ToLower(c.Name)] && !taken[c.Name] {
			return c.Name, SuggestionReason{
				Field: "timestamp_column", Rule: "T1", Confidence: confidenceProven,
				Text: "命名匹配 + 时间类型：" + c.Name,
			}, ""
		}
	}
	if len(temporal) == 1 && !taken[temporal[0].Name] {
		return temporal[0].Name, SuggestionReason{
			Field: "timestamp_column", Rule: "T2", Confidence: confidenceProbable,
			Text: "表里只有一个时间列：" + temporal[0].Name,
		}, ""
	}
	for _, c := range temporal {
		if createdNames[strings.ToLower(c.Name)] && !taken[c.Name] {
			return c.Name, SuggestionReason{
				Field: "timestamp_column", Rule: "T3", Confidence: confidenceProbable,
				Text: "有多个时间列，先用创建时间 " + c.Name + "：更新不会反映在新旧判断上",
			}, SuggestionReview
		}
	}
	// T4: the column *looks* like a timestamp and is stored as a string. The
	// suggestion leaves it empty on purpose — a default that reads as a date and
	// cannot be compared is worse than no default at all (doc/410 §6.4).
	for _, c := range t.Columns {
		name := strings.ToLower(c.Name)
		if !updatedNames[name] && !createdNames[name] {
			continue
		}
		if textType(c.Type) {
			return "", SuggestionReason{
				Field: "timestamp_column", Rule: "T4", Confidence: confidenceUnverified,
				Text: fmt.Sprintf("时间列看起来是 %s，但类型是 %s：读出来是字符串，不能比较也不能判断新鲜度，所以留空", c.Name, c.Type),
			}, SuggestionReview
		}
	}
	// T5 is informational, not a review item: nothing is wrong with the table and
	// nothing a human can fix in the wizard, so flagging it would push every
	// append-only table into `review` and make that word mean nothing.
	return "", SuggestionReason{
		Field: "timestamp_column", Rule: "T5", Confidence: confidenceUnverified,
		Text: "没有时间列：新鲜度只看同步是否成功，不看源数据是否更新",
	}, ""
}

// ---------------------------------------------------------------------------
// Metadata (doc/410 §6.5, rule M1)
// ---------------------------------------------------------------------------

var metadataNames = map[string]bool{
	"category": true, "cat": true, "type": true, "kind": true, "status": true, "state": true,
	"owner": true, "dept": true, "department": true, "team": true, "level": true,
	"priority": true, "tags": true, "region": true, "lang": true, "source": true, "channel": true,
}

const suggestMaxMetadata = 8

func inferMetadata(t TableInfo, taken map[string]bool) ([]string, SuggestionReason, string) {
	out := make([]string, 0, suggestMaxMetadata)
	extra := 0
	for _, c := range t.Columns {
		if taken[c.Name] || !metadataNames[strings.ToLower(c.Name)] || !shortScalarType(c.Type) {
			continue
		}
		if len(out) >= suggestMaxMetadata {
			extra++
			continue
		}
		out = append(out, c.Name)
	}
	if len(out) == 0 {
		return nil, SuggestionReason{}, ""
	}
	text := "短标量列作元数据：" + strings.Join(out, ", ")
	hint := ""
	if extra > 0 {
		text += fmt.Sprintf("（另有 %d 列命中但超出 %d 列上限）", extra, suggestMaxMetadata)
		hint = SuggestionReview
	}
	return out, SuggestionReason{
		Field: "metadata_columns", Rule: "M1", Confidence: confidenceProbable, Text: text,
	}, hint
}

// ---------------------------------------------------------------------------
// Soft delete (rule D1)
// ---------------------------------------------------------------------------

var softDeleteNames = map[string]bool{
	"is_deleted": true, "deleted": true, "deleted_flag": true, "is_del": true,
	"del_flag": true, "is_deleted_flag": true, "removed": true,
}

// inferSoftDelete is deliberately the narrowest rule in this file. A flagged row
// is *withheld* from the page, so the runtime tombstones the document: a wrong
// guess here deletes knowledge, while a missed guess only leaves a deleted row in
// the index until someone sets the column by hand. A timestamp-shaped
// `deleted_at` is not suggested either — same reason as T4, a bare date is not a
// truthy flag and the scan compares text, not time.
func inferSoftDelete(t TableInfo, taken map[string]bool) (string, SuggestionReason, string) {
	for _, c := range t.Columns {
		name := strings.ToLower(c.Name)
		if taken[c.Name] || !softDeleteNames[name] || !flagType(c.Type) {
			continue
		}
		return c.Name, SuggestionReason{
			Field: "soft_delete_column", Rule: "D1", Confidence: confidenceProbable,
			Text: "按列名与类型认作软删标记：" + c.Name + "（命中 " + strings.Join(dbDefaultSoftDeleteValues, "/") + " 的行不会进知识库）",
		}, SuggestionReview
	}
	return "", SuggestionReason{}, ""
}

// ---------------------------------------------------------------------------
// Sensitive columns (rule S1, doc/410 §6.3)
// ---------------------------------------------------------------------------

// sensitiveColumnNames is a decision, not a discovery: none of these columns is
// ever a document body, and the connector has no gate of its own that would stop
// one from becoming searchable to anybody holding the dataset permission. The
// list errs towards excluding (the operator can add a column back).
var sensitiveColumnNames = map[string]bool{
	"password": true, "passwd": true, "secret": true, "secret_note": true, "token": true,
	"api_key": true, "apikey": true, "private_key": true, "salt": true,
	"internal_memo": true, "memo_internal": true, "id_card": true, "身份证": true,
	"bank_account": true, "credit_card": true,
}

func sensitiveColumns(cols []ColumnInfo) []string {
	var out []string
	for _, c := range cols {
		name := strings.ToLower(strings.TrimSpace(c.Name))
		if sensitiveColumnNames[name] {
			out = append(out, c.Name)
		}
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// Type vocabulary
// ---------------------------------------------------------------------------

// The type tests below match on the source's own words, which is what
// information_schema reports: PostgreSQL spells `timestamp without time zone` and
// `character varying`, MySQL spells `tinyint` and `datetime`. Matching prefixes
// rather than an exhaustive list is what keeps `varchar(64)` (which arrives here
// already stripped to `varchar`) and `timestamp(3)` working.
func hasTypePrefix(typ string, prefixes ...string) bool {
	t := strings.ToLower(strings.TrimSpace(typ))
	for _, p := range prefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

func textType(typ string) bool {
	return hasTypePrefix(typ, "text", "varchar", "char", "character", "json", "jsonb",
		"mediumtext", "longtext", "tinytext", "citext", "nvarchar", "nchar", "clob", "xml")
}

func temporalType(typ string) bool {
	return hasTypePrefix(typ, "timestamp", "date", "datetime", "timestamptz", "smalldatetime")
}

func identityType(typ string) bool {
	if hasTypePrefix(typ, "interval") { // "int" is a prefix of "interval"
		return false
	}
	return hasTypePrefix(typ, "int", "bigint", "smallint", "serial", "bigserial",
		"character", "char", "varchar", "text", "uuid")
}

func shortScalarType(typ string) bool {
	return hasTypePrefix(typ, "int", "bigint", "smallint", "boolean", "bool", "date",
		"varchar", "character", "char", "enum", "text")
}

func flagType(typ string) bool {
	return hasTypePrefix(typ, "boolean", "bool", "tinyint", "smallint", "int", "char(1)", "character(1)")
}

func clone(in []string) []string {
	if in == nil {
		return nil
	}
	return append([]string(nil), in...)
}
