# 保存上限读数（S1–S3）· 2026-12-11 11:04

对象：`http://<平台地址>:19193`；源库 schema `lab_burst`（101 张表，自建自删）；数据集「lab-保存上限验收」（跑完删掉）。

**3/3 PASS**

| 用例 | 读数 |
| --- | --- |
| S1.verdict-unlocks-next | PASS · 校验应答 ['400', '200'] | 已选 100/101=True | 下一步可点=True（取消的是 t101） |
| S2.refusal-is-chinese-toast | PASS · 400 {"code":40344,"message":"connector table count exceeds the limit: 101 \u003e 100","trace_id":"04cdc3f6-41a3-4047-a9f | toast=1 条 type=error 在 toaster 里=True 向导内联错误条=0 |
| S3.nothing-written | PASS · 向导还在=True | 数据集里连接器数=0 |

## 原文

* 两次校验应答：400 http://<平台地址>:19193/api/v1/connectors/tables/validate / 200 http://<平台地址>:19193/api/v1/connectors/tables/validate
* 保存应答：`400 {"code":40344,"message":"connector table count exceeds the limit: 101 \u003e 100","trace_id":"04cdc3f6-41a3-4047-a9f3-e70505125dc8"}`
* 提示条结构：`toasts=1 type=error inToaster=True inlineAlertsInDialog=0`
* 提示条文本：一张连接器最多 100 张表，请拆成两个连接器，或先只绑用得上的表
* 被拒后：向导还在=True，数据集里连接器数=0

## 这条用例里哪两处是模拟的

1. 第 3 步把勾选从 101 张降到 100 张——否则闸不会松开，向导走不到第 5 步。
2. 点「新建连接器」之前把请求体 `spec.tables[]` 复制到 101 条——等价于一个绕开界面的调用方。

服务端的 `400 / 40344` 与界面上那句中文都是真的；造出来的只有请求里的条数。
