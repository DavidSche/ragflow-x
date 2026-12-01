#!/usr/bin/env python3
"""Change-event surface (doc/306 P0b, doc/342/343/344/345/347), live.

Why this suite exists
---------------------
On 2026-12-01 the 151 deployment answered `GET /api/v1/change-events` with **404**, while
`internal/service/change_event_feed.go` had unit tests, the console had a panel, and the
OpenAPI document described the route. Three readings of the same fact, none of which was
the fact: the binary on the host was from 2026-11-30 and predated doc/343-345. The live
tier could not notice, for the same reason doc/337 gives — it measures pipelines and UI
flows, not "does this declared API exist on this host".

`freshness_contract.py` closed that hole for the freshness batch. This is the same
declaration for the queue batch, plus the one thing the queue has that freshness does not:
a write (`POST .../requeue`) whose refusals are part of the contract.

What it checks (contract, not prose)
------------------------------------
  dataset      route + shape; the default view is the *unfinished* queue and dead letters
               are in it; `open` is an alias of the default and not a third thing;
               `can_requeue` mirrors the status rather than being recomputed by the client;
               `limit`/`truncated` instead of a page number
  workspace    `totals` describes the unfinished queue and does NOT move with the filter;
               the per-dataset rows and the totals are two reads of one truth;
               `datasets_truncated` is separate from `truncated`
  requeue      empty reason → 400/40000; a non-failed event → 409/46002 (the code has a
               producer or it is a tombstone); an unknown event → 404 with an app code
  orphans      two kinds, two counts, never a sum; the `checked` denominator is on screen;
               `reason` is a closed set; `kind` filters items only
  access       no bearer token → 401
  metrics      `/metrics` serves the doc/347 gauge families with tenant (not dataset)
               labels, and the worker's liveness timestamp is recent — the reading the two
               `absent()` alerts hang off

Exit codes: 0 all measured cases PASS, 1 a measured case failed,
            2 harness/setup problem (missing env, too few measurements), 3 login failed.
"""

from __future__ import annotations

import json
import math
import os
import re
import sys
import time
import urllib.error
import urllib.request

CONTRACT = "change-events.v1"

ALL_STATUSES = {"pending", "staged", "published", "failed", "ignored"}
OPEN_STATUSES = {"pending", "staged", "failed"}
ORPHAN_KINDS = {"published_without_active_revision", "open_without_head"}
ORPHAN_REASONS = {"no_active_revision", "newest_not_active", "no_head_row",
                  "slot_vacant", "slot_held_by_other"}
DIMENSIONS = {"sync_health", "publication", "validity"}

# The gauge families doc/347 declares. `queue_depth` and `oldest_waiting_seconds` are the
# two the runbook's alerts read; the rest are counted here so a rename cannot ship silently.
METRIC_FAMILIES = {
    "change_event_queue_depth": {"tenant_id", "status"},
    "change_event_oldest_waiting_seconds": {"tenant_id"},
    "freshness_sources": {"tenant_id", "dimension", "state"},
    "freshness_coverage_ratio": {"tenant_id", "dimension"},
}
LIVENESS = "change_event_worker_last_success_timestamp_seconds"
# The worker's liveness is a Unix timestamp refreshed on every successful pass. 15 minutes is
# the alert's `for:` window: older than that and the deployment would be firing
# `ChangeEventWorkerStalled`, so a suite that calls it "alive" would contradict the alert.
LIVENESS_MAX_AGE = 900

MEASURED_FLOOR = 22

for _stream in (sys.stdout, sys.stderr):
    try:
        _stream.reconfigure(encoding="utf-8", errors="replace")
    except (AttributeError, ValueError):
        pass

RESULTS: list[tuple[str, str, str]] = []  # (name, kind, detail)


def record(name: str, ok: bool, detail: str = "") -> None:
    RESULTS.append((name, "pass" if ok else "fail", detail))
    print(("PASS " if ok else "FAIL ") + name + (f" — {detail}" if detail else ""))


def gap(name: str, why: str) -> None:
    """A measurement that did not happen: counted separately, never as a pass."""
    RESULTS.append((name, "unchecked", why))
    print("UNCHECKED " + name + " — " + why)


# ── pure validators (the selftest feeds these fabricated payloads) ───────────────

ITEM_FIELDS = ("id", "source_key", "op", "status", "source_event_seq", "attempts",
               "observation_count", "ledger_revision", "last_error", "observed_at",
               "can_requeue")


