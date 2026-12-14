import { describe, expect, it } from "vitest";

import { RECOMMENDED_APPROVER_ROLE, recommendedPolicy } from "./recommended-policy";
import { APPROVAL_ACTIONS, APPROVAL_OBJECTS, parseJSONValue } from "./approval-ui";
import type { ApprovalPolicyStep } from "./approval-types";

// 这份模板的用途是「点一下就有东西可改」，所以它必须自己就能通过策略对话框的
// 校验（doc/412 G9）：对象类型与动作在允许集内、优先级与超时在范围内、至少一
// 步且每步都有名字与审批人、没有同名审批人。
describe("recommendedPolicy", () => {
  const policy = recommendedPolicy("知识库删除审批");

  it("targets a real object type and action", () => {
    expect(APPROVAL_OBJECTS).toContain(policy.object_type);
    expect(APPROVAL_ACTIONS).toContain(policy.action);
  });

  it("arrives enabled, otherwise saving it would gate nothing", () => {
    expect(policy.enabled).toBe(true);
  });

  it("keeps priority and expiry inside the ranges the dialog validates", () => {
    expect(policy.priority).toBeGreaterThanOrEqual(1);
    expect(policy.priority).toBeLessThanOrEqual(1000);
    expect(policy.expire_hours).toBeGreaterThanOrEqual(1);
    expect(policy.expire_hours).toBeLessThanOrEqual(8760);
  });

  it("carries no conditions, so it matches every request of that type and action", () => {
    // `{}` 是策略对话框自己的默认值（保存时会重写成 `{"all":[]}`），两者都表示
    // 「没有条件」——这里只钉住"确实是空的"，不钉 JSON 的具体写法。
    expect(parseJSONValue<{ all?: unknown[] }>(policy.conditions_json, {})).toEqual({});
  });

  it("has one step, named as given, approvable by one built-in role", () => {
    const steps = parseJSONValue<ApprovalPolicyStep[]>(policy.steps_json, []);
    expect(steps).toHaveLength(1);
    expect(steps[0].step_no).toBe(1);
    expect(steps[0].name).toBe("知识库删除审批");
    expect(steps[0].approver_type).toBe("role");
    expect(steps[0].approver_value).toBe(RECOMMENDED_APPROVER_ROLE);
    expect(steps[0].approval_mode).toBe("any");
    expect(steps[0].required_approvals).toBe(1);
    expect(steps[0].expire_hours).toBeGreaterThanOrEqual(1);
  });

  it("uses a role rather than a user, so the same template works in another tenant", () => {
    const steps = parseJSONValue<ApprovalPolicyStep[]>(policy.steps_json, []);
    expect(steps.every((step) => step.approver_type === "role")).toBe(true);
  });

  it("only fixes the step name, leaving the caller's text untouched", () => {
    const english = recommendedPolicy("Dataset deletion");
    const steps = parseJSONValue<ApprovalPolicyStep[]>(english.steps_json, []);
    expect(steps[0].name).toBe("Dataset deletion");
  });
});
