# RAGFlow-X User Documentation

> Applies to RAGFlow-X v0.7.4 (schema migration v211 and later) | Updated: 2026-12-12

This directory holds administrator and business-user documentation. Chinese is
the primary language ([`zh-CN`](./zh-CN)); English equivalents are under
[`en`](./en); shared screenshots live under [`images`](./images).

RAGFlow-X closes the gap between enterprise production requirements and
RAGFlow's core RAG engine. Its value comes from governed security, a
full-lifecycle knowledge system, and a unified conversation experience for
private data centers.

## Documents shipped with the repository

| Topic | Chinese | English |
|---|---|---|
| User guide | [zh-CN/user-guide.md](./zh-CN/user-guide.md) | [en/user-guide.md](./en/user-guide.md) |
| Built-in permission matrix | [zh-CN/permission-matrix.md](./zh-CN/permission-matrix.md) | [en/permission-matrix.md](./en/permission-matrix.md) |
| Operations and failure drill SOP | [zh-CN/operations-runbook-and-failure-drill-sop.md](./zh-CN/operations-runbook-and-failure-drill-sop.md) | [en/operations-runbook-and-failure-drill-sop.md](./en/operations-runbook-and-failure-drill-sop.md) |
| Audit-chain backup and repair SOP | [zh-CN/audit-chain-backup-and-repair-sop.md](./zh-CN/audit-chain-backup-and-repair-sop.md) | [en/audit-chain-backup-and-repair-sop.md](./en/audit-chain-backup-and-repair-sop.md) |
| Scenario template best practices | [zh-CN/scenario-template-best-practices.md](./zh-CN/scenario-template-best-practices.md) | [en/scenario-template-best-practices.md](./en/scenario-template-best-practices.md) |
| Agent practice kit (corpus, canvas DSL, question list, worksheet, mock work-order API) | [zh-CN/agent-lab/](./zh-CN/agent-lab/) · [zip](./zh-CN/ragflow-x-agent-lab.zip) | — |

## Generated manuals (built locally, not committed)

The Word/PDF manuals are produced by scripts (`tmp/build-report-guide.py`,
`doc/user/zh-CN/agent-lab/tools/gen_integration_guide.py`, and the
knowledge-update builders) and are **not** tracked: `doc/**/*.docx` and
`doc/**/*.pdf` are ignored, so a fresh clone has the Markdown and the scripts,
not the rendered files. Generate them when you need to hand a document to
someone; the Markdown sources for the knowledge-update manuals sit next to them.

| Manual | Files |
|---|---|
| Getting started | `ragflow-x-getting-started-guide.docx` / `ragflow-x-上手指南.pdf` |
| Report-answer guide | `ragflow-x-report-answer-guide.docx` |
| Integration guide | `ragflow-x-integration-guide.docx` / `.pdf` |
| Agent guide | `ragflow-x-agent-guide.docx` / `.pdf` |
| Role and permission manual | `ragflow-x-role-permission-manual.docx` / `.pdf` |
| Knowledge update with database and REST sources | `使用手册-数据库与REST两类源的知识更新.docx` / `.pdf` |
| Knowledge update with local folder, MinIO and WebDAV sources | `使用手册-本地目录MinIO与WebDAV三类文件源的知识更新.docx` / `.pdf` |

## Install path

Release binary archives are the supported install path; the frontend build is
embedded in the binary, so the API and the UI come out of one file. The release
workflow also pushes a multi-arch image to `ghcr.io/<owner>/<repo>` once the
artifacts are published — set the repository variable `PUSH_IMAGE=false` to skip
that — while `docker/` remains the way to build an image from source yourself.
See the user guide's install section and the repository README.

The release operation manual and engineering design records (the internal
`doc/NNN` structure) are maintained by the engineering team and are **not** part
of this repository. Demo videos ship as release assets, not repository content.

---

# RAGFlow-X 用户文档

> 适用版本：RAGFlow-X v0.7.4（迁移 v211 起）｜ 更新日期：2026-12-12

