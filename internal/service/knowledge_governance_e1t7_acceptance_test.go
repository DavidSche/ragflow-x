package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// E1-T7 formal acceptance scenarios A-D (429 §9.2 / 434 scenarios). Every test
// starts from a fresh migrated SQLite database with a newly created tenant, so
// it is a clean, repeatable demo tenant and never depends on 151 or on data
// left behind by another test.

func e1t7Bool(v bool) *bool { return &v }

func e1t7DefaultInput(version int64, teamID, sensitivity, domain, validityMode string, validityDays, reviewDays int, reason string) GovernanceDefaultsPutInput {
	in := GovernanceDefaultsPutInput{
		ExpectedPolicyVersion: govI64(version),
		DefaultSensitivity:    govStr(sensitivity),
		Reason:                govStr(reason),
	}
	if teamID != "" {
		in.DefaultOwnerTeamID = govStr(teamID)
	}
	if domain != "" {
		in.DefaultBusinessDomain = govStr(domain)
	}
	if validityMode != "" {
		in.DefaultValidityMode = govStr(validityMode)
	}
	if validityDays > 0 {
		in.DefaultValidityDays = govInt(validityDays)
	}
	if reviewDays > 0 {
		in.DefaultReviewIntervalDays = govInt(reviewDays)
	}
	return in
}

func e1t7ConfirmAll(version int64, ownerID, teamID, sensitivity, domain, validityMode string, expiresAt *string) GovernanceConfirmInput {
	return GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(version),
		Fields: map[string]ConfirmFieldInput{
			"owner":           {Owner: &OwnerConfirmInput{OwnerID: govStr(ownerID), OwnerTeamID: govStr(teamID)}, Reason: govStr("责任人确认")},
			"sensitivity":     {Value: govStr(sensitivity), Reason: govStr("密级确认")},
			"business_domain": {Value: govStr(domain), Reason: govStr("业务域确认")},
			"validity":        {Mode: govStr(validityMode), ExpiresAt: expiresAt, Reason: govStr("有效期确认")},
		},
	}
}

func e1t7RequireConflict(t *testing.T, err error) {
	t.Helper()
	var he *httperr.Error
	if !errors.As(err, &he) || he.Status != 409 || he.Code != httperr.CodeGovernanceVersionConflict {
		t.Fatalf("want 409/41180 governance version conflict, got %v", err)
	}
}

func e1t7HasTodo(page *GovernanceTodoPage, field, todoType string) int {
	n := 0
	for _, item := range page.Items {
		if item.Field == field && item.TodoType == todoType {
			n++
		}
	}
	return n
}

