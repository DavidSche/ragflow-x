#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""智能体（Agent）· 真实环境端到端验证（doc/environment/verification/41_*.md §9A）。

设计原则（与 report_live_verify.py 同源，doc 44 §3）
---------------------------------------------------
1. 只用本脚本创建的数据：智能体、会话、验证账号都由脚本造，结尾清理（--keep 保留现场）。
2. 断言按契约写死：错误码、状态机、SSE 帧形状、时间戳单位、审计动作名。
   期望值不从实现里反推。
3. 每个用例单独计数（PASS/FAIL/SKIP/ENV-LIMIT/ENV-BROKEN），证据落盘到
   tmp/agent-verify-<stamp>/，失败时也能看到原始响应。

用法
----
  python scripts/release-gate/live/agent_live_verify.py                  # 全量（回显智能体，不触发大模型）
  python scripts/release-gate/live/agent_live_verify.py --only A03,A09   # 指定用例
  python scripts/release-gate/live/agent_live_verify.py --keep           # 保留现场

退出码：0 全 PASS；1 有 FAIL；2 环境不可用（登录/就绪/旧镜像）。
"""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
import time
import uuid
import traceback

try:
    import requests
except ImportError:  # pragma: no cover - environment guard
    sys.exit("需要 requests：python -m pip install requests")

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
DEFAULT_BASE = os.environ.get("RGX_VERIFY_BASE", "")
# 口令只从环境来。这支脚本原来把 `Verify#2026a` 写死在源码里：搬进仓库之后它
# 既是 secret 扫描的真命中（s16 的「tracked script stores a credential」），也是
# 「一条门禁的读数依赖口令从没换过」——和 ui_validate_probe.mjs 同一个形状（doc/304 E192）。
# 这里不做任何回落：`--password` / `RGX_VERIFY_PASSWORD` / `RGX_PASSWORD` 之外没有来源。
VERIFY_PASSWORD = (os.environ.get("RGX_VERIFY_PASSWORD") or os.environ.get("RGX_PASSWORD") or "").strip()

# 回显智能体：Begin → Message(content = {sys.query})。
# 走它而不是 Generate：用例要验的是**平台到引擎的链路**（会话、SSE、计量、审计），
# 不把大模型抖动混进断言；A16 单独用一个 Generate 智能体验真模型。
ECHO_QUERY = "智能体验证：请把这句话原样回显"
ECHO_QUERY_2 = "第二次提问：回显这一句"


# --------------------------------------------------------------------------- #
# 小框架
# --------------------------------------------------------------------------- #
class CaseFail(Exception):
    pass


class CaseSkip(Exception):
    pass


class EnvLimit(Exception):
    """环境限制导致的非缺陷结果（不设 FAIL，但要人读报告里点名）。"""


class EnvBroken(Exception):
    """环境不可用（旧镜像/未就绪）：整轮立即结束，退出码 2。"""


def expect(cond, msg):
    if not cond:
        raise CaseFail(msg)


class Client:
    def __init__(self, base):
        self.base = base.rstrip("/")
        self.s = requests.Session()
        self.token = ""
        self.user = {}

    def request(self, method, path, *, json_body=None, params=None, headers=None,
                stream=False, timeout=180, auth=True):
        h = dict(headers or {})
        if auth and self.token:
            h["Authorization"] = "Bearer " + self.token
        return self.s.request(method, self.base + path, json=json_body, params=params,
                              headers=h, stream=stream, timeout=timeout)

    def api(self, method, path, *, want_status=None, **kw):
        resp = self.request(method, path, **kw)
        status = resp.status_code
        ctype = resp.headers.get("Content-Type", "")
        if "json" in ctype:
            try:
                body = resp.json()
            except ValueError:
                body = {"_raw": resp.text[:800]}
        else:
            body = {"_raw": resp.text[:800], "_ctype": ctype}
        if want_status is not None:
            expect(status == want_status,
                   f"{method} {path} 期望 HTTP {want_status}，实得 {status}："
                   f"{json.dumps(body, ensure_ascii=False)[:400]}")
        return status, body

    def ok(self, method, path, **kw):
        status, body = self.api(method, path, **kw)
        expect(200 <= status < 300,
               f"{method} {path} 期望 2xx，实得 {status}：{json.dumps(body, ensure_ascii=False)[:400]}")
        expect(isinstance(body, dict) and body.get("code") == 0,
               f"{method} {path} envelope.code 应 0，实得 {body.get('code')}："
               f"{json.dumps(body, ensure_ascii=False)[:400]}")
        return body.get("data")

    def login(self, username, password):
        data = self.ok("POST", "/api/v1/auth/login",
                       json_body={"username": username, "password": password}, auth=False)
        self.token = data["token"]
        self.user = data.get("user") or {}
        return data


class Ctx:
    def __init__(self, args):
        self.args = args
        self.base = args.base.rstrip("/")
        self.stamp = args.stamp or time.strftime("%y%m%d-%H%M%S")
        self.root = os.path.join(REPO, "tmp", f"agent-verify-{self.stamp}")
        self.evidence_dir = os.path.join(self.root, "evidence")
        os.makedirs(self.evidence_dir, exist_ok=True)
        self.admin = Client(self.base)
        self.viewer = None
        self.foreign = None
        # 重跑同一 stamp 时辅助账号不能撞名（同工作区用户名唯一，删号后名字
        # 仍占用）：用户名带一次性的随机后缀，清理时按完整名单删除。
        self.run_id = uuid.uuid4().hex[:6]
        self.state = {}
        self.results = []
        self.notes = []

    def dump(self, name, obj):
        path = os.path.join(self.evidence_dir, name + ".json")
        with open(path, "w", encoding="utf-8") as fh:
            json.dump(obj, fh, ensure_ascii=False, indent=2, default=str)
        return path

    def save_state(self):
        with open(os.path.join(self.root, "state.json"), "w", encoding="utf-8") as fh:
            json.dump(self.state, fh, ensure_ascii=False, indent=2, default=str)

    def note(self, text):
        self.notes.append(text)
        print(f"       · {text}")


# --------------------------------------------------------------------------- #
# DSL / 断言助手
# --------------------------------------------------------------------------- #
def echo_dsl(text_placeholder="{sys.query}"):
    """Begin → Message，最小可运行的会话智能体。"""
    return {
        "components": {
            "begin": {"obj": {"component_name": "Begin", "params": {}},
                      "downstream": ["message"], "upstream": []},
            "message": {"obj": {"component_name": "Message", "params": {"content": [text_placeholder]}},
                        "downstream": [], "upstream": ["begin"]},
        },
        "graph": {
            "nodes": [
                {"id": "begin", "type": "beginNode", "position": {"x": 50, "y": 200},
                 "data": {"label": "Begin", "name": "begin", "form": {"mode": "conversational"}}},
                {"id": "message", "type": "generalNode", "position": {"x": 400, "y": 200},
                 "data": {"label": "Message", "name": "message", "form": {"content": [text_placeholder]}}},
            ],
            "edges": [{"id": "e-begin-message", "source": "begin", "target": "message"}],
        },
        "history": [], "retrieval": [], "path": [],
        "globals": {}, "variables": {},
    }


def dsl_message_content(dsl):
    comps = (dsl or {}).get("components")
    if isinstance(comps, dict):
        for node in comps.values():
            obj = (node or {}).get("obj") or {}
            name = str(obj.get("component_name") or node.get("name") or "").lower()
            if name == "message":
                content = (obj.get("params") or {}).get("content")
                if isinstance(content, list) and content:
                    return str(content[0])
                if isinstance(content, str):
                    return content
    raise CaseFail(f"DSL 里找不到 Message 内容：{json.dumps(dsl, ensure_ascii=False)[:300]}")


def parse_sse(raw):
    """把 SSE 文本拆成帧：{"event": ..., "data": dict|str, "raw": ...}，忽略心跳。"""
    frames = []
    for block in raw.split("\n\n"):
        if not block.strip():
            continue
        event = ""
        payload = None
        for line in block.splitlines():
            if line.startswith("event:"):
                event = line.split(":", 1)[1].strip()
            elif line.startswith("data:"):
                chunk = line.split(":", 1)[1].strip()
                if chunk == "[DONE]":
                    payload = "[DONE]"
                else:
                    try:
                        payload = json.loads(chunk)
                    except ValueError:
                        payload = chunk
        if payload is not None:
            frames.append({"event": event, "data": payload, "raw": block[:300]})
    return frames


def stream_text(frames):
    parts = []
    for f in frames:
        data = f["data"]
        if not isinstance(data, dict):
            continue
        for choice in data.get("choices") or []:
            delta = choice.get("delta") or {}
            content = delta.get("content")
            if content:
                parts.append(str(content))
    return "".join(parts)


# --------------------------------------------------------------------------- #
# 用例
# --------------------------------------------------------------------------- #
def case_a01(c: Ctx):
    """环境就绪 + 部署指纹（旧镜像立即 exit 2）。"""
    status, body = c.admin.api("GET", "/api/v1/readyz", auth=False)
    expect(status == 200 and body.get("status") == "ready", f"readyz 未就绪：{status} {body}")

    setup = c.admin.ok("GET", "/api/v1/system/setup/status", auth=False)
    expect(setup.get("ragflow_up") is True, f"引擎未连通：{setup}")

    anon = Client(c.base)
    status, envelope = anon.api("GET", "/api/v1/agents")
    expect(status == 401, f"未带 token 的 /agents 应 401，实得 {status}")

    # 指纹：智能体读路由必须在**已注册**的路由上报业务错误码。
    # 未注册的路由回 gin 的 {"error":"not found"}（没有 code 字段），
    # 那样后面所有「期望 404」的断言都会在旧镜像上假通过。
    status, envelope = c.admin.api("GET", "/api/v1/agents/agent-fingerprint-probe/detail")
    expect(status == 404 and "code" in envelope,
           "智能体读路由未注册（部署的是旧镜像）：期望 404 + 业务码，"
           f"实得 {status} {envelope}")

    # 发布会话路由同样要指纹：POST publish 用错路径时 gin 会给 404 无 code。
    status, envelope = c.admin.api(
        "POST", "/api/v1/agents/agent-fingerprint-probe/publish", json_body={"release": True})
    expect("code" in envelope,
           f"发布路由未注册（部署的是旧镜像）：实得 {status} {envelope}")

    html = c.admin.s.get(c.base + "/", timeout=20).text
    match = re.search(r"assets/(index-[^\"']+\.js)", html)
    c.state["frontend_asset"] = match.group(1) if match else "<none>"
    c.note(f"frontend={c.state['frontend_asset']}")


def case_a02(c: Ctx):
    """列表基线：本工作区可见的智能体数量（创建前）。"""
    data = c.admin.ok("GET", "/api/v1/agents?page=1&page_size=100")
    items = data.get("items") or []
    total = data.get("total")
    expect(isinstance(items, list), f"/agents 的 items 不是数组：{data}")
    expect(total == len(items) or total >= len(items),
           f"/agents total={total} 小于 items={len(items)}")
    for row in items:
        for key in ("id", "title", "status", "release", "tenant_id"):
            expect(key in row, f"列表行缺字段 {key}：{row}")
    c.state["agents_before"] = total
    c.state["list_row_sample"] = items[0] if items else None
    c.dump("02-agents-before", data)
    c.note(f"创建前可见智能体 {total} 个")


def case_a03(c: Ctx):
    """创建：回显工作流智能体 + 重名冲突 + 空 DSL 拒绝。"""
    title = f"rgx-verify-agent-{c.stamp}"
    created = c.admin.ok("POST", "/api/v1/agents", json_body={
        "title": title, "dsl": echo_dsl(), "release": False,
        "canvas_category": "agent_canvas"})
    agent_id = created.get("id")
    expect(agent_id, f"创建未返回 id：{created}")
    expect(created.get("release") is False, f"创建后 release 应为 false：{created}")
    expect(created.get("canvas_category") == "agent_canvas",
           f"canvas_category={created.get('canvas_category')}")
    c.state["agent_id"] = agent_id
    c.state["agent_title"] = title
    c.state["agent_created"] = True
    c.dump("03-create", created)

    # 重名：同工作区同名必须 409/40911（displayNameConflict），不是 500。
    status, envelope = c.admin.api("POST", "/api/v1/agents", json_body={
        "title": title, "dsl": echo_dsl(), "release": False,
        "canvas_category": "agent_canvas"})
    expect(status == 409, f"重名创建应 409，实得 {status}：{envelope}")
    expect(envelope.get("code") == 40911,
           f"重名创建应 40911，实得 {envelope.get('code')}：{envelope}")

    # 空 DSL：400/40088（agent dsl is required）。
    status, envelope = c.admin.api("POST", "/api/v1/agents", json_body={
        "title": title + "-empty", "dsl": {}, "release": False,
        "canvas_category": "agent_canvas"})
    expect(status == 400, f"空 DSL 应 400，实得 {status}：{envelope}")
    expect(envelope.get("code") == 40088,
           f"空 DSL 应 40088，实得 {envelope.get('code')}：{envelope}")
    c.note(f"agent={agent_id}（{title}）")


def case_a04(c: Ctx):
    """详情：DSL 往返（graph + components 同源）、画布类别、发布态。"""
    agent_id = c.state["agent_id"]
    detail = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/detail")
    expect(detail.get("id") == agent_id, f"详情 id 不匹配：{detail.get('id')}")
    expect(detail.get("canvas_category") == "agent_canvas",
           f"详情 canvas_category={detail.get('canvas_category')}")
    expect(detail.get("release") is False, f"未发布的智能体 release 应为 false：{detail.get('release')}")
    dsl = detail.get("dsl") or {}
    expect(dsl.get("graph"), "详情 DSL 缺 graph（画布布局面）")
    expect(dsl.get("components"), "详情 DSL 缺 components（执行拓扑面）")
    content = dsl_message_content(dsl)
    expect("{sys.query}" in content, f"Message 内容丢了回显占位符：{content}")
    c.state["dsl_before_update"] = dsl
    c.dump("04-detail", detail)
    c.note(f"DSL graph 节点 {len((dsl.get('graph') or {}).get('nodes') or [])} 个")


def case_a05(c: Ctx):
    """会话：创建、列表、详情（dialog_id 指回智能体）。"""
    agent_id = c.state["agent_id"]
    name = f"会话-{c.stamp}"
    session = c.admin.ok("POST", f"/api/v1/agents/{agent_id}/sessions", json_body={"name": name})
    session_id = session.get("id")
    expect(session_id, f"创建会话未返回 id：{session}")
    expect(session.get("dialog_id") == agent_id,
           f"会话 dialog_id={session.get('dialog_id')} 应等于 agent id")
    c.state["session_id"] = session_id
    c.state["session_created"] = True

    listed = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/sessions?page=1&page_size=50")
    ids = [s.get("id") for s in listed.get("items") or []]
    expect(session_id in ids, f"新建会话不在列表里：{ids}")
    c.dump("05-session", {"created": session, "list": listed})
    c.note(f"session={session_id}")


def case_a06(c: Ctx):
    """非流式补全：内容回显 + usage 非零 + 消息落库。"""
    agent_id = c.state["agent_id"]
    session_id = c.state["session_id"]
    reply = c.admin.ok("POST", f"/api/v1/agents/{agent_id}/chat/completions", json_body={
        "session_id": session_id,
        "stream": False,
        "messages": [{"role": "user", "content": ECHO_QUERY}],
    }, timeout=300)
    choices = reply.get("choices") or []
    expect(choices, f"补全响应缺 choices：{reply}")
    content = ((choices[0].get("message") or {}).get("content") or "").strip()
    expect(content == ECHO_QUERY,
           f"回显不一致：期望 {ECHO_QUERY!r}，实得 {content!r}")
    usage = reply.get("usage") or {}
    expect(int(usage.get("prompt_tokens") or 0) > 0, f"usage.prompt_tokens 应 >0：{usage}")
    expect(int(usage.get("completion_tokens") or 0) > 0, f"usage.completion_tokens 应 >0：{usage}")
    c.state["completion_session_id"] = session_id
    c.dump("06-completion", reply)
    c.note(f"usage={usage}")


def case_a07(c: Ctx):
    """流式补全：帧形状、增量拼接、[DONE] 终止、会话自动命名。"""
    agent_id = c.state["agent_id"]
    resp = c.admin.request(
        "POST", f"/api/v1/agents/{agent_id}/chat/completions/stream",
        json_body={"stream": True, "messages": [{"role": "user", "content": ECHO_QUERY_2}]},
        headers={"Accept": "text/event-stream"}, stream=True, timeout=300)
    expect(resp.status_code == 200, f"流式补全 HTTP {resp.status_code}：{resp.text[:300]}")
    ctype = resp.headers.get("Content-Type", "")
    expect("text/event-stream" in ctype, f"Content-Type 应为 text/event-stream，实得 {ctype}")
    raw = ""
    for chunk in resp.iter_content(chunk_size=None):
        raw += chunk.decode("utf-8", "replace")
    frames = parse_sse(raw)
    expect(frames, f"没有解析到 SSE 帧：{raw[:300]}")
    expect(frames[-1]["data"] == "[DONE]", f"最后一帧应是 [DONE]：{frames[-1]['raw']}")
    chunks = [f for f in frames if isinstance(f["data"], dict)]
    expect(chunks, "SSE 帧里没有 JSON 载荷")
    for frame in chunks:
        data = frame["data"]
        expect(data.get("object") == "chat.completion.chunk",
               f"帧 object 应为 chat.completion.chunk：{data.get('object')}")
        expect(isinstance(data.get("choices"), list), f"帧缺 choices 数组：{frame['raw']}")
    text = stream_text(frames)
    expect(text.strip() == ECHO_QUERY_2,
           f"流式拼接内容不一致：期望 {ECHO_QUERY_2!r}，实得 {text!r}")
    c.state["stream_frames"] = len(frames)
    c.dump("07-stream-frames", frames)
    c.note(f"SSE {len(frames)} 帧（含 [DONE]）")


def case_a08(c: Ctx):
    """消息回灌：会话详情与消息分页都能读回一问一答。"""
    agent_id = c.state["agent_id"]
    session_id = c.state["session_id"]
    detail = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/sessions/{session_id}")
    messages = detail.get("message") or []
    roles = [m.get("role") for m in messages]
    expect("user" in roles and "assistant" in roles,
           f"会话详情缺一问一答：{roles}")
    page = c.admin.ok(
        "GET", f"/api/v1/agents/{agent_id}/sessions/{session_id}/messages?page=1&page_size=50")
    items = page.get("items") or []
    expect(len(items) >= 2, f"消息分页只有 {len(items)} 条")
    assistant = [m for m in items if m.get("role") == "assistant"]
    expect(assistant, "消息分页缺 assistant 消息")
    request_ids = [m.get("request_id") for m in assistant if m.get("request_id")]
    expect(request_ids, f"assistant 消息缺 request_id（计量对账的键）：{assistant[0]}")
    c.state["assistant_request_id"] = request_ids[0]
    c.state["message_count"] = len(items)
    c.dump("08-messages", {"detail": detail, "page": page})
    c.note(f"消息 {len(items)} 条，request_id={request_ids[0]}")


def case_a09(c: Ctx):
    """发布落版本：publish 必须写 version 行（否则版本页永远空、回滚无对象）。"""
    agent_id = c.state["agent_id"]
    released = c.admin.ok("POST", f"/api/v1/agents/{agent_id}/publish", json_body={"release": True})
    expect(released.get("release") is True, f"发布后 release 应为 true：{released}")

    versions = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/versions")
    expect(isinstance(versions, list), f"版本列表不是数组：{versions}")
    expect(versions, "发布后版本列表为空 —— publish 没走引擎的 /publish，版本历史没落库")
    version = versions[0]
    expect(version.get("id"), f"版本缺 id：{version}")
    expect(version.get("dsl"), f"版本缺 dsl 快照：{version}")
    expect(version.get("release") is True, f"版本 release 应为 true：{version.get('release')}")
    # 引擎时间戳是**毫秒**：小于 1e12 的说明单位是秒，前端再乘 1000 就会印出 5 万年。
    stamp = int(version.get("update_time") or 0)
    expect(stamp > 10 ** 12,
           f"版本 update_time={stamp} 不是毫秒时间戳（秒级值会让界面印出 58852 年）")
    c.state["version_id"] = version["id"]
    c.state["version_update_time"] = stamp
    c.dump("09-version", versions)

    # 下线：release=false 只翻标记，不新增版本。
    down = c.admin.ok("POST", f"/api/v1/agents/{agent_id}/publish", json_body={"release": False})
    expect(down.get("release") is False, f"下线后 release 应为 false：{down}")
    after = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/versions")
    expect(len(after) == len(versions),
           f"下线不该新增版本：{len(versions)} → {len(after)}")
    c.note(f"版本 {version['id']}，update_time={stamp}")


def case_a10(c: Ctx):
    """版本回滚：改 DSL → 回滚 → 画布回到版本快照。"""
    agent_id = c.state["agent_id"]
    version_id = c.state.get("version_id")
    if not version_id:
        raise CaseSkip("A09 没有产出可回滚的版本")
    changed = c.admin.ok("PUT", f"/api/v1/agents/{agent_id}", json_body={
        "dsl": echo_dsl("已改写的固定回答")})
    expect(changed, "PUT 未返回主体")
    detail = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/detail")
    expect(dsl_message_content(detail.get("dsl")) == "已改写的固定回答",
           "PUT 后 DSL 没生效")

    version = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/versions/{version_id}")
    expect(version.get("id") == version_id, f"版本详情 id 不匹配：{version.get('id')}")
    expect(version.get("dsl"), f"版本详情缺 dsl：{version}")

    c.admin.ok("POST", f"/api/v1/agents/{agent_id}/versions/{version_id}/rollback")
    restored = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/detail")
    expect(dsl_message_content(restored.get("dsl")) == "{sys.query}",
           f"回滚后 DSL 未恢复：{dsl_message_content(restored.get('dsl'))!r}")
    c.dump("10-rollback", {"version": version.get("id"), "dsl": restored.get("dsl")})
    c.note("回滚把 Message 内容恢复为 {sys.query}")


def case_a11(c: Ctx):
    """会话删除：删掉后列表与详情都不再可见。"""
    agent_id = c.state.get("agent_id")
    session_id = c.state.get("session_id")
    if not agent_id or not session_id:
        raise CaseSkip("没有本次创建的会话")
    c.admin.ok("DELETE", f"/api/v1/agents/{agent_id}/sessions/{session_id}")
    listed = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/sessions?page=1&page_size=50")
    ids = [s.get("id") for s in listed.get("items") or []]
    expect(session_id not in ids, f"删除后会话仍在列表：{ids}")
    status, envelope = c.admin.api("GET", f"/api/v1/agents/{agent_id}/sessions/{session_id}")
    expect(status == 404, f"删除后会话详情应 404，实得 {status}：{envelope}")
    c.state["session_id"] = ""
    c.state["session_deleted"] = True
    c.note("会话已删除")


def case_a12(c: Ctx):
    """权限与隔离：viewer 只读、跨工作区 404。"""
    agent_id = c.state["agent_id"]

    viewer = ensure_viewer(c)
    status, _ = viewer.api("GET", "/api/v1/agents?page=1&page_size=10")
    expect(status == 200, f"viewer 读智能体列表应 200，实得 {status}")
    status, envelope = viewer.api("POST", "/api/v1/agents", json_body={
        "title": f"rgx-verify-agent-viewer-{c.stamp}", "dsl": echo_dsl(),
        "release": False, "canvas_category": "agent_canvas"})
    expect(status == 403, f"viewer 创建智能体应 403，实得 {status}：{envelope}")
    status, envelope = viewer.api(
        "POST", f"/api/v1/agents/{agent_id}/chat/completions",
        json_body={"messages": [{"role": "user", "content": "x"}], "stream": False})
    expect(status == 403, f"viewer 执行智能体应 403，实得 {status}：{envelope}")

    foreign = ensure_foreign_admin(c)
    status, envelope = foreign.api("GET", f"/api/v1/agents/{agent_id}/detail")
    expect(status == 404, f"跨工作区读详情应 404，实得 {status}：{envelope}")
    status, envelope = foreign.api(
        "POST", f"/api/v1/agents/{agent_id}/publish", json_body={"release": True})
    expect(status == 404, f"跨工作区发布应 404，实得 {status}：{envelope}")
    c.note("viewer 403（写/执行），跨工作区 404")


def case_a13(c: Ctx):
    """审计：智能体的每条写/执行动作都入链（按 resource_id 认行）。

    先自己制造 `agent.update`：没有别的用例会改标题，若直接断言它存在，等于
    断言一条没人发过的请求。回滚与会话删除同理，只有真跑过才要求入链。
    """
    agent_id = c.state["agent_id"]
    detail = c.admin.ok("GET", f"/api/v1/agents/{agent_id}/detail")
    title = detail.get("title") or c.state.get("agent_title") or agent_id
    updated = c.admin.ok("PUT", f"/api/v1/agents/{agent_id}",
                         json_body={"title": f"{title}-audited"})
    expect(updated.get("title") == f"{title}-audited",
           f"PUT 未改标题：{updated.get('title')}")

    expected = {"agent.create", "agent.update", "agent.publish",
                "agent.session.create", "agent.completion", "agent.completion.stream"}
    if c.state.get("version_id"):
        expected.add("agent.version.rollback")
    if c.state.get("session_deleted"):
        expected.add("agent.session.delete")

    rows = {}
    pages_read = 0
    for page in range(1, 11):
        data = c.admin.ok("GET", f"/api/v1/audit?scope=all&page={page}&page_size=100")
        items = data.get("items") or []
        if not items:
            break
        pages_read += 1
        for row in items:
            if row.get("resource") == "agent" and row.get("resource_id") == agent_id:
                rows.setdefault(row.get("action"), row)
        if expected <= set(rows):
            break
    missing = expected - set(rows)
    expect(not missing,
           f"审计缺动作：{sorted(missing)}（已见 {sorted(rows)}，读了 {pages_read} 页）")
    c.state["audit_actions"] = sorted(rows)
    c.dump("13-audit", rows)
    c.note(f"审计动作 {len(rows)} 个全在链：{sorted(rows)}")


def case_a14(c: Ctx):
    """计量：补全请求落逐请求明细（`/usage/details`，按 request_id 对账）。

    `/usage` 是按 (tenant, date) 聚合的行，`request_id` 在那里没有逐请求含义；
    要证明「这一条补全被计费」，只能读明细面。
    """
    request_id = c.state.get("assistant_request_id")
    if not request_id:
        raise CaseSkip("没有可对账的 request_id（A08 未产出）")
    rows = []
    for page in range(1, 6):
        data = c.admin.ok("GET", f"/api/v1/usage/details?page={page}&page_size=100")
        items = data if isinstance(data, list) else (data.get("items") or [])
        if not items:
            break
        rows.extend(items)
        if any(r.get("request_id") == request_id for r in items):
            break
    match = [r for r in rows if r.get("request_id") == request_id]
    expect(match, f"usage 明细里找不到 request_id={request_id}（共读 {len(rows)} 行）")
    row = match[0]
    expect(int(row.get("tokens_in") or 0) > 0, f"usage.tokens_in 应 >0：{row}")
    expect(int(row.get("tokens_out") or 0) > 0, f"usage.tokens_out 应 >0：{row}")
    expect(row.get("model") == "agent", f"usage.model 应为 agent：{row.get('model')}")
    expect(row.get("scenario") == "agent", f"usage.scenario 应为 agent：{row.get('scenario')}")
    c.state["usage_row"] = row
    c.dump("14-usage", row)
    c.note(f"usage tokens_in={row.get('tokens_in')} model={row.get('model')}")

def pipeline_dsl():
    """File → Parser：最小可解析的数据管道画布（dataflow_canvas）。"""
    return {
        "components": {
            "File": {"downstream": ["Parser:P"], "upstream": [],
                     "obj": {"component_name": "File", "params": {}}},
            "Parser:P": {
                "downstream": [], "upstream": ["File"],
                "obj": {"component_name": "Parser", "params": {
                    "outputs": {"text": {"type": "string", "value": ""}},
                    "setups": [{"fileFormat": "markdown", "output_format": "text",
                                "preprocess": "main_content",
                                "flatten_media_to_text": False}],
                }},
            },
        },
        "graph": {
            "nodes": [
                {"id": "File", "type": "beginNode", "position": {"x": 60, "y": 200},
                 "data": {"label": "File", "name": "File"},
                 "sourcePosition": "right", "targetPosition": "left"},
                {"id": "Parser:P", "type": "parserNode", "position": {"x": 320, "y": 200},
                 "data": {"label": "Parser", "name": "Parser"},
                 "sourcePosition": "right", "targetPosition": "left"},
            ],
            "edges": [{"id": "xy-edge__Filestart-Parser:Pend", "source": "File",
                       "target": "Parser:P", "sourceHandle": "start", "targetHandle": "end"}],
        },
        "retrieval": [], "history": [], "path": [], "variables": [],
        "messages": [], "globals": {"sys.history": []},
    }


def case_a16(c: Ctx):
    """管道画布不接受对话：4xx/40162，而不是「节点级错误」当成回答下发。

    dataflow_canvas 的职责是把文档解析成文本块。曾经对管道画布发对话请求时，
    引擎回 200 + `component "File" invoke: File: file: inputs missing doc_id`，
    前端把它当助手说的话渲染出来。这条用例锁住「拒绝」这条契约。
    """
    title = f"rgx-verify-pipeline-{c.stamp}-{c.run_id}"
    created = c.admin.ok("POST", "/api/v1/agents", json_body={
        "title": title, "dsl": pipeline_dsl(), "release": False,
        "canvas_category": "dataflow_canvas"})
    pipeline_id = created.get("id")
    expect(pipeline_id, f"管道画布创建未返回 id：{created}")
    expect(created.get("canvas_category") == "dataflow_canvas",
           f"canvas_category={created.get('canvas_category')}")
    c.state["pipeline_agent_id"] = pipeline_id
    try:
        status, envelope = c.admin.api(
            "POST", f"/api/v1/agents/{pipeline_id}/chat/completions",
            json_body={"stream": False, "messages": [{"role": "user", "content": "你好"}]})
        expect(status == 400, f"管道画布对话应 400，实得 {status}：{str(envelope)[:300]}")
        expect(envelope.get("code") == 40162,
               f"管道画布对话应 40162，实得 {envelope.get('code')}：{envelope}")

        # 流式入口已发 200 响应头，错误只能走帧内；关键是不能回引擎的节点级报错。
        resp = c.admin.request(
            "POST", f"/api/v1/agents/{pipeline_id}/chat/completions/stream",
            json_body={"stream": True, "messages": [{"role": "user", "content": "你好"}]},
            headers={"Accept": "text/event-stream"}, stream=True, timeout=120)
        raw = ""
        for chunk in resp.iter_content(chunk_size=None):
            raw += chunk.decode("utf-8", "replace")
        expect("NodeRunError" not in raw, f"流式帧泄漏引擎节点错误：{raw[:300]}")
        expect("data pipeline" in raw, f"流式帧应说明这是数据管道：{raw[:300]}")
        c.dump("16-pipeline-chat", {"status": status, "envelope": envelope, "stream": raw[:1200]})
        c.note("管道画布对话被拒（400/40162），流式帧不含引擎节点错误")
    finally:
        c.admin.api("DELETE", f"/api/v1/agents/{pipeline_id}")


def case_a15(c: Ctx):
    """清理：删除智能体 → 列表回落、详情 404（结束态）。"""
    agent_id = c.state.get("agent_id")
    if not agent_id:
        raise CaseSkip("没有本次创建的智能体")
    c.admin.ok("DELETE", f"/api/v1/agents/{agent_id}")
    status, envelope = c.admin.api("GET", f"/api/v1/agents/{agent_id}/detail")
    expect(status == 404, f"删除后详情应 404，实得 {status}：{envelope}")
    data = c.admin.ok("GET", "/api/v1/agents?page=1&page_size=100")
    ids = [row.get("id") for row in data.get("items") or []]
    expect(agent_id not in ids, f"删除后列表仍可见：{agent_id}")
    before = c.state.get("agents_before")
    expect(data.get("total") == before,
           f"删除后总数应回到 {before}，实得 {data.get('total')}")
    c.state["agent_created"] = False
    c.state["agent_deleted"] = True
    c.note(f"已删除，总数回到 {before}")


# --------------------------------------------------------------------------- #
# 辅助账号
# --------------------------------------------------------------------------- #
def require_verify_password() -> str:
    """A temporary account needs a password; the operator supplies it, the file does not."""
    if not VERIFY_PASSWORD:
        raise SystemExit("RGX_PASSWORD / RGX_VERIFY_PASSWORD is required to create the verify accounts")
    return VERIFY_PASSWORD


def ensure_viewer(c: Ctx):
    if c.viewer:
        return c.viewer
    password = require_verify_password()
    username = f"rgx-verify-agent-viewer-{c.stamp}-{c.run_id}"
    tenant_id = (c.admin.user or {}).get("tenant_id") or ""
    c.admin.ok("POST", "/api/v1/users", json_body={
        "username": username, "password": password, "role": "viewer",
        "tenant_id": tenant_id, "email": f"{username}@example.invalid"})
    c.state.setdefault("verify_usernames", []).append(username)
    client = Client(c.base)
    client.login(username, password)
    c.viewer = client
    return client


def ensure_foreign_admin(c: Ctx):
    """另一个工作区的管理员：跨工作区访问必须 404，而不是 200/500。"""
    if c.foreign:
        return c.foreign
    own_tenant = (c.admin.user or {}).get("tenant_id") or ""
    tenants = c.admin.ok("GET", "/api/v1/tenants?scope=all&page=1&page_size=100")
    other = [t for t in tenants.get("items") or [] if t.get("id") != own_tenant]
    if not other:
        raise CaseSkip("环境里只有一个工作区，无法验证跨工作区隔离")
    tenant_id = other[0]["id"]
    password = require_verify_password()
    username = f"rgx-verify-agent-foreign-{c.stamp}-{c.run_id}"
    c.admin.ok("POST", "/api/v1/users", json_body={
        "username": username, "password": password, "role": "tenant_admin",
        "tenant_id": tenant_id, "email": f"{username}@example.invalid"})
    c.state.setdefault("verify_usernames", []).append(username)
    client = Client(c.base)
    client.login(username, password)
    c.foreign = client
    c.state["foreign_tenant"] = tenant_id
    return client


def cleanup(c: Ctx):
    """只清理由本脚本创建的资源。"""
    agent_id = c.state.get("agent_id")
    if agent_id and c.state.get("agent_created"):
        try:
            c.admin.api("DELETE", f"/api/v1/agents/{agent_id}")
        except Exception as exc:  # noqa: BLE001
            print(f"[cleanup] agent {agent_id}: {exc}")
    if c.state.get("verify_usernames"):
        users = c.admin.api("GET", "/api/v1/users?page=1&page_size=100")[1].get("data") or {}
        wanted = set(c.state["verify_usernames"])
        for item in users.get("items") or []:
            if item.get("username") in wanted:
                c.admin.api("DELETE", f"/api/v1/users/{item['id']}")


# --------------------------------------------------------------------------- #
# 主流程
# --------------------------------------------------------------------------- #
CASES = [
    ("A01", "环境就绪与部署指纹", case_a01),
    ("A02", "智能体列表基线", case_a02),
    ("A03", "创建与重名/空 DSL 错误码", case_a03),
    ("A04", "详情与 DSL 往返", case_a04),
    ("A05", "会话创建与列表", case_a05),
    ("A06", "非流式补全与 usage", case_a06),
    ("A07", "流式补全与 SSE 帧", case_a07),
    ("A08", "消息回灌与 request_id", case_a08),
    # A09 发布会在引擎里落版本，A10 依赖它；A11 删会话必须在 A13 审计前跑完
    # （session.delete 也是被审计的动作）。
    ("A09", "发布落版本（版本历史）", case_a09),
    ("A10", "版本回滚恢复 DSL", case_a10),
    ("A11", "会话删除", case_a11),
    ("A12", "权限与工作区隔离", case_a12),
    ("A13", "审计链覆盖", case_a13),
    ("A14", "用量计量对账", case_a14),
    ("A15", "清理与回退（收尾）", case_a15),
    ("A16", "管道画布不接受对话", case_a16),
]


def parse_args(argv):
    parser = argparse.ArgumentParser(description="智能体真实环境端到端验证")
    parser.add_argument("--base", default=DEFAULT_BASE)
    parser.add_argument("--user", default=os.environ.get("RGX_VERIFY_USER", "admin"))
    parser.add_argument("--password", default=os.environ.get("RGX_VERIFY_PASSWORD"))
    parser.add_argument("--only", default="")
    parser.add_argument("--skip", default="")
    parser.add_argument("--keep", action="store_true")
    parser.add_argument("--stamp", default="")
    return parser.parse_args(argv)


def read_admin_password(args):
    # The gate exports RGX_VERIFY_PASSWORD; --password exists for a person running
    # one case by hand. There is deliberately no file fallback: a password read out
    # of a developer's localenv is not a credential this repository can ship.
    return (args.password or "").strip()


def require_base(base: str) -> str:
    """The gate exports RGX_VERIFY_BASE from RGX_BASE; nothing else may stand in for it.

    This file used to default to one LAN address, which made "PASS" mean "the
    author's test box happened to be up".
    """
    value = (base or "").strip()
    if not value:
        raise SystemExit("RGX_BASE / RGX_VERIFY_BASE is required: this suite talks to a deployment")
    return value


def main(argv=None):
    args = parse_args(argv or sys.argv[1:])
    args.base = require_base(args.base)
    args.password = read_admin_password(args)
    if not args.password:
        raise SystemExit("RGX_PASSWORD / RGX_VERIFY_PASSWORD is required")
    # --password is the one-by-hand path; the module constant is what the account
    # helpers read, so the two must be the same value or a hand run creates accounts
    # with an empty password.
    global VERIFY_PASSWORD
    VERIFY_PASSWORD = args.password
    selected = [cid.strip() for cid in args.only.split(",") if cid.strip()]
    skipped = {cid.strip() for cid in args.skip.split(",") if cid.strip()}
    plan = [item for item in CASES
            if (not selected or item[0] in selected) and item[0] not in skipped]

    c = Ctx(args)
    print(f"== 智能体端到端验证 {c.base}  stamp={c.stamp}")
    print(f"   证据目录 {c.root}")

    try:
        c.admin.login(args.user, args.password)
    except CaseFail as exc:
        print(f"!! 登录失败：{exc}")
        return 2
    c.state["user_tenant"] = (c.admin.user or {}).get("tenant_id")

    env_broken = False
    for cid, title, func in plan:
        started = time.time()
        print(f"\n-- {cid} {title}")
        try:
            func(c)
            status, detail = "PASS", ""
        except EnvBroken as exc:
            status, detail = "ENV-BROKEN", str(exc)
            env_broken = True
        except CaseSkip as exc:
            status, detail = "SKIP", str(exc)
        except EnvLimit as exc:
            status, detail = "ENV-LIMIT", str(exc)
        except CaseFail as exc:
            status, detail = "FAIL", str(exc)
        except Exception as exc:  # noqa: BLE001 - 未预期异常也要落盘
            status = "FAIL"
            detail = f"{type(exc).__name__}: {exc}"
            c.dump(f"{cid.lower()}-traceback", traceback.format_exc())
        elapsed = time.time() - started
        c.results.append({"id": cid, "title": title, "status": status,
                          "detail": detail, "seconds": round(elapsed, 1)})
        mark = {"PASS": "PASS", "FAIL": "FAIL", "SKIP": "SKIP",
                "ENV-LIMIT": "LIMIT", "ENV-BROKEN": "BROKEN"}[status]
        print(f"   [{mark}] {detail[:300]}")
        c.save_state()
        if env_broken:
            break

    if not args.keep:
        print("\n-- 清理")
        try:
            cleanup(c)
            print("   已清理本次创建的资源")
        except Exception as exc:  # noqa: BLE001
            print(f"   清理异常：{exc}")
    else:
        print(f"\n-- 保留现场（--keep）：agent={c.state.get('agent_id')}")

    write_report(c, env_broken)
    failed = [r for r in c.results if r["status"] == "FAIL"]
    print(f"\n== 结果：{len(c.results) - len(failed)}/{len(c.results)} 通过"
          f"（FAIL {len(failed)}）；报告 {os.path.join(c.root, 'report.md')}")
    if env_broken:
        return 2
    return 1 if failed else 0


def write_report(c: Ctx, env_broken):
    path = os.path.join(c.root, "report.md")
    lines = [
        f"# 智能体真实环境验证 · {c.stamp}",
        "",
        f"- 环境：{c.base}",
        f"- 账号：{c.args.user}（tenant {(c.admin.user or {}).get('tenant_id')}）",
        f"- 前端：{c.state.get('frontend_asset', '?')}",
        f"- 智能体：{c.state.get('agent_id', '?')}（{c.state.get('agent_title', '?')}）",
        "",
        "| 用例 | 说明 | 结果 | 耗时(s) | 详情 |",
        "| --- | --- | --- | --- | --- |",
    ]
    for item in c.results:
        detail = item["detail"].replace("|", "\\|").replace("\n", " ")[:260]
        lines.append(f"| {item['id']} | {item['title']} | {item['status']} | "
                     f"{item['seconds']} | {detail} |")
    if c.notes:
        lines += ["", "## 观察", ""]
        lines += [f"- {note}" for note in c.notes]
    if env_broken:
        lines += ["", "**环境不可用：部署的是旧镜像，先跑 deploy.sh。**"]
    lines += ["", "## 关键事实", "", "```json",
              json.dumps({k: c.state.get(k) for k in
                          ("agent_id", "version_id", "version_update_time",
                           "stream_frames", "message_count", "assistant_request_id",
                           "audit_actions", "usage_row", "agents_before")},
                         ensure_ascii=False, indent=2, default=str),
              "```"]
    with open(path, "w", encoding="utf-8") as fh:
        fh.write("\n".join(lines) + "\n")


if __name__ == "__main__":
    sys.exit(main())
