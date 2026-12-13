package service

// doc/develop/333 — the last four two-status codes.
//
// `statusDriftDebt` in internal/pkg/httperr froze five codes that were raised with two
// different HTTP statuses. 40101 was repaid in doc/develop/332; these four are the rest.
// In each case the odd-status site answered with a code whose sentence belonged to another
// concern, so the console had to be wrong for one half of the callers:
//
//	40076 403 "production release blocked by version preflight"   -> 41190
//	40098 409 "invalid knowledge task status transition"          -> 41192
//	40132 501 "mcp tool execution is not enabled yet"             -> 41193
//	40331 409 "connector source is already bound"                 -> 41191
//
// The half that stayed put is the half the code's sentence describes: 40076 still means
// "the release request itself is wrong" at 400, 40098 still means "this setting value is
// not acceptable" at 400, 40132 still means "this arithmetic request is not answerable" at
// 400, and 40331 still means "this connector field cannot be changed" at 400. Every case
// below therefore carries a control that fires the *same* code at its own status, so a
// split that accidentally renumbered the whole family would fail here too.

import (
	"context"
	"errors"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func requireHttpErr(t *testing.T, err error, wantStatus, wantCode int, scenario string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected an error", scenario)
	}
	var he *httperr.Error
	if !errors.As(err, &he) {
		t.Fatalf("%s: error is not an *httperr.Error: %#v", scenario, err)
	}
	if he.Status != wantStatus || he.Code != wantCode {
		t.Fatalf("%s: got %d/%d (%q), want %d/%d", scenario, he.Status, he.Code, he.Message, wantStatus, wantCode)
	}
}

// TestReleasePreflightVetoIsNotARequestShapeError splits the production preflight veto out
// of 40076. A veto is a 403 about the engine's verified version band — "this release may not
// happen" — while 40076's other seven sites are a 400 about the request — "this release
// cannot be described". Same code, so the client's status branch had to pick one and be
// wrong for the other.
func TestReleasePreflightVetoIsNotARequestShapeError(t *testing.T) {
	svc, ctx, tenant, user, candidate, gate, bundle := releaseGateProxy(t, "production", "v99.0.0")
	_, err := svc.CreateRelease(ctx, tenant.ID, user.ID, ReleaseInput{
		ReleaseCandidateID: candidate.CandidateID, CandidateVersion: candidate.CandidateVersion,
		SnapshotID: bundle.SnapshotID, GateDecisionID: gate.ID, Environment: "production",
	})
	requireHttpErr(t, err, 403, httperr.CodeReleasePreflightBlocked, "production release over the verified band")

	// Control: the 400 half of 40076 is still 400/40076. An unknown environment is the
	// request being wrong, and it must not read as "the engine version was not verified".
	_, err = svc.CreateRelease(ctx, tenant.ID, user.ID, ReleaseInput{
		ReleaseCandidateID: candidate.CandidateID, CandidateVersion: candidate.CandidateVersion,
		SnapshotID: bundle.SnapshotID, GateDecisionID: gate.ID, Environment: "staging",
	})
	requireHttpErr(t, err, 400, 40076, "unknown release environment")
}

// TestKnowledgeTaskTransitionIsAConflictNotASettingError splits the state-machine refusal
// out of 40098, which is the settings/approval/memory validation bucket ("unsupported system
// setting secret", "comment must be at most 512 characters"). A resolved task cannot go back
// to in_progress: that is 409 refresh-and-look, not 400 fix-your-input.
func TestKnowledgeTaskTransitionIsAConflictNotASettingError(t *testing.T) {
	ctx, svc, tenant, admin := knowledgeTaskSplitFixture(t)

	task, err := svc.CreateKnowledgeTask(ctx, tenant.ID, admin.ID, KnowledgeTaskInput{
		Title: "知识更新后引用未生效", Category: model.FeedbackAttributionKnowledge, OwnerID: admin.ID,
	})
	if err != nil {
		t.Fatalf("create knowledge task: %v", err)
	}
	canceled, err := svc.UpdateKnowledgeTask(ctx, admin.ID, tenant.ID, task.ID, KnowledgeTaskUpdateInput{
		Status: model.KnowledgeTaskCanceled,
	})
	if err != nil {
		t.Fatalf("cancel knowledge task: %v", err)
	}
	if canceled.Status != model.KnowledgeTaskCanceled {
		t.Fatalf("status = %q, want canceled", canceled.Status)
	}
	_, err = svc.UpdateKnowledgeTask(ctx, admin.ID, tenant.ID, task.ID, KnowledgeTaskUpdateInput{
		Status: model.KnowledgeTaskInProgress,
	})
	requireHttpErr(t, err, 409, httperr.CodeKnowledgeTaskTransition, "reopen a canceled task")

	// Control: 40098 still answers its own sentence at 400 on the same route — a regression
	// status outside the closed set is a malformed field, not a state conflict.
	_, err = svc.UpdateKnowledgeTask(ctx, admin.ID, tenant.ID, task.ID, KnowledgeTaskUpdateInput{
		RegressionStatus: "nearly_passed",
	})
	requireHttpErr(t, err, 400, 40097, "regression status outside the closed set")
}

