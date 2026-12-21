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

端点都可达之后还要问第二声：**租户默认 chat 模型真的答得出来吗**。doc 438 的事故形态是
`POST /api/v1/chat/completions` 返回 HTTP 200 + `code:0`，但 `data.answer` 是
`**ERROR**: ... Model not found or no running instances available`——端点活着不等于默认模型
有可用实例。这一声走 `RGX_ENGINE` + `RGX_ENGINE_KEY`：先 `GET /api/v1/models/default` 找启用的
默认 chat，再用短提示 `ping` 调一次非流式 chat；缺这两个变量报 SETUP（exit 2），不是通过。
`--selftest` 用合成载荷证明成功与 438 形态等失败都会判对，不需要网络或真实模型。

端点从哪来（不写死任何内网地址，内网拓扑不进仓库——见 AGENTS.local.md）：
  1. `RGX_APP_POSTGRES_DSN`（被测部署自己的库）里 `rgx_model_provider_instance` 中
     `status='active'` 的 `base_url` —— 这是**那次部署真正在用的**端点，不是文档里写的那个。
     注意它刻意**不是** `RGX_TEST_POSTGRES_DSN`：后者指向测试辅助库（`/postgres`），里面没有应用表；
  2. `RGX_MODEL_ENDPOINTS`（可选，逗号分隔）：不想给库口令时，手写这次要问的端点；
  3. `RGX_RAGFLOW_EMBED_URL`（可选）：RAGFlow 自己的向量端点。它不在本应用的库里，
     但抽文档/建索引全走它，所以 report 两行缺了它就是红的。

