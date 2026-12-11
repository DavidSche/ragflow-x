# 删除语义读数 · 保留 / 一并下架（14/14 PASS）· 2026-12-11 20:09

对象：`http://<平台地址>:19193`（`rgx-test-app`，镜像 `ragflow-x:test-20261211`，前端 `index-Bux-yuqY.js`，mode=engine）
脚本：`tmp/drill/delete_semantics.py`（后端语义，14 条判据）、`tmp/shot/delete-shots.mjs`（界面 4 张截图 + 文案断言）
机读读数：`expected/readings-delete-20261211.json`
截图：`expected/shots-delete-20261211/`（4 张 PNG + 每张的页面文本 `*.txt`）

这份记录回答六类源演练留下的两个待拍板项（`readings-six-20261211.md` 的 A 与 B）现在是什么行为。

## 两种删除，两条链

**默认（不勾）——只停同步，文档留下**

```
DELETE /api/v1/connectors/:id                        → 200
  账本行                                  13 → 0（前缀整批清掉）
  数据集 freshness 里属于它的行              → 0
  整个数据集 needs_review 行                → 0（幽灵待复核没了）
  在线文档                                 13 → 13（一篇没动）
  问源里的原话「进入受限空间前必须完成氧含量」   → 命中
```

**勾「同时下架它同步进来的文档」**

```
DELETE /api/v1/connectors/:id?withdraw_documents=true → 200
  它的 10 行账本                            → 全部 tombstone（保留 7 天观察期与 purge 记账）
  active / parsing / needs_review 行         → 0
  在线文档                                 13 → 3（它的 10 篇下线，一篇不剩）
  问 articles 那句原话                       → 未命中
  问旁观者的「冬季安全生产大检查」             → 命中（同一个数据集里，别人的 3 篇一篇没动）
  旁观者的行                               3 → 3，状态 ['active']（没有墓碑）
```

「旁观者」不是摆设：同一个数据集里再挂一个只同步 `kb_demo.kb_sop_notices` 的连接器，用来证明前缀清理与下架都**只碰自己那一段** `source_key`
（`connector:<id>:`）——`rgx_src` 里的下划线是 `LIKE` 的通配符，所以清理用 `substr(source_key,1,n)=` 精确比对，判据里也有这条的反例。

## 每条判据是什么

| id | 断言 | 实测 |
| --- | --- | --- |
| `keep.1.seeded` | 同步后它自己的 freshness 行=13、在线文档=13 | 13 / 13 |
| `keep.2.deleted` | `DELETE /connectors/:id` → 200 | 200 |
| `keep.3.no_ghost_rows` | 删后 freshness 里属于它的行=0 | 0 |
| `keep.4.no_needs_review_ghost` | 整个数据集 `needs_review` 行=0 | 0 |
| `keep.5.documents_stay_online` | 在线文档数不变 | 13 → 13 |
| `keep.6.still_retrievable` | 删绑定后仍问得到源里的原话 | 命中 |
| `withdraw.1.seeded` | 目标 10 行/10 篇、旁观者 3 行/3 篇、在线共 13 | 一致 |
| `withdraw.2.deleted` | `DELETE ?withdraw_documents=true` → 200 | 200 |
| `withdraw.3.no_live_rows` | 下架后没有 active/parsing/needs_review 行 | `{'tombstone': 10}` |
| `withdraw.4.tombstoned` | 墓碑行数=原有行数（观察期与 purge 记账要在行上） | 10 / 10 |
| `withdraw.5.documents_offline` | 它的 10 篇全下线，旁观者 3 篇全在（按引擎文档 id 集合比，不比总数） | 13 → 3 |
| `withdraw.6.not_retrievable` | 下架后问 articles 那句原话未命中 | 未命中 |
| `withdraw.7.witness_still_retrievable` | 同一数据集里旁观者那句仍命中 | 命中 |
| `withdraw.8.witness_rows_untouched` | 旁观者行数与状态原样 | 3 → 3，`['active']` |

## 界面：这一问在哪里、默认是什么

| 截图 | 断言 |
| --- | --- |
| `del-01-confirm-default` | 列表行「删除」→ 确认框写着连接器名、「已入库文档默认保留」、勾选项「同时下架它同步进来的文档」及「7 天观察期」说明，勾选默认**未打勾** |
| `del-02-confirm-checked` | 打勾后多出「立即从检索下线」 |
| `del-03-detail-confirm` | 详情页的删除按钮弹出同一个框、同一个默认 |
| `del-04-preview-hint` | 预览面板副标题点明「表状源每张表只读一页，文件源整份读完」 |

勾选是**每一次删除各自的决定**：关掉再打开会回到未打勾，不会替下一次删除记住上一次的答案。

## 界面这一轮抓到的第三个缺陷（已修）

删列表行时点「删除」，页面会**跳到详情页**、确认框跟着页面一起消失——列表上的删除从来没生效过，而看起来像是"正常地跳转了"。
根因：连接器列表整行可点（点哪儿都进详情页），动作区没有把点击挡住。修法是在动作区容器上 `stopPropagation()`（与数据集列表同一写法），
截图脚本 `del-01` 现在同时断言"弹窗出现后 URL 仍停在 `#/connectors`"。列表行的预览 / 同步 / 启停按钮受同一个根因影响，一并修好。

## 复跑方法

```bash
cd <repo>
set -a; source localenv/151-test/env.local; set +a

# 后端语义（14 条；DEL_RUN 可固定数据集后缀便于复现某一次）
LAB_API=http://<平台地址>:19193 LAB_ADMIN_PASSWORD="$ADMIN_PASSWORD" \
LAB_PG_HOST=<平台地址> LAB_PG_PORT=5433 LAB_PG_PASSWORD="$DB_PASSWORD" \
PYTHONIOENCODING=utf-8 DEL_RUN=20261211B python tmp/drill/delete_semantics.py

# 界面 4 张 + 文案断言（读 tmp/drill/readings-20261211.json 里的连接器）
NODE_PATH=$PWD/web/node_modules DEL_ADMIN_PASSWORD="$ADMIN_PASSWORD" node tmp/shot/delete-shots.mjs
```

脚本会自建带 `DEL_RUN` 后缀的数据集与连接器（`删除语义-保留-*`、`删除语义-下架-*`、`删除语义-witness`），每跑一次删旧建新；
它不断言"库里一篇不多"，所以复用旧数据集不会让判据假绿——除了一处：`withdraw.5` 比的是引擎文档 id 集合，不是总数。