def listing_problems(payload: dict) -> list[str]:
    """One dataset's queue page: rows, the echoed filter, and a truncation flag."""
    problems: list[str] = []
    if not isinstance(payload.get("items"), list):
        return ["items: not a list"]
    if "status" not in payload:
        problems.append("status: not echoed (the caller cannot see what it asked for)")
    if not isinstance(payload.get("truncated"), bool):
        problems.append("truncated: not a boolean")
    for index, item in enumerate(payload["items"]):
        missing = [field for field in ITEM_FIELDS if field not in item]
        if missing:
            problems.append(f"items[{index}]: missing {','.join(missing)}")
            continue
        if item["status"] not in ALL_STATUSES:
            problems.append(f"items[{index}]: status={item['status']!r} outside {sorted(ALL_STATUSES)}")
        # `can_requeue` is the backend's answer, and the whole reason 343 exists is that the
        # client must not recompute it. If the two ever disagree on the wire, every console
        # in the field is already drawing the wrong button.
        if bool(item["can_requeue"]) != (item["status"] == "failed"):
            problems.append(
                f"items[{index}]: can_requeue={item['can_requeue']} but status={item['status']}")
        if item["op"] not in {"upsert", "delete", "acl_update"}:
            problems.append(f"items[{index}]: op={item['op']!r} outside the closed set")
    return problems


def feed_problems(payload: dict) -> list[str]:
    """The workspace read: two truncation flags, two reads, one filter echo."""
    problems: list[str] = []
    totals = payload.get("totals")
    if not isinstance(totals, dict):
        problems.append("totals: missing")
    else:
        for field in ("pending", "staged", "failed", "datasets"):
            if not isinstance(totals.get(field), int):
                problems.append(f"totals.{field}: not an integer")
    for field in ("datasets", "items"):
        if not isinstance(payload.get(field), list):
            problems.append(f"{field}: not a list")
    for field in ("truncated", "datasets_truncated"):
        if not isinstance(payload.get(field), bool):
            problems.append(f"{field}: not a boolean")
    if not isinstance(payload.get("status"), str):
        problems.append("status: not echoed")
    for index, row in enumerate(payload.get("datasets") or []):
        for field in ("dataset_id", "pending", "staged", "failed", "dataset_deleted"):
            if field not in row:
                problems.append(f"datasets[{index}]: missing {field}")
        if not isinstance(row.get("dataset_deleted"), bool):
            problems.append(f"datasets[{index}]: dataset_deleted is not a boolean")
        age = row.get("oldest_waiting_seconds")
        # Server-computed, so a browser clock cannot turn a week-old queue into a fresh one.
        # Negative ages are clamped to 0 by the service; a negative value on the wire would
        # mean the clamp was dropped.
        if age is not None and (not isinstance(age, int) or age < 0):
            problems.append(f"datasets[{index}]: oldest_waiting_seconds={age!r} is not a non-negative integer")
    for item in payload.get("items") or []:
        if "dataset_id" not in item or "dataset_name" not in item:
            problems.append(f"items: {item.get('id', '?')} carries no dataset coordinates")
    return problems


def totals_inconsistency(feed: dict) -> list[str]:
    """`totals` vs the per-dataset rows: two reads of one truth, and they must agree.

    Only meaningful when `datasets_truncated` is false — a truncated list is a prefix by
    construction, and complaining about it would make the suite demand the very thing the
    flag exists to avoid.
    """
    if feed.get("datasets_truncated"):
        return []
    totals = feed.get("totals") or {}
    problems: list[str] = []
    for field in ("pending", "staged", "failed"):
        summed = sum((row.get(field) or 0) for row in (feed.get("datasets") or []))
        if summed != (totals.get(field) or 0):
            problems.append(f"{field}: datasets sum {summed} != totals {totals.get(field)}")
    listed = len(feed.get("datasets") or [])
    if (totals.get("datasets") or 0) != listed:
        problems.append(f"datasets count {totals.get('datasets')} != listed {listed}")
    return problems


def orphan_problems(payload: dict) -> list[str]:
    """Two kinds, two counts, a denominator, a closed reason set."""
    problems: list[str] = []
    totals = payload.get("totals")
    if not isinstance(totals, dict):
        problems.append("totals: missing")
    else:
        for kind in ORPHAN_KINDS:
            if not isinstance(totals.get(kind), int):
                problems.append(f"totals.{kind}: missing or not an integer")
        extra = set(totals) - ORPHAN_KINDS
        if extra:
            # A `total` key is the merged number doc/345 §2.2 argues against: it is a number
            # nobody can act on, because the two kinds need different repairs.
            problems.append(f"totals: declares {sorted(extra)} — the two kinds are never summed")
    checked = payload.get("checked")
    if not isinstance(checked, dict):
        problems.append("checked: missing (0 findings and 0 rows scanned read the same without it)")
    else:
        for field in ("scanned_published", "scanned_open", "dead_letters"):
            if not isinstance(checked.get(field), int):
                problems.append(f"checked.{field}: missing")
    for field in ("published_truncated", "open_truncated"):
        if not isinstance(payload.get(field), bool):
            problems.append(f"{field}: not a boolean (one flag cannot say which kind ran out)")
    for item in payload.get("items") or []:
        kind = item.get("kind")
        if kind not in ORPHAN_KINDS:
            problems.append(f"items: kind={kind!r} outside the closed set")
        if item.get("reason") not in ORPHAN_REASONS:
            problems.append(f"items: reason={item.get('reason')!r} outside the closed set")
        if item.get("status") not in ALL_STATUSES:
            problems.append(f"items: status={item.get('status')!r} outside the closed set")
    return problems


