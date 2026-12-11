# 数据库源与 REST 源 · 知识更新示范实例

配套手册：《使用手册-数据库与REST两类源的知识更新》（第五章的每一步，这个包里都有一个能跑的东西对应）。手册单独发放，不跟代码仓库走，所以这里不写相对链接——写一个指不到文件的路径，读者点下去只会看到 404。

这个实例要证明的不是「文档上传成功」，而是**源侧改一行，平台下一轮只看到那一行**——身份稳定、指纹看得见改动、消失的源能被收掉并留下可处置的记录。全部读数都是真的，跑在 151 的测试环境上。

包里其实有**两个子包**：一个连接器一张表，和一个连接器一组表。

| 包 | 绑定 | 建场 | 验收 | 读数 | 读哪几节 |
| --- | --- | --- | --- | --- | --- |
| 单表 | `spec.table`（`spec_version: 1`），表 `kb_sop_articles` + REST 替身 | `bin/provision.py` | `bin/verify.py`（27 条 V1–V25） | `expected/readings-20261209.md` | 本 README 第一至七节 |
| 多表 | `spec.tables[]`（`spec_version: 2`），schema `kb_demo` 里 4 张表 + 1 个视图 | `bin/provision_multi.py` | `bin/verify_multi.py`（24 条 M1–M12） | `expected/readings-multi-20261210.md` | 本 README 第八、九节 |

两个包共用 `bin/lablib.py`、`bin/lab_sql.sh`、`~/lab.env`，**但不能同场同跑**：同一张 `kb_sop_articles` 在两种身份下会长出两套文档，互相判成「新源 / 已消失」（原因见 8.4）。

---

## 一、现场构成

| 角色 | 是什么 | 怎么起来 |
| --- | --- | --- |
| 平台 | ragflow-x 测试环境 `rgx-test-app` | 已在跑，本实例默认 `http://127.0.0.1:19193` |
| 数据库源（单表） | PostgreSQL 容器 `rgx-drill-pg`（5433），库 `rgx_src`，表 `kb_sop_articles` | 已在跑；`sql/seed_pg.sql` 建表 + 10 行种子 |
| 数据库源（多表） | 同一个 container，库 `rgx_src` 的 schema `kb_demo`：`kb_sop_articles` 10 / `kb_sop_forms` 4 / `kb_sop_notices` 3 / `kb_sop_audit_log` 6（无主键）+ 视图 `v_sop_titles` | 已在跑；`sql/seed_pg_multi.sql` 重建 schema（4 张表 + 1 个视图） |
| 待纳入的演示表 | `kb_demo.kb_sop_changes`（3 行，**故意不进 seed**） | `bin/lab_sql.sh < sql/extra_table_changes.sql`（表建在已有的 `kb_demo` 里，普通账号就够） |
| REST 源 | `mock/demo_rest_source.py`，容器 `rgx-lab-rest`（18083） | `docker run` 一条命令，见第三节 |
| 演示数据集 | `<NS>-数据库源-安全生产制度`、`<NS>-REST源-制度库` | `bin/provision.py` 建 |
| 演示数据集（多表） | `<NS>-数据库源-制度与表单`（一个连接器 `lab-pg-sop-multi` 喂一份数据集） | `bin/provision_multi.py --rebuild` 建 |

两个源都**故意**长成真实业务系统的样子：

* 数据库表有 8 列，其中 `secret_note`（内部备注）不该进知识库，`is_deleted` 是业务侧常用的软删标志位——它不删行，只翻标志位。
* REST 集合的条目带 `internal_memo`（内部备注），并且列表接口是**分页**的：新条目可以插在首页之前，整个窗口后移一格。如果身份是「第几条」，这时会表现成「全部都变了」。

---

## 二、准备环境变量

口令不写进任何文件。在 151 上，仓库里的 `localenv/151-test/env.local` 已经有它们：

```bash
cat > ~/lab.env <<'EOF'
export LAB_API=http://127.0.0.1:19193
export LAB_ADMIN_PASSWORD='<admin 口令：见 localenv/151-test/env.local 的 ADMIN_PASSWORD>'
export LAB_PG_HOST=127.0.0.1
export LAB_PG_PORT=5433
export LAB_PG_DB=rgx_src
export LAB_PG_USER=rgx_test
export LAB_PG_PASSWORD='<源库口令：见同一个文件的 DB_PASSWORD>'
export LAB_REST_URL=http://127.0.0.1:18083
export LAB_REST_KEY=lab-key
export LAB_SUDO_PASSWORD='<151 上 test 账号的 sudo 口令>'
export LAB_NS=lab
EOF
chmod 600 ~/lab.env
set -a; . ~/lab.env; set +a
```

