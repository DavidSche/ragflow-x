package connector

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// ProbeTable runs the two probes that answer "can this mapping identify a row?"
// (doc/410 §7.2) against a live source, reading only.
//
// The SQL is one shape with one knob, not two code paths: every probe reads from
// a derived table — `(SELECT keys FROM t LIMIT N) AS s`, or the same without the
// LIMIT when the table is small enough to prove. That single shape is why the
// conclusion can be three-valued instead of a guess: when the derived table came
// back with fewer rows than its bound we saw the whole table (`proven`), and when
// it filled the bound there may be more (`sampled`). Nothing here needs the
// source's estimate to be right — an estimate that is stale, or 0 because nobody
// ever ran ANALYZE, only changes how much is read, not what the answer claims.
func (p *databaseProvider) ProbeTable(ctx context.Context, spec map[string]any, cred map[string]string, limits ProbeLimits) (TableProbeResult, error) {
	ds, err := parseDBSpec(p.dialect, spec)
	if err != nil {
		return TableProbeResult{}, err
	}
	if len(ds.PK) == 0 {
		return TableProbeResult{}, errors.New("cannot probe identity: the mapping has no primary key")
	}
	db, err := p.open(ds, cred)
	if err != nil {
		return TableProbeResult{}, err
	}
	limits = defaultProbeLimits(limits)
	ctx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()

	// A wildcard content spec resolves against the live column order, exactly as a
	// scan does: the probe must read the same columns the run will read, or it is
	// testing a different mapping.
	if _, cerr := p.columns(ctx, db, ds); cerr != nil {
		return TableProbeResult{}, cerr
	}
	resolved, rerr := ds.resolve(p.columnOrder(ds))
	if rerr != nil {
		return TableProbeResult{}, rerr
	}

	result := TableProbeResult{Table: ds.Table}
	result.Identity = p.probeIdentity(ctx, db, resolved, limits)
	if check, ok := p.probeContent(ctx, db, resolved); ok {
		result.Content = &check
	}
	return result, nil
}

