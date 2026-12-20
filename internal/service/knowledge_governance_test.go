package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

type governanceTestFixture struct {
	svc       *Service
	tenantID  string
	adminID   string
	operator  *model.User
	teamAdmin *model.User
	teamID    string
	team2ID   string
}

func newGovernanceTestFixture(t *testing.T) *governanceTestFixture {
	t.Helper()
	svc := newAuthzSvc(t)
	ctx := context.Background()
	tenant, err := svc.CreateTenant(ctx, "GovTenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "gov-admin", Password: "password123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "gov-operator", Password: "password123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	teamAdmin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "gov-team-admin", Password: "password123", Role: model.RoleTeamAdmin})
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateTeam(ctx, tenant.ID, "gov-team", teamAdmin.ID)
	if err != nil {
		t.Fatal(err)
	}
	team2, err := svc.CreateTeam(ctx, tenant.ID, "gov-team-2", teamAdmin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AddUserToTeam(ctx, tenant.ID, team.ID, operator.ID); err != nil {
		t.Fatal(err)
	}
	return &governanceTestFixture{
		svc: svc, tenantID: tenant.ID, adminID: admin.ID, operator: operator,
		teamAdmin: teamAdmin, teamID: team.ID, team2ID: team2.ID,
	}
}

func govStr(v string) *string { return &v }
func govInt(v int) *int       { return &v }
func govI64(v int64) *int64   { return &v }

func governanceAuditsOf(t *testing.T, svc *Service, tenantID, action string) []model.AuditLog {
	t.Helper()
	rows, err := svc.Store.ListAuditsAll(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	out := []model.AuditLog{}
	for _, r := range rows {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

func auditDetail(t *testing.T, row model.AuditLog) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(row.DetailJSON), &m); err != nil {
		t.Fatalf("decode audit detail: %v (%s)", err, row.DetailJSON)
	}
	return m
}

func TestGovernanceDefaultsPutAndRefresh(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := WithGovernanceRequestID(context.Background(), "req-gov-1")
	svc := f.svc

	empty, err := svc.GetGovernanceDefaults(ctx, f.tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if empty.PolicyVersion != 0 || empty.DefaultSensitivity != nil || empty.UpdatedAt != nil || empty.UpdatedBy != nil {
		t.Fatalf("empty defaults view mismatch: %+v", empty)
	}

	base := GovernanceDefaultsPutInput{
		ExpectedPolicyVersion:     govI64(0),
		DefaultOwnerTeamID:        govStr(f.teamID),
		DefaultSensitivity:        govStr("internal"),
		DefaultBusinessDomain:     govStr("产品知识"),
		DefaultValidityMode:       govStr("expires"),
		DefaultValidityDays:       govInt(180),
		DefaultReviewIntervalDays: govInt(90),
		Reason:                    govStr("初始化租户默认治理策略"),
	}
	badInputs := []func(*GovernanceDefaultsPutInput){
		func(in *GovernanceDefaultsPutInput) { in.DefaultSensitivity = nil },
		func(in *GovernanceDefaultsPutInput) { in.DefaultSensitivity = govStr("secret") },
		func(in *GovernanceDefaultsPutInput) { in.DefaultOwnerTeamID = govStr("missing-team") },
		func(in *GovernanceDefaultsPutInput) { in.DefaultValidityMode = govStr("unset") },
		func(in *GovernanceDefaultsPutInput) { in.DefaultValidityDays = govInt(0) },
		func(in *GovernanceDefaultsPutInput) { in.DefaultValidityMode = govStr("indefinite") },
		func(in *GovernanceDefaultsPutInput) { in.DefaultReviewIntervalDays = govInt(0) },
		func(in *GovernanceDefaultsPutInput) { in.Reason = govStr("") },
		func(in *GovernanceDefaultsPutInput) { in.Reason = govStr(strings.Repeat("理", 129)) },
	}
	for i, mutate := range badInputs {
		in := base
		mutate(&in)
		_, err := svc.PutGovernanceDefaults(ctx, f.tenantID, f.adminID, in)
		if err == nil {
			t.Fatalf("invalid input %d unexpectedly succeeded", i)
		}
		var he *httperr.Error
		if !errors.As(err, &he) || he.Status != 400 || he.Code != 40000 {
			t.Fatalf("invalid input %d expected 400/40000, got %v", i, err)
		}
	}
	if audits := governanceAuditsOf(t, svc, f.tenantID, "governance_default.update"); len(audits) != 0 {
		t.Fatalf("failed validation wrote audit rows: %d", len(audits))
	}

	conflictIn := base
	conflictIn.ExpectedPolicyVersion = govI64(3)
	_, err = svc.PutGovernanceDefaults(ctx, f.tenantID, f.adminID, conflictIn)
	var he *httperr.Error
	if !errors.As(err, &he) || he.Status != 409 || he.Code != httperr.CodeGovernanceVersionConflict {
		t.Fatalf("expected 409/41180, got %v", err)
	}

	first, err := svc.PutGovernanceDefaults(ctx, f.tenantID, f.adminID, base)
	if err != nil {
		t.Fatalf("first defaults put: %v", err)
	}
	if first.Defaults.PolicyVersion != 1 || first.Defaults.DefaultSensitivity == nil || *first.Defaults.DefaultSensitivity != "internal" {
		t.Fatalf("first defaults mismatch: %+v", first.Defaults)
	}
	if first.Defaults.UpdatedBy == nil || *first.Defaults.UpdatedBy != f.adminID || first.Defaults.UpdatedAt == nil {
		t.Fatalf("defaults actor/time mismatch: %+v", first.Defaults)
	}
	if first.RefreshedDatasetCount != 0 || first.RefreshedFieldCount != 0 {
		t.Fatalf("unexpected refresh counts: %+v", first)
	}
	audits := governanceAuditsOf(t, svc, f.tenantID, "governance_default.update")
	if len(audits) != 1 {
		t.Fatalf("expected one governance_default.update audit, got %d", len(audits))
	}
	d := auditDetail(t, audits[0])
	for _, key := range []string{"tenant_id", "old_policy_version", "new_policy_version", "old_defaults", "new_defaults", "reason", "refreshed_dataset_count", "refreshed_field_count", "request_id"} {
		if _, ok := d[key]; !ok {
			t.Fatalf("defaults audit missing key %q: %v", key, d)
		}
	}
	if d["request_id"] != "req-gov-1" || d["new_policy_version"].(float64) != 1 {
		t.Fatalf("defaults audit values mismatch: %v", d)
	}

	ds, err := svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "ds-default-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.Store.GetDatasetLink(ctx, f.tenantID, ds.ID)
	if err != nil || link == nil {
		t.Fatalf("load link: %v", err)
	}
	if link.GovernanceVersion != 1 || link.ValidityMode != model.ValidityModeExpires || link.ExpiresAt == nil {
		t.Fatalf("new dataset governance defaults not applied: %+v", link)
	}
	if link.OwnerTeamID != f.teamID || link.Sensitivity != "internal" || link.BusinessDomain != "产品知识" || link.ReviewIntervalDays != nil {
		t.Fatalf("new dataset default values mismatch: %+v", link)
	}
	wantExpiry := link.CreatedAt.UTC().AddDate(0, 0, 180)
	if !link.ExpiresAt.UTC().Equal(wantExpiry) {
		t.Fatalf("expires_at=%v want %v", link.ExpiresAt, wantExpiry)
	}
	origins, err := svc.Store.ListAssetGovernanceOrigins(ctx, f.tenantID, model.GovernanceAssetTypeDataset, link.ID)
	if err != nil || len(origins) != 5 {
		t.Fatalf("expected 5 initial origins, got %d err=%v", len(origins), err)
	}
	for _, o := range origins {
		if o.ConfirmationState != model.GovernanceStateSuggested || o.Source == nil || *o.Source != model.OriginGovernanceSourceTenantDefault {
			t.Fatalf("initial origin mismatch: %+v", o)
		}
		if o.PolicyVersion == nil || *o.PolicyVersion != 1 {
			t.Fatalf("initial origin policy_version mismatch: %+v", o)
		}
	}

	view, err := svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.adminID, link.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(1),
		Fields: map[string]ConfirmFieldInput{
			"sensitivity": {Value: govStr("confidential"), Reason: govStr("已核对业务密级")},
		},
	})
	if err != nil {
		t.Fatalf("confirm sensitivity: %v", err)
	}
	if view.GovernanceVersion != 2 || view.Fields["sensitivity"].State != model.GovernanceStateConfirmed {
		t.Fatalf("confirm result mismatch: %+v", view)
	}
	if view.Completeness.ConfirmedCount != 1 || view.Completeness.Total != 4 || view.Completeness.Complete {
		t.Fatalf("completeness mismatch: %+v", view.Completeness)
	}

	secondIn := GovernanceDefaultsPutInput{
		ExpectedPolicyVersion:     govI64(1),
		DefaultOwnerTeamID:        govStr(f.team2ID),
		DefaultSensitivity:        govStr("public"),
		DefaultBusinessDomain:     govStr("新业务域"),
		DefaultValidityMode:       govStr("indefinite"),
		DefaultValidityDays:       nil,
		DefaultReviewIntervalDays: govInt(30),
		Reason:                    govStr("调整默认策略"),
	}
	second, err := svc.PutGovernanceDefaults(ctx, f.tenantID, f.adminID, secondIn)
	if err != nil {
		t.Fatalf("second defaults put: %v", err)
	}
	if second.Defaults.PolicyVersion != 2 || second.RefreshedDatasetCount != 1 || second.RefreshedFieldCount != 4 {
		t.Fatalf("second defaults refresh mismatch: %+v", second)
	}
	link2, _ := svc.Store.GetDatasetLink(ctx, f.tenantID, link.ID)
	if link2.GovernanceVersion != 3 {
		t.Fatalf("expected governance_version 3 after defaults refresh, got %d", link2.GovernanceVersion)
	}
	if link2.Sensitivity != "confidential" {
		t.Fatalf("confirmed sensitivity was overwritten by defaults refresh: %q", link2.Sensitivity)
	}
	if link2.OwnerTeamID != f.team2ID || link2.OwnerID != "" || link2.BusinessDomain != "新业务域" || link2.ValidityMode != model.ValidityModeIndefinite || link2.ExpiresAt != nil {
		t.Fatalf("suggested defaults not refreshed: %+v", link2)
	}
	if link2.ReviewIntervalDays != nil {
		t.Fatalf("review suggested refresh must keep interval null, got %v", *link2.ReviewIntervalDays)
	}
	origins2, _ := svc.Store.ListAssetGovernanceOrigins(ctx, f.tenantID, model.GovernanceAssetTypeDataset, link.ID)
	for _, o := range origins2 {
		switch o.Field {
		case "sensitivity":
			if o.ConfirmationState != model.GovernanceStateConfirmed || o.PolicyVersion != nil {
				t.Fatalf("confirmed sensitivity origin changed: %+v", o)
			}
		default:
			if o.ConfirmationState != model.GovernanceStateSuggested || o.PolicyVersion == nil || *o.PolicyVersion != 2 {
				t.Fatalf("suggested origin not refreshed (%s): %+v", o.Field, o)
			}
		}
	}
	syncAudits := governanceAuditsOf(t, svc, f.tenantID, "dataset.governance.sync")
	var refreshSync *model.AuditLog
	for i := range syncAudits {
		d := auditDetail(t, syncAudits[i])
		if d["trigger"] == "governance_default.update" {
			refreshSync = &syncAudits[i]
		}
	}
	if refreshSync == nil {
		t.Fatal("missing dataset.governance.sync audit for defaults refresh")
	}
	sd := auditDetail(t, *refreshSync)
	if sd["source"] != model.OriginGovernanceSourceTenantDefault || sd["trigger_reason"] != "调整默认策略" || sd["governance_version"].(float64) != 3 {
		t.Fatalf("refresh sync audit mismatch: %v", sd)
	}
	if fields, _ := sd["fields"].([]any); len(fields) != 4 {
		t.Fatalf("expected 4 audited fields, got %v", sd["fields"])
	}

	link3, _ := svc.Store.GetDatasetLink(ctx, f.tenantID, link.ID)
	clearIn := GovernanceDefaultsPutInput{
		ExpectedPolicyVersion:     govI64(2),
		DefaultOwnerTeamID:        nil,
		DefaultSensitivity:        govStr("public"),
		DefaultBusinessDomain:     nil,
		DefaultValidityMode:       nil,
		DefaultValidityDays:       nil,
		DefaultReviewIntervalDays: nil,
		Reason:                    govStr("清空可选默认"),
	}
	cleared, err := svc.PutGovernanceDefaults(ctx, f.tenantID, f.adminID, clearIn)
	if err != nil {
		t.Fatalf("clearing defaults: %v", err)
	}
	if cleared.RefreshedDatasetCount != 0 || cleared.RefreshedFieldCount != 0 {
		t.Fatalf("clearing null defaults must not refresh confirmed/suggested fields: %+v", cleared)
	}
	link4, _ := svc.Store.GetDatasetLink(ctx, f.tenantID, link.ID)
	if link4.GovernanceVersion != link3.GovernanceVersion || link4.BusinessDomain != link3.BusinessDomain || link4.ValidityMode != link3.ValidityMode {
		t.Fatalf("clearing defaults mutated existing dataset: before=%+v after=%+v", link3, link4)
	}

	ds2, err := svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "ds-cleared-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	link5, _ := svc.Store.GetDatasetLink(ctx, f.tenantID, ds2.ID)
	if link5.Sensitivity != "public" || link5.ValidityMode != model.ValidityModeUnset || link5.ExpiresAt != nil || link5.OwnerID != f.adminID || link5.OwnerTeamID != "" {
		t.Fatalf("new dataset after clearing mismatch: %+v", link5)
	}
	origins5, _ := svc.Store.ListAssetGovernanceOrigins(ctx, f.tenantID, model.GovernanceAssetTypeDataset, ds2.ID)
	byField := map[string]model.AssetGovernanceOrigin{}
	for _, o := range origins5 {
		byField[o.Field] = o
	}
	if byField["sensitivity"].ConfirmationState != model.GovernanceStateSuggested || *byField["sensitivity"].Source != model.OriginGovernanceSourceTenantDefault {
		t.Fatalf("sensitivity suggestion mismatch: %+v", byField["sensitivity"])
	}
	if byField["owner"].ConfirmationState != model.GovernanceStateSuggested || *byField["owner"].Source != model.OriginGovernanceSourceCreator {
		t.Fatalf("owner creator suggestion mismatch: %+v", byField["owner"])
	}
	if byField["validity"].ConfirmationState != model.GovernanceStateUnclassified || byField["validity"].Source != nil || byField["review"].ConfirmationState != model.GovernanceStateUnclassified {
		t.Fatalf("cleared defaults should leave validity/review unclassified: validity=%+v review=%+v", byField["validity"], byField["review"])
	}
}

func TestGovernanceConfirmClaimAndVersionConflict(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := WithGovernanceRequestID(context.Background(), "req-gov-2")
	svc := f.svc
	ds, err := svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "ds-confirm-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	dsID := ds.ID
	view, err := svc.GetDatasetGovernance(ctx, f.tenantID, f.adminID, dsID)
	if err != nil {
		t.Fatal(err)
	}
	if view.GovernanceVersion != 1 || view.AssetType != "dataset" || view.Completeness.Total != 4 || len(view.Fields) != 5 {
		t.Fatalf("initial view mismatch: %+v", view)
	}
	if got := view.Completeness.RequiredFields; len(got) != 4 || got[0] != "owner" || got[1] != "sensitivity" || got[2] != "business_domain" || got[3] != "validity" {
		t.Fatalf("required fields order mismatch: %v", got)
	}

	badConfs := []GovernanceConfirmInput{
		{ExpectedGovernanceVersion: govI64(1), Fields: map[string]ConfirmFieldInput{}},
		{ExpectedGovernanceVersion: govI64(1), Fields: map[string]ConfirmFieldInput{"sensitivity": {Value: govStr("internal")}}},
		{ExpectedGovernanceVersion: govI64(1), Fields: map[string]ConfirmFieldInput{"sensitivity": {Value: govStr("bogus"), Reason: govStr("r")}}},
		{ExpectedGovernanceVersion: govI64(1), Fields: map[string]ConfirmFieldInput{"validity": {Mode: govStr("unset"), Reason: govStr("r")}}},
		{ExpectedGovernanceVersion: govI64(1), Fields: map[string]ConfirmFieldInput{"validity": {Mode: govStr("expires"), Reason: govStr("r")}}},
		{ExpectedGovernanceVersion: govI64(1), Fields: map[string]ConfirmFieldInput{"validity": {Mode: govStr("indefinite"), ExpiresAt: govStr("2027-01-01T00:00:00Z"), Reason: govStr("r")}}},
		{ExpectedGovernanceVersion: govI64(1), Fields: map[string]ConfirmFieldInput{"owner": {Owner: &OwnerConfirmInput{}}}},
		{ExpectedGovernanceVersion: govI64(1), Fields: map[string]ConfirmFieldInput{"review": {}}},
	}
	for i, in := range badConfs {
		if _, err := svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.adminID, dsID, in); err == nil {
			t.Fatalf("bad confirm %d unexpectedly succeeded", i)
		}
	}
	link, _ := svc.Store.GetDatasetLink(ctx, f.tenantID, dsID)
	if link.GovernanceVersion != 1 {
		t.Fatalf("failed confirms mutated version: %d", link.GovernanceVersion)
	}
	if n := len(governanceAuditsOf(t, svc, f.tenantID, "dataset.governance.confirm")); n != 0 {
		t.Fatalf("failed confirms wrote %d audit rows", n)
	}

	_, err = svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.adminID, dsID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(99),
		Fields:                    map[string]ConfirmFieldInput{"sensitivity": {Value: govStr("internal"), Reason: govStr("r")}},
	})
	var he *httperr.Error
	if !errors.As(err, &he) || he.Status != 409 || he.Code != httperr.CodeGovernanceVersionConflict {
		t.Fatalf("expected 409/41180, got %v", err)
	}
	if he.Data == nil {
		t.Fatal("conflict response missing latest view data")
	}

	expires := "2027-06-30T00:00:00Z"
	view, err = svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.adminID, dsID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(1),
		Fields: map[string]ConfirmFieldInput{
			"owner":           {Owner: &OwnerConfirmInput{OwnerID: govStr(f.operator.ID), OwnerTeamID: govStr(f.teamID)}, Reason: govStr("明确责任人")},
			"sensitivity":     {Value: govStr("internal"), Reason: govStr("已核对业务密级")},
			"business_domain": {Value: govStr("产品知识"), Reason: govStr("归类确认")},
			"validity":        {Mode: govStr("expires"), ExpiresAt: &expires, Reason: govStr("按年度复核")},
		},
	})
	if err != nil {
		t.Fatalf("confirm four fields: %v", err)
	}
	if view.GovernanceVersion != 2 || !view.Completeness.Complete || view.Completeness.ConfirmedCount != 4 {
		t.Fatalf("complete confirm mismatch: %+v", view)
	}
	if view.Fields["owner"].Runtime != "valid" || view.Fields["validity"].Runtime != "valid" || view.Fields["sensitivity"].Runtime != "valid" || view.Fields["review"].Runtime != "unconfirmed" {
		t.Fatalf("runtime mismatch after confirm: %+v", view.Fields)
	}
	confAudits := governanceAuditsOf(t, svc, f.tenantID, "dataset.governance.confirm")
	if len(confAudits) != 4 {
		t.Fatalf("expected 4 confirm audits, got %d", len(confAudits))
	}
	for _, a := range confAudits {
		d := auditDetail(t, a)
		if len(d) != 17 {
			t.Fatalf("confirm audit must have 17 closed keys, got %d: %v", len(d), d)
		}
		if d["governance_version"].(float64) != 2 || d["request_id"] != "req-gov-2" || d["new_state"] != "confirmed" || d["new_source"] != "manual" {
			t.Fatalf("confirm audit values mismatch: %v", d)
		}
		if a.Resource != "knowledge-lifecycle" || a.ResourceID != dsID {
			t.Fatalf("confirm audit resource mismatch: %+v", a)
		}
	}

	if _, err := svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.operator.ID, dsID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(2),
		Fields:                    map[string]ConfirmFieldInput{"business_domain": {Value: govStr("其他域")}},
	}); err != nil {
		t.Fatalf("operator should confirm own dataset: %v", err)
	}
	if _, err := svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.adminID, dsID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(3),
		Fields:                    map[string]ConfirmFieldInput{"owner": {Owner: &OwnerConfirmInput{OwnerID: govStr(f.adminID)}, Reason: govStr("改派管理员")}},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.operator.ID, dsID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(4),
		Fields:                    map[string]ConfirmFieldInput{"business_domain": {Value: govStr("越权域")}},
	})
	if !errors.As(err, &he) || he.Status != 403 || he.Code != 403 {
		t.Fatalf("operator confirm of other-owned dataset expected 403/403, got %v", err)
	}

	if _, err := svc.PutGovernanceDefaults(ctx, f.tenantID, f.adminID, GovernanceDefaultsPutInput{
		ExpectedPolicyVersion: govI64(0), DefaultSensitivity: govStr("internal"),
		DefaultOwnerTeamID: nil, DefaultBusinessDomain: nil, DefaultValidityMode: nil, DefaultValidityDays: nil,
		DefaultReviewIntervalDays: govInt(45), Reason: govStr("设置复核周期"),
	}); err != nil {
		t.Fatal(err)
	}
	inherit := true
	reviewView, err := svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.adminID, dsID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(4),
		Fields: map[string]ConfirmFieldInput{
			"review": {InheritDefault: &inherit, Reason: govStr("继承租户默认")},
		},
	})
	if err != nil {
		t.Fatalf("confirm review inherit: %v", err)
	}
	if reviewView.GovernanceVersion != 5 || reviewView.Fields["review"].State != "confirmed" || reviewView.Fields["review"].Runtime != "valid" {
		t.Fatalf("review confirm view mismatch: %+v", reviewView.Fields["review"])
	}
	link, _ = svc.Store.GetDatasetLink(ctx, f.tenantID, dsID)
	if link.ReviewIntervalDays == nil || *link.ReviewIntervalDays != 45 {
		t.Fatalf("review interval not pinned: %+v", link.ReviewIntervalDays)
	}
	if link.ReviewStatus != model.KnowledgeReviewNone || link.LastReviewedAt != nil {
		t.Fatalf("confirm must not rewrite legacy review columns: status=%q last=%v", link.ReviewStatus, link.LastReviewedAt)
	}

	// Claim on a dataset owned by admin is forbidden for operator (§4.3).
	_, err = svc.ClaimDatasetGovernance(ctx, f.tenantID, f.operator.ID, dsID, GovernanceClaimInput{
		ExpectedGovernanceVersion: govI64(5), Reason: govStr("越权认领"),
	})
	if !errors.As(err, &he) || he.Status != 403 || he.Code != 403 {
		t.Fatalf("operator claim of other-owned dataset expected 403/403, got %v", err)
	}
	// Operator claims own dataset into a team they belong to.
	dsClaim, err := svc.CreateDatasetWithActor(ctx, f.tenantID, f.operator.ID, "ds-claim-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	claimView, err := svc.ClaimDatasetGovernance(ctx, f.tenantID, f.operator.ID, dsClaim.ID, GovernanceClaimInput{
		ExpectedGovernanceVersion: govI64(1), OwnerTeamID: OptionalString{Set: true, Value: govStr(f.teamID)}, Reason: govStr("认领"),
	})
	if err != nil {
		t.Fatalf("claim dataset: %v", err)
	}
	claimVal, _ := claimView.Fields["owner"].Value.(map[string]any)
	claimOwner, _ := claimVal["owner_id"].(*string)
	claimTeam, _ := claimVal["owner_team_id"].(*string)
	if claimView.GovernanceVersion != 2 || claimOwner == nil || *claimOwner != f.operator.ID {
		t.Fatalf("claim view mismatch: %+v", claimView.Fields["owner"])
	}
	if claimTeam == nil || *claimTeam != f.teamID {
		t.Fatalf("claim team mismatch: %+v", claimView.Fields["owner"])
	}
	claims := governanceAuditsOf(t, svc, f.tenantID, "dataset.governance.claim")
	if len(claims) != 1 {
		t.Fatalf("expected 1 claim audit, got %d", len(claims))
	}
	cd := auditDetail(t, claims[0])
	if len(cd) != 17 || cd["field"] != "owner" || cd["reason"] != "认领" {
		t.Fatalf("claim audit mismatch: %v", cd)
	}
}

