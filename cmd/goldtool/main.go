// Command goldtool is the machine half of task T02 (doc/301 §9.1): it exports
// annotation candidates out of real, published report revisions, validates an
// annotated gold file against the rules that make it usable as an evaluation
// input, computes the inter-annotator agreement the plan gates on, and assembles
// a frozen `report-assurance-gold.vN.jsonl` out of two independent annotations
// plus adjudication.
//
// It exists because the gold set is the *only* input the quality claims in
// doc/301 §4.2 are allowed to rest on, and a hand-made file would silently break
// three promises at once: same shape as runtime input, no customer text in the
// tree, and a label someone can point at. So the tool, not the annotator, decides
// what an item looks like; the annotator only decides what it means.
//
// Subcommands:
//
//	pool       export candidates from published revisions of a live database (read-only)
//	pool-material  read an existing pool export and print the W-2 material reading (offline)
//	readiness  identity + A (corpus) + B (people) as three receipts, ready only if all pass
//	sample     draw the annotation worksheet out of a pool export (deterministic)
//	packet     derive the annotation packet for a worksheet drawn before --blind-out existed
//	validate   check a gold file against doc/301 §9.1 (offline, no database)
//	labels     stub and check the two per-annotator label files (the hand-written end of T02)
//	adjudicate derive the rows that need a decision and check the third person's file (T02)
//	kappa      pairwise Cohen's κ over per-annotator label files (offline)
//	assemble   labels + adjudication -> redacted, validated, frozen gold file
//	preds      runtime claim evaluations -> the predictions file `eval` scores
//	prereg     freeze the E1/E2 decision rules, sample hash and arms before the run
//	eval       (gold, predictions[, prereg]) -> E1/E2 experiment report with CP intervals
//	kc2        freeze, collect and judge doc/301 §5.7's KC-2 experiment (T11)
//
// Exit codes:
//
//	0  ok
//	1  an invariant failed (the message names the invariant, not just "invalid")
//	2  usage / environment error (missing flag, unreadable file, no DSN)
//	3  ran correctly but could not meet a coverage promise (declared, never silent)
package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver "pgx"
)

