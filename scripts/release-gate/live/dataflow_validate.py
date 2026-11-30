#!/usr/bin/env python3
"""Data-pipeline (dataflow_canvas) validation + picker catalogs, live.

Covers the two product gaps this round fixed on the ingestion canvas:

  1. the authoring-options payload now carries the catalogs a pipeline property
     panel needs (vision models, compilation templates, template groups), so a
     Parser's `vlm.llm_id`, an Extractor's `llm_id` and a Compiler's template id
     can be picked instead of typed;
  2. saving/publishing a canvas runs parameter-level checks that mirror the
     engine's own `NewXxxComponent` / `Validate()` rejections, so a canvas that
     cannot compile is reported as 40099 instead of failing at run time.

Two kinds of assertion live here, and they are not the same kind of thing:

  * **behaviour** — "this canvas is refused with 40099", "these codes come back".
    True or false on any deployment; no declaration needed.
  * **inventory** — "the workspace has zero vision models", "it has at least one
    compilation template". These were written against one drill deployment and
    read as facts about the product. On another deployment they are not wrong,
    they are *unanswerable*, so the cell becomes `unchecked` and names the
    variable that would answer it (`RGX_EXPECT_VISION_MODELS`, ...). `unchecked`
    is its own bucket: it is neither a pass nor a failure, it is a measurement
    that did not happen, and the summary says how many there were.

Environment (none of these is committed — the script holds no host, no secret):

  RGX_BASE      platform base URL, e.g. https://host:port            (required)
  RGX_USER      admin account name                                    (required)
  RGX_PASSWORD  its password                                          (required)
  RGX_VERIFY_BASE / RGX_VERIFY_USER / RGX_VERIFY_PASSWORD  older names, still read

  RGX_EXPECT_VISION_MODELS     expected count of image2text/ocr models (e.g. 0)
  RGX_EXPECT_TEMPLATES_MIN     expected minimum count of compilation templates
  RGX_EXPECT_CHAT_MODELS_MIN   expected minimum count of chat models
  Unset means "this deployment's inventory was not declared": the matching
  cells are reported as unchecked, never as a pass.

Exit codes: 0 all measured cases PASS, 1 a measured case failed,
            2 harness/setup problem (missing env, too few measurements),
            3 stopped mid-run.
"""

from __future__ import annotations

import json
import os
import sys
import time
import urllib.error
import urllib.request


def _env(*names: str) -> str:
    for name in names:
        value = os.environ.get(name, "").strip()
        if value:
            return value
    return ""


BASE = _env("RGX_BASE", "RGX_VERIFY_BASE")
USER = _env("RGX_USER", "RGX_VERIFY_USER")
PASSWORD = _env("RGX_PASSWORD", "RGX_VERIFY_PASSWORD")
STAMP = time.strftime("%Y%m%d-%H%M%S")
OUT = os.environ.get("RGX_VERIFY_OUT") or os.path.join("tmp", f"dataflow-validate-{STAMP}")

# Inventory expectations. Empty string = not declared, which is not the same as zero.
EXPECT_VISION_MODELS = _env("RGX_EXPECT_VISION_MODELS")
EXPECT_TEMPLATES_MIN = _env("RGX_EXPECT_TEMPLATES_MIN")
EXPECT_CHAT_MODELS_MIN = _env("RGX_EXPECT_CHAT_MODELS_MIN")

# Below this many measured cases a run is a setup problem, not a pass: a suite that
# measured nothing must not print 0/0 PASS.
MEASURED_FLOOR = 8

RESULTS: list[tuple[str, str, str]] = []  # (name, kind, detail); kind: pass|fail|unchecked


def record(name: str, ok: bool, detail: str = "") -> None:
    RESULTS.append((name, "pass" if ok else "fail", detail))
    print(("PASS " if ok else "FAIL ") + name + (f" — {detail}" if detail else ""))


def gap(name: str, why: str) -> None:
    """A measurement that did not happen. Not a pass; the summary counts it separately."""
    RESULTS.append((name, "unchecked", why))
    print("UNCHECKED " + name + " — " + why)


