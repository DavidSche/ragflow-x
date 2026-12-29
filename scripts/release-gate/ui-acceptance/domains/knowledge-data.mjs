// Domain 2: knowledge and data surfaces.
import { makeCreateCase, makeListCase, makeShowCase } from "../resource-cases.mjs";

export const cases = [
  makeListCase("datasets", {
    domain: "knowledge-data",
    list: { titles: ["数据集"], api: "/api/v1/datasets", countCheck: true, rowFields: ["name"], markers: ["文档数"] },
  }),
  makeShowCase("datasets", {
    domain: "knowledge-data",
    show: {
      fixture: "dataset",
      markers: ["数据集配置", "检索测试", "知识图谱", "知识编译治理"],
      forbidMarkers: ["加载失败", "无法加载来源治理数据", "无法加载逻辑文档"],
      requiredApis: [
        (fx) => `/api/v1/datasets/${fx.datasetId}`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/publish-queue`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/publish-attempts`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/change-events`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/freshness`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/freshness/sources`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/incremental/removed`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/source-identities`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/parse-quality-reports`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/acl-projections`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/compilation/runs`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/artifacts`,
        (fx) => `/api/v1/datasets/${fx.datasetId}/graph`,
      ],
    },
  }),
  makeCreateCase("datasets", {
    domain: "knowledge-data",
    create: { fields: ["名称"], submitMarkers: ["保存"], noEnglishCreate: true },
  }),
  makeListCase("connectors", {
    domain: "knowledge-data",
    list: { titles: ["数据源连接器"], api: "/api/v1/connectors", emptyText: "暂无连接器" },
  }),
  makeShowCase("connectors", {
    domain: "knowledge-data",
    show: {
      missingId: true,
      markers: ["数据源连接器"],
      redirectHash: "#/connectors",
      missingApi: "/api/v1/connectors/__ui_accept_missing__",
    },
  }),
  makeListCase("tasks", {
    domain: "knowledge-data",
    list: {
      titles: ["任务中心"],
      api: "/api/v1/tasks",
      countCheck: true,
      rowFields: ["doc_name", "detail"],
      markers: ["类型", "状态", "文档", "进度", "详情"],
    },
  }),
  makeListCase("logical-documents", {
    domain: "knowledge-data",
    list: { titles: ["逻辑文档"], markers: ["逻辑文档", "知识更新中心"], noApi: true },
  }),
  makeShowCase("logical-documents", {
    domain: "knowledge-data",
    show: {
      fixture: "logicalDocument",
      markers: ["增量账本", "更新时间线", "发布", "引用影响"],
      requiredApis: [
        (fx) => `/api/v1/logical-documents/${fx.logicalDocumentId}/status`,
        (fx) => `/api/v1/logical-documents/${fx.logicalDocumentId}/versions`,
        (fx) => `/api/v1/logical-documents/${fx.logicalDocumentId}/citation-impact`,
      ],
    },
  }),
  makeListCase("knowledge-freshness", {
    domain: "knowledge-data",
    list: {
      titles: ["知识更新中心"],
      api: "/api/v1/knowledge-freshness/overview",
      markers: ["同步健康", "发布新鲜度", "内容有效性", "新鲜度承诺"],
    },
  }),
  makeListCase("knowledge-ops", {
    domain: "knowledge-data",
    list: {
      titles: ["知识运营看板"],
      api: "/api/v1/knowledge-ops",
      markers: ["总轮次", "活跃用户", "引用率", "满意度", "无答案率", "近 7 天"],
    },
  }),
];