本目录面向管理员和业务用户。中文是主要文档语言，位于 [`zh-CN`](./zh-CN)；英文文档位于
[`en`](./en)；共用截图位于 [`images`](./images)。

RAGFlow-X 的定位是消除企业生产需求与 RAGFlow 核心 RAG 引擎之间的 GAP。其核心价值来自安全治理、
全生命周期知识体系和面向私有数据中心的统一对话体验。

## 随仓库提交的文档

| 主题 | 中文 | 英文 |
|---|---|---|
| 用户手册 | [zh-CN/user-guide.md](./zh-CN/user-guide.md) | [en/user-guide.md](./en/user-guide.md) |
| 内置角色与权限矩阵 | [zh-CN/permission-matrix.md](./zh-CN/permission-matrix.md) | [en/permission-matrix.md](./en/permission-matrix.md) |
| 运维 Runbook 与故障演练 SOP | [zh-CN/operations-runbook-and-failure-drill-sop.md](./zh-CN/operations-runbook-and-failure-drill-sop.md) | [en/operations-runbook-and-failure-drill-sop.md](./en/operations-runbook-and-failure-drill-sop.md) |
| 审计链备份与修复 SOP | [zh-CN/audit-chain-backup-and-repair-sop.md](./zh-CN/audit-chain-backup-and-repair-sop.md) | [en/audit-chain-backup-and-repair-sop.md](./en/audit-chain-backup-and-repair-sop.md) |
| 场景模板最佳实践 | [zh-CN/scenario-template-best-practices.md](./zh-CN/scenario-template-best-practices.md) | [en/scenario-template-best-practices.md](./en/scenario-template-best-practices.md) |
| 智能体演练包（语料、画布 DSL、问题清单、练习册、模拟工单接口） | [zh-CN/agent-lab/](./zh-CN/agent-lab/) · [zip](./zh-CN/ragflow-x-agent-lab.zip) | — |

## 本地生成、不随仓库提交的手册

Word / PDF 手册由脚本生成（`tmp/build-report-guide.py`、
`doc/user/zh-CN/agent-lab/tools/gen_integration_guide.py` 以及知识更新手册的生成脚本），
**不进版本库**：`doc/**/*.docx` 与 `doc/**/*.pdf` 被忽略，所以新克隆下来只有 Markdown 与生成脚本，
没有渲染好的文件。需要把文档发给别人时再本地生成；两份知识更新手册的 Markdown 源文件就在旁边。

| 手册 | 文件 |
|---|---|
| 上手指南 | `ragflow-x-getting-started-guide.docx` / `ragflow-x-上手指南.pdf` |
| 报告作答指南 | `ragflow-x-report-answer-guide.docx` |
| 集成手册 | `ragflow-x-integration-guide.docx` / `.pdf` |
| 智能体指南 | `ragflow-x-agent-guide.docx` / `.pdf` |
| 角色与权限手册 | `ragflow-x-role-permission-manual.docx` / `.pdf` |
| 数据库与 REST 两类源的知识更新 | `使用手册-数据库与REST两类源的知识更新.docx` / `.pdf` |
| 本地目录、MinIO 与 WebDAV 三类文件源的知识更新 | `使用手册-本地目录MinIO与WebDAV三类文件源的知识更新.docx` / `.pdf` |

## 安装方式

受支持的安装方式是 release 二进制包：前端构建产物已内嵌进二进制，API 与界面来自同一个文件。
发布流水线在产物发布之后还会把多架构镜像推到 `ghcr.io/<owner>/<repo>`（把仓库变量
`PUSH_IMAGE` 设为 `false` 可整段跳过）；`docker/` 目录仍是从源码自行构建镜像的方式。
细节见用户手册的安装章节与仓库 README。

发版操作手册与工程内部设计记录（`doc/NNN` 编号）由工程团队单独维护，**不随本仓库发布**；
演示视频以 release 资产分发，不作为仓库内容。
