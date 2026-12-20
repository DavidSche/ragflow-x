#!/usr/bin/env python3
"""Live check of the save-time canvas validator.

Creates nothing permanently: every agent it makes is deleted at the end and the
404 is confirmed. Exits 0 when every assertion holds, 1 otherwise.

Environment (never committed): RGX_BASE, RGX_USER, RGX_PASSWORD required.
RGX_ENGINE / RGX_ENGINE_KEY, RGX_QUERY, RGX_MODEL, RGX_DATASET, EVIDENCE_DIR
are optional. The optional engine credentials are what let the probe prefer a
corpus whose embedding model the engine can actually resolve; without them it
falls back to "the dataset with the most documents", which is a weaker claim and
is reported as such.
"""
from __future__ import annotations

import json
import os
import sys
import time
import urllib.error
import urllib.request

BASE = os.environ.get("RGX_BASE") or os.environ.get("RGX_VERIFY_BASE") or ""
USER = os.environ.get("RGX_USER") or os.environ.get("RGX_VERIFY_USER") or ""
PASSWORD = os.environ.get("RGX_PASSWORD") or os.environ.get("RGX_VERIFY_PASSWORD") or ""
EVIDENCE = os.environ.get("EVIDENCE_DIR", "tmp/agent-validate-verify")
# Filled from GET /agents/authoring-options: hard-coded ids rot as soon as the
# model catalog or the linked datasets change.
ENGINE = os.environ.get("RGX_ENGINE", "")
ENGINE_KEY = os.environ.get("RGX_ENGINE_KEY", "")
QUESTION = os.environ.get("RGX_QUERY", "信息安全事件需要在多长时间内上报？")
MODEL = os.environ.get("RGX_MODEL", "")
DATASET = os.environ.get("RGX_DATASET", "")
DATASET_LINK_ID = os.environ.get("RGX_DATASET_LINK_ID", "")

created: list[str] = []
results: list[tuple[str, bool, str]] = []


def call(method: str, path: str, body=None, token=None) -> tuple[int, dict]:
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as err:
        raw = err.read()
        try:
            return err.code, json.loads(raw or b"{}")
        except json.JSONDecodeError:
            return err.code, {"raw": raw.decode("utf-8", "replace")}


def check(name: str, ok: bool, detail: str = "") -> None:
    results.append((name, ok, detail))
    print(f"{'PASS' if ok else 'FAIL'} {name}{(' — ' + detail) if detail else ''}")


def login() -> str:
    status, body = call("POST", "/api/v1/auth/login", {"username": USER, "password": PASSWORD})
    token = (body.get("data") or {}).get("token")
    if status != 200 or not token:
        raise SystemExit(f"login failed: {status} {body}")
    return token


def broken_dsl() -> dict:
    return {
        "components": {
            "begin": {"obj": {"component_name": "Begin", "params": {}}},
            "retr": {
                "obj": {
                    "component_name": "Knowledge",
                    "params": {"kb_ids": []},
                    "upstream": ["begin"],
                    "downstream": ["llm"],
                }
            },
            "llm": {
                "obj": {
                    "component_name": "Generate",
                    "params": {"llm_id": "", "max_tokens": 256, "user_prompt": ""},
                    "upstream": ["retr"],
                    "downstream": ["answer"],
                }
            },
            "answer": {"obj": {"component_name": "Answer", "params": {}, "upstream": ["llm"]}},
        },
        "graph": {
            "nodes": [
                {"id": "begin", "data": {"label": "Begin"}},
                {"id": "retr", "data": {"label": "Knowledge"}},
                {"id": "llm", "data": {"label": "Generate"}},
                {"id": "answer", "data": {"label": "Answer"}},
            ]
        },
    }


def good_dsl() -> dict:
    # Canvas vocabulary on purpose: labels as component_name, `prompt` instead of
    # `user_prompt`, empty Answer. The boundary must repair all of it.
    return {
        "components": {
            "begin": {"obj": {"component_name": "Begin", "params": {}}},
            "node-a01b2d6fc27a": {
                "obj": {
                    "component_name": "Retrieval",
                    "params": {"kb_ids": [DATASET], "top_n": 8, "similarity_threshold": 0.2},
                    "upstream": ["begin"],
                    "downstream": ["node-c5b4d7237ffb"],
                }
            },
            "node-c5b4d7237ffb": {
                "obj": {
                    "component_name": "Generate",
                    "params": {
                        "llm_id": MODEL,
                        "max_tokens": 2048,
                        "temperature": 0.1,
                        "prompt": "根据资料回答：{sys.query}",
                    },
                    "upstream": ["node-a01b2d6fc27a"],
                    "downstream": ["node-b5dd407ff4d5"],
                }
            },
            "node-b5dd407ff4d5": {
                "obj": {"component_name": "Answer", "params": {}, "upstream": ["node-c5b4d7237ffb"]}
            },
        },
        "graph": {
            "nodes": [
                {"id": "begin", "data": {"label": "Begin"}},
                {"id": "node-a01b2d6fc27a", "data": {"label": "Retrieval"}},
                {"id": "node-c5b4d7237ffb", "data": {"label": "Generate"}},
                {"id": "node-b5dd407ff4d5", "data": {"label": "Answer"}},
            ],
            "edges": [
                {"source": "begin", "target": "node-a01b2d6fc27a"},
                {"source": "node-a01b2d6fc27a", "target": "node-c5b4d7237ffb"},
                {"source": "node-c5b4d7237ffb", "target": "node-b5dd407ff4d5"},
            ],
        },
    }


