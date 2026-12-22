// Domain 3: apps and assistants.
import { makeListCase, makeShowCase } from "../resource-cases.mjs";

export const cases = [
  makeListCase("chats", {
    domain: "apps-assistants",
    list: { titles: ["对话管理"], api: "/api/v1/chats", emptyText: "暂无数据", markers: ["当前没有任何记录"] },
  }),
  makeShowCase("chats", {
    domain: "apps-assistants",
    show: { missingId: true, markers: ["对话管理", "暂无数据"] },
  }),
  makeListCase("search-apps", {
    domain: "apps-assistants",
    list: {
      titles: ["检索应用"],
      api: "/api/v1/search-apps",
      emptyText: "暂无检索应用",
      markers: ["创建检索应用，为你的数据提供一个检索入口。"],
    },
  }),
  makeShowCase("search-apps", {
    domain: "apps-assistants",
    show: { missingId: true, markers: ["配置加载失败", "重试"], allowAllHttpErrors: true },
  }),
  makeListCase("scenario-templates", {
    domain: "apps-assistants",
    list: {
      titles: ["场景模板向导"],
      api: "/api/v1/scenario-template-catalog",
      markers: ["选择场景", "合同与合规", "客服 FAQ"],
    },
  }),
  makeListCase("trial-runs", {
    domain: "apps-assistants",
    list: {
      titles: ["试跑记录"],
      api: "/api/v1/trial-runs",
      markers: ["还没有试跑记录", "试跑仅用于自查"],
    },
  }),
  makeShowCase("trial-runs", {
    domain: "apps-assistants",
    show: { missingId: true, anyMarkers: ["not found", "找不到", "不存在"], allowAllHttpErrors: true },
  }),
  makeListCase("assistant-releases", {
    domain: "apps-assistants",
    list: {
      titles: ["助手发布治理"],
      api: "/api/v1/assistants",
      markers: ["Release 列表", "创建 Release"],
    },
  }),
  makeListCase("memories", {
    domain: "apps-assistants",
    list: {
      titles: ["记忆管理"],
      api: "/api/v1/memories",
      markers: ["个人记忆策略", "PII 豁免规则", "高危标签不可豁免："],
    },
  }),
  makeShowCase("memories", {
    domain: "apps-assistants",
    show: { missingId: true, markers: ["记忆配置", "语义记忆检索"], allowAllHttpErrors: true },
  }),
  makeListCase("agents", {
    domain: "apps-assistants",
    list: { titles: ["智能体"], api: "/api/v1/agents", emptyText: "暂无智能体" },
  }),
  makeShowCase("agents", {
    domain: "apps-assistants",
    show: { missingId: true, anyMarkers: ["这个智能体已不在引擎中", "找不到", "不存在"], allowAllHttpErrors: true },
  }),
  makeListCase("projects", {
    domain: "apps-assistants",
    list: {
      titles: ["项目管理"],
      api: "/api/v1/projects",
      emptyText: "暂无项目",
      markers: ["创建项目后，可将数据集和团队绑定到项目中进行统一管理。"],
    },
  }),
  makeShowCase("projects", {
    domain: "apps-assistants",
    show: { missingId: true, markers: ["项目信息", "绑定数据集"], allowAllHttpErrors: true },
  }),
  makeListCase("conversation-center", {
    domain: "apps-assistants",
    list: { markers: ["跨应用会话", "可用目标应用"], api: "/api/v1/workbench/recent-sessions" },
  }),
];
