package connector

import (
	"reflect"
	"testing"
)

// cols is a shorthand for building a column list in a table-driven test.
func cols(pairs ...string) []ColumnInfo {
	out := make([]ColumnInfo, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, ColumnInfo{Name: pairs[i], Type: pairs[i+1]})
	}
	return out
}

func reasonFor(t *testing.T, s TableSuggestion, field string) SuggestionReason {
	t.Helper()
	for _, r := range s.Reasons {
		if r.Field == field {
			return r
		}
	}
	t.Fatalf("no reason for %q in %#v", field, s.Reasons)
	return SuggestionReason{}
}

func TestSuggestIdentity(t *testing.T) {
	cases := []struct {
		name     string
		table    TableInfo
		wantPK   []string
		wantRule string
		wantConf string
		wantStat string
	}{
		{
			name: "R1 primary key wins over unique indexes",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("doc_id", "bigint", "slug", "varchar", "body", "text"),
				PrimaryKey: []string{"doc_id"},
				UniqueKeys: [][]string{{"slug"}}},
			wantPK: []string{"doc_id"}, wantRule: "R1", wantConf: confidenceProven, wantStat: SuggestionReady,
		},
		{
			name: "R1 keeps composite key in constraint order, not ordinal order",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("doc_id", "bigint", "chapter", "text", "body", "text"),
				PrimaryKey: []string{"chapter", "doc_id"}},
			wantPK: []string{"chapter", "doc_id"}, wantRule: "R1", wantConf: confidenceProven, wantStat: SuggestionReady,
		},
		{
			name: "R2 single fully-not-null unique index is an identity",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("document_id", "bigint", "body", "text"),
				UniqueKeys: [][]string{{"document_id"}}},
			wantPK: []string{"document_id"}, wantRule: "R2", wantConf: confidenceProven, wantStat: SuggestionReady,
		},
		{
			name: "R3 several unique indexes: fewest columns, and the row needs review",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("a", "bigint", "b", "bigint", "body", "text"),
				UniqueKeys: [][]string{{"a"}, {"a", "b"}}},
			wantPK: []string{"a"}, wantRule: "R3", wantConf: confidenceProbable, wantStat: SuggestionReview,
		},
		{
			name: "R4 no constraint, `id` heuristic, still unverified",
			table: TableInfo{Name: "t", Kind: "table",
				Columns: cols("id", "integer", "body", "text")},
			wantPK: []string{"id"}, wantRule: "R4", wantConf: confidenceAfterProbe, wantStat: SuggestionUnverified,
		},
		{
			name: "R4 prefers id over a foreign key and over code",
			table: TableInfo{Name: "t", Kind: "table",
				Columns: cols("owner_id", "bigint", "doc_id", "bigint", "id", "bigint", "body", "text")},
			wantPK: []string{"id"}, wantRule: "R4", wantConf: confidenceAfterProbe, wantStat: SuggestionUnverified,
		},
		{
			// `<singular>_id` is in the documented heuristic (doc/410 §6.2 R4), so a lone
			// `owner_id` *is* suggested — and the reason says why that is safe: the probe
			// the status demands is exactly what rejects a foreign key (R5).
			name: "R4 a lone <name>_id is suggested, but only as proven_after_probe",
			table: TableInfo{Name: "t", Kind: "table",
				Columns: cols("owner_id", "bigint", "body", "text")},
			wantPK: []string{"owner_id"}, wantRule: "R4", wantConf: confidenceAfterProbe, wantStat: SuggestionUnverified,
		},
		{
			name: "no constraint and no identity column: blocked",
			table: TableInfo{Name: "t", Kind: "table",
				Columns: cols("body", "text", "created_at", "timestamp")},
			wantPK: nil, wantRule: "none", wantConf: confidenceUnverified, wantStat: SuggestionBlocked,
		},
		{
			name: "R6 a view is never proven",
			table: TableInfo{Name: "v", Kind: "view",
				Columns: cols("id", "uuid", "body", "text")},
			wantPK: []string{"id"}, wantRule: "R6", wantConf: confidenceAfterProbe, wantStat: SuggestionUnverified,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := SuggestTable(tc.table)
			if !reflect.DeepEqual(s.Mapping.PrimaryKey, tc.wantPK) {
				t.Fatalf("primary key = %#v, want %#v", s.Mapping.PrimaryKey, tc.wantPK)
			}
			r := reasonFor(t, s, "primary_key")
			if r.Rule != tc.wantRule || r.Confidence != tc.wantConf {
				t.Fatalf("reason = %s/%s, want %s/%s", r.Rule, r.Confidence, tc.wantRule, tc.wantConf)
			}
			if s.Status != tc.wantStat {
				t.Fatalf("status = %s, want %s", s.Status, tc.wantStat)
			}
		})
	}
}