> `LAB_SUDO_PASSWORD` 只给 `bin/lab_sql.sh` 用：它借容器里的 `psql` 执行「源侧的改动」。如果你能直接 `docker exec`（在 docker 组里）或本机有 `psql`，这个变量可以不设。

---

## 三、把 REST 源替身跑起来（只需一次）

```bash
sudo mkdir -p /data/rgx-lab-rest
sudo cp mock/demo_rest_source.py /data/rgx-lab-rest/
sudo chmod 777 /data/rgx-lab-rest
sudo docker run -d --name rgx-lab-rest --restart unless-stopped \
  -p 18083:8000 -v /data/rgx-lab-rest:/app/data \
  -e API_KEY=lab-key -e STATE_FILE=/app/data/sops.json -e PORT=8000 \
  python:3.12-slim-bookworm python /app/data/demo_rest_source.py

curl -s http://127.0.0.1:18083/health                              # {"status": "ok", "count": 6}
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:18083/api/v1/sops   # 401：不给 key 就该被拒
curl -s -H 'X-API-Key: lab-key' 'http://127.0.0.1:18083/api/v1/sops?page=1&limit=2'
```

它的运维面（改数据用，连接器从不读）：

```bash
KEY='X-API-Key: lab-key'
curl -s -H "$KEY" http://127.0.0.1:18083/api/v1/_admin/state            # 读回全部条目
curl -s -X PUT  -H "$KEY" -H 'content-type: application/json' \
  -d '{"body":"改后的正文"}' http://127.0.0.1:18083/api/v1/_admin/sops/SOP-WEB-02
curl -s -X POST -H "$KEY" -H 'content-type: application/json' \
  -d '{"title":"新制度","body":"正文"}' 'http://127.0.0.1:18083/api/v1/_admin/sops?at=head'
curl -s -X DELETE -H "$KEY" http://127.0.0.1:18083/api/v1/_admin/sops/SOP-WEB-03
curl -s -X POST -H "$KEY" http://127.0.0.1:18083/api/v1/_admin/reset    # 恢复 6 条种子
```

---

## 四、跑一遍

```bash
cd ~/rgx-lab
python3 bin/provision.py     # 建两个数据集 + 两个连接器 + 首轮同步（约 2 分钟）
python3 bin/verify.py --out expected/readings-$(date +%Y%m%d).md   # 27 条闭环断言
python3 bin/teardown.py --reseed                                  # 收拾现场（想留着看就别跑）
```

多表包是另一条命令（第八节详述，两包不要同时跑）：

```bash
python3 bin/provision_multi.py --rebuild   # 重建 kb_demo，建多表连接器 + 数据集，首轮同步
python3 bin/verify_multi.py --out expected/readings-multi-$(date +%Y%m%d).md   # 24 条 M1–M12
```

`provision.py` 打印的样子（首轮同步之后）：

```
== 第 4 步 · 预览（只扫一页：不写文档、不推进游标）
  added=4 changed=0 deleted=0 skipped=0 next_cursor=有
== 第 5 步 · 首轮同步，等账本落定
  status=succeeded +10 ~0 -0 =0 !0
  文档 10 篇，名字样例：['postgresql:rgx_src:id=SOP-0001.md', 'postgresql:rgx_src:id=SOP-0002.md']
```

---

## 五、期望读数

`bin/verify.py` 的 27 条，全部在 151 上实测通过（`expected/readings-20261209.md`，2026-12-09 一轮 27/27 PASS）。多表那 24 条在第八节：

| 用例 | 源侧动作 | 期望读数 |
| --- | --- | --- |
| V1 | — | 表发现能列出 `kb_sop_articles` |
| V2 / V3 | 重播种子、重置 REST 源 | `+0 ~0 -0 =10` / `+0 ~0 -0 =6`（全跳过） |
| V4 | — | 10 篇在线文档，名字是 `postgresql:rgx_src:id=<主键>.md`（改过的行带 `(N)`） |
| V5 → V7 | 更新 `SOP-0001` 正文 | `~1 =9`；新句子能检索到、旧句子检索不到 |
| V8 / V9 | `SOP-0002` 翻软删标志位 | `-1 =9`；该行检索不到，且队列里有一条 `delete` 事件 |
| V10 / V11 | 取消软删 | `+1 =9`；正文回到检索结果里 |
| V12 | — | 备注 `SPACE-2026-001` 不出现在任何片段里 |
| V13 / V14 | 源表加一列 `reviewed_at` | 预览 `schema_changed=true`，同步仍成功 |
| V14b | 再改一次结构，**不预览**直接同步 | `failed`，文本含 `schema changed` 与两个指纹（结构漂移闸门） |
| V14c | 预览一次后再同步 | `succeeded`——预览是唯一放行方式 |
| V15 | REST 源在首页之前插一条 | `+1 ~0 =6`——不是「六条全变了」 |
| V16 | REST 源改一条正文 | `~1 =6` |
| V17 / V18 | REST 源硬删一条 | `-1 =6`；该条检索不到 |
| V19 | — | 内部备注 `HZ-02` 不出现 |
| V20 / V21 | — | 新鲜度：同步健康 `healthy>0`、`failed=0` |
| V22 → V25 | 错口令 / 注入表名 / `max_pages` 不够 / 错 key | 400 或 502，且报错文本不回显凭据 |

