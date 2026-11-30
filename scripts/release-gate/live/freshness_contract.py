#!/usr/bin/env python3
"""Freshness (P0a) API contract, live — doc/306 §9, doc/330/331, doc/339 §A5.

Why this suite exists
---------------------
On 2026-11-30 the four P0a endpoints had been merged, unit-tested and green on the
workstation, and were **404 on the 151 deployment** — the binary there predated the
batch. Nothing in the live tier noticed, because the live tier measures pipelines and
UI flows, not "does this declared API exist". A route can be absent and every suite
still pass (the same shape as doc/337: deployment inventory is not a declaration,
and doc/338: live ≠ error-free).

This suite is the declaration. Profile `always` in `scripts/release-gate/suites.tsv`
⇒ required: absent route = FAIL, never `unchecked`, never a skip. It needs no
inventory variable for that reason — "the endpoint exists" is a behaviour of the
build, not a fact about one machine.

What it checks (contract, not prose)
------------------------------------
  routes      4 endpoints answer 200 on a real fixture (not `<id>` placeholders)
  shape       the three dimensions arrive as three separate objects, each with its
              own closed state set + own coverage; no merged freshness field
  semantics   `unknown` never counted as healthy; coverage derived per dimension
              from that dimension's observed/total; unavailable stages are named AND
              their timestamps are null (a stage cannot be both named and filled)
  agreement   sources list total == summary total; dimension filters filter only
              their own dimension; `actions` ⊆ backend whitelist
  access      no bearer token → 401 with the platform's error code
  errors      unknown dataset → 404 carrying an application code (the router's
              generic "not found" body is a different, indistinguishable-looking
              thing, and it is how a deleted route hides)

Lifecycle facts worth knowing before you read a FAIL
----------------------------------------------------
* Sync Health reads `connector` rows. A dataset fed by uploads only has no pipeline,
  so every source is `sync_health.state == unknown` and its coverage is 0 % — that is
  the honest answer, not a bug. Publication can be 100 % observed next to it, which is
  exactly why the three dimensions must not be merged into one score.
* `policy.configured` is false by construction in P0a (no policy storage yet, doc/306
  §11.5 is P1a). The suite asserts the shape, not the value, so P1a does not trip it.

Environment (none of it is committed; this file holds no host and no secret):

  RGX_BASE      platform base URL                       (required)
  RGX_USER      account with `read` on freshness         (required)
  RGX_PASSWORD  its password                            (required)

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

# Contract version of the payload shapes this suite asserts. Bump it in the same change
# as any intentional shape change, so the gate report says which contract was measured
# instead of "freshness passed" forever.
CONTRACT = "freshness.v1"

SYNC_STATES = {"healthy", "delayed", "failed", "unknown"}
PUBLICATION_STATES = {"up_to_date", "pending", "blocked", "failed", "unknown"}
VALIDITY_STATES = {"valid", "review_due", "expired", "unknown"}
STATE_SETS = {
    "sync_health": SYNC_STATES,
    "publication": PUBLICATION_STATES,
    "validity": VALIDITY_STATES,
}
# A field that would collapse the three dimensions into one verdict. Any of these
# appearing means someone re-introduced the thing doc/319 §R-01/R-02 is about.
COLLAPSED_FIELDS = {"freshness_state", "freshness", "freshness_score", "overall_state",
                    "overall", "health", "health_state", "score", "stale"}
# `actions` may only name entry points a route serves (doc/339 §4 N-04: `rescan_dataset`
# was advertised for a release with no route behind it). The Go side proves each action maps
# to a registered route; this suite proves the host does not ship a wider list than that.
ACTION_WHITELIST = {"view_status"}

# Below this many measured cases the run is a setup problem, not a pass: a suite that
# measured nothing must not print 0/0 PASS.
MEASURED_FLOOR = 14

# The deployment's own text comes back in reasons and stage names; a Windows console
# defaults to GBK and then a single "↔" kills the run *after* the checks passed. Fix the
# stream, not the message: mangling evidence to fit a terminal is how readings get lost.
for _stream in (sys.stdout, sys.stderr):
    try:
        _stream.reconfigure(encoding="utf-8", errors="replace")
    except (AttributeError, ValueError):
        pass

RESULTS: list[tuple[str, str, str]] = []  # (name, kind, detail); kind: pass|fail|unchecked


def record(name: str, ok: bool, detail: str = "") -> None:
    RESULTS.append((name, "pass" if ok else "fail", detail))
    print(("PASS " if ok else "FAIL ") + name + (f" — {detail}" if detail else ""))


def gap(name: str, why: str) -> None:
    """A measurement that did not happen. Not a pass; the summary counts it separately."""
    RESULTS.append((name, "unchecked", why))
    print("UNCHECKED " + name + " — " + why)


# ── pure validators (the control cases feed these directly) ──────────────────────

def collapsed_fields(obj, path: str = "") -> list[str]:
    """Every path whose key is a collapsed-freshness name. Recursive: nesting hides nothing."""
    hits: list[str] = []
    if isinstance(obj, dict):
        for key, value in obj.items():
            here = f"{path}.{key}" if path else key
            if key in COLLAPSED_FIELDS:
                hits.append(here)
            hits.extend(collapsed_fields(value, here))
    elif isinstance(obj, list):
        for i, value in enumerate(obj):
            hits.extend(collapsed_fields(value, f"{path}[{i}]"))
    return hits


def dimension_problems(group: dict, name: str) -> list[str]:
    """One dimension's counters: closed state set, counters add up, coverage derived."""
    problems: list[str] = []
    if not isinstance(group, dict):
        return [f"{name}: not an object"]
    states = STATE_SETS[name]
    unknown = group.get("total", None)
    if unknown is None:
        problems.append(f"{name}: no total")
    for missing in ("total", "observed", "coverage_pct", "unknown"):
        if missing not in group:
            problems.append(f"{name}: missing {missing}")
    present = {k for k in group if k not in {"total", "observed", "coverage_pct"}}
    extra = present - states
    if extra:
        problems.append(f"{name}: undeclared state(s) {sorted(extra)}")
    # Every declared state must be present: a dimension that drops a state silently
    # makes "unknown vs failed" unanswerable for the UI.
    absent = states - present
    if absent:
        problems.append(f"{name}: missing declared state(s) {sorted(absent)}")
    total = group.get("total") or 0
    counted = sum(group.get(s, 0) or 0 for s in states)
    if counted != total:
        problems.append(f"{name}: states sum {counted} != total {total}")
    observed = group.get("observed")
    unknown_count = group.get("unknown") or 0
    if isinstance(observed, int) and observed != total - unknown_count:
        problems.append(
            f"{name}: observed {observed} != total-unknown {total - unknown_count} "
            "(unknown treated as observed?)")
    cov = group.get("coverage_pct")
    want = 0 if not total else round((total - unknown_count) * 100 / total)
    if isinstance(cov, int) and cov != want:
        problems.append(f"{name}: coverage_pct {cov} != {want} (derived per dimension)")
    return problems


