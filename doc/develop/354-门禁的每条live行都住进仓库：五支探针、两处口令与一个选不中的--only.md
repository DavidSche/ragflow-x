# 354 门禁的每条 live 行都住进仓库：五支探针、两处口令，与一个选不中的 `--only`

2026-12-02。doc/304 的 E192 记的是两条 `tmp/` 行，实际清点下来是**五条**：两条在 `tmp/`，
三条在 `localenv/probes/`。两个目录都被 `.gitignore` 忽略，所以在任何干净克隆上，
`scripts/release-gate/suites.tsv` 的这五行都是 `MISSING` —— 而 `MISSING` 意味着门禁
`INCOMPLETE`，不是「这行不重要」。

上一轮（doc/353）把 lint 清零之后的工作面就剩这一块：**release 画像的 live 层仍然只在这台机器上成立**。
`always` 画像的六行早在 doc/337 就搬进仓库了，`release` 画像的这几行没有跟上来。

---

## 1. 先说清楚「搬」到底改了什么

搬文件本身是 `cp`，真正要改的是这些文件**为什么只能在一个人机器上跑**。逐条：

| 症状 | 五支探针的具体形状 | 改成 |
| --- | --- | --- |
| 口令写死在源码里 | `ui_validate_probe.mjs` 的 `PASSWORD = process.env.RGX_PASSWORD \|\| "RgxTest#2026a"` | 只读 `RGX_PASSWORD` / `RGX_VERIFY_PASSWORD`，缺失 `exit 2` |
| 口令从开发机文件读 | `agent_live_verify.py`、`report_live_verify.py`、`report_p2_surface_verify.py` 的 `read_admin_password()` 会打开 `localenv/151-test/env.local` 找 `ADMIN_PASSWORD=` | 删掉整条回落；`--password` 只给手工单跑用 |
| 没给地址就默认打某台盒子 | `DEFAULT_BASE = os.environ.get("RGX_VERIFY_BASE", "<一台盒子的地址>")` | 默认空串 + `require_base()`，缺失 `exit 2` |
| 目录层级变了 | 探针里 `REPO = dirname^3(__file__)`（`localenv/probes/x.py` → 仓库根） | `dirname^4`（`scripts/release-gate/live/x.py` → 仓库根） |
| 证据目录各写各的 | `report_p2_surface_verify.py` 固定写 `tmp/p2-smoke-<stamp>/` | 先读门禁给的 `EVIDENCE_DIR`，手工跑才回落到 `tmp/` |

最后一条值得单独说：门禁的 `run_suite` 是 `EVIDENCE_DIR="$ev" bash -c "$cmd"`，
所以仓库版探针把证据写进门禁报告的 `evidence/<id>/` 里，跟 `summary.json` 一起被归档。
此前它写 `tmp/`，**报告里那一行 PASS 背后没有可点的证据**。

---

## 2. 一个真洞：`--only` 不认识 live 行

改完 `suites.tsv` 要验证，第一反应是单跑一行：

```bash
bash scripts/release-gate.sh --tier live --profile release --only live.api.agent-validate
```

结果是 `exit 2`：

```
release-gate: --only names no check in this file: live.api.agent-validate
  ids are matched exactly and completely (no prefixes, no fuzzy match) — doc/304 §4 E98.
```

原因不是笔误。`known_ids()` 的规则①写得很清楚——**id 集从声明里派生，不再手打一遍**：

```bash
known_ids() {
  grep -oE '^[[:space:]]*run_(check|suite)[[:space:]]+"[^"]+"' "$SELF" | sed -E 's/.*"([^"]+)"$/\1/' | grep -v '\$'
}
```

它从**本文件**里解析 `run_check` / `run_suite` 的声明。但 live 行的 id 不在本文件里，
它们在 `suites.tsv` 的第一列——`run_suite "$sid"` 是变量，被 `grep -v '\$'` 正确地排除了
（这一行确实不是一个 id，它是十二个）。

于是形成闭环：**一条 live 行不能被单独选中 ⇒ 改它的唯一验证方式是跑全部十二行**（约 13 分钟，
还要引擎、代理、部署同时活着）。这不是「不方便」，这是「改一行 live 套件没有便宜的判据」，
而便宜的判据是让这类改动发生的前提。