---

## 六、为什么这样设计（五个取舍）

1. **每轮都全量枚举，靠游标 diff 出变化。** 数据库源没有用 `updated_at > 上次水位` 的增量窗口：那是因为「部分扫描」必须被禁止回收没见过的行，否则一次窗口抖动会把整张表当成被删。全量枚举慢一点，但正确性不依赖源表的行为。
2. **身份是业务主键，不是位置。** 所以 REST 源在首页之前插一条，读数是 `+1`；如果是位置身份，会是 `+6 ~6`。
3. **软删不是删除。** 被标志位拦下的行仍然被扫描到，只是从这一页里被**扣下**，于是游标 diff 把它当作消失——一条删除路径，没有第二条要和它对齐。
4. **删除不断链。** 引擎里旧文档被 `disable` 留着，账本里是 `tombstone`，队列里是一条可重投的 `delete` 事件。删掉源之后仍然能回答「它什么时候没的、当时是什么版本」。
5. **等落定，而不是等上传。** 上传完成 ≠ 账本可动作。`parsing→active` 由拉式的 `SyncTaskProgress` 推进（每分钟一次 pass），所以脚本等的是 `freshness/sources` 的 `ledger_state`，并主动按一次 `POST /tasks/sync` 把节奏压到秒级。

---

## 七、常见问题

**Q1 为什么同步完立刻再同步，读数是 `=0` 而不是 `=10`？**
因为你跑得太快了：上一轮的文档还在 `parsing`，扫描走的是「已经在飞」分支（不重传、不建事件）。等账本落定再看——`verify.py` 里的 `settle()` 就是这件事。

**Q2 删掉一行之后，文档列表为什么没变少？**
旧文档被 `disable` 留着了（审计痕迹）。断言要看的是「还能被检索到的文档里没有它」，以及队列里的 `delete` 事件。界面上的入口是数据集详情的「被删除的源」。

**Q3 预览为什么只显示 4 条？**
预览只扫一页（`connectors.preview_limit`，上限 50），返回的 `next_cursor` 是「后面还有」的证据。真同步才会翻完所有页。

**Q4 REST 源为什么要设 `max_pages`？**
一个没有上界的分页拉取可以在一个坏掉的上游上永远跑下去。超过上界会明确报 `max_pages`，而不是悄悄少几条。

**Q5 改了源表结构会怎样？**
先预览：预览会给出 `schema_changed=true` 与新的 `schema_fingerprint`，并把新形状记成「已看过」。**不预览直接同步会被拒**（`connector schema changed; preview and re-accept the new shape…`）——这是契约（doc/409 T07），不是 flaky：改结构的人必须显式确认一次，免得正文里悄悄多出一列还没人知道。

**Q6 敏感列怎么排除才对？**
`content_columns="*"` + `exclude_columns="secret_note"`——以后源表再加列，默认是「要」，只有名单上的被排除。反过来写白名单的话，新列会悄悄漏进知识库。

**Q7 连接器删了，已入库的文档会跟着没吗？**
不会。「删除连接器」只停止后续同步，已发布的文档保持原样（界面的确认文案就是这么写的）。

**Q8 是不是同步完就能检索到新内容了？**
不是。运行历史里的 `~1` 只代表「扫描看清了变化」；新 revision 要自己走完 `parsing → verified` 才会被 `enable`，在那之前检索命中的仍是上一版。`verify.py` 的 `wait_answer()` 就是轮询答案层直到新句子出现——手工验证时也请照这个顺序等。

**Q9 为什么一次失败之后，整个数据集的源都变成 failed？**
`freshness` 的判词是「给这个数据集供数的连接器最近一次运行失败了」，按数据集聚类显示，不是逐条统计。看真正原因要去连接器详情的那一轮 `error_summary`；再跑一次成功的运行，`failed` 会被收回。

**Q10 能不能把源库换成 MySQL？**
可以，`spec.provider` 换成 `mysql`，字段名一样（`content_columns`/`soft_delete_column`/`page_size`）。身份前缀会变成 `mysql:<db>:<pk>`。

---

## 八、多表包：一个连接器管一组表（M1–M12），外加界面侧 6 条（S1–S3、G1–G3）

单表包证明的是「一行怎么闭环」；多表包证明的是**一组表各自闭环**：每张表有自己的身份列、自己的逐表读数、自己的纳入与下线，而它们共用一个连接器、一份数据集、一套 `+ ~ - = !`。

