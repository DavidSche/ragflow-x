# 六类源读数 · 配置 → 预览 → 试读 → 同步 → 检索（31/31 PASS）· 2026-12-11 19:14

对象：`http://<平台地址>:19193`（`rgx-test-app`，镜像 `ragflow-x:test-20261211`，mode=engine）
脚本：`tmp/drill/five_source_usability.py`（一次跑完六类源；`--only a,b` 只跑其中几类）
现场：`tmp/drill/seed_151.sh [all|local|dav|s3|db|rest]`（只补某一类源的装置）
截图：`expected/shots-six-20261211/`（18 张 PNG + 每张的页面文本 `*.txt`，同一张图配同一段文字）
机读读数：`expected/readings-six-20261211.json`（每条判据的 id / 成败 / 原文 detail）

**31 条判据，失败 0 条。** 六类源各 5 条（REST 多一条上限探针，共 6 条）。

| 源 | 预览 +/~/-/= | 试读（条数 / 有正文 / 无正文说明 / 读失败） | 同步 +/~/- （跳过） | 检索（`top` 相似度） |
| --- | --- | --- | --- | --- |
| PostgreSQL（多表，3 张表） | 11/0/0/0 | 3 / 3 / 0 / 0 | 17/0/0（0） | 命中 0.6171 |
| MySQL（单表） | 4/0/0/0 | 3 / 3 / 0 / 0 | 4/0/0（0） | 命中 0.5351 |
| REST 集合接口 | 5/0/0/0 | 3 / 3 / 0 / 0 | 5/0/0（0） | 命中 0.5506 |
| 本地目录 | 3/0/0/0 | 3 / 3 / 0 / 0 | 3/0/0（1） | 命中 0.4515 |
| MinIO / S3 | 3/0/0/0 | 3 / 3 / 0 / 0 | 3/0/0（1） | 命中 0.5479 |
| WebDAV（递归两层） | 4/0/0/0 | 3 / 3 / 0 / 0 | 4/0/0（1） | 命中 0.4514 |

「跳过 1」不是失败：文件源里都躺着一张 `logo.png`，条目表把它点名为「不是文档，同步会跳过」，同步计数把它算进跳过、不算失败。

## 每条判据是什么

| id | 断言 | 六类的实测值 |
| --- | --- | --- |
| `*.1.connect` | `POST /connectors/test` 在保存前就真的连得上（不是"建得起来"） | 6/6 → 200 |
| `*.2.preview` | 预览只读一遍来源：新增数、逐表读数（表状源）、非表状源不出逐表 | 见上表 |
| `*.3.sample` | 试读前 3 条：条数对、每条落在「有正文 / 说清为什么没有 / 读失败」三者之一 | 18/18 条都有正文 |
| `*.3b.sample-limit`（仅 REST） | 试读上限 5：`limit=5` → 200，`limit=6` → `400 code=40337` | 与契约一致 |
| `*.4.sync` | 立即同步跑完（`succeeded`），`+~-!` 与首次期望一致，重跑期望 +0 | 6/6 |
| `*.5.retrieval` | 数据集检索测试问源里的原话，命中的片段里含这句原话 | 6/6 |

检索那一句不是随口问的，都是源里的原话，例如 PostgreSQL 的「进入受限空间前必须完成氧含量」、S3 的「综合应急预案每年至少演练一次」——命中即证明「源里的字真的进了库」。

## 三处读数要解释清楚，否则会被当成 bug

1. **PostgreSQL 预览 11、同步 +17。** 预览按 doc/410 §8.5 每张表只读一页（`page_size=4`），11 是这一页的条数；同步读全表，`kb_sop_articles` 10 行 + `kb_sop_forms` 4 行 + `kb_sop_notices` 3 行 = 17。数字不一致是设计内的，但面板副标题现在写的是"数字是这一轮会新增/变更/删除/跳过的条目数"，读起来像全量——见下面第 4 条缺陷。
2. **WebDAV 预览 4 条里有 `archive/README.md`。** 递归是真的：`/` 下 `policies/` 三篇 + `archive/` 一篇。之前这一栏永远是 0，本轮修掉了两个 WebDAV 缺陷（见下）。
3. **本地目录 / S3 / WebDAV 的同步"跳过 1"。** 是 `logo.png`，不是读失败。

## 本轮抓到的缺陷

### 已修并复验（产品）

| # | 症状 | 根因 | 修法 | 复验 |
| --- | --- | --- | --- | --- |
| 1 | WebDAV 配 `/` 或任意目录，预览永远 0 条、不报错 | `List` 把"第一个非空 href"当根：DAV 根的 self href 去掉尾斜杠后是空串，被跳过，于是第一个**子**目录成了根，所有子项都不认爹 | `canonicalDavBase`：取"是其余所有 response 祖先"的那个 collection href，取不到就退回请求路径 | `TestWebDAVListReadsAFoldedTreeWhoseSelfEntryComesLast`、`TestWebDAVListStartsAtTheConfiguredFolder`；151 上 4/0/0/0 |
| 2 | WebDAV 目录里的子目录不被当成目录，递归进不去 | `Resourcetype.Collection bool` 对空元素 `<D:collection/>` 解析成 `false`——每个服务器发的都是这个形式 | 改成 `Collection []struct{}`，用 `len(...) > 0` 判存在 | 同上，`archive/README.md` 出现在预览与试读里 |

