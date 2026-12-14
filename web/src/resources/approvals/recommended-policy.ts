import type { ApprovalPolicyRecord, ApprovalPolicyStep } from "./approval-types";

// doc/412 G9 — 审批是按租户策略 opt-in 的：没有一条「启用」的策略命中时，删除、
// 发布这类动作直接放行。这话在 README 与产品口径里都写着，但策略页当时只给一张
// 空表加一个「新建」按钮——一个空页面读起来像「还没配好」，不像「现在什么都不拦」。
// 于是补一句明说，并给一份能直接改的起点：这里就是那份起点。
//
// 模板刻意只覆盖最常被问到的一格（知识库删除），审批人用内建的 `tenant_admin`
// 角色而不是某个具体账号——后者换个环境就不存在了。`enabled: true` 是有意的：
// 用户点的是「使用推荐策略」，存下一条不生效的策略只会让人以为门已经装上。

/** 内建角色名，`tenant_admin` 在每个租户都存在；用角色而非账号，模板才可移植。 */
export const RECOMMENDED_APPROVER_ROLE = "tenant_admin";

/**
 * 一份可保存的推荐策略。`stepName` 由调用方传入（界面文案需要翻译，模板本身不
 * 持有中文或英文字面量）。
 */
export const recommendedPolicy = (stepName: string): ApprovalPolicyRecord => {
  const step: ApprovalPolicyStep = {
    step_no: 1,
    name: stepName,
    approver_type: "role",
    approver_value: RECOMMENDED_APPROVER_ROLE,
    approval_mode: "any",
    required_approvals: 1,
    expire_hours: 72,
  };
  return {
    object_type: "dataset",
    action: "delete",
    enabled: true,
    priority: 100,
    conditions_json: "{}",
    steps_json: JSON.stringify([step]),
    expire_hours: 72,
  };
};
