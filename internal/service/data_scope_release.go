package service

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// ErrDataScopeReleaseNoTenants marks a release check that had no active
// workspace tenants to evaluate. Like every other "missing denominator", it is
// deliberately not a pass.
var ErrDataScopeReleaseNoTenants = errors.New("no active workspace tenants to evaluate")

// DataScopeReleaseTenantInput is one tenant's persisted DataScope state as read
// by the release-acceptance command. It is a snapshot, never a business record.
type DataScopeReleaseTenantInput struct {
	TenantID      string
	Name          string
	Status        string
	Activated     bool
	Mode          string
	PolicyVersion int64
	Restricted    bool

	// PreActivationOwner/Deadline/ApprovalID carry an approved persisted window
	// (DS-27). They are read only from rgx_data_scope_pre_activation_window.
	PreActivationOwner      string
	PreActivationDeadline   *time.Time
	PreActivationApprovalID string
}

// DataScopeReleaseAcceptanceOptions carries the explicit window statement that
// doc/448 §2.3 / DS-27 requires: an unactivated tenant may not simply be
// "pre_activation" forever; release acceptance must name an owner and a finite
// deadline for the compatibility window.
type DataScopeReleaseAcceptanceOptions struct {
	Now                   time.Time
	PreActivationOwner    string
	PreActivationDeadline *time.Time
}

// DataScopeReleaseFinding is a tenant that blocks or is listed by the release
// acceptance. Names and identifiers are control-plane metadata only.
type DataScopeReleaseFinding struct {
	TenantID      string     `json:"tenant_id"`
	Name          string     `json:"name"`
	Finding       string     `json:"finding"`
	Mode          string     `json:"mode"`
	PolicyVersion int64      `json:"policy_version"`
	Owner         string     `json:"pre_activation_owner,omitempty"`
	Deadline      *time.Time `json:"pre_activation_deadline,omitempty"`
	ApprovalID    string     `json:"pre_activation_approval_id,omitempty"`
	Overdue       bool       `json:"pre_activation_overdue,omitempty"`
}

// DataScopeReleaseAcceptanceReport is the complete, renderable outcome of one
// release-acceptance evaluation.
type DataScopeReleaseAcceptanceReport struct {
	GeneratedAt           time.Time                    `json:"generated_at"`
	Verdict               string                       `json:"verdict"`
	Ready                 bool                         `json:"ready"`
	PreActivationOwner    string                       `json:"pre_activation_owner,omitempty"`
	PreActivationDeadline *time.Time                   `json:"pre_activation_deadline,omitempty"`
	TenantCount           int                          `json:"tenant_count"`
	UnactivatedCount      int                          `json:"unactivated_count"`
	RestrictedCount       int                          `json:"restricted_count"`
	OverdueCount          int                          `json:"overdue_count"`
	Findings              []DataScopeReleaseFinding    `json:"findings"`
	Tenants               []DataScopeReleaseTenantView `json:"tenants"`
}

// DataScopeReleaseTenantView is the per-tenant row shown in the checklist.
type DataScopeReleaseTenantView struct {
	TenantID      string `json:"tenant_id"`
	Name          string `json:"name"`
	Status        string `json:"status"`
	Activated     bool   `json:"activated"`
	Mode          string `json:"mode"`
	PolicyVersion int64  `json:"policy_version"`
	Finding       string `json:"finding,omitempty"`
}