def decide_min(actual: int, declared: str, variable: str, label: str) -> tuple[str, str]:
    """Judge an inventory count against a declared minimum. Pure: the control case feeds it.

    Returns (kind, detail) where kind is pass|fail|unchecked. `unchecked` when nothing was
    declared — the count is then a reading about this deployment, not a verdict about the
    product, and calling it a pass is how a suite becomes a claim about one machine.
    """
    if not declared:
        return ("unchecked", f"{label}={actual}; no expectation declared, set {variable} to judge it")
    try:
        minimum = int(declared)
    except ValueError:
        raise SystemExit(f"{variable}={declared!r} is not an integer")
    if actual >= minimum:
        return ("pass", f"{label}={actual} (>= {minimum})")
    return ("fail", f"{label}={actual} (< {minimum}, declared by {variable})")


def decide_exact(actual: int, declared: str, variable: str, label: str) -> tuple[str, str]:
    """Judge an inventory count against a declared exact value (used for "zero vision models")."""
    if not declared:
        return ("unchecked", f"{label}={actual}; no expectation declared, set {variable} to judge it")
    try:
        exact = int(declared)
    except ValueError:
        raise SystemExit(f"{variable}={declared!r} is not an integer")
    if actual == exact:
        return ("pass", f"{label}={actual} (== {exact})")
    return ("fail", f"{label}={actual} (!= {exact}, declared by {variable})")


def apply(name: str, decision: tuple[str, str]) -> None:
    kind, detail = decision
    if kind == "unchecked":
        gap(name, detail)
    else:
        record(name, kind == "pass", detail)


def verdict(results: list[tuple[str, str, str]], floor: int = MEASURED_FLOOR) -> tuple[int, dict]:
    """The readings, and the exit code that goes with them. Pure: the control case feeds it."""
    passed = sum(1 for _, kind, _ in results if kind == "pass")
    failed = sum(1 for _, kind, _ in results if kind == "fail")
    unchecked = sum(1 for _, kind, _ in results if kind == "unchecked")
    measured = passed + failed
    summary = {
        "passed": passed,
        "failed": failed,
        "unchecked": unchecked,
        "measured": measured,
        "floor": floor,
        "unchecked_names": [n for n, kind, _ in results if kind == "unchecked"],
    }
    if measured < floor:
        return 2, summary  # zero (or almost zero) measurement is not a pass
    return (1 if failed else 0), summary


def http(method: str, path: str, body=None, token: str | None = None, timeout: int = 120):
    url = BASE + "/api/v1" + path
    data = None if body is None else json.dumps(body).encode("utf-8")
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, json.loads(resp.read().decode("utf-8") or "{}")
    except urllib.error.HTTPError as err:  # 4xx carries the structured envelope
        raw = err.read().decode("utf-8") or "{}"
        try:
            return err.code, json.loads(raw)
        except json.JSONDecodeError:
            return err.code, {"raw": raw}


def require_env() -> None:
    missing = [
        name
        for name, value in (
            ("RGX_BASE", BASE),
            ("RGX_USER", USER),
            ("RGX_PASSWORD", PASSWORD),
        )
        if not value
    ]
    if missing:
        print(
            "dataflow_validate: missing "
            + ", ".join(missing)
            + " — this suite holds no host and no credential, so a run without them is a "
            "setup problem (exit 2), not a verdict",
            file=sys.stderr,
        )
        raise SystemExit(2)


def login() -> str:
    status, payload = http("POST", "/auth/login", {"username": USER, "password": PASSWORD})
    if status != 200:
        print(f"login failed: {status} {payload}")
        sys.exit(2)
    return payload["data"]["token"]


def node(node_id, component, params, downstream=(), upstream=()):
    obj = {"component_name": component, "params": params}
    entry = {"obj": obj}
    if downstream:
        entry["downstream"] = list(downstream)
        obj["downstream"] = list(downstream)
    if upstream:
        entry["upstream"] = list(upstream)
        obj["upstream"] = list(upstream)
    return node_id, entry


def pipeline_dsl(nodes):
    components, graph_nodes, edges = {}, [], []
    for node_id, entry in nodes:
        components[node_id] = entry
        label = entry["obj"]["component_name"]
        graph_nodes.append({"id": node_id, "data": {"label": label}})
        for down in entry["obj"].get("downstream", []):
            edges.append({"source": node_id, "target": down})
    return {"components": components, "graph": {"nodes": graph_nodes, "edges": edges}}


