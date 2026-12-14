# RAGFlow-X

> 面向私有数据中心的企业级 RAGFlow 控制面与网关。RAGFlow 仍是唯一的执行面与数据面——只通过官方
> `/api/v1` HTTP API 集成，不 Fork、不旁路。RAGFlow-X 是唯一的业务操作入口：知识库、解析、切片治理、
> 检索调优、对话、智能体、报告、审批与审计都在 RAGFlow-X 界面完成；RAGFlow 原生界面只保留给引擎管理员
> （维护引擎侧的服务账户 / API Key，以及 HTTP API 未覆盖的少量引擎级调整）。

[English](./README.md) | [简体中文](./README.zh-CN.md)

[![license](https://img.shields.io/badge/license-GPL--3.0-blue.svg)](./LICENSE)
[![version](https://img.shields.io/badge/version-v0.7.6-green.svg)](./CHANGELOG.md)
[![Discord](https://img.shields.io/badge/Discord-社区讨论-blueviolet?logo=discord&logoColor=white)](https://discord.gg/fnc8Ds9nj)
![backend](https://img.shields.io/badge/backend-Go%20%2B%20Gin-informational.svg)
![frontend](https://img.shields.io/badge/frontend-React%20%2B%20shadcn--admin--kit-blueviolet.svg)

RAGFlow-X 面向私有数据中心和企业真实生产环境。「不 Fork」是数据面架构决策，不是功能范围声明：
RAGFlow 始终是唯一的执行面（解析、切片、检索、模型推理、workflow 执行），只通过官方 HTTP API 访问。
而在业务层则相反——RAGFlow-X 是单一操作入口（Single Pane of Glass）。业务用户、知识运营与管理员的
日常工作都在同一个界面完成；在这个统一操作面之上，RAGFlow-X 补齐多租户治理、RBAC/ABAC、OpenAI 兼容
网关、审计合规、审批、用量与配额、可观测性、告警、全生命周期知识运营、场景模板、报告和统一对话体验。

## 核心能力

### 知识问答

- **一个对话中心，四种助手。** 对话、检索、智能体、报告共用一个工作面：标签驱动 + URL 驱动
  （`?kind=chat|search|agent|report`），带斜杠命令、跨会话索引、引用查看器，以及解释「为什么选了这个
  助手」的路由决策卡。
- **指得到的引用。** 引用携带 `ref_index` 与精确定位；对话中心按完成时刻的快照再水合引用，因此即使
  上游引擎不再回显 `references`，文档内定位依然成立。
- **记录而不是改写可答性。** 每轮对话在引擎答案旁边写下结构化声明（是否可答 / 置信度 / 依据来源 /
  拒答理由）；引擎原文只被注释，不被修改。
- **检索应用绑定的防呆。** `dataset_ids` 支持 `link_id` / `link_name` / `engine_id` 三种解析并校验
  归属，给近邻知识库建议而不是抛引擎原文，错误契约即文档（`40092` / `40093` / `40095`）。
- **问答质量看板。** 查询量、空结果率、无引用答案率、追问率四个代理指标，率一律在服务端由计数导出并
  印 `n/m`；看板明确写着它是代理指标——「追问变少」也可能是用户放弃了。
- **引用抽样审计。** 每周对带引用的聊天回合抽样重读（默认 50 条 / 周、每条最多 8 条引用），先机械比对
  原文，配置了模型额度才叠一层语义判定；`skipped` 从不计入 `passed`。

### 知识加工 —— 接入、解析、发布

- **六类源、一本增量账本。** `local_folder`、`s3`（含 MinIO）、`webdav`、`mysql`、`postgresql`、
  `rest_json`。手动与定时同步互斥不叠加（`409` / `40336`）；游标与变更事件在同一个事务里提交，因此
  崩一次不会静默漏掉一条变化；连续五次失败进死信队列，由人填写理由后重投（`46002`），工作区级视图直接
  回答「哪个数据集在等人」。
- **带护栏的批量操作。** 删除超过某源 20 % 或超过 100 个对象必须显式确认（`409` / `41173`）；单对象上限
  25 MiB；单个数据集最多 100 张表（`40344`）。
- **文档生命周期。** 逻辑文档 → 文档版本（6 状态、9 段阶段机）→ 发布队列 → 版本 diff；文档级治理把
  密级、权威值与权限投影到每一个版本上。
- **知识编译。** Profile → Readiness → Run → dispatch → artifact 绑定 → compiled-first 检索，带改进门与
  单轮恢复。在 `≥ 1.0.0` 的引擎上只有 `wiki` 产物可读，因此其他 kind 在触发入口就被拒
  （`422` / `42261`），不产出永远列不出来的东西。
- **场景模板。** 9 个内置模板，每个都是 v3 pack，可以声明多种应用形态（对话 / 检索 / 智能体），智能体
  形态各带一份可编辑画布。四步向导、按数据集回答 `satisfied / repairable / probe_limited / blocked` 的
  能力体检，以及预选数据集直达报告工作区的报告入口。
- **报告。** 五阶段工作区（模板 → 配置 → 确认大纲 → 生成 → 发布）走 SSE，带断言面板、五种导出格式
  （`markdown` / `docx` / `pdf` / `html` / `xlsx`），以及管理修订、读者、排程、共享、保留与预算追加的
  报告中心。

### 知识治理

- **RBAC + ABAC。** 6 个内置角色、63 个资源、18 个动作、458 条授权；自定义角色通过 `parent_id` 继承；
  求值侧强制「写蕴含读」；未登记进规则表的受保护路由一律默认拒绝。
- **审计链。** 27 列审计行 + sha256 哈希链 + 外部锚，配套校验 / 修复 / CSV 导出端点；导出做过表格公式
  注入净化。
- **审批。** 16 类对象 × 17 个动作，跨租户写需要审批能力。审批是**两级 opt-in** 的：平台级
  `RGX_APPROVAL_ENABLED` 默认关（关着时审批菜单整个不出现），租户级策略也要各自启用并命中；没有配置策略时
  提交直接放行——产品就这么写，而不是声称有一道全量关卡。策略页在表上方明说这件事，并给一份可直接保存的推荐策略。
- **门禁与新鲜度。** 12 条文档级发布门禁与 11 条发布 / 编译门禁。新鲜度是三个互不合并的维度——同步健康、
  发布新鲜度、正文有效期——各自回答六种状态之一，没有合并分数：「连接器死了」和「文档旧了」的处置完全
  相反。缺数据答 `unknown`；任一端未观测时滞后是 `null` 而不是 `0`。
- **数据保留。** 审计保留天数可配；连接器运行记录保留 90 天；删除墓碑观察 7 天后清除。

### 平台

- **企业网关。** 三条路由（`/v1/chat/completions`、`/v1/search-apps/:id/completions`、
  `/v1/agents/:id/completions`），带 API Key 认证、RBAC、IP 白名单、幂等账本、配额预扣、计量、审计与
  27 个分类错误码，以及 `429` 处理与降级时的 `X-RGX-Degraded` 头。限流是滑动窗口（内存或 Redis ZSET），
  按 API Key 计，默认 120 次 / 分钟。
- **可观测。** 带 `request_id` 的结构化 JSON 日志、`ragflow_x_*` Prometheus 指标、50 条告警规则、
  受 token / CIDR 守卫的 `/metrics`，以及依赖不健康时返回 `503` 的 `/readyz`。
- **界面。** 六套内置主题 + 跟随系统；中英双语，键集等价有测试盯着；768 px 移动断点、抽屉式导航与 44 px
  触摸目标；PWA 外壳断网可打开，而 `/api/` 与 `/v1/` 明确不进 service worker。
- **部署形态。** 单进程：网关、控制面、增强服务与进程内 worker。多副本在形状上支持，但要先满足限流、
  幂等账本与 worker 租约的前置条件——不提供 Helm chart。

## 可以逐个核对的数字

每一项都能在代码里算出来；两个 API 面故意分开写：

| 指标 | 数值 | 位置 |
|---|---|---|
| 产品自身 REST 面 | **489 path / 671 operation** | `internal/docs/swagger.json` |
| 引擎上游登记端点 | **100**（58 documented + 42 internal） | `internal/provider/ragflow/endpoint_registry.go` |
| 引擎上游 Client 方法 | **114** | `internal/provider/ragflow/ragflow.go` |
| 内置角色 / 资源 / 动作 / 授权行 | **6 / 63 / 18 / 458** | `internal/db/migrate.go` `BuiltinPermissionMatrix()` |
| 内置场景模板 | **9** | `internal/service/scenario_template_seed.go` |
| 连接器源类型 | **6** | `internal/provider/connector/interface.go` |
| 网关路由 / 分类错误码 | **3 / 27** | `internal/router/router.go`、`internal/gateway/contract/contract.go` |
| 文档门禁 / 发布编译门禁 | **12 / 11** | `internal/model/document_gate.go`、`internal/model/release_governance.go` |
| 界面主题 / 语言 | **6 + 跟随系统 / 2** | `web/src/index.css`、`web/src/i18n/{zh,en}.ts` |
| Schema 迁移 | **v211** | `internal/db/migrate.go` `LatestMigrationVersion()` |
| 抬钉的引擎基线 | **RAGFlow v1.1.0** | `internal/provider/ragflow/version.go` |

## v0.7.x 更新要点

完整清单见 [CHANGELOG.md](./CHANGELOG.md)；下面是改变了产品使用方式的几条：

- **证据要说出自己的分母（v0.7.0）。** 报告可信度从一个支持度比例，改成可判定分母下的四条率
  （支持 / 部分支持 / 不支持 / 无法判定），每条印 `n/m`，逐条断言的评估行只追加不改写。模型调用失败记为
  降级运行，绝不当成「判定为不支持」。
- **四本账每天自己对一遍（v0.7.0）。** 幂等、计量、成本、配额互相核对上一个已结束的 UTC 日，产出七类
  具体分歧；`checked == 0` 时 `findings == 0` 不算健康日。
- **API Key 可以不停服轮换（v0.7.0）。** `POST /api/v1/api-keys/:id/rotate` 一条语句写完后继指针、过期
  与全部约束；轮换本身是一个审批动作。
- **变更事件有了消费者（v0.7.0）。** 带租约、以 `claimed_at` 作终态栅栏的 worker 负责发布；死信是「等人
  的状态」，不是墓碑。
- **发版门禁变成文件事实（v0.7.0）。** `scripts/release-gate.sh` 按 static / build / live 三层跑；pre-push
  钩子会拒绝「报告不属于这个 commit、版本不符、超过 72 小时、`built != served`」的 `v*` tag。
- **移动端与网关修复（v0.7.3）。** 列表页是卡片而不是横向拖动的表，对话侧栏是抽屉；被拒绝的请求不再花掉
  配额、也不再被重放成「答复」；某类应用不能执行时，界面先说话。
- **离线外壳与诚实的翻页（v0.7.4）。** 会话中心把游标存下来，「加载更多」真的存在；service worker 只
  预缓存构建外壳（带 hash 的资源忽略 `Vary`）；tag 会写明自己属于哪一次门禁运行。

## 引擎兼容矩阵

| RAGFlow 引擎 | 状态 | 说明 |
|---|---|---|
| `0.27.x` | 降级带 | 历史基线；支持 `page_index` 编译产物 |
| `1.0.0` | **已验证**（2026-11-10） | 抬钉 + live drill 全量重跑；只有 `wiki` 编译产物可读 |
| `1.1.0` | **已验证**（2026-12-13） | 抬起已验证带：100 条端点与 9 条能力矩阵重读，`--full` 在 `RGX_ALLOW_*` 全开下全绿。OSS 词汇外的编译 kind（`timeline` 是 EE-only）在建 run 之前就拒 |
| `> 1.1.0` | `verification_required` | fail-closed：发版与能力使用都需重跑 live 契约集后才能重新抬钉 |
| 不可解析 / 不可达 | `blocked` | 发版 fail-closed；运行期降级到最近已验证带 |

2026-12-12 在 `1.1.0` 引擎上做了一轮现场演练（智能体画布、数据集、检索全链路），也说明了为什么不能靠
冒烟就抬钉：通过 API 建出来的画布，注册的 `canvas_type` 与引擎自带智能体不同，因此智能体列表在 1.0.x
与 1.1.x 上行为不一样。抬钉本身在 2026-12-13 完成——那次是全量 drill 在 `1.1.0` 上跑绿之后才动的。

复验流程：`./scripts/upstream-verify.sh --full`（provider 缝契约测试 + 串行 `service` E2E 套件，按
`RGX_ALLOW_*` 显式开启），跑完留档证据。面向运维的升级检查表（含五类已验证的上游行为：建库
`embedding_model`、对话端点迁移、仅 `wiki` 产物、`compilation_template_group` 行、`pipeline_version_id`
绑定）见[运维 Runbook](./doc/user/zh-CN/operations-runbook-and-failure-drill-sop.md)。

### v1.1.0 仍未修复的上游缺陷

以下是在已验证 `1.1.0` 带上实测、**上游仍未修复**的缺陷与未公告的契约变化。本产品不静默降级：每条都由
明确行为吸收，或在入口 fail-closed 拒绝。运行期可自查 `GET /api/v1/system/capabilities` 的
`version_issues` / `version_issues_summary`。

| 上游缺陷 | 不做兜底的后果 | RAGFlow-X 处置 |
|---|---|---|
| 结构化编译产物没有读取面：`GET /datasets/{id}/artifacts` 固定 `type_kwd=wiki_page`，检索只回 `compile_kwd=wiki`，而 Compiler 仍在写 `page_index` / `timeline` / `knowledge_graph` 行 | 跑成功也永远列不出、绑不上、引不到 | 声明式「引擎版本 → 产物 kind」映射；非 `wiki` 在触发入口即拒（`422` / `42261`，「改用 kind `wiki`」） |
| 上游 web bundle 的 `POST /auth/login` 发送 `RSA(base64(密码))`，后端解密的是 `RSA(明文)` → **浏览器登录恒 `109`** | 引擎自带 Web UI 无法登录 | RAGFlow-X 不代理该页面：业务登录走 RAGFlow-X，引擎侧用 API Key |
| 建库必须显式给 `embedding_model`，不给则引擎回落到字面量 `"0"`，解析报 `500 model configuration unavailable` | 新库首次解析必失败 | 平台侧解析租户默认 embedding 模型（`ListDefaultModels` → `ListModels`，5 分钟 TTL）并恒定下发 |
| `GET /agents` 把 `type=compilation_template_group` 行混进 `data.canvas`，**且计入 `total`** | 影子同步把模板组当可运行智能体导入；对其调 `GET /agents/{id}/versions` 返回 `103` | `ListAgents` 按 `type` 过滤（无 `type` 的旧引擎行保留），`total` 扣减被过滤条数 |
| 文档改绑到另一画布时，不给该画布已发布版本就报 `102 pipeline version does not exist / does not belong to canvas X` | Pipeline 库重建绑、parse-only 演练直接断 | 先 `POST /agents/{id}/publish` 发布版本再带 `pipeline_version_id` 下发；旧引擎忽略该字段 |
| [#21095](https://github.com/infiniflow/ragflow/issues/21095)：检索 `_source` 投影丢 `source_doc_ids`（社区修复 PR [#21106](https://github.com/infiniflow/ragflow/pull/21106) 仍无人评审） | 引用 → 切片映射在回读时丢失 | 答案落库时持久化 `ref_index` / `positions`，引用从完成态快照复核 |
| [#21097](https://github.com/infiniflow/ragflow/issues/21097)：`ResponseHeaderTimeout`（20 分钟）与流式超时（60 秒）硬编码；上游 `main` 已由 [#21434](https://github.com/infiniflow/ragflow/pull/21434) 合入，但**尚未进任何 release tag** | 长编译与慢模型撞上游超时且无开关 | 长任务由 RAGFlow-X 调度器带显式 deadline 驱动，并带单轮恢复 |
| 图检索、Memory `team-me` 权限模型、智能体 `sandbox`/`skills` 面在不同 1.0.x 构建间与文档不一致 | 补丁版本之间行为会漂移 | 版本缺陷台账记为 `untested`：只在 dry run 中触达，未在未验证带上作为发版门禁 |

## 快速开始

### 直接运行发布包（推荐，自带前端）

每个发布二进制都把前端构建产物嵌进去了，API 与界面同一个文件：

```bash
# 解压 ragflow-x-<版本>-<系统>-<架构>.tar.gz / .zip 之后
./start.sh --sqlite --daemon    # 用 SQLite 试跑，监听成功后打印地址
./start.sh                      # 前台运行，读取 config/config.yaml
./start.sh stop                 # 停止后台进程（"status" 查看状态）
```

Windows 包里有同一套 launcher：

```
start.cmd --sqlite -Daemon      :: 或 start.ps1 -Sqlite -Daemon
start.cmd                       :: 双击可用：前台运行
start.cmd stop                  :: 停止后台进程
```

launcher 只是薄包装，不是第二套配置系统：它创建 `logs/`（`--sqlite` 时还创建 `data/`），端口已经被占用时
拒绝启动，等到端口真的打开才打印 `http://localhost:9191/`，并且会明说「没有配置文件」——这正是服务进入首跑
配置向导的那种情况。日志同时写控制台和 launcher 旁边的 `logs/ragflow-x-YYYYMMDD.log`，所以前台运行时看得见
它在做什么，同样的记录也能留下来。

`--sqlite` 试跑仍然需要一个 RAGFlow 引擎：向导会问它的 `base_url` + `api_key`（这是唯一凭空造不出来的
东西），然后创建第一个管理员并**原地**换成完整路由——不重启、不改文件。

不用 launcher（一个二进制、一个配置文件）：

```bash
cp config/config.example.yaml config/config.yaml   # Windows: copy
./ragflow-x                 # Windows: ragflow-x.exe
```

浏览器打开 `http://localhost:9191/`。服务会**自动读取**工作目录下的 `config/config.yaml`（或
`config.yaml`），不需要任何参数；要换文件用 `-config <路径>`。配置里的数据库暂时连不通也不会白屏：服务会
进入首跑配置向导，同一个地址既是界面也是向导，向导提交到 `/api/v1/system/setup/{preflight,apply}`，成功后
原地换成完整路由。纯 API 仍在 `/api/v1/...`（`GET /api/v1/health`），`/metrics` 不会回落到界面。

### 本地开发

```bash
make start-local
cd web && npm install && npm run dev
make status    # 查看服务状态
make stop      # 停止服务
```

本地模式使用 SQLite 和 mock RAGFlow。

### 连接真实 RAGFlow

1. 复制 `config/config.example.yaml` 为 `config/config.yaml`。
2. 配置 `ragflow.base_url`、`api_key`、PostgreSQL 和 Redis；敏感信息使用 `RGX_*` 环境变量注入。
3. 使用 `make start` 启动服务。

### Docker（可选：自行构建镜像）

受支持的安装方式仍是 release 二进制包。`docker/` 目录可以从源码构建可用的镜像与 Compose 栈：

```bash
cd docker
cp .env.example .env
docker compose up -d --build
```

镜像和发布包是两套启动约定，这是有意的：容器里二进制仍是 PID 1（收信号），所以镜像带一个小小的
`docker-entrypoint.sh` 而不是发布包的 launcher——挂载了 `/app/config/config.yaml` 就用它，否则按内建默认值
启动，也就是进入首跑配置向导并在日志里说明。`/api/v1/healthz` 与 `/api/v1/readyz` 在向导期间也照常回答，
因此容器的 `HEALTHCHECK` 在等人操作时仍报 `healthy`。`bash docker/verify-image.sh` 会构建镜像并逐条断言
这份约定。

发布流水线在产物已经发布之后，默认把多架构（`amd64`/`arm64`）镜像推到 `ghcr.io/<owner>/<repo>`：推送被拒
不会阻塞发布，release notes 只在推送真的成功时才写 `docker pull`。把仓库变量 `PUSH_IMAGE` 设为 `false`
可以整段跳过。若 `proxy.golang.org` 不可达，用 `GOPROXY=https://goproxy.cn,direct` 构建（写在 `docker/.env`
或作为 build arg 传入）。

## 用户文档

| 文档 | 说明 |
|---|---|
| [用户手册](./doc/user/zh-CN/user-guide.md) | 管理员与业务用户的日常操作 |
| [内置角色与权限矩阵](./doc/user/zh-CN/permission-matrix.md) | 内置角色、资源、动作与权限边界 |
| [运维 Runbook 与故障演练 SOP](./doc/user/zh-CN/operations-runbook-and-failure-drill-sop.md) | 初始化、升级、回滚、降级、同步与配额运维 |
| [审计链备份与修复 SOP](./doc/user/zh-CN/audit-chain-backup-and-repair-sop.md) | 校验、备份、修复与证据归档 |
| [API 参考](./doc/specification/api/api-reference.md) | 二进制实际提供的全部 HTTP 路由（也有单文件 [HTML 版](./doc/specification/api/api-reference.html)），由服务同一份 spec 渲染并由 `s28.api-doc` 守卫；不需要网络或容器：`Docs.Enabled` 默认关闭 |

中文是主要文档语言，全部文档从[用户文档索引](./doc/user/README.md)进入，其中还包括场景模板最佳实践、
智能体演练包、Word/PDF 手册（报告、集成、智能体、角色权限与知识更新）与演练包。英文文档在
`doc/user/en/`。

## 产品视频

![RAGFlow-X 产品总览](https://github.com/user-attachments/assets/59752bf8-2423-491f-b366-1c5fb8e3279a)

## 开发检查

```bash
make build
make test
make vet
cd web && npm run typecheck && npm test
```

## 参与贡献

提交 Pull Request 前请阅读 [`CONTRIBUTING.md`](./CONTRIBUTING.md)。标准流程：

1. Fork 并克隆仓库：
   ```bash
   git clone git@github.com:DavidSche/ragflow-x.git
   ```
2. 创建特性分支：`git checkout -b feat/my-feature`。
3. 执行本地质量门禁：`make check` 和 `cd web && npm test`。
4. 使用仓库 Pull Request 模板提交。

## 社区

- Discord：[加入社区](https://discord.gg/fnc8Ds9nj)
- Issues：[GitHub Issues](https://github.com/DavidSche/ragflow-x/issues)
- 安全：遵循 [`SECURITY.md`](./SECURITY.md)，请勿公开提交漏洞。

## 许可证

本项目采用 GPL-3.0。分发二进制、修改版源码或衍生作品时，必须按同一许可证提供对应源码。

RAGFlow 仍是独立项目，仅通过官方 HTTP API 集成。部署完整方案时请同时遵守上游许可条款。
