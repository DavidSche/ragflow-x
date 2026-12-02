#!/usr/bin/env python
# -*- coding: utf-8 -*-
"""live.preflight.model-gateway — 模型端点先答一声，再去问它们要答案。

2026-12-02 的 v0.7.2 门禁是这样的：57 行里 4 行红，分别是
`live.api.agent-validate`（502/50289 agent completion failed）、`live.ui.agent-validate`、
`live.api.report`、`live.api.report-surface`（后两条「解析失败」）。四条红的真正原因只有一句，
藏在 `ragflow-stack-ragflow-cpu-1` 的日志里：

    Post "http://<工作站>:18081/v1/embeddings": dial tcp ...: connect: connection refused

也就是说：**四行红，一个原因，而这个原因不在任何一行的 log 里**。要把它拼出来必须
（a）知道 report 那两行的解析是靠向量端点，(b) 知道向量端点在本应用之外，（c）去翻引擎日志。
这一行把这一步变成一次可数的读数：**在跑那些套件之前，先问一遍「这次部署配置的模型端点答不答」**。

判据刻意粗糙，因为要回答的问题也粗糙：
  - 端点能建立连接、并返回**任何** HTTP 状态（含 401/403）＝ 活着。口令不属于这一行的问题，
    缺口令的套件自己会用 exit 2 说「setup problem, not a verdict」。
  - 连接被拒/超时/DNS 失败 ＝ 死。此时印出 `host:port` 与原始错误，**不再往下猜是哪四行会红**。

端点从哪来（不写死任何内网地址，内网拓扑不进仓库——见 AGENTS.local.md）：
  1. `RGX_APP_POSTGRES_DSN`（被测部署自己的库）里 `rgx_model_provider_instance` 中
     `status='active'` 的 `base_url` —— 这是**那次部署真正在用的**端点，不是文档里写的那个。
     注意它刻意**不是** `RGX_TEST_POSTGRES_DSN`：后者指向测试辅助库（`/postgres`），里面没有应用表；
  2. `RGX_MODEL_ENDPOINTS`（可选，逗号分隔）：不想给库口令时，手写这次要问的端点；
  3. `RGX_RAGFLOW_EMBED_URL`（可选）：RAGFlow 自己的向量端点。它不在本应用的库里，
     但抽文档/建索引全走它，所以 report 两行缺了它就是红的。

退出码：0 = 每个端点都答了；1 = 至少一个端点不答（红）；2 = 拿不到端点清单（setup problem）。
"""
import json
import os
import socket
import sys
import urllib.error
import urllib.parse
import urllib.request

TIMEOUT = 5.0


def say(line=""):
    sys.stdout.write(str(line) + "\n")
    sys.stdout.flush()


def reachable(base_url):
    """返回 (ok, detail)。任何 HTTP 响应都算活着——这一行问的是「在不在」，不是「能不能用」。"""
    url = base_url.rstrip("/") + "/models"
    req = urllib.request.Request(url, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=TIMEOUT) as resp:
            return True, "HTTP %d" % resp.status
    except urllib.error.HTTPError as exc:  # 401/403/404 都说明有人在那听着
        return True, "HTTP %d (endpoint answered; credential is the suites' problem)" % exc.code
    except Exception as exc:  # noqa: BLE001 — 连接类错误全在这里，原样印出来
        host = urllib.parse.urlsplit(base_url).netloc
        return False, "%s — %s: %s" % (host, type(exc).__name__, exc)


def instances_from_db():
    dsn = os.environ.get("RGX_APP_POSTGRES_DSN", "").strip()
    if not dsn:
        return None, "RGX_APP_POSTGRES_DSN is not set (it is the deployment's own database, not RGX_TEST_POSTGRES_DSN)"
    try:
        import psycopg2  # noqa: PLC0415 — 只有这一行需要它
    except Exception as exc:  # noqa: BLE001
        return None, "psycopg2 is not importable: %s" % exc
    try:
        conn = psycopg2.connect(dsn, connect_timeout=5)
        try:
            cur = conn.cursor()
            cur.execute(
                "select instance_name, coalesce(base_url, ''), status "
                "from rgx_model_provider_instance where status = 'active' "
                "order by instance_name"
            )
            rows = [(r[0], r[1]) for r in cur.fetchall() if (r[1] or "").strip()]
            cur.close()
        finally:
            conn.close()
    except Exception as exc:  # noqa: BLE001
        return None, "cannot read rgx_model_provider_instance: %s" % exc
    return rows, ""


def main():
    say("== 这次部署配置的模型端点 ==")
    targets, problems = [], []

    rows, err = instances_from_db()
    if err:
        problems.append(err)
    for name, base_url in rows or []:
        targets.append(("active provider instance %r" % name, base_url))

    declared = os.environ.get("RGX_MODEL_ENDPOINTS", "").strip()
    for base_url in [u.strip() for u in declared.split(",") if u.strip()]:
        targets.append(("declared in RGX_MODEL_ENDPOINTS", base_url))

    if err and targets:
        # 库里读不到，但操作者手写了端点：那就不算 setup problem，照问。
        say("note: %s — falling back to the endpoints declared in the environment." % err)
        problems = []

    extra = os.environ.get("RGX_RAGFLOW_EMBED_URL", "").strip()
    if extra:
        targets.append(("RAGFlow vector endpoint (RGX_RAGFLOW_EMBED_URL)", extra))
    else:
        say("note: RGX_RAGFLOW_EMBED_URL is not set — RAGFlow's own vector endpoint is not probed here;")
        say("      the report rows will be the first to find out (they parse a document to build an index).")

    if problems:
        say("SETUP PROBLEM — cannot enumerate the endpoints this deployment uses:")
        for p in problems:
            say("  - " + p)
        say("RESULT: SETUP (nothing was probed; this is not a verdict on the artifact)")
        return 2

    if not targets:
        say("SETUP PROBLEM — no active model endpoint is configured for this deployment.")
        say("RESULT: SETUP (a deployment with no model endpoint cannot answer anything)")
        return 2

    dead = []
    for label, base_url in targets:
        ok, detail = reachable(base_url)
        say("%-4s %-46s %s  %s" % ("ok" if ok else "DEAD", label, base_url, detail))
        if not ok:
            dead.append((label, base_url, detail))

    if dead:
        say("")
        say("这几行会因此变红（一个原因，四行红）：live.api.agent-validate / live.ui.agent-validate /")
        say("live.api.report / live.api.report-surface —— 它们要么要 completion，要么要建向量索引。")
        say("把端点拉起来再跑；不要为了让门禁变绿去改这些套件。")
        say("RESULT: FAIL (%d of %d endpoint(s) did not answer)" % (len(dead), len(targets)))
        return 1

    say("")
    say("RESULT: PASS (%d endpoint(s) answered)" % len(targets))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