def runnable_pipeline(extra_compiler_params=None):
    return pipeline_dsl([
        node("file", "File", {}, downstream=["parser"]),
        node(
            "parser",
            "Parser",
            {
                "pdf": {"parse_method": "deepdoc", "output_format": "json"},
                "image": {"ocr_enabled": True},
                "enable_vision_enhancement": False,
                "vlm": {"llm_id": ""},
            },
            upstream=["file"],
            downstream=["chunk"],
        ),
        node(
            "chunk",
            "TokenChunker",
            {"delimiter_mode": "delimiter", "chunk_token_size": 512, "overlapped_percent": 0,
             "delimiters": ["\n"]},
            upstream=["parser"],
            downstream=["extract"],
        ),
        node(
            "extract",
            "Extractor",
            {"llm_id": "", "keywords": {"enabled": False, "top_n": 3}},
            upstream=["chunk"],
            downstream=["compile"],
        ),
        node("compile", "Compiler", extra_compiler_params or {"compilation_template_id": ""},
             upstream=["extract"], downstream=["index"]),
        node(
            "index",
            "Tokenizer",
            {"search_method": ["embedding", "full_text"], "fields": "text", "filename_embd_weight": 0.1},
            upstream=["compile"],
        ),
    ])


def broken_pipeline():
    """One node per engine rejection the validator is supposed to mirror."""
    return pipeline_dsl([
        node("file", "File", {}, downstream=["parser"]),
        node(
            "parser",
            "Parser",
            {
                "pdf": {"parse_method": ""},                      # parser_pdf_method_missing
                "image": {"ocr_enabled": False},                  # parser_image_no_text_source
                "vlm": {"llm_id": "no-such-vision-model@P"},      # parser_vision_model_unknown
            },
            upstream=["file"],
            downstream=["chunk"],
        ),
        node(
            "chunk",
            "TokenChunker",
            {
                "delimiter_mode": "one",        # chunker_delimiter_mode
                "chunk_token_size": 0,          # chunker_token_size
                "overlapped_percent": 95,       # chunker_overlap_percent
                "delimiters": ["\n", ""],       # chunker_delimiter_empty
            },
            upstream=["parser"],
            downstream=["extract"],
        ),
        node(
            "extract",
            "Extractor",
            {"llm_id": "no-such-model@none@none", "keywords": {"enabled": True, "top_n": 0}},
            upstream=["chunk"],
            downstream=["index"],
        ),
        node("index", "Tokenizer", {}, upstream=["extract"]),     # tokenizer_search_method_missing
    ])


def codes(report):
    return [issue.get("code") for issue in report.get("errors", [])]


def unchecked_sections(report):
    """Sections the server could not check (catalog unavailable) — plain strings."""
    out = report.get("unchecked") or []
    return [u if isinstance(u, str) else (u or {}).get("section", "") for u in out]