### 8.1 包里多出来的东西

| 文件 | 是什么 |
| --- | --- |
| `sql/seed_pg_multi.sql` | 重建 schema `kb_demo`：`kb_sop_articles` 10 行（映射用减法 + 排除列）、`kb_sop_forms` 4 行（主键值 1、2… 与 articles 重名，专门用来证明身份里带表名）、`kb_sop_notices` 3 行（做下线/删除）、`kb_sop_audit_log` 6 行无主键（做「无身份列」的 blocked 行）、视图 `v_sop_titles`（做「待校验」） |
| `sql/extra_table_changes.sql` | 建 `kb_demo.kb_sop_changes`（3 行）。**故意不进 seed**：它是「源库后来多出来一张表」。用完不用管，`provision_multi.py --rebuild` 或 `teardown.py --reseed` 会整 schema 重建，它就没了 |
| `bin/provision_multi.py` | 建场：播种 → 读表清单 → 建数据集 → 建 `spec_version: 2` 连接器（`tables[]` 三条）→ 列出「已配置 / 待纳入」→ 预览 → 首轮同步 → 按表分组的账本状态。`--rebuild` 先删旧现场 |
| `bin/verify_multi.py` | 验收：24 条断言，每次开跑先删掉上一轮自己的数据集 `<NS>-多表验收` 再重建，所以反复跑读数一致；跑完现场留着便于回访 |
| `expected/readings-multi-20261210.md` | 24 条读数原文（2026-12-10 23:28 一轮 24/24 PASS） |
| `expected/provision-multi-20261210.log` | 建场日志全文（每一步打印什么，照着能对上截图） |
| `expected/verify-multi-20261210.log` | 验收日志全文 |
| `expected/drill-multi-20261211.log` | 同一份 `run_drill.py` 的 `--only multi` 段（`MT0–MT14`，15 条）：自己建两张同形状表跑完就删，15/15 PASS（2026-12-11）；要复核「引擎层是不是也这么算」时看它 |
| `expected/drill-multi-20261211-0925.log` | 同一段的复跑（改完向导第 3 步的「校验闸门」之后）：15/15 PASS、147.1s，用来确认这次只动界面的改动没牵连引擎侧 |
| `sql/seed_pg_burst.sql` | 界面侧两条用例共用的现场：schema `lab_burst`，`DO` 块建 101 张同形状的表（`id` 主键 / `title`+`body` 必填 / `updated_at` 有默认值），每张一行数据。101 而不是 100：降到 100 才能拿到真结论，留着 101 就必撞 40344 |
| `bin/ui_save_limit.py` | 界面侧**保存上限**那一条（S1–S3）：跑 `sql/seed_pg_burst.sql` 建现场 → 重建数据集「`<NS>-保存上限验收`」→ 拉起下面的 `.mjs` 走向导 → 收口「被拒没落库」→ 删数据集、`DROP SCHEMA`。20 秒左右 |
| `bin/ui_save_limit.mjs` | 浏览器那半：走到第 5 步，撞 `400 / 40344`，断「界面弹的是中文 sonner 错误 toast」。由上面那个 `.py` 拉起，也可单独跑（见 8.5） |
| `bin/ui_gate.py` | 界面侧**校验闸门**那一条（G1–G3）：同一份 `seed_pg_burst.sql` 建现场 → 重建数据集「`<NS>-校验闸门验收`」→ 拉起下面的 `.mjs` 造三态 → 删数据集、`DROP SCHEMA`。27 秒左右 |
| `bin/ui_gate.mjs` | 浏览器那半：把校验请求**掐掉**（`route.abort`）、**拖 12 秒**、再**放开**，依次断三态页脚那句话、它在页脚的哪个位置、「下一步」是否真带 `disabled`、行上红标 `0 / 0 / 101`（见 8.6） |
| `expected/readings-save-20261211.md` | S1–S3 的读数原文（2026-12-11 11:04 一轮 3/3 PASS） |
| `expected/readings-gate-20261211.md` | G1–G3 的读数原文（2026-12-11 两轮 3/3 PASS，27.0s / 26.3s） |
| `expected/drill-limit-20261211.log` | 同一份 `run_drill.py` 的 `--only limit` 段（`LT0–LT9`，10 条）：自己建 `drill_bulk`（101 张）/ `drill_bulk_big`（501 张）两片 schema，跑完 `DROP SCHEMA` 还原，10/10 PASS（2026-12-11，17.6s）；要复核「100 张表、500 个对象这两个上限」时看它 |

### 8.2 跑一遍

```bash
cd ~/rgx-lab
set -a; . ./lab.env; set +a
python3 bin/provision_multi.py --rebuild
python3 bin/verify_multi.py --out expected/readings-multi-$(date +%Y%m%d).md
```