// Scenario A: defaults change, confirmed values stay fixed, suggested values
// refresh with policy_version and audit, review inherits and pins, optimistic
// locking returns 409/41180 and concurrent PUTs accept exactly one writer.
func TestE1T7AcceptanceScenarioA_DefaultsAndConcurrency(t *testing.T) {
	f := newGovernanceTestFixture(t)
	svc := f.svc
	tenantID := f.tenantID
	ctx := WithGovernanceRequestID(context.Background(), "req-e1t7-a")

	first, err := svc.PutGovernanceDefaults(ctx, tenantID, f.adminID,
		e1t7DefaultInput(0, f.teamID, "internal", "产品知识", "expires", 180, 90, "初始化默认策略"))
	if err != nil {
		t.Fatalf("A-01 put defaults: %v", err)
	}
	if first.Defaults.PolicyVersion != 1 || first.Defaults.DefaultReviewIntervalDays == nil || *first.Defaults.DefaultReviewIntervalDays != 90 {
		t.Fatalf("A-01 defaults mismatch: %+v", first)
	}

	dsSuggested, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "A-ds-suggested-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	dsConfirmed, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "A-ds-confirmed-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	beforeLink, err := svc.Store.GetDatasetLink(ctx, tenantID, dsSuggested.ID)
	if err != nil {
		t.Fatal(err)
	}
	if beforeLink.GovernanceVersion != 1 || beforeLink.OwnerTeamID != f.teamID || beforeLink.OwnerID != "" ||
		beforeLink.Sensitivity != "internal" || beforeLink.BusinessDomain != "产品知识" ||
		beforeLink.ValidityMode != model.ValidityModeExpires || beforeLink.ExpiresAt == nil ||
		beforeLink.ReviewIntervalDays != nil {
		t.Fatalf("A-01 suggested dataset shape mismatch: %+v", beforeLink)
	}
	if got := beforeLink.ExpiresAt.Sub(beforeLink.CreatedAt); got < 179*24*time.Hour || got > 181*24*time.Hour {
		t.Fatalf("A-01 expiry must derive from CreatedAt+180d, got %v", got)
	}
	viewSuggested, err := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsSuggested.ID)
	if err != nil {
		t.Fatal(err)
	}
	if viewSuggested.Completeness.ConfirmedCount != 0 || viewSuggested.Completeness.Total != 4 {
		t.Fatalf("A-01 completeness mismatch: %+v", viewSuggested.Completeness)
	}
	for _, field := range []string{"owner", "sensitivity", "business_domain", "validity", "review"} {
		fv, ok := viewSuggested.Fields[field]
		if !ok || fv.State != model.GovernanceStateSuggested || fv.Source == nil || *fv.Source != model.OriginGovernanceSourceTenantDefault ||
			fv.PolicyVersion == nil || *fv.PolicyVersion != 1 {
			t.Fatalf("A-01 field %s suggestion mismatch: %+v", field, fv)
		}
	}

	// A-02: confirm confirmed dataset at version 1, then pin review to the first default (90).
	confirmedView, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsConfirmed.ID,
		e1t7ConfirmAll(1, f.operator.ID, f.teamID, "internal", "产品知识", "indefinite", nil))
	if err != nil {
		t.Fatalf("A-02 confirm: %v", err)
	}
	if !confirmedView.Completeness.Complete || confirmedView.GovernanceVersion != 2 {
		t.Fatalf("A-02 confirm view mismatch: %+v", confirmedView)
	}
	confirmedView, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsConfirmed.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(2),
		Fields: map[string]ConfirmFieldInput{
			"review": {InheritDefault: e1t7Bool(true), Reason: govStr("继承默认复核周期")},
		},
	})
	if err != nil {
		t.Fatalf("A-02 confirm review inherit: %v", err)
	}
	if confirmedView.GovernanceVersion != 3 || confirmedView.Fields["review"].State != model.GovernanceStateConfirmed {
		t.Fatalf("A-02 review confirm mismatch: %+v", confirmedView.Fields["review"])
	}

	// A-03: change defaults. Confirmed values must stay fixed; suggested values
	// refresh to policy_version=2 while expiry keeps CreatedAt as origin.
	confirmedBefore, _ := svc.Store.GetDatasetLink(ctx, tenantID, dsConfirmed.ID)
	second, err := svc.PutGovernanceDefaults(ctx, tenantID, f.adminID,
		e1t7DefaultInput(1, f.team2ID, "confidential", "客服知识", "expires", 30, 30, "调整默认策略1"))
	if err != nil {
		t.Fatalf("A-03 second defaults: %v", err)
	}
	if second.Defaults.PolicyVersion != 2 || second.RefreshedDatasetCount != 1 || second.RefreshedFieldCount != 5 {
		t.Fatalf("A-03 refresh counts mismatch (only suggested dataset): %+v", second)
	}
	confirmedAfter, _ := svc.Store.GetDatasetLink(ctx, tenantID, dsConfirmed.ID)
	if confirmedAfter.GovernanceVersion != confirmedBefore.GovernanceVersion ||
		confirmedAfter.Sensitivity != "internal" || confirmedAfter.BusinessDomain != "产品知识" ||
		confirmedAfter.OwnerID != f.operator.ID || confirmedAfter.OwnerTeamID != f.teamID ||
		confirmedAfter.ValidityMode != model.ValidityModeIndefinite ||
		confirmedAfter.ReviewIntervalDays == nil || *confirmedAfter.ReviewIntervalDays != 90 {
		t.Fatalf("A-03 confirmed dataset changed on defaults update: before=%+v after=%+v", confirmedBefore, confirmedAfter)
	}
	suggestedAfter, _ := svc.Store.GetDatasetLink(ctx, tenantID, dsSuggested.ID)
	if suggestedAfter.GovernanceVersion != 2 || suggestedAfter.OwnerTeamID != f.team2ID || suggestedAfter.OwnerID != "" ||
		suggestedAfter.Sensitivity != "confidential" || suggestedAfter.BusinessDomain != "客服知识" ||
		suggestedAfter.ValidityMode != model.ValidityModeExpires || suggestedAfter.ExpiresAt == nil ||
		suggestedAfter.ReviewIntervalDays != nil {
		t.Fatalf("A-03 suggested dataset not refreshed: %+v", suggestedAfter)
	}
	if got := suggestedAfter.ExpiresAt.Sub(beforeLink.CreatedAt); got < 29*24*time.Hour || got > 31*24*time.Hour {
		t.Fatalf("A-03 refreshed expiry must originate at CreatedAt, got %v", got)
	}
	originsAfter, _ := svc.Store.ListAssetGovernanceOrigins(ctx, tenantID, "dataset", dsSuggested.ID)
	for _, o := range originsAfter {
		if o.ConfirmationState != model.GovernanceStateSuggested || o.Source == nil ||
			*o.Source != model.OriginGovernanceSourceTenantDefault || o.PolicyVersion == nil || *o.PolicyVersion != 2 {
			t.Fatalf("A-03 refreshed origin mismatch: %+v", o)
		}
	}
	foundRefreshAudit := false
	for _, a := range governanceAuditsOf(t, svc, tenantID, "dataset.governance.sync") {
		d := auditDetail(t, a)
		if d["trigger"] == "governance_default.update" && a.ResourceID == dsSuggested.ID {
			foundRefreshAudit = true
			if d["governance_version"].(float64) != 2 || d["trigger_reason"] != "调整默认策略1" {
				t.Fatalf("A-03 refresh audit mismatch: %v", d)
			}
		}
	}
	if !foundRefreshAudit {
		t.Fatal("A-03 missing dataset.governance.sync audit for suggested refresh")
	}

	// New dataset after the update uses the new defaults and new expiry clock.
	dsAfterUpdate, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "A-ds-after-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	afterUpdateLink, _ := svc.Store.GetDatasetLink(ctx, tenantID, dsAfterUpdate.ID)
	if afterUpdateLink.OwnerTeamID != f.team2ID || afterUpdateLink.Sensitivity != "confidential" ||
		afterUpdateLink.BusinessDomain != "客服知识" || afterUpdateLink.ValidityMode != model.ValidityModeExpires ||
		afterUpdateLink.ExpiresAt == nil {
		t.Fatalf("A-03 new dataset after update mismatch: %+v", afterUpdateLink)
	}
	if got := afterUpdateLink.ExpiresAt.Sub(afterUpdateLink.CreatedAt); got < 29*24*time.Hour || got > 31*24*time.Hour {
		t.Fatalf("A-03 new dataset expiry mismatch: %v", got)
	}

	// A-04: stale policy version and invalid defaults are rejected without side effects.
	_, err = svc.PutGovernanceDefaults(ctx, tenantID, f.adminID,
		e1t7DefaultInput(1, f.team2ID, "public", "客服知识", "expires", 30, 30, "过期版本"))
	e1t7RequireConflict(t, err)
	if v, _ := svc.GetGovernanceDefaults(ctx, tenantID); v.PolicyVersion != 2 {
		t.Fatalf("A-04 stale put changed policy version: %+v", v)
	}
	badInputs := []GovernanceDefaultsPutInput{
		e1t7DefaultInput(2, f.team2ID, "internal", "产品知识", "expires", 0, 30, "零有效期"),
		e1t7DefaultInput(2, f.team2ID, "internal", "产品知识", "expires", -1, 30, "负有效期"),
		e1t7DefaultInput(2, f.team2ID, "internal", "产品知识", "bogus", 0, 0, "非法有效期模式"),
		func() GovernanceDefaultsPutInput {
			in := e1t7DefaultInput(2, f.team2ID, "internal", "产品知识", "expires", 30, 30, "零复核周期")
			in.DefaultReviewIntervalDays = govInt(0)
			return in
		}(),
	}
	for i, in := range badInputs {
		_, err := svc.PutGovernanceDefaults(ctx, tenantID, f.adminID, in)
		if err == nil {
			t.Fatalf("A-04 invalid defaults %d unexpectedly succeeded", i)
		}
		var he *httperr.Error
		if errors.As(err, &he) && he.Status != 400 {
			t.Fatalf("A-04 invalid defaults %d want 400, got %v", i, err)
		}
		if v, _ := svc.GetGovernanceDefaults(ctx, tenantID); v.PolicyVersion != 2 {
			t.Fatalf("A-04 invalid defaults %d mutated policy version", i)
		}
	}

	// A-05: concurrent PUTs with the same expected version: exactly one wins,
	// the other receives 409/41180. A retry with the latest version succeeds.
	var wg sync.WaitGroup
	results := make([]error, 2)
	start := make(chan struct{})
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			in := e1t7DefaultInput(2, f.team2ID, "internal", "产品知识", "expires", 60, 45, "并发更新")
			if idx == 1 {
				in.DefaultSensitivity = govStr("public")
			}
			_, results[idx] = svc.PutGovernanceDefaults(ctx, tenantID, f.adminID, in)
		}(i)
	}
	close(start)
	wg.Wait()
	successes, conflicts := 0, 0
	for _, result := range results {
		if result == nil {
			successes++
			continue
		}
		var he *httperr.Error
		if errors.As(result, &he) && he.Status == 409 && he.Code == httperr.CodeGovernanceVersionConflict {
			conflicts++
			continue
		}
		t.Fatalf("A-05 concurrent put unexpected error: %v", result)
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("A-05 concurrent puts want 1 success + 1 conflict, got successes=%d conflicts=%d", successes, conflicts)
	}
	latest, err := svc.GetGovernanceDefaults(ctx, tenantID)
	if err != nil || latest.PolicyVersion != 3 {
		t.Fatalf("A-05 latest defaults mismatch: %+v err=%v", latest, err)
	}
	third, err := svc.PutGovernanceDefaults(ctx, tenantID, f.adminID,
		e1t7DefaultInput(3, f.team2ID, "internal", "产品知识", "expires", 90, 45, "重试最新版本"))
	if err != nil || third.Defaults.PolicyVersion != 4 {
		t.Fatalf("A-05 retry with latest version failed: %+v err=%v", third, err)
	}
	// Confirmed review interval stays pinned at 90 even after defaults moved to 45.
	finalConfirmed, _ := svc.Store.GetDatasetLink(ctx, tenantID, dsConfirmed.ID)
	if finalConfirmed.ReviewIntervalDays == nil || *finalConfirmed.ReviewIntervalDays != 90 || finalConfirmed.GovernanceVersion != 3 {
		t.Fatalf("A-05 confirmed review changed after later defaults: %+v", finalConfirmed)
	}
}