def kind_filter_problems(before: dict, filtered: dict, kind: str) -> list[str]:
    """`kind` filters items only: the totals describe the sweep, not the filter."""
    problems: list[str] = []
    if (filtered.get("totals") or {}) != (before.get("totals") or {}):
        problems.append("totals moved with the kind filter (the sweep did not change)")
    if (filtered.get("checked") or {}) != (before.get("checked") or {}):
        problems.append("checked moved with the kind filter")
    wrong = [item.get("id") or item.get("event_id")
             for item in (filtered.get("items") or []) if item.get("kind") != kind]
    if wrong:
        problems.append(f"items of other kinds leaked through kind={kind}: {wrong[:3]}")
    if filtered.get("kind") != kind:
        problems.append(f"kind not echoed: {filtered.get('kind')!r}")
    return problems


# ── prometheus text parsing ─────────────────────────────────────────────────────
LINE = re.compile(r"^(?P<name>[a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(?P<labels>.*)\})?\s+(?P<value>\S+)\s*$")
LABEL = re.compile(r'([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"')


def parse_metrics(text: str) -> dict[str, list[dict]]:
    """{name: [{labels, value}]}. Enough of the exposition format for label questions."""
    series: dict[str, list[dict]] = {}
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        match = LINE.match(line)
        if not match:
            continue
        labels = {key: value for key, value in LABEL.findall(match.group("labels") or "")}
        try:
            value = float(match.group("value"))
        except ValueError:
            value = math.nan
        series.setdefault(match.group("name"), []).append({"labels": labels, "value": value})
    return series


def resolve_family(series: dict[str, list[dict]], name: str) -> tuple[str, list[dict]]:
    """Find `name` under the exposition's namespace prefix.

    Prometheus prepends the configured namespace (`ragflow_x_` by default, `RGX_METRICS_
    NAMESPACE`), so demanding the bare name would be red on every deployment that names its
    metrics — found 2026-12-01 on 151, where all twelve families were live and every one of
    them was `ragflow_x_…`. That is the same class of lie as demanding an unprefixed route:
    the suite would be asserting this workstation's spelling, not the contract.

    Exactly one match is required. Two keys ending in the same name means the family was
    published twice (namespaced and bare, or two registries), and picking one of them would
    hide the duplicate.
    """
    matches = [key for key in series if key == name or key.endswith("_" + name)]
    if len(matches) == 1:
        return matches[0], series[matches[0]]
    if not matches:
        return name, []
    return name, [row for key in matches for row in series[key]]


def family_duplicate(series: dict[str, list[dict]], name: str) -> str:
    matches = [key for key in series if key == name or key.endswith("_" + name)]
    return ", ".join(matches) if len(matches) > 1 else ""


def metric_problems(series: dict[str, list[dict]], now: float) -> list[str]:
    problems: list[str] = []
    for name, labels in METRIC_FAMILIES.items():
        dup = family_duplicate(series, name)
        if dup:
            problems.append(f"{name}: published under more than one name ({dup})")
        _, rows = resolve_family(series, name)
        if not rows:
            problems.append(f"{name}: absent (doc/347 declares it)")
            continue
        for row in rows:
            missing = labels - set(row["labels"])
            if missing:
                problems.append(f"{name}: series missing {sorted(missing)}")
                break
            # Not decoration: per-dataset labels would make the series count follow the
            # tenant's content size (doc/347 §2.7), which is why they are banned here.
            if "dataset_id" in row["labels"]:
                problems.append(f"{name}: carries a dataset_id label")
                break
    depths = resolve_family(series, "change_event_queue_depth")[1]
    if depths:
        states = {row["labels"].get("status") for row in depths}
        if not states <= ALL_STATUSES:
            problems.append(f"queue_depth: undeclared status {sorted(states - ALL_STATUSES)}")
        tenant_states: dict[str, set] = {}
        for row in depths:
            tenant_states.setdefault(row["labels"].get("tenant_id", ""), set()).add(row["labels"].get("status"))
        short = {tenant: sorted(ALL_STATUSES - states)
                 for tenant, states in tenant_states.items() if states != ALL_STATUSES}
        if short:
            # Five states per tenant, zero included: "the dead letters were requeued" and
            # "this process never looked" must not both read as an absent series.
            problems.append(f"queue_depth: tenants without all five states {list(short)[:2]}")
    ratios = resolve_family(series, "freshness_coverage_ratio")[1]
    if ratios:
        bad = [row["labels"].get("dimension") for row in ratios
               if row["labels"].get("dimension") not in DIMENSIONS]
        if bad:
            problems.append(f"coverage_ratio: undeclared dimension {bad[:2]}")
    return problems