修法是把清单也算进派生的 id 集：

```bash
    # Live suites are declared in a manifest, not in this file. Rule ① says the id set is
    # derived, not typed twice — and the manifest is where those ids are declared.
    awk -F'\t' '$1 ~ /^[a-z]/ && NF >= 5 { print $1 }' \
      "$ROOT/scripts/release-gate/suites.tsv" 2>/dev/null
```

规则①因此仍然成立：id 只有两个声明处（脚本的 `run_*` 调用、清单的行），`known_ids()` 两处都读，
没有第三处手打。改完当天就用了它五次——每一行搬移都是单跑的。

---

## 3. 一个静默陷阱：CRLF 让锚点「没匹配」，而断言救了它

搬移脚本按锚点做替换。`agent_live_verify.py` 是 LF，三处锚点全中；`report_live_verify.py`
是 **CRLF**（2408 行 CRLF、5 行 LF-only），同一个锚点一处在也不匹配。

如果脚本写成「找不到就跳过」，结果会是：文件复制过去了，`read_admin_password` 的
`env.local` 回落**还在**，而唯一的症状是「门禁在别人的机器上能跑，口令仍然从我的
`localenv` 里读」。这种残留很难在读数里看见——它只在口令轮换那天变成红。

脚本对每个锚点都 `assert s.count(old) == 1`，所以它当场停在一个 `AssertionError` 上，
而不是悄悄少改一处。两次修：

1. 读文件用**通用换行**（`newline=None`，CRLF → `\n`），写文件固定 `\n`（仓库其余脚本都是 LF）；
2. 锚点断言从「至少改到」收紧到「**恰好**一处」——`count == 1` 同时挡住「没找到」和「找到两处」，
   后者说明我理解的形状是错的。

---

## 4. 降级可以，但名字必须跟着降级

`ui_validate_probe.mjs` 有一处判断用的是「引擎里哪些数据集真能嵌入」：

```js
if ((d.embedding_model || "").includes("@") && (d.document_count || 0) > 0) usable.add(d.id);
```

引擎凭据（`RGX_ENGINE` / `RGX_ENGINE_KEY`）在门禁里是**可选**的：有的部署不开放引擎 API。
此前它读 `tmp/.ragflow_key`，读不到就返回空集，于是

```js
check("a runnable knowledge base is available", dataset !== undefined && usable.has(dataset));
```

在**没有**引擎凭据的时候必然红——而这条红的含义是「我没问引擎」，不是「部署坏了」。

这里有两种糊法，都不采用：

- 把 `usable.has()` 去掉 → 健康部署上也永不红，断言变成空转；
- 没有凭据就 SKIP 这条 → 跳过不是通过，报告会显得比实际更强。

采用的写法是**把断言按能力分成两条，各自用自己的名字**：

```js
if (canJudgeEngine) {
  check("a runnable knowledge base is available", dataset !== undefined && usable.has(dataset), dataset);
} else {
  check("a knowledge base is selected", dataset !== undefined, `${dataset} (engine not asked: …)`);
}
```

没有凭据时报告里出现的是 `a knowledge base is selected` —— 它弱、但它真；有凭据时出现
`a runnable knowledge base is available` —— 它强、也真。**一条断言的名字是它自己的适用范围**，
把两件事压在一个名字上，就等于让「我没问」冒充「我问了，是绿的」。

---

## 5. 副本策略：仓库是权威源，旧副本改名归档

`localenv/probes/` 里这三支被文档大量引用（doc/288、293、295–298 的读数都写着这个路径）。
删掉它们会让那些文档指向不存在的文件；留着不管，就会出现两份逐渐分叉的探针——
一边删了口令回落，一边还带着，谁改哪份全凭记忆。

处置和 doc/337 的 `tmp/model_proxy.mjs` 一样：**移动，不删除**。

- 三支旧副本移到 `tmp/attic-probes/`（`tmp/` 被忽略，永不入库，也不会被误跑）；
- `tmp/verify_agent_validate.py` / `tmp/ui_validate_probe.mjs` 直接删（它们没有文档引用，`tmp` 就是垃圾箱）；
- `localenv/probes/README.md` 写一张「旧位置 → 现在」的对照表，并说明**不要再改旧副本**，以及
  本目录剩下的三支（`ragflow_compare_live.py`、`weknora_compare_live.py`、
  `rc3_searchapp_completion_probe.py`）为什么**不该**进仓库——它们打的是别的产品，不是被测部署。

