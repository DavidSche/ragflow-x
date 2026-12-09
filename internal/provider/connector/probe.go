package connector

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Probe verdicts. Three, not two, and deliberately so (doc/410 §7.2): "the whole
// table has no duplicate key" and "50,000 sampled rows had none" differ by an
// order of magnitude in what they promise, and a boolean makes them read the
// same. `not_checked` is the honest answer for a probe that timed out — the row
// stays saveable, and the run-time guards (§7.5) are the fallback.
const (
	ProbeProven     = "proven"
	ProbeSampled    = "sampled"
	ProbeNotChecked = "not_checked"
)

// ProbeCheck is one probe's conclusion about one mapping field.
type ProbeCheck struct {
	Field   string `json:"field"`   // primary_key | content_columns
	Verdict string `json:"verdict"` // proven | sampled | not_checked
	// ExaminedRows is how many rows the probe actually looked at, which is what
	// turns "sampled" from a hedge into a measurement.
	ExaminedRows int64 `json:"examined_rows"`
	// Duplicates holds up to a handful of example keys that appeared more than
	// once, rendered as text, so an operator can go and look at them.
	Duplicates []string `json:"duplicates,omitempty"`
	// NullRows is how many examined rows had a NULL in some identity column.
	NullRows int64  `json:"null_rows,omitempty"`
	Note     string `json:"note,omitempty"`
}

// TableProbeResult is one table's probe outcome.
type TableProbeResult struct {
	Table    string      `json:"table"`
	Identity ProbeCheck  `json:"identity"`
	Content  *ProbeCheck `json:"content,omitempty"`
}

// ProbeLimits bounds one table's probe. The zero value means "use the provider's
// own defaults", so a caller that does not care cannot accidentally ask for a
// full scan of a hundred-million-row table.
type ProbeLimits struct {
	// SampleRows caps how many rows the probe reads when the table is bigger than
	// what it is willing to scan.
	SampleRows int
	// FullScanMaxRows is the estimate below which the whole table is scanned
	// instead of a sample: a 40,000-row table can be *proven*, and proving is
	// worth more than the milliseconds a sample saves.
	FullScanMaxRows int64
	// EstimatedRows is the caller's estimate for this table (`TableInfo.
	// EstimatedRows`), used only to choose between proving the whole table and
	// sampling it. A stale estimate, or 0 for a table nobody has analyzed, changes
	// how much is read — never what the answer claims.
	EstimatedRows int64
	// Timeout bounds the whole probe of one table, not one statement.
	Timeout time.Duration
}

// TableProber is the probe capability of a structured source: the half of
// validation that cannot be answered by the catalog (doc/410 §7.2). It reads and
// nothing else — the probe runs in the same read-only transaction wrapper as a
// scan, so a source user with write grants still cannot be made to write.
//
// `spec` carries the table and the mapping under test (the same field names a
// saved connector's spec uses), so the probe cannot be handed a mapping that
// differs from the one being validated.
type TableProber interface {
	ProbeTable(ctx context.Context, spec map[string]any, cred map[string]string, limits ProbeLimits) (TableProbeResult, error)
}

// ProbeTableOf reports whether the provider can probe and, when it can, the
// result. A provider that cannot is `ok=false`, not an error: a filesystem has no
// notion of "is this key unique".
func ProbeTableOf(ctx context.Context, p Provider, spec map[string]any, cred map[string]string, limits ProbeLimits) (TableProbeResult, bool, error) {
	prober, ok := p.(TableProber)
	if !ok {
		return TableProbeResult{}, false, nil
	}
	res, err := prober.ProbeTable(ctx, spec, cred, limits)
	return res, true, err
}

// defaultProbeLimits fills in what the caller left at zero. The values match the
// config defaults (doc/410 §8.8), so an unconfigured deployment behaves like a
// configured one.
func defaultProbeLimits(l ProbeLimits) ProbeLimits {
	if l.SampleRows <= 0 {
		l.SampleRows = 50000
	}
	if l.FullScanMaxRows <= 0 {
		l.FullScanMaxRows = 50000
	}
	if l.Timeout <= 0 {
		l.Timeout = 5 * time.Second
	}
	return l
}

// identityCheck turns the two identity probes into one conclusion. They are
// reported together because they answer one question — "does this column identify
// a row?" — and a key that is unique but NULLable does not (doc/410 §7.5: a NULL
// key renders as `id=` and the next run treats the row as a new document).
func identityCheck(dups []string, examined, nulls int64, verdict string, note string) ProbeCheck {
	check := ProbeCheck{
		Field:        "primary_key",
		Verdict:      verdict,
		ExaminedRows: examined,
		Duplicates:   dups,
		NullRows:     nulls,
		Note:         note,
	}
	return check
}

// probeFailureNotes is the vocabulary for `not_checked`, so the wizard does not
// have to infer the cause from an empty verdict.
const (
	noteProbeTimeout     = "探测超时，未验证唯一性（保存后由运行期兜底）"
	noteProbePermission  = "无权读取该表，未能探测"
	noteProbeErrorPrefix = "探测失败："
)

// probeErrorNote keeps the provider's own sentence: "permission denied for table
// kb_hr" tells an operator what to do, and "probe failed" does not.
func probeErrorNote(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	if isTimeout(err) {
		return noteProbeTimeout, true
	}
	msg := err.Error()
	if strings.Contains(strings.ToLower(msg), "permission denied") {
		return noteProbePermission, false
	}
	return noteProbeErrorPrefix + msg, false
}

func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	if err == context.DeadlineExceeded {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "canceling statement")
}

func duplicateKeyText(values []any) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = scalarText(v)
	}
	return strings.Join(parts, "/")
}

func scalarText(v any) string {
	switch typed := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return string(typed)
	case string:
		return typed
	case time.Time:
		return typed.UTC().Format(time.RFC3339Nano)
	default:
		return fmt.Sprint(typed)
	}
}