func TestGovernanceTodosAndAsset360ReadOnly(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	svc := f.svc
	ds, err := svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "ds-todos-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	beforeAudits, _ := svc.Store.ListAuditsAll(ctx, f.tenantID)

	page, err := svc.ListGovernanceTodos(ctx, f.tenantID, f.adminID, GovernanceTodoFilter{})
	if err != nil {
		t.Fatalf("list todos: %v", err)
	}
	if page.Page != 1 || page.PageSize != 20 || page.Total < 5 {
		t.Fatalf("todo page mismatch: %+v", page)
	}
	for i, item := range page.Items {
		wantPrefix := "dataset:" + ds.ID + ":"
		if !strings.HasPrefix(item.TodoKey, wantPrefix) {
			t.Fatalf("todo key malformed: %+v", item)
		}
		if item.AsOf.IsZero() || !item.GeneratedAt.Equal(item.AsOf) {
			t.Fatalf("todo timestamps mismatch: %+v", item)
		}
		if i > 0 {
			prev, cur := page.Items[i-1], item
			if priorityRank(prev.Priority) > priorityRank(cur.Priority) {
				t.Fatalf("todos not priority sorted: %v before %v", prev.TodoKey, cur.TodoKey)
			}
		}
	}
	ownPage, err := svc.ListGovernanceTodos(ctx, f.tenantID, f.adminID, GovernanceTodoFilter{AssetID: ds.ID, Field: "sensitivity", TodoType: "sensitivity_unclassified", Priority: "P0"})
	if err != nil || ownPage.Total != 1 || len(ownPage.Items) != 1 || ownPage.Items[0].RecommendedAction != "confirm_sensitivity" {
		t.Fatalf("filtered todos mismatch: %+v err=%v", ownPage, err)
	}
	if _, err := svc.ListGovernanceTodos(ctx, f.tenantID, f.adminID, GovernanceTodoFilter{TodoType: "bogus"}); err == nil {
		t.Fatal("invalid todo_type should be rejected")
	}
	if _, err := svc.ListGovernanceTodos(ctx, f.tenantID, f.adminID, GovernanceTodoFilter{AssetType: "logical_document"}); err == nil {
		t.Fatal("invalid asset_type should be rejected")
	}

	view, err := svc.GetAsset360(ctx, f.tenantID, f.adminID, "dataset", ds.ID)
	if err != nil {
		t.Fatalf("asset360 dataset: %v", err)
	}
	if len(view.Sections) != 6 {
		t.Fatalf("expected 6 sections, got %d", len(view.Sections))
	}
	for _, name := range []string{"relations", "lifecycle"} {
		sec := view.Sections[name]
		if sec.Data != nil {
			t.Fatalf("%s section must have nil data, got %+v", name, sec)
		}
	}
	if view.Sections["governance"].Status != "available" || view.Sections["identity"].Status != "available" || view.Sections["audit"].Status != "available" {
		t.Fatalf("asset360 section status mismatch: %+v", view.Sections)
	}
	if view.Sections["quality"].Status != "not_implemented" || view.Sections["quality"].Data != nil {
		t.Fatalf("asset360 must not expose the retired legacy quality score: %+v", view.Sections["quality"])
	}
	if _, err := svc.GetAsset360(ctx, f.tenantID, f.adminID, "dataset", "missing-id"); err == nil {
		t.Fatal("missing asset360 should 404")
	}
	if _, err := svc.GetAsset360(ctx, f.tenantID, f.adminID, "assistant", ds.ID); err == nil {
		t.Fatal("unsupported asset type should 400")
	}
	afterAudits, _ := svc.Store.ListAuditsAll(ctx, f.tenantID)
	if len(afterAudits) != len(beforeAudits) {
		t.Fatalf("GET endpoints wrote audits: before=%d after=%d", len(beforeAudits), len(afterAudits))
	}
}

