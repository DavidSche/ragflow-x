package connector

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
)

// TestDBProbeReportsUniquenessNullsAndCoverage is doc/410 §7.2's criterion written
// as a measurement: the three verdicts (`proven` / `sampled` / `not_checked`) are
// the feature, so a test that only proved "uniqueness works" would leave the two
// hedge states unverified — and those are exactly the ones an operator reads as
// "we checked" when we did not.
//
// It runs on PostgreSQL because the probe is real SQL against a real planner; a
// sqlite run would prove nothing about the query the wizard issues.
func TestDBProbeReportsUniquenessNullsAndCoverage(t *testing.T) {
	db := dbtest.PostgresDatabase(t, "connector_probe")
	admin, err := sql.Open("pgx", postgresDSNFor(t, db))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	defer func() { _ = admin.Close() }()

	const schema = "probe_contract"
	for _, stmt := range []string{
		`CREATE SCHEMA ` + schema,
		// Clean identity: the probe must prove it and report nothing else.
		`CREATE TABLE ` + schema + `.p_unique (id bigint PRIMARY KEY, title text, body text)`,
		`INSERT INTO ` + schema + `.p_unique (id, title, body)
			SELECT i, 'title ' || i, 'body ' || i FROM generate_series(1, 40) i`,
		// Duplicate keys: no PRIMARY KEY, so the mapping under test is the one a
		// heuristic produced — the case P1 exists for.
		`CREATE TABLE ` + schema + `.p_dup (id bigint NOT NULL, body text)`,
		`INSERT INTO ` + schema + `.p_dup (id, body) VALUES (1,'a'),(1,'b'),(2,'c'),(3,'d'),(3,'e')`,
		// NULL keys: unique-looking values with holes (P2).
		`CREATE TABLE ` + schema + `.p_null (code text, body text)`,
		`INSERT INTO ` + schema + `.p_null (code, body) VALUES ('c1','a'),(NULL,'b'),(NULL,'c'),('c4','d')`,
		// Empty table: nothing to prove about identity or readability.
		`CREATE TABLE ` + schema + `.p_empty (id bigint PRIMARY KEY, title text, body text)`,
		`ANALYZE ` + schema + `.p_unique`,
		`ANALYZE ` + schema + `.p_dup`,
		`ANALYZE ` + schema + `.p_null`,
	} {
		if _, err := admin.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}

	p := NewRegistry().New("postgresql").(*PostgresProvider)
	defer func() { _ = p.Close() }()
	conn := map[string]any{
		"host": db.Host, "port": db.Port, "database": db.Name,
		"schema": schema, "sslmode": db.SSLMode,
	}
	cred := map[string]string{"username": db.User, "password": db.Password}
	probe := func(t *testing.T, table, pk, content string, limits ProbeLimits) TableProbeResult {
		t.Helper()
		spec := map[string]any{
			"table": table, "primary_key": pk, "content_columns": content,
		}
		for k, v := range conn {
			spec[k] = v
		}
		res, err := p.ProbeTable(context.Background(), spec, cred, limits)
		if err != nil {
			t.Fatalf("ProbeTable(%s): %v", table, err)
		}
		return res
	}
	// A generous budget proves the whole table; a tight one cannot.
	roomy := ProbeLimits{SampleRows: 50000, FullScanMaxRows: 50000, EstimatedRows: 40}

	t.Run("proven unique key", func(t *testing.T) {
		res := probe(t, "p_unique", "id", "title,body", roomy)
		if res.Identity.Verdict != ProbeProven {
			t.Fatalf("verdict = %q, want proven", res.Identity.Verdict)
		}
		if res.Identity.ExaminedRows != 40 {
			t.Fatalf("examined = %d, want the whole table (40)", res.Identity.ExaminedRows)
		}
		if len(res.Identity.Duplicates) != 0 || res.Identity.NullRows != 0 {
			t.Fatalf("identity = %+v, want no findings", res.Identity)
		}
		if res.Content == nil || res.Content.Verdict != ProbeProven || res.Content.ExaminedRows != 1 {
			t.Fatalf("content = %+v, want one proven row", res.Content)
		}
	})

	t.Run("duplicate keys are named", func(t *testing.T) {
		res := probe(t, "p_dup", "id", "body", roomy)
		// Coverage and conclusion are separate: we scanned everything (proven) *and*
		// found duplicates.
		if res.Identity.Verdict != ProbeProven {
			t.Fatalf("verdict = %q, want proven", res.Identity.Verdict)
		}
		if res.Identity.ExaminedRows != 5 {
			t.Fatalf("examined = %d, want 5", res.Identity.ExaminedRows)
		}
		if len(res.Identity.Duplicates) != 2 || res.Identity.Duplicates[0] != "1" || res.Identity.Duplicates[1] != "3" {
			t.Fatalf("duplicates = %v, want the two repeated keys 1 and 3", res.Identity.Duplicates)
		}
	})

	t.Run("null keys are counted not named as duplicates", func(t *testing.T) {
		res := probe(t, "p_null", "code", "body", roomy)
		if res.Identity.NullRows != 2 {
			t.Fatalf("null rows = %d, want 2", res.Identity.NullRows)
		}
		// SQL groups NULLs together, so a naive HAVING would report "duplicate key
		// NULL" here — the wrong thing to fix, and the reason the duplicate query
		// excludes NULL keys.
		if len(res.Identity.Duplicates) != 0 {
			t.Fatalf("duplicates = %v, want none (NULL is P2's finding, not P1's)", res.Identity.Duplicates)
		}
	})

	t.Run("a tight budget samples instead of claiming proof", func(t *testing.T) {
		tight := ProbeLimits{SampleRows: 5, FullScanMaxRows: 10, EstimatedRows: 40}
		res := probe(t, "p_unique", "id", "title", tight)
		if res.Identity.Verdict != ProbeSampled {
			t.Fatalf("verdict = %q, want sampled", res.Identity.Verdict)
		}
		if res.Identity.ExaminedRows != 5 {
			t.Fatalf("examined = %d, want the sample bound (5)", res.Identity.ExaminedRows)
		}
	})

	t.Run("an unanalyzed table samples rather than proving", func(t *testing.T) {
		// EstimatedRows 0 means "nobody knows": the probe must not read it as "empty
		// and therefore proven" (the 151 readings showed a fresh table estimating 0).
		unknown := ProbeLimits{SampleRows: 5, FullScanMaxRows: 50000, EstimatedRows: 0}
		res := probe(t, "p_unique", "id", "title", unknown)
		if res.Identity.Verdict != ProbeSampled {
			t.Fatalf("verdict = %q, want sampled", res.Identity.Verdict)
		}
	})

	t.Run("an empty table proves nothing", func(t *testing.T) {
		res := probe(t, "p_empty", "id", "title,body", roomy)
		if res.Identity.Verdict != ProbeNotChecked || res.Identity.Note == "" {
			t.Fatalf("identity = %+v, want not_checked with a reason", res.Identity)
		}
		if res.Content == nil || res.Content.Verdict != ProbeNotChecked || res.Content.Note == "" {
			t.Fatalf("content = %+v, want not_checked with a reason", res.Content)
		}
	})

	t.Run("a wildcard content spec resolves like a scan", func(t *testing.T) {
		res := probe(t, "p_unique", "id", "*", roomy)
		if res.Content == nil || res.Content.Verdict != ProbeProven {
			t.Fatalf("content = %+v, want proven", res.Content)
		}
	})

	t.Run("a missing table is an error not a verdict", func(t *testing.T) {
		spec := map[string]any{"table": "p_gone", "primary_key": "id", "content_columns": "body"}
		for k, v := range conn {
			spec[k] = v
		}
		if _, err := p.ProbeTable(context.Background(), spec, cred, roomy); err == nil {
			t.Fatalf("probing a missing table succeeded, want an error")
		}
	})
}
