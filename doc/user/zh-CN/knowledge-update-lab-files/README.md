# 本地目录 / MinIO / WebDAV · 文件源知识更新示范实例

配套手册：《使用手册-本地目录MinIO与WebDAV三类文件源的知识更新》（第三至五章的每一处读数，这个包里都有一份能复跑的东西对应）。手册单独发放，不跟代码仓库走，所以这里不写相对链接。

这个实例要证明的不是「文件传上去了」，而是三件事：

1. **同一棵语料树铺到三个源上，读数不一样，而且差异可解释**——本地目录剪掉根级点目录（7 条），S3 与 WebDAV 不剪（8 条）。这一条差值是整套演练里最容易被误报成 bug 的地方。
2. **三类源共用同一套身份与账本**——改一份 `~1`、删一份 `-1` + 墓碑 7 天、改名 `+1 -1`，三个源逐字相同。
3. **「跳过」不是失败**——png 判 `unsupported`、37 MiB 的 csv 判 `large`，两者都不让这一轮变红，也都不重试。

全部读数跑在 151 测试环境上（`<平台地址>:19193`，镜像 `ragflow-x:test-20261211`）。

---

## 一、包里的东西

| 路径 | 是什么 | 入库 |
| --- | --- | --- |
| `seed/` | 那棵语料树（7 个文件，合计 2.7 KB）。`big.csv` 不在里面——它在远端用 `awk` 现生成，37 MiB 的东西没必要过 SSH | 是 |
| `expected/readings-files-20261212.md` | 30 条判据的真读数（人读版） | 是 |
| `expected/readings-files-20261212.json` | 同一份结论的机器版（每条带 `detail` 原文） | 是 |
| `bin/`（本机 `tmp/drill/` + `tmp/shot/`） | 跑这一套的脚本：`seed_files_151.sh`（铺场）、`files_usability.py`（演练）、`_fresh_connectors.py`（预览现场）、`files_readings_md.py`（读数渲染）、`files-shots.mjs`（截图）、`lablib.py`（平台客户端） | **否**（`.gitignore` 忽略 `bin/` 与 `tmp/`；脚本里有测试环境地址与口令，secret-scan 也不许它们进 `doc/`） |

截图不在包里：`doc/user/zh-CN/img/mu-files-01…16-*.png`，与手册同发（那 16 张 PNG 里有测试环境的地址与本机路径，不进源码树）。每张旁边的 `.txt` 文字快照留在跑它的机器上（`tmp/shot/files-text/`）。

`bin/` 不入库，所以这个包在新机器上需要从别处把脚本带过来；`seed/` 与 `expected/` 是自足的——光看它们也能复核手册里的每个数字。

## 二、语料树：每个文件都在证一件事

```
kb/
├── 01-travel-policy.md         2026 修订版差旅制度；末句「本规定的解释权归行政部…」是「整份读完」的证据
├── 02-onboarding.md            被改的那一份（改完要能检索到新句）
├── archive/01-travel-policy.md 与根目录同名、内容不同的旧版（住宿 450 vs 600）
├── forms/leave.csv             被改名的那一份（→ leave-2026.csv）
├── forms/travel.csv            被删的那一份（→ 墓碑 + 7 天）
├── attach/logo.png             74 字节，扩展名不在白名单 → unsupported
└── .hidden/secret.md           点开头的目录：本地目录剪掉、S3 与 WebDAV 照读
```

另外几样东西由脚本在远端造出来，不在 `seed/` 里：

| 对象 | 造法 | 证什么 |
| --- | --- | --- |
| `kb/big.csv`（37 MiB） | 远端 `awk` 生成 85 万行 | 25 MiB 上限 → `large` 跳过，且这一轮不变红 |
| `kb/.trash/secret.md` | 仅本地目录源埋（Docker 卷根级） | 本地目录**根这一级**的点目录整层剪掉（`out_of_scope`） |
| `other/README.md` | 仅 MinIO 埋（前缀之外） | 前缀决定边界：它不是这个源的东西 |
| `files/policies/`（兄弟目录） | 仅 WebDAV 埋 | 只认配置目录，兄弟目录不进钥匙 |

## 三、三个源的现场

| 源 | 配置 | 平台看到的键数 | 可入库 |
| --- | --- | --- | --- |
| 本地目录 | `root=/app/data/lab-files/kb`（宿主 `/data/ragflow-x-test/data/lab-files/kb`） | 7 | 5 |
| MinIO / S3 | `endpoint=http://127.0.0.1:9100`（容器网络内）、`region=us-east-1`、`bucket=lab-files`、`prefix=kb` | 8 | 6 |
| WebDAV | `base_url=<平台地址>:18084`、`path=/files/kb`、用户 `rgx` | 8 | 6 |

端点写容器网络里的 `127.0.0.1`，是因为连接器在**服务端**发起连接；S3 的 https 规则对 loopback 例外（否则本机 MinIO 根本连不上）。

## 四、30 条判据

每个源 10 条，编号 `<源>.<序号>.<名字>`，全部断言在 `files_usability.py` 里，全部读数在 `expected/readings-files-20261212.json`。