def summary_problems(summary: dict) -> list[str]:
    """The shared shape of `summary` in the overview and in one dataset's freshness."""
    if not isinstance(summary, dict):
        return ["summary: not an object"]
    problems: list[str] = []
    for name in STATE_SETS:
        if name not in summary:
            problems.append(f"summary: missing dimension {name}")
            continue
        problems.extend(dimension_problems(summary[name], name))
    return problems


def state_block_problems(item: dict) -> list[str]:
    """The three per-document states: each present, closed-set, and carrying its reason.

    A state without a reason is what makes an operator ask "why does it say failed?" —
    doc/331 keeps the reason next to the state so the UI never has to infer one.
    """
    problems: list[str] = []
    for name, states in (("sync_health", SYNC_STATES),
                         ("publication_freshness", PUBLICATION_STATES),
                         ("content_validity", VALIDITY_STATES)):
        block = item.get(name)
        if not isinstance(block, dict):
            problems.append(f"item: missing {name}")
            continue
        state = block.get("state")
        if state not in states:
            problems.append(f"item: {name}.state={state!r} outside {sorted(states)}")
        if "reason" not in block:
            problems.append(f"item: {name} carries no reason")
    return problems


def item_problems(item: dict) -> list[str]:
    """One source row: the three states, plus actions that the backend can actually serve."""
    problems = state_block_problems(item)
    actions = item.get("actions")
    if not isinstance(actions, list):
        problems.append("item: actions is not a list")
    else:
        unknown = set(actions) - ACTION_WHITELIST
        if unknown:
            problems.append(f"item: actions advertise unbuildable {sorted(unknown)}")
    return problems