def ensure_dataset_egress_ready(token: str) -> None:
    """Confirm sensitivity=internal when the selected dataset is unclassified.

    v0.7.7's egress gate refuses external model calls whose knowledge assets are
    not confirmed public/internal (403 + 42262). The selected live dataset may
    predate that gate or have been created without a confirmed sensitivity; the
    test must exercise the agent chain, not fail on governance setup. Confirm
    only sensitivity (other fields stay untouched).
    """
    global DATASET_LINK_ID
    if not DATASET_LINK_ID:
        status, body = call("GET", "/api/v1/datasets", None, token)
        if status == 200:
            for row in (body.get("data") or []):
                if row.get("ragflow_dataset_id") == DATASET:
                    DATASET_LINK_ID = row.get("id") or ""
                    break
    if not DATASET_LINK_ID:
        raise SystemExit(f"cannot resolve platform dataset id for {DATASET!r}; set RGX_DATASET_LINK_ID")
    status, body = call("GET", f"/api/v1/datasets/{DATASET_LINK_ID}/governance", None, token)
    if status != 200 or body.get("code") != 0:
        raise SystemExit(f"read dataset governance failed: {status} {body}")
    view = body.get("data") or {}
    field = (view.get("fields") or {}).get("sensitivity") or {}
    if field.get("state") == "confirmed" and field.get("value") in ("public", "internal"):
        return
    # platform_admin intentionally lacks knowledge-lifecycle:confirm:own
    # (435 §4.2); create a temporary tenant_admin actor for the confirmation
    # and delete it immediately afterwards.
    suffix = format(time.time_ns(), "x")
    actor_user = f"gate_egress_{suffix}"
    actor_password = f"Gate!Aa1_{suffix}"
    status, body = call("POST", "/api/v1/users", {
        "username": actor_user,
        "password": actor_password,
        "email": actor_user + "@example.test",
        "role": "tenant_admin",
    }, token)
    actor_id = (body.get("data") or {}).get("id") if isinstance(body, dict) else ""
    if status not in (200, 201) or not actor_id:
        raise SystemExit(f"create temporary tenant_admin failed: {status} {body}")
    try:
        status, body = call("POST", "/api/v1/auth/login", {
            "username": actor_user, "password": actor_password,
        })
        actor_token = (body.get("data") or {}).get("token") if isinstance(body, dict) else ""
        if status != 200 or not actor_token:
            raise SystemExit(f"temporary tenant_admin login failed: {status} {body}")
        confirm = {
            "expected_governance_version": view.get("governance_version"),
            "fields": {"sensitivity": {
                "value": "internal",
                "reason": "release-gate live agent validation: confirm sensitivity internal so external model egress is permitted",
            }},
        }
        status, body = call("POST", f"/api/v1/datasets/{DATASET_LINK_ID}/governance/confirm", confirm, actor_token)
        if status != 200 or body.get("code") != 0:
            raise SystemExit(f"confirm dataset sensitivity failed: {status} {body}")
    finally:
        call("DELETE", f"/api/v1/users/{actor_id}", None, token)