// EvaluateDataScopeReleaseAcceptance is the pure release checklist behind
// doc/448 §2.3 / DS-27:
//
//   - every active workspace tenant must be either activated or explicitly
//     disclosed as pre_activation;
//   - a pre_activation window requires an explicit owner and finite deadline,
//     and an expired window is a blocking finding;
//   - restricted mode is always blocking;
//   - no business content is read or emitted.
func EvaluateDataScopeReleaseAcceptance(inputs []DataScopeReleaseTenantInput, opts DataScopeReleaseAcceptanceOptions) (*DataScopeReleaseAcceptanceReport, error) {
	if len(inputs) == 0 {
		return nil, ErrDataScopeReleaseNoTenants
	}
	now := opts.Now.UTC()
	if now.IsZero() {
		return nil, errors.New("release acceptance requires an evaluation time")
	}
	owner := strings.TrimSpace(opts.PreActivationOwner)
	var deadline *time.Time
	if opts.PreActivationDeadline != nil {
		normalized := opts.PreActivationDeadline.UTC()
		deadline = &normalized
	}

	type resolvedWindow struct {
		owner      string
		deadline   time.Time
		approvalID string
	}
	windows := make([]resolvedWindow, len(inputs))
	unactivated := 0
	for i, in := range inputs {
		if strings.TrimSpace(in.TenantID) == "" {
			return nil, errors.New("release acceptance tenant id is required")
		}
		if in.Activated {
			continue
		}
		unactivated++
		persistedOwner := strings.TrimSpace(in.PreActivationOwner)
		persistedApproval := strings.TrimSpace(in.PreActivationApprovalID)
		hasPersisted := persistedOwner != "" || in.PreActivationDeadline != nil || persistedApproval != ""
		if hasPersisted {
			if persistedOwner == "" || in.PreActivationDeadline == nil || persistedApproval == "" {
				return nil, errors.New("persisted pre-activation window requires owner, deadline and approval id")
			}
			windows[i] = resolvedWindow{owner: persistedOwner, deadline: in.PreActivationDeadline.UTC(), approvalID: persistedApproval}
			continue
		}
		if owner == "" || deadline == nil {
			return nil, errors.New("unactivated tenants require an explicit pre-activation owner and deadline")
		}
		windows[i] = resolvedWindow{owner: owner, deadline: *deadline}
	}

	report := &DataScopeReleaseAcceptanceReport{
		GeneratedAt:           now,
		PreActivationOwner:    owner,
		PreActivationDeadline: deadline,
		TenantCount:           len(inputs),
		Findings:              make([]DataScopeReleaseFinding, 0),
		Tenants:               make([]DataScopeReleaseTenantView, 0, len(inputs)),
	}
	for i, in := range inputs {
		mode := strings.TrimSpace(in.Mode)
		if mode == "" && in.Activated {
			// Legacy rows with an empty persisted mode are read as enforcing by
			// DataScopeService.GetDiagnostics; keep the checklist consistent.
			mode = model.DataScopeModeEnforcing
		}
		finding := ""
		overdue := false
		switch {
		case !in.Activated:
			mode = "pre_activation"
			window := windows[i]
			overdue = now.After(window.deadline)
			finding = "pre_activation"
			if overdue {
				finding = "pre_activation_overdue"
				report.OverdueCount++
			}
			report.UnactivatedCount++
			windowDeadline := window.deadline
			report.Findings = append(report.Findings, DataScopeReleaseFinding{
				TenantID: in.TenantID, Name: in.Name, Finding: finding, Mode: mode,
				PolicyVersion: in.PolicyVersion, Owner: window.owner, Deadline: &windowDeadline,
				ApprovalID: window.approvalID, Overdue: overdue,
			})
		case in.Restricted || mode == model.DataScopeModeRestricted:
			mode = model.DataScopeModeRestricted
			finding = "restricted"
			report.RestrictedCount++
			report.Findings = append(report.Findings, DataScopeReleaseFinding{
				TenantID: in.TenantID, Name: in.Name, Finding: finding, Mode: mode,
				PolicyVersion: in.PolicyVersion,
			})
		}
		report.Tenants = append(report.Tenants, DataScopeReleaseTenantView{
			TenantID: in.TenantID, Name: in.Name, Status: in.Status,
			Activated: in.Activated, Mode: mode, PolicyVersion: in.PolicyVersion,
			Finding: finding,
		})
	}
	sort.Slice(report.Tenants, func(i, j int) bool {
		return report.Tenants[i].TenantID < report.Tenants[j].TenantID
	})
	sort.Slice(report.Findings, func(i, j int) bool {
		if report.Findings[i].TenantID != report.Findings[j].TenantID {
			return report.Findings[i].TenantID < report.Findings[j].TenantID
		}
		return report.Findings[i].Finding < report.Findings[j].Finding
	})
	report.Ready = len(report.Findings) == 0
	report.Verdict = "blocked"
	if report.Ready {
		report.Verdict = "pass"
	}
	return report, nil
}

// RenderDataScopeReleaseAcceptance writes a deterministic Markdown checklist.
// It intentionally renders only tenant identifiers, names and DataScope
// metadata, so release evidence cannot become a channel for business content.
func RenderDataScopeReleaseAcceptance(report *DataScopeReleaseAcceptanceReport) string {
	if report == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# DataScope release acceptance — %s\n\n", report.GeneratedAt.Format(time.RFC3339))
	fmt.Fprintf(&b, "- verdict: **%s** (ready=%t)\n", report.Verdict, report.Ready)
	fmt.Fprintf(&b, "- tenants: %d, unactivated: %d, restricted: %d, overdue: %d\n",
		report.TenantCount, report.UnactivatedCount, report.RestrictedCount, report.OverdueCount)
	if report.PreActivationOwner != "" {
		fmt.Fprintf(&b, "- pre-activation owner: %s\n", report.PreActivationOwner)
	}
	if report.PreActivationDeadline != nil {
		fmt.Fprintf(&b, "- pre-activation deadline: %s\n", report.PreActivationDeadline.Format(time.RFC3339))
	}
	b.WriteString("\n| tenant | name | mode | policy_version | finding |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, t := range report.Tenants {
		name := strings.ReplaceAll(t.Name, "|", "\\|")
		finding := t.Finding
		if finding == "" {
			finding = "-"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %d | %s |\n", t.TenantID, name, t.Mode, t.PolicyVersion, finding)
	}
	b.WriteString("\n## Unactivated tenants\n")
	hasUnactivated := false
	for _, f := range report.Findings {
		if f.Finding != "pre_activation" && f.Finding != "pre_activation_overdue" {
			continue
		}
		hasUnactivated = true
		deadline := ""
		if f.Deadline != nil {
			deadline = f.Deadline.Format(time.RFC3339)
		}
		if f.Owner != "" {
			fmt.Fprintf(&b, "- %s (%s): owner=%s deadline=%s", f.TenantID, f.Name, f.Owner, deadline)
			if f.ApprovalID != "" {
				fmt.Fprintf(&b, " approval_id=%s", f.ApprovalID)
			}
			fmt.Fprintf(&b, " overdue=%t\n", f.Overdue)
			continue
		}
		fmt.Fprintf(&b, "- %s (%s): deadline=%s overdue=%t\n", f.TenantID, f.Name, deadline, f.Overdue)
	}
	if !hasUnactivated {
		b.WriteString("- none\n")
	}
	b.WriteString("\n## Restricted tenants\n")
	hasRestricted := false
	for _, f := range report.Findings {
		if f.Finding != "restricted" {
			continue
		}
		hasRestricted = true
		fmt.Fprintf(&b, "- %s (%s)\n", f.TenantID, f.Name)
	}
	if !hasRestricted {
		b.WriteString("- none\n")
	}
	return b.String()
}