两段不是一回事，可以分开跑：上面这两条是**用户面**（对着演示表、留现场供截图）；引擎面那一层在仓库里，
`python localenv/151-test/source-drill/run_drill.py --only multi --reseed`（在自己的工作站上跑，连 151 的 19193；
由 `scenario_multi` 自己 `DROP/CREATE` 源表，跑完删掉自己那个数据集）。上限那一段是
`python localenv/151-test/source-drill/run_drill.py --only limit`：不需要 `--reseed`，它自己造两片 schema
（`drill_bulk` 101 张、`drill_bulk_big` 501 张）并跑完删掉，17.6s。

界面侧的两条见 §8.5 与 §8.6：它们要一台有浏览器的机器，一条命令跑完（`python3 bin/ui_save_limit.py`
/ `python3 bin/ui_gate.py`），自己建 101 表的源库现场、跑完删干净。两条共用 `sql/seed_pg_burst.sql`，
但各建各的、各删各的，可以先后跑，也可以单独跑。

`provision_multi.py --rebuild` 打印的样子（`expected/provision-multi-20261210.log` 原文，节选）：

```
== 第 2 步 · 读表清单：向导第 2 步那一下
  源库共 4 张表、1 个视图，其中 1 张没有可用身份列
    kb_sop_articles      status=review      pk=['id'] rows≈10
    kb_sop_audit_log     status=blocked     pk=- rows≈6
    kb_sop_forms         status=ready       pk=['id'] rows≈4
    kb_sop_notices       status=ready       pk=['id'] rows≈3
    v_sop_titles         status=unverified  pk=['id'] rows≈-

== 第 4 步 · 建多表连接器（spec_version=2，tables[] 三条）
  连接器已创建：lab-pg-sop-multi -> postgresql (id=a30825851de941d5a3652ae99cdeaefd)

== 第 6 步 · 预览（只扫一页：不写文档、不推进游标）
  added=11 changed=0 deleted=0 skipped=0 next_cursor=没有

== 第 7 步 · 首轮同步，等账本落定
  status=succeeded +17 ~0 -0 =0 !0
    kb_sop_articles      status=ok added=10 changed=0 deleted=0
    kb_sop_forms         status=ok added=4 changed=0 deleted=0
    kb_sop_notices       status=ok added=3 changed=0 deleted=0
  文档 17 篇，样例：['postgresql:rgx_src:kb_demo.kb_sop_notices:kb_sop_notices__id=3.md', …]
  同一主键值 1 在两表各一篇：['…kb_sop_notices__id=1.md', '…kb_sop_forms__id=1.md']
```

三件事值得当场看：

* **预览 `added=11` ≠ 首轮 `+17`**。预览只扫一页（`preview_limit`，上限 50），11 是这一页看到的行数；真同步翻完才 17。
* **`4 张表 + 1 个视图`** 是向导第 3 步的分母；`kb_sop_audit_log` 的 `status=blocked` 就是界面上那句「没有可推导的身份列」。
* **`kb_sop_forms__id=1` 与 `kb_sop_notices__id=1` 是两篇**：身份里带表段，同主键值不撞车。

### 8.3 24 条读数（2026-12-10，24/24 PASS）

完整原文在 `expected/readings-multi-20261210.md`。`M1–M12` 是**多表族**编号，与引擎面 drill 里的 `M1–M5`（MySQL 方言族）只是字母撞了。