| # | 判据 | 判什么 |
| --- | --- | --- |
| 1 | `connect` | `POST /connectors/test` 200——连得上，且凭据够用 |
| 2 | `scope` | 预览的键集合**精确等于**期望：不少一条，不多一条（`published + unsupported + large`，且不含 `out_of_scope`） |
| 3 | `classify` | `unsupported` 只有那张 png；超大对象在预览里还记成 `added`（预览按扩展名判、不看大小） |
| 4 | `sample` | 试读 3 条：`failed=0`，至少 2 条读到正文，`01-travel-policy.md` 读到**末句**，`limit=6` 被 `400 / 40337` 拒绝 |
| 5 | `sync` | 首次同步 `+` 等于可入库数，`failed=0`，跳过明细点名 `large` 与 `unsupported` 各一条 |
| 6 | `retrieval` | 问源里的原话「一线城市住宿每晚不超过 600 元」，命中 |
| 7 | `same-name` | 同基名文档 2 篇（`…` 与 `…(1)`），且旧版那句也能检索到 |
| 8 | `edit` | 改 `02-onboarding.md` → `~1`，新句「入职第二周必须完成一次反诈培训」命中 |
| 9 | `delete` | 删 `forms/travel.csv` → `-1`，在服役文档数 −1，旧键墓碑 + `purge_after` |
| 10 | `rename` | `forms/leave.csv` → `leave-2026.csv` → `+1 -1`，旧键墓碑 |

判据 9、10 断言的是「同一轮里两个数同时出现」，不依赖具体时间戳——演练可反复跑。

## 五、跑一遍

脚本不在包里：它们写着测试环境的地址与平台账号口令，仓库的 secret-scan 不允许这种文件进 `doc/`（这是上一代实例就定下的约定）。运行者的机器上它们在 `tmp/drill/`（铺场、演练、读数渲染）与 `tmp/shot/`（截图）——`tmp/` 也在 `.gitignore` 里。下面按这些真实路径写。

在仓库根目录：

```bash
# ① 铺场（幂等；local / dav / s3 可单独指定，先清再铺，上一轮的改名不会残留）
bash tmp/drill/seed_files_151.sh all

# ② 演练（每个源重建数据集与连接器，跑 10 条判据；源侧会被改：删 travel.csv、改名 leave.csv）
set -a; source localenv/151-test/env.local; set +a
export LAB_API=http://<平台地址>:19193 LAB_ADMIN_PASSWORD="$ADMIN_PASSWORD" PYTHONIOENCODING=utf-8
python tmp/drill/files_usability.py            # → tmp/drill/files-<日期>.json

# ③ 再铺一次（把源侧还原成那棵干净的树——预览那几张图拍的是「第一次看到这个源」）
bash tmp/drill/seed_files_151.sh all

# ④ 预览用的三个一次性连接器（账本按连接器 id 隔离，空账本才看得见「新增 6」）
python tmp/drill/_fresh_connectors.py

# ⑤ 截图（带文本断言，少一句话就 exit 1）
NODE_PATH=<仓库>/web/node_modules FILES_ADMIN_PASSWORD="$ADMIN_PASSWORD" \
  node tmp/shot/files-shots.mjs                    # → doc/user/zh-CN/img/

# ⑥ 收走 ④ 建的东西（连接器 + 那个空数据集），现场回到演练留下的样子
python tmp/drill/_fresh_connectors.py --clean
```

为什么 ① 与 ③ 要各铺一次：**同一个现场要同时提供两种画面**。③ 之后的树是干净的，预览才看得见「新增 6 / 跳过 0」；② 的产物（运行历史里那几轮、文档列表、两行墓碑）留在账本里不受影响，因为那是历史。顺带一个坑：演练会把 `forms/travel.csv` 删掉、把 `forms/leave.csv` 改名，不重铺就直接截图，预览卡会诚实地告诉你「新增 5」——图和字对不上，但那是诚实的不一致。

为什么 ④ 要单独建连接器：预览数的是「这一轮会变什么」，同一个连接器同步过一次再看，新增就变成 0。新连接器 = 新账本 = 又是第一轮。它们只被预览/试读，从不同步，所以不写文档、不动游标。**同一个源在同一「租户 + 数据集」下只能绑一个连接器**（`409 / 41191`），所以 ④ 把它们挂在一个空数据集上。

⑤ 依赖 ② 的读数（连接器/数据集 id）和 ④ 的清单（`tmp/drill/fresh-connectors.json`），所以顺序不能换。

①③④⑤⑥ 合起来就是一条命令：`bash tmp/shot/_run_files_shots.sh`（它替你铺场、建一次性连接器、截图、再收走；② 得先跑过，它要读演练留下的 id）。只重拍最后两张时加参数：`bash tmp/shot/_run_files_shots.sh removed,retrieval`，这条路不铺场、不建连接器。

只跑一个源：`python .../files_usability.py --only local`（读数写 `-partial.json`）。

## 六、清理

1. 删除三个连接器（详情页 → 删除）。对话框默认只停同步、保留已入库文档；要连知识一起收掉，勾「同时下架它同步进来的文档」（→ 墓碑 + 7 天）。
2. 删除三个数据集（`文件源验收-*`）。
3. 源侧：本地 `rm -rf`、`mc rm --recursive` 桶前缀、删 WebDAV 子目录。

演练脚本每次都会先删同名数据集再重建，所以留着现场不影响下一轮。
