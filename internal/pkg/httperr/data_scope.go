package httperr

// The DataScope authorization block (41300-41399), opened by doc/develop/450.
//
// DataScope is a second authorization layer over data visibility/use. Its
// refusals are not RBAC denials: an operator must be able to tell "your role
// cannot do this" from "the policy state is missing, stale, unapproved or
// unprovable". That difference is why the block has its own registry table and
// its own band instead of tailing 41100-41199.
//
// Adding a code here:
//  1. prove it has a call site outside this package (codes_producer_test.go scans
//     this registry too);
//  2. add the Chinese sentence to web/src/lib/errors.ts and pin it in errors.test.ts;
//  3. keep the number inside the documented grouping:
//     41300-41309  state / grant / lifecycle conflicts
//     41310-41319  approval, exception and evidence refusals
const (
	DataScopeBlockMin = 41300
	DataScopeBlockMax = 41399

	// State / grant / lifecycle conflicts (41300-41309).
	CodeDataScopeStateMissing  = 41301
	CodeDataScopePolicyStale   = 41302
	CodeDataScopeGrantConflict = 41303
	CodeDataScopeGrantExpired  = 41304

	// Approval, exception and evidence refusals (41310-41319).
	CodeDataScopeApprovalRequired         = 41310
	CodeDataScopeEmergencyExceptionDenied = 41311
	CodeDataScopePassthroughIneligible    = 41312
	CodeDataScopeExceptionScopeMismatch   = 41313
	CodeDataScopeEvidenceUnverifiable     = 41314
	CodeDataScopeExplanationForbidden     = 41315
	CodeDataScopeAccessDenied             = 41316
)

// DataScopeDeclared is the DataScope band's closed registry.
var DataScopeDeclared = []Declaration{
	{CodeDataScopeStateMissing, "data_scope_state_missing", "租户数据范围授权状态尚未初始化，按默认拒绝处理；请由治理管理员完成显式激活"},
	{CodeDataScopePolicyStale, "data_scope_policy_stale", "数据范围授权版本已变化，请重新读取最新策略后再提交"},
	{CodeDataScopeGrantConflict, "data_scope_grant_conflict", "同一数据范围授权键已存在且元数据不同，不能覆盖；请撤销后重新申请审批"},
	{CodeDataScopeGrantExpired, "data_scope_grant_expired", "该数据范围授权已到期，需重新申请并审批，不能按幂等重放续期"},
	{CodeDataScopeApprovalRequired, "data_scope_approval_required", "该数据范围扩权或例外必须取得已通过的共享审批，审批缺失或不可用时默认拒绝"},
	{CodeDataScopeEmergencyExceptionDenied, "data_scope_emergency_exception_denied", "紧急例外不能覆盖显式 deny，或当前范围与审批不一致"},
	{CodeDataScopePassthroughIneligible, "data_scope_passthrough_ineligible", "来源不具备可证明的数据集级透传资格，按默认拒绝处理"},
	{CodeDataScopeExceptionScopeMismatch, "data_scope_exception_scope_mismatch", "审批对象与例外类型不匹配：透传例外与紧急例外不可互相替代"},
	{CodeDataScopeEvidenceUnverifiable, "data_scope_evidence_unverifiable", "历史会话来源或助手关联关系已无法核实，拒绝继续使用该上下文"},
	{CodeDataScopeExplanationForbidden, "data_scope_explanation_forbidden", "无权查询授权解释；普通用户仅返回不泄露对象存在性的通用拒绝"},
	{CodeDataScopeAccessDenied, "data_scope_access_denied", "当前数据范围策略未授予该对象访问权，按默认拒绝处理"},
}
