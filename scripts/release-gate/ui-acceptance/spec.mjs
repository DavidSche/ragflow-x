// Declarative L1 surface spec for every resource registered in App.tsx.
//
// Markers are read from the zh-CN UI on 4.151; API paths are the primary 200
// oracle each page must talk to. Keep this file in step with inventory.mjs:
// the runner fails offline if a resource has no spec entry.
export const RESOURCE_SPECS = {
  // ── 1. identity & platform ───────────────────────────────────────────────
  tenants: {
    domain: "identity-platform",
    list: {
      titles: ["工作区管理"],
      api: "/api/v1/tenants",
      countCheck: true,
      rowFields: ["name"],
    },
  },
  users: {
    domain: "identity-platform",
    list: {
      titles: ["用户管理"],
      api: "/api/v1/users",
      countCheck: true,
      rowFields: ["username", "email"],
      markers: ["角色"],
    },
    create: {
      fields: ["用户名"],
      noEnglishCreate: true,
    },
  },
  roles: {
    domain: "identity-platform",
    list: {
      titles: ["角色权限"],
      api: "/api/v1/roles",
      countCheck: true,
      rowFields: ["name"],
      markers: ["内置", "作用域"],
    },
  },
  teams: {
    domain: "identity-platform",
    list: {
      titles: ["团队管理"],
      api: "/api/v1/teams",
      emptyText: "暂无团队",
      markers: ["创建团队后，可添加成员并绑定项目。"],
    },
    show: { missingId: true, markers: ["团队管理", "暂无团队"] },
  },
  "api-keys": {
    domain: "identity-platform",
    list: {
      titles: ["API 密钥"],
      api: "/api/v1/keys",
      emptyText: "暂无数据",
    },
    create: {
      fields: ["密钥名称", "月度Token额度", "IP 白名单"],
      submitMarkers: ["保存", "创建", "生成"],
    },
  },
  audit: {
    domain: "identity-platform",
    list: {
      titles: ["审计日志"],
      api: "/api/v1/audit",
      countCheck: true,
      rowFields: ["action"],
      markers: ["操作者", "动作", "资源", "导出"],
    },
  },
  usage: {
    domain: "identity-platform",
    list: {
      titles: ["用量统计"],
      api: "/api/v1/usage",
      apiAlso: ["/api/v1/usage/details"],
      markers: ["输入 Token", "输出 Token", "请求数"],
    },
  },
  notifications: {
    domain: "identity-platform",
    list: {
      titles: ["通知"],
      api: "/api/v1/notifications",
      markers: ["通知订阅", "导出"],
    },
  },

  // ── 2. knowledge & data ──────────────────────────────────────────────────
  datasets: {
    domain: "knowledge-data",
    list: {
      titles: ["数据集"],
      api: "/api/v1/datasets",
      countCheck: true,
      rowFields: ["name"],
      markers: ["文档数"],
    },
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
    create: {
      fields: ["名称"],
      submitMarkers: ["保存", "取消"],
      noEnglishCreate: true,
    },
  },
  connectors: {
    domain: "knowledge-data",
    list: {
      titles: ["数据源连接器"],
      api: "/api/v1/connectors",
      emptyText: "暂无连接器",
    },
    show: {
      missingId: true,
      markers: ["数据源连接器"],
      redirectHash: "#/connectors",
      missingApi: "/api/v1/connectors/__ui_accept_missing__",
    },
  },
  tasks: {
    domain: "knowledge-data",
    list: {
      titles: ["任务中心"],
      api: "/api/v1/tasks",
      countCheck: true,
      rowFields: ["doc_name", "detail"],
      markers: ["类型", "状态", "文档", "进度", "详情"],
    },
  },
  "logical-documents": {
    domain: "knowledge-data",
    list: {
      // This resource deliberately has no list page; direct access must still
      // say something useful instead of rendering an empty shell.
      markers: ["逻辑文档", "知识更新中心"],
      noApi: true,
    },
    show: {
      fixture: "logicalDocument",
      markers: ["增量账本", "更新时间线", "发布", "引用影响"],
      requiredApis: [
        (fx) => `/api/v1/logical-documents/${fx.logicalDocumentId}/status`,
        (fx) => `/api/v1/logical-documents/${fx.logicalDocumentId}/versions`,
        (fx) => `/api/v1/logical-documents/${fx.logicalDocumentId}/citation-impact`,
      ],
    },
  },
  "knowledge-freshness": {
    domain: "knowledge-data",
    list: {
      titles: ["知识更新中心"],
      api: "/api/v1/knowledge-freshness/overview",
      markers: ["同步健康", "发布新鲜度", "内容有效性", "新鲜度承诺"],
    },
  },
  "knowledge-ops": {
    domain: "knowledge-data",
    list: {
      titles: ["知识运营看板"],
      api: "/api/v1/knowledge-ops",
      markers: ["总轮次", "活跃用户", "引用率", "满意度", "无答案率", "近 7 天"],
    },
  },

  // ── 3. apps & assistants ─────────────────────────────────────────────────
  chats: {
    domain: "apps-assistants",
    list: {
      titles: ["对话管理"],
      api: "/api/v1/chats",
      emptyText: "暂无数据",
      markers: ["当前没有任何记录"],
    },
    show: { missingId: true, markers: ["对话管理", "暂无数据"] },
  },
  "search-apps": {
    domain: "apps-assistants",
    list: {
      titles: ["检索应用"],
      api: "/api/v1/search-apps",
      emptyText: "暂无检索应用",
      markers: ["创建检索应用，为你的数据提供一个检索入口。"],
    },
    show: { missingId: true, markers: ["配置加载失败", "重试"], allowAllHttpErrors: true },
  },
  "scenario-templates": {
    domain: "apps-assistants",
    list: {
      titles: ["场景模板向导"],
      api: "/api/v1/scenario-template-catalog",
      markers: ["合同与合规", "企业知识问答", "选择场景"],
    },
  },
  "trial-runs": {
    domain: "apps-assistants",
    list: {
      titles: ["试跑记录"],
      api: "/api/v1/trial-runs",
      markers: ["还没有试跑记录", "试跑仅用于自查"],
    },
    show: { missingId: true, anyMarkers: ["not found", "找不到", "不存在"], allowAllHttpErrors: true },
  },
  "assistant-releases": {
    domain: "apps-assistants",
    list: {
      titles: ["助手发布治理"],
      api: "/api/v1/assistants",
      markers: ["Release 列表", "创建 Release"],
    },
  },
  memories: {
    domain: "apps-assistants",
    list: {
      markers: ["记忆配置", "语义记忆检索", "PII 豁免规则", "记忆上下文授权"],
      api: "/api/v1/memories",
    },
    show: { missingId: true, markers: ["记忆配置", "语义记忆检索"], allowAllHttpErrors: true },
  },
  agents: {
    domain: "apps-assistants",
    list: {
      titles: ["智能体"],
      api: "/api/v1/agents",
      emptyText: "暂无智能体",
    },
    show: { missingId: true, anyMarkers: ["这个智能体已不在引擎中", "找不到", "不存在"], allowAllHttpErrors: true },
  },
  projects: {
    domain: "apps-assistants",
    list: {
      titles: ["项目管理"],
      api: "/api/v1/projects",
      emptyText: "暂无项目",
      markers: ["创建项目后，可将数据集和团队绑定到项目中进行统一管理。"],
    },
    show: { missingId: true, markers: ["项目信息", "绑定数据集"], allowAllHttpErrors: true },
  },
  "conversation-center": {
    domain: "apps-assistants",
    list: {
      markers: ["跨应用会话", "可用目标应用"],
      api: "/api/v1/workbench/recent-sessions",
    },
  },

  // ── 4. governance & release ──────────────────────────────────────────────
  approvals: {
    domain: "governance-release",
    conditional: "approvalsEnabled",
    list: {
      titles: ["审批中心"],
      api: "/api/v1/approvals",
      countCheck: true,
      rowFields: ["request_no", "title"],
      emptyText: "暂无审批单",
      markers: ["待我审批", "我发起的", "全部"],
    },
    show: {
      missingId: true,
      markers: ["审批中心"],
      redirectHash: "#/approvals",
      missingApi: "/api/v1/approvals/__ui_accept_missing__",
    },
    create: {
      fields: ["对象类型", "动作", "审批对象", "标题", "申请原因", "申请载荷"],
      submitMarkers: ["提交审批"],
    },
  },
  "approval-policies": {
    domain: "governance-release",
    conditional: "approvalsEnabled",
    list: {
      titles: ["审批策略"],
      api: "/api/v1/approval-policies",
      countCheck: true,
      rowFields: ["object_type", "action"],
      emptyText: "暂无审批策略",
      markers: ["新建审批策略", "使用推荐策略"],
    },
  },
  "release-governance": {
    domain: "governance-release",
    list: {
      titles: ["发布治理"],
      api: "/api/v1/release-candidates",
      markers: ["候选版本", "评估运行", "证据 / 门禁", "质量问题"],
    },
  },
  "asset-governance": {
    domain: "governance-release",
    list: {
      titles: ["资产治理"],
      api: "/api/v1/scenario-template-assets",
      markers: ["提示词策略", "知识生命周期", "新建模板"],
    },
  },
  alerts: {
    domain: "governance-release",
    list: {
      titles: ["告警事件"],
      api: "/api/v1/alerts",
      countCheck: true,
      rowFields: ["title"],
      markers: ["未处理", "级别", "类型"],
    },
  },
  "alert-deliveries": {
    domain: "governance-release",
    list: {
      titles: ["告警投递"],
      api: "/api/v1/alerts/deliveries",
      emptyText: "暂无告警投递记录",
      markers: ["待处理", "已成功", "已失败"],
    },
  },

  // ── 5. reports & operations ──────────────────────────────────────────────
  "report-center": {
    domain: "reports-ops",
    list: {
      titles: ["报告中心"],
      api: "/api/v1/reports",
      markers: ["近 14 天质量趋势", "报告保留期"],
      emptyText: "还没有报告",
    },
  },

  // ── 6. system & integration ──────────────────────────────────────────────
  system: {
    domain: "system-integration",
    list: {
      titles: ["系统配置"],
      api: "/api/v1/system/config",
      markers: ["数据库配置", "RAGFlow 资源同步"],
    },
  },
  branding: {
    domain: "system-integration",
    list: {
      api: "/api/v1/branding/public",
      markers: ["系统名称", "Logo", "控制台（侧边栏）"],
    },
  },
  "model-providers": {
    domain: "system-integration",
    list: {
      titles: ["默认模型（平台级）", "模型提供商"],
      api: "/api/v1/model-providers",
      countCheck: true,
      rowFields: ["provider_name", "name"],
      markers: ["模型提供商"],
    },
    create: {
      fields: ["供应商名称"],
      submitMarkers: ["接入供应商"],
    },
  },
  "enterprise-connections": {
    domain: "system-integration",
    list: {
      titles: ["企业连接"],
      api: "/api/v1/enterprise-connections",
      emptyText: "暂无企业连接",
    },
  },
};

export const DOMAIN_ORDER = [
  "identity-platform",
  "knowledge-data",
  "apps-assistants",
  "governance-release",
  "reports-ops",
  "system-integration",
];

export const EXPECTED_CASE_IDS = [
  "auth.login",
  "auth.login-failure",
  "shell.sidebar",
  "shell.workbench-redirect",
  "dashboard.summary",
  "dashboard.usage",
  "dashboard.export",
  "states.error-injection",
  "states.empty-fixture",
  "role.viewer-visibility",
  "responsive.mobile",
  "regression.asset-governance.chat-wizard",
  "regression.dialog.scroll-baseline",
];