判断标准只有一条：**门禁引用的脚本必须在仓库里**；不进仓库的脚本必须不被门禁引用。

---

## 6. 读数

搬移后逐行单跑（`--tier live --profile release --only <id>`，对 151 测试环境，
引擎 `:8001`、代理 `:18081/:18082` 在跑）：

| 套件 | 名称 | 用时 | 结果 |
| --- | --- | --- | --- |
| `live.api.agent-validate` | `agent_validate.py` | 9 s | PASS 14/14 |
| `live.ui.agent-validate` | `ui_agent_validate_probe.mjs` | 29 s | PASS |
| `live.api.agent-chain` | `agent_live_verify.py` | 5 s | PASS |
| `live.api.report-surface` | `report_p2_surface_verify.py` | 8 s | PASS |
| `live.api.report` | `report_live_verify.py` | 359 s | PASS |

单跑的输出形如 `RELEASE GATE: INCOMPLETE required 1/3 passed` —— 这是**对**的：
`--only` 是调试工具，被摘掉的行记 `SKIP`，于是整体 `INCOMPLETE`、`releasable: no`。
一个只跑了一行的报告不能替发版说话，这一点门禁守住了（该行的 `PASS` 本身仍是可信的）。

`suites.tsv` 现在 12 行全部满足「脚本列 = `scripts/release-gate/live/…`、命令里用 `$GATE_SUITE`」：

```
live.api.dataflow-validate           scripts/release-gate/live/dataflow_validate.py
live.ui.dataflow                     scripts/release-gate/live/ui_dataflow_probe.mjs
live.api.freshness-contract          scripts/release-gate/live/freshness_contract.py
live.ui.freshness-panel              scripts/release-gate/live/ui_freshness_probe.mjs
live.api.change-events-contract      scripts/release-gate/live/change_events_contract.py
live.ui.change-events                scripts/release-gate/live/ui_change_events_probe.mjs
live.preflight.model-gateway         scripts/release-gate/live/model_gateway_precheck.py
live.api.agent-validate              scripts/release-gate/live/agent_validate.py
live.ui.agent-validate               scripts/release-gate/live/ui_agent_validate_probe.mjs
live.api.agent-chain                 scripts/release-gate/live/agent_live_verify.py
live.api.report                      scripts/release-gate/live/report_live_verify.py
live.api.report-surface              scripts/release-gate/live/report_p2_surface_verify.py
```

---

## 7. 仍然成立的两条边界

**① `localenv/probes` 与 `tmp/` 里的东西进了 `scripts/release-gate/live/`，它们就成了产品的一部分。**
搬进来之后 `secret-scan` 会扫它们、`gofmt` 不管它们但 `s01` 会看它们、读者会以为它们被测过。
所以搬移时把内网地址全删干净（`grep 192.168` 为 0 命中），而不是「先搬进来再说」。

**② 三支报告/智能体探针没有 `--selftest`。**
`always` 画像的四支契约套件有自检（喂坏载荷证明自己会红），这三支没有——它们的「红」靠真机。
这不是本轮新增的债，但它在同一个位置：**一条只能靠真机证明自己会红的断言，在没有真机的地方等于不存在**。
要补的话形状是明确的（把 `expect` 换成可注入的校验器 + 一组坏载荷），成本约为每支半天；
记在这里，不当成已完成。

---

## 8. 数字账

| 项 | 数 |
| --- | --- |
| 搬进仓库的 live 探针 | 5 个文件（3 `.py` 大件 + 1 `.py` + 1 `.mjs`） |
| `suites.tsv` 改动的行 | 5 行（脚本列 + 命令列各 5 处）|
| 删除的写死/回落口令 | 5 处（`ui_validate_probe.mjs` 硬编码 1；`env.local` 读口令回落 4 段）|
| 删除的内网默认地址 | 3 处（`DEFAULT_BASE` ×2、`BASE` ×1）|
| `scripts/release-gate.sh` 改动 | `known_ids()` +8 行（含 5 行注释） |
| 单跑验证次数 | 5（每行一次，全部 PASS，最长 359 s） |
| 新增仓库内 live 字节 | 约 224 KB |
| lint 影响 | 0（无 Go 改动） |