def dataset_problems(payload: dict) -> list[str]:
    problems = summary_problems(payload.get("summary") or {})
    policy = payload.get("policy")
    if not isinstance(policy, dict):
        problems.append("policy: missing")
    else:
        if not isinstance(policy.get("configured"), bool):
            problems.append("policy.configured is not a boolean")
        if not policy.get("basis"):
            problems.append("policy.basis is empty (an unconfigured policy must say why)")
    stages = payload.get("unavailable_stages")
    if not isinstance(stages, list):
        problems.append("unavailable_stages: not a list")
    return problems


def stage_honesty_problems(payload: dict) -> list[str]:
    """A stage named unavailable must not also carry a timestamp in the timelines.

    This is the difference between "we cannot measure indexing" and "indexing happened
    at T" — the first is a named gap the UI can show, the second is a claim.
    """
    # Each entry is "stage: why it is unavailable" (doc/331), so the stage name is the
    # part before the first colon. Judging the whole string would silently never match —
    # a vacuous check that reads green.
    stages = [str(entry).split(":", 1)[0].strip() for entry in (payload.get("unavailable_stages") or [])]
    stamp_for = {"source_updated_at": "source_updated_at", "indexed_at": "indexed_at"}
    problems: list[str] = []
    for row in list(payload.get("needs_attention") or []):
        timeline = row.get("timeline") or {}
        for stage in stages:
            key = stamp_for.get(stage)
            if key and timeline.get(key):
                problems.append(f"{stage} named unavailable but {row.get('name')} has {key}")
    return problems


def stage_names(payload: dict) -> list[str]:
    return [str(e).split(":", 1)[0].strip() for e in (payload.get("unavailable_stages") or [])]


# ── transport ────────────────────────────────────────────────────────────────────

def _env(*names: str) -> str:
    for name in names:
        value = os.environ.get(name, "").strip()
        if value:
            return value
    return ""


# `release-gate.sh` hands suites RGX_VERIFY_* (it re-exports RGX_* under the older names),
# while a hand-run reads RGX_*. Accept both, or the same suite measures nothing depending on
# who started it — the shape doc/338 hit when a suite "passed" because an env var was absent.
BASE = _env("RGX_BASE", "RGX_VERIFY_BASE").rstrip("/")
USER = _env("RGX_USER", "RGX_VERIFY_USER")
PASSWORD = _env("RGX_PASSWORD", "RGX_VERIFY_PASSWORD")
STAMP = time.strftime("%Y%m%d-%H%M%S")
OUT = os.environ.get("EVIDENCE_DIR") or os.environ.get("RGX_VERIFY_OUT") or os.path.join(
    "tmp", f"freshness-contract-{STAMP}")