const usage = `goldtool - gold-set tooling for report assurance (doc/301 §9.1)

usage:
  goldtool pool     --dsn DSN --out pool.jsonl [--max-revisions 40] [--tenant ID]
  goldtool pool-material --in pool.jsonl [--quiet]
  goldtool readiness --pool pool.jsonl --worksheet WORKSHEET.jsonl
                    [--labels a.jsonl,b.jsonl] [--prereg prereg-e1-v1.json]
                    # §7 item 30: identity (same batch?) + A (corpus) + B (people), three
                    # receipts; ready = all three pass. No --min: the κ floor is frozen.
  goldtool sample   --pool pool.jsonl --out worksheet.jsonl [--n 120]
                    [--strategy random|stratified --stratum K --targets "k=n,..."]
                    [--seed N] [--allow-short] [--blind-out PACKET.jsonl]
  goldtool packet   --worksheet worksheet.jsonl --out PACKET.jsonl [--quiet]
                    # packet for a worksheet drawn before sample --blind-out (304 §7 item 37)
  goldtool validate --gold FILE.jsonl [--labels FILE.jsonl] [--strict-coverage]
  goldtool labels   --stub --worksheet worksheet.jsonl --annotator NAME --out labels-NAME.jsonl
                    [--packet PACKET.jsonl]   # the file the annotator reads (no prior_*/gold_*)
  goldtool labels   --check --worksheet worksheet.jsonl --labels labels-NAME.jsonl
                    # a clean check writes labels-NAME.seal.json next to the file: which bytes,
                    # against which sheet (--no-seal for a read-only drill) [304 §4 E134]
  goldtool adjudicate --stub --worksheet worksheet.jsonl --labels-a a.jsonl --labels-b b.jsonl
                    --out adjudication.jsonl
  goldtool adjudicate --check --worksheet worksheet.jsonl --labels-a a.jsonl --labels-b b.jsonl
                    --adjudication adjudication.jsonl
  goldtool kappa    --labels FILE.jsonl --worksheet WORKSHEET.jsonl [--min 0.70]
  goldtool assemble --pool pool.jsonl --labels-a a.jsonl --labels-b b.jsonl
                    [--adjudication adj.jsonl] --version v1 --out DIR
  goldtool preds    --dsn DSN --items FILE.jsonl --method NAME --out pred.jsonl
                    [--mode full] [--quiet]
  goldtool prereg   --freeze --exp E1|E2 --sample worksheet.jsonl
                    --sample-receipt receipt.json --author NAME --out prereg.json
                    [--pool pool.jsonl] [--arms "rule-v1, single-model, ..."]
  goldtool prereg   --check prereg.json [--digest-file prereg.json.digest.json]
  goldtool prereg   --digest --prereg prereg.json --out prereg.json.digest.json
  goldtool eval     --gold DIR/gold-v1.jsonl --pred pred.jsonl --exp E1|E2
                    [--prereg prereg.json [--arm LABEL]] [--method NAME] [--out report.md]
  goldtool kc2 prereg  --freeze --author NAME --out prereg-kc2-v1.json
  goldtool kc2 prereg  --check prereg-kc2-v1.json
  goldtool kc2 collect --dsn DSN --control-revision ID --treatment-revision ID --out items.jsonl
  goldtool kc2 eval    --items items.jsonl --prereg prereg-kc2-v1.json [--out report.md]

The DSN is only ever used inside a read-only transaction: this tool annotates
history, it never writes it.
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "pool":
		return runPool(args[1:], stdout, stderr)
	case "pool-material":
		return runPoolMaterial(args[1:], stdout, stderr)
	case "readiness":
		return runReadiness(args[1:], stdout, stderr)
	case "sample":
		return runSample(args[1:], stdout, stderr)
	case "packet":
		return runPacket(args[1:], stdout, stderr)
	case "validate":
		return runValidate(args[1:], stdout, stderr)
	case "labels":
		return runLabels(args[1:], stdout, stderr)
	case "adjudicate":
		return runAdjudicate(args[1:], stdout, stderr)
	case "kappa":
		return runKappa(args[1:], stdout, stderr)
	case "assemble":
		return runAssemble(args[1:], stdout, stderr)
	case "preds":
		return runPreds(args[1:], stdout, stderr)
	case "prereg":
		return runPrereg(args[1:], stdout, stderr)
	case "eval":
		return runEval(args[1:], stdout, stderr)
	case "kc2":
		return runKC2(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(stdout, usage)
		return exitOK
	default:
		_, _ = fmt.Fprintf(stderr, "goldtool: unknown subcommand %q\n\n%s", args[0], usage)
		return exitUsage
	}
}

const (
	exitOK        = 0
	exitInvariant = 1
	exitUsage     = 2
)

// envDSN is read when --dsn is not given, so the command matches the rest of the
// tooling in this repo (RGX_TEST_POSTGRES_DSN and friends).
const envDSN = "RGX_GOLDTOOL_DSN"

// openReadOnly hands back a connection pool plus a read-only transaction. The
// transaction is what enforces the promise: a bug in a query cannot write to a
// customer database, and a future edit cannot either without editing this
// function.
func openReadOnly(ctx context.Context, dsn string) (*sql.DB, *sql.Tx, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(2)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("ping database: %w", err)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("begin read-only transaction: %w", err)
	}
	return db, tx, nil
}

// writeJSONL writes items one per line, creating the parent directory. It is
// deliberately the only writer in this package: pool, assemble and the tests all
// go through it, so "what a gold line looks like" has exactly one answer.
func writeJSONL(path string, lines []string) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, line := range lines {
		_, _ = w.WriteString(line)
		_, _ = w.WriteString("\n")
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return f.Close()
}

// stamp is the as-of date written onto exported items: the calendar day the
// pool was taken. It is not "today" at validation time, because a gold file must
// keep meaning the same thing when it is re-validated next month.
func stamp(t time.Time) string { return t.UTC().Format("2006-01-02") }

func trimSpace(s string) string { return strings.TrimSpace(s) }

func marshalIndent(v any) ([]byte, error) { return json.MarshalIndent(v, "", "  ") }
