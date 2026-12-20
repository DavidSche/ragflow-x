#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""报告类回答 · 真实环境端到端验证（doc/environment/verification/44_*.md）。

设计原则
--------
1. 只用 test/ 下的真实安全生产文档，不新造语料；数据集/报告/用户都由本脚本创建，
   结尾清理（--keep 保留现场）。
2. 断言按契约写死：错误码、状态机、字节头、幂等语义。期望值不从实现里反推。
3. 每个用例单独计数（PASS/FAIL/SKIP/ENV-LIMIT），证据落盘到
   tmp/report-verify-<stamp>/，失败时也能看到原始响应。

用法
----
  python scripts/release-gate/live/report_live_verify.py                 # 全量（小语料）
  python scripts/release-gate/live/report_live_verify.py --only R01,R06  # 指定用例
  python scripts/release-gate/live/report_live_verify.py --dataset <id>  # 复用已入库数据集
  python scripts/release-gate/live/report_live_verify.py --keep --corpus full

退出码：0 全 PASS；1 有 FAIL；2 环境不可用（登录/就绪/旧镜像）。
"""

from __future__ import annotations

import argparse
import hashlib
import io
import json
import os
import re
import sys
import time
import traceback
import uuid
import zipfile

try:
    import requests
except ImportError:  # pragma: no cover - environment guard
    sys.exit("需要 requests：python -m pip install requests")

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
DEFAULT_BASE = os.environ.get("RGX_VERIFY_BASE", "")
DOC_DIR = os.path.join(
    REPO, "test", "山东省属企业及其下属企业安全生产风险点防控情况的报告-docs")

# 小语料：3 个 md + 1 个 docx（docx 走引擎真实解析器，md 走纯文本通道）。
SMALL_CORPUS = [
    "山东水设关于《山东省国资委关于进一步加强安全生产风险防控的通知》有关工作的总结报告.md",
    "山东高速集团关于安全生产风险防控有关情况的汇报.md",
    "山东科创企业安全风险点防控情况统计说明.md",
    "南郊集团关于梳理安全生产风险点防控情况的报告.docx",
]
CORPUS_EXT = (".md", ".docx", ".txt")
QUESTION = (
    "各省属企业安全生产风险点防控情况如何？请按制度要求逐条判定符合性，"
    "说明符合/部分符合/不符合的判断依据，并给出整改建议。"
)
TEMPLATE_KEY = "report-compliance"
EXPECTED_SECTIONS = ["background", "applicable_rules", "compliance", "gaps", "remediation"]
# 44105 = 本面的「结构/参数不合法」；44104=409 状态冲突；44114=幂等键专用；
# 40098 已在 web/src/lib/errors.ts 绑定「请选择嵌入模型」，都不许在此出现。
RETENTION_BAD_CODES = {44114, 44104, 40098}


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


def sha256_bytes(data):
    return hashlib.sha256(data).hexdigest()


def human_size(n):
    for unit in ("B", "KB", "MB"):
        if n < 1024 or unit == "MB":
            return f"{n:.0f}{unit}" if unit == "B" else f"{n:.1f}{unit}"
        n /= 1024.0


class Client:
    def __init__(self, base):
        self.base = base.rstrip("/")
        self.s = requests.Session()
        self.token = ""
        self.user = {}

    # -- raw ---------------------------------------------------------------
    def request(self, method, path, *, json_body=None, params=None, headers=None,
                files=None, data=None, stream=False, timeout=180, auth=True):
        h = dict(headers or {})
        if auth and self.token:
            h["Authorization"] = "Bearer " + self.token
        return self.s.request(
            method, self.base + path, json=json_body, params=params, headers=h,
            files=files, data=data, stream=stream, timeout=timeout)

    def api(self, method, path, *, want_status=None, **kw):
        """发请求并返回 (status, envelope)。envelope 是解析后的 JSON dict。"""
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
        """成功调用：HTTP 2xx 且 envelope.code == 0，返回 data。"""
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
        self.root = os.path.join(REPO, "tmp", f"report-verify-{self.stamp}")
        self.evidence_dir = os.path.join(self.root, "evidence")
        self.artifact_dir = os.path.join(self.root, "artifacts")
        for d in (self.root, self.evidence_dir, self.artifact_dir):
            os.makedirs(d, exist_ok=True)
        self.admin = Client(self.base)
        self.secondary = None
        self.tertiary = None
        self.state = {}
        self.results = []
        self.notes = []

    # -- 证据 -------------------------------------------------------------
    def dump(self, name, obj):
        path = os.path.join(self.evidence_dir, name + ".json")
        with open(path, "w", encoding="utf-8") as fh:
            json.dump(obj, fh, ensure_ascii=False, indent=2, default=str)
        return path

    def keep_file(self, name, payload: bytes):
        path = os.path.join(self.artifact_dir, name)
        with open(path, "wb") as fh:
            fh.write(payload)
        return path

    def save_state(self):
        with open(os.path.join(self.root, "state.json"), "w", encoding="utf-8") as fh:
            json.dump(self.state, fh, ensure_ascii=False, indent=2, default=str)

    def note(self, text):
        self.notes.append(text)
        print(f"       · {text}")


# --------------------------------------------------------------------------- #
# 用例
# --------------------------------------------------------------------------- #
def case_r01(c: Ctx):
    """环境就绪 + 部署指纹（旧镜像立即 exit 2）。"""
    status, body = c.admin.api("GET", "/api/v1/readyz", auth=False)
    expect(status == 200 and body.get("status") == "ready",
           f"readyz 未就绪：{status} {body}")

    data = c.admin.ok("GET", "/api/v1/system/setup/status", auth=False)
    for key in ("initialized", "db_configured", "ragflow_up", "configured"):
        expect(data.get(key) is True, f"setup/status.{key} 应为 true：{data}")
    c.note(f"engine mode={data.get('mode')} provider={data.get('ragflow_provider')}")

    # 未鉴权探针要用全新会话：登录过的 requests.Session 会带 rgx_access cookie。
    anon = Client(c.base)
    status, _ = anon.api("GET", "/api/v1/reports")
    expect(status == 401, f"未带 token 的 /reports 应 401，实得 {status}")

    status, body = c.admin.api("GET", "/api/v1/report-retention")
    if status == 404:
        raise EnvBroken(
            "/report-retention 404 —— 部署的是旧镜像（该路由 2026-11-18 才注册），"
            "先部署一个测试环境（见 doc/environment/00-本机开发环境说明.md）再验证")
    expect(status == 200, f"/report-retention 返回 {status}：{body}")
    retention = body.get("data") or {}
    expect("report_days" in retention, f"retention 视图缺 report_days：{retention}")
    c.state["retention_original"] = retention
    c.dump("01-retention-view", retention)

    # 部署指纹（v2.11 的正文读路由）：不存在的报告必须在**已注册**的路由上报
    # 44109。未注册的路由会回一个没有业务码的 404 —— 那样后面 R18 的每一条
    # 断言都会在旧镜像上「通过」（因为全都期望 404），等于没验。
    status, body = c.admin.api(
        "GET", "/api/v1/reports/report-fingerprint-probe/revisions/1/sections")
    expect(status == 404 and body.get("code") == 44109,
           "正文读路由未注册（部署的是旧镜像）：期望 404/44109，"
           f"实得 {status}/{body.get('code')}")

    # A14 的追问路由同一条纪律：未注册会回一个没有业务码的 404，那样 R24 的
    # 「期望 404/44109」在旧镜像上会假装通过。
    status, body = c.admin.api(
        "GET", "/api/v1/reports/report-fingerprint-probe/follow-ups?revision=1")
    expect(status == 404 and body.get("code") == 44109,
           "追问建议路由未注册（部署的是旧镜像）：期望 404/44109，"
           f"实得 {status}/{body.get('code')}")

    templates = c.admin.ok("GET", "/api/v1/report-templates")
    row = next((t for t in templates if t.get("template_key") == TEMPLATE_KEY), None)
    expect(row is not None, f"模板目录缺 {TEMPLATE_KEY}")
    formats = (row.get("payload") or {}).get("output_formats") or []
    expect({"docx", "md"} <= set(formats), f"{TEMPLATE_KEY} output_formats={formats} 缺 docx/md")
    c.state["template_formats"] = formats
    c.state["template_version"] = row.get("version")
    if "pdf" not in formats:
        c.note("模板 output_formats 不含 pdf —— 旧镜像指纹")
    c.dump("01-template-catalogue", row)

    html = c.admin.s.get(c.base + "/", timeout=20).text
    match = re.search(r"assets/(index-[^\"']+\.js)", html)
    c.state["frontend_asset"] = match.group(1) if match else "<none>"
    c.note(f"frontend={c.state['frontend_asset']} template_v={row.get('version')} formats={formats}")


def case_r02(c: Ctx):
    """保留策略：越界/坏 body 的错误码归属 + overlay 落到新建报告。"""
    original = c.state.get("retention_original") or c.admin.ok("GET", "/api/v1/report-retention")
    report_days = original.get("report_days")

    cases = [
        ({"report_days": 3661}, "越界 TTL"),
        ({"report_days": "ninety"}, "body 类型非法"),
    ]
    for payload, label in cases:
        status, body = c.admin.api("PUT", "/api/v1/report-retention", json_body=payload)
        expect(status == 400, f"{label}：期望 400，实得 {status} {body}")
        code = body.get("code")
        expect(code == 44105, f"{label}：期望 code 44105，实得 {code}（{body.get('message')}）")
        expect(code not in RETENTION_BAD_CODES,
               f"{label}：借用了 {code}（44114=幂等键专用 / 44104=409 / 40098=请选择嵌入模型）")
        c.dump(f"02-retention-{label}", body)

    target = 180
    view = c.admin.ok("PUT", "/api/v1/report-retention", json_body={"report_days": target})
    expect(view.get("report_days") == target, f"PUT 后回读 report_days={view.get('report_days')}")
    again = c.admin.ok("GET", "/api/v1/report-retention")
    expect(again.get("report_days") == target, f"GET 回读 report_days={again.get('report_days')}")
    c.state["retention_180"] = True
    # 恢复原值：后续用例不该被这次的 overlay 影响。
    restore = {}
    if report_days:
        restore["report_days"] = report_days
    c.admin.ok("PUT", "/api/v1/report-retention", json_body=restore)
    restored = c.admin.ok("GET", "/api/v1/report-retention")
    expect(restored.get("report_days") == report_days,
           f"未恢复原 report_days: {restored.get('report_days')} != {report_days}")
    c.note(f"retention 越界/坏 body 均为 400/44105；180 生效后已恢复 {report_days}")


def case_r03(c: Ctx):
    """模板目录：section key 闭集与证据要求。"""
    templates = c.admin.ok("GET", "/api/v1/report-templates")
    row = next(t for t in templates if t.get("template_key") == TEMPLATE_KEY)
    payload = row["payload"]
    sections = payload["sections"]
    keys = [s["key"] for s in sections]
    expect(keys == EXPECTED_SECTIONS, f"section keys={keys}，期望 {EXPECTED_SECTIONS}")
    for sec in sections:
        expect(sec.get("title"), f"{sec['key']} 缺 title")
        expect(sec.get("prompt"), f"{sec['key']} 缺 prompt")
        if sec["key"] == "background":
            expect(sec.get("requires_evidence") is False,
                   "background 不应要求证据（背景/范围是自述）")
        else:
            expect(sec.get("requires_evidence") is True, f"{sec['key']} 应要求证据")
    expect(payload.get("outline_confirmation") == "required",
           f"outline_confirmation={payload.get('outline_confirmation')}")
    retrieval = payload.get("retrieval") or {}
    expect(int(retrieval.get("top_k") or 0) >= 1, f"retrieval.top_k={retrieval.get('top_k')}")
    limits = payload.get("limits") or {}
    expect(int(limits.get("max_sections") or 0) >= len(sections),
           f"limits.max_sections={limits.get('max_sections')} < sections={len(sections)}")
    c.state["section_titles"] = [s["title"] for s in sections]
    c.note(f"5 节：{[s['key'] for s in sections]}（4 节要求证据）")


def confirm_dataset_egress_ready(client: Client, dataset_id: str, where: str) -> None:
    """Confirm sensitivity=internal when a dataset is unclassified.

    v0.7.7's egress gate refuses external model calls unless every referenced
    knowledge asset is confirmed public/internal (403 + 42262). The live report
    creates its own dataset unclassified; confirm only sensitivity so the report
    pipeline can call the configured external model.
    """
    view = client.ok("GET", f"/api/v1/datasets/{dataset_id}/governance")
    field = ((view.get("fields") or {}).get("sensitivity") or {})
    if field.get("state") == "confirmed" and field.get("value") in {"public", "internal"}:
        return
    # platform_admin intentionally lacks knowledge-lifecycle:confirm:own
    # (435 §4.2); use a temporary tenant_admin actor and remove it immediately.
    suffix = uuid.uuid4().hex[:16]
    actor_user = f"gate_egress_{suffix}"
    actor_password = f"Gate!Aa1_{suffix}"
    created = client.ok("POST", "/api/v1/users", json_body={
        "username": actor_user,
        "password": actor_password,
        "email": actor_user + "@example.test",
        "role": "tenant_admin",
    })
    actor_id = (created or {}).get("id")
    expect(actor_id, f"创建临时 tenant_admin 失败：{created}")
    try:
        actor = Client(client.base)
        actor.login(actor_user, actor_password)
        actor.ok("POST", f"/api/v1/datasets/{dataset_id}/governance/confirm", json_body={
            "expected_governance_version": view.get("governance_version"),
            "fields": {"sensitivity": {
                "value": "internal",
                "reason": f"release-gate {where}: confirm sensitivity internal so external model egress is permitted",
            }},
        })
    finally:
        client.api("DELETE", f"/api/v1/users/{actor_id}")


def case_r04(c: Ctx):
    """语料入库：建数据集 → 上传 → 解析 → 检索命中。"""
    if c.args.dataset:
        c.state["dataset_id"] = c.args.dataset
        docs = c.admin.ok("GET", f"/api/v1/datasets/{c.args.dataset}/documents")
        expect(isinstance(docs, list) and docs, "复用数据集的文档列表为空")
        confirm_dataset_egress_ready(c.admin, c.args.dataset, "report live verify")
        c.note(f"复用数据集 {c.args.dataset}（{len(docs)} 篇）")
        return

    files = corpus_files(c.args.corpus)
    name = f"rgx-verify-report-{c.stamp}"
    ds = c.admin.ok("POST", "/api/v1/datasets", json_body={"name": name})
    ds_id = ds.get("id") or ds.get("dataset_id")
    expect(ds_id, f"建数据集未返回 id：{ds}")
    c.state["dataset_id"] = ds_id
    c.state["dataset_created"] = True
    confirm_dataset_egress_ready(c.admin, ds_id, "report live verify")
    c.note(f"数据集 {ds_id}（{name}，sensitivity=internal 已确认）")

    doc_ids = []
    for path in files:
        with open(path, "rb") as fh:
            blob = fh.read()
        status, body = c.admin.api(
            "POST", f"/api/v1/datasets/{ds_id}/documents",
            files={"file": (os.path.basename(path), blob)},
            data={"source_key": os.path.basename(path)}, timeout=300)
        expect(200 <= status < 300 and body.get("code") == 0,
               f"上传 {os.path.basename(path)} 失败：{status} {body}")
        doc = body.get("data") or {}
        doc_id = doc.get("id") or doc.get("document_id")
        expect(doc_id, f"上传未返回文档 id：{doc}")
        doc_ids.append(doc_id)
    c.note(f"上传 {len(doc_ids)} 篇")

    c.admin.ok("POST", f"/api/v1/datasets/{ds_id}/parse", json_body={"document_ids": doc_ids})

    deadline = time.time() + c.args.parse_timeout
    last = []
    while time.time() < deadline:
        docs = c.admin.ok("GET", f"/api/v1/datasets/{ds_id}/documents")
        last = docs or []
        if last and all(str(d.get("status")) == "3" and int(d.get("chunk_count") or 0) > 0
                        for d in last):
            break
        failed = [d for d in last if str(d.get("status")) == "4"]
        if failed:
            c.dump("04-parse-failed", failed)
            raise CaseFail("解析失败：" + "; ".join(
                f"{d.get('name')}: {d.get('progress_msg')}" for d in failed))
        time.sleep(5)
    else:
        c.dump("04-parse-timeout", last)
        raise CaseFail(
            "解析超时：" + "; ".join(f"{d.get('name')}={d.get('status')}"
                                     f"/{d.get('progress_msg')}" for d in last))
    c.dump("04-documents", last)
    total_chunks = sum(int(d.get("chunk_count") or 0) for d in last)
    expect(total_chunks > 0, "解析完成但 chunk 总数为 0")
    c.note(f"解析完成：{len(last)} 篇 / {total_chunks} chunks")

    # The first retrieval right after the last document reports status=3 is not a
    # deterministic read. Engine v1.1.0 answers it in ~21ms with zero chunks (the
    # question is never embedded), and the same dataset answers five chunks a few
    # seconds later — measured 2026-12-08 on two independent datasets
    # (rgx_knowledge_ops_event: 21ms/0 citations at 12:43:17, 274ms/5 at 12:44:08).
    # A single shot therefore encodes "the engine's index is visible within zero
    # seconds", which is neither R04's claim (the corpus became searchable) nor a
    # property any caller may rely on. Poll to a deadline and record how long it
    # took, so a genuinely broken index still fails — it fails after the deadline
    # with the last payload, not on the first unlucky read.
    probe = None
    started = time.time()
    deadline = started + c.args.retrieval_timeout
    while True:
        probe = c.admin.ok("POST", f"/api/v1/datasets/{ds_id}/retrieval-test",
                           json_body={"question": QUESTION, "page_size": 5})
        if int(probe.get("total") or 0) > 0:
            break
        if time.time() >= deadline:
            c.dump("04-retrieval-empty", probe)
            expect(False,
                   f"检索 {c.args.retrieval_timeout}s 内始终 0 命中（不是首读抖动）：{probe}")
        time.sleep(2)
    chunks = probe.get("chunks") or []
    expect(chunks and chunks[0].get("content"), "检索结果缺 content")
    c.dump("04-retrieval", probe)
    c.note(f"检索命中 {probe.get('total')}"
           f"（top1 {str(chunks[0].get('similarity'))[:6]}，"
           f"首读后 {time.time() - started:.1f}s 可见）")


def case_r05(c: Ctx):
    """能力体检：verdict 不得 blocked。"""
    ds_id = require(c, "dataset_id")
    view = c.admin.ok("POST", f"/api/v1/report-templates/{TEMPLATE_KEY}/capability-check",
                      json_body={"app_type": "report",
                                 "datasets": [{"role": "primary", "dataset_id": ds_id}]})
    c.dump("05-capability", view)
    verdict = view.get("verdict")
    expect(verdict in {"satisfied", "repairable", "probe_limited"},
           f"能力体检 verdict={verdict}（blocked 会挡住创建）")
    first = (view.get("datasets") or [{}])[0]
    c.state["capability_verdict"] = verdict
    c.note(f"verdict={verdict} dataset={first.get('verdict')} "
           f"embedding={first.get('embedding_model') or first.get('model') or '?'}")


def case_r06(c: Ctx):
    """创建报告 + 幂等键（A38）。"""
    ds_id = require(c, "dataset_id")
    key = str(uuid.uuid4())
    payload = {
        "title": f"验证报告-{c.stamp}",
        "question": QUESTION,
        "template_key": TEMPLATE_KEY,
        "template_version": 0,
        "datasets": [{"role": "primary", "dataset_id": ds_id}],
        "outline_confirmation": "required",
    }
    status, body = c.admin.api("POST", "/api/v1/reports", json_body=payload,
                               headers={"Idempotency-Key": key})
    expect(status == 202, f"创建报告期望 202，实得 {status}：{body}")
    data = body.get("data") or {}
    expect(data.get("created") is True, f"首次创建 created 应为 true：{data.get('created')}")
    report = data["report"]
    report_id = report["id"]
    expect(data["revision"]["revision"] == 1, f"首版 revision={data['revision']['revision']}")
    # 创建必须在返回前把第一个 slice 武装好（queued → running）：只有聚合落库而没有
    # dispatch 的报告会永远停在 queued/outlining，界面上看得见、永远不动、也不报错。
    expect(data["job"]["status"] == "running",
           f"创建后 job.status={data['job']['status']}（应为 running，必须是已武装的运行）")
    expect(data["job"].get("current_runtime_job_id"),
           "创建后 job 没有 current_runtime_job_id（slice 未武装，报告永不生成）")
    c.state.update(report_id=report_id, create_key=key, revision_no=1,
                   job_id=data["job"]["id"], reports_created=[report_id],
                   report_title=payload["title"], report_question=QUESTION)
    c.dump("06-create", data)
    c.note(f"report={report_id} job={data['job']['id']}")

    # 幂等重放：同一 key 必须回到同一个聚合，且 created=false。
    replay = c.admin.ok("POST", "/api/v1/reports", json_body=payload,
                        headers={"Idempotency-Key": key})
    expect(replay.get("created") is False, f"重放 created={replay.get('created')}（应 false）")
    expect(replay["report"]["id"] == report_id,
           f"重放换了一个 report id：{replay['report']['id']} != {report_id}")
    expect(replay["job"]["id"] == data["job"]["id"],
           f"重放换了一个 job id：{replay['job']['id']} != {data['job']['id']}")
    c.dump("06-idempotent-replay", replay)

    # 换 key = 另一份报告（随后清理）。
    other_key = str(uuid.uuid4())
    other = c.admin.ok("POST", "/api/v1/reports", json_body=payload,
                       headers={"Idempotency-Key": other_key})
    other_id = other["report"]["id"]
    expect(other_id != report_id, "不同幂等键应产生不同报告")
    c.state["extra_report_id"] = other_id
    c.state["reports_created"].append(other_id)
    c.note(f"不同 key 产生第二份报告 {other_id}（收尾清理）")

    # 缺幂等键 = 44114。
    status, body = c.admin.api("POST", "/api/v1/reports", json_body=payload)
    expect(status == 400 and body.get("code") == 44114,
           f"缺 Idempotency-Key 期望 400/44114，实得 {status}/{body.get('code')}")


def case_r07(c: Ctx):
    """提纲：非法 key 44105、确认 202、重复确认 44104。"""
    report_id = require(c, "report_id")
    job_id = require(c, "job_id")
    snapshot = wait_for(c, job_id, lambda s: s.get("status") == "awaiting_outline",
                        timeout=180, label="等待提纲就绪")
    sections = snapshot.get("sections") or []
    expect(len(sections) == len(EXPECTED_SECTIONS),
           f"提纲节数={len(sections)}，期望 {len(EXPECTED_SECTIONS)}")
    expect([s["section_key"] for s in sections] == EXPECTED_SECTIONS,
           f"提纲 key 顺序={[s['section_key'] for s in sections]}")
    c.state["outline_sections"] = [{"section_key": s["section_key"], "title": s["title"]}
                                   for s in sections]
    c.dump("07-outline-ready", sections)

    status, body = c.admin.api(
        "POST", f"/api/v1/reports/{report_id}/revisions/1/outline/confirm",
        json_body={"sections": [{"section_key": "no_such_section", "title": "x"}]})
    expect(status == 400 and body.get("code") == 44105,
           f"非法 section_key 期望 400/44105，实得 {status}/{body.get('code')}")

    first_title = sections[0]["title"]
    edited = [{"section_key": sections[0]["section_key"],
               "title": f"{first_title}（V1 {c.stamp}）"}]
    result = c.admin.ok("POST", f"/api/v1/reports/{report_id}/revisions/1/outline/confirm",
                        json_body={"sections": edited})
    expect(result.get("attempt_seq", 0) >= 2, f"attempt_seq={result.get('attempt_seq')}")
    c.state["v1_marker"] = edited[0]["title"]
    c.state["outline_confirmed"] = True
    c.dump("07-outline-confirm", result)

    status, body = c.admin.api("POST", f"/api/v1/reports/{report_id}/revisions/1/outline/confirm",
                               json_body={"sections": []})
    expect(status == 409 and body.get("code") == 44104,
           f"重复确认期望 409/44104，实得 {status}/{body.get('code')}")
    c.note(f"确认成功（attempt {result.get('attempt_seq')}），重复确认 409/44104")


def case_r08(c: Ctx):
    """事件流断线续传（A22）：Last-Event-ID 不重不漏。"""
    job_id = require(c, "job_id")

    first = read_stream(c, job_id, stop_event_types={"section.started"},
                        deadline=time.time() + 300, max_frames=8)
    expect(first["frames"], "首次订阅没有读到任何事件帧")
    seqs = [f["seq"] for f in first["frames"]]
    expect(seqs == sorted(seqs) and len(set(seqs)) == len(seqs),
           f"首次订阅 seq 非严格递增：{seqs}")
    last_seq = seqs[-1]
    c.state["last_event_id"] = last_seq
    c.dump("08-events-first", first["frames"])
    already_terminal = any(f.get("terminal") for f in first["frames"])
    c.note(f"首段读到 {len(seqs)} 帧，last_seq={last_seq}，主动断开")

    second = read_stream(c, job_id, last_event_id=last_seq,
                         deadline=time.time() + c.args.timeout, max_frames=500)
    frames2 = second["frames"]
    if already_terminal and not frames2:
        # 事件太少（本次生成极快），没有可续传的帧；不判 FAIL，但不能装作验过。
        raise CaseSkip("首次订阅已读到终态，无可续传帧（本次生成过快）")
    expect(frames2, "续传没有读到任何事件帧")
    expect(frames2[0]["seq"] > last_seq,
           f"续传首帧 seq={frames2[0]['seq']} 未超过 Last-Event-ID={last_seq}（会重放）")
    merged = seqs + [f["seq"] for f in frames2]
    expect(len(set(merged)) == len(merged), "续传与首段存在重复 seq")
    expect(merged == sorted(merged), f"合并后 seq 非递增：{merged}")
    gap = (merged[-1] - merged[0] + 1) - len(merged)
    if gap:
        c.note(f"序号跳空 {gap} 个（记录，不判 FAIL：非每条事件都必发）")
    terminal = [f for f in frames2 if f.get("terminal")]
    expect(terminal, "续传没读到终态帧（job.succeeded/partial/failed/cancelled）")
    # 消息在 expect() 里才格式化：写成 f-string 时即使断言成立也会先求值，
    # 于是 job.partial 的这次运行（file_obj 为空）抛出 IndexError —— full5/full8
    # 的 R08 都是这个假故障，不是流的问题。
    failed = [f for f in frames2 if f["event"] == "job.failed"]
    expect(not failed, "生成失败：%s" % (json.dumps(failed[0].get("data"), ensure_ascii=False)[:300] if failed else ""))
    c.state["terminal_event"] = terminal[-1]["event"]
    c.dump("08-events-second", frames2)
    c.note(f"续传 {len(frames2)} 帧，终态 {terminal[-1]['event']}")

    replay = read_stream(c, job_id, after=0, deadline=time.time() + 120, max_frames=1000,
                         stop_on_terminal=True)
    replay_seqs = {f["seq"] for f in replay["frames"]}
    missing = set(merged) - replay_seqs
    expect(not missing, f"全量重放缺少 {len(missing)} 个已见 seq：{sorted(missing)[:10]}")
    c.dump("08-events-replay", replay["frames"])
    c.note(f"全量重放 {len(replay_seqs)} 帧，覆盖全部已见 seq")


def case_r09(c: Ctx):
    """生成终态与状态机一致性（A39）。"""
    job_id = require(c, "job_id")
    snapshot = wait_for(c, job_id, lambda s: s.get("terminal") is True,
                        timeout=c.args.timeout, label="等待生成终态")
    c.dump("09-snapshot-terminal", snapshot)
    job_status = snapshot.get("status")
    revision = snapshot.get("revision") or {}
    rev_status = revision.get("status")
    expect(job_status in {"succeeded", "partial", "failed", "cancelled"},
           f"终态 job.status={job_status}")
    if job_status in {"failed", "cancelled"}:
        c.dump("09-failure", snapshot)
        raise CaseFail(f"生成未成功：job={job_status} rev={rev_status} "
                       f"error={snapshot.get('error_code')} stage={snapshot.get('stage')}")
    expect(rev_status == "published", f"revision.status={rev_status}（应 published）")
    # 终态的 stage 必须是流水线的收官位：full6 曾以 stage=section_writing 发布
    # partial（最后一个写 stage 的人是写节/跳节），前端会把它读成“还在写”。
    expect(snapshot.get("stage") == "assembling",
           f"终态 stage={snapshot.get('stage')}（应 assembling）")

    completeness = revision.get("completeness")
    gaps = snapshot.get("gaps") or []
    if completeness == "full":
        expect(not gaps, f"completeness=full 却带了 {len(gaps)} 条 gaps")
    else:
        expect(completeness == "partial", f"completeness={completeness}")
        expect(gaps, "completeness=partial 但没有披露任何 gap（静默缺节）")
        for gap in gaps:
            reason = gap.get("reason") or gap.get("gap_reason")
            expect(reason, f"gap 缺 reason：{gap}")

    sections = snapshot.get("sections") or []
    expect(len(sections) == len(EXPECTED_SECTIONS), f"终态节数={len(sections)}")
    for sec in sections:
        if sec["status"] == "succeeded":
            # claim_count 在 P0 仍是 0（写节时固定写 0），这里只核对引用数。
            if sec.get("requires_evidence"):
                expect(int(sec.get("citation_count") or 0) > 0,
                       f"{sec['section_key']} 要求证据却 0 引用")
        elif sec["status"] in {"failed", "skipped"}:
            expect(any(g.get("section_key") == sec["section_key"] for g in gaps),
                   f"{sec['section_key']} 是 {sec['status']} 却没进 gaps（未披露）")
        else:
            raise CaseFail(f"{sec['section_key']} 终态仍是非终态 status={sec['status']}")

    tokens = snapshot.get("tokens") or {}
    expect(any(int(tokens.get(k) or 0) for k in ("envelope", "actual", "charged")),
           f"token 账本全零：{tokens}")
    expect(snapshot.get("progress_total") == len(EXPECTED_SECTIONS),
           f"progress_total={snapshot.get('progress_total')} 与节数 {len(EXPECTED_SECTIONS)} 不符")
    # progress_done 是“写成功的节数”（doc/288 §7.10 的发布矩阵），失败/跳过节不计数；
    # 只有 job.succeeded 才可能 equal 到 progress_total，partial 必然是 3/5 这种形状。
    succeeded = sum(1 for sec in sections if sec["status"] == "succeeded")
    expect(int(snapshot.get("progress_done") or 0) == succeeded,
           f"progress_done={snapshot.get('progress_done')} 与 succeeded 节数 {succeeded} 不符")
    if job_status == "succeeded":
        expect(snapshot.get("progress_done") == snapshot.get("progress_total"),
               f"job.succeeded 但 progress {snapshot.get('progress_done')}/"
               f"{snapshot.get('progress_total')} 未收口")
    elif job_status == "partial":
        expect(int(snapshot.get("progress_done") or 0) < int(snapshot.get("progress_total") or 0),
               f"job.partial 却 progress 满格（缺节未披露）")
    else:
        expect(int(snapshot.get("progress_done") or 0) <= int(snapshot.get("progress_total") or 0),
               f"progress_done 超过 progress_total，账本自相矛盾")
    expect(revision.get("execution_snapshot_hash"),
           "revision 缺 execution_snapshot_hash（A8 不可复现）")
    c.state["v1_snapshot"] = {
        "job_status": job_status, "completeness": completeness, "gaps": gaps,
        "metrics": revision.get("metrics"), "tokens": tokens,
        "sections": [{k: s[k] for k in ("section_key", "status", "citation_count",
                                        "claim_count", "quality_status")} for s in sections],
    }
    c.note(f"terminal={job_status} completeness={completeness} gaps={len(gaps)} "
           f"tokens={tokens.get('actual')}")


def case_r10(c: Ctx):
    """导出与下载（A30 幂等 / A47 downloadable）。"""
    report_id = require(c, "report_id")
    revision = c.state.get("revision_no", 1)

    md = export_and_download(c, report_id, revision, "md", "v1")
    body = md["text"]
    titles = c.state.get("section_titles") or []
    for title in titles:
        expect(title in body, f"md 缺小节标题「{title}」")
    expect(any(k in body for k in ("证据附录", "证据来源", "参考资料")),
           "md 缺证据附录（引用无法回溯）")
    expect(re.search(r"\[\d+\]", body), "md 缺 [n] 形式的引用编号")
    expect(c.state.get("v1_marker", "") in body,
           "md 缺提纲编辑后的标题标记（确认的标题没落进正文）")
    for bad in ("TODO", "待生成", "{{", "<p>"):
        expect(bad not in body, f"md 出现占位/未渲染标记 {bad!r}")

    docx = export_and_download(c, report_id, revision, "docx", "v1")
    expect(docx["raw"][:4] == b"PK\x03\x04",
           f"docx 字节头={docx['raw'][:8]!r}（不是 zip/OOXML）")
    expect(len(docx["raw"]) > 1024, f"docx 只有 {len(docx['raw'])} 字节")
    # 目录是交付物的一部分（doc/288 §12）：解包读 document.xml，确认目录存在且
    # 列出了本次的小节。目录里不写页码 —— Word 的页码要用户「更新域」才正确，
    # 印一个固定数字就是印一个错答。
    with zipfile.ZipFile(io.BytesIO(docx["raw"])) as package:
        document_xml = package.read("word/document.xml").decode("utf-8", "replace")
    expect("目录" in document_xml, "docx 缺目录（§12 封面/目录）")
    for title in titles:
        expect(title in document_xml, f"docx 目录没列出小节「{title}」")

    # 模板目录广而告之的写法是 `md`，产物格式词表是 `markdown`：两者必须是同
    # 一个身份（一个产物、一个版本），否则同一个冻结内容会因为拼写不同多产一版
    # 而打破 A30b。live 曾在 `format=md` 上直接 400/40130。
    alias = c.admin.ok(
        "POST", f"/api/v1/reports/{report_id}/revisions/{revision}/artifacts",
        json_body={"format": "markdown"})
    expect(alias["export_artifact"]["id"] == md["artifact"]["id"],
           f"md 与 markdown 没归一到同一产物：{alias['export_artifact']['id']}"
           f" != {md['artifact']['id']}")
    expect(alias["export_artifact"]["format"] == "markdown",
           f"产物 format 应规范为 markdown，实得 {alias['export_artifact']['format']}")

    pdf = None
    pdf_data = c.admin.ok(
        "POST", f"/api/v1/reports/{report_id}/revisions/{revision}/artifacts",
        json_body={"format": "pdf"})
    pdf_artifact = pdf_data["export_artifact"]
    c.dump("10-export-v1-pdf", pdf_artifact)
    # 镜像自带 font-wqy-zenhei（TrueType，可嵌入），所以 PDF 必须真的能渲染。
    # 早先这里把「渲染失败」记成 ENV-LIMIT：那是我们自己的镜像少装了一件东西，
    # 不是环境限制 —— 交付缺口记成环境限制，就等于永远不用修。
    if pdf_artifact["artifact_status"] != "ready":
        expect(pdf_data.get("downloadable") is False,
               "pdf 渲染失败却 downloadable=true")
        raise CaseFail(
            "PDF 渲染失败（artifact_status={}，reason={}）：镜像必须安装 "
            "font-wqy-zenhei 并在 pdfFontCandidates() 里登记其路径，"
            "见 docker/Dockerfile 与 internal/service/ttc.go".format(
                pdf_artifact["artifact_status"],
                pdf_artifact.get("failure_reason") or pdf_artifact.get("error_code")))
    pdf = export_and_download(c, report_id, revision, "pdf", "v1")
    expect(pdf["raw"][:4] == b"%PDF", f"pdf 字节头={pdf['raw'][:8]!r}")
    # 中文字体是**嵌入**的，而不是「找不到字体就画方块」：TrueType 子集在 PDF 里
    # 落成 FontFile2。这条断言把「装了字体」和「渲染器真的用上了」分开。
    expect(b"/FontFile2" in pdf["raw"],
           "PDF 没有嵌入 TrueType 字体（缺 /FontFile2）：中文很可能是方块")
    # 封面 + 目录 + 正文 ≥ 3 页。这条断言咬的是「目录页被省掉」：两轮渲染的
    # 分页计算依赖它，少了目录页，目录里印的页码就整体偏一位。
    pages = pdf["raw"].count(b"/Type /Page")
    expect(pages >= 3, f"PDF 只有 {pages} 页（封面 + 目录 + 正文至少 3 页）")
    c.state["pdf_pages"] = pages

    # html/xlsx：报告的第四、第五种交付格式。它们必须走同一条产物路径（幂等键、
    # 版本号、downloadable），而不是「渲染器通了、路上没通」。
    html = export_and_download(c, report_id, revision, "html", "v1")
    page = html["raw"].decode("utf-8", "replace")
    expect(page.lstrip().lower().startswith("<!doctype html>"),
           f"html 字节头={html['raw'][:16]!r}")
    # 自包含：转发出去的文件不能带回连脚本/外链样式（离线打开=空白，联网打开=执行
    # 别人写的代码）。证据图片一律不输出 <img>，只印「图片：alt（来源 src）」。
    lowered = page.lower()
    for bad in ("<script", "<link", "<iframe", "<object", "<embed", "<img"):
        expect(bad not in lowered, f"html 自包含被破坏：出现 {bad}")
    expect("完整性" in page, "html 缺完整性披露（转发时披露必须活着）")
    expect('id="s1"' in page, "html 缺 #s1 锚点（发不出去某一节）")
    for title in titles:
        expect(title in page, f"html 缺小节标题「{title}」")

    xlsx = export_and_download(c, report_id, revision, "xlsx", "v1")
    with zipfile.ZipFile(io.BytesIO(xlsx["raw"])) as package:
        names = set(package.namelist())
        workbook = package.read("xl/workbook.xml").decode("utf-8", "replace")
        styles = package.read("xl/styles.xml").decode("utf-8", "replace")
        sheet1 = package.read("xl/worksheets/sheet1.xml").decode("utf-8", "replace")
        sheet2 = package.read("xl/worksheets/sheet2.xml").decode("utf-8", "replace")
    for required in ("[Content_Types].xml", "_rels/.rels", "xl/workbook.xml",
                     "xl/styles.xml", "xl/worksheets/sheet1.xml"):
        expect(required in names, f"xlsx 缺部件 {required}（Excel 会整包拒开）")
    for label in ("概览", "章节", "结论", "证据"):
        expect(f'name="{label}"' in workbook, f"xlsx 缺工作表「{label}」")
    # 数字保持数字：把序号写成文本会让「按序号排序」看起来能用其实不能用。
    expect('<c r="A2"><v>1</v></c>' in sheet2,
           "xlsx 章节表的序号不是数字单元格")
    # gray125 是 Excel 强制要求的第二个填充，缺了就是「手写 xlsx 打不开」。
    expect('patternType="gray125"' in styles, "xlsx styles.xml 缺 gray125 填充")
    for bad in ("partially_supported", "needs_review", "not_required", "section_missing"):
        expect(bad not in sheet1 + sheet2, f"xlsx 把闭集原值 {bad!r} 印进表格")
    expect("完整性" in sheet1, "xlsx 概览表缺完整性披露")

    # json 仍在闭集外：冻结负载本身就是 rgx_export_snapshot.payload_json，再交付
    # 一份 JSON 只是给同一批字节造第二个 schema。
    status, body2 = c.admin.api(
        "POST", f"/api/v1/reports/{report_id}/revisions/{revision}/artifacts",
        json_body={"format": "json"})
    expect(status == 400 and body2.get("code") == 40130,
           f"format=json 期望 400/40130（格式闭集），实得 {status}/{body2.get('code')}")

    c.state["v1_artifacts"] = {
        "md": {k: md["artifact"][k] for k in ("id", "sha256", "byte_size", "artifact_version")},
        "docx": {k: docx["artifact"][k] for k in ("id", "sha256", "byte_size", "artifact_version")},
    }
    if pdf:
        c.state["v1_artifacts"]["pdf"] = {"id": pdf["artifact"]["id"],
                                          "sha256": pdf["artifact"]["sha256"]}
    c.state["v1_artifacts"]["html"] = {"id": html["artifact"]["id"],
                                       "sha256": html["artifact"]["sha256"]}
    c.state["v1_artifacts"]["xlsx"] = {"id": xlsx["artifact"]["id"],
                                       "sha256": xlsx["artifact"]["sha256"]}
    c.note("md/docx/pdf/html/xlsx 已导出并下载校验；json 被闭集拒绝")


def export_and_download(c: Ctx, report_id, revision, fmt, tag):
    """导出一份产物并下载校验；返回 {artifact, raw, text}。"""
    path = f"/api/v1/reports/{report_id}/revisions/{revision}/artifacts"
    data = c.admin.ok("POST", path, json_body={"format": fmt})
    artifact = data["export_artifact"]
    expect(artifact["artifact_status"] == "ready",
           f"{fmt} artifact_status={artifact['artifact_status']}")
    expect(data.get("downloadable") is True, f"{fmt} downloadable=false")
    expect(int(artifact["byte_size"]) > 0, f"{fmt} byte_size=0")
    expect(len(artifact["sha256"]) == 64, f"{fmt} sha256={artifact['sha256']}")
    c.dump(f"10-export-{tag}-{fmt}", artifact)

    resp = c.admin.request(
        "GET", f"{path}/{artifact['id']}/download", timeout=180)
    expect(resp.status_code == 200, f"{fmt} 下载 HTTP {resp.status_code}")
    disposition = resp.headers.get("Content-Disposition", "")
    expect("attachment" in disposition and artifact["filename"] in disposition,
           f"{fmt} Content-Disposition={disposition!r}")
    raw = resp.content
    expect(sha256_bytes(raw) == artifact["sha256"],
           f"{fmt} 下载字节 sha256 与登记值不符")
    c.keep_file(f"{tag}.{fmt}", raw)

    # 幂等：同一 revision 同一格式再导出，必须是同一个 artifact（不产生新版本）。
    again = c.admin.ok("POST", path, json_body={"format": fmt})
    expect(again["export_artifact"]["id"] == artifact["id"],
           f"{fmt} 重复导出产生了新产物 {again['export_artifact']['id']}"
           f" != {artifact['id']}（应按规范化哈希去重）")
    c.dump(f"10-export-{tag}-{fmt}-replay", again["export_artifact"])

    text = ""
    if fmt == "md":
        text = raw.decode("utf-8", "replace")
    return {"artifact": artifact, "raw": raw, "text": text}


def case_r11(c: Ctx):
    """产物历史来自读接口（A11）：刷新/新会话仍可找回并下载。"""
    report_id = require(c, "report_id")
    expected = c.state.get("v1_artifacts") or {}
    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    history = detail.get("artifacts") or []
    c.dump("11-detail-history", detail)
    expect(history, "GET /reports/:id 的 artifacts 为空（历史只存在内存里？）")
    ids = {a["artifact"]["id"] for a in history}
    for fmt, art in expected.items():
        expect(art["id"] in ids, f"历史缺 {fmt} 产物 {art['id']}")
        row = next(a for a in history if a["artifact"]["id"] == art["id"])
        expect(row.get("downloadable") is True, f"{fmt} 历史项 downloadable=false")
        expect(row["artifact"]["sha256"] == art["sha256"], f"{fmt} 历史 sha256 不符")
    versions = [a["artifact"]["artifact_version"] for a in history]
    expect(versions == sorted(versions, reverse=True),
           f"历史未按版本降序：{versions}")

    # 新 token（等价刷新/换标签页）：历史必须仍然可见可下载。
    fresh = Client(c.base)
    fresh.login(c.args.user, c.args.password)
    detail2 = fresh.ok("GET", f"/api/v1/reports/{report_id}")
    ids2 = {a["artifact"]["id"] for a in detail2.get("artifacts") or []}
    expect(ids2 == ids, "换 token 后产物历史与之前不一致")
    md = expected["md"]
    resp = fresh.request(
        "GET", f"/api/v1/reports/{report_id}/revisions/{c.state.get('revision_no', 1)}"
               f"/artifacts/{md['id']}/download", timeout=180)
    expect(resp.status_code == 200, f"新会话下载历史产物 HTTP {resp.status_code}")
    expect(sha256_bytes(resp.content) == md["sha256"], "新会话下载的历史产物字节不符")
    c.state["history_ids"] = sorted(ids)
    c.note(f"历史 {len(history)} 条，按版本降序，新 token 可读可下载")


def case_r12(c: Ctx):
    """再生 v2：跨 revision 不串版（A24）。"""
    report_id = require(c, "report_id")
    v1 = c.state.get("v1_artifacts") or {}
    expect(v1, "R10 未产出 v1 产物，无法验证串版")

    # v2 用 `deep` 跑：R18 的深度开关是**版本级**的，「同一份报告、不同条件」正是
    # 它被设计出来的场景，所以串版验证与它合并成一次真实运行。
    status, body = c.admin.api(
        "POST", f"/api/v1/reports/{report_id}/revisions",
        json_body={"research_depth": "deep"},
        headers={"Idempotency-Key": str(uuid.uuid4())})
    expect(status == 202, f"再生期望 202，实得 {status}：{body}")
    data = body.get("data") or {}
    expect(data["revision"]["revision"] == 2, f"新版本号={data['revision']['revision']}")
    expect(data["revision"].get("research_depth") == "deep",
           f"v2 revision.research_depth={data['revision'].get('research_depth')}")
    job_id = data["job"]["id"]
    c.state.update(revision_no=2, v2_job_id=job_id)
    c.dump("12-regenerate", data)
    c.note(f"v2 job={job_id}")

    wait_for(c, job_id, lambda s: s.get("status") == "awaiting_outline",
             timeout=180, label="等待 v2 提纲")
    sections = c.admin.ok("GET", f"/api/v1/report-templates")
    row = next(t for t in sections if t.get("template_key") == TEMPLATE_KEY)
    first = row["payload"]["sections"][0]
    marker = f"（V2 {c.stamp}）"
    c.admin.ok("POST", f"/api/v1/reports/{report_id}/revisions/2/outline/confirm",
               json_body={"sections": [{"section_key": first["key"],
                                        "title": first["title"] + marker}]})
    c.state["v2_marker"] = first["title"] + marker

    snapshot = wait_for(c, job_id, lambda s: s.get("terminal") is True,
                        timeout=c.args.timeout, label="等待 v2 终态")
    c.dump("12-v2-terminal", snapshot)
    expect(snapshot.get("status") in {"succeeded", "partial"},
           f"v2 未成功：{snapshot.get('status')} / {snapshot.get('error_code')}")
    expect(snapshot["revision"]["revision"] == 2, "v2 快照的 revision 不是 2")

    md2 = export_and_download(c, report_id, 2, "md", "v2")
    expect(c.state["v2_marker"] in md2["text"], "v2 md 缺 V2 标题标记")
    if c.state.get("v1_marker"):
        expect(c.state["v1_marker"] not in md2["text"], "v2 md 混入了 v1 的标题标记（串版）")

    # v1 字节必须原样：再下载一次，哈希与 R10 相同。
    resp = c.admin.request(
        "GET", f"/api/v1/reports/{report_id}/revisions/1/artifacts/{v1['md']['id']}/download",
        timeout=180)
    expect(resp.status_code == 200, f"v1 历史产物下载 HTTP {resp.status_code}")
    expect(sha256_bytes(resp.content) == v1["md"]["sha256"],
           "v2 导出后 v1 产物字节变化（产物没跟 revision 绑定）")

    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    expect(detail["revision"]["revision"] == 2,
           f"读模型 revision={detail['revision']['revision']}（指针应指向 2）")
    history_ids = {a["artifact"]["id"] for a in detail.get("artifacts") or []}
    expect(v1["md"]["id"] not in history_ids,
           "v2 的产物历史里出现了 v1 的产物（未按 revision 过滤）")

    status, _ = c.admin.api(
        "GET", f"/api/v1/reports/{report_id}/revisions/2/artifacts/{v1['md']['id']}/download")
    expect(status == 404, f"用 v1 产物 id 走 v2 路径期望 404，实得 {status}")

    # R18 线上面：深度冻结在版本上，逐节披露 planning/merged/duplicates。
    # planner 失败是被允许的答案（fallback 到一个查询继续跑），所以断言的是
    # 「在闭集里」，不是「一定 planned」——后者会把一次模型抖动变成产品故障。
    planning = {"planned", "fallback_planner_error", "fallback_budget",
                "fallback_unparseable"}
    expect(detail["revision"].get("research_depth") == "deep",
           f"详情里的 v2 research_depth={detail['revision'].get('research_depth')}")
    v2_items = c.admin.ok(
        "GET", f"/api/v1/reports/{report_id}/revisions/2/sections").get("sections") or []
    planned = [s for s in v2_items if s.get("research_plan")]
    if planned:
        for sec in planned:
            plan = sec["research_plan"]
            expect(plan.get("depth") == "deep",
                   f"{sec['section_key']} research_plan.depth={plan.get('depth')}")
            expect(plan.get("planning") in planning,
                   f"{sec['section_key']} planning={plan.get('planning')} 不在闭集")
            expect(isinstance(plan.get("merged"), int) and plan["merged"] >= 0,
                   f"{sec['section_key']} merged={plan.get('merged')!r}")
            expect(isinstance(plan.get("duplicates"), int),
                   f"{sec['section_key']} duplicates={plan.get('duplicates')!r}")
        c.state["v2_planning"] = sorted({s["research_plan"]["planning"] for s in planned})
        c.note(f"deep 披露：{len(planned)} 节有 research_plan，planning={c.state['v2_planning']}")
    elif any(s.get("status") == "succeeded" for s in v2_items):
        expect(False, "v2 有交付的节却没有任何 research_plan（深度开关没披露给读者）")
    else:
        c.note("v2 没有交付任何节（partial），deep 披露无从校验")
    v1_items = c.admin.ok(
        "GET", f"/api/v1/reports/{report_id}/revisions/1/sections").get("sections") or []
    for sec in v1_items:
        expect(not sec.get("research_plan"),
               f"v1 是 standard 版，{sec['section_key']} 却带 research_plan（串版）")
    c.dump("12-research-plan", {"v2": planned, "v1_has_plan": [
        s["section_key"] for s in v1_items if s.get("research_plan")]})

    c.state["v2_artifacts"] = {
        "md": {k: md2["artifact"][k] for k in ("id", "sha256", "artifact_version")}}
    c.state["v2_revision"] = detail["revision"]["revision"]
    c.note("v2 正文含 V2 标记、不含 V1；v1 字节未变；产物按 revision 隔离")


def case_r13(c: Ctx):
    """取消 v3：未发布的 revision 不得顶掉已发布基（A32 线上侧证）。"""
    report_id = require(c, "report_id")
    v2 = c.state.get("v2_artifacts") or {}
    expect(v2, "R12 未产出 v2 产物")

    status, body = c.admin.api(
        "POST", f"/api/v1/reports/{report_id}/revisions",
        headers={"Idempotency-Key": str(uuid.uuid4())})
    expect(status == 202, f"v3 再生期望 202，实得 {status}：{body}")
    job_id = body["data"]["job"]["id"]
    c.state["v3_job_id"] = job_id
    c.state["revision_no"] = 3
    c.dump("13-v3-created", body["data"])

    cancel = c.admin.ok("POST", f"/api/v1/reports/{report_id}/cancel")
    c.dump("13-cancel", cancel)
    snapshot = wait_for(c, job_id, lambda s: s.get("terminal") is True,
                        timeout=300, label="等待 v3 取消收敛")
    c.dump("13-v3-terminal", snapshot)
    expect(snapshot.get("status") in {"cancelled", "failed"},
           f"v3 终态={snapshot.get('status')}（取消后不得 succeeded）")
    expect(snapshot["revision"]["status"] in {"cancelled", "failed"},
           f"v3 revision.status={snapshot['revision']['status']}")

    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    expect(detail["revision"]["revision"] == 2,
           f"current revision 被未发布的 v3 顶掉了：{detail['revision']['revision']}")
    expect(detail["revision"]["status"] == "published",
           f"已发布基状态被改成 {detail['revision']['status']}")
    history_ids = {a["artifact"]["id"] for a in detail.get("artifacts") or []}
    expect(v2["md"]["id"] in history_ids, "v3 取消后 v2 产物从历史消失")
    resp = c.admin.request(
        "GET", f"/api/v1/reports/{report_id}/revisions/2/artifacts/{v2['md']['id']}/download",
        timeout=180)
    expect(resp.status_code == 200, f"v3 取消后 v2 产物下载 HTTP {resp.status_code}")
    expect(sha256_bytes(resp.content) == v2["md"]["sha256"], "v2 产物字节被改动")
    c.note(f"v3 {snapshot.get('status')}；指针仍 revision=2 published，v2 可下载")


def case_r14(c: Ctx):
    """隔离与权限：他人报告 404/44109，角色不够 403。"""
    report_id = require(c, "report_id")
    viewer = ensure_viewer(c)
    # viewer 在本面没有报告权限，所以三项都是角色拒绝 403（handler/report_role_matrix_test.go:94）。
    status, body = viewer.api("GET", f"/api/v1/reports/{report_id}")
    expect(status == 403, f"无报告权限的 viewer 读报告期望 403，实得 {status}/{body.get('code')}")

    status, body = viewer.api("PUT", "/api/v1/report-retention",
                              json_body={"report_days": 90})
    expect(status == 403, f"低权用户改保留策略期望 403，实得 {status}/{body.get('code')}")
    expect(body.get("code") != 0 and body.get("code") not in {44105, 44114},
           f"权限拒绝用了业务码 {body.get('code')}（应属权限族）")

    status, body = viewer.api("POST", "/api/v1/reports", json_body={
        "title": "x", "question": "x", "template_key": TEMPLATE_KEY,
        "datasets": [{"role": "primary", "dataset_id": require(c, "dataset_id")}],
        "outline_confirmation": "required"}, headers={"Idempotency-Key": str(uuid.uuid4())})
    expect(status == 403, f"低权用户建报告期望 403，实得 {status}/{body.get('code')}")

    # 角色够但不是自己的：owner_only 必须答「不存在」而不是 403（不泄露存在性，§7.6）。
    colleague = ensure_colleague(c)
    status, body = colleague.api("GET", f"/api/v1/reports/{report_id}")
    expect(status == 404 and body.get("code") == 44109,
           f"同租户他人报告期望 404/44109，实得 {status}/{body.get('code')}")
    listing = colleague.ok("GET", "/api/v1/reports?page=1&page_size=50")
    ids = {item["id"] for item in (listing.get("items") or [])}
    expect(report_id not in ids, "同租户低权用户的报告列表里出现了他人报告")

    # 列表的状态列必须是**交付状态**，不是生命周期标记。`report.status` 只有
    # `active`（未删除），从创建到删除都不变；把它渲染成「进行中」会让一份已交付
    # 报告永远显示在生成中（2026-11-18 在 4.151 的页面上直接看到）。所以列表行
    # 必须带 `revision_status`，且它对这份已发布报告要等于 published。
    mine = c.admin.ok("GET", "/api/v1/reports?page=1&page_size=50")
    row = next((item for item in (mine.get("items") or []) if item.get("id") == report_id), None)
    expect(row is not None, "自己的报告列表里找不到本次报告")
    expect(row.get("status") == "active",
           f"report.status 应为 active（生命周期），实得 {row.get('status')}")
    expect(row.get("revision_status"),
           f"列表行缺 revision_status（状态列会退回生命周期标记）：{row}")
    expect(row.get("revision_status") == "published",
           f"当前版本已发布，列表行 revision_status={row.get('revision_status')}")
    expect(int(row.get("revision") or 0) == int(require(c, "v2_revision")),
           f"列表行 revision={row.get('revision')}，期望 {c.state.get('v2_revision')}")
    c.note(f"viewer 三项 403；同租户 operator 读他人报告 404/44109 且列表不含；"
           f"列表行 revision_status={row.get('revision_status')}")


def case_r15(c: Ctx):
    """重解析后历史报告的证据与产物仍成立（A20 线上侧证）。"""
    report_id = require(c, "report_id")
    ds_id = require(c, "dataset_id")
    before = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    v1 = c.state["v1_artifacts"]["md"]
    expect(before.get("evidence_verifiable") is True,
           f"重解析前 evidence_verifiable={before.get('evidence_verifiable')}")

    docs = c.admin.ok("GET", f"/api/v1/datasets/{ds_id}/documents")
    doc_ids = [d["id"] for d in docs]
    c.admin.ok("POST", f"/api/v1/datasets/{ds_id}/parse",
               json_body={"document_ids": doc_ids})
    deadline = time.time() + c.args.parse_timeout
    while time.time() < deadline:
        docs = c.admin.ok("GET", f"/api/v1/datasets/{ds_id}/documents") or []
        if docs and all(str(d.get("status")) == "3" for d in docs):
            break
        time.sleep(5)
    c.dump("15-documents-after-reparse", docs)

    after = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    expect(after.get("evidence_verifiable") is True,
           "重解析后 evidence_verifiable 变 false（历史证据没冻结）")
    expect(after["revision"]["revision"] == before["revision"]["revision"],
           "重解析改变了报告的当前版本")

    # ① 当前发布版（v2）：重解析后再导出必须命中同一个冻结产物（附录读快照，
    #    不读重解析后的库；§7.7 幂等）。
    v2 = c.state["v2_artifacts"]["md"]
    v2_rev = c.state.get("v2_revision", 2)
    again = c.admin.ok("POST",
                       f"/api/v1/reports/{report_id}/revisions/{v2_rev}/artifacts",
                       json_body={"format": "md"})
    expect(again["export_artifact"]["id"] == v2["id"],
           f"重解析后再导出产生了新产物 {again['export_artifact']['id']} != {v2['id']}")
    expect(again["export_artifact"]["sha256"] == v2["sha256"],
           "重解析后再导出字节变化（附录没读冻结快照）")

    # ② 历史上已被替代的 v1：**再导出**按 §7.10 是 409/44106（只导出已发布 revision），
    #    但它的旧产物必须仍可下载且字节不变（A41：历史交付物不能失联）。
    status, body = c.admin.api(
        "POST", f"/api/v1/reports/{report_id}/revisions/1/artifacts",
        json_body={"format": "md"})
    expect(status == 409 and body.get("code") == 44106,
           f"对被替代 revision 再导出期望 409/44106，实得 {status}/{body.get('code')}")
    resp = c.admin.request(
        "GET", f"/api/v1/reports/{report_id}/revisions/1/artifacts/{v1['id']}/download",
        timeout=180)
    expect(resp.status_code == 200, f"历史 v1 产物下载 HTTP {resp.status_code}")
    expect(sha256_bytes(resp.content) == v1["sha256"], "历史 v1 产物字节被改动")
    c.note("重解析后当前版再导出命中同一冻结产物；已被替代的 v1 拒新导出但仍可下载且字节不变")


def case_r18(c: Ctx):
    """正文读接口与版本历史（A41 的入口面，doc/288 §7.10 / §12）。"""
    report_id = require(c, "report_id")
    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    current = detail["revision"]["revision"]

    history = c.admin.ok("GET", f"/api/v1/reports/{report_id}/revisions")
    c.dump("18-revisions", history)
    rows = history.get("revisions") or []
    expect(len(rows) >= 2,
           f"版本列表至少含 v1 与 v{current}，实得 {len(rows)} 条")
    numbers = [row["revision"] for row in rows]
    expect(numbers == sorted(numbers, reverse=True),
           f"版本列表应按版本号倒序，实得 {numbers}")
    # 「当前版本」是报告的指针，不是编号最大的那一行：v3 被取消过，它比 v2 新，
    # 但它不是这份报告的内容（否则一次失败的重生成会把用户的报告换掉）。
    current_rows = [row for row in rows if row.get("is_current")]
    expect(len(current_rows) == 1,
           f"必须恰好一条 is_current=true，实得 {[r['revision'] for r in current_rows]}")
    expect(current_rows[0]["revision"] == current,
           f"is_current 指向 v{current_rows[0]['revision']}，而详情是 v{current}")
    expect(any(row["status"] == "superseded" for row in rows),
           f"被替代的旧版必须仍在列表里（A41），实得状态 {[r['status'] for r in rows]}")
    for row in rows:
        expect("content_md" not in row,
               "版本列表不得携带正文（正文按号单独读）")

    sections = c.admin.ok("GET", f"/api/v1/reports/{report_id}/revisions/{current}/sections")
    c.dump("18-sections", sections)
    items = sections.get("sections") or []
    expect(len(items) >= len(EXPECTED_SECTIONS),
           f"正文读取只有 {len(items)} 节，期望 ≥ {len(EXPECTED_SECTIONS)}")
    ords = [item["ord"] for item in items]
    expect(ords == sorted(ords), f"节序必须按 ord 升序，实得 {ords}")
    titles_read = []
    for item in items:
        expect(item["section_key"], "节缺 section_key")
        expect((item.get("title") or "").strip(),
               f"节 {item['section_key']} 读不到标题（目录无法渲染）")
        titles_read.append(item["title"])
        if item["status"] == "succeeded":
            expect((item.get("content_md") or "").strip(),
                   f"节 {item['section_key']} 已成功却读不到正文")
        elif not (item.get("gap_reason") or "").strip():
            expect(False, f"未交付节 {item['section_key']} 缺 gap_reason（无法说明原因）")
    # 标题是节行上的列，不是正文的第一行 —— 所以断言标题集合，不 grep 正文。
    # 两个版本各带自己的标题标记：读 v1 必须见到 v1 的、读当前版必须见到当前版的，
    # 且**互不串版**——按号读如果最后读成了「最新那版」，这里立刻会看到 V1 标记。
    v2_marker = c.state.get("v2_marker") or ""
    v1_marker = c.state.get("v1_marker") or ""
    if v2_marker:
        expect(any(v2_marker in title for title in titles_read),
               f"当前版标题里没有 V2 标记 {v2_marker!r}：{titles_read}")
        expect(not any(v1_marker in title for title in titles_read),
               f"读当前版却读到 v1 的标题（串版）：{titles_read}")
    if v1_marker:
        v1_items = (c.admin.ok(
            "GET", f"/api/v1/reports/{report_id}/revisions/1/sections")
            .get("sections") or [])
        v1_titles = [item["title"] for item in v1_items]
        expect(v1_titles and any(v1_marker in title for title in v1_titles),
               f"读 v1 的标题里没有 V1 标记 {v1_marker!r}：{v1_titles}")
        expect(not any(v2_marker in title for title in v1_titles),
               f"读 v1 却读到当前版的标题（串版）：{v1_titles}")

    # 一个不存在的版本号是 44108（「版本不对」，可以纠正），不是 44109
    # （「不是你的」）——两个答案对客户端意味着完全不同的下一步。
    status, body = c.admin.api(
        "GET", f"/api/v1/reports/{report_id}/revisions/999/sections")
    expect(status == 404 and body.get("code") == 44108,
           f"不存在的版本期望 404/44108，实得 {status}/{body.get('code')}")
    # 版本号 ≤ 0 是参数错（44105），不是「版本不存在」。
    status, body = c.admin.api(
        "GET", f"/api/v1/reports/{report_id}/revisions/0/sections")
    expect(status == 400 and body.get("code") == 44105,
           f"revision=0 期望 400/44105，实得 {status}/{body.get('code')}")

    # 读他人报告的正文与读一个不存在的 id 必须是同一个答案（不泄露存在性）。
    colleague = ensure_colleague(c)
    status, body = colleague.api(
        "GET", f"/api/v1/reports/{report_id}/revisions/{current}/sections")
    expect(status == 404 and body.get("code") == 44109,
           f"同事读我的正文期望 404/44109，实得 {status}/{body.get('code')}")
    status, missing = colleague.api(
        "GET", f"/api/v1/reports/report-does-not-exist/revisions/{current}/sections")
    expect(status == 404 and missing.get("code") == 44109,
           f"读不存在的报告期望 404/44109，实得 {status}/{missing.get('code')}")
    c.note(f"版本列表 {len(rows)} 条（is_current=v{current}），正文 {len(items)} 节可读；"
           f"不存在的版本 44108、版本号 0 是 44105、他人报告 44109")


def case_r16(c: Ctx):
    """收尾：软删报告、清理数据集与临时用户。"""
    report_id = c.state.get("report_id")
    if report_id and c.state.get("report_created", True):
        data = c.admin.ok("DELETE", f"/api/v1/reports/{report_id}")
        expect(data.get("deleted") is True, f"软删返回 {data}")
        status, body = c.admin.api("GET", f"/api/v1/reports/{report_id}")
        expect(status == 404 and body.get("code") == 44109,
               f"软删后 GET 期望 404/44109，实得 {status}/{body.get('code')}")
        # 删除不只是从列表里消失：已删报告不能再导出（不是 44106「需已发布」，
        # 而是 44109「不存在」）——否则拿着旧链接仍能冻出一份已撤销的报告。
        status, body = c.admin.api(
            "POST", f"/api/v1/reports/{report_id}/revisions/"
                    f"{c.state.get('revision_no', 1)}/artifacts",
            json_body={"format": "md"})
        expect(status == 404 and body.get("code") == 44109,
               f"软删后导出期望 404/44109，实得 {status}/{body.get('code')}")
        c.note("软删成功，删除后 GET/导出 均 404/44109")

        # A47：宽限期内可恢复。restore 返回的是报告详情（不是 {"restored":true}），
        # 因为客户端下一个动作就是拿它重绘页面，不该再发一次 GET。
        detail = c.admin.ok("POST", f"/api/v1/reports/{report_id}/restore")
        restored = detail.get("report") or {}
        expect(restored.get("id") == report_id,
               f"restore 未返回报告详情：{sorted(detail)[:6]}")
        expect(not restored.get("cleanup_hold_until"),
               f"恢复后仍有恢复窗口：{restored.get('cleanup_hold_until')}")
        again = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
        expect((again.get("report") or {}).get("id") == report_id,
               "恢复后详情仍读不到")
        c.note("宽限期内 restore 成功，报告回到可读状态")

        # 第二次 restore 是状态拒绝（对象在、不允许），不是「找不到」。
        status, body = c.admin.api("POST", f"/api/v1/reports/{report_id}/restore")
        expect(status == 409 and body.get("code") == 44104,
               f"重复 restore 期望 409/44104，实得 {status}/{body.get('code')}")

        # 统计口径：软删的报告必须退出指标。这里先记基线，R17 断言"差值恰为
        # 这份报告的终态版本数"——写成 revisions==0 只有空工作区才成立，本轮
        # 指南样例报告让它在有数据的环境里变成假失败。
        trend_before = c.admin.ok("GET", "/api/v1/report-metrics/trend?days=7&bucket=day")
        before = (trend_before.get("totals") or {}).get("revisions")
        expect(isinstance(before, int), f"趋势 revisions 必须是整数：{before!r}")
        revisions = c.admin.ok("GET", f"/api/v1/reports/{report_id}/revisions")
        terminal = [row for row in (revisions.get("revisions") or [])
                    if row.get("status") in ("published", "superseded", "failed", "cancelled")]
        c.state["trend_revisions_before"] = before
        c.state["trend_revisions_removed"] = len(terminal)

        # force=true：跳过宽限期，立即不可恢复。平台管理员持有 manage。
        forced = c.admin.ok("DELETE", f"/api/v1/reports/{report_id}?force=true")
        expect(forced.get("recoverable") is False,
               f"force 删除必须自报不可恢复：{forced}")
        status, body = c.admin.api("POST", f"/api/v1/reports/{report_id}/restore")
        expect(status == 409 and body.get("code") == 44104,
               f"force 删除后 restore 期望 409/44104，实得 {status}/{body.get('code')}")
        c.state["report_force_deleted"] = True
        c.note("force=true 跳过宽限期：立即不可见且 restore 被 409/44104 拒绝")
    for extra in (c.state.get("extra_report_id"),):
        if extra:
            try:
                c.admin.ok("DELETE", f"/api/v1/reports/{extra}")
            except Exception as exc:  # noqa: BLE001 - cleanup is best effort
                c.note(f"清理附带报告 {extra} 失败：{exc}")
    c.state["report_deleted"] = True


def case_r17(c: Ctx):
    """质量趋势（A15）：空分母是 null，不是 0；软删报告不进统计。"""
    data = c.admin.ok("GET", "/api/v1/report-metrics/trend?days=7&bucket=day")
    expect(data.get("view") == "own", f"默认 view 应为 own，实得 {data.get('view')}")
    totals = data.get("totals") or {}
    expect(isinstance(data.get("buckets"), list),
           f"buckets 必须是列表（即使为空）：{data.get('buckets')!r}")

    # R16 已把本次报告删掉：它必须立刻退出统计（软删不参与指标）。
    # 断差值，不断绝对数：工作区里通常还有别人的报告，"==0" 是空环境的巧合。
    if c.state.get("report_force_deleted"):
        removed = c.state.get("trend_revisions_removed") or 0
        before = c.state.get("trend_revisions_before")
        expect(isinstance(before, int) and removed > 0,
               f"R16 未留下统计基线：before={before!r} removed={removed}")
        expect(totals.get("revisions") == before - removed,
               f"软删后趋势应为 {before}-{removed}={before - removed}，"
               f"实得 {totals.get('revisions')}")
        expect(c.state.get("report_id") not in json.dumps(data),
               "趋势响应里出现了已删报告的 id")
    # 空分母的比率是 null —— 写成 0 会让「没判定」看起来像「全部不合格」。
    judged = totals.get("quality_judged") or 0
    rate = totals.get("quality_gate_pass_rate")
    if judged == 0:
        expect(rate is None, f"空分母的通过率必须是 null，实得 {rate!r}")
    else:
        expect(rate is not None, f"有 {judged} 条判定时通过率不能是 null")
    c.dump("17-metrics-trend", data)

    # 数值参数不合法是 44105（载荷/参数面），不是 44114（幂等键专码）。
    for query in ("days=abc", "days=0", "days=999", "bucket=month", "view=all"):
        status, body = c.admin.api("GET", f"/api/v1/report-metrics/trend?{query}")
        expect(status == 400 and body.get("code") == 44105,
               f"{query} 期望 400/44105，实得 {status}/{body.get('code')}")

    # 工作区视图要 manage；平台管理员持有，普通运营员不持有（R14 已钉角色面）。
    tenant = c.admin.ok("GET", "/api/v1/report-metrics/trend?days=30&bucket=week&view=tenant")
    expect(tenant.get("view") == "tenant" and tenant.get("bucket") == "week",
           f"tenant 视图回显不对：{tenant.get('view')}/{tenant.get('bucket')}")
    expect(isinstance(tenant.get("truncated"), bool), "truncated 必须是布尔")
    # `scope` 是平台的租户口径词（current|specific|all），趋势不能借用它：
    # 同一条 GET 上两个含义，会变成「传了 scope 就 400」的莫名词。
    status, body = c.admin.api("GET", "/api/v1/report-metrics/trend?scope=tenant")
    expect(status == 400 and body.get("code") == 400,
           f"scope=tenant 期望 400（平台词表拦截），实得 {status}/{body.get('code')}")
    c.note("趋势：own/tenant 两档可用（参数名 view），空分母为 null，参数错误 400/44105")


def case_r19(c: Ctx):
    """分享四档（A65–A67）：同一谓词管三扇门、撤销即撤销、分享不放大写。"""
    report_id = require(c, "report_id")
    colleague = ensure_colleague(c)
    colleague_id = (colleague.user or {}).get("id") or ""
    expect(colleague_id, "同事账号未带 user.id，无法做分享验证")

    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    access = detail.get("access")
    expect(isinstance(access, dict), f"详情缺 access 读模型：{detail.get('access')!r}")
    expect(access.get("policy") == "owner_only",
           f"新报告默认 policy={access.get('policy')}（默认必须是 owner_only）")
    expect(access.get("is_owner") is True, "所有者看自己的报告 is_owner 必须 true")
    expect(access.get("can_manage") is True, "所有者必须能管理分享")
    expect(access.get("grantees") == [],
           f"未分享时 grantees 必须为空列表：{access.get('grantees')!r}")
    c.dump("19-access-default", access)

    # 闭集与形状：策略名非法、以及「不取名单的策略却带了名单」都是 44105（参数面），
    # 不是 44104（状态面）——后者会让客户端以为"稍后重试就好"。
    bad = [
        ({"policy": "public"}, "policy 不在闭集"),
        ({"policy": ""}, "policy 为空"),
        ({"policy": "owner_only", "user_ids": [colleague_id]}, "owner_only 带 user"),
        ({"policy": "tenant_members", "team_ids": [colleague_id]}, "tenant_members 带 team"),
        ({"policy": "selected_users", "user_ids": []}, "selected_users 空名单"),
        ({"policy": "selected_users", "team_ids": [colleague_id]}, "selected_users 带 team"),
        ({"policy": "selected_groups", "user_ids": [colleague_id]}, "selected_groups 带 user"),
        ({"policy": "selected_groups", "team_ids": []}, "selected_groups 空名单"),
        ({"policy": "selected_users", "user_ids": [uuid.uuid4().hex]}, "非本工作区用户"),
        ({"policy": "selected_groups", "team_ids": [uuid.uuid4().hex]}, "不存在的团队"),
    ]
    checked = []
    for payload, label in bad:
        status, body = c.admin.api("PUT", f"/api/v1/reports/{report_id}/access",
                                   json_body=payload)
        expect(status == 400 and body.get("code") == 44105,
               f"{label} 期望 400/44105，实得 {status}/{body.get('code')}"
               f"（{body.get('message')}）")
        checked.append(label)
    c.dump("19-access-invalid", {"checked": checked})

    # 第一档：selected_users。名单里只有同事；所有者的 id 会被吞掉（面板不能把
    # 所有者列成"被分享人"），这里用「恰好一条、且是同一个人」来钉住。
    view = c.admin.ok("PUT", f"/api/v1/reports/{report_id}/access",
                      json_body={"policy": "selected_users",
                                 "user_ids": [colleague_id, colleague_id]})
    expect(view.get("policy") == "selected_users",
           f"写入后 policy={view.get('policy')}")
    grantees = view.get("grantees") or []
    expect(len(grantees) == 1,
           f"重复 id 应去重为 1 条，实得 {len(grantees)}：{grantees}")
    grantee = grantees[0]
    expect(grantee.get("kind") == "user", f"grantee.kind={grantee.get('kind')}")
    expect(grantee.get("id") == colleague_id, "grantees 里的 id 不是被分享人")
    expect(grantee.get("missing") is False, "在场的被分享人被标成 missing")
    name = (grantee.get("name") or "").strip()
    expect(name and name != colleague_id,
           f"被分享人应显示用户名而不是机器 id：{grantee}")
    c.dump("19-access-selected-users", view)
    c.note(f"selected_users 生效：{len(grantees)} 人（{name}）")

    # 三扇门里的第一扇：读详情与读正文必须同时打开（列表与详情同源）。
    shared = colleague.ok("GET", f"/api/v1/reports/{report_id}")
    expect((shared.get("access") or {}).get("policy") == "selected_users",
           f"被分享者读到的 policy={(shared.get('access') or {}).get('policy')}")
    expect((shared.get("access") or {}).get("is_owner") is False,
           "被分享者的 is_owner 必须 false（分享不是所有权）")
    current = shared["revision"]["revision"]
    # 等提纲就绪再读正文：节行在提纲阶段就落库（确认动作改的就是这些行），
    # 所以此刻读不到行只能说明分享没打开读门，而不是"正文还没写"。
    wait_for(c, require(c, "job_id"),
             lambda s: s.get("status") == "awaiting_outline",
             timeout=180, label="等待提纲就绪（分享读门）")
    body_read = colleague.ok(
        "GET", f"/api/v1/reports/{report_id}/revisions/{current}/sections")
    expect(body_read.get("sections"), "被分享者读不到任何正文节")
    listing = colleague.ok("GET", "/api/v1/reports?page=1&page_size=50")
    ids = {item["id"] for item in (listing.get("items") or [])}
    expect(report_id in ids,
           "被分享者的列表里看不到这份报告（列表谓词与详情判定不同源）")
    c.note("被分享者：详情、正文、列表三扇门同时打开")

    # 分享只放大**读**：删除、取消、再生、改分享，一律 44109（不是 403 —— 对这份
    # 报告他没有所有权，答案要和"不存在"一样）。
    for method, path, payload, headers in (
        ("DELETE", f"/api/v1/reports/{report_id}", None, None),
        ("POST", f"/api/v1/reports/{report_id}/cancel", None, None),
        ("POST", f"/api/v1/reports/{report_id}/revisions", None,
         {"Idempotency-Key": str(uuid.uuid4())}),
        ("PUT", f"/api/v1/reports/{report_id}/access",
         {"policy": "tenant_members"}, None),
        ("POST", f"/api/v1/reports/{report_id}/budget-extension",
         {"tokens": 100}, None),
    ):
        status, body = colleague.api(method, path, json_body=payload, headers=headers)
        expect(status == 404 and body.get("code") == 44109,
               f"被分享者 {method} {path} 期望 404/44109，实得 "
               f"{status}/{body.get('code')}（分享放大了写权限）")
    c.note("被分享者：delete/cancel/revisions/access/budget-extension 全部 44109")

    # 第二档：tenant_members。角色门先于分享——viewer 在这个面没有报告权限，
    # 工作区级分享也不能把它放进来（403，不是 44109）。
    c.admin.ok("PUT", f"/api/v1/reports/{report_id}/access",
               json_body={"policy": "tenant_members"})
    expect((colleague.ok("GET", f"/api/v1/reports/{report_id}")
            .get("access") or {}).get("policy") == "tenant_members",
           "tenant_members 未对同事生效")
    viewer = ensure_viewer(c)
    status, body = viewer.api("GET", f"/api/v1/reports/{report_id}")
    expect(status == 403,
           f"无报告权限的 viewer 被 tenant_members 放过：{status}/{body.get('code')}")
    c.note("tenant_members 对同租户 operator 生效；viewer 仍 403（角色门先于策略）")

    # 第三档：selected_groups。谓语读的是**当前**成员关系，不是授权时的快照，
    # 所以把同事移出团队必须立刻失去报告（否则"撤权"只是删了一行记录）。
    team = c.admin.ok("POST", "/api/v1/teams",
                      json_body={"name": f"rgx-verify-share-{c.stamp}"})
    team_id = team.get("id")
    expect(team_id, f"建团队未返回 id：{team}")
    c.state.setdefault("verify_team_ids", []).append(team_id)
    c.admin.ok("POST", f"/api/v1/teams/{team_id}/users",
               json_body={"user_id": colleague_id})
    view = c.admin.ok("PUT", f"/api/v1/reports/{report_id}/access",
                      json_body={"policy": "selected_groups", "team_ids": [team_id]})
    grantees = view.get("grantees") or []
    expect(len(grantees) == 1 and grantees[0].get("kind") == "team",
           f"selected_groups 的 grantees={grantees}")
    expect((grantees[0].get("name") or "").strip(), "团队被分享人缺名字")
    expect(grantees[0].get("missing") is False, "在场的团队被标成 missing")
    expect(colleague.ok("GET", f"/api/v1/reports/{report_id}").get("report", {}).get("id")
           == report_id, "同团队成员读不到被分享的报告")
    c.admin.ok("DELETE", f"/api/v1/teams/{team_id}/users/{colleague_id}")
    status, body = colleague.api("GET", f"/api/v1/reports/{report_id}")
    expect(status == 404 and body.get("code") == 44109,
           f"移出团队后仍可读：{status}/{body.get('code')}（谓词读了快照而不是成员）")
    c.note("selected_groups 按团队生效；移出团队立刻 44109")

    # 撤销：回到 owner_only 后，三扇门同时关闭，且列表也必须立刻不含它。
    c.admin.ok("PUT", f"/api/v1/reports/{report_id}/access",
               json_body={"policy": "owner_only", "user_ids": [], "team_ids": []})
    status, body = colleague.api("GET", f"/api/v1/reports/{report_id}")
    expect(status == 404 and body.get("code") == 44109,
           f"撤销后读报告期望 404/44109，实得 {status}/{body.get('code')}")
    listing = colleague.ok("GET", "/api/v1/reports?page=1&page_size=50")
    ids = {item["id"] for item in (listing.get("items") or [])}
    expect(report_id not in ids, "撤销分享后同事的列表里仍能看到这份报告")
    expect(c.admin.ok("GET", f"/api/v1/reports/{report_id}")["access"]["grantees"] == [],
           "撤销后 grantees 未清空")
    c.note("撤销回 owner_only：详情/列表同时关闭，grantees 清空")


def case_r20(c: Ctx):
    """治理开关 observe / auto（A68–A70）：租户级、创建时冻结、拒绝有码。"""
    ds_id = require(c, "dataset_id")
    original = c.admin.ok("GET", "/api/v1/report-retention")
    expect(original.get("budget_policy") is not None, "保留视图缺 budget_policy")
    expect(original.get("auto_confirm_policy") is not None, "保留视图缺 auto_confirm_policy")
    expect(original.get("system_budget_policy") in {"enforce", "observe"},
           f"system_budget_policy={original.get('system_budget_policy')}")
    expect(original.get("system_auto_confirm_policy") in {"self", "approval"},
           f"system_auto_confirm_policy={original.get('system_auto_confirm_policy')}")
    expect("budget_policy" not in (original.get("overridden") or []),
           f"开始前租户已钉住 budget_policy：{original.get('overridden')}")
    c.dump("20-retention-initial", original)

    # 两个开关都是闭集：写错一个词是 44105（参数面），不是静默回落。
    for payload, label in (
        ({"budget_policy": "lazy"}, "budget_policy 不在闭集"),
        ({"budget_policy": "ENFORCE"}, "budget_policy 大小写不合法"),
        ({"auto_confirm_policy": "yes"}, "auto_confirm_policy 不在闭集"),
    ):
        status, body = c.admin.api("PUT", "/api/v1/report-retention", json_body=payload)
        expect(status == 400 and body.get("code") == 44105,
               f"{label} 期望 400/44105，实得 {status}/{body.get('code')}")
    c.note("两个开关写非法值均为 400/44105（不静默回落）")

    # observe：只记账、不拒绝。冻结在**新**报告的 job 行上，所以必须新建一份来验。
    view = c.admin.ok("PUT", "/api/v1/report-retention",
                      json_body={"budget_policy": "observe"})
    expect(view.get("budget_policy") == "observe",
           f"PUT 后回读 budget_policy={view.get('budget_policy')}")
    expect("budget_policy" in (view.get("overridden") or []),
           f"钉住后 overridden 应含 budget_policy：{view.get('overridden')}")
    observe_key = str(uuid.uuid4())
    created = c.admin.ok(
        "POST", "/api/v1/reports",
        json_body={"title": f"observe-验证-{c.stamp}", "question": QUESTION,
                   "template_key": TEMPLATE_KEY, "template_version": 0,
                   "datasets": [{"role": "primary", "dataset_id": ds_id}],
                   "outline_confirmation": "required"},
        headers={"Idempotency-Key": observe_key})
    observe_id = created["report"]["id"]
    c.dump("20-observe-create", created)
    try:
        detail = c.admin.ok("GET", f"/api/v1/reports/{observe_id}")
        budget = detail.get("budget")
        expect(isinstance(budget, dict), f"observe 报告缺 budget 块：{budget!r}")
        expect(budget.get("budget_policy") == "observe",
               f"新报告冻结的 budget_policy={budget.get('budget_policy')}")
        expect(budget.get("observing") is True,
               "observing 必须 true（否则界面会把「测量」读成「限额」）")
        # observe 下没有"限额可追加"，追加必须被状态拒绝（44104），不是参数错。
        status, body = c.admin.api(
            "POST", f"/api/v1/reports/{observe_id}/budget-extension",
            json_body={"tokens": 1000, "reason": "verify"})
        expect(status == 409 and body.get("code") == 44104,
               f"observe 下追加预算期望 409/44104，实得 {status}/{body.get('code')}")
        c.note("observe 冻结在 job 行上；追加预算 409/44104（没有限额可追加）")
    finally:
        c.admin.api("DELETE", f"/api/v1/reports/{observe_id}?force=true")

    # 翻转开关不改写**已存在**的运行：上面那份报告的 job 行仍是 observe。
    restored = c.admin.ok("PUT", "/api/v1/report-retention",
                          json_body={"budget_policy": ""})
    expect(restored.get("budget_policy") in {"", "enforce"},
           f"清空后回读 budget_policy={restored.get('budget_policy')!r}")
    expect("budget_policy" not in (restored.get("overridden") or []),
           f"清空后 overridden 仍含 budget_policy：{restored.get('overridden')}")
    c.note("清空 = 继承系统默认（overridden 同步移除）")

    # auto：模板自己不允许时是 409/44104（模板的事实），取值非法才是 44105。
    status, body = c.admin.api(
        "POST", "/api/v1/reports",
        json_body={"title": "auto-非法取值", "question": QUESTION,
                   "template_key": TEMPLATE_KEY,
                   "datasets": [{"role": "primary", "dataset_id": ds_id}],
                   "outline_confirmation": "sometimes"},
        headers={"Idempotency-Key": str(uuid.uuid4())})
    expect(status == 400 and body.get("code") == 44105,
           f"outline_confirmation 非法取值期望 400/44105，实得 {status}/{body.get('code')}")

    status, body = c.admin.api(
        "POST", "/api/v1/reports",
        json_body={"title": "auto-模板不允许", "question": QUESTION,
                   "template_key": TEMPLATE_KEY,
                   "datasets": [{"role": "primary", "dataset_id": ds_id}],
                   "outline_confirmation": "auto"},
        headers={"Idempotency-Key": str(uuid.uuid4())})
    expect(status == 409 and body.get("code") == 44104,
           f"模板要求确认时 auto 期望 409/44104，实得 {status}/{body.get('code')}")
    c.note("auto：取值非法 44105；模板不允许 409/44104（不静默降级为 required）")


def case_r21(c: Ctx):
    """预算追加（A71）：只加不减、上限是当前信封、绝不改生命周期。"""
    report_id = require(c, "report_id")
    before = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    budget = before.get("budget")
    expect(isinstance(budget, dict),
           f"运行中的报告详情缺 budget 块（面板无从渲染）：{budget!r}")
    envelope = int(budget.get("budget_tokens") or 0)
    spent = int(budget.get("spent_tokens") or 0)
    available = int(budget.get("available_tokens") or 0)
    expect(envelope > 0, f"budget_tokens={envelope}（创建时必须冻结信封）")
    expect(budget.get("budget_policy") in {"enforce", "observe"},
           f"budget_policy={budget.get('budget_policy')}")
    expect(budget.get("observing") is (budget.get("budget_policy") == "observe"),
           "observing 与 budget_policy 必须自洽")
    expect(0 <= available <= envelope - spent,
           f"available={available} 不在 [0, {envelope - spent}] 内")
    expect(int(budget.get("max_extension_tokens") or 0) == envelope,
           f"max_extension_tokens={budget.get('max_extension_tokens')}，"
           f"应等于当前信封 {envelope}")
    c.state["budget_before"] = envelope
    c.dump("21-budget-before", budget)
    report_status = (before.get("report") or {}).get("status")
    revision_status = (before.get("revision") or {}).get("status")

    # 只加不减：0/负数/超过当前信封都是 44105（参数面）。
    for tokens, label in ((0, "0 不是增量"), (-1000, "负数"),
                          (envelope + 1, "超过当前信封")):
        status, body = c.admin.api(
            "POST", f"/api/v1/reports/{report_id}/budget-extension",
            json_body={"tokens": tokens, "reason": "verify"})
        expect(status == 400 and body.get("code") == 44105,
               f"{label} 期望 400/44105，实得 {status}/{body.get('code')}"
               f"（{body.get('message')}）")
    c.note(f"越界/负值/零都 44105；上限 = 当前信封 {envelope}")

    step = min(5000, envelope)
    view = c.admin.ok("POST", f"/api/v1/reports/{report_id}/budget-extension",
                      json_body={"tokens": step, "reason": f"验证追加 {c.stamp}"})
    c.dump("21-budget-extension", view)
    expect(view.get("status") == "applied",
           f"无审批工作区的追加应直接生效，实得 status={view.get('status')}")
    expect(int(view.get("added_tokens") or 0) == step,
           f"added_tokens={view.get('added_tokens')}，期望 {step}")
    expect(int(view.get("budget_tokens") or 0) == envelope + step,
           f"budget_tokens={view.get('budget_tokens')}，期望 {envelope + step}")

    after = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    expect(int(after["budget"]["budget_tokens"]) == envelope + step,
           f"回读信封={after['budget']['budget_tokens']}，期望 {envelope + step}")
    expect(int(after["budget"]["max_extension_tokens"]) == envelope + step,
           "信封变大后，单次追加上限必须跟着变大（否则第二次追加永远被拒）")
    # 追加是账本上的数字，不是状态机的动作：报告与版本的状态一个字都不能动。
    expect((after.get("report") or {}).get("status") == report_status,
           f"追加改动了 report.status：{report_status} → {(after.get('report') or {}).get('status')}")
    expect((after.get("revision") or {}).get("status") == revision_status,
           "追加改动了 revision.status")
    c.note(f"追加 +{step} 直接生效：信封 {envelope} → {envelope + step}，状态未变")


def case_r22(c: Ctx):
    """定时计划（R20）：服务端算 next_run_at、部分更新、删除幂等。"""
    report_id = require(c, "report_id")
    status, body = c.admin.api("GET", f"/api/v1/reports/{report_id}/schedule")
    expect(status == 200, f"读计划 HTTP {status}")
    expect((body.get("data") or {}).get("schedule") is None,
           f"未配置时 schedule 必须是 null（不是 404，也不是空对象）：{body.get('data')!r}")

    status, body = c.admin.api(
        "PUT", f"/api/v1/reports/{report_id}/schedule",
        json_body={"cadence": "weekly", "hour": 9, "minute": 30, "weekday": 3,
                   "tz_offset_min": 480, "update_mode": "full", "enabled": False})
    expect(status == 201, f"首次创建计划期望 201，实得 {status}：{body}")
    plan = body.get("data") or {}
    expect(plan.get("cadence") == "weekly" and plan.get("weekday") == 3,
           f"计划回显不对：{plan}")
    next_run = plan.get("next_run_at") or ""
    # 服务端算时间、且必须是 UTC 的绝对时刻：让浏览器算会让「9 点」随客户端时区漂。
    expect(next_run.endswith("Z"), f"next_run_at 必须是 UTC（以 Z 结尾）：{next_run}")
    expect(next_run > time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
           f"next_run_at 不在未来：{next_run}")
    c.dump("22-schedule-create", plan)

    for payload, label in (
        ({"cadence": "hourly"}, "cadence 不在闭集"),
        ({"tz_offset_min": 9999}, "tz_offset_min 越界"),
        ({"hour": 24}, "hour 越界"),
        ({"update_mode": "everything"}, "update_mode 不在闭集"),
    ):
        status, body = c.admin.api("PUT", f"/api/v1/reports/{report_id}/schedule",
                                   json_body=payload)
        expect(status == 400 and body.get("code") == 44105,
               f"{label} 期望 400/44105，实得 {status}/{body.get('code')}")

    # 部分更新：只给 minute，其余字段必须保留（界面上的开关就是这么发的）。
    status, body = c.admin.api("PUT", f"/api/v1/reports/{report_id}/schedule",
                              json_body={"minute": 45})
    expect(status == 200, f"更新计划期望 200，实得 {status}：{body}")
    updated = body.get("data") or {}
    expect(updated.get("minute") == 45, f"minute={updated.get('minute')}")
    expect(updated.get("cadence") == "weekly",
           f"部分更新把 cadence 冲掉了：{updated.get('cadence')}")
    expect(updated.get("weekday") == 3, f"部分更新把 weekday 冲掉了：{updated.get('weekday')}")

    for attempt in (1, 2):
        status, body = c.admin.api("DELETE", f"/api/v1/reports/{report_id}/schedule")
        expect(status == 204, f"DElETE 计划（第 {attempt} 次）期望 204，实得 {status}：{body}")
    status, body = c.admin.api("GET", f"/api/v1/reports/{report_id}/schedule")
    expect((body.get("data") or {}).get("schedule") is None,
           f"删除后计划仍存在：{body.get('data')!r}")
    c.note("计划：next_run_at 服务端算（UTC）、部分更新保留字段、删除幂等 204")


def case_r23(c: Ctx):
    """定位线索（R17）只做线索：数量与形态受约束，绝不携带证据字段。"""
    report_id = require(c, "report_id")
    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    current = detail["revision"]["revision"]
    sections = c.admin.ok(
        "GET", f"/api/v1/reports/{report_id}/revisions/{current}/sections")
    items = sections.get("sections") or []
    expect(items, "读不到任何正文节")

    labels = ("页面索引：", "知识页面：", "文档目录：")
    hinted = []
    for item in items:
        hints = item.get("location_hints")
        expect(isinstance(hints, list),
               f"{item['section_key']} 的 location_hints 必须是列表：{hints!r}")
        expect(len(hints) <= 3,
               f"{item['section_key']} 有 {len(hints)} 条线索（上限 3，多了就是检索结果列表）")
        for hint in hints:
            expect(isinstance(hint, str) and hint.strip(),
                   f"{item['section_key']} 的线索不是非空字符串：{hint!r}")
            expect(hint.startswith(labels),
                   f"线索没有种类前缀（读者无法区分它是编译产物）：{hint!r}")
            # 线索一旦带 chunk id / 相似度，就一定会被当成证据引用。
            expect(not re.search(r"[0-9a-f]{16,}", hint.lower()),
                   f"线索里出现了机器 id：{hint!r}")
            expect("相似度" not in hint and "score" not in hint.lower(),
                   f"线索里出现了相似度：{hint!r}")
        if hints:
            hinted.append(item["section_key"])
    c.dump("23-location-hints", {"sections": [
        {"section_key": i["section_key"], "location_hints": i.get("location_hints")}
        for i in items]})
    # 线索不是证据：引用链只认 document_id + chunk_id，线索永远不参与。
    expected_keys = set(EXPECTED_SECTIONS)
    expect({i["section_key"] for i in items} >= expected_keys,
           "节集合缺模板的必答节")
    if hinted:
        c.note(f"有投影的节：{hinted}（形态与上限合规）")
    else:
        c.note("本轮数据集无 ready 投影：线索为空是正确回答（编译是增强，不是前置条件）")


def case_r24(c: Ctx):
    """A14：追问建议从存储事实派生，且只有「能读这份报告」的人能拿到。"""
    report_id = require(c, "report_id")
    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    current = int(detail["revision"]["revision"])

    first = c.admin.ok("GET", f"/api/v1/reports/{report_id}/follow-ups?revision={current}")
    expect(first.get("report_id") == report_id, f"回的不是这份报告：{first.get('report_id')}")
    expect(int(first.get("revision") or 0) == current,
           f"follow-ups 的 revision={first.get('revision')}，期望当前版本 {current}")
    expect(isinstance(first.get("completeness"), str) and first["completeness"],
           f"completeness 缺失或不是字符串：{first.get('completeness')!r}")
    items = first.get("items")
    expect(isinstance(items, list) and items, f"建议列表为空：{items!r}")
    # 建议种类是闭集（service/report_followup.go）。出现别的值意味着界面拼出
    # 一个没人有译文的 chip，或者服务端开始自己造名词。
    kinds = {"section_gap", "evidence_conflict", "evidence_stale", "claim_risk",
             "section_digest", "report_gap", "next_steps"}
    for item in items:
        expect(isinstance(item.get("text"), str) and item["text"].strip(),
               f"建议没有文案：{item!r}")
        expect(item.get("kind") in kinds, f"建议种类越界：{item.get('kind')!r}")
    expect(items[-1]["kind"] == "next_steps",
           f"末位建议是 {items[-1]['kind']}（读者翻到最后应看到「下一步做什么」）")
    # 派生而不是生成：同一版本两次加载必须逐字一致，否则不可缓存也不可测。
    second = c.admin.ok("GET", f"/api/v1/reports/{report_id}/follow-ups?revision={current}")
    expect(second.get("items") == items, "同一版本两次加载的建议不一致（不是派生而是生成）")
    c.dump("24-follow-ups", first)

    # 按节收窄：chip 要能说清「问的是哪一节」。
    section_key = items[0].get("section_key") or EXPECTED_SECTIONS[0]
    scoped = c.admin.ok(
        "GET",
        f"/api/v1/reports/{report_id}/follow-ups?revision={current}&section_key={section_key}")
    scoped_items = scoped.get("items") or []
    expect(scoped_items, f"按节 {section_key} 收窄后没有任何建议（chip 就点不动了）")
    for item in scoped_items:
        expect(item.get("section_key") in ("", section_key),
               f"按节 {section_key} 收窄却拿到了 {item.get('section_key')} 的建议")
    c.note(f"节 {section_key} 的建议 {len(scoped_items)} 条；全报告 {len(items)} 条")

    # revision 缺席/0 = 当前版本；但**出现且 <=0** 是参数错误（44105）：
    # 把 0 当「当前」读，regenerate 之后客户端会静默问到上一版的基线。
    status, body = c.admin.api(
        "GET", f"/api/v1/reports/{report_id}/follow-ups?revision=0")
    expect(status == 400 and body.get("code") == 44105,
           f"revision=0 期望 400/44105，实得 {status}/{body.get('code')}")
    status, body = c.admin.api(
        "GET", f"/api/v1/reports/{report_id}/follow-ups?revision=abc")
    expect(status == 400 and body.get("code") == 44105,
           f"revision=abc 期望 400/44105，实得 {status}/{body.get('code')}")

    # 未知节是 44107，**绝不**退化成「整份报告」：静默降级会让读者以为在问第 3 节。
    status, body = c.admin.api(
        "GET",
        f"/api/v1/reports/{report_id}/follow-ups?revision={current}&section_key=nope-probe")
    expect(status == 404 and body.get("code") == 44107,
           f"未知 section_key 期望 404/44107，实得 {status}/{body.get('code')}")

    # 权限就是报告的读谓词：同事拿到 44109（不是 403，存在性不泄露），
    # 猜一个 id 也必须走同一条路——既证明路由已注册，又证明它不外泄存在性。
    colleague = ensure_colleague(c)
    status, body = colleague.api(
        "GET", f"/api/v1/reports/{report_id}/follow-ups?revision={current}")
    expect(status == 404 and body.get("code") == 44109,
           f"同事读我的追问建议期望 404/44109，实得 {status}/{body.get('code')}")
    c.state["guess_probe"] = "nope-probe-a14"
    status, body = c.admin.api(
        "GET", f"/api/v1/reports/{c.state['guess_probe']}/follow-ups?revision=1")
    expect(status == 404 and body.get("code") == 44109,
           f"不存在的报告期望 404/44109，实得 {status}/{body.get('code')}")
    c.note("建议条数与次序稳定；revision=0/abc → 44105；未知节 → 44107；同事与猜 id → 44109")


def case_r25(c: Ctx):
    """A14：追问轮就是一次真实 chat 轮次，附件只认三键。"""
    report_id = require(c, "report_id")
    ds_id = require(c, "dataset_id")
    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    current = int(detail["revision"]["revision"])

    chat = c.admin.ok("POST", "/api/v1/chats", json_body={
        "name": f"rgx-verify-followup-{c.stamp}", "dataset_ids": [ds_id]})
    chat_id = chat["id"]
    c.state["follow_up_chat_id"] = chat_id
    session = c.admin.ok("POST", f"/api/v1/chats/{chat_id}/sessions", json_body={})
    session_id = session["id"]
    c.state["follow_up_session_id"] = session_id

    # ① 只送三键：正文由服务端读行，客户端连「报告说了什么」都不必知道。
    ok_body = {
        "chat_id": chat_id, "session_id": session_id,
        "messages": [{"role": "user", "content": "这份报告里合规那节的结论站得住吗？"}],
        "report_context": {"report_id": report_id, "revision": current,
                           "section_key": "compliance"},
    }
    # 工作台的 /chat/completions 回的是**引擎形状的应答体**
    # （id/session_id/answer/…），不套 {code,message,data}——拿 ok() 去找 code
    # 会把一次成功的回答判成失败（full42 首跑就是这么假红的）。
    # 拒绝路径才走 response.Err，那时才有业务码。
    status, body = c.admin.api("POST", "/api/v1/chat/completions", json_body=ok_body, timeout=240)
    expect(status == 200, f"带报告上下文的问答 HTTP {status}：{str(body)[:300]}")
    data = body.get("data") if isinstance(body.get("data"), dict) else body
    answer = (data or {}).get("answer") or ""
    expect(isinstance(answer, str) and answer.strip(),
           f"带报告上下文的问答没有答案：{str(data)[:300]}")
    c.dump("25-chat-with-report-context", {"request": ok_body, "answer": answer[:2000]})

    # ② 多写一个键必须被拒（44105）：`section` 拼错若被忽略，会静默退化成整份报告。
    bad = dict(ok_body)
    bad["report_context"] = {"report_id": report_id, "revision": current,
                             "section": "compliance"}
    status, body = c.admin.api("POST", "/api/v1/chat/completions", json_body=bad)
    expect(status == 400 and body.get("code") == 44105,
           f"未知键期望 400/44105，实得 {status}/{body.get('code')}：{str(body)[:200]}")

    # ③ 未知节 44107（不是「整份报告」），且这一轮不该被计费成一次成功问答。
    bad = dict(ok_body)
    bad["report_context"] = {"report_id": report_id, "revision": current,
                             "section_key": "nope-probe"}
    status, body = c.admin.api("POST", "/api/v1/chat/completions", json_body=bad)
    expect(status == 404 and body.get("code") == 44107,
           f"未知键值期望 404/44107，实得 {status}/{body.get('code')}")

    # ④ 别人的报告：44109，且不泄露它是否存在。
    colleague = ensure_colleague(c)
    bad = dict(ok_body)
    bad["report_context"] = {"report_id": report_id, "revision": current}
    status, body = colleague.api("POST", "/api/v1/chat/completions", json_body=bad)
    expect(status == 404 and body.get("code") == 44109,
           f"同事借用我的报告追问期望 404/44109，实得 {status}/{body.get('code')}")
    # ⑤ 流式路径的拒绝必须是**真实 HTTP 状态**：先写 200 再在 SSE 里发
    # 一帧错误，客户端会把它当成“这一轮已开始”（并且计费路径已经走过一半）。
    bad_stream = dict(ok_body)
    bad_stream["stream"] = True
    bad_stream["report_context"] = {"report_id": report_id, "revision": current,
                                    "section": "compliance"}
    status, body = c.admin.api("POST", "/api/v1/chat/completions", json_body=bad_stream)
    expect(status == 400 and body.get("code") == 44105,
           f"流式 + 未知键期望 400/44105（不是 200 SSE），"
           f"实得 {status}/{body.get('code')}")

    c.note("带三键的追问轮拿到答案；未知键 44105；未知节 44107；"
           "他人报告 44109；流式拒绝是 400 而不是 200 SSE")


def case_r26(c: Ctx):
    """归档（doc/297 §2）：离开日常列表，但已交付的版本照旧可读可导出。"""
    report_id = require(c, "report_id")
    v2 = c.state.get("v2_artifacts") or {}
    expect(v2, "R12 未产出 v2 产物")

    def list_ids(view):
        # 注意分隔符：列表 URL 已经带了 `?page=...`，第二个参数必须是 `&`，否则
        # 服务端只会看到一个名叫 `50?status` 的参数，默认视图照旧生效。
        query = "" if view is None else f"&status={view}"
        page = c.admin.ok("GET", f"/api/v1/reports?page=1&page_size=50{query}")
        return [row["id"] for row in (page.get("items") or [])]

    before = list_ids(None)
    expect(report_id in before, f"归档前报告不在默认列表：{before}")
    expires_at = (c.admin.ok("GET", f"/api/v1/reports/{report_id}")
                  .get("report") or {}).get("expires_at")

    # ① 归档：200 + 详情视图（不是 {"archived": true}）。客户端下一步就是渲染。
    status, body_ = c.admin.api("POST", f"/api/v1/reports/{report_id}/archive")
    expect(status == 200, f"归档期望 200，实得 {status}：{str(body_)[:300]}")
    archived = body_.get("data") or {}
    expect((archived.get("report") or {}).get("status") == "archived",
           f"归档后 status={(archived.get('report') or {}).get('status')}")
    # 归档不碰保留期：延长保留是工作区策略的职责，不是这个动词的副作用。
    expect((archived.get("report") or {}).get("expires_at") == expires_at,
           "归档改动了 expires_at（延长保留是工作区策略的职责，不是归档的副作用）")
    c.dump("26-archived", archived)

    # ② 三个视图：默认（active）看不见，archived/all 看得见。
    expect(report_id not in list_ids(None), "归档后仍出现在默认列表")
    expect(report_id in list_ids("archived"), "归档后不在 archived 视图")
    expect(report_id in list_ids("all"), "归档后不在 all 视图")
    # `all` 是视图不是取值：写成 status 的其它值必须是 400/44105。
    status, body_ = c.admin.api("GET", "/api/v1/reports?status=deleted")
    expect(status == 400 and body_.get("code") == 44105,
           f"未知视图期望 400/44105，实得 {status}/{body_.get('code')}")

    # ③ 产生新内容的一切操作 44104：再生是第一句。
    status, body_ = c.admin.api(
        "POST", f"/api/v1/reports/{report_id}/revisions",
        headers={"Idempotency-Key": str(uuid.uuid4())})
    expect(status == 409 and body_.get("code") == 44104,
           f"归档后再生期望 409/44104，实得 {status}/{body_.get('code')}：{str(body_)[:200]}")
    # 也不许挂计划：计划是「以后产生新内容」，归档之后它只会失败。
    status, body_ = c.admin.api(
        "PUT", f"/api/v1/reports/{report_id}/schedule",
        json_body={"cadence": "daily", "hour": 9, "minute": 0, "tz_offset_min": 480,
                   "update_mode": "full", "enabled": True})
    expect(status == 409 and body_.get("code") == 44104,
           f"归档后挂计划期望 409/44104，实得 {status}/{body_.get('code')}")

    # ④ 读与导出照旧：导出不是「产生新内容」，是已冻结知识的投递。
    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    current = int(detail["revision"]["revision"])
    exported = c.admin.ok(
        "POST", f"/api/v1/reports/{report_id}/revisions/{current}/artifacts",
        json_body={"format": "markdown"})
    # 导出应答的键是 `export_artifact`（A30）：产物是「导出的结果」，不是可下载
    # 的文件本身，`downloadable` 是它旁边的第二个事实。
    artifact = exported["export_artifact"]
    expect(exported.get("downloadable") is True, f"归档后导出不可下载：{exported}")
    resp = c.admin.request(
        "GET", f"/api/v1/reports/{report_id}/revisions/{current}/artifacts/"
               f"{artifact['id']}/download", timeout=180)
    expect(resp.status_code == 200, f"归档后下载 HTTP {resp.status_code}")
    expect(sha256_bytes(resp.content) == v2["md"]["sha256"],
           "归档后导出的字节与已交付的 v2 不一致（披露只该从冻结 payload 读）")
    c.dump("26-export-while-archived",
           {"artifact": artifact["id"], "sha256": sha256_bytes(resp.content)})

    # ⑤ 重复归档 44104（这里的幂等是「状态不允许」，不是「假装成功」）。
    status, body_ = c.admin.api("POST", f"/api/v1/reports/{report_id}/archive")
    expect(status == 409 and body_.get("code") == 44104,
           f"重复归档期望 409/44104，实得 {status}/{body_.get('code')}")

    # ⑥ 别人不能归档，也不该知道它存在（44109 而不是 403）。
    colleague = ensure_colleague(c)
    status, body_ = colleague.api("POST", f"/api/v1/reports/{report_id}/archive")
    expect(status == 404 and body_.get("code") == 44109,
           f"同事归档期望 404/44109，实得 {status}/{body_.get('code')}")

    # ⑦ 取消归档：回到 active，并回到默认列表。
    status, body_ = c.admin.api("POST", f"/api/v1/reports/{report_id}/unarchive")
    expect(status == 200, f"取消归档期望 200，实得 {status}：{str(body_)[:300]}")
    expect((body_.get("data") or {}).get("report", {}).get("status") == "active",
           f"取消归档后 status={(body_.get('data') or {}).get('report', {}).get('status')}")
    expect(report_id in list_ids(None), "取消归档后未回到默认列表")
    status, body_ = c.admin.api("POST", f"/api/v1/reports/{report_id}/unarchive")
    expect(status == 409 and body_.get("code") == 44104,
           f"重复取消归档期望 409/44104，实得 {status}/{body_.get('code')}")

    c.note("归档 200 + 详情；默认列表消失、archived/all 可见；未知视图 44105；"
           "再生与挂计划 44104；导出下载字节不变；重复归档/取消 44104；"
           "同事 44109；expires_at 未动")


def case_r27(c: Ctx):
    """报告级并发限流（doc/297 §3）：超限不报错，只是先不占用执行切片。"""
    ds_id = require(c, "dataset_id")
    limit = 3
    question = "并发验证：差旅报销的审批层级与住宿标准分别是什么？"

    def create(key):
        payload = {
            "title": f"并发验证-{c.stamp}-{key[:8]}",
            "question": question,
            "template_key": TEMPLATE_KEY,
            "template_version": 0,
            "datasets": [{"role": "primary", "dataset_id": ds_id}],
            "outline_confirmation": "required",
        }
        status, body_ = c.admin.api("POST", "/api/v1/reports", json_body=payload,
                                    headers={"Idempotency-Key": key})
        expect(status == 202, f"并发 create 期望 202，实得 {status}：{str(body_)[:300]}")
        return payload, (body_.get("data") or {})

    created = []          # (key, payload, data)
    deferred = None
    # 快速连发，直到服务端回答一次「延后」。延后是容量事实，不是排队位置：
    # 请求被接受、聚合与信封都已落库，只是没有拿到执行切片。
    for _ in range(6):
        key = str(uuid.uuid4())
        payload, data = create(key)
        created.append((key, payload, data))
        job = data.get("job") or {}
        if job.get("status") == "queued":
            deferred = (key, payload, data)
            break
        expect(job.get("status") == "running",
               f"既不是 running 也不是 queued：{job.get('status')}")
        expect(job.get("current_runtime_job_id"),
               "running 的 job 没有 current_runtime_job_id（切片未武装）")
        # 未延后就不该有 concurrency 快照：已经过时的数字比没有数字更糟。
        expect("concurrency" not in data,
               f"未延后的应答带了 concurrency：{data.get('concurrency')}")
    expect(deferred is not None,
           f"连发 {len(created)} 次仍未触发延后（工作区始终有空槽）")

    key, payload, data = deferred
    job = data["job"]
    report_id = data["report"]["id"]
    expect(not job.get("current_runtime_job_id"),
           f"被延后的 job 却拿到了运行时指针：{job.get('current_runtime_job_id')}")
    snapshot = data.get("concurrency") or {}
    expect(snapshot.get("limit") == limit,
           f"concurrency.limit={snapshot.get('limit')}（产品数字应为 {limit}）")
    expect(int(snapshot.get("active") or 0) >= limit,
           f"concurrency.active={snapshot.get('active')}（延后时应已占满）")
    c.dump("27-deferred", {"report_id": report_id, "job": job, "concurrency": snapshot})

    # 幂等键在延后之后仍然成立：同一 key 不会变成第二份报告。
    replay = c.admin.ok("POST", "/api/v1/reports", json_body=payload,
                        headers={"Idempotency-Key": key})
    expect(replay.get("created") is False, f"延后报告重放 created={replay.get('created')}")
    expect(replay["report"]["id"] == report_id, "延后报告重放换了 report id")

    # 被延后不等于被拒绝：读面照常，列表里也在。
    detail = c.admin.ok("GET", f"/api/v1/reports/{report_id}")
    expect(detail["report"]["id"] == report_id, "延后的报告读不回来")
    listing = c.admin.ok("GET", "/api/v1/reports?page=1&page_size=50")
    expect(report_id in [row["id"] for row in (listing.get("items") or [])],
           "延后的报告不在列表里（请求被接受，只是没开工）")

    ids = [entry[2]["report"]["id"] for entry in created]
    c.state["r27_report_ids"] = ids
    c.state["reports_created"] = (c.state.get("reports_created") or []) + ids

    # 释放槽位：把已武装的运行取消掉，被延后的那份必须自己开工。
    for other_id in ids:
        if other_id == report_id:
            continue
        c.admin.api("POST", f"/api/v1/reports/{other_id}/cancel")

    # 被延后的 job 由 reconcile sweep 在槽位释放时 arm（1 分钟一轮、30 秒宽限），
    # 所以这里是等，不是催：请求早就在「接受」这一侧完成了。
    #
    # 「开工了」不等于「还在跑」：`awaiting_outline` 是这次 arm 之后的正经下去处
    # （提纲跑完就停在等人确认），而且它不占执行槽 —— 判据是「离开 queued」。
    started = {"running", "finalizing", "succeeded", "awaiting_outline", "failed"}
    snapshot = wait_for(c, job["id"],
                        lambda s: s.get("status") in started,
                        timeout=300, interval=10, label="等待被延后的 job 被 arm")
    expect(snapshot.get("status") in started,
           f"槽位释放后 job 仍是 {snapshot.get('status')}（sweep 没有 arm 它）")
    # 「被派出去」的正面证据是阶段，不是状态词：快照不暴露运行时 job id，而
    # 阶段只会在真的有切片执行时被写过。
    stages = {"outlining", "section_retrieval", "section_writing",
              "quality_check", "assembling"}
    expect(snapshot.get("stage") in stages,
           f"被 arm 的 job 阶段是 {snapshot.get('stage')!r}（没有切片真的执行过）")
    c.dump("27-armed-after-release", {"report_id": report_id, "job_id": job["id"]})
    c.note(f"连发 {len(created)} 次触发延后：queued 无指针 + concurrency(limit=3)；"
           "读面与幂等键照常；释放槽位后自行开工")


# --------------------------------------------------------------------------- #
# 等待 / 流读取 / 环境准备
# --------------------------------------------------------------------------- #
def require(c: Ctx, key):
    value = c.state.get(key)
    if not value:
        raise CaseSkip(f"前置数据缺失：{key}（先跑前置用例或提供 --report/--dataset）")
    return value


def wait_for(c: Ctx, job_id, predicate, *, timeout, label, interval=4):
    deadline = time.time() + timeout
    last = {}
    while time.time() < deadline:
        last = c.admin.ok("GET", f"/api/v1/report-jobs/{job_id}")
        if predicate(last):
            return last
        if last.get("terminal") is True and not predicate(last):
            return last
        time.sleep(interval)
    c.dump("wait-timeout", last)
    raise CaseFail(f"{label} 超时 {timeout}s：status={last.get('status')} "
                   f"stage={last.get('stage')} error={last.get('error_code')}")


def read_stream(c: Ctx, job_id, *, last_event_id=None, after=None, deadline,
                max_frames=200, stop_event_types=None, stop_on_terminal=True):
    """读 SSE 帧；stop_event_types 命中即断开（模拟客户端掉线）。"""
    headers = {"Accept": "text/event-stream"}
    if last_event_id is not None:
        headers["Last-Event-ID"] = str(last_event_id)
    params = {"after": after} if after is not None else None
    resp = c.admin.request("GET", f"/api/v1/report-jobs/{job_id}/events",
                           headers=headers, params=params, stream=True, timeout=(15, 120))
    if resp.status_code != 200:
        raw = resp.content[:400]
        resp.close()
        raise CaseFail(f"事件流 HTTP {resp.status_code}：{raw!r}")

    frames = []
    stop_event_types = stop_event_types or set()
    seq_id = None
    event = None
    data_lines = []
    try:
        for raw in resp.iter_lines(decode_unicode=True):
            if time.time() > deadline:
                break
            if raw is None:
                continue
            line = raw.rstrip("\r")
            if line == "":
                if data_lines:
                    frame = _frame(seq_id, event, "\n".join(data_lines))
                    frames.append(frame)
                seq_id, event, data_lines = None, None, []
                if len(frames) >= max_frames:
                    break
                if not frames:
                    # 心跳帧（`: keepalive` + 空行）不带 data；此时还没有任何
                    # 事件，不能拿 frames[-1] 当“上一帧”（IndexError）。
                    continue
                last = frames[-1]
                if stop_event_types and last["event"] in stop_event_types:
                    break
                if stop_on_terminal and last.get("terminal"):
                    break
                continue
            if line.startswith(":"):
                continue
            if line.startswith("id:"):
                seq_id = line[3:].strip()
            elif line.startswith("event:"):
                event = line[6:].strip()
            elif line.startswith("data:"):
                data_lines.append(line[5:].lstrip())
        if data_lines:
            frames.append(_frame(seq_id, event, "\n".join(data_lines)))
    finally:
        resp.close()
    return {"frames": frames}


def _frame(seq_id, event, data):
    try:
        payload = json.loads(data)
    except ValueError:
        payload = {"_raw": data[:400]}
    seq = payload.get("seq")
    if seq is None and seq_id:
        try:
            seq = int(seq_id)
        except ValueError:
            seq = -1
    # 帧的业务类型在 data 里（§8.8：SSE 的 `event:` 恒为 `report.job`，真正的类型是
    # body.type）。拿 `event:` 当类型会让终态判断永远为假 —— full7 就是这样读完
    # 整条流却报“续传没读到终态帧”。SSE 通道名另存 sse_event，二者不混用。
    frame_type = payload.get("type") or event or ""
    return {"seq": seq, "event": frame_type, "sse_event": event,
            "terminal": frame_type.startswith(("job.succeeded", "job.partial",
                                               "job.failed", "job.cancelled")),
            "data": payload}


def corpus_files(kind):
    if not os.path.isdir(DOC_DIR):
        raise CaseSkip(f"语料目录不存在：{DOC_DIR}")
    if kind == "full":
        names = sorted(n for n in os.listdir(DOC_DIR) if n.lower().endswith(CORPUS_EXT))
    else:
        names = [n for n in SMALL_CORPUS if n.lower().endswith(CORPUS_EXT)]
    paths = [os.path.join(DOC_DIR, n) for n in names]
    missing = [p for p in paths if not os.path.isfile(p)]
    if missing:
        raise CaseSkip("语料缺文件：" + ", ".join(os.path.basename(p) for p in missing))
    return paths


def ensure_viewer(c: Ctx):
    if c.secondary:
        return c.secondary
    username = f"rgx-verify-viewer-{c.stamp}"
    tenant_id = (c.admin.user or {}).get("tenant_id") or ""
    c.admin.ok("POST", "/api/v1/users", json_body={
        "username": username, "password": "Verify#2026a", "role": "viewer",
        "tenant_id": tenant_id, "email": f"{username}@example.invalid"})
    c.state.setdefault("verify_usernames", []).append(username)
    client = Client(c.base)
    client.login(username, "Verify#2026a")
    c.secondary = client
    return client


def ensure_colleague(c: Ctx):
    """同一租户里**有报告读权限**的第二个用户（operator）。

    `viewer` 在本面没有任何报告权限（handler/report_role_matrix_test.go:94），
    所以它拿到 403 是角色矩阵的正确结果，不能用它验「他人报告 → 44109」。
    两者必须分开：角色不够 → 403；角色够但对象不是自己的 → 404/44109。
    """
    if c.tertiary:
        return c.tertiary
    username = f"rgx-verify-colleague-{c.stamp}"
    tenant_id = (c.admin.user or {}).get("tenant_id") or ""
    c.admin.ok("POST", "/api/v1/users", json_body={
        "username": username, "password": "Verify#2026a", "role": "operator",
        "tenant_id": tenant_id, "email": f"{username}@example.invalid"})
    c.state.setdefault("verify_usernames", []).append(username)
    client = Client(c.base)
    client.login(username, "Verify#2026a")
    c.tertiary = client
    return client


def cleanup(c: Ctx):
    """只清理由本脚本创建的资源。"""
    ok = c.admin
    for key, path in (("extra_report_id", "/api/v1/reports/%s"),
                      ("report_id", "/api/v1/reports/%s")):
        ident = c.state.get(key)
        if not ident:
            continue
        try:
            ok.api("DELETE", path % ident)
        except Exception as exc:  # noqa: BLE001
            print(f"[cleanup] report {ident}: {exc}")
    skip_ids = (c.state.get("report_id"), c.state.get("extra_report_id"))
    for rid in c.state.get("r27_report_ids") or []:
        if rid in skip_ids:
            continue
        try:
            ok.api("DELETE", f"/api/v1/reports/{rid}")
        except Exception as exc:  # noqa: BLE001 - cleanup is best effort
            print(f"[cleanup] report {rid}: {exc}")
    if c.state.get("follow_up_chat_id"):
        try:
            ok.api("DELETE", f"/api/v1/chats/{c.state['follow_up_chat_id']}")
        except Exception as exc:  # noqa: BLE001 - cleanup is best effort
            print(f"[cleanup] chat: {exc}")
    if c.state.get("dataset_created"):
        try:
            ok.api("DELETE", f"/api/v1/datasets/{c.state['dataset_id']}")
        except Exception as exc:  # noqa: BLE001
            print(f"[cleanup] dataset: {exc}")
    for team_id in c.state.get("verify_team_ids") or []:
        try:
            ok.api("DELETE", f"/api/v1/teams/{team_id}")
        except Exception as exc:  # noqa: BLE001 - cleanup is best effort
            print(f"[cleanup] team {team_id}: {exc}")
    if c.state.get("verify_usernames"):
        users = ok.api("GET", "/api/v1/users?page=1&page_size=100")[1].get("data") or {}
        wanted = set(c.state["verify_usernames"])
        for item in users.get("items") or []:
            if item.get("username") in wanted:
                ok.api("DELETE", f"/api/v1/users/{item['id']}")
    if c.state.get("retention_original"):
        original = c.state["retention_original"]
        payload = {k: original[k] for k in
                   ("report_days", "evidence_days", "artifact_days",
                    "event_days", "cleanup_hold_days") if k in original}
        if payload:
            ok.api("PUT", "/api/v1/report-retention", json_body=payload)


# --------------------------------------------------------------------------- #
# 主流程
# --------------------------------------------------------------------------- #
CASES = [
    ("R01", "环境就绪与部署指纹", case_r01),
    ("R02", "保留策略与错误码归属", case_r02),
    ("R03", "模板目录与证据要求", case_r03),
    ("R04", "语料入库与检索命中", case_r04),
    ("R05", "能力体检不被 blocked", case_r05),
    ("R06", "创建报告与幂等键", case_r06),
    # R21/R22 必须在 R07 之前：追加预算只对**未结束**的运行有效（结束后信封就是
    # 历史，改它等于改一份已经结算的账本）。
    ("R21", "预算追加（直接生效与边界）", case_r21),
    ("R22", "定时计划的创建/更新/删除", case_r22),
    ("R20", "治理开关 observe / auto", case_r20),
    ("R07", "提纲确认与状态机", case_r07),
    ("R08", "事件流断线续传", case_r08),
    ("R09", "生成终态一致性", case_r09),
    ("R10", "导出与下载幂等", case_r10),
    ("R23", "定位线索只做线索", case_r23),
    ("R11", "产物历史来自读接口", case_r11),
    ("R12", "再生 v2 不串版", case_r12),
    ("R13", "取消 v3 不夺发布基", case_r13),
    ("R14", "隔离与权限", case_r14),
    ("R19", "分享四档与写权限边界", case_r19),
    ("R15", "重解析不动历史证据", case_r15),
    # R18 必须在 R16 之前：R16 是收尾用例，会把本次报告软删并 force 删除，
    # 之后任何读正文的断言都只能看到 44109（那是权限答案，不是正文答案）。
    ("R18", "正文读接口与版本历史", case_r18),
    # A14：追问建议与追问轮必须在**软删之前**跑（R16 会把报告删掉，之后任何
    # 读面都只能看到 44109——那是权限答案，不是追问答案）。
    ("R24", "追问建议按存储事实派生", case_r24),
    ("R25", "追问轮只认三键附件", case_r25),
    ("R26", "归档离开列表但保留投递", case_r26),
    ("R27", "报告级并发限流只延后不报错", case_r27),
    ("R16", "软删、恢复与强制删除（收尾）", case_r16),
    ("R17", "质量趋势与参数口径", case_r17),
]


def parse_args(argv):
    parser = argparse.ArgumentParser(description="报告类回答真实环境端到端验证")
    parser.add_argument("--base", default=DEFAULT_BASE)
    parser.add_argument("--user", default=os.environ.get("RGX_VERIFY_USER", "admin"))
    parser.add_argument("--password", default=os.environ.get("RGX_VERIFY_PASSWORD"))
    parser.add_argument("--corpus", choices=["small", "full"], default="small")
    parser.add_argument("--dataset", default=os.environ.get("RGX_VERIFY_DATASET"))
    parser.add_argument("--report", default=os.environ.get("RGX_VERIFY_REPORT"))
    parser.add_argument("--only", default="")
    parser.add_argument("--skip", default="")
    parser.add_argument("--keep", action="store_true")
    parser.add_argument("--stamp", default="")
    parser.add_argument("--timeout", type=int, default=1500,
                        help="单个 revision 的生成等待上限（秒）")
    parser.add_argument("--parse-timeout", type=int, default=900,
                        help="语料解析等待上限（秒）")
    parser.add_argument("--retrieval-timeout", type=int, default=90,
                        help="解析完成后检索可见（0 命中转命中）的等待上限（秒）")
    return parser.parse_args(argv)


def read_admin_password(args):
    # Same contract as the other live suites: the gate exports RGX_VERIFY_PASSWORD,
    # `--password` is for a hand run, and there is no file fallback.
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
    selected = [cid.strip() for cid in args.only.split(",") if cid.strip()]
    skipped = {cid.strip() for cid in args.skip.split(",") if cid.strip()}
    plan = [item for item in CASES
            if (not selected or item[0] in selected) and item[0] not in skipped]

    c = Ctx(args)
    print(f"== 报告类回答端到端验证 {c.base}  stamp={c.stamp}")
    print(f"   证据目录 {c.root}")

    try:
        c.admin.login(args.user, args.password)
    except CaseFail as exc:
        print(f"!! 登录失败：{exc}")
        return 2
    c.state["user_tenant"] = (c.admin.user or {}).get("tenant_id")
    if args.dataset:
        c.state["dataset_id"] = args.dataset
    if args.report:
        c.state["report_id"] = args.report
        c.state["report_created"] = False
        c.state["job_id"] = None
        c.state["revision_no"] = None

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
            # 未预期异常带栈：脚本自己的 bug（如 full5/full8 的 R08）不该伪装成
            # 产品故障，而只留一句 "IndexError" 时无法分辨。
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
        report_id = c.state.get("report_id")
        print(f"\n-- 保留现场（--keep）：report={report_id} dataset={c.state.get('dataset_id')}")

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
        f"# 报告类回答真实环境验证 · {c.stamp}",
        "",
        f"- 环境：{c.base}",
        f"- 账号：{c.args.user}（tenant {(c.admin.user or {}).get('tenant_id')}）",
        f"- 前端：{c.state.get('frontend_asset', '?')}",
        f"- 数据集：{c.state.get('dataset_id', '?')}；报告：{c.state.get('report_id', '?')}",
        f"- 语料：{c.args.corpus}",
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
                          ("capability_verdict", "v1_snapshot", "v1_artifacts",
                           "v2_artifacts", "terminal_event", "retention_original")},
                         ensure_ascii=False, indent=2, default=str),
              "```"]
    with open(path, "w", encoding="utf-8") as fh:
        fh.write("\n".join(lines) + "\n")


if __name__ == "__main__":
    sys.exit(main())