func TestSuggestContent(t *testing.T) {
	cases := []struct {
		name   string
		table  TableInfo
		want   []string
		all    bool
		rule   string
		status string
	}{
		{
			name: "C1 text columns only, minus identity and timestamp",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("doc_id", "bigint", "title", "varchar", "body", "text", "updated_at", "timestamp"),
				PrimaryKey: []string{"doc_id"}},
			want: []string{"title", "body"}, rule: "C1", status: SuggestionReady,
		},
		{
			name: "C2 no text column at all renders the whole row",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("id", "bigint", "amount", "numeric"),
				PrimaryKey: []string{"id"}},
			all: true, rule: "C2", status: SuggestionReview,
		},
		{
			name: "C3 many text columns are all kept but flagged",
			table: TableInfo{Name: "t", Kind: "table",
				Columns: cols("id", "bigint", "c1", "text", "c2", "text", "c3", "text", "c4", "text",
					"c5", "text", "c6", "text", "c7", "text", "c8", "text", "c9", "text", "c10", "text",
					"c11", "text", "c12", "text", "c13", "text"),
				PrimaryKey: []string{"id"}},
			want: []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9", "c10", "c11", "c12", "c13"},
			rule: "C3", status: SuggestionReview,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := SuggestTable(tc.table)
			if !reflect.DeepEqual(s.Mapping.ContentColumns, tc.want) {
				t.Fatalf("content = %#v, want %#v", s.Mapping.ContentColumns, tc.want)
			}
			if s.Mapping.ContentAll != tc.all {
				t.Fatalf("content_all = %v, want %v", s.Mapping.ContentAll, tc.all)
			}
			if r := reasonFor(t, s, "content_columns"); r.Rule != tc.rule {
				t.Fatalf("rule = %s, want %s", r.Rule, tc.rule)
			}
			if s.Status != tc.status {
				t.Fatalf("status = %s, want %s", s.Status, tc.status)
			}
		})
	}
}

func TestSuggestTimestamp(t *testing.T) {
	cases := []struct {
		name   string
		table  TableInfo
		want   string
		rule   string
		status string
	}{
		{
			name: "T1 name and type agree",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("id", "bigint", "body", "text", "dt", "timestamptz", "updated_at", "timestamptz"),
				PrimaryKey: []string{"id"}},
			want: "updated_at", rule: "T1", status: SuggestionReady,
		},
		{
			name: "T2 exactly one temporal column",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("id", "bigint", "body", "text", "seen_at", "datetime"),
				PrimaryKey: []string{"id"}},
			want: "seen_at", rule: "T2", status: SuggestionReady,
		},
		{
			name: "T3 several temporal columns: created_at, and say what it costs",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("id", "bigint", "created_at", "timestamp", "occurred_on", "date"),
				PrimaryKey: []string{"id"}},
			want: "created_at", rule: "T3", status: SuggestionReview,
		},
		{
			name: "T4 a timestamp stored as varchar is not suggested",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("id", "bigint", "body", "text", "updated_at", "varchar"),
				PrimaryKey: []string{"id"}},
			want: "", rule: "T4", status: SuggestionReview,
		},
		{
			name: "T5 no temporal column",
			table: TableInfo{Name: "t", Kind: "table",
				Columns:    cols("id", "bigint", "body", "text"),
				PrimaryKey: []string{"id"}},
			want: "", rule: "T5", status: SuggestionReady, // informational: nothing to fix
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := SuggestTable(tc.table)
			if s.Mapping.TimestampColumn != tc.want {
				t.Fatalf("timestamp = %q, want %q", s.Mapping.TimestampColumn, tc.want)
			}
			if r := reasonFor(t, s, "timestamp_column"); r.Rule != tc.rule {
				t.Fatalf("rule = %s, want %s", r.Rule, tc.rule)
			}
			if s.Status != tc.status {
				t.Fatalf("status = %s, want %s", s.Status, tc.status)
			}
		})
	}
}