func TestReviewRuntimeReplacesNinetyDayHardcode(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	svc := f.svc
	oldReview := time.Now().UTC().AddDate(0, 0, -100)
	link := &model.DatasetLink{
		ID: "ds-review-runtime", TenantID: f.tenantID, RAGFlowDatasetID: "rf-review-runtime",
		Name: "review runtime", OwnerID: f.adminID, Sensitivity: "internal", BusinessDomain: "产品知识",
		ReviewStatus: model.KnowledgeReviewCurrent, LastReviewedAt: &oldReview,
	}
	if err := svc.Store.CreateDatasetLink(ctx, link); err != nil {
		t.Fatal(err)
	}

	views, err := svc.ListKnowledgeLifecycle(ctx, f.tenantID, repository.GovernanceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 {
		t.Fatalf("expected one lifecycle row, got %d", len(views))
	}
	view := views[0]
	if view.ReviewStatusRuntime != "unconfirmed" || view.NextReviewDue != nil {
		t.Fatalf("unconfirmed review must not infer a due date: runtime=%q due=%v", view.ReviewStatusRuntime, view.NextReviewDue)
	}
	if view.LifecycleStatus == model.KnowledgeReviewDue {
		t.Fatal("100-day-old last_reviewed_at must not trigger the retired 90-day due rule")
	}
	assets, err := svc.ListKnowledgeAssetMap(ctx, f.tenantID, repository.GovernanceFilter{})
	if err != nil || len(assets) != 1 {
		t.Fatalf("list asset map: %v %d", err, len(assets))
	}
	if assets[0].ReviewStatusRuntime != "unconfirmed" || assets[0].NextReviewDue != nil || assets[0].LifecycleStatus == model.KnowledgeReviewDue {
		t.Fatalf("asset map must expose the same computed runtime: %+v", assets[0])
	}

	interval := 7
	confirmed, err := svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.adminID, link.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(0),
		Fields: map[string]ConfirmFieldInput{
			"review": {IntervalDays: &interval, Reason: govStr("确认 7 天复核周期")},
		},
	})
	if err != nil {
		t.Fatalf("confirm review: %v", err)
	}
	if confirmed.Fields["review"].Runtime != "overdue" {
		t.Fatalf("confirmed 7-day interval with 100-day-old review must be overdue: %+v", confirmed.Fields["review"])
	}
	wantDue := oldReview.AddDate(0, 0, interval)
	if confirmed.Fields["review"].RuntimeDetail == nil {
		t.Fatal("review runtime_detail missing")
	}
	detailDue, ok := confirmed.Fields["review"].RuntimeDetail["next_review_due"].(*time.Time)
	if !ok || detailDue == nil || !detailDue.Equal(wantDue) {
		t.Fatalf("next_review_due mismatch: got %v want %v", confirmed.Fields["review"].RuntimeDetail, wantDue)
	}
	views, err = svc.ListKnowledgeLifecycle(ctx, f.tenantID, repository.GovernanceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	view = views[0]
	if view.ReviewStatusRuntime != "overdue" || view.LifecycleStatus != model.KnowledgeReviewDue {
		t.Fatalf("confirmed overdue review mismatch: runtime=%q lifecycle=%q", view.ReviewStatusRuntime, view.LifecycleStatus)
	}
	if view.NextReviewDue == nil || !view.NextReviewDue.Equal(wantDue) {
		t.Fatalf("next_review_due mismatch on lifecycle list: got %v want %v", view.NextReviewDue, wantDue)
	}
	if view.ReviewStatus != model.KnowledgeReviewCurrent || view.LastReviewedAt == nil || !view.LastReviewedAt.Equal(oldReview) {
		t.Fatalf("confirm(review) must preserve legacy columns: status=%q last=%v", view.ReviewStatus, view.LastReviewedAt)
	}
}

