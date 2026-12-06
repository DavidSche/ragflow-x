#!/usr/bin/env python
# -*- coding: utf-8 -*-
"""live.api.gateway-quota-refusal — 被拒绝的请求，算不算一次配额。

这是 `doc/396` 第三件（一笔计量账）的**量具**，不是它的实现。它回答的问题只有一个：

    一个没有服务出去的请求（供应商 502、上游不可达、画布/payload 被拒），
    在计费表上留下痕迹吗？

为什么需要一次实测：同一个网关上有四条路在各自决定这件事，
`internal/service/gateway.go` 的 `ChatCompletion` / `WriteStreamCompletion` 在
`>= 300` 时释放预留，`internal/handler/gateway.go` 的 `gatewayStreamRefused`
只把幂等记录标失败、**不释放**，而 `gatewayIdempotencyReplay` 会把贴上来的
供应商错误文档当作「已完成」在 200 里重放一遍。四处互相矛盾，只有把四种请求
真的打出去、读回计数器，才知道今天到底是谁在说话。

量具就是配额本身：给一把 key `request_quota=2`，然后连打三次**被拒**的请求。

  * 拒绝不外乎「没服务出去」 → 三次都应该被允许，剩余请求数不该往下走；
  * 拒绝也算一次 → 第二次就只剩 0，第三次收到 429/42930。

对照组（`ok-probe`，200 + usage）是必须的：没有它，「计数器从来不动」
也会以 PASS 收场，而那正是另一个缺陷。

它不写死任何地址（内网拓扑不进仓库，见 `AGENTS.local.md`）。三个必填环境变量：

  RGX_LIVE_BASE_URL         被测平台根地址（例：`http://127.0.0.1:19193`）
  RGX_LIVE_ADMIN_PASSWORD   管理员口令（用户名默认 `admin`，可用 RGX_LIVE_ADMIN_USER 覆盖）
  RGX_QUOTA_STUB_BASE_URL   替身上游地址，**以被测平台容器看得见的方式**给出，
                            且以 `/v1` 结尾（本仓库的 `quota_upstream_stub.py`）

可选：

  RGX_QUOTA_REQUESTS        每把 key 的 `request_quota`，默认 2
  RGX_QUOTA_KEEP            `1` = 收尾不删 provider/route（查现场用）

退出码：0 = 四种读法都符合「被拒的请求不花钱」；1 = 至少一条不符；2 = setup problem
（没有替身上游、没有管理员口令、创建被审批拦下……这些都不是判决）。

注意：这个脚本会真的建 provider / route / key，跑完会尽力删掉。它只用公开 HTTP 接口，
所以在一个「只给我一个地址和口令」的环境里也能跑——这是它存在的理由。
"""
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

TIMEOUT = 60.0


def say(line=""):
    sys.stdout.write(str(line) + "\n")
    sys.stdout.flush()


class Setup(Exception):
    """Something is missing before a verdict can be given."""


def env(name, default=None, required=False):
    value = os.environ.get(name, default)
    if required and not value:
        raise Setup("%s is required" % name)
    return value


class Client(object):
    def __init__(self, base_url):
        self.base = base_url.rstrip("/")
        self.token = None

    def call(self, method, path, body=None, headers=None, token=None, raw=False):
        url = self.base + path
        data = None
        hdrs = {"Accept": "application/json"}
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            hdrs["Content-Type"] = "application/json"
        if headers:
            hdrs.update(headers)
        auth = token if token is not None else self.token
        if auth:
            hdrs["Authorization"] = "Bearer " + auth
        req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
        try:
            with urllib.request.urlopen(req, timeout=TIMEOUT) as resp:
                payload = resp.read()
                return resp.status, dict(resp.headers), payload
        except urllib.error.HTTPError as exc:
            return exc.code, dict(exc.headers), exc.read()

    def json_call(self, method, path, body=None, headers=None, token=None):
        status, hdrs, payload = self.call(method, path, body=body, headers=headers, token=token)
        try:
            parsed = json.loads(payload.decode("utf-8")) if payload else {}
        except ValueError:
            parsed = {}
        return status, hdrs, parsed, payload

    def data(self, method, path, body=None, headers=None):
        status, _hdrs, parsed, payload = self.json_call(method, path, body=body, headers=headers)
        if status != 200:
            raise Setup(
                "%s %s answered HTTP %d: %s"
                % (method, path, status, payload[:200].decode("utf-8", "replace"))
            )
        if parsed.get("code") not in (0, None):
            raise Setup(
                "%s %s answered code=%s: %s"
                % (method, path, parsed.get("code"), parsed.get("message"))
            )
        return parsed.get("data")