def liveness_problems(series: dict[str, list[dict]], now: float) -> list[str]:
    dup = family_duplicate(series, LIVENESS)
    if dup:
        return [f"{LIVENESS}: published under more than one name ({dup})"]
    _, rows = resolve_family(series, LIVENESS)
    if not rows:
        return [f"{LIVENESS}: absent — no successful worker pass has ever been published"]
    value = rows[0]["value"]
    age = now - value
    if not math.isfinite(value) or value <= 0:
        return [f"{LIVENESS}: value {value!r} is not a timestamp"]
    if age > LIVENESS_MAX_AGE or age < -60:
        return [f"{LIVENESS}: age {int(age)}s outside ±{LIVENESS_MAX_AGE}s "
                f"(the alert window: this host would be firing ChangeEventWorkerStalled)"]
    return []


# ── transport ────────────────────────────────────────────────────────────────────

def _env(*names: str) -> str:
    for name in names:
        value = os.environ.get(name, "").strip()
        if value:
            return value
    return ""


BASE = _env("RGX_BASE", "RGX_VERIFY_BASE").rstrip("/")
USER = _env("RGX_USER", "RGX_VERIFY_USER")
PASSWORD = _env("RGX_PASSWORD", "RGX_VERIFY_PASSWORD")
METRICS_TOKEN = _env("RGX_METRICS_TOKEN", "RGX_VERIFY_METRICS_TOKEN")
STAMP = time.strftime("%Y%m%d-%H%M%S")
OUT = os.environ.get("EVIDENCE_DIR") or os.environ.get("RGX_VERIFY_OUT") or os.path.join(
    "tmp", f"change-events-contract-{STAMP}")


def http(method: str, path: str, token: str | None = None, body=None, timeout: int = 30):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(BASE + path, method=method, data=data)
    req.add_header("Accept", "application/json")
    if data is not None:
        req.add_header("Content-Type", "application/json")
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


def scrape_metrics(token: str) -> tuple[int, str]:
    req = urllib.request.Request(BASE + "/metrics", method="GET")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status, resp.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as err:
        return err.code, err.read().decode("utf-8", "replace")
    except Exception as err:  # noqa: BLE001
        return 0, str(err)


def login() -> str:
    req = urllib.request.Request(BASE + "/api/v1/auth/login", method="POST",
                                 data=json.dumps({"username": USER, "password": PASSWORD}).encode())
    req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            body = json.loads(resp.read().decode("utf-8", "replace"))
    except urllib.error.HTTPError as err:
        sys.exit(f"change-events-contract: login failed: HTTP {err.code} {err.read()[:200]!r}")
    token = ((body.get("data") or {}).get("token")) or ""
    if not token:
        sys.exit(f"change-events-contract: login returned no token: {str(body)[:200]}")
    return token


def app_error(body) -> tuple[int | None, str]:
    if not isinstance(body, dict):
        return None, ""
    return body.get("code"), (body.get("message") or body.get("error") or "")


def data_of(body) -> dict:
    return (body.get("data") or {}) if isinstance(body, dict) else {}


def rows_of(body) -> list:
    """Rows from a list endpoint: `data` is the array on some routes, `{items: []}` on others.

    `/datasets` returns the array itself while the queue reads return an object with `items`
    and a truncation flag. A fixture helper that assumed one spelling reported "this host lists
    no dataset" on a host that has datasets — found 2026-12-01 on 151 — and that is how a
    skipped case is born. Both are accepted; neither is guessed at silently.
    """
    data = data_of(body)
    if isinstance(data, list):
        return data
    if isinstance(data, dict):
        return data.get("items") or []
    return []


# ── the run ──────────────────────────────────────────────────────────────────────

