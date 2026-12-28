// Command data-scope-release-check produces the release-acceptance checklist
// required by doc/448 §2.3 / DS-27: active workspace tenants that are not yet
// DataScope-activated must be listed with an explicit owner and deadline, and
// restricted tenants must block release.
//
// It opens a read-only transaction and reads only tenant/DataScope metadata, so
// running the checklist cannot change policy or expose business content.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver "pgx"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

const (
	receiptVersion = "rgx.data_scope.releasecheck/1"
	exitOK         = 0
	exitBlocked    = 1
	exitUsage      = 2
	exitUnverified = 3
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

var errHelp = errors.New("help requested")

type options struct {
	dsn      string
	owner    string
	deadline string
	receipt  string
}

func usage(w io.Writer) {
	_, _ = fmt.Fprint(w, `data-scope-release-check — doc/448 §2.3 / DS-27 release acceptance checklist.

  data-scope-release-check --dsn <dsn> [--owner <name> --deadline <RFC3339>] [--receipt <path>]

  --dsn       database DSN, opened read-only; also read from RGX_DATA_SCOPE_RELEASE_DSN
  --owner     accountable owner fallback for a pre-activation window; an approved
              persisted window (owner+deadline+approval) takes precedence
  --deadline  finite RFC3339 end of the fallback window; required together with
              --owner only for unactivated tenants without a persisted window
  --receipt   write the JSON receipt to this path; the path must not exist yet,
              because a receipt is evidence of one run and is not rewritten

Exit codes: 0 every active workspace tenant is activated and enforcing · 1 a
pre-activation window or restricted tenant blocks release · 2 usage · 3 no active
workspace tenants were found (3 is not a pass).
`)
}

type tenantRow struct {
	ID                      string
	Name                    string
	Status                  string
	Activated               bool
	Mode                    string
	PolicyVersion           int64
	Restricted              bool
	PreActivationOwner      string
	PreActivationDeadline   *time.Time
	PreActivationApprovalID string
}

type receipt struct {
	Version string                                    `json:"version"`
	OK      bool                                      `json:"ok"`
	Verdict string                                    `json:"verdict"`
	Report  *service.DataScopeReleaseAcceptanceReport `json:"report"`
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseOptions(args, stdout, stderr)
	if err != nil {
		if errors.Is(err, errHelp) {
			return exitOK
		}
		_, _ = fmt.Fprintf(stderr, "data-scope-release-check: %v\n", err)
		return exitUsage
	}
	now := time.Now().UTC()
	var deadline *time.Time
	if strings.TrimSpace(opts.deadline) != "" {
		parsed, err := time.Parse(time.RFC3339, opts.deadline)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "data-scope-release-check: --deadline must be RFC3339: %v\n", err)
			return exitUsage
		}
		parsed = parsed.UTC()
		deadline = &parsed
	}

	ctx := context.Background()
	db, tx, err := openReadOnly(ctx, opts.dsn)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "data-scope-release-check: %v\n", err)
		return exitUsage
	}
	defer func() { _ = db.Close() }()
	defer func() { _ = tx.Rollback() }()

	rows, err := loadTenants(ctx, tx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "data-scope-release-check: %v\n", err)
		return exitUsage
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(stderr, "data-scope-release-check: no active workspace tenants found (unverified, not a pass)")
		return exitUnverified
	}
	inputs := make([]service.DataScopeReleaseTenantInput, 0, len(rows))
	for _, r := range rows {
		inputs = append(inputs, service.DataScopeReleaseTenantInput{
			TenantID: r.ID, Name: r.Name, Status: r.Status,
			Activated: r.Activated, Mode: r.Mode, PolicyVersion: r.PolicyVersion,
			Restricted: r.Restricted, PreActivationOwner: r.PreActivationOwner,
			PreActivationDeadline: r.PreActivationDeadline, PreActivationApprovalID: r.PreActivationApprovalID,
		})
	}
	report, err := service.EvaluateDataScopeReleaseAcceptance(inputs, service.DataScopeReleaseAcceptanceOptions{
		Now: now, PreActivationOwner: opts.owner, PreActivationDeadline: deadline,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "data-scope-release-check: %v\n", err)
		return exitUsage
	}
	_, _ = fmt.Fprint(stdout, service.RenderDataScopeReleaseAcceptance(report))
	_, _ = fmt.Fprintf(stdout, "\nrelease-check: verdict=%s ready=%t findings=%d\n", report.Verdict, report.Ready, len(report.Findings))
	if opts.receipt != "" {
		if err := writeReceipt(opts.receipt, report); err != nil {
			_, _ = fmt.Fprintf(stderr, "data-scope-release-check: %v\n", err)
			return exitUsage
		}
	}
	if report.Ready {
		return exitOK
	}
	return exitBlocked
}