def http(method: str, path: str, token: str | None = None, timeout: int = 30):
    """(status, body). Body is the parsed envelope when it parses, raw text otherwise."""
    req = urllib.request.Request(BASE + path, method=method)
    req.add_header("Accept", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", "replace")
            status = resp.status
    except urllib.error.HTTPError as err:
        raw = err.read().decode("utf-8", "replace")
        status = err.code
    except Exception as err:  # noqa: BLE001 — a dead deployment is a FAIL, not a traceback
        return 0, {"_transport_error": str(err)}
    try:
        return status, json.loads(raw)
    except ValueError:
        return status, {"_raw": raw[:400]}


def login() -> str:
    req = urllib.request.Request(BASE + "/api/v1/auth/login", method="POST",
                                 data=json.dumps({"username": USER, "password": PASSWORD}).encode())
    req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            body = json.loads(resp.read().decode("utf-8", "replace"))
    except urllib.error.HTTPError as err:
        sys.exit(f"freshness-contract: login failed: HTTP {err.code} {err.read()[:200]!r}")
    token = ((body.get("data") or {}).get("token")) or ""
    if not token:
        sys.exit(f"freshness-contract: login returned no token: {str(body)[:200]}")
    return token


def app_error(body) -> tuple[int | None, str]:
    """(code, message) from the platform envelope, tolerating the router's plain 404."""
    if not isinstance(body, dict):
        return None, ""
    return body.get("code"), (body.get("message") or body.get("error") or "")


# ── the run ──────────────────────────────────────────────────────────────────────

def main() -> int:
    if not (BASE and USER and PASSWORD):
        sys.exit("freshness-contract: RGX_BASE / RGX_USER / RGX_PASSWORD are required")
    os.makedirs(OUT, exist_ok=True)
    token = login()
    print(f"contract={CONTRACT} base={BASE}")

    # 1. overview
    status, body = http("GET", "/api/v1/knowledge-freshness/overview", token)
    record("overview.route", status == 200 and isinstance(body.get("data"), dict),
           f"HTTP {status}")
    overview = (body.get("data") or {}) if isinstance(body, dict) else {}
    totals = overview.get("totals") or {}
    problems = summary_problems(totals)
    record("overview.three-dimensions", not problems, "; ".join(problems[:4]) or
           "sync_health/publication/validity each carry their own states and coverage")
    hits = collapsed_fields(overview)
    record("overview.no-collapsed-field", not hits,
           "; ".join(hits[:4]) or "no merged freshness field")
    record("overview.datasets-listed", isinstance(overview.get("datasets"), list),
           f"datasets={len(overview.get('datasets') or [])}")

    # Fixture: the dataset with the most sources. A route asserted on a made-up id only
    # proves the router answers; it does not prove the evaluator ran over rows.
    datasets = [d for d in (overview.get("datasets") or []) if d.get("dataset_id")]
    datasets.sort(key=lambda d: d.get("total_sources") or 0, reverse=True)
    fixture = datasets[0] if datasets else None
    if fixture is None:
        gap("dataset.fixture", "the deployment lists no dataset: normal data path not measured")
        fixture_id = "freshness-contract-no-such-dataset"
    else:
        fixture_id = fixture["dataset_id"]
        record("dataset.fixture-has-rows", (fixture.get("total_sources") or 0) > 0,
               f"{fixture.get('name')} total_sources={fixture.get('total_sources')}")
        # The overview row and the detail endpoint must agree; two code paths, one truth.
        status, body = http("GET", f"/api/v1/datasets/{fixture_id}/freshness", token)
        record("dataset.route", status == 200 and isinstance(body.get("data"), dict),
               f"HTTP {status} id={fixture_id}")
        detail = (body.get("data") or {}) if isinstance(body, dict) else {}
        problems = dataset_problems(detail)
        record("dataset.three-dimensions", not problems, "; ".join(problems[:4]) or
               "three dimensions, own counters, policy shape, named stages")
        hits = collapsed_fields(detail)
        record("dataset.no-collapsed-field", not hits, "; ".join(hits[:4]) or "no merged field")
        problems = stage_honesty_problems(detail)
        record("dataset.stages-honest", not problems, "; ".join(problems[:3]) or
               f"{len(stage_names(detail))} stage(s) named unavailable: {stage_names(detail)}")
        agree = (detail.get("summary") or {}).get("total_sources") == fixture.get("total_sources")
        record("dataset.agrees-with-overview", agree,
               f"detail={((detail.get('summary') or {}).get('total_sources'))} "
               f"overview={fixture.get('total_sources')}")

        # 3. sources list + filters
        status, body = http("GET", f"/api/v1/datasets/{fixture_id}/freshness/sources?page=1&page_size=5",
                            token)
        record("sources.route", status == 200 and isinstance(body.get("data"), dict), f"HTTP {status}")
        page = (body.get("data") or {}) if isinstance(body, dict) else {}
        items = page.get("items") or []
        record("sources.rows-shape", bool(items) and not any(item_problems(i) for i in items),
               "; ".join(item_problems(items[0])[:3]) if items else "no rows returned")
        record("sources.actions-whitelisted",
               all(set(i.get("actions") or []) <= ACTION_WHITELIST for i in items),
               f"whitelist={sorted(ACTION_WHITELIST)}")
        record("sources.total-agrees-with-summary",
               page.get("total") == (detail.get("summary") or {}).get("total_sources"),
               f"list total={page.get('total')} summary={((detail.get('summary') or {}).get('total_sources'))}")

        # A dimension filter must filter that dimension only. Asking for `failed` when the
        # dimension holds zero failed rows would pass whether the filter works or always
        # returns nothing, so each dimension is queried for the state it actually has most
        # of, and the count is checked against the summary's own counter.
        counters = detail.get("summary") or {}
        for dimension, key in (("publication", "publication"), ("sync_health", "sync_health")):
            group = counters.get(key) or {}
            wanted = max(((state, count) for state, count in group.items()
                          if state not in {"total", "observed", "coverage_pct"} and isinstance(count, int)),
                         key=lambda kv: kv[1], default=("failed", 0))
            state, expected = wanted
            status, body = http("GET", f"/api/v1/datasets/{fixture_id}/freshness/sources"
                                       f"?page=1&page_size=50&{dimension}={state}", token)
            filtered = ((body.get("data") or {}).get("items") or []) if isinstance(body, dict) else []
            block = "publication_freshness" if dimension == "publication" else dimension
            bad = [i.get("name") for i in filtered if (i.get(block) or {}).get("state") != state]
            # expected>0 ⇒ the rows must be there (a filter that drops them is broken);
            # expected==0 ⇒ an empty page is the honest answer.
            complete = len(filtered) == min(expected, 50)
            record(f"sources.filter-{dimension}", status == 200 and not bad and complete,
                   f"HTTP {status} {dimension}={state} rows={len(filtered)} summary={expected}"
                   + (f" leaked={bad[:2]}" if bad else ""))

    # 4. logical document status — the fourth endpoint of the batch
    status, body = http("GET", "/api/v1/logical-documents/freshness-contract-no-such-doc/status", token)
    code, message = app_error(body)
    record("logical-document.route-exists", status == 404 and code == 404,
           f"HTTP {status} code={code} message={message[:60]!r} "
           "(a router-level 404 has no application code)")
    status, body = http("GET", "/api/v1/logical-documents?page=1&page_size=1", token)
    logical = ((body.get("data") or {}).get("items") or []) if isinstance(body, dict) else []
    if not logical:
        gap("logical-document.status-three-dimensions",
            "the deployment holds no logical document: the success path was not measured")
    else:
        doc_id = logical[0].get("id")
        status, body = http("GET", f"/api/v1/logical-documents/{doc_id}/status", token)
        # One document carries three *states* (not counters): the same shape as a source
        # row, deliberately — the detail view and the list view must not disagree about
        # what "publication freshness" means.
        payload = (body.get("data") or {}) if isinstance(body, dict) else {}
        problems = state_block_problems(payload)
        problems += [f"collapsed {h}" for h in collapsed_fields(payload)]
        states = [((payload.get(k) or {}).get("state")) for k in
                  ("sync_health", "publication_freshness", "content_validity")]
        record("logical-document.status-three-dimensions", status == 200 and not problems,
               f"HTTP {status} states={states} " + ("; ".join(problems[:3]) or ""))

    # 5. access + error paths
    status, body = http("GET", f"/api/v1/datasets/{fixture_id}/freshness")
    code, _ = app_error(body)
    record("access.bearer-required", status == 401 and code == 401,
           f"HTTP {status} code={code}")
    status, body = http("GET", "/api/v1/datasets/freshness-contract-no-such-dataset/freshness", token)
    code, message = app_error(body)
    record("errors.unknown-dataset", status == 404 and code == 404 and bool(message),
           f"HTTP {status} code={code} message={message[:60]!r}")
    status, body = http("GET", f"/api/v1/datasets/{fixture_id}/freshness?page_size=not-a-number", token)
    record("errors.bad-query-judged", status in (200, 400),
           f"HTTP {status} (a query typo must be answered, not 500)")

    return finish()


def verdict(results: list[tuple[str, str, str]]) -> tuple[int, dict]:
    passed = sum(1 for _, kind, _ in results if kind == "pass")
    failed = sum(1 for _, kind, _ in results if kind == "fail")
    unchecked = [n for n, kind, _ in results if kind == "unchecked"]
    measured = passed + failed
    code = 0
    if failed:
        code = 1
    elif measured < MEASURED_FLOOR:
        code = 2
    return code, {
        "contract": CONTRACT,
        "passed": passed,
        "failed": failed,
        "measured": measured,
        "unchecked": len(unchecked),
        "unchecked_names": unchecked,
        "floor": MEASURED_FLOOR,
    }


def finish() -> int:
    code, summary = verdict(RESULTS)
    summary.update({
        "base": BASE,
        "stamp": STAMP,
        "results": [{"name": n, "kind": k, "detail": d} for n, k, d in RESULTS],
    })
    with open(os.path.join(OUT, "summary.json"), "w", encoding="utf-8") as fh:
        json.dump(summary, fh, ensure_ascii=False, indent=2)
    print(
        f"\n{summary['passed']}/{summary['measured']} measured PASS "
        f"({summary['unchecked']} unchecked, floor {summary['floor']}) "
        f"contract={summary['contract']} — evidence in {OUT}"
    )
    if summary["unchecked"]:
        print("  unchecked: " + "; ".join(summary["unchecked_names"]))
    for name, kind, detail in RESULTS:
        if kind == "fail":
            print(f"  failed: {name} — {detail}")
    if code == 2:
        print(f"  measured {summary['measured']} case(s), below the floor of "
              f"{summary['floor']}: this run did not measure enough to be called a pass")
    return code


def selftest() -> int:
    """Control experiment: feed the validators the shapes this deployment cannot produce.

    A validator that only ever sees good payloads is indistinguishable from `return []`.
    """
    failures: list[str] = []
    cases = 0

    def expect(label: str, problems: list[str], want_clean: bool) -> None:
        nonlocal cases
        cases += 1
        clean = not problems
        if clean != want_clean:
            failures.append(f"{label}: clean={clean} want {want_clean} ({problems[:2]})")

    good_dim = {"healthy": 1, "delayed": 0, "failed": 1, "unknown": 2,
                "total": 4, "observed": 2, "coverage_pct": 50}
    good = {"sync_health": dict(good_dim),
            "publication": {"up_to_date": 4, "pending": 0, "blocked": 0, "failed": 0,
                            "unknown": 0, "total": 4, "observed": 4, "coverage_pct": 100},
            "validity": {"valid": 0, "review_due": 0, "expired": 0, "unknown": 4,
                         "total": 4, "observed": 0, "coverage_pct": 0}}
    expect("good summary", summary_problems(good), True)

    merged = dict(good, freshness_state="stale")
    expect("collapsed field", collapsed_fields({"summary": merged, "freshness_state": "stale"}), False)
    expect("collapsed nested field", collapsed_fields({"a": [{"score": 0.9}]}), False)
    expect("collapsed absent in good", collapsed_fields({"summary": good}), True)

    missing = {k: v for k, v in good.items() if k != "validity"}
    expect("dropped dimension", summary_problems(missing), False)

    extra_state = dict(good)
    extra_state["sync_health"] = dict(good_dim, stale=0)
    expect("undeclared state", dimension_problems(extra_state["sync_health"], "sync_health"), False)

    # The R-01/R-02 failure mode: `unknown` silently counted as observed/healthy.
    unknown_as_observed = dict(good_dim, observed=4, coverage_pct=100)
    expect("unknown counted as observed",
           dimension_problems(unknown_as_observed, "sync_health"), False)

    # Coverage copied from another dimension (this deployment's 0 % next to 100 %).
    copied = dict(good_dim, coverage_pct=100)
    expect("coverage not derived per dimension", dimension_problems(copied, "sync_health"), False)

    expect("states do not sum", dimension_problems(dict(good_dim, failed=0), "sync_health"), False)

    expect("document states without actions",
           state_block_problems({"sync_health": {"state": "unknown", "reason": "r"},
                                 "publication_freshness": {"state": "unknown", "reason": "r"},
                                 "content_validity": {"state": "unknown", "reason": "r"}}), True)

    item = {"sync_health": {"state": "unknown", "reason": "r"},
            "publication_freshness": {"state": "failed", "reason": "r"},
            "content_validity": {"state": "unknown", "reason": "r"},
            "actions": ["view_status"]}
    expect("good item", item_problems(item), True)
    expect("item advertises unbuildable action",
           item_problems(dict(item, actions=["resync_source"])), False)
    # The shipped defect, by name: this deployment must never advertise it again.
    expect("item advertises rescan_dataset",
           item_problems(dict(item, actions=["rescan_dataset"])), False)
    expect("item collapsed state",
           item_problems(dict(item, sync_health={"state": "stale", "reason": "r"})), False)
    expect("item without reason",
           item_problems(dict(item, content_validity={"state": "unknown"})), False)

    stages = {"unavailable_stages": ["indexed_at"],
              "needs_attention": [{"name": "a", "timeline": {"indexed_at": None}}]}
    expect("honest stage", stage_honesty_problems(stages), True)
    stages["needs_attention"][0]["timeline"]["indexed_at"] = "2026-11-30T00:00:00Z"
    expect("stage named unavailable yet filled", stage_honesty_problems(stages), False)
    # The live payload writes "stage: why". Reading the whole string as a stage name is a
    # check that can never match, so it must still bite on this form.
    reasoned = {"unavailable_stages": ["indexed_at: the ledger records verification"],
                "needs_attention": [{"name": "a", "timeline": {"indexed_at": "2026-11-30T00:00:00Z"}}]}
    expect("reasoned stage named unavailable yet filled", stage_honesty_problems(reasoned), False)
    reasoned["needs_attention"][0]["timeline"]["indexed_at"] = None
    expect("reasoned honest stage", stage_honesty_problems(reasoned), True)

    expect("policy shape", dataset_problems({"summary": good,
                                             "policy": {"configured": False, "basis": "why"},
                                             "unavailable_stages": []}), True)
    expect("policy without basis", dataset_problems({"summary": good,
                                                     "policy": {"configured": False},
                                                     "unavailable_stages": []}), False)

    # And the verdict itself: 0 failures + nothing measured must not be PASS.
    code, summary = verdict([("a", "unchecked", ""), ("b", "unchecked", "")])
    cases += 1
    if code != 2 or summary["passed"] != 0:
        failures.append(f"empty run must be INCOMPLETE, got code={code} passed={summary['passed']}")
    code, _ = verdict([("a", "pass", ""), ("b", "fail", "")])
    cases += 1
    if code != 1:
        failures.append(f"a failed case must fail the suite, got code={code}")

    for line in failures:
        print("FAIL " + line)
    print(f"freshness_contract selftest: {cases - len(failures)}/{cases} cases")
    return 0 if not failures else 1


if __name__ == "__main__":
    sys.exit(selftest() if "--selftest" in sys.argv[1:] else main())