| 用例 | 源侧动作 | 期望读数 |
| --- | --- | --- |
| M1 | 首轮同步 | `succeeded +17 ~0 -0 =0 !0`；逐表 `articles +10` / `forms +4` / `notices +3` |
| M2 | — | 17 篇；`kb_sop_forms__id=1` → `postgresql:rgx_src:kb_demo.kb_sop_forms:kb_sop_forms__id=1.md`，`kb_sop_notices__id=1` → `…kb_sop_notices:kb_sop_notices__id=1.md`（两篇） |
| M3 | 立刻再同步 | `succeeded +0 ~0 -0 =17 !0` |
| M4a | 改 `kb_sop_forms` id=1 正文，先预览 | `preview changed=1` |
| M4b | 再同步 | `succeeded +0 ~1 -0 =16 !0`；`tables[]` 里只有 `forms` 变了（`changed 1 / skipped 3`），另两张表 `+0 ~0` |
| M5 | 等答案层 | 检索命中新句 `FORM-2026-01` |
| M6a | 读表清单视图 | 待纳入 `['kb_sop_audit_log', 'kb_sop_changes', 'v_sop_titles']`（`kb_sop_changes` 由 `sql/extra_table_changes.sql` 建） |
| M6b | — | `kb_sop_audit_log primary_key=None`（无主键、无可用唯一索引、无 id/code 类列） |
| M7a | `POST /connectors/:id/tables` 纳入 `kb_sop_changes` | `200`，`validate.ok=true`、`probe=true`、`primary_key=['id']` |
| M7b | — | `tables` 只多一条：`['kb_sop_articles','kb_sop_forms','kb_sop_notices','kb_sop_changes']` |
| M7c | 纳入后同步 | `succeeded +3 ~0 -0 =17 !0`（`17 + 3 = 20` 篇） |
| M8a | 预演下线 `kb_sop_notices` | `documents=3 live=20 mass_removal_required=False` |
| M8b | — | `3/20` 未过 20%，不需要勾「大批量删除确认」 |
| M8c | 执行下线 | `tombstoned=3`，`tables` 少了 `kb_sop_notices`，活文档 17（`10+4+3`） |
| M8d | 下线后再同步 | `succeeded +0 ~0 -0 =17 !0`（不复活） |
| M9a | `PUT /connectors/:id` 直接少一张表 | `409 / 40349`：`connector table removal needs the retire endpoint: kb_sop_forms (4 live document(s)); POST /api/v1/connectors/<id>/tables/retire` |
| M9b | — | `tables` 没变（拒了就不写，不留半成品） |
| M10a | 改 `kb_sop_forms` 结构后直接同步 | `failed`，`connector schema changed; … in effect multi-schema/v1:e4512f…, observed multi-schema/v1:3a15fb…` |
| M10b | 预览一次 | `schema_changed=True`，`fingerprint=multi-schema/v1:3a15fb0f…` |
| M10c | 再同步 | `succeeded +0 ~0 -0 =17 !0`（放行不重发） |
| M11a | 收回 `forms` 的 `SELECT` 权限后同步 | `partial +0 ~0 -0 =13 !0`；`err=kb_sop_forms: connector scan failed: ERROR: permission denied for table kb_sop_forms (SQLSTATE 42501)`；`tables[]` 里 `forms.status=failed` |
| M11b | — | 活文档仍 17，其中 `forms` 4 篇（**读不动 ≠ 删掉**） |
| M11c | 还权限后再同步 | `succeeded +0 ~0 -0 =17 !0`（自愈） |
| M12 | 新鲜度按表分组 | `tables=['kb_sop_articles','kb_sop_changes','kb_sop_forms','kb_sop_notices']`（分组键是源键里的表段，不是连接器） |

`verify_multi.py` 每次开跑先删掉上一轮的 `<NS>-多表验收` 再重建，所以反复跑读数一致；跑完现场留着便于回访，要收拾就跑 `bin/teardown.py`（它现在也认多表包的连接器、数据集与 `live-ids-multi.json`）。

### 8.4 和单表包的三处差异（也是不能同场同跑的原因）

1. **身份多了两段。** 单表：`postgresql:rgx_src:id=SOP-0001.md`；多表：`postgresql:rgx_src:kb_demo.kb_sop_articles:kb_sop_articles__id=SOP-0001.md`。同一张 `kb_sop_articles` 在两种绑定下是**两套不同的源键**——先跑单表再跑多表，平台会认为旧的一套「已消失」、新的一套「新增」，读数变成一片 `+10 -10`。要换包，先 `bin/teardown.py --reseed`。
2. **指纹是集合的。** 单表 `schema/v1:<指纹>`，多表 `multi-schema/v1:<指纹>`，覆盖 `tables[]` 里**所有**表的列集合——任何一张表加一列，整轮就拦下来（M10a），而不是只拦那一张。
3. **失败有第三种颜色。** 单表只有成功/失败；多表多一个 `partial`：一张表读不动，其余照跑，`+~-=` 逐表相加仍是全量（M11a 的 `=13` = articles 10 + notices 3），坏的那张表在 `tables[]` 里单独 `failed`，它的文档一篇不少（M11b）。

### 8.5 界面侧一条：保存时撞上 100 张上限（S1–S3）

引擎面那一半（`LT1` 校验 101 张被拒、`LT2` 100 张放行、`LT3` 保存 101 张被拒且**数据集内连接器数不变**、
`LT4`–`LT6` 限内能建与「纳入第 101 张」被拒）在 §8.2 的 `--only limit` 里；这里补的是**人在屏幕上看到什么**：

| 用例 | 怎么做 | 期望读数 |
| --- | --- | --- |
| S1 | 第 3 步取消一张（`已选 100/101`）→ 点「校验全部」 | 两次校验应答 `400`（101 张那次，自动校验就撞了）→ `200`；闸松开、「下一步」可点；取消的是最后一张 `t101` |
| S2 | 第 4 步选数据集 → 第 5 步点「新建连接器」 | 服务端 `400 {"code":40344,…101 > 100}`；界面弹的是**中文**那句「一张连接器最多 100 张表，请拆成两个连接器，或先只绑用得上的表」，且是一条 sonner 错误 toast（`toasts=1 type=error inToaster=true`），向导里没有内联错误条 |
| S3 | 被拒之后 | 向导不关；这个数据集里连接器数仍是 `0`（被拒不落库） |