def main() -> int:
    require_env()
    os.makedirs(OUT, exist_ok=True)
    token = login()
    created: list[str] = []

    # ── 1. authoring-options carries the pipeline catalogs ────────────────
    status, payload = http("GET", "/agents/authoring-options", token=token)
    options = (payload.get("data") or {}) if status == 200 else {}
    json.dump(payload, open(os.path.join(OUT, "authoring-options.json"), "w", encoding="utf-8"),
              ensure_ascii=False, indent=2)
    record("authoring-options: 200", status == 200, f"status={status}")
    record(
        "authoring-options: vision_models present (array)",
        isinstance(options.get("vision_models"), list),
        f"n={len(options.get('vision_models') or [])}",
    )
    record(
        "authoring-options: compilation_templates present (array)",
        isinstance(options.get("compilation_templates"), list),
        f"n={len(options.get('compilation_templates') or [])}",
    )
    record(
        "authoring-options: compilation_template_groups present (array)",
        isinstance(options.get("compilation_template_groups"), list),
        f"n={len(options.get('compilation_template_groups') or [])}",
    )
    templates = options.get("compilation_templates") or []
    vision_models = options.get("vision_models") or []
    chat_models = (options.get("models") or {}).get("chat") or []
    # Inventory: judged only against a declared expectation, otherwise reported as a gap.
    apply(
        "authoring-options: compilation templates are enough to bind one",
        decide_min(len(templates), EXPECT_TEMPLATES_MIN, "RGX_EXPECT_TEMPLATES_MIN", "templates"),
    )
    apply(
        "authoring-options: chat models are enough for the Extractor",
        decide_min(len(chat_models), EXPECT_CHAT_MODELS_MIN, "RGX_EXPECT_CHAT_MODELS_MIN", "chat_models"),
    )
    apply(
        "authoring-options: vision model inventory matches the declaration",
        decide_exact(len(vision_models), EXPECT_VISION_MODELS, "RGX_EXPECT_VISION_MODELS", "vision_models"),
    )
    # Behaviour: the payload's shape is a contract, whatever the deployment holds.
    record(
        "authoring-options: templates carry id+name",
        all(t.get("id") and t.get("name") for t in templates) if templates else False,
        f"sample={templates[0] if templates else None}",
    )

    # ── 2. a broken pipeline is reported with parameter-level codes ───────
    status, payload = http(
        "POST", "/agents/validate",
        {"dsl": broken_pipeline(), "canvas_category": "dataflow_canvas"}, token=token,
    )
    report = payload.get("data") or {}
    json.dump(payload, open(os.path.join(OUT, "validate-broken.json"), "w", encoding="utf-8"),
              ensure_ascii=False, indent=2)
    record("validate(broken): 200", status == 200, f"status={status}")
    record("validate(broken): not ok", report.get("ok") is False, f"ok={report.get('ok')}")
    got = codes(report)
    for code in [
        "parser_pdf_method_missing",
        "parser_image_no_text_source",
        "chunker_delimiter_mode",
        "chunker_token_size",
        "chunker_overlap_percent",
        "chunker_delimiter_empty",
        "extractor_toggle_top_n",
        "tokenizer_search_method_missing",
    ]:
        record(f"validate(broken): {code}", code in got, f"got={got}")
    # Catalogue-gated rules only fire when the engine actually answered. "The catalog was
    # unavailable" is a measurement that did not happen — record it as one instead of
    # printing PASS next to the word `unchecked`.
    unchecked = unchecked_sections(report)
    if "vision_models" in unchecked:
        gap(
            "validate(broken): parser_vision_model_unknown",
            "the engine reported section vision_models as unchecked (no catalog to look the id up in)",
        )
    else:
        record("validate(broken): parser_vision_model_unknown",
               "parser_vision_model_unknown" in got, f"got={got}")

    # ── 3. a runnable pipeline validates clean ────────────────────────────
    template_id = (templates[0].get("id") if templates else "") or ""
    if template_id:
        record("authoring-options: a template id to bind", True, template_id)
    else:
        gap(
            "authoring-options: a template id to bind",
            "this deployment offers no compilation template; the cases below that bind one "
            "cannot run (declare RGX_EXPECT_TEMPLATES_MIN only to assert the count, not to invent one)",
        )
    if template_id:
        status, payload = http(
            "POST", "/agents/validate",
            {"dsl": runnable_pipeline({"compilation_template_id": template_id}),
             "canvas_category": "dataflow_canvas"}, token=token,
        )
        good = payload.get("data") or {}
        json.dump(payload, open(os.path.join(OUT, "validate-good.json"), "w", encoding="utf-8"),
                  ensure_ascii=False, indent=2)
        record("validate(good): ok", status == 200 and good.get("ok") is True,
               f"status={status} ok={good.get('ok')} errors={codes(good)}")
        record("validate(good): no errors", not good.get("errors"), f"errors={codes(good)}")
    else:
        gap("validate(good): ok", "no compilation template on this deployment to bind (see above)")
        gap("validate(good): no errors", "no compilation template on this deployment to bind (see above)")

    # ── 3b. the catalogued vision model is usable, not merely listed ──────
    # "A dropdown lists a model" and "validate accepts that model id" are two different
    # claims; the second is the one a user acts on. It can only be measured when the
    # deployment actually holds an image2text/ocr model — without one this is a cell that
    # was never measured, never a pass.
    vision_ids = [m.get("model_id") for m in vision_models if m.get("model_id")]
    if not vision_ids or not template_id:
        gap(
            "validate(vision): the catalogued vision model is accepted",
            "no image2text/ocr model" if not vision_ids else "no compilation template to bind",
        )
    else:
        vision_body = runnable_pipeline({"compilation_template_id": template_id})
        # The params live one level below obj: components[id].obj.params. Binding them at
        # obj level left the node without a vlm at all — the first version of this cell
        # printed PASS because there was nothing to look up, and the control mutant (M7)
        # is what caught it.
        vision_params = vision_body["components"]["parser"]["obj"]["params"]
        vision_params["enable_vision_enhancement"] = True
        vision_params["vlm"] = {"llm_id": vision_ids[0]}
        status, payload = http(
            "POST", "/agents/validate",
            {"dsl": vision_body, "canvas_category": "dataflow_canvas"}, token=token,
        )
        vis = payload.get("data") or {}
        json.dump(payload, open(os.path.join(OUT, "validate-vision.json"), "w", encoding="utf-8"),
                  ensure_ascii=False, indent=2)
        record("validate(vision): the catalogued vision model is accepted",
               status == 200 and vis.get("ok") is True,
               f"llm_id={vision_params['vlm']['llm_id']} status={status} "
               f"ok={vis.get('ok')} errors={codes(vis)}")

    # ── 4. the publish gate refuses the broken canvas with 40099 ──────────
    title = f"df-verify-broken-{STAMP}"
    status, payload = http(
        "POST", "/agents",
        {"title": title, "dsl": broken_pipeline(), "release": False,
         "canvas_category": "dataflow_canvas"}, token=token,
    )
    record("create(broken): plain save allowed", status in (200, 201), f"status={status}")
    agent_id = ((payload.get("data") or {}) if isinstance(payload, dict) else {}).get("id")
    if agent_id:
        created.append(agent_id)
    if not agent_id:
        record("create(broken): id returned", False, f"payload={payload}")
        return finish(created, token)

    status, payload = http("POST", f"/agents/{agent_id}/publish", {"release": True}, token=token)
    json.dump(payload, open(os.path.join(OUT, "publish-broken.json"), "w", encoding="utf-8"),
              ensure_ascii=False, indent=2)
    code = (payload.get("code") if isinstance(payload, dict) else None)
    message = (payload.get("message") if isinstance(payload, dict) else "") or ""
    record("publish(broken): refused with 40099", status == 400 and code == 40099,
           f"status={status} code={code}")
    record("publish(broken): message names a blocking issue",
           bool(message.strip()), message[:120])

    # ── 5. a runnable canvas publishes ────────────────────────────────────
    if not template_id:
        gap("create(good): 200 with release=true",
            "no compilation template on this deployment to bind (see above)")
        return finish(created, token)
    status, payload = http(
        "POST", "/agents",
        {"title": f"df-verify-good-{STAMP}",
         "dsl": runnable_pipeline({"compilation_template_id": template_id}),
         "release": True, "canvas_category": "dataflow_canvas"}, token=token,
    )
    good_id = ((payload.get("data") or {}) if isinstance(payload, dict) else {}).get("id")
    if good_id:
        created.append(good_id)
    record("create(good): 200 with release=true", status in (200, 201) and bool(good_id),
           f"status={status} id={good_id} message={payload.get('message') if isinstance(payload, dict) else ''}")

    if good_id:
        status, payload = http("GET", f"/agents/{good_id}/validation", token=token)
        stored = payload.get("data") or {}
        record("validation(good, stored): ok", status == 200 and stored.get("ok") is True,
               f"status={status} ok={stored.get('ok')} errors={codes(stored)}")

    # ── 6. Compiler with no template / with a dangling template id ────────
    status, payload = http(
        "POST", "/agents/validate",
        {"dsl": runnable_pipeline({"compilation_template_id": "",
                                   "compilation_template_group_id": ""}),
         "canvas_category": "dataflow_canvas"}, token=token,
    )
    no_template = payload.get("data") or {}
    record("validate(compiler without template): compiler_template_missing",
           "compiler_template_missing" in codes(no_template), f"got={codes(no_template)}")

    # ── 7. an unknown template id is reported once the catalog answered ───
    status, payload = http(
        "POST", "/agents/validate",
        {"dsl": runnable_pipeline({"compilation_template_id": "removed-template"}),
         "canvas_category": "dataflow_canvas"}, token=token,
    )
    unknown = payload.get("data") or {}
    unchecked = unchecked_sections(unknown)
    if "compilation_templates" in unchecked:
        gap(
            "validate(unknown template): compiler_template_unknown",
            "the engine reported section compilation_templates as unchecked (no catalog to look the id up in)",
        )
    else:
        record("validate(unknown template): compiler_template_unknown",
               "compiler_template_unknown" in codes(unknown), f"got={codes(unknown)}")

    return finish(created, token)