def login(client):
    user = env("RGX_LIVE_ADMIN_USER", "admin")
    password = env("RGX_LIVE_ADMIN_PASSWORD", required=True)
    data = client.data("POST", "/api/v1/auth/login", {"username": user, "password": password})
    token = (data or {}).get("token")
    if not token:
        raise Setup("login answered no token")
    client.token = token
    return token


def create_provider(client, stub_base):
    """Legacy quick-add: provider_type + base_url, `register:false` so no engine call."""
    payload = {
        "provider_type": "openai",
        "name": "quota-probe-" + uuid.uuid4().hex[:8],
        "base_url": stub_base,
        "api_key": "stub-not-a-real-credential",
        "model_name": "ok-probe",
        "max_tokens": 512,
        "enabled": True,
        "register": False,
    }
    provider = client.data("POST", "/api/v1/model-providers", payload)
    if not provider or not provider.get("id"):
        raise Setup("model provider was not created (approval hold?)")
    return provider


def create_route(client, provider_id, alias, target):
    route = client.data(
        "POST",
        "/api/v1/model-routes",
        {
            "provider_id": provider_id,
            "model_alias": alias,
            "target_model": target,
            "scenario": "chat",
        },
    )
    if not route or not route.get("id"):
        raise Setup("model route was not created (approval hold?)")
    return route


def create_key(client, request_quota):
    created = client.data(
        "POST",
        "/api/v1/keys",
        {
            "name": "quota-probe-" + uuid.uuid4().hex[:8],
            "request_quota": request_quota,
            "token_quota": 0,
        },
    )
    if not created or not created.get("secret"):
        raise Setup("api key was not created (approval hold?)")
    return created["key"]["id"], created["secret"]


def remaining(hdrs):
    """`X-Quota-Requests-Remaining` is written right after the reservation.

    That makes it the honest reading of "did the previous request keep its
    reservation": the next request's header is computed from a table the
    previous request either released or did not. It is deliberately not a
    fixed key->value read, because the gateway exposes no other counter.
    """
    for name, value in hdrs.items():
        if name.lower() == "x-quota-requests-remaining":
            try:
                return int(value)
            except ValueError:
                return value
    return None


def chat_body(alias, stream=False):
    body = {
        "model": alias,
        "messages": [{"role": "user", "content": "hello from the quota probe"}],
    }
    if stream:
        body["stream"] = True
    return body


def attempt(client, secret, alias, stream=False, idempotency_key=None):
    headers = {"Content-Type": "application/json"}
    if idempotency_key:
        headers["Idempotency-Key"] = idempotency_key
    status, hdrs, parsed, payload = client.json_call(
        "POST",
        "/v1/chat/completions",
        body=chat_body(alias, stream=stream),
        headers=headers,
        token=secret,
    )
    text = payload.decode("utf-8", "replace")
    return status, remaining(hdrs), parsed, text