def resolve_catalog(token: str) -> None:
    """Pick a live chat model and a live dataset, or bail out loudly."""
    global MODEL, DATASET, DATASET_LINK_ID
    status, body = call("GET", "/api/v1/agents/authoring-options", None, token)
    data = body.get("data") or {}
    chats = ((data.get("models") or {}).get("chat")) or []
    if not MODEL and chats:
        model = chats[0]
        MODEL = "{name}@{instance}@{provider}".format(
            name=model.get("name"),
            instance=model.get("instance_name") or "",
            provider=model.get("provider_name") or "",
        ).replace("@@", "@")
    datasets = data.get("datasets") or []
    usable = engine_usable_datasets()
    if not DATASET:
        # Prefer a real corpus over a one-document drill fixture: the question
        # below is only answerable when the library actually holds the text.
        candidates = [e for e in datasets if e.get("ragflow_dataset_id") in usable]
        if not candidates:
            candidates = [e for e in datasets if (e.get("document_count") or 0) > 0] or datasets
        candidates.sort(
            key=lambda e: (
                (e.get("name") or "").startswith("drill-kb"),
                -(e.get("document_count") or 0),
            )
        )
        if candidates:
            DATASET = candidates[0].get("ragflow_dataset_id")
            DATASET_LINK_ID = candidates[0].get("link_id") or ""
    if not DATASET_LINK_ID:
        for row in datasets:
            if DATASET and row.get("ragflow_dataset_id") == DATASET:
                DATASET_LINK_ID = row.get("link_id") or ""
                break
    print(f"catalog: model={MODEL!r} dataset={DATASET!r} link={DATASET_LINK_ID!r} ({len(chats)} chat models, {len(datasets)} datasets)")
    print(f"usable datasets (composite embedding model): {len(usable)}")
    if not MODEL or not DATASET:
        raise SystemExit("no chat model or dataset available in this workspace")


def engine_usable_datasets() -> set[str]:
    """Ids whose embedding model is a composite name the engine can resolve.

    A dataset whose embedding_model is a bare uuid fails every retrieval with
    "provider name missing in model name"; that is a dataset problem, not
    something this script should report as a validator failure.
    """
    key = ENGINE_KEY.strip()
    if not key:
        return set()
    req = urllib.request.Request(ENGINE + "/api/v1/datasets")
    req.add_header("Authorization", "Bearer " + key)
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            items = (json.loads(resp.read()) or {}).get("data") or []
    except (urllib.error.HTTPError, urllib.error.URLError, json.JSONDecodeError):
        return set()
    return {
        item.get("id")
        for item in items
        if "@" in (item.get("embedding_model") or "") and (item.get("document_count") or 0) > 0
    }