两个缺陷都会**静默**给出错误答案（0 条，而不是报错），这正是可用性演练该抓的东西：用户看到的是"这个源是空的"，而不是"我们读错了"。

### 已修并复验（演练装置，不进产品）

| # | 症状 | 根因 | 修法 |
| --- | --- | --- | --- |
| 3 | 假 DAV 服务第二层目录必 400 `Bad request syntax ('<?xml…</D:propfind>PROPFIND /archive HTTP/1.1')` | `dav_server.py` 不读 PROPFIND 的请求体，长连接上上一个请求的 body 顶掉了下一个请求的请求行 | `_drain()` 先按 `Content-Length` 读完请求体 |
| 4 | 演练脚本 `sync()` 有 1/3 概率假超时（等到 300s，其实任务早就跑完） | 用时间戳判定"哪一行是本轮运行"，151 与工作站的钟差约 2s，把新行筛掉了 | 改成 **id 快照**：`POST /sync` 前记下已有 run id，之后只认不在快照里的行 |

## 三条待拍板的事（已在 2026-12-11 下午拍板并修掉，见 `readings-delete-20261211.md`）

> 拍板结果：A 走「删除时可选一并下架」（默认保留）；B 默认删除就清掉这个连接器的账本行（幽灵待复核消失）；
> C 预览副标题点明「表状源每张表只读一页，文件源整份读完」。下面保留当时的诊断与三条选项，
> 因为它们记录了「为什么选 2 而不选 1」。实测读数与界面截图在 `readings-delete-20261211.md` 与 `shots-delete-20261211/`。

### A. 同一数据集上"删了连接器再建一个"，知识库里会多出一整套副本

现场实测：PostgreSQL 数据集里现在躺着 **102 篇文档**，而源只有 11 个对象。每跑一轮演练（删旧连接器 → 建新连接器 → 同步）就多 17 篇，RAGFlow 给重名文档自动加后缀，于是有了 `…id=SOP-0001(4).md`、`(5)` 这种名字。

原因链是清楚的：
- `source_key` 里嵌了连接器 id（`connector:<id>:postgresql:rgx_src:…`），所以**换一个连接器，同一个源就是一批全新身份**；
- `DeleteConnector` 只删绑定行（doc/225 F4：运行历史保留），已经发布的文档不动（这是对的，文档是用户的知识库，不是连接器的私产）。

后果是：删除再重建同一个源，用户会得到两份全文，检索结果里同一条制度出现两次；而且旧副本没人负责回收。往下走有三条路，各有代价：

1. **身份与连接器解耦**（`dataset + provider + 目标` 组装 source_key）：重建连接器时认领已有文档，不重复导入。语义最干净，但要处理"两个连接器指向同一个源"的冲突，迁移老 ledger 需要一次数据改写。
2. **删除连接器时给出选择**：默认保留文档（现状），可勾"同时下架它同步进来的文档"。改动小、可控，但用户仍可能忘了勾。
3. **维持现状 + 在删除确认里写明后果**：只在文案上兜底。

建议先走 2（改动小、把决定权交给删除的那一刻）；1 更彻底但影响面大，要看是否值得为这个场景改身份模型。

### B. 数据集新鲜度里会留一条"幽灵待复核"

被删连接器的账本行会留在 `freshness/sources` 里，状态 `needs_review`、原因 `verified document is disabled`，指向的连接器已经不存在（本轮看到的那条 `source_key` 里的 `e8fdcba8…` 早就删了）。用户看到的是"1 条待复核"，点进去却无处置对象。属于噪音级缺陷，未修。

### C. 另一处文案（已修：副标题补上一句）

预览面板副标题："数字是这一轮会新增/变更/删除/跳过的条目数"——按 §8.5 其实只读了每表一页。要么加一句"每张表只读一页"，要么把"这一轮"改成"这一页"。未改，留待与 A 一起决定。

## 复跑方法

```bash
cd <repo>
# 1) 装置：五类源的种子数据（MinIO 与 rgx-test-app 共享网络命名空间，每次重建容器后必须补跑 s3）
bash tmp/drill/seed_151.sh all
# 2) 演习：六类源一条链
set -a; source localenv/151-test/env.local; set +a
LAB_API=http://<平台地址>:19193 LAB_ADMIN_PASSWORD="$ADMIN_PASSWORD" \
LAB_PG_HOST=<平台地址> LAB_PG_PORT=5433 LAB_PG_PASSWORD="$DB_PASSWORD" \
PYTHONIOENCODING=utf-8 python tmp/drill/five_source_usability.py
# 3) 截图：18 张，断言不过就 exit 1
NODE_PATH=$PWD/web/node_modules FIVE_ADMIN_PASSWORD="$ADMIN_PASSWORD" node tmp/shot/five-source-shots.mjs
```

`--only` 会写 `readings-20261211-partial.json`，不覆盖上面这份全量读数：全量验收记录只在六类都跑过时才落 `readings-20261211.json`。