---

## 9. 这一轮真正学到的一句话

前一轮（353）的结论是「编译器证明不了你调用了什么」；这一轮的结论是它的一半：

**门禁证明不了它在你的机器上读过什么。** 一条 `PASS` 只说明「这次运行里，`suites.tsv` 那一行指向的文件存在、
退出码为 0」。文件在 `tmp/`（被忽略）还是在 `scripts/`（入库），对这一次运行毫无区别——
区别出现在「别人跑同一份 `suites.tsv`」的那一刻，而那一刻的读数是 `MISSING ≥ 1 ⇒ INCOMPLETE`，
它比 `FAIL` 更难解释，因为它看起来像环境问题。

---

## 10. 第二天早上：干净克隆把六条「文档守卫」掀翻了

搬完、`--only` 修好、五条 release 行逐条 PASS、`s12.gate-selftest` 也绿，本机看起来齐了。
但门禁的另一半是 CI，而 CI 的地形与本机不同：**它是干净克隆，`doc/` 里只有被 admit 的那几个文件。**
push 之后 CI 立刻给了三个红（`go-build` 的 ubuntu 单测、`changed-coverage-gate`、Integration），
三个红由同一个原因造成，而且它在日志里表现为完全不同的样子。

### 10.1 五个测试名

```
--- FAIL: TestSpecTestNamesResolve                    doc/specification 里 0 个测试名，floor 40
--- FAIL: TestDocumentSymbolAnchorsResolve            只有 2 个符号锚点，floor 34
--- FAIL: TestDocAnchorsDoNotGrow                     baseline says N, found 0（29 个文件）
--- FAIL: TestOBS_003_PrometheusAlertRulesMatch…      runbook stat 失败
--- FAIL: TestCompilationRecoveryRunbookLocks…        open ../../doc/operations/runbooks/… no such file
```

前三个在 `internal/engdocs`，后两个在 `internal/obs`，但它们的入口是同一句话：

```go
if !engdocs.PresentFromWorkingDirectory() {
    t.Skip(engdocs.SkipReason)   // 「工程文档不在 checkout 里」
}
```

也就是说：这五个测试**本来就有**干净克隆上的退路，`SkipReason` 的注释甚至已经写明了
「不能让发布仓库变成没人能修的红」。为什么没走退路？

### 10.2 判据是目录，而目录先到了

```go
func Present(root string) bool {
    info, err := os.Stat(filepath.Join(root, "doc", "develop"))
    return err == nil && info.IsDir()
}
```

2026-11-28 的政策是「文档逐个 admit」：`doc/specification/**` 与 `doc/user/**` 长期入仓，
实现档案（`doc/develop/**`）默认不入仓、要单独决定某一份要不要进。这一轮我们 admit 了 353 与 354，
于是 CI 的检出里有 `doc/develop/353-…md` 和 `doc/develop/README.md`——**目录存在了**。

`Present()` 说的是「`doc/develop` 这个目录在不在」，它被读成了「作者那棵树在不在」。
两者在 2026-11-28 之前是同一件事，之后不是了。于是五个守卫全部以为自己在一台作者的机器上，
去读那些根本不在的文件。

**能被一次 admit 改真的判据不是判据。** 判据要指向「它要读的那棵树」，而不是「那棵树最外层的一个名字」。

### 10.3 修法：判据改成「两部分目录都在」

```go
for _, rel := range []string{"doc/develop", "doc/operations/runbooks"} { … }
```

包里本来就把工程文档树写成三部分（`doc/develop`、`doc/operations/runbooks`、`doc/<NNN>-*.md`）。
第三部分在这棵树里不是一个稳定的形状（编号文档住在 `doc/develop/` 里面，`doc/` 根下没有），
所以拿它当哨兵会**在作者本机也判 false**——第一版就是这么写的，`TestPresentTracksEngineeringDocTree`
当场 skip 了，等于把本机门禁一并关掉。最后只要求两个目录：