// probeIdentity reads the identity rows once and answers both questions from that
// one read: how many rows had a NULL key (P2) and whether any key repeats (P1).
// Two statements would mean two scans of the same rows and could even disagree —
// the table is not frozen between them.
func (p *databaseProvider) probeIdentity(ctx context.Context, db *sql.DB, ds dbSpec, limits ProbeLimits) ProbeCheck {
	full, bound := probeCoverage(limits)
	source := ds.probeSource(ds.PK, bound)
	nullCond := make([]string, len(ds.PK))
	for i, c := range ds.PK {
		nullCond[i] = "s." + ds.quoteIdent(c) + " IS NULL"
	}

	var examined, nulls int64
	aggregate := "SELECT COUNT(*), COALESCE(SUM(CASE WHEN " + strings.Join(nullCond, " OR ") +
		" THEN 1 ELSE 0 END), 0) FROM " + source
	rows, err := p.queryReadOnly(ctx, db, aggregate)
	if err != nil {
		note, _ := probeErrorNote(err)
		return identityCheck(nil, 0, 0, ProbeNotChecked, note)
	}
	if rows.Next() {
		if err := rows.Scan(&examined, &nulls); err != nil {
			_ = rows.Close()
			note, _ := probeErrorNote(err)
			return identityCheck(nil, 0, 0, ProbeNotChecked, note)
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		note, _ := probeErrorNote(err)
		return identityCheck(nil, 0, 0, ProbeNotChecked, note)
	}

	verdict := ProbeProven
	note := ""
	if examined == 0 {
		// Zero rows cannot prove a key: "no duplicates among nothing" reads as a
		// pass while saying nothing. The run will upload nothing and report that.
		return identityCheck(nil, 0, 0, ProbeNotChecked, "表当前没有行，未能验证唯一性")
	}
	if !full && examined >= int64(bound) {
		// The bound was filled, so there is at least one row we did not look at.
		verdict = ProbeSampled
	}

	dups, derr := p.probeDuplicates(ctx, db, ds, source)
	if derr != nil {
		// The aggregate answered, so the table is readable; a failing duplicate
		// query is a *weaker* answer, not a failure of the mapping. Say so instead
		// of returning the row as proven.
		verdict = ProbeNotChecked
		note, _ = probeErrorNote(derr)
	}
	return identityCheck(dups, examined, nulls, verdict, note)
}

// probeDuplicates returns up to a handful of example keys that appear more than
// once. Examples matter: "your key is not unique" without a value to look at
// leaves an operator hunting in a table they may not be able to query directly.
func (p *databaseProvider) probeDuplicates(ctx context.Context, db *sql.DB, ds dbSpec, source string) ([]string, error) {
	keys := make([]string, len(ds.PK))
	notNull := make([]string, len(ds.PK))
	for i, c := range ds.PK {
		keys[i] = "s." + ds.quoteIdent(c)
		notNull[i] = keys[i] + " IS NOT NULL"
	}
	// NULL keys are excluded here even though SQL would happily group them: a group
	// of NULLs is not a duplicate key, it is the P2 case, and reporting it as P1
	// tells the operator the wrong thing to fix.
	query := "SELECT " + strings.Join(keys, ", ") + " FROM " + source +
		" WHERE " + strings.Join(notNull, " AND ") +
		" GROUP BY " + strings.Join(keys, ", ") + " HAVING COUNT(*) > 1" + ds.limitClause(5)
	rows, err := p.queryReadOnly(ctx, db, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		values := make([]any, len(ds.PK))
		dest := make([]any, len(ds.PK))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, duplicateKeyText(values))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// probeContent reads one row of the content columns. It proves exactly one thing
// — the driver can hand these columns over as strings — and nothing about the
// values, which is why the verdict is `proven` or `not_checked` and never a
// judgement on the data (doc/410 §7.2 P4).
func (p *databaseProvider) probeContent(ctx context.Context, db *sql.DB, ds dbSpec) (ProbeCheck, bool) {
	cols := ds.selectedColumns()
	query := ds.selectPrefix() + ds.quotedList(cols) + " FROM " + ds.qualifiedTable() + ds.limitClause(1)
	rows, err := p.queryReadOnly(ctx, db, query)
	if err != nil {
		note, _ := probeErrorNote(err)
		return ProbeCheck{Field: "content_columns", Verdict: ProbeNotChecked, Note: note}, true
	}
	defer func() { _ = rows.Close() }()
	values := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range values {
		dest[i] = &values[i]
	}
	check := ProbeCheck{Field: "content_columns", Verdict: ProbeProven}
	if rows.Next() {
		check.ExaminedRows = 1
		if err := rows.Scan(dest...); err != nil {
			note, _ := probeErrorNote(err)
			return ProbeCheck{Field: "content_columns", Verdict: ProbeNotChecked, Note: note}, true
		}
	} else {
		// An empty table proves nothing about readability, and an empty source is
		// not a mapping problem: the run will upload nothing and say so.
		check.Verdict = ProbeNotChecked
		check.Note = "表当前没有行，未能验证内容列可读"
	}
	if err := rows.Err(); err != nil {
		note, _ := probeErrorNote(err)
		return ProbeCheck{Field: "content_columns", Verdict: ProbeNotChecked, Note: note}, true
	}
	return check, true
}

// probeCoverage decides how much to read: the whole table when the estimate says
// it is cheap enough to prove, otherwise a bounded sample. `bound` is the number
// of rows the derived table is allowed to return — 0 means no LIMIT.
func probeCoverage(limits ProbeLimits) (full bool, bound int) {
	limits = defaultProbeLimits(limits)
	if limits.EstimatedRows > 0 && limits.EstimatedRows <= limits.FullScanMaxRows {
		return true, 0
	}
	return false, limits.SampleRows
}

// probeSource is the derived table every identity probe reads from. Keeping the
// alias in one place is what makes "full" and "sampled" the same query with a
// different bound instead of two queries that can drift apart.
func (ds dbSpec) probeSource(cols []string, bound int) string {
	src := "(SELECT " + ds.quotedList(cols) + " FROM " + ds.qualifiedTable()
	if bound > 0 {
		src += ds.limitClause(bound)
	}
	return src + ") AS s"
}