// Scenario B: dynamic owner validity, todos, permissions, claim and reassign.
func TestE1T7AcceptanceScenarioB_OwnerLifecycle(t *testing.T) {
	f := newGovernanceTestFixture(t)
	svc := f.svc
	tenantID := f.tenantID
	ctx := WithGovernanceRequestID(context.Background(), "req-e1t7-b")

	otherTeam, err := svc.CreateTeam(ctx, tenantID, "B-other-team", f.adminID)
	if err != nil {
		t.Fatal(err)
	}

	// B-01: suggestion priority. Default team wins over creator; without default
	// team, creator wins; without either, unclassified.
	if _, err := svc.PutGovernanceDefaults(ctx, tenantID, f.adminID,
		e1t7DefaultInput(0, f.teamID, "internal", "产品知识", "indefinite", 0, 90, "B setup")); err != nil {
		t.Fatal(err)
	}
	dsDefault, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "B-default-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	linkDefault, _ := svc.Store.GetDatasetLink(ctx, tenantID, dsDefault.ID)
	if linkDefault.OwnerTeamID != f.teamID || linkDefault.OwnerID != "" {
		t.Fatalf("B-01 default team suggestion mismatch: %+v", linkDefault)
	}
	viewDefault, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsDefault.ID)
	if fv := viewDefault.Fields["owner"]; fv.State != "suggested" || fv.Source == nil || *fv.Source != model.OriginGovernanceSourceTenantDefault {
		t.Fatalf("B-01 default owner origin mismatch: %+v", fv)
	}

	tenant2, err := svc.CreateTenant(ctx, "E1T7-B-NoDefault")
	if err != nil {
		t.Fatal(err)
	}
	admin2, err := svc.CreateUser(ctx, tenant2.ID, "", CreateUserRequest{Username: "b-admin2", Password: "password123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	dsCreator, err := svc.CreateDatasetWithActor(ctx, tenant2.ID, admin2.ID, "B-creator")
	if err != nil {
		t.Fatal(err)
	}
	viewCreator, err := svc.GetDatasetGovernance(ctx, tenant2.ID, admin2.ID, dsCreator.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fv := viewCreator.Fields["owner"]; fv.State != "suggested" || fv.Source == nil || *fv.Source != model.OriginGovernanceSourceCreator {
		t.Fatalf("B-01 creator suggestion mismatch: %+v", fv)
	}
	dsNoActor, err := svc.CreateDataset(ctx, tenant2.ID, "B-no-actor")
	if err != nil {
		t.Fatal(err)
	}
	viewNoActor, err := svc.GetDatasetGovernance(ctx, tenant2.ID, admin2.ID, dsNoActor.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fv := viewNoActor.Fields["owner"]; fv.State != model.GovernanceStateUnclassified || fv.Source != nil {
		t.Fatalf("B-01 unclassified owner mismatch: %+v", fv)
	}

	// B-02: team-only confirmation shows valid team + unclaimed personal owner.
	teamOnlyView, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsDefault.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(1),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerTeamID: govStr(f.teamID)}, Reason: govStr("仅团队责任")},
		},
	})
	if err != nil {
		t.Fatalf("B-02 team-only confirm: %v", err)
	}
	ownerView := teamOnlyView.Fields["owner"]
	if ownerView.State != model.GovernanceStateConfirmed || ownerView.Runtime != "valid" ||
		ownerView.RuntimeDetail["owner_validity"] != "valid" || ownerView.RuntimeDetail["personal_owner"] != "unclaimed" ||
		teamOnlyView.Completeness.ConfirmedCount != 1 || teamOnlyView.GovernanceVersion != 2 {
		t.Fatalf("B-02 team-only view mismatch: %+v detail=%+v", ownerView, ownerView.RuntimeDetail)
	}
	asset360, err := svc.GetAsset360(ctx, tenantID, f.adminID, "dataset", dsDefault.ID)
	if err != nil {
		t.Fatal(err)
	}
	if asset360.Sections["governance"].Data == nil {
		t.Fatalf("B-02 360 governance missing: %+v", asset360.Sections)
	}

	// B-03: dual owner with operator in team. Confirm remaining fields too.
	dsDual, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "B-dual-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	dualView, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsDual.ID,
		e1t7ConfirmAll(1, f.operator.ID, f.teamID, "internal", "产品知识", "indefinite", nil))
	if err != nil {
		t.Fatalf("B-03 dual confirm: %v", err)
	}
	ownerView = dualView.Fields["owner"]
	if ownerView.RuntimeDetail["owner_validity"] != "valid" || ownerView.RuntimeDetail["personal_owner"] != "valid" ||
		!dualView.Completeness.Complete {
		t.Fatalf("B-03 dual owner mismatch: %+v", ownerView.RuntimeDetail)
	}
	// Repeat confirmation keeps dual principals, increments version and audits.
	dualView, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsDual.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(2),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerID: govStr(f.operator.ID), OwnerTeamID: govStr(f.teamID)}, Reason: govStr("重复确认双责任")},
		},
	})
	if err != nil || dualView.GovernanceVersion != 3 {
		t.Fatalf("B-03 repeat confirm mismatch: %+v err=%v", dualView, err)
	}

	// B-04: disable personal owner. Origin stays confirmed; completeness does not
	// drop; owner reassignment todo appears once and no auto-reassignment occurs.
	if err := svc.SetUserStatus(ctx, tenantID, model.RoleTenantAdmin, f.operator.ID, model.UserStatusDisabled); err != nil {
		t.Fatalf("B-04 disable user: %v", err)
	}
	dualLinkBefore, _ := svc.Store.GetDatasetLink(ctx, tenantID, dsDual.ID)
	dualView, err = svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsDual.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerView = dualView.Fields["owner"]
	if ownerView.State != model.GovernanceStateConfirmed || ownerView.ConfirmedBy == nil || ownerView.ConfirmedAt == nil ||
		ownerView.RuntimeDetail["owner_validity"] != "needs_reassignment" ||
		!dualView.Completeness.Complete {
		t.Fatalf("B-04 disabled owner must be needs_reassignment while origin confirmed: %+v %+v", ownerView, dualView.Completeness)
	}
	invalid, _ := ownerView.RuntimeDetail["invalid_principals"].([]map[string]string)
	if len(invalid) == 0 || invalid[0]["principal_type"] != "user" {
		t.Fatalf("B-04 invalid principal not visible: %+v", ownerView.RuntimeDetail["invalid_principals"])
	}
	dualLinkAfter, _ := svc.Store.GetDatasetLink(ctx, tenantID, dsDual.ID)
	if dualLinkAfter.OwnerID != dualLinkBefore.OwnerID || dualLinkAfter.OwnerTeamID != dualLinkBefore.OwnerTeamID ||
		dualLinkAfter.GovernanceVersion != dualLinkBefore.GovernanceVersion {
		t.Fatalf("B-04 disabled owner must not auto-reassign: before=%+v after=%+v", dualLinkBefore, dualLinkAfter)
	}
	todoPage, err := svc.ListGovernanceTodos(ctx, tenantID, f.adminID, GovernanceTodoFilter{AssetType: "dataset", AssetID: dsDual.ID, Page: 1, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	if got := e1t7HasTodo(todoPage, "owner", "owner_reassignment"); got != 1 {
		t.Fatalf("B-04 want exactly one owner_reassignment todo, got %d: %+v", got, todoPage.Items)
	}
	if _, err := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsDual.ID); err != nil {
		t.Fatal(err)
	}
	todoPage2, _ := svc.ListGovernanceTodos(ctx, tenantID, f.adminID, GovernanceTodoFilter{AssetType: "dataset", AssetID: dsDual.ID, Page: 1, PageSize: 50})
	if got := e1t7HasTodo(todoPage2, "owner", "owner_reassignment"); got != 1 {
		t.Fatalf("B-04 repeated reads duplicated todo: %d", got)
	}

	// B-04b: removal from the team also makes a dual owner needs_reassignment.
	if err := svc.SetUserStatus(ctx, tenantID, model.RoleTenantAdmin, f.operator.ID, model.UserStatusActive); err != nil {
		t.Fatal(err)
	}
	dsRemoved, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "B-removed-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsRemoved.ID,
		e1t7ConfirmAll(1, f.operator.ID, f.teamID, "internal", "产品知识", "indefinite", nil)); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveUserFromTeam(ctx, tenantID, f.teamID, f.operator.ID); err != nil {
		t.Fatal(err)
	}
	removedView, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsRemoved.ID)
	if removedView.Fields["owner"].RuntimeDetail["owner_validity"] != "needs_reassignment" {
		t.Fatalf("B-04 removed team member must be needs_reassignment: %+v", removedView.Fields["owner"].RuntimeDetail)
	}
	if err := svc.AddUserToTeam(ctx, tenantID, f.teamID, f.operator.ID); err != nil {
		t.Fatal(err)
	}

	// B-05: deleting a confirmed team -> needs_reassignment; never-assigned stays unassigned.
	dsDeletedTeam, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "B-deleted-team-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsDeletedTeam.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(1),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerTeamID: govStr(otherTeam.ID)}, Reason: govStr("指定待删除团队")},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTeam(ctx, tenantID, otherTeam.ID); err != nil {
		t.Fatal(err)
	}
	deletedView, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsDeletedTeam.ID)
	if deletedView.Fields["owner"].RuntimeDetail["owner_validity"] != "needs_reassignment" ||
		deletedView.Fields["owner"].State != model.GovernanceStateConfirmed {
		t.Fatalf("B-05 deleted team mismatch: %+v", deletedView.Fields["owner"])
	}
	neverView, _ := svc.GetDatasetGovernance(ctx, tenant2.ID, admin2.ID, dsNoActor.ID)
	if neverView.Fields["owner"].RuntimeDetail["owner_validity"] != "unassigned" {
		t.Fatalf("B-05 never-assigned owner must be unassigned: %+v", neverView.Fields["owner"].RuntimeDetail)
	}

	// B-06: reassign disabled asset with latest version; todo naturally closes;
	// stale version is rejected with 409/41180 and no changes.
	if err := svc.SetUserStatus(ctx, tenantID, model.RoleTenantAdmin, f.operator.ID, model.UserStatusDisabled); err != nil {
		t.Fatal(err)
	}
	dualView, _ = svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsDual.ID)
	if dualView.GovernanceVersion != 3 {
		t.Fatalf("B-06 pre-reassign version mismatch: %d", dualView.GovernanceVersion)
	}
	reassigned, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsDual.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(3),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerID: govStr(f.teamAdmin.ID), OwnerTeamID: govStr(f.teamID)}, Reason: govStr("重新分配责任人")},
		},
	})
	if err != nil {
		t.Fatalf("B-06 reassign: %v", err)
	}
	if reassigned.GovernanceVersion != 4 || reassigned.Fields["owner"].RuntimeDetail["owner_validity"] != "valid" {
		t.Fatalf("B-06 reassign view mismatch: %+v detail=%+v", reassigned.Fields["owner"], reassigned.Fields["owner"].RuntimeDetail)
	}
	closedTodos, _ := svc.ListGovernanceTodos(ctx, tenantID, f.adminID, GovernanceTodoFilter{AssetType: "dataset", AssetID: dsDual.ID, Page: 1, PageSize: 50})
	if got := e1t7HasTodo(closedTodos, "owner", "owner_reassignment"); got != 0 {
		t.Fatalf("B-06 reassign should close owner_reassignment todo, got %d", got)
	}
	audits := governanceAuditsOf(t, svc, tenantID, "dataset.governance.confirm")
	last := auditDetail(t, audits[len(audits)-1])
	if last["field"] != "owner" || last["reason"] != "重新分配责任人" || last["governance_version"].(float64) != 4 {
		t.Fatalf("B-06 reassign audit mismatch: %v", last)
	}
	_, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsDual.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(3),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerID: govStr(f.teamAdmin.ID), OwnerTeamID: govStr(f.teamID)}, Reason: govStr("旧版本重试")},
		},
	})
	e1t7RequireConflict(t, err)
	afterRetry, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsDual.ID)
	if afterRetry.GovernanceVersion != 4 || afterRetry.Fields["owner"].Value == nil {
		t.Fatalf("B-06 stale retry mutated data: %+v", afterRetry.Fields["owner"])
	}

	// B-07 permissions: operator cannot confirm someone else's asset; team admin
	// cannot confirm another team's asset; cross tenant denied; disabled user
	// denied; invalid principals rejected without side effects.
	if err := svc.SetUserStatus(ctx, tenantID, model.RoleTenantAdmin, f.operator.ID, model.UserStatusActive); err != nil {
		t.Fatal(err)
	}
	dsAdminOwned, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "B-admin-owned-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsAdminOwned.ID,
		e1t7ConfirmAll(1, f.operator.ID, f.teamID, "internal", "产品知识", "indefinite", nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsAdminOwned.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(2),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerID: govStr(f.adminID)}, Reason: govStr("改派管理员")},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetUserStatus(ctx, tenantID, model.RoleTenantAdmin, f.operator.ID, model.UserStatusActive); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.operator.ID, dsAdminOwned.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(3),
		Fields: map[string]ConfirmFieldInput{
			"business_domain": {Value: govStr("越权业务域")},
		},
	})
	var he *httperr.Error
	if !errors.As(err, &he) || he.Status != 403 {
		t.Fatalf("B-07 operator other-owned confirm want 403, got %v", err)
	}
	// Create a team owned by admin so teamAdmin does not manage it.
	otherTeam2, err := svc.CreateTeam(ctx, tenantID, "B-admin-team", f.adminID)
	if err != nil {
		t.Fatal(err)
	}
	dsOtherTeam, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "B-other-team-asset-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsOtherTeam.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(1),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerTeamID: govStr(otherTeam2.ID)}, Reason: govStr("管理员团队")},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.teamAdmin.ID, dsOtherTeam.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(2),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerTeamID: govStr(otherTeam2.ID)}, Reason: govStr("非本团队")},
		},
	})
	if !errors.As(err, &he) || he.Status != 403 {
		t.Fatalf("B-07 team admin non-team confirm want 403, got %v", err)
	}
	_, err = svc.ConfirmDatasetGovernance(ctx, tenant2.ID, admin2.ID, dsAdminOwned.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(3),
		Fields: map[string]ConfirmFieldInput{
			"business_domain": {Value: govStr("跨租户")},
		},
	})
	if !errors.As(err, &he) || (he.Status != 404 && he.Status != 403) {
		t.Fatalf("B-07 cross tenant confirm want 404/403, got %v", err)
	}
	if err := svc.SetUserStatus(ctx, tenantID, model.RoleTenantAdmin, f.operator.ID, model.UserStatusDisabled); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.operator.ID, dsDefault.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(2),
		Fields: map[string]ConfirmFieldInput{
			"business_domain": {Value: govStr("禁用用户写入")},
		},
	})
	if err == nil {
		t.Fatal("B-07 disabled user confirm unexpectedly succeeded")
	}
	if err := svc.SetUserStatus(ctx, tenantID, model.RoleTenantAdmin, f.operator.ID, model.UserStatusActive); err != nil {
		t.Fatal(err)
	}
	beforeInvalid, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsDefault.ID)
	_, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsDefault.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(beforeInvalid.GovernanceVersion),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerID: govStr("no-such-user")}, Reason: govStr("无效个人")},
		},
	})
	if err == nil {
		t.Fatal("B-07 invalid personal owner unexpectedly succeeded")
	}
	if errors.As(err, &he) && he.Status != 400 && he.Status != 403 {
		t.Fatalf("B-07 invalid personal owner want 400/403, got %v", err)
	}
	_, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsDefault.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(beforeInvalid.GovernanceVersion),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerTeamID: govStr("no-such-team")}, Reason: govStr("无效团队")},
		},
	})
	if err == nil {
		t.Fatal("B-07 invalid team unexpectedly succeeded")
	}
	afterInvalid, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsDefault.ID)
	if afterInvalid.GovernanceVersion != beforeInvalid.GovernanceVersion ||
		afterInvalid.Fields["owner"].Value == nil {
		t.Fatalf("B-07 invalid confirm mutated state: before=%+v after=%+v", beforeInvalid.Fields["owner"], afterInvalid.Fields["owner"])
	}

	// B-08 claim: member claims team-only asset (writes owner_id and keeps team);
	// non-member claim is 403 with no write.
	dsClaim, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "B-claim-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsClaim.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(1),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerTeamID: govStr(f.teamID)}, Reason: govStr("团队责任待认领")},
		},
	}); err != nil {
		t.Fatal(err)
	}
	claimView, err := svc.ClaimDatasetGovernance(ctx, tenantID, f.operator.ID, dsClaim.ID, GovernanceClaimInput{
		ExpectedGovernanceVersion: govI64(2), Reason: govStr("团队成员认领"),
	})
	if err != nil {
		t.Fatalf("B-08 claim: %v", err)
	}
	claimVal, _ := claimView.Fields["owner"].Value.(map[string]any)
	claimOwner, _ := claimVal["owner_id"].(*string)
	claimTeam, _ := claimVal["owner_team_id"].(*string)
	if claimView.GovernanceVersion != 3 || claimOwner == nil || *claimOwner != f.operator.ID ||
		claimTeam == nil || *claimTeam != f.teamID {
		t.Fatalf("B-08 claim result mismatch: %+v", claimView.Fields["owner"])
	}
	if len(governanceAuditsOf(t, svc, tenantID, "dataset.governance.claim")) == 0 {
		t.Fatal("B-08 claim audit missing")
	}
	outsider, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "b-outsider", Password: "password123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	dsClaim2, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "B-claim2-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsClaim2.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(1),
		Fields: map[string]ConfirmFieldInput{
			"owner": {Owner: &OwnerConfirmInput{OwnerTeamID: govStr(f.teamID)}, Reason: govStr("团队责任待认领2")},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ClaimDatasetGovernance(ctx, tenantID, outsider.ID, dsClaim2.ID, GovernanceClaimInput{
		ExpectedGovernanceVersion: govI64(2), Reason: govStr("非成员认领"),
	})
	if !errors.As(err, &he) || he.Status != 403 {
		t.Fatalf("B-08 non-member claim want 403, got %v", err)
	}
	afterOutsider, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsClaim2.ID)
	if afterOutsider.GovernanceVersion != 2 {
		t.Fatalf("B-08 forbidden claim mutated version: %d", afterOutsider.GovernanceVersion)
	}
}