| 树 | 之前 | 之后 |
| --- | --- | --- |
| 作者本机（有 `doc/develop` + `doc/operations/runbooks`） | present | present |
| CI 干净克隆（只有 `doc/develop/353`、`354`、`README.md`） | **present（错）** | absent → 五个测试 skip |
| `t.TempDir()` | absent | absent |

反例进了测试：造一棵只有 `doc/develop` 的树，`Present` 必须 false——这就是 CI 的形状。
**一个洞如果在 CI 上红过，它的反例就该住进单元测试，而不是住在「记住别再这么写」里。**

### 10.4 顺手暴露的三笔债

修完 `Present`，同一批测试里另外两条红露出来，都是真的：

1. **债表在说谎。** `internal/engdocs/live_suite_scripts_debt.json` 里还列着本轮已经搬进仓库的五条路径。
   它的守卫（`TestLiveSuiteScriptsAreEitherTrackedOrDeclaredDebt`）从两个方向咬：未跟踪且未申报 → 红；
   **已跟踪却还在表里 → 也红**（「一张会说谎的债表和没有债表没区别」）。清空 `untracked`，
   把「为什么空」写进 `why`，顺带把清单行数地板从 7 提到 12。
2. **第三处口令。** 本轮说「两处写死的口令删掉了」，`s16.probes-selfcheck` 的凭证走查
   （58 个 tracked 脚本）在搬进来的 `agent_live_verify.py` 里抓到第 40 行
   `VERIFY_PASSWORD = "Verify#2026a"`——搬之前它住在 `localenv/probes/`，不在走查范围里，
   所以没人看得见；**搬进仓库的那一刻它就成了产品的一部分**，也就成了 s16 的真命中。
   改成只从 `RGX_VERIFY_PASSWORD` / `RGX_PASSWORD` / `--password` 取值（`main` 把后者写回模块常量），
   缺失时 `exit 2`。这一条正好证明「搬移不是 `cp`」不是一句口号：走查的覆盖面变了，读数也变了。
3. **353 自己带了一个行号锚点。** `testing.go` 加冒号再跟行号 `1464` 被 `TestDocAnchorsDoNotGrow` 读成 `file:line`，
   而新锚点必须是符号锚点。改成描述同一件事的文字。这不是本机漏跑——本机当时也红，
   只是它排在 `go test ./...` 的输出末尾，被「测试全绿」这句话盖过去了。

### 10.5 读数

| 项 | 读数 |
| --- | --- |
| CI `0f8ab19` 的失败 job | 3（`go-build` ubuntu 单测、`changed-coverage-gate`、Integration） |
| 其中与本轮无关的 job | `go-lint`：**success**（353 的「待验证」一格就此填上） |
| 失败测试 | 5 个，2 个包 |
| 三红共用的原因 | 1 个：`Present()` 的判据 |
| 本机重跑（作者树） | `internal/engdocs`、`internal/obs` 均 ok |
| 干净树重跑（`git worktree add` + 只含 tracked 文件） | 两包均 ok（正是 CI 的形状） |
| 该阴影下带 `doc/` 引用的包 | 8 个包逐个跑过，全绿 |
| 搬移之后 `s16.probes-selfcheck` 抓到的新命中 | 1（`agent_live_verify.py` 的第三处写死口令） |
| CI `63b9c57` | CI **success**（含 macOS `go-build`）、Integration **success**（含 race gate）、API contract **success** |
| `--tier static` 复跑 | 35/36（唯一红是 `s07.go-test-all` 的 `link.exe: paging file is too small`，机器资源；单包复跑 ok） |
| `git archive` 验证的坑 | 无 `.git` ⇒ `git ls-files` 全 false ⇒ 假红；**worktree 才是干净克隆的形状** |

### 10.6 一句话

上一节说「门禁证明不了它在你的机器上读过什么」。这一节补上更难受的一半：

**门禁也证明不了「它读的那棵树在不在」——如果那个判据是「目录存在」的话。**
文档可以一份一份地进来，目录却只能从无到有一次；于是目录成为一个只会说「是」的判据。
判据要长在它要断言的东西上：不是 `doc/develop` 这个名字，而是「这两个目录都在」。
