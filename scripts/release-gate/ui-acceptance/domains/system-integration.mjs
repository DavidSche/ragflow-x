// Domain 5/6: reports, system configuration and integrations.
import { makeCreateCase, makeListCase } from "../resource-cases.mjs";

export const cases = [
  makeListCase("report-center", {
    domain: "reports-ops",
    list: {
      titles: ["报告中心"],
      api: "/api/v1/reports",
      markers: ["近 14 天质量趋势", "报告保留期"],
      emptyText: "还没有报告",
    },
  }),
  makeListCase("system", {
    domain: "system-integration",
    list: {
      titles: ["系统配置"],
      api: "/api/v1/system/config",
      markers: ["数据库配置", "RAGFlow 资源同步"],
    },
  }),
  makeListCase("branding", {
    domain: "system-integration",
    list: { api: "/api/v1/branding/public", markers: ["系统名称", "Logo", "控制台（侧边栏）"] },
  }),
  makeListCase("model-providers", {
    domain: "system-integration",
    list: {
      titles: ["默认模型（平台级）", "模型提供商"],
      api: "/api/v1/model-providers",
      countCheck: true,
      rowFields: ["provider_name", "name"],
      markers: ["模型提供商"],
    },
  }),
  makeCreateCase("model-providers", {
    domain: "system-integration",
    create: { fields: ["供应商名称"], submitMarkers: ["接入供应商"] },
  }),
  makeListCase("enterprise-connections", {
    domain: "system-integration",
    list: { titles: ["企业连接"], api: "/api/v1/enterprise-connections", emptyText: "暂无企业连接" },
  }),
];
