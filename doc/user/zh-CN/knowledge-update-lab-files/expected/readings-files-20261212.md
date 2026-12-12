# 三类文件源知识更新 · 实测读数（20261212）

同一棵 `kb/` 语料树铺到三个源上，每个源 10 条判据，共 30 条，失败 0 条。

- 生成时间：2026-12-11T22:32:14
- 机器版（每条带完整 `detail`）：`readings-files-20261212.json`
- 演练脚本：`tmp/drill/files_usability.py`（读数由它写出，本文件只是渲染；脚本不随包入库）

## 一、一页读数

| 源 | 连接器 | 这一轮看到 | 预览 +/~/=/删 | 试读 | 首同步 + | 删除 | 改名 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 本地目录 | `80eb6f8d657248fcad7a5837f2a870d2` | 7 条 | 6/0/0/0 | 3 条 | 5 | -1；在服役=4 篇（原 5）；墓碑=tombstone purge_after=2026-12-18T14:25:19.424227Z can_restore=False | +1 -1（一次改名记成两条）；旧键墓碑=tombstone |
| MinIO / S3 | `e8c7f30a975b43d2906c5c6ddf3be82b` | 8 条 | 7/0/0/0 | 3 条 | 6 | -1；在服役=5 篇（原 6）；墓碑=tombstone purge_after=2026-12-18T14:28:35.444767Z can_restore=False | +1 -1（一次改名记成两条）；旧键墓碑=tombstone |
| WebDAV | `d07dac3a0f18475199caeee0c79e97d8` | 8 条 | 7/0/0/0 | 3 条 | 6 | -1；在服役=5 篇（原 6）；墓碑=tombstone purge_after=2026-12-18T14:31:20.594291Z can_restore=False | +1 -1（一次改名记成两条）；旧键墓碑=tombstone |

三个源的差值只有两处：一是本地目录比另外两个少一条（根级点目录 `.hidden/` 被剪掉），因此可入库 5 对 6、首同步 `+5` 对 `+6`、删除后在服役 4 篇对 5 篇；二是 WebDAV 试读的第 3 条是 `big.csv`（`不下载:large`），而本地目录与 S3 按字典序前三条都是正文——服务端的返回顺序不同，不是规则差异（手册 1.3 有专门一句）。其余读数逐字相同——身份、账本、删除闭环不区分源类型。

## 二、本地目录（10 条）

| 判据 | 结论 | 读数 |
| --- | --- | --- |
| `local.1.connect` | PASS | POST /connectors/test -> 200 |
| `local.2.scope` | PASS | 7 条；缺=无；越界=无（根目录下一级的 .hidden/ 与 .trash/ 被整层剪掉） |
| `local.3.classify` | PASS | unsupported=['attach/logo.png']；预览的added=6 skipped=0；超大对象在预览里被记成 added=True（同步时才按 25 MiB 判 large） |
| `local.4.sample` | PASS | 3 条（read=3 failed=0）：['正文', '正文', '正文']；01-… 读到末句=True（395 字）；limit=6 -> 400 code=40337 |
| `local.5.sync` | PASS | run +5 ~0 -0 =2 !0（期望 +5）；skipped_items=[('attach/logo.png', 'unsupported'), ('big.csv', 'large')]；在服役的文档=5 篇 |
| `local.6.retrieval` | PASS | 问「一线城市住宿每晚不超过 600 元」片段=6 命中=True |
| `local.7.same-name` | PASS | 同基名的文档=2 篇：['01-travel-policy(1).md', '01-travel-policy.md']（引擎给重复名字加 (1)）；旧版那句命中=True |
| `local.8.edit` | PASS | run ~1 !0；新句「入职第二周必须完成一次反诈培训」命中=True |
| `local.9.delete` | PASS | run -1；在服役=4 篇（原 5）；墓碑=tombstone purge_after=2026-12-18T14:25:19.424227Z can_restore=False |
| `local.10.rename` | PASS | run +1 -1（一次改名记成两条）；旧键墓碑=tombstone |

## 三、MinIO / S3（10 条）

| 判据 | 结论 | 读数 |
| --- | --- | --- |
| `s3.1.connect` | PASS | POST /connectors/test -> 200 |
| `s3.2.scope` | PASS | 8 条；缺=无；越界=无（前缀之外的 other/README.md 不进钥匙；S3 没有点开头目录的规则，.hidden/ 照读） |
| `s3.3.classify` | PASS | unsupported=['kb/attach/logo.png']；预览的added=7 skipped=0；超大对象在预览里被记成 added=True（同步时才按 25 MiB 判 large） |
| `s3.4.sample` | PASS | 3 条（read=3 failed=0）：['正文', '正文', '正文']；01-… 读到末句=True（395 字）；limit=6 -> 400 code=40337 |
| `s3.5.sync` | PASS | run +6 ~0 -0 =2 !0（期望 +6）；skipped_items=[('kb/attach/logo.png', 'unsupported'), ('kb/big.csv', 'large')]；在服役的文档=6 篇 |
| `s3.6.retrieval` | PASS | 问「一线城市住宿每晚不超过 600 元」片段=6 命中=True |
| `s3.7.same-name` | PASS | 同基名的文档=2 篇：['01-travel-policy(1).md', '01-travel-policy.md']（引擎给重复名字加 (1)）；旧版那句命中=True |
| `s3.8.edit` | PASS | run ~1 !0；新句「入职第二周必须完成一次反诈培训」命中=True |
| `s3.9.delete` | PASS | run -1；在服役=5 篇（原 6）；墓碑=tombstone purge_after=2026-12-18T14:28:35.444767Z can_restore=False |
| `s3.10.rename` | PASS | run +1 -1（一次改名记成两条）；旧键墓碑=tombstone |

## 四、WebDAV（10 条）

| 判据 | 结论 | 读数 |
| --- | --- | --- |
| `dav.1.connect` | PASS | POST /connectors/test -> 200 |
| `dav.2.scope` | PASS | 8 条；缺=无；越界=无（配置目录之外的兄弟目录（policies/）不进钥匙；WebDAV 没有点开头目录的规则） |
| `dav.3.classify` | PASS | unsupported=['attach/logo.png']；预览的added=7 skipped=0；超大对象在预览里被记成 added=True（同步时才按 25 MiB 判 large） |
| `dav.4.sample` | PASS | 3 条（read=3 failed=0）：['正文', '正文', '不下载:large']；01-… 读到末句=True（395 字）；limit=6 -> 400 code=40337 |
| `dav.5.sync` | PASS | run +6 ~0 -0 =2 !0（期望 +6）；skipped_items=[('big.csv', 'large'), ('attach/logo.png', 'unsupported')]；在服役的文档=6 篇 |
| `dav.6.retrieval` | PASS | 问「一线城市住宿每晚不超过 600 元」片段=6 命中=True |
| `dav.7.same-name` | PASS | 同基名的文档=2 篇：['01-travel-policy(1).md', '01-travel-policy.md']（引擎给重复名字加 (1)）；旧版那句命中=True |
| `dav.8.edit` | PASS | run ~1 !0；新句「入职第二周必须完成一次反诈培训」命中=True |
| `dav.9.delete` | PASS | run -1；在服役=5 篇（原 6）；墓碑=tombstone purge_after=2026-12-18T14:31:20.594291Z can_restore=False |
| `dav.10.rename` | PASS | run +1 -1（一次改名记成两条）；旧键墓碑=tombstone |

## 五、失败项

无。30 条全绿。