def finish(created: list[str], token: str) -> int:
    for agent_id in created:
        status, _ = http("DELETE", f"/agents/{agent_id}", token=token)
        print(f"cleanup agent {agent_id}: {status}")
    code, summary = verdict(RESULTS)
    summary.update({
        "base": BASE,
        "stamp": STAMP,
        "expect": {
            "vision_models": EXPECT_VISION_MODELS or "(undeclared)",
            "templates_min": EXPECT_TEMPLATES_MIN or "(undeclared)",
            "chat_models_min": EXPECT_CHAT_MODELS_MIN or "(undeclared)",
        },
        "results": [{"name": n, "kind": kind, "detail": d} for n, kind, d in RESULTS],
    })
    json.dump(summary, open(os.path.join(OUT, "summary.json"), "w", encoding="utf-8"),
              ensure_ascii=False, indent=2)
    # Say the readings out loud, including the gap: "12/12 PASS" over a run where three
    # cells were never measured is the failure mode this bucket exists to prevent.
    print(
        f"\n{summary['passed']}/{summary['measured']} measured PASS "
        f"({summary['unchecked']} unchecked, floor {summary['floor']}) — evidence in {OUT}"
    )
    if summary["unchecked"]:
        print("  unchecked: " + "; ".join(summary["unchecked_names"]))
    for name, kind, detail in RESULTS:
        if kind == "fail":
            print(f"  failed: {name} — {detail}")
    if code == 2:
        print(f"  measured {summary['measured']} case(s), below the floor of {summary['floor']}: "
              f"this run did not measure enough to be called a pass")
    return code