func TestSuggestMetadataSoftDeleteAndExclusion(t *testing.T) {
	table := TableInfo{Name: "t", Kind: "table", PrimaryKey: []string{"id"}, Columns: cols(
		"id", "bigint",
		"body", "text",
		"updated_at", "timestamptz",
		"category", "varchar",
		"owner", "varchar",
		"is_deleted", "boolean",
		"internal_memo", "text",
		"password_hash", "varchar",
	)}
	s := SuggestTable(table)

	if want := []string{"category", "owner"}; !reflect.DeepEqual(s.Mapping.MetadataColumns, want) {
		t.Fatalf("metadata = %#v, want %#v", s.Mapping.MetadataColumns, want)
	}
	if r := reasonFor(t, s, "metadata_columns"); r.Rule != "M1" {
		t.Fatalf("metadata rule = %s", r.Rule)
	}
	if s.Mapping.SoftDeleteColumn != "is_deleted" {
		t.Fatalf("soft delete = %q", s.Mapping.SoftDeleteColumn)
	}
	// The values the scan will apply must be in the payload, or the wizard shows
	// "withhold rows where is_deleted is (nothing)" next to a reason that names
	// 1/true/t/yes/y.
	if len(s.Mapping.SoftDeleteValues) == 0 || s.Mapping.SoftDeleteValues[0] != "1" {
		t.Fatalf("soft delete values = %v, want the scan's default set", s.Mapping.SoftDeleteValues)
	}
	if r := reasonFor(t, s, "soft_delete_column"); r.Rule != "D1" || r.Confidence != confidenceProbable {
		t.Fatalf("soft delete reason = %s/%s", r.Rule, r.Confidence)
	}
	// `exclude_columns` next to an explicit content list is refused by the provider
	// (40333), so the suggestion must not carry it: internal_memo/password_hash are
	// out of the mapping because they never became content columns, not because a
	// field says so.
	if len(s.Mapping.ExcludeColumns) != 0 {
		t.Fatalf("exclude = %#v, want none next to an explicit content list", s.Mapping.ExcludeColumns)
	}
	for _, r := range s.Reasons {
		if r.Field == "exclude_columns" {
			t.Fatalf("reason %q explains a field the mapping does not carry", r.Text)
		}
	}
	// A guessed soft-delete column is a review item, not a ready row.
	if s.Status != SuggestionReview {
		t.Fatalf("status = %s, want %s", s.Status, SuggestionReview)
	}

	// S5 by construction: no column may appear in two roles. `internal_memo` is
	// excluded, so it is not content; is_deleted is soft-delete, so it is neither.
	roles := map[string]int{}
	for _, c := range s.Mapping.PrimaryKey {
		roles[c]++
	}
	for _, c := range s.Mapping.ContentColumns {
		roles[c]++
	}
	for _, c := range s.Mapping.MetadataColumns {
		roles[c]++
	}
	for _, c := range s.Mapping.ExcludeColumns {
		roles[c]++
	}
	if s.Mapping.TimestampColumn != "" {
		roles[s.Mapping.TimestampColumn]++
	}
	if s.Mapping.SoftDeleteColumn != "" {
		roles[s.Mapping.SoftDeleteColumn]++
	}
	for col, n := range roles {
		if n > 1 {
			t.Fatalf("column %q assigned to %d roles", col, n)
		}
	}
}