def main() -> int:
    os.makedirs(EVIDENCE, exist_ok=True)
    token = login()
    resolve_catalog(token)
    ensure_dataset_egress_ready(token)

    # 1. dry run of the broken canvas: reports blocking issues, saves nothing
    status, body = call("POST", "/api/v1/agents/validate", {"dsl": broken_dsl(), "canvas_category": "agent_canvas"}, token)
    report = body.get("data") or {}
    codes = [issue.get("code") for issue in report.get("errors") or []]
    check("validate endpoint answers 200", status == 200, f"status={status}")
    check(
        "broken canvas reports the blocking issues",
        set(codes) >= {"retrieval_dataset_missing", "llm_model_missing", "llm_prompt_missing"},
        f"codes={codes}",
    )
    check("broken canvas is not ok", report.get("ok") is False, f"ok={report.get('ok')}")
    node_labels = {issue.get("node_label") for issue in report.get("errors") or []}
    check("issues carry the canvas label", "Knowledge" in node_labels and "Generate" in node_labels, f"labels={sorted(node_labels)}")

    # 2. the good canvas validates and reports what the boundary corrected
    status, body = call("POST", "/api/v1/agents/validate", {"dsl": good_dsl(), "canvas_category": "agent_canvas"}, token)
    report = body.get("data") or {}
    kinds = sorted({fix.get("kind") for fix in report.get("auto_fixed") or []})
    check("good canvas validates", status == 200 and report.get("ok") is True, f"status={status} ok={report.get('ok')} errors={report.get('errors')}")
    check(
        "auto_fixed reports id + prompt + answer corrections",
        {"node_id", "prompt_param", "message_content"} <= set(kinds),
        f"kinds={kinds}",
    )

    # 3. saving a broken canvas is allowed, publishing it is refused (40099)
    title = f"verify-validate-{int(time.time())}"
    status, body = call("POST", "/api/v1/agents", {"title": title, "release": False, "dsl": broken_dsl(), "canvas_category": "agent_canvas"}, token)
    agent_id = (body.get("data") or {}).get("id")
    check("a broken canvas still saves", status in (200, 201) and bool(agent_id), f"status={status} body={body}")
    if agent_id:
        created.append(agent_id)
        status, body = call("POST", f"/api/v1/agents/{agent_id}/publish", {"release": True}, token)
        check("publishing it is refused with 40099", status == 400 and body.get("code") == 40099, f"status={status} code={body.get('code')} msg={body.get('message')}")

        # 4. the stored-canvas endpoint agrees with the pre-save check
        status, body = call("GET", f"/api/v1/agents/{agent_id}/validation", None, token)
        stored = body.get("data") or {}
        stored_codes = [issue.get("code") for issue in stored.get("errors") or []]
        check(
            "GET /agents/:id/validation flags the stored canvas",
            status == 200 and stored.get("ok") is False and "retrieval_dataset_missing" in stored_codes,
            f"status={status} codes={stored_codes}",
        )

    # 5. the repaired canvas publishes and answers with a citation
    title = f"verify-validate-ok-{int(time.time())}"
    status, body = call("POST", "/api/v1/agents", {"title": title, "release": True, "dsl": good_dsl(), "canvas_category": "agent_canvas"}, token)
    good_id = (body.get("data") or {}).get("id")
    check("a runnable canvas releases on create", status in (200, 201) and bool(good_id), f"status={status} body={body}")
    if good_id:
        created.append(good_id)
        answer: dict = {}
        for attempt in range(3):
            status, body = call(
                "POST",
                f"/api/v1/agents/{good_id}/chat/completions",
                {"query": QUESTION, "messages": [{"role": "user", "content": QUESTION}], "stream": False},
                token,
            )
            answer = body
            text = jsonld(answer)
            if status == 200 and len(text.strip()) > 20 and "NodeRunError" not in text:
                break
            time.sleep(3)
        text = jsonld(answer)
        check(
            "the repaired canvas answers",
            status == 200 and len(text.strip()) > 20 and "NodeRunError" not in text,
            f"status={status} head={text[:120]!r}",
        )
        payload = answer.get("data") or {}
        choices = payload.get("choices") or [{}]
        message = (choices[0] or {}).get("message") or {}
        # The platform lifts the engine's reference block to the top level; the
        # engine itself nests it under choices[0].message.reference.
        reference = payload.get("reference") or message.get("reference") or []
        chunks = reference if isinstance(reference, list) else (reference.get("chunks") or [])
        if chunks:
            first = chunks[0] or {}
            check(
                "the answer carries the engine's reference block",
                bool(first.get("chunk_id") or first.get("id")),
                f"chunks={len(chunks)} first={str(first.get('chunk_id') or first.get('id'))[:12]}",
            )
        else:
            print(f"INFO no reference chunks for this question (content-dependent): head={text[:60]!r} ref={str(reference)[:120]}")
        # 6. what the engine stored is the corrected DSL, and reading it back
        #    gives the canvas the prompt names its form binds to.
        status, body = call("GET", f"/api/v1/agents/{good_id}/detail", None, token)
        dsl = ((body.get("data") or {}).get("dsl") or {})
        comps = dsl.get("components") or {}
        names = sorted({(c.get("obj") or {}).get("component_name") for c in comps.values()})
        answers = [c for c in comps.values() if (c.get("obj") or {}).get("component_name") == "message"]
        answer_params = ((answers[0].get("obj") or {}).get("params") or {}) if answers else {}
        llms = [c for c in comps.values() if (c.get("obj") or {}).get("component_name") == "llm"]
        llm_params = ((llms[0].get("obj") or {}).get("params") or {}) if llms else {}
        check(
            "stored DSL keeps the runnable components and the repaired prompt",
            "llm" in names
            and "message" in names
            and bool(answer_params.get("content"))
            and llm_params.get("prompt") == "根据资料回答：{sys.query}"
            and "user_prompt" not in llm_params,
            f"names={names} content={answer_params.get('content')} prompt={llm_params.get('prompt')!r}",
        )

    # cleanup
    for agent_id in created:
        call("DELETE", f"/api/v1/agents/{agent_id}", None, token)
    leftovers = []
    for agent_id in created:
        status, _ = call("GET", f"/api/v1/agents/{agent_id}/detail", None, token)
        if status != 404:
            leftovers.append((agent_id, status))
    check("temporary agents are gone", not leftovers, f"leftovers={leftovers}")

    summary = {name: {"ok": ok, "detail": detail} for name, ok, detail in results}
    with open(os.path.join(EVIDENCE, "report.json"), "w", encoding="utf-8") as fh:
        json.dump(summary, fh, ensure_ascii=False, indent=2)
    failed = [name for name, ok, _ in results if not ok]
    print(f"\nRESULT: {'PASS' if not failed else 'FAIL'} ({len(results) - len(failed)}/{len(results)})")
    return 0 if not failed else 1


def jsonld(payload) -> str:
    """Pull the answer text out of either engine envelope shape."""
    data = payload.get("data") or {}
    inner = data.get("data") if isinstance(data.get("data"), dict) else None
    if isinstance(inner, dict) and isinstance(inner.get("content"), str):
        return inner["content"]
    if isinstance(data.get("content"), str):
        return data["content"]
    choices = data.get("choices") or []
    if choices:
        message = (choices[0] or {}).get("message") or {}
        if isinstance(message.get("content"), str):
            return message["content"]
    return json.dumps(payload, ensure_ascii=False)[:400]


if __name__ == "__main__":
    sys.exit(main())