跑法（需要一台有浏览器的机器，且能连到平台）：

```bash
cd ~/rgx-lab && set -a; . ./lab.env; set +a
python3 bin/ui_save_limit.py --out expected/readings-save-$(date +%Y%m%d).md
#   加 --shots DIR  顺带留三张截图与两份断言原文
#   加 --keep       跑完不删现场（schema 与数据集都留着，便于回访）
```

依赖只有 playwright：`npm i playwright && npx playwright install chromium`（或把 `NODE_PATH`
指到已经装好的 `node_modules`，或用 `LAB_PLAYWRIGHT=<包目录>`）。源侧 SQL 走 `bin/lab_sql.sh`
（和连接器不同的那条通道）；本机既没有 `psql`、也不方便 `sudo docker` 时，用
`LAB_SQL_CMD="<读 stdin 的命令>"` 换一条。

**这条用例里哪两处是模拟的**（不写清楚就成了假证据）：

1. **第 3 步把勾选从 101 张降到 100 张**。2026-12-11 09:15 起，第 3 步「校验没拿到结论」也会
   拦住「下一步」，而 101 张自动校验一定撞 40344 —— 所以「101 张直接保存」在向导里已经走不通。
   降到 100 张是为了拿一个**真的**结论让闸松开（这半段同时正面证明「有结论就放行」）。
2. **点「新建连接器」之前把请求体 `spec.tables[]` 复制到 101 条**。等价于一个绕开界面的调用方：
   服务端数条数发生在查表之前（`parseConnSpecV2`），所以这条一定拿到 40344。

服务端的 `400 / 40344` 与界面上那句中文都是真的；造出来的只有「请求里有几条表」。被拒之后
数据集里连接器数仍是 `0`，也是真的。

### 8.6 界面侧一条：三种「点不动」分得开（G1–G3）

第 3 步「下一步」点不动有三种理由，位置长得一样（页脚、紧挨着按钮），**用途完全不同**：

| 用例 | 怎么造 | 页脚那句话 | 行上红标 |
| --- | --- | --- | --- |
| G1 | 进第 3 步之前把 `POST /connectors/tables/validate` 用 `route.abort` 掐掉（等于校验接口挂了） | 这次校验没有拿到结论，请点「校验全部」重试 | 0 |
| G2 | 同一条路由延迟 12 秒再放行，点「实跑探测 / 校验全部」，请求还在飞 | 正在校验表映射，结果出来再继续 | 0 |
| G3 | 放开路由，等那次请求真的回来（101 张必撞 40344） | 有表存在校验错误，请按红色标记修正 | **101** |

前两态一行红都没有——拦的理由在**请求**上；第三态 101 行全红、顶部还多一句「一个连接器最多 100 张」——
理由在**行**上。混了这两种，现场就会变成「界面看起来没问题，其实什么都没验过」：校验接口挂掉的时候，
行上多数仍是「就绪」（那是上一次的结论，或者一次都没有），「只看需确认（0）」也是空的，人不看页脚就会
点到第 5 步，然后被服务端拒。

跑法（和 §8.5 一样只需 playwright）：

```bash
cd ~/rgx-lab && set -a; . ./lab.env; set +a
python3 bin/ui_gate.py --out expected/readings-gate-$(date +%Y%m%d).md
#   加 --shots DIR  留三张截图、三份对话框原文与一份结构断言原文
#   加 --keep       跑完不删现场
```

**断的是结构，不只是句子**。三条读数各自同时收六件事（`expected/readings-gate-20261211.md` 原文）：

```
G1-missing:    hint="这次校验没有拿到结论，请点「校验全部」重试" fromFooter=true nextDisabled=true rowsWithErrors=0   requestErrors=0
G2-validating: hint="正在校验表映射，结果出来再继续"             fromFooter=true nextDisabled=true rowsWithErrors=0   requestErrors=0
G3-verdict:    hint="有表存在校验错误，请按红色标记修正"         fromFooter=true nextDisabled=true rowsWithErrors=101 requestErrors=0
```

* `fromFooter` —— 那句话是「下一步」按钮**左边那个兄弟节点**里的文本，不是页面上某处恰好也有这句。
  只按文本断，一条 `text-xs` 就能让用例误判为通过。
* `nextDisabled` —— 按钮上真有 `disabled` 属性（另外单独读一次 `isDisabled()`，两处都对才算）。
* `rowsWithErrors` / `requestErrors` —— 拦的理由落在哪一层，用数字说话：`0` 就是一行红都没有。