func parseOptions(args []string, stdout, stderr io.Writer) (options, error) {
	var opts options
	fs := flag.NewFlagSet("data-scope-release-check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.dsn, "dsn", "", "")
	fs.StringVar(&opts.owner, "owner", "", "")
	fs.StringVar(&opts.deadline, "deadline", "", "")
	fs.StringVar(&opts.receipt, "receipt", "", "")
	fs.Usage = func() { usage(stderr) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(stdout)
			return opts, errHelp
		}
		return opts, err
	}
	if fs.NArg() > 0 {
		return opts, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if opts.dsn == "" {
		opts.dsn = os.Getenv("RGX_DATA_SCOPE_RELEASE_DSN")
	}
	if opts.dsn == "" {
		return opts, errors.New("--dsn is required (or set RGX_DATA_SCOPE_RELEASE_DSN): the checklist needs the tenant state")
	}
	if opts.receipt != "" {
		if _, err := os.Stat(opts.receipt); err == nil {
			return opts, fmt.Errorf("refusing to overwrite %s: a receipt is the evidence of one run, so a re-run writes a new file", opts.receipt)
		}
	}
	return opts, nil
}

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

func loadTenants(ctx context.Context, tx *sql.Tx) ([]tenantRow, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT t.id, t.name, t.status,
       (s.tenant_id IS NOT NULL) AS activated,
       COALESCE(s.mode, '') AS mode,
       COALESCE(s.policy_version, 0) AS policy_version,
       (s.restricted_at IS NOT NULL) AS restricted,
       COALESCE(w.owner, '') AS pre_activation_owner,
       w.deadline AS pre_activation_deadline,
       COALESCE(w.approval_id, '') AS pre_activation_approval_id
FROM rgx_tenant t
LEFT JOIN rgx_data_scope_state s ON s.tenant_id = t.id
LEFT JOIN rgx_data_scope_pre_activation_window w ON w.tenant_id = t.id
WHERE t.type = $1 AND t.status = $2
ORDER BY t.id`, model.TenantTypeWorkspace, model.TenantStatusActive)
	if err != nil {
		return nil, fmt.Errorf("query tenants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []tenantRow
	for rows.Next() {
		var r tenantRow
		var deadline sql.NullTime
		if err := rows.Scan(&r.ID, &r.Name, &r.Status, &r.Activated, &r.Mode, &r.PolicyVersion, &r.Restricted,
			&r.PreActivationOwner, &deadline, &r.PreActivationApprovalID); err != nil {
			return nil, fmt.Errorf("scan tenant row: %w", err)
		}
		if deadline.Valid {
			d := deadline.Time.UTC()
			r.PreActivationDeadline = &d
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read tenant rows: %w", err)
	}
	return out, nil
}

func writeReceipt(path string, report *service.DataScopeReleaseAcceptanceReport) error {
	rec := receipt{
		Version: receiptVersion,
		OK:      report.Ready,
		Verdict: report.Verdict,
		Report:  report,
	}
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("encode receipt: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("refusing to overwrite %s: a receipt is the evidence of one run, so a re-run writes a new file", path)
		}
		return fmt.Errorf("write receipt: %w", err)
	}
	if _, err := f.Write(append(body, '\n')); err != nil {
		_ = f.Close()
		return fmt.Errorf("write receipt: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close receipt: %w", err)
	}
	return nil
}