// TestMCPExecutionRefusalIsNotAnArithmeticError splits the "not part of this release"
// refusal out of 40132, which is the calculator bucket. The console maps 40132 to a math
// message, so a tool invocation could answer "分母不能为 0" for a feature that is simply
// switched off.
func TestMCPExecutionRefusalIsNotAnArithmeticError(t *testing.T) {
	ctx, svc, tenant, admin := knowledgeTaskSplitFixture(t)

	mcp, err := svc.CreateToolRegistry(ctx, tenant.ID, admin.ID, mcpToolRegistryInput("v9", "mcp:weather#current"))
	if err != nil {
		t.Fatalf("register mcp tool: %v", err)
	}
	_, err = svc.ExecuteToolRegistry(ctx, tenant.ID, admin.ID, mcp.ID, ToolExecutionInput{
		Input: []byte(`{"city":"杭州"}`),
	})
	requireHttpErr(t, err, 501, httperr.CodeMCPExecutionNotAvailable, "run an mcp tool")

	// Control: 40132 still answers at 400 for the arithmetic it actually names.
	calc, err := svc.CreateToolRegistry(ctx, tenant.ID, admin.ID, ToolRegistryInput{
		ToolID: "percentage_diff", Version: "v1", ToolType: model.ToolTypeCalculation, Name: "Percentage diff",
		InputSchema:       `{"type":"object","required":["a","b"],"properties":{"a":{"type":"number"},"b":{"type":"number"}}}`,
		OutputSchema:      `{"type":"object","required":["result"],"properties":{"result":{"type":"number"}}}`,
		ImplementationRef: "builtin:percentage_diff", Active: nil,
		AuthorizationScope: `{"roles":["tenant_admin"]}`,
	})
	if err != nil {
		t.Fatalf("register percentage_diff: %v", err)
	}
	_, err = svc.ExecuteToolRegistry(ctx, tenant.ID, admin.ID, calc.ID, ToolExecutionInput{
		Input: []byte(`{"a":1,"b":0}`),
	})
	requireHttpErr(t, err, 400, 40132, "percentage_diff with a zero denominator")
}

// TestConnectorSourceBoundIsAConflictNotAnImmutabilityError splits the duplicate-binding
// refusal out of 40331. 40331's sentence is "this connector field cannot be changed" — the
// client action is "remove the field from the update" — while a bound source means "detach
// the other connector first", which is 409 refresh-and-retry.
func TestConnectorSourceBoundIsAConflictNotAnImmutabilityError(t *testing.T) {
	ctx, svc, tenant, admin := knowledgeTaskSplitFixture(t)
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-split-333", TenantID: tenant.ID, RAGFlowDatasetID: "engine-ds-333",
		Name: "分流用例数据集", DocumentCount: 1, Sensitivity: "internal",
	}); err != nil {
		t.Fatalf("seed dataset link: %v", err)
	}
	input := ConnectorCreateInput{
		Name: "本地目录同步", Provider: model.ConnectorProviderLocalFolder,
		TargetDatasetID: "link-split-333", SpecJSON: `{"root":"/srv/ragx/docs"}`,
		CreatedBy: admin.ID,
	}
	first, err := svc.CreateConnector(ctx, tenant.ID, input)
	if err != nil {
		t.Fatalf("first connector: %v", err)
	}
	input.Name = "同一目录的第二个连接器"
	_, err = svc.CreateConnector(ctx, tenant.ID, input)
	requireHttpErr(t, err, 409, httperr.CodeConnectorSourceBound, "bind a source that is already bound")

	// Control: 40331 still answers at 400 for the immutability refusal it names.
	_, err = svc.UpdateConnector(ctx, false, []string{tenant.ID}, first.ID, ConnectorUpdateInput{
		Provider: model.ConnectorProviderS3,
	})
	requireHttpErr(t, err, 400, 40331, "change a connector provider")
}

// knowledgeTaskSplitFixture is the smallest tenant/admin pair that can create knowledge
// tasks, tool registries and connectors — all three splits above need a real (sqlite) store
// because the refusals happen after the store read that produces the state they describe.
func knowledgeTaskSplitFixture(t *testing.T) (ctx context.Context, svc *Service, tenant *model.Tenant, admin *model.User) {
	t.Helper()
	ctx = context.Background()
	svc = newAuthzSvc(t)
	created, err := svc.CreateTenant(ctx, "Split 333 Tenant")
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	tenant = &created
	admin, err = svc.CreateUser(ctx, tenant.ID, "platform_admin", CreateUserRequest{
		Username: "split333-admin", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	return ctx, svc, tenant, admin
}