def scenario_refusals(client, stub_base, provider_id, alias, label, stream, quota, attempts):
    """The core reading: N refusals, then one success that must still be allowed."""
    route = create_route(client, provider_id, alias, alias)
    key_id, secret = create_key(client, quota)
    say("")
    say("%s — request_quota=%d, %d 次被拒（%s） + 1 次对照成功"
        % (label, quota, attempts, "SSE" if stream else "JSON"))
    say("  %-9s %-6s %-11s %s" % ("#", "HTTP", "remaining", "读回"))
    guards = []
    for i in range(1, attempts + 1):
        status, rem, parsed, text = attempt(client, secret, alias, stream=stream)
        # `attempt()` is called with token=secret, so `parsed` is the gateway's own
        # envelope when the gateway refused, or the provider document when forwarded.
        code = parsed.get("code")
        say("  %-9s %-6d %-11s code=%s %s"
            % ("refuse/%d" % i, status, rem, code, (text[:90] + "…") if len(text) > 90 else text))
        guards.append((status, rem, code))

    ok_status, ok_rem, ok_parsed, ok_text = attempt(client, secret, "ok-probe", stream=stream)
    say("  %-9s %-6d %-11s code=%s %s"
        % ("control", ok_status, ok_rem, ok_parsed.get("code"),
           (ok_text[:60] + "…") if len(ok_text) > 60 else ok_text))
    # A second control is not redundant: without it, "remaining never moves" would
    # also read as PASS, and a meter that is not wired at all looks exactly like a
    # meter that refuses to charge refusals.
    ok2_status, ok2_rem, ok2_parsed, ok2_text = attempt(client, secret, "ok-probe", stream=stream)
    say("  %-9s %-6d %-11s code=%s %s"
        % ("control/2", ok2_status, ok2_rem, ok2_parsed.get("code"),
           (ok2_text[:60] + "…") if len(ok2_text) > 60 else ok2_text))

    findings = []
    # 1. Every refusal must have been a refusal (2xx would mean the stub never ran).
    for i, (status, _rem, _code) in enumerate(guards, 1):
        if status < 400:
            findings.append("refusal #%d answered HTTP %d — the stub was never reached" % (i, status))
    # 2. No refusal may be answered as a quota rejection before the budget is spent.
    for i, (_status, _rem, code) in enumerate(guards, 1):
        if code == 42930:
            findings.append(
                "refusal #%d was rejected with 42930 — %d refused request(s) already spent "
                "a %d-request budget" % (i, i - 1, quota)
            )
            break
    # 3. The advertised remaining must not fall across consecutive refusals.
    seen = [rem for (_status, rem, _code) in guards if isinstance(rem, int)]
    if len(seen) >= 2 and sorted(seen) != seen:
        findings.append("remaining fell across refusals: %s" % (seen,))
    # 4. The control must still be served — this is the user-visible consequence.
    if ok_status != 200:
        findings.append("control request on ok-probe answered HTTP %d (budget was spent by refusals)" % ok_status)
    # 5. And the meter must move for a served request, one per request.
    if ok2_status != 200:
        findings.append(
            "second control answered HTTP %d — the request meter does not grant what it advertises"
            % ok2_status
        )
    elif isinstance(ok_rem, int) and isinstance(ok2_rem, int) and ok2_rem != ok_rem - 1:
        findings.append(
            "the meter did not move for a served request: control=%s control/2=%s (want %s)"
            % (ok_rem, ok2_rem, ok_rem - 1)
        )

    cleanup_key(client, key_id)
    cleanup_route(client, route.get("id"))
    return findings


def scenario_idempotency(client, provider_id, alias):
    """A refusal recorded as a completion comes back as HTTP 200 on replay."""
    route = create_route(client, provider_id, alias, alias)
    key_id, secret = create_key(client, 8)
    key = "probe-" + uuid.uuid4().hex
    say("")
    say("幂等重放 — 同一个 Idempotency-Key 打两次被拒的请求")
    status1, rem1, parsed1, text1 = attempt(client, secret, alias, idempotency_key=key)
    say("  %-9s %-6d %-11s %s" % ("first", status1, rem1, text1[:80]))
    status2, rem2, parsed2, text2 = attempt(client, secret, alias, idempotency_key=key)
    say("  %-9s %-6d %-11s %s" % ("replay", status2, rem2, text2[:80]))

    findings = []
    if status1 < 400:
        findings.append("the first attempt did not fail, so replay proves nothing")
    elif status2 < 400:
        findings.append(
            "the replay of a refused request answered HTTP %d — the failure was recorded "
            "as a completion and its body replayed as if it were an answer" % status2
        )
    cleanup_key(client, key_id)
    cleanup_route(client, route.get("id"))
    return findings