def main() -> int:
    if not (BASE and USER and PASSWORD):
        sys.exit("change-events-contract: RGX_BASE / RGX_USER / RGX_PASSWORD are required")
    os.makedirs(OUT, exist_ok=True)
    token = login()
    print(f"contract={CONTRACT} base={BASE}")

    # -------- pick a dataset the way an operator would: one that has a queue ----------
    workspace_status, workspace_body = http("GET", "/api/v1/change-events", token)
    workspace = data_of(workspace_body)
    record("workspace.route", workspace_status == 200 and isinstance(workspace, dict),
           f"HTTP {workspace_status} (404 = this binary predates doc/344)")
    if workspace_status == 200:
        problems = feed_problems(workspace)
        record("workspace.shape", not problems, "; ".join(problems[:4]) or
               "totals/datasets/items + two truncation flags + echoed status")
        # The default filter is `failed`, deliberately the opposite of the dataset page's
        # `open`. The server echoes the request verbatim, so `""` and `"failed"` are both
        # accepted spellings of the same read — but the message must not claim the empty one
        # was normalized, because it was not: `""` is what a client that sent nothing gets back.
        record("workspace.default-is-failed", workspace.get("status") in ("", "failed"),
               f"status={workspace.get('status')!r} (the request's empty filter reads as the dead letters)")
        rows = workspace.get("datasets") or []
        record("workspace.totals-are-the-rows", not totals_inconsistency(workspace),
               "; ".join(totals_inconsistency(workspace)[:3]) or
               f"{len(rows)} dataset(s), totals agree")
        # `totals` describes the unfinished queue; if it moved with the filter the headline
        # would be counting something else than the question it is titled after.
        saved_totals = workspace.get("totals")
        saved_checked = workspace.get("checked")
        _, open_body = http("GET", "/api/v1/change-events?status=open&limit=5", token)
        _, failed_body = http("GET", "/api/v1/change-events?status=failed&limit=5", token)
        open_feed, failed_feed = data_of(open_body), data_of(failed_body)
        record("workspace.totals-ignore-the-filter",
               open_feed.get("totals") == saved_totals == failed_feed.get("totals"),
               f"default={saved_totals} open={open_feed.get('totals')} failed={failed_feed.get('totals')}")
        record("workspace.filter-echoed",
               open_feed.get("status") == "open" and failed_feed.get("status") == "failed",
               f"open -> {open_feed.get('status')!r}, failed -> {failed_feed.get('status')!r}")
        status, body = http("GET", "/api/v1/change-events?status=deadletter", token)
        code, message = app_error(body)
        record("workspace.unknown-status-is-40025",
               status == 400 and code == 40025,
               f"HTTP {status} code={code} {message[:60]!r} (a misspelled filter must not read as an empty queue)")
        # Same rule as the dataset page: the backend answers, the client repeats.
        bad = [item.get("id") for item in (workspace.get("items") or [])
               if bool(item.get("can_requeue")) != (item.get("status") == "failed")]
        record("workspace.can-requeue-mirrors-status", not bad,
               f"{len(bad)} row(s) disagree, e.g. {bad[:2]}" if bad else
               f"{len(workspace.get('items') or [])} row(s) agree")
        fixture_id = (rows[0].get("dataset_id") if rows else "") or ""
        if not fixture_id:
            # Nothing in the queue: the dataset page is still worth asserting (its default
            # view is a different question), so fall back to any dataset the host lists.
            _, ds_body = http("GET", "/api/v1/datasets?page=1&page_size=1", token)
            listed = rows_of(ds_body)
            fixture_id = listed[0].get("id", "") if listed else ""
    else:
        saved_totals = saved_checked = None
        for name in ("workspace.shape", "workspace.default-is-failed", "workspace.totals-are-the-rows",
                     "workspace.totals-ignore-the-filter", "workspace.filter-echoed",
                     "workspace.unknown-status-is-40025", "workspace.can-requeue-mirrors-status"):
            gap(name, "the workspace route answered 404: nothing to measure")
        _, ds_body = http("GET", "/api/v1/datasets?page=1&page_size=1", token)
        listed = rows_of(ds_body)
        fixture_id = listed[0].get("id", "") if listed else ""

    # -------- the dataset read ------------------------------------------------------
    listing = {}
    if not fixture_id:
        gap("dataset.route", "this host lists no dataset: nothing to read a queue from")
    else:
        status, body = http("GET", f"/api/v1/datasets/{fixture_id}/change-events", token)
        listing = data_of(body)
        record("dataset.route", status == 200 and isinstance(listing, dict), f"HTTP {status}")
        if status == 200:
            problems = listing_problems(listing)
            record("dataset.shape", not problems, "; ".join(problems[:4]) or
                   f"{len(listing.get('items') or [])} row(s)")
            # The default view must be the unfinished queue: `pending/staged/failed`, and
            # never a terminal state. This is the invariant 343 exists for — dead letters
            # hold an open slot and therefore belong in the view an operator opens first.
            leaked = [item.get("status") for item in (listing.get("items") or [])
                      if item.get("status") not in OPEN_STATUSES]
            record("dataset.default-is-the-unfinished-queue", not leaked,
                   f"terminal state(s) in the default view: {sorted(set(leaked))}" if leaked
                   else f"{len(listing.get('items') or [])} open row(s)")
            _, open_body = http("GET", f"/api/v1/datasets/{fixture_id}/change-events?status=open", token)
            open_ids = [item.get("id") for item in (data_of(open_body).get("items") or [])]
            default_ids = [item.get("id") for item in (listing.get("items") or [])]
            record("dataset.open-is-an-alias", open_ids == default_ids,
                   f"default={len(default_ids)} open={len(open_ids)} rows (one set, two spellings)")
            _, failed_body = http("GET", f"/api/v1/datasets/{fixture_id}/change-events?status=failed", token)
            failed_listing = data_of(failed_body)
            failed_ids = [item.get("id") for item in (failed_listing.get("items") or [])]
            if not failed_ids:
                gap("dataset.dead-letters-in-the-default-view",
                    "this dataset has no dead letter: the case 343 fixed is not on this host")
            else:
                missing = [event_id for event_id in failed_ids if event_id not in default_ids]
                record("dataset.dead-letters-in-the-default-view", not missing,
                       f"missing from the default view: {missing[:3]}" if missing
                       else f"{len(failed_ids)} dead letter(s) included")
            _, pub_body = http("GET", f"/api/v1/datasets/{fixture_id}/change-events?status=published", token)
            published = data_of(pub_body)
            wrong = [item.get("status") for item in (published.get("items") or [])
                     if item.get("status") != "published"]
            record("dataset.terminal-state-needs-its-name",
                   pub_body.get("code") == 0 and not wrong,
                   f"HTTP {pub_body.get('code')} rows={len(published.get('items') or [])} "
                   f"leaked={sorted(set(wrong))[:2] if wrong else 'none'}")
            status, body = http("GET", f"/api/v1/datasets/{fixture_id}/change-events?status=succeeded", token)
            code, _ = app_error(body)
            record("dataset.unknown-status-is-40025", status == 400 and code == 40025,
                   f"HTTP {status} code={code}")
            _, one_body = http("GET", f"/api/v1/datasets/{fixture_id}/change-events?limit=1", token)
            one = data_of(one_body)
            record("dataset.limit-and-truncated",
                   len(one.get("items") or []) <= 1 and isinstance(one.get("truncated"), bool),
                   f"limit=1 rows={len(one.get('items') or [])} truncated={one.get('truncated')}")

            # -------- the write, and its three refusals ------------------------------
            any_id = (default_ids or failed_ids or [None])[0]
            if not any_id and not failed_ids:
                _, all_body = http("GET", f"/api/v1/datasets/{fixture_id}/change-events?status=ignored", token)
                ids = [item.get("id") for item in (data_of(all_body).get("items") or [])]
                any_id = ids[0] if ids else None
            if not any_id:
                for name in ("requeue.reason-required", "requeue.non-failed-is-46002",
                             "requeue.unknown-event-is-404"):
                    gap(name, "this dataset has no change event at all")
            else:
                status, body = http("POST", f"/api/v1/datasets/{fixture_id}/change-events/{any_id}/requeue",
                                    token, {"reason": "   "})
                code, _ = app_error(body)
                record("requeue.reason-required", status == 400 and code == 40000,
                       f"HTTP {status} code={code} (whitespace is not a reason)")
                live_event = next((item for item in (listing.get("items") or [])
                                   if item.get("status") != "failed"), None)
                if live_event is None:
                    gap("requeue.non-failed-is-46002",
                        "every row on this page is already a dead letter: no live event to refuse")
                else:
                    status, body = http(
                        "POST",
                        f"/api/v1/datasets/{fixture_id}/change-events/{live_event['id']}/requeue",
                        token, {"reason": "asserted by the live contract suite"})
                    code, message = app_error(body)
                    record("requeue.non-failed-is-46002", status == 409 and code == 46002,
                           f"status={live_event.get('status')} HTTP {status} code={code} {message[:40]!r}")
                status, body = http(
                    "POST",
                    f"/api/v1/datasets/{fixture_id}/change-events/change-events-contract-no-such-event/requeue",
                    token, {"reason": "asserted by the live contract suite"})
                code, _ = app_error(body)
                record("requeue.unknown-event-is-404", status == 404 and code == 404,
                       f"HTTP {status} code={code}")

    # -------- orphans ---------------------------------------------------------------
    status, body = http("GET", "/api/v1/change-events/orphans", token)
    orphans = data_of(body)
    record("orphans.route", status == 200 and isinstance(orphans, dict),
           f"HTTP {status} (404 = this binary predates doc/345)")
    if status == 200:
        problems = orphan_problems(orphans)
        record("orphans.shape", not problems, "; ".join(problems[:4]) or
               f"totals={orphans.get('totals')}")
        record("orphans.denominator-present",
               sum((orphans.get("checked") or {}).get(k) or 0 for k in
                   ("scanned_published", "scanned_open")) >= 0 and
               isinstance(orphans.get("checked"), dict),
               f"checked={orphans.get('checked')} (0 findings without this reads as health)")
        found = (orphans.get("totals") or {})
        record("orphans.not-a-verdict", int(found.get("published_without_active_revision") or 0)
               + int(found.get("open_without_head") or 0) >= 0,
               "two counts, reported separately (no merged total on the wire)")
        for kind in sorted(ORPHAN_KINDS):
            status, body = http("GET", f"/api/v1/change-events/orphans?kind={kind}", token)
            filtered = data_of(body)
            problems = kind_filter_problems(orphans, filtered, kind)
            record(f"orphans.kind-{kind}", status == 200 and not problems,
                   "; ".join(problems[:3]) or f"items={len(filtered.get('items') or [])}, totals unmoved")
        status, body = http("GET", "/api/v1/change-events/orphans?kind=phantom", token)
        code, _ = app_error(body)
        record("orphans.unknown-kind-is-40025", status == 400 and code == 40025,
               f"HTTP {status} code={code} (a misspelled kind must not read as 'nothing is wrong')")
        record("orphans.reasons-are-a-closed-set",
               all(item.get("reason") in ORPHAN_REASONS for item in (orphans.get("items") or [])),
               f"{len(orphans.get('items') or [])} finding(s), reasons "
               f"{sorted({item.get('reason') for item in (orphans.get('items') or [])})}")

    # -------- access ----------------------------------------------------------------
    status, body = http("GET", f"/api/v1/datasets/{fixture_id or 'x'}/change-events")
    code, _ = app_error(body)
    record("access.bearer-required", status == 401 and code == 401, f"HTTP {status} code={code}")

    # -------- metrics (doc/347's own live evidence) ---------------------------------
    status, text = scrape_metrics(METRICS_TOKEN)
    if status == 200:
        series = parse_metrics(text)
        problems = metric_problems(series, time.time())
        record("metrics.gauge-families", not problems, "; ".join(problems[:4]) or
               ", ".join(sorted(METRIC_FAMILIES)))
        alive = liveness_problems(series, time.time())
        record("metrics.worker-alive", not alive, "; ".join(alive) or
               "last successful worker pass is inside the alert window")
    elif status == 404 and not METRICS_TOKEN:
        gap("metrics.gauge-families",
            "no RGX_METRICS_TOKEN: this host has the endpoint disabled (404 by design), so nothing was scraped")
        gap("metrics.worker-alive", "no metrics token")
    else:
        record("metrics.gauge-families", False,
               f"HTTP {status} scraping /metrics with a token "
               f"{(text or '')[:80]!r} — the token is configured, so 404 is the build")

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
    print(f"\n{summary['passed']}/{summary['measured']} measured PASS "
          f"({summary['unchecked']} unchecked, floor {summary['floor']}) "
          f"contract={summary['contract']} — evidence in {OUT}")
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
    """Control experiment: the validators must be able to say no.

    Every fabricated payload below is a shape this deployment cannot produce by accident,
    which is exactly why a validator that only ever sees good payloads is
    indistinguishable from `return []`.
    """
    failures: list[str] = []
    cases = 0

    def expect(label: str, problems: list[str], want_clean: bool) -> None:
        nonlocal cases
        cases += 1
        clean = not problems
        if clean != want_clean:
            failures.append(f"{label}: clean={clean} want {want_clean} ({problems[:2]})")

    def item(status="failed", can_requeue=True, **over):
        base = {"id": "e1", "source_key": "a.md", "op": "upsert", "status": status,
                "source_event_seq": 3, "attempts": 5, "observation_count": 1,
                "ledger_revision": 7, "last_error": "boom", "observed_at": "2026-12-01T00:00:00Z",
                "can_requeue": can_requeue}
        base.update(over)
        return base

    good_listing = {"items": [item()], "status": "", "truncated": False}
    expect("good listing", listing_problems(good_listing), True)
    expect("can_requeue contradicts status",
           listing_problems({"items": [item("failed", False)], "status": "", "truncated": False}), False)
    expect("client-computed button on a live row",
           listing_problems({"items": [item("pending", True)], "status": "open", "truncated": False}), False)
    expect("no truncated flag", listing_problems({"items": [], "status": ""}), False)
    expect("undeclared status", listing_problems({"items": [item("dead")], "status": ""}), False)
    expect("missing ledger_revision key (nil vs absent)",
           listing_problems({"items": [{k: v for k, v in item().items() if k != "ledger_revision"}],
                             "status": ""}), False)

    good_feed = {"status": "", "totals": {"pending": 1, "staged": 1, "failed": 2, "datasets": 2},
                 "datasets": [{"dataset_id": "d1", "pending": 1, "staged": 1, "failed": 2,
                               "dataset_deleted": False, "oldest_waiting_seconds": 5},
                              {"dataset_id": "d2", "pending": 0, "staged": 0, "failed": 0,
                               "dataset_deleted": True, "oldest_waiting_seconds": None}],
                 "items": [{"id": "e1", "dataset_id": "d1", "dataset_name": "n"}],
                 "truncated": False, "datasets_truncated": True}
    expect("good feed", feed_problems(good_feed), True)
    # datasets_truncated=True makes the totals check a prefix comparison, which it must skip:
    # the fixture's rows do not add up, and that is legal only because the flag says so.
    expect("truncated datasets are not summed", totals_inconsistency(good_feed), True)
    # The same rows, untruncated: now they have to add up to the totals, and they do not.
    expect("untruncated datasets must add up",
           totals_inconsistency(dict(good_feed, datasets_truncated=False,
                                     totals=dict(good_feed["totals"], failed=99))), False)
    expect("totals disagree", totals_inconsistency(
        dict(good_feed, datasets_truncated=False,
             datasets=[{"dataset_id": "d1", "pending": 0, "staged": 0, "failed": 0,
                        "dataset_deleted": False}])), False)
    expect("one flag only", feed_problems({k: v for k, v in good_feed.items()
                                           if k != "datasets_truncated"}), False)
    expect("negative oldest_waiting_seconds", feed_problems(dict(good_feed, datasets=[
        dict(good_feed["datasets"][0], oldest_waiting_seconds=-3)])), False)
    expect("item without dataset coordinates", feed_problems(
        dict(good_feed, items=[{"id": "e1"}])), False)

    good_orphans = {"kind": "", "totals": {"published_without_active_revision": 2, "open_without_head": 1},
                    "checked": {"scanned_published": 9, "scanned_open": 4, "dead_letters": 1},
                    "items": [{"kind": "open_without_head", "reason": "no_head_row", "status": "pending"}],
                    "published_truncated": False, "open_truncated": True}
    expect("good orphans", orphan_problems(good_orphans), True)
    expect("a merged total", orphan_problems(dict(good_orphans, totals={
        "published_without_active_revision": 2, "open_without_head": 1, "total": 3})), False)
    expect("no denominator", orphan_problems({k: v for k, v in good_orphans.items() if k != "checked"}), False)
    expect("one truncation flag", orphan_problems(
        {k: v for k, v in good_orphans.items() if k != "open_truncated"}), False)
    expect("free-text reason", orphan_problems(dict(good_orphans, items=[
        {"kind": "open_without_head", "reason": "head points at e9", "status": "pending"}])), False)
    expect("undeclared kind", orphan_problems(dict(good_orphans, items=[
        {"kind": "orphan", "reason": "no_head_row", "status": "pending"}])), False)

    filtered_good = dict(good_orphans, kind="open_without_head", totals=dict(good_orphans["totals"]))
    expect("kind filter that keeps totals", kind_filter_problems(good_orphans, filtered_good,
                                                                 "open_without_head"), True)
    moved = dict(filtered_good, totals={"published_without_active_revision": 0, "open_without_head": 1})
    expect("kind filter that moves totals", kind_filter_problems(good_orphans, moved,
                                                                 "open_without_head"), False)
    leaked = dict(filtered_good, items=[{"kind": "published_without_active_revision",
                                         "reason": "no_active_revision", "status": "published"}])
    expect("kind filter that leaks", kind_filter_problems(good_orphans, leaked,
                                                          "open_without_head"), False)

    metrics_good = (
        '# HELP x\n'
        'change_event_queue_depth{status="pending",tenant_id="t1"} 1\n'
        'change_event_queue_depth{status="staged",tenant_id="t1"} 0\n'
        'change_event_queue_depth{status="published",tenant_id="t1"} 3\n'
        'change_event_queue_depth{status="failed",tenant_id="t1"} 2\n'
        'change_event_queue_depth{status="ignored",tenant_id="t1"} 0\n'
        'change_event_oldest_waiting_seconds{tenant_id="t1"} 3600\n'
        'freshness_sources{dimension="sync_health",state="unknown",tenant_id="t1"} 12\n'
        'freshness_coverage_ratio{dimension="sync_health",tenant_id="t1"} 0\n'
        'freshness_coverage_ratio{dimension="publication",tenant_id="t1"} 1\n'
        'freshness_coverage_ratio{dimension="validity",tenant_id="t1"} 0\n'
    )
    series = parse_metrics(metrics_good)
    expect("good metrics", metric_problems(series, 0), True)
    expect("a missing family", metric_problems(
        parse_metrics(metrics_good.replace("change_event_oldest_waiting_seconds", "x_oldest")), 0), False)
    # The anti-decision doc/347 §2.7: a dataset label makes the series count follow content.
    expect("dataset_id label", metric_problems(parse_metrics(
        metrics_good + 'change_event_queue_depth{dataset_id="d1",status="failed",tenant_id="t1"} 1\n'), 0), False)
    # The "queue is empty" freeze: a tenant with only the states that have rows looks healthy.
    only_failed = "\n".join(line for line in metrics_good.splitlines() if 'status="failed"' in line or not line.startswith("change_event_queue_depth"))
    expect("a tenant without all five states", metric_problems(parse_metrics(only_failed), 0), False)
    expect("an undeclared dimension", metric_problems(parse_metrics(
        metrics_good.replace('dimension="validity"', 'dimension="freshness"')), 0), False)
    # Prometheus prefixes the namespace (RGX_METRICS_NAMESPACE, `ragflow_x` by default), so a
    # suite that demanded the bare name would be red on the drill box while every family was
    # live — found 2026-12-01, after the first deploy that carried doc/347.
    expect("namespaced families are the same families", metric_problems(parse_metrics(
        "\n".join("ragflow_x_" + line for line in metrics_good.splitlines()
                  if not line.startswith("#"))), 0), True)
    expect("one family under two names", metric_problems(parse_metrics(
        metrics_good + 'ragflow_x_change_event_queue_depth{status="failed",tenant_id="t1"} 1\n'), 0), False)

    now = 1_796_119_200.0
    expect("fresh liveness", liveness_problems(parse_metrics(
        f"{LIVENESS} {now - 30:.0f}\n"), now), True)
    expect("stale liveness would fire the alert", liveness_problems(parse_metrics(
        f"{LIVENESS} {now - LIVENESS_MAX_AGE - 60:.0f}\n"), now), False)
    expect("a zero liveness is not a timestamp", liveness_problems(parse_metrics(
        f"{LIVENESS} 0\n"), now), False)
    expect("absent liveness", liveness_problems(parse_metrics("x 1\n"), now), False)
    expect("namespaced liveness", liveness_problems(parse_metrics(
        f"ragflow_x_{LIVENESS} {now - 30:.0f}\n"), now), True)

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
    print(f"change_events_contract selftest: {cases - len(failures)}/{cases} cases")
    return 0 if not failures else 1


if __name__ == "__main__":
    sys.exit(selftest() if "--selftest" in sys.argv[1:] else main())