func TestGovernanceDualMetricsAndLegacyQualityRetired(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	svc := f.svc
	link := &model.DatasetLink{ID: "ds-dual", TenantID: f.tenantID, RAGFlowDatasetID: "rf-dual", Name: "dual metric", QualityScore: 93}
	if err := svc.Store.CreateDatasetLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().UTC().AddDate(0, 0, 10).Format(time.RFC3339)
	view, err := svc.ConfirmDatasetGovernance(ctx, f.tenantID, f.adminID, link.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(0),
		Fields: map[string]ConfirmFieldInput{
			"owner":           {Owner: &OwnerConfirmInput{OwnerID: govStr(f.adminID), OwnerTeamID: govStr(f.teamID)}, Reason: govStr("明确责任人")},
			"sensitivity":     {Value: govStr("internal"), Reason: govStr("核对密级")},
			"business_domain": {Value: govStr("产品知识"), Reason: govStr("归域")},
			"validity":        {Mode: govStr("expires"), ExpiresAt: &expires, Reason: govStr("设置有效期")},
		},
	})
	if err != nil || !view.Completeness.Complete {
		t.Fatalf("confirm all required fields: %+v err=%v", view, err)
	}
	// Registration stays 4/4 while the runtime validity turns expired.
	fresh, err := svc.Store.GetDatasetLink(ctx, f.tenantID, link.ID)
	if err != nil || fresh == nil {
		t.Fatalf("reload dataset: %v", err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	fresh.ExpiresAt = &past
	if ok, err := svc.Store.UpdateDatasetLifecycle(ctx, fresh); err != nil || !ok {
		t.Fatalf("expire dataset: ok=%v err=%v", ok, err)
	}

	overview, err := svc.GovernanceOverview(ctx, f.tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if overview.RegistrationComplete != 1 || overview.RuntimeRiskCount != 1 {
		t.Fatalf("dual metrics must show completeness and runtime risk separately: %+v", overview)
	}
	health, err := svc.KnowledgeHealth(ctx, f.tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if health.Governance == nil {
		t.Fatal("health governance block missing")
	}
	if health.Governance.CompleteCount != 1 || health.Governance.IncompleteCount != 0 || health.Governance.RuntimeRiskCount != 1 {
		t.Fatalf("health dual metrics mismatch: %+v", health.Governance)
	}
	if len(health.Governance.RiskCounts) != 12 || health.Governance.RiskCounts["validity_expired"] != 1 {
		t.Fatalf("health governance risk counts mismatch: %+v", health.Governance.RiskCounts)
	}
	if health.LifecycleStateCounts.Expired != 1 {
		t.Fatalf("expired lifecycle count mismatch: %+v", health.LifecycleStateCounts)
	}
	payload, err := json.Marshal(health)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "average_quality_score") || strings.Contains(string(payload), "low_quality_count") || strings.Contains(string(payload), "quality_score") {
		t.Fatalf("legacy average quality metric must not be emitted: %s", string(payload))
	}
}

func TestGovernanceTodoNotificationsDedupe(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	svc := f.svc
	link := &model.DatasetLink{
		ID: "ds-notify", TenantID: f.tenantID, RAGFlowDatasetID: "rf-notify",
		Name: "notify dataset", OwnerID: f.adminID,
	}
	if err := svc.Store.CreateDatasetLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	hub := notify.NewHubWithNotifiers(nil, 0)
	hub.SetSink(svc)
	notify.Set(hub)
	defer func() { notify.Set(nil) }()

	// Emitting twice models two read-triggered writes/reminder passes. The hub
	// runs them through the existing fanout and per-user dedupe key.
	svc.emitGovernanceTodoNotificationsForDataset(ctx, f.tenantID, link.ID)
	svc.emitGovernanceTodoNotificationsForDataset(ctx, f.tenantID, link.ID)
	hub.Shutdown()

	rows, total, err := svc.Store.ListNotifications(ctx, f.tenantID, f.adminID, repository.NotificationFilter{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := svc.ListGovernanceTodos(ctx, f.tenantID, f.adminID, GovernanceTodoFilter{
		AssetType: "dataset", AssetID: link.ID, Page: 1, PageSize: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total == 0 {
		t.Fatal("expected open governance todos for the fixture")
	}
	if int(total) != page.Total || len(rows) != page.Total {
		t.Fatalf("repeated emits must dedupe to one row per todo: rows=%d total=%d todos=%d", len(rows), total, page.Total)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Category != model.NotificationCategoryApproval {
			t.Fatalf("governance notifications must reuse the existing approval category: %+v", row)
		}
		if row.EventType != "governance.todo_open" && row.EventType != "governance.review_overdue" {
			t.Fatalf("unexpected governance event type: %+v", row)
		}
		if seen[row.DedupeKey] {
			t.Fatalf("duplicate dedupe key persisted: %s", row.DedupeKey)
		}
		seen[row.DedupeKey] = true
	}
}