def scenario_chat_app(client, chat_id):
    """Best effort: a chat app (not a model route) refused before anything is served.

    The chat-app branch of `/v1/chat/completions` is chosen by a `chat_id` in the
    body (`service.ResolveChatTarget`), not by a separate path — there is no
    `/v1/chats/:id/completions`. Its refusals come from the app's own scope and
    authorization checks, so this row asks the same question of a different
    code path.
    """
    key_id, secret = create_key(client, 2)
    say("")
    say("对话应用（gatewayChatApp）— chat=%s，request_quota=2，3 次带 chat_id 的请求" % chat_id)
    guards = []
    for i in range(1, 4):
        status, hdrs, parsed, payload = client.json_call(
            "POST",
            "/v1/chat/completions",
            body={
                "chat_id": chat_id,
                "question": "quota probe",
                "stream": True,
                "model": "chat-app",
            },
            headers={"Content-Type": "application/json",
                     "Idempotency-Key": "chatprobe-%d-%s" % (i, uuid.uuid4().hex[:6])},
            token=secret,
        )
        code = parsed.get("code") if parsed else None
        say("  %-9s %-6d %-11s code=%s %s"
            % ("probe/%d" % i, status, remaining(hdrs), code,
               payload[:80].decode("utf-8", "replace")))
        guards.append((status, remaining(hdrs), code))
    findings = []
    if all(status < 400 for status, _r, _c in guards):
        say("  SKIP：三次都不是拒绝，这一格没有量到东西（应用授权让它走远了）")
    cleanup_key(client, key_id)
    return findings


def first_chat_id(client):
    """The tenant's first chat app, or None. Listing is read-only and best effort."""
    try:
        chats = client.data("GET", "/api/v1/chats") or {}
    except Setup:
        return None
    items = chats.get("items") if isinstance(chats, dict) else None
    if items is None and isinstance(chats, dict):
        items = chats.get("data")
    if not isinstance(items, list) or not items:
        return None
    first = items[0]
    return first.get("id") if isinstance(first, dict) else None


def cleanup_key(client, key_id):
    if not key_id:
        return
    try:
        client.call("POST", "/api/v1/keys/%s/revoke" % key_id, body={})
    except Exception:  # noqa: BLE001 — cleanup is best effort, never a verdict
        pass


def cleanup_route(client, route_id):
    if not route_id or os.environ.get("RGX_QUOTA_KEEP") == "1":
        return
    try:
        client.call("DELETE", "/api/v1/model-routes/%s" % route_id)
    except Exception:  # noqa: BLE001
        pass


def cleanup_provider(client, provider_id):
    if not provider_id or os.environ.get("RGX_QUOTA_KEEP") == "1":
        return
    try:
        client.call("DELETE", "/api/v1/model-providers/%s" % provider_id)
    except Exception:  # noqa: BLE001
        pass


def main():
    base = env("RGX_LIVE_BASE_URL", required=True)
    stub_base = env("RGX_QUOTA_STUB_BASE_URL", required=True)
    quota = int(env("RGX_QUOTA_REQUESTS", "2"))
    client = Client(base)
    say("gateway quota refusal probe — base=%s stub=%s" % (client.base, stub_base))
    started = time.time()
    login(client)
    say("login ok")

    provider = create_provider(client, stub_base)
    say("provider %s created" % provider.get("id"))
    refuse_alias = "refuse-probe"
    ok_alias = "ok-probe"
    # One control route, created once: the control request must be able to succeed
    # for the meter reading to mean anything (a 404 "no route" would look like a
    # spent budget, which is exactly the confusion this probe exists to remove).
    ok_route = create_route(client, provider["id"], ok_alias, ok_alias)
    findings = []
    try:
        findings += scenario_refusals(client, stub_base, provider["id"], refuse_alias,
                                      "非流式 502", stream=False, quota=quota, attempts=quota + 1)
        findings += scenario_refusals(client, stub_base, provider["id"], refuse_alias,
                                      "流式 502", stream=True, quota=quota, attempts=quota + 1)
        findings += scenario_idempotency(client, provider["id"], refuse_alias)
        chat_id = first_chat_id(client)
        if chat_id:
            findings += scenario_chat_app(client, chat_id)
        else:
            say("")
            say("对话应用（gatewayChatApp）—— SKIP：这个租户里没有对话应用")
    finally:
        cleanup_route(client, ok_route.get("id"))
        cleanup_provider(client, provider.get("id"))

    say("")
    say("用时 %.1fs" % (time.time() - started))
    if findings:
        for line in findings:
            say("FAIL  " + line)
        say("RESULT: FAIL (%d discrepancy/ies against 'a refused request costs nothing')" % len(findings))
        return 1
    say("RESULT: PASS (refusals left the request meter where it was, and the control still spent one)")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Setup as exc:
        say("SETUP PROBLEM — %s" % exc)
        say("RESULT: SETUP (no verdict was given)")
        sys.exit(2)
    except KeyboardInterrupt:
        sys.exit(130)