// A table with nothing readable as text takes the whole row, and only then does
// `exclude_columns` mean anything — that is the one mode where the provider
// accepts it, so it is the one mode where the suggestion may use it.
func TestSuggestExclusionOnlyInContentAllMode(t *testing.T) {
	table := TableInfo{Name: "t", Kind: "table", PrimaryKey: []string{"id"}, Columns: cols(
		"id", "bigint",
		"payload", "bytea",
		"internal_memo", "text",
		"secret_note", "text",
	)}
	s := SuggestTable(table)

	if !s.Mapping.ContentAll || len(s.Mapping.ContentColumns) != 0 {
		t.Fatalf("content = %#v all=%v, want the whole-row mode", s.Mapping.ContentColumns, s.Mapping.ContentAll)
	}
	if want := []string{"internal_memo", "secret_note"}; !reflect.DeepEqual(s.Mapping.ExcludeColumns, want) {
		t.Fatalf("exclude = %#v, want %#v", s.Mapping.ExcludeColumns, want)
	}
	if r := reasonFor(t, s, "exclude_columns"); r.Rule != "S1" || r.Confidence != confidencePolicy {
		t.Fatalf("exclude reason = %s/%s", r.Rule, r.Confidence)
	}
	// The suggestion has to survive its own validator: that is the whole point of
	// the mapping arriving pre-filled.
	if problems := ValidateMapping(table, s.Mapping); len(problems) != 0 {
		t.Fatalf("the suggestion is rejected by ValidateMapping: %v", rulesOf(problems))
	}
}

func TestSuggestStatusPrecedence(t *testing.T) {
	// blocked beats unverified beats review: a table with no identity must not
	// present as "one field to look at".
	blocked := TableInfo{Name: "audit", Kind: "table", Columns: cols("body", "text")}
	if s := SuggestTable(blocked); s.Status != SuggestionBlocked {
		t.Fatalf("status = %s, want blocked", s.Status)
	}
	all := SuggestTables([]TableInfo{blocked})
	if len(all) != 1 || all[0].Table != "audit" {
		t.Fatalf("SuggestTables lost the table name: %#v", all)
	}
}

func TestSplitDiscoveredKeys(t *testing.T) {
	keys := []discoveredKey{
		{table: "t", id: "1", primary: true, columns: []string{"doc_id"}, notNull: []bool{true}},
		{table: "t", id: "2", columns: []string{"slug"}, notNull: []bool{true}},
		{table: "t", id: "3", columns: []string{"path", "lang"}, notNull: []bool{true, true}},
		{table: "t", id: "4", columns: []string{"email"}, notNull: []bool{false}}, // nullable unique: not an identity
		{table: "t", id: "5", columns: []string{"doc_id"}, notNull: []bool{true}}, // repeats the PK
	}
	pk, unique := splitDiscoveredKeys(keys)
	if !reflect.DeepEqual(pk, []string{"doc_id"}) {
		t.Fatalf("pk = %#v", pk)
	}
	want := [][]string{{"slug"}, {"path", "lang"}} // fewest columns first
	if !reflect.DeepEqual(unique, want) {
		t.Fatalf("unique = %#v, want %#v", unique, want)
	}

	// Without the primary-key index the same columns arrive as an ordinary unique
	// index, so they are offered; the nullable one still is not.
	pk, unique = splitDiscoveredKeys(keys[1:])
	if pk != nil || !reflect.DeepEqual(unique, [][]string{{"doc_id"}, {"slug"}, {"path", "lang"}}) {
		t.Fatalf("without pk: pk=%#v unique=%#v", pk, unique)
	}
}

func TestTextAndTemporalTypeVocabulary(t *testing.T) {
	text := []string{"text", "varchar", "character varying", "jsonb", "longtext", "char"}
	for _, typ := range text {
		if !textType(typ) {
			t.Fatalf("%q should read as text", typ)
		}
	}
	for _, typ := range []string{"bigint", "numeric", "bytea", "boolean"} {
		if textType(typ) {
			t.Fatalf("%q should not read as text", typ)
		}
	}
	for _, typ := range []string{"timestamp", "timestamp without time zone", "timestamptz", "date", "datetime"} {
		if !temporalType(typ) {
			t.Fatalf("%q should read as temporal", typ)
		}
	}
	if temporalType("interval") {
		t.Fatal("interval is not a point in time")
	}
	if identityType("interval") {
		t.Fatal("interval is not an identity type")
	}
}