三态都是**真的造出来的**（掐路由、拖路由、放开路由），页面、服务端、提示文案一个都没改；
唯一带时间常数的是 G2 那 12 秒（`LAB_GATE_DELAY_MS` 可调，调小容易在读之前就等到结论，脚本会直接报
「那一瞬没读准」）。

---

## 九、多表常见问题

**Q11 为什么两张表里都有一行 `id=1`，却只写了 2 篇文档、没撞在一起？**
因为身份里带表段：`postgresql:rgx_src:kb_demo.kb_sop_forms:kb_sop_forms__id=1.md` 与 `…kb_sop_notices:kb_sop_notices__id=1.md`。身份的前两段（方言 + 库）之外，多表比单表多两段：`<schema>.<表>` 和 `<表>__<身份列>=<值>`。单表的 `postgresql:rgx_src:id=SOP-0001.md` 与它不是同一套键——所以换包要清场（8.4）。

**Q12 「待纳入」里为什么有三条，只有一条能纳入？**
三条各有原因：`kb_sop_changes` 是新增的、映射完整（`ready`，能直接纳入）；`kb_sop_audit_log` 是 `blocked`（没有主键、也没有可当身份的唯一列，得在向导里就地补一列）；`v_sop_titles` 是视图（`unverified`，要先探测一次）。这一栏不是报错列表，是「源库里有、但还没进绑定」的东西。

**Q13 直接改 `tables[]` 少写一张表，为什么 409？**
`40349`：`connector table removal needs the retire endpoint: kb_sop_forms (4 live document(s))`。少一条映射等于「这张表产出的文档要没了」，必须走 `POST /connectors/:id/tables/retire` 显式退役——预演会给 `documents=N live=M mass_removal_required=?`，超过活源的 20% 或超过 100 篇（任一满足）还要勾「大批量删除确认」，否则 `409 / 41173`。被拒的 PUT 不落库（M9b），所以不会留下「配置改了、文档还在」的半成品。

**Q14 一张表读不动，为什么整轮是 `partial` 而不是失败，`=13` 又怎么来的？**
`partial` 的意思是「有表读不动，其余照常」。`=13` 是健康那两张表这一轮的跳过数（`articles 10 + notices 3`）；坏掉的 `forms` 4 行**根本没读到**，它在 `tables[]` 里是 `status=failed, skipped=0`，带着 `permission denied …(SQLSTATE 42501)` 原文。它的 4 篇文档一篇没删（M11b），权限还回去下一轮就 `succeeded`（M11c）。

**Q15 多表的结构漂移和单表有什么不同？**
指纹从 `schema/v1:` 变成 `multi-schema/v1:`，覆盖 `tables[]` 里**所有**表的列集合——任何一张表加一列，整轮就被拦（M10a），预览一次即放行（M10b → M10c），放行本身不重发文档（`+0 =17`）。逐表映射的意义在这一步体现：只有被改动那张表的映射需要人看一眼。

**Q16 想演示「源库多了一张表」该怎么办？**
```bash
cd ~/rgx-lab && set -a && . ./lab.env && set +a
bash bin/lab_sql.sh < sql/extra_table_changes.sql   # 建 kb_demo.kb_sop_changes（3 行）
```
然后在连接器详情里看「待纳入」多出 `kb_sop_changes`，纳入它、同步一轮，读数是 `+3 ~0 -0 =17`、总量 `17 → 20`。演示完 `provision_multi.py --rebuild` 或 `teardown.py --reseed` 都能把它清掉（`seed_pg_multi.sql` 开头 `DROP SCHEMA kb_demo CASCADE`）。

**Q17 在向导里为什么再也保存不出 40344 了？**
因为第 3 步先拦住了。09:15 起「校验没拿到结论」和「校验不通过」都让「下一步」不可点，而 101 张表
一自动校验就是 40344（`单连接器最多 100 张表，当前 101 张`），所以「101 张一路走到保存」这条路在界面上
不存在了。那句保存时的中文提示因此**只对直接调 `POST /connectors` 的调用方有意义**（脚本、集成）。
要在界面上把这条提示复现出来，看 §8.5 的 S1–S3 —— 它靠「降到 100 张拿真结论、发送前再改成 101 条」
才走得到，脚本里这两处模拟也写在那一节。

**Q18 §8.6 那三种状态，为什么非要断「结构」而不能只断文字？**
因为三句话都是中文句子，只断文字的话，只要页面上某处出现过这句话就算过——而第 3 步的行编辑器里
本来就有大段文案（`S9` 的「单连接器最多 100 张表，当前 101 张」、各个字段的错误提示）。结构断言把三件事
一起钉住：那句话必须是页脚按钮组的左兄弟（`fromFooter=true`）、按钮必须真带 `disabled`、行上红标数必须
是 `0 / 0 / 101`。`expected/readings-gate-20261211.md` 里那份原文就是这三行，改一个字都复现不出来。