退出码：0 = 每个端点都答了且默认 chat 真答了一次；1 = 至少一个端点不答或默认 chat 不能作答（红）；
2 = 拿不到端点清单 / 缺 RGX_ENGINE 或 RGX_ENGINE_KEY（setup problem）。
"""
import json
import os
import socket
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

TIMEOUT = 5.0
CHAT_TIMEOUT = 90.0
DEFAULT_CHAT_PROMPT = "ping"
ERROR_ENVELOPE_PREFIX = "**ERROR**:"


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


def excerpt(text, limit=260):
    clean = " ".join(str(text or "").split())
    if len(clean) > limit:
        return clean[:limit] + "…"
    return clean


def http_json(method, url, body=None, key="", timeout=TIMEOUT):
    """发一次请求，返回 (status, payload, raw)。status=0 表示传输层没答（连接/超时等）。"""
    data = json.dumps(body).encode("utf-8") if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Accept", "application/json")
    if body is not None:
        req.add_header("Content-Type", "application/json")
    if key:
        req.add_header("Authorization", "Bearer " + key)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", "replace")
            status = resp.status
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8", "replace")
        status = exc.code
    except Exception as exc:  # noqa: BLE001 — 传输层错误原样带回去
        return 0, None, "%s: %s" % (type(exc).__name__, exc)
    try:
        payload = json.loads(raw) if raw.strip() else {}
    except ValueError:
        payload = None
    return status, payload, raw


def parse_default_chat(payload):
    """从 /models/default 信封里取出启用的默认 chat 模型。返回 (model_dict, problem)。"""
    if not isinstance(payload, dict):
        return None, "response is not a JSON object"
    if payload.get("code") != 0:
        return None, "envelope code=%r message=%r" % (payload.get("code"), payload.get("message"))
    data = payload.get("data")
    if isinstance(data, dict):
        models = data.get("models")
    elif isinstance(data, list):
        models = data
    else:
        models = None
    if not isinstance(models, list):
        return None, "response carries no models list"
    disabled_chat = False
    for item in models:
        if not isinstance(item, dict) or item.get("model_type") != "chat":
            continue
        if item.get("enable", True) is False:
            disabled_chat = True
            continue
        model_name = str(item.get("model_name") or "").strip()
        if not model_name:
            return None, "default chat entry carries no model_name"
        return {
            "provider": str(item.get("model_provider") or ""),
            "instance": str(item.get("model_instance") or ""),
            "model_name": model_name,
            "model_id": str(item.get("model_id") or ""),
        }, ""
    if disabled_chat:
        return None, "the default chat model is disabled"
    return None, "no default chat model is configured"


def extract_answer(payload):
    data = payload.get("data") if isinstance(payload, dict) else None
    if isinstance(data, dict):
        for field in ("answer", "content", "message", "response"):
            value = data.get(field)
            if isinstance(value, str) and value.strip():
                return value
        choices = data.get("choices")
        if isinstance(choices, list):
            for choice in choices:
                if not isinstance(choice, dict):
                    continue
                message = choice.get("message")
                if isinstance(message, dict) and isinstance(message.get("content"), str) and message["content"].strip():
                    return message["content"]
                if isinstance(choice.get("text"), str) and choice["text"].strip():
                    return choice["text"]
    choices = payload.get("choices") if isinstance(payload, dict) else None
    if isinstance(choices, list):
        for choice in choices:
            if not isinstance(choice, dict):
                continue
            message = choice.get("message")
            if isinstance(message, dict) and isinstance(message.get("content"), str) and message["content"].strip():
                return message["content"]
            if isinstance(choice.get("text"), str) and choice["text"].strip():
                return choice["text"]
    return ""


def answer_problem(payload):
    """返回 (answer, problem)。问题包括非 0 信封、空答案、以及 438 的 **ERROR**: 信封。"""
    if not isinstance(payload, dict):
        return "", "chat response is not a JSON object"
    if payload.get("code") != 0:
        return "", "chat envelope code=%r message=%r" % (payload.get("code"), payload.get("message"))
    answer = extract_answer(payload)
    if not answer.strip():
        return "", "chat envelope carried no answer"
    if answer.lstrip().startswith(ERROR_ENVELOPE_PREFIX):
        return "", "default model returned an engine error envelope: " + excerpt(answer)
    return answer, ""


def model_label(model):
    if not model:
        return "?"
    provider = model.get("provider") or "?"
    instance = model.get("instance") or "?"
    return "%s (%s/%s)" % (model.get("model_name") or "?", provider, instance)


def engine_credential_problem(engine, engine_key):
    missing = [name for name, value in (("RGX_ENGINE", engine), ("RGX_ENGINE_KEY", engine_key)) if not value]
    if missing:
        return " / ".join(missing) + " is not set"
    return ""


def probe_default_chat(engine, engine_key, http=http_json):
    """返回 (ok, model_label, detail)。调用顺序：读默认 chat -> 非流式短问一次。"""
    base = engine.rstrip("/")
    status, payload, raw = http(
        "GET", base + "/api/v1/models/default", key=engine_key, timeout=TIMEOUT
    )
    if status != 200:
        return False, "?", "GET /api/v1/models/default answered HTTP %s: %s" % (status, excerpt(raw))
    model, problem = parse_default_chat(payload)
    if problem:
        return False, "?", "default chat model unusable: " + problem
    label = model_label(model)
    body = {
        "model": model["model_name"],
        "messages": [{"role": "user", "content": DEFAULT_CHAT_PROMPT}],
        "stream": False,
        # 引擎声明 thinking 是 string；传 bool 会得到 HTTP 200 + 参数错误信封（doc 44 §6）。
        "thinking": "false",
    }
    started = time.monotonic()
    status, payload, raw = http(
        "POST", base + "/api/v1/chat/completions", body=body, key=engine_key, timeout=CHAT_TIMEOUT
    )
    elapsed = time.monotonic() - started
    if status == 0:
        return False, label, "chat completion did not reach the engine: " + excerpt(raw)
    if status != 200:
        return False, label, "chat completion answered HTTP %s: %s" % (status, excerpt(raw))
    answer, problem = answer_problem(payload)
    if problem:
        return False, label, problem
    return True, label, "answered in %.2fs: %s" % (elapsed, excerpt(answer))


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
    say("== 租户默认 chat 模型能不能真的作答 ==")
    engine = os.environ.get("RGX_ENGINE", "").strip()
    engine_key = os.environ.get("RGX_ENGINE_KEY", "").strip()
    credential_problem = engine_credential_problem(engine, engine_key)
    if credential_problem:
        say("SETUP PROBLEM — cannot probe the default chat model: %s." % credential_problem)
        say("  没有测过默认 chat 应答的 live 读数不能算 PASS；gate-live.sh 会从部署容器注入")
        say("  RGX_ENGINE 与 RGX_ENGINE_KEY，请直接使用它或显式导出这两个变量。")
        say("RESULT: SETUP (endpoints answered, but the default chat model was not probed; not a pass)")
        return 2

    ok, label, detail = probe_default_chat(engine, engine_key)
    if ok:
        say("ok   default chat %-46s %s" % (label, detail))
        say("")
        say("RESULT: PASS (%d endpoint(s) answered; default chat model answered)" % len(targets))
        return 0

    say("FAIL default chat %-46s %s" % (label, detail))
    say("")
    say("默认 chat 模型不能作答（438 常见形态是端点可达、但租户默认模型指向 404/无实例；")
    say("也可能是引擎凭据无效或默认 chat 未配置，先看上面的失败详情）。")
    say("依赖模型回答的行会因此变红（live.api.report / live.api.agent-validate 等）；")
    say("修好引擎凭据或租户默认 chat 指向（PATCH /api/v1/models/default），不要改套件。")
    say("RESULT: FAIL (endpoints answered, but the default chat model did not answer)")
    return 1


def selftest():
    """不联网证明成功与 438 形态等失败都判对（控制实验）。"""
    failures = []
    cases = 0

    default_payload = {
        "code": 0,
        "message": "success",
        "data": {"models": [
            {"model_provider": "OpenAI-API-Compatible", "model_instance": "default",
             "model_name": "Qwen/Qwen3.8-27B-FP8", "model_id": "m-chat", "model_type": "chat",
             "enable": True},
            {"model_provider": "GPUStack", "model_instance": "gpustack-local",
             "model_name": "qwen3-embedding-0.6b", "model_id": "m-embed", "model_type": "embedding",
             "enable": True},
        ]},
    }
    chat_ok = {"code": 0, "message": "success", "data": {"answer": "Pong!"}}
    error_envelope = {
        "code": 0,
        "message": "success",
        "data": {"answer": "**ERROR**: API request failed with status 404: "
                             "Model not found or no running instances available"},
    }

    class FakeHTTP:
        def __init__(self, responses):
            self.responses = list(responses)
            self.calls = []

        def __call__(self, method, url, body=None, key="", timeout=TIMEOUT):
            self.calls.append({"method": method, "url": url, "body": body, "key": key, "timeout": timeout})
            if not self.responses:
                raise AssertionError("unexpected HTTP call: %s %s" % (method, url))
            return self.responses.pop(0)

    def expect(label, http, want_ok, want_note="", want_calls=None):
        nonlocal cases
        cases += 1
        ok, _model_label, detail = probe_default_chat("http://engine.test", "test-key", http=http)
        if ok != want_ok:
            failures.append("%s: ok=%s want %s (%s)" % (label, ok, want_ok, detail))
        elif want_note and want_note not in detail:
            failures.append("%s: detail %r lacks %r" % (label, detail, want_note))
        if want_calls is not None and len(http.calls) != want_calls:
            failures.append("%s: made %d HTTP call(s), want %d" % (label, len(http.calls), want_calls))
        return http

    http = expect("success", FakeHTTP([(200, default_payload, ""), (200, chat_ok, "")]), True)
    if http.calls:
        post = http.calls[-1]
        body = post.get("body") or {}
        if post["method"] != "POST" or not post["url"].endswith("/api/v1/chat/completions"):
            failures.append("success: chat went to the wrong seam: %r" % (post,))
        elif body.get("model") != "Qwen/Qwen3.8-27B-FP8" or body.get("thinking") != "false" or body.get("stream") is not False:
            failures.append("success: request body does not match the engine contract: %r" % (body,))
        if any(call["key"] != "test-key" for call in http.calls):
            failures.append("success: engine key was not sent on every call")
    else:
        cases += 1
        failures.append("success: no HTTP calls recorded")

    only_embedding = {"code": 0, "data": {"models": [default_payload["data"]["models"][1]]}}
    expect("no chat model", FakeHTTP([(200, only_embedding, "")]), False,
           "no default chat model", want_calls=1)

    disabled = json.loads(json.dumps(default_payload))
    disabled["data"]["models"][0]["enable"] = False
    expect("disabled chat model", FakeHTTP([(200, disabled, "")]), False,
           "disabled", want_calls=1)

    expect("default-model GET 401", FakeHTTP([(401, {"code": 401, "message": "unauthorized"}, "")]), False,
           "HTTP 401", want_calls=1)
    expect("default-model malformed", FakeHTTP([(200, None, "not json")]), False,
           "not a JSON object", want_calls=1)
    expect("chat HTTP 404", FakeHTTP([(200, default_payload, ""), (404, {"code": 404}, "")]), False,
           "HTTP 404", want_calls=2)
    expect("chat transport dead", FakeHTTP([(200, default_payload, ""), (0, None, "URLError: refused")]), False,
           "did not reach", want_calls=2)
    expect("chat envelope code != 0", FakeHTTP([(200, default_payload, ""),
                                               (200, {"code": 400, "message": "bad"}, "")]), False,
           "code=400", want_calls=2)
    expect("empty answer", FakeHTTP([(200, default_payload, ""),
                                     (200, {"code": 0, "data": {"answer": "  "}}, "")]), False,
           "no answer", want_calls=2)
    expect("438 error envelope", FakeHTTP([(200, default_payload, ""), (200, error_envelope, "")]), False,
           "error envelope", want_calls=2)

    cases += 1
    if engine_credential_problem("", "k") != "RGX_ENGINE is not set":
        failures.append("missing engine URL did not name RGX_ENGINE")
    cases += 1
    if engine_credential_problem("http://engine", "") != "RGX_ENGINE_KEY is not set":
        failures.append("missing engine key did not name RGX_ENGINE_KEY")
    cases += 1
    if engine_credential_problem("http://engine", "k") != "":
        failures.append("complete engine credential was reported missing")

    for line in failures:
        print("FAIL " + line)
    print("model_gateway_precheck selftest: %d/%d cases" % (cases - len(failures), cases))
    return 0 if not failures else 1


if __name__ == "__main__":
    try:
        if "--selftest" in sys.argv[1:]:
            sys.exit(selftest())
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