// Scenario C: system sync via legacy lifecycle atomically writes the new value
// and pending_confirmation with cleared confirmation identity, writes an audit
// with old/new values/states/sources, and stale confirmations get 409/41180.
func TestE1T7AcceptanceScenarioC_SystemSyncAtomicity(t *testing.T) {
	f := newGovernanceTestFixture(t)
	svc := f.svc
	tenantID := f.tenantID
	ctx := WithGovernanceRequestID(context.Background(), "req-e1t7-c")

	ds, err := svc.CreateDatasetWithActor(ctx, tenantID, f.adminID, "C-ds-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	confirmed, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, ds.ID,
		e1t7ConfirmAll(1, f.adminID, f.teamID, "internal", "产品知识", "indefinite", nil))
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.GovernanceVersion != 2 || confirmed.Fields["sensitivity"].State != model.GovernanceStateConfirmed {
		t.Fatalf("C setup confirm mismatch: %+v", confirmed.Fields["sensitivity"])
	}

	// Invalid legacy input fails before any origin/version change.
	before, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, ds.ID)
	_, err = svc.UpdateKnowledgeLifecycleWithActor(ctx, tenantID, f.adminID, ds.ID, DatasetLifecycleInput{
		OwnerID: f.adminID, OwnerTeamID: f.teamID, Sensitivity: "public",
		BusinessDomain: "产品知识", EffectiveAt: nil, ExpiresAt: nil,
		ReviewStatus: "not-a-valid-status", QualityScore: 80,
	})
	var he *httperr.Error
	if !errors.As(err, &he) || he.Status != 400 {
		t.Fatalf("C invalid lifecycle want 400, got %v", err)
	}
	afterBad, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, ds.ID)
	if afterBad.GovernanceVersion != before.GovernanceVersion ||
		afterBad.Fields["sensitivity"].State != model.GovernanceStateConfirmed {
		t.Fatalf("C invalid lifecycle mutated state: before=%+v after=%+v", before.Fields["sensitivity"], afterBad.Fields["sensitivity"])
	}

	// System sync rewrites sensitivity -> confidential, atomically downgrading to pending_confirmation.
	_, err = svc.UpdateKnowledgeLifecycleWithActor(ctx, tenantID, f.adminID, ds.ID, DatasetLifecycleInput{
		OwnerID: f.adminID, OwnerTeamID: f.teamID, Sensitivity: "confidential",
		BusinessDomain: "产品知识", EffectiveAt: nil, ExpiresAt: nil,
		LastReviewedAt: nil, ReviewStatus: model.KnowledgeReviewCurrent, QualityScore: 80,
	})
	if err != nil {
		t.Fatalf("C system sync: %v", err)
	}
	link, _ := svc.Store.GetDatasetLink(ctx, tenantID, ds.ID)
	if link.GovernanceVersion != 3 || link.Sensitivity != "confidential" {
		t.Fatalf("C system sync link mismatch: %+v", link)
	}
	origins, _ := svc.Store.ListAssetGovernanceOrigins(ctx, tenantID, "dataset", ds.ID)
	var sensOrigin *model.AssetGovernanceOrigin
	for i := range origins {
		if origins[i].Field == "sensitivity" {
			sensOrigin = &origins[i]
		}
	}
	if sensOrigin == nil || sensOrigin.ConfirmationState != model.GovernanceStatePendingConfirmation ||
		sensOrigin.Source == nil || *sensOrigin.Source != model.OriginGovernanceSourceSystemSync ||
		sensOrigin.ConfirmedBy != nil || sensOrigin.ConfirmedAt != nil || sensOrigin.ConfirmReason != nil ||
		sensOrigin.PolicyVersion != nil {
		t.Fatalf("C system sync origin must be pending_confirmation/system_sync with cleared confirmation: %+v", sensOrigin)
	}
	view, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, ds.ID)
	if view.Fields["sensitivity"].Runtime != "unconfirmed" ||
		view.Fields["sensitivity"].RuntimeDetail["effective_reason"] != "unconfirmed_escalation" ||
		view.Fields["sensitivity"].RuntimeDetail["effective_sensitivity"] != "top_secret" {
		t.Fatalf("C pending sensitivity runtime mismatch: %+v", view.Fields["sensitivity"])
	}
	var syncAudit *model.AuditLog
	for i, row := range governanceAuditsOf(t, svc, tenantID, "dataset.governance.sync") {
		rows := governanceAuditsOf(t, svc, tenantID, "dataset.governance.sync")
		d := auditDetail(t, rows[i])
		if d["trigger"] == "legacy_lifecycle" {
			cp := row
			syncAudit = &cp
			break
		}
	}
	if syncAudit == nil {
		t.Fatal("C missing legacy_lifecycle sync audit")
	}
	d := auditDetail(t, *syncAudit)
	fieldsRaw, _ := d["fields"].([]any)
	var sensAudit map[string]any
	for _, raw := range fieldsRaw {
		if m, ok := raw.(map[string]any); ok && m["field"] == "sensitivity" {
			sensAudit = m
		}
	}
	if sensAudit == nil || sensAudit["old_value"] != "internal" || sensAudit["new_value"] != "confidential" ||
		sensAudit["old_state"] != model.GovernanceStateConfirmed || sensAudit["new_state"] != model.GovernanceStatePendingConfirmation ||
		sensAudit["old_source"] != model.OriginGovernanceSourceManual || sensAudit["new_source"] != model.OriginGovernanceSourceSystemSync {
		t.Fatalf("C sensitivity audit mismatch: %+v", sensAudit)
	}
	if d["governance_version"].(float64) != 3 || d["request_id"] != "req-e1t7-c" {
		t.Fatalf("C sync audit version/request mismatch: %v", d)
	}

	// Stale expected version cannot overwrite synced value.
	_, err = svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, ds.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(2),
		Fields: map[string]ConfirmFieldInput{
			"sensitivity": {Value: govStr("public"), Reason: govStr("旧版本覆盖")},
		},
	})
	e1t7RequireConflict(t, err)
	afterStale, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, ds.ID)
	if afterStale.GovernanceVersion != 3 || afterStale.Fields["sensitivity"].Value != "confidential" {
		t.Fatalf("C stale confirm mutated synced value: %+v", afterStale.Fields["sensitivity"])
	}
	// Fresh confirmation succeeds and increments version exactly once.
	reconfirmed, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, ds.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(3),
		Fields: map[string]ConfirmFieldInput{
			"sensitivity": {Value: govStr("public"), Reason: govStr("同步后人工复核")},
		},
	})
	if err != nil || reconfirmed.GovernanceVersion != 4 ||
		reconfirmed.Fields["sensitivity"].RuntimeDetail["effective_sensitivity"] != "public" ||
		reconfirmed.Fields["sensitivity"].RuntimeDetail["effective_reason"] != "confirmed" {
		t.Fatalf("C reconfirm mismatch: %+v err=%v", reconfirmed, err)
	}
}