def selftest() -> int:
    """Control experiment: the judgement, fed the states this deployment cannot produce."""
    failures: list[str] = []
    cases = 0

    def expect(label: str, got, want) -> None:
        nonlocal cases
        cases += 1
        if got != want:
            failures.append(f"{label}: got {got!r}, want {want!r}")

    # An undeclared inventory is unchecked, never a pass — including "zero vision models",
    # which is exactly the assertion that made this suite a claim about one deployment.
    expect("zero vision models, undeclared", decide_exact(0, "", "RGX_EXPECT_VISION_MODELS", "vision_models")[0], "unchecked")
    expect("zero vision models, declared 0", decide_exact(0, "0", "RGX_EXPECT_VISION_MODELS", "vision_models"), ("pass", "vision_models=0 (== 0)"))
    expect("one vision model, declared 0", decide_exact(1, "0", "RGX_EXPECT_VISION_MODELS", "vision_models")[0], "fail")
    expect("no templates, undeclared", decide_min(0, "", "RGX_EXPECT_TEMPLATES_MIN", "templates")[0], "unchecked")
    expect("no templates, declared 1", decide_min(0, "1", "RGX_EXPECT_TEMPLATES_MIN", "templates")[0], "fail")
    expect("two templates, declared 1", decide_min(2, "1", "RGX_EXPECT_TEMPLATES_MIN", "templates")[0], "pass")

    # The bucket arithmetic: unchecked neither inflates `measured` nor hides a failure.
    code, summary = verdict([("a", "pass", ""), ("b", "unchecked", ""), ("c", "unchecked", "")])
    expect("two unchecked do not make a pass", (code, summary["measured"], summary["unchecked"]), (2, 1, 2))
    code, summary = verdict([("a", "pass", "")] * 7 + [("b", "fail", "")] + [("g", "unchecked", "")] * 8)
    expect("a failure survives a pile of gaps", (code, summary["measured"], summary["failed"]), (1, 8, 1))
    code, summary = verdict([("a", "pass", "")] * 8 + [("g", "unchecked", "")] * 4)
    expect("enough measurements, gaps reported", (code, summary["passed"], summary["unchecked"]), (0, 8, 4))

    for line in failures:
        print("SELFTEST FAIL " + line)
    print(f"dataflow_validate selftest: {cases - len(failures)}/{cases} cases")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(selftest() if "--selftest" in sys.argv[1:] else main())