// Scenario D: governance-state read failure is fail-closed top_secret with
// governance_state_unavailable, distinct from unclassified_fallback, and
// refusals write denial audits without dirty confirmation; recovery works.
func TestE1T7AcceptanceScenarioD_FailClosedEgress(t *testing.T) {
	f := newGovernanceTestFixture(t)
	svc := f.svc
	tenantID := f.tenantID
	ctx := WithGovernanceRequestID(context.Background(), "req-e1t7-d")

	dsUnclassified, err := svc.CreateDataset(ctx, tenantID, "D-unclassified-"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	externalTarget := "external-model@missing-instance@MissingProvider"
	decision := svc.EvaluateEgressGate(ctx, EgressGateInput{
		Path: "chat", TenantID: tenantID, ActorID: f.adminID, RequestID: "req-d-unclassified",
		DatasetIDs: []string{dsUnclassified.ID}, TargetModel: externalTarget,
	})
	if decision.EgressClass != model.EgressClassExternal || !decision.Applicable ||
		decision.TargetModel != externalTarget {
		t.Fatalf("D setup target resolution mismatch: %+v", decision)
	}
	if decision.EffectiveSensitivity != model.SensitivityConfidential ||
		decision.EffectiveReason != "unclassified_fallback" || decision.Allowed {
		t.Fatalf("D unclassified decision mismatch: %+v", decision)
	}
	err = svc.EnforceEgressGate(ctx, EgressGateInput{
		Path: "chat", TenantID: tenantID, ActorID: f.adminID, RequestID: "req-d-unclassified",
		DatasetIDs: []string{dsUnclassified.ID}, TargetModel: externalTarget,
	})
	var he *httperr.Error
	if !errors.As(err, &he) || he.Status != 403 || he.Code != 42262 {
		t.Fatalf("D unclassified external want 403/42262, got %v", err)
	}
	data, _ := he.Data.(map[string]any)
	if data["effective_sensitivity"] != "confidential" || data["effective_reason"] != "unclassified_fallback" {
		t.Fatalf("D unclassified refusal data mismatch: %+v", he.Data)
	}

	// Missing asset governance state is unavailable -> top_secret/governance_state_unavailable.
	err = svc.EnforceEgressGate(ctx, EgressGateInput{
		Path: "chat", TenantID: tenantID, ActorID: f.adminID, RequestID: "req-d-unavailable",
		DatasetIDs: []string{"missing-dataset-" + t.Name()}, TargetModel: externalTarget,
	})
	if !errors.As(err, &he) || he.Status != 403 || he.Code != 42262 {
		t.Fatalf("D missing asset external want 403/42262, got %v", err)
	}
	data, _ = he.Data.(map[string]any)
	if data["effective_sensitivity"] != "top_secret" || data["effective_reason"] != "governance_state_unavailable" {
		t.Fatalf("D unavailable refusal data mismatch: %+v", he.Data)
	}

	audits := gateAudits(t, svc, tenantID)
	if len(audits) != 2 {
		t.Fatalf("D expected 2 denial audits, got %d", len(audits))
	}
	reasons := map[string]string{}
	for _, a := range audits {
		d := auditDetail(t, a)
		reason, _ := d["effective_reason"].(string)
		sens, _ := d["effective_sensitivity"].(string)
		reasons[d["request_id"].(string)] = reason
		if d["result"] != "blocked" || a.Result != "DENIED" || a.AuthorizationDecision != "DENY" {
			t.Fatalf("D denial audit shape mismatch: %+v", a)
		}
		if reason == "unclassified_fallback" && sens != "confidential" {
			t.Fatalf("D unclassified audit sensitivity mismatch: %v", d)
		}
		if reason == "governance_state_unavailable" && sens != "top_secret" {
			t.Fatalf("D unavailable audit sensitivity mismatch: %v", d)
		}
	}
	if reasons["req-d-unclassified"] != "unclassified_fallback" ||
		reasons["req-d-unavailable"] != "governance_state_unavailable" {
		t.Fatalf("D denial audit reasons mismatch: %+v", reasons)
	}
	origins, _ := svc.Store.ListAssetGovernanceOrigins(ctx, tenantID, "dataset", dsUnclassified.ID)
	for _, o := range origins {
		if o.Field == "sensitivity" && o.ConfirmationState == model.GovernanceStateConfirmed {
			t.Fatalf("D refusal left dirty confirmed sensitivity origin: %+v", o)
		}
	}
	// Recovery: explicit human confirmation of public lets the external call pass.
	confirmed, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsUnclassified.ID, GovernanceConfirmInput{
		ExpectedGovernanceVersion: govI64(1),
		Fields: map[string]ConfirmFieldInput{
			"sensitivity": {Value: govStr("public"), Reason: govStr("恢复前人工确认")},
		},
	})
	if err != nil || confirmed.Fields["sensitivity"].State != model.GovernanceStateConfirmed ||
		confirmed.Fields["sensitivity"].RuntimeDetail["effective_reason"] != "confirmed" {
		t.Fatalf("D recovery confirm mismatch: %+v err=%v", confirmed, err)
	}
	if err := svc.EnforceEgressGate(ctx, EgressGateInput{
		Path: "chat", TenantID: tenantID, ActorID: f.adminID, RequestID: "req-d-recovered",
		DatasetIDs: []string{dsUnclassified.ID}, TargetModel: externalTarget,
	}); err != nil {
		t.Fatalf("D recovered confirmed public should pass external gate: %v", err)
	}
	if got := len(gateAudits(t, svc, tenantID)); got != 2 {
		t.Fatalf("D recovered pass must not write denial audits, got %d", got)
	}
	// Internal confirmed is allowed for external too (rank <= 1), confidential blocked.
	for _, tc := range []struct {
		sens    string
		allowed bool
	}{
		{sens: "internal", allowed: true},
		{sens: "confidential", allowed: false},
		{sens: "top_secret", allowed: false},
	} {
		current, _ := svc.GetDatasetGovernance(ctx, tenantID, f.adminID, dsUnclassified.ID)
		if _, err := svc.ConfirmDatasetGovernance(ctx, tenantID, f.adminID, dsUnclassified.ID, GovernanceConfirmInput{
			ExpectedGovernanceVersion: govI64(current.GovernanceVersion),
			Fields: map[string]ConfirmFieldInput{
				"sensitivity": {Value: govStr(tc.sens), Reason: govStr("密级矩阵验证")},
			},
		}); err != nil {
			t.Fatalf("D matrix confirm %s: %v", tc.sens, err)
		}
		dec := svc.EvaluateEgressGate(ctx, EgressGateInput{
			Path: "chat", TenantID: tenantID, ActorID: f.adminID, RequestID: "req-d-matrix-" + tc.sens,
			DatasetIDs: []string{dsUnclassified.ID}, TargetModel: externalTarget,
		})
		if dec.Allowed != tc.allowed {
			t.Fatalf("D external matrix %s want allowed=%v, got %+v", tc.sens, tc.allowed, dec)
		}
	}
}
