#!/usr/bin/env python3
"""live.api.quality-ops-contract — V222 quality operations HTTP contract, live.

Exercises the v222 knowledge-ops quality surface on a real deployment:

  * weekly sampling: run a batch, list batches/items, assign, review, convert a
    sampled issue to a draft eval case;
  * weekly quality report: generate, refresh in place, get/list, and the
    honesty contract (no collapsed score / composite field);
  * feedback localization: existing event, linked eval case, unknown event,
    over-long event id;
  * calibrated answer judge: list/get runs, request validation and unknown run;
  * authz + error contracts: missing bearer token, business user denial, and
    the 400/40090 / 404 application codes with their exact messages.

The suite creates its own disposable tenant (a tenant_admin, a business user, and
a custom knowledge-ops governance reader role/user delegated by the platform
admin), and deletes all of it in `finally`. The governance reader is what makes
the tenant-wide weekly report reachable: the fail-closed gate requires an
explicit `governance.read` on `tenant`, so the tenant_admin alone must receive
403 `weekly quality report requires governance.read on tenant`.

Seeding and cleanup (optional `RGX_APP_POSTGRES_DSN`):

  The sampling lifecycle needs a few `rgx_knowledge_ops_event` rows for the
  disposable tenant. There is no HTTP route that fabricates an event without an
  active model endpoint, so when the deployment's own app DB DSN is supplied the
  suite writes three event rows *inside the disposable tenant*, runs the full
  lifecycle, and removes every tenant-owned row again before deleting the tenant
  (audit chain rows stay immutable). Without the DSN the suite skips the
  persisting calls (sampling run / weekly generate) so it leaves no orphaned
  batch or report behind, measures the read / validation / authz contracts, and
  reports the seeded-only cells as `unchecked` — never as a pass, and never by
  calling psql over SSH.

Environment (none of these is committed — the script holds no host, no secret):

  RGX_BASE                    platform base URL, e.g. https://host:port  (required)
  RGX_USER                    platform admin account name              (required)
  RGX_PASSWORD                its password                              (required)
  RGX_VERIFY_BASE / RGX_VERIFY_USER / RGX_VERIFY_PASSWORD  paired aliases, still read
  RGX_APP_POSTGRES_DSN        deployment app DB DSN                     (optional;
                              enables disposable-tenant event seeding and full cleanup)
  EVIDENCE_DIR / RGX_VERIFY_OUT  where summary.json is written; else
                                 tmp/quality-ops-contract-<stamp>/

Exit codes: 0 all measured cases PASS (unchecked cells are reported separately),
            1 a measured case failed, 2 harness/setup problem (missing env, DSN
            supplied but unusable, login failed, too few measurements).
"""

from __future__ import annotations

import hashlib
import json
import os
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone


def _env(*names: str) -> str:
    for name in names:
        value = os.environ.get(name, "").strip()
        if value:
            return value
    return ""


BASE = _env("RGX_BASE", "RGX_VERIFY_BASE").rstrip("/")
USER = _env("RGX_USER", "RGX_VERIFY_USER")
PASSWORD = _env("RGX_PASSWORD", "RGX_VERIFY_PASSWORD")
DSN = _env("RGX_APP_POSTGRES_DSN")
STAMP = time.strftime("%Y%m%d%H%M%S", time.gmtime())
OUT = (
    os.environ.get("EVIDENCE_DIR")
    or os.environ.get("RGX_VERIFY_OUT")
    or os.path.join("tmp", f"quality-ops-contract-{STAMP}")
)

# Below this many measured checks a run is a setup problem, not a pass. The
# unseeded branch (no RGX_APP_POSTGRES_DSN) still measures well above this floor.
MEASURED_FLOOR = 28

RESULTS: list[dict] = []


def record(name: str, ok: bool, detail: str = "") -> None:
    RESULTS.append({"name": name, "kind": "pass" if ok else "fail", "detail": detail})
    print(("PASS " if ok else "FAIL ") + name + (f" — {detail}" if detail else ""), flush=True)


def gap(name: str, why: str) -> None:
    """A measurement that did not happen: not a pass, not a failure."""
    RESULTS.append({"name": name, "kind": "unchecked", "detail": why})
    print("UNCHECKED " + name + " — " + why, flush=True)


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
            "quality_ops_contract: missing "
            + ", ".join(missing)
            + " — this suite holds no host and no credential, so a run without them is a "
            "setup problem (exit 2), not a verdict",
            file=sys.stderr,
        )
        raise SystemExit(2)


def connect_db():
    """Return a psycopg2 connection when RGX_APP_POSTGRES_DSN is declared.

    Missing DSN is optional (unchecked branch). A DSN that was declared but
    cannot be used is a setup problem, because seeding/cleanup would silently
    stop working and leave the disposable tenant behind.
    """
    if not DSN:
        return None
    try:
        import psycopg2  # noqa: PLC0415 — only needed for the optional DSN path
    except Exception as exc:  # noqa: BLE001
        print(
            "quality_ops_contract: RGX_APP_POSTGRES_DSN is set but psycopg2 is not "
            f"importable ({type(exc).__name__}: {exc}) — setup problem (exit 2)",
            file=sys.stderr,
        )
        raise SystemExit(2)
    try:
        return psycopg2.connect(DSN, connect_timeout=10)
    except Exception as exc:  # noqa: BLE001 — never echo the DSN itself
        print(
            "quality_ops_contract: RGX_APP_POSTGRES_DSN is set but unusable "
            f"({type(exc).__name__}: {exc}) — setup problem (exit 2)",
            file=sys.stderr,
        )
        raise SystemExit(2)


def call(method: str, path: str, body=None, token: str = "", retry: bool = False):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    for attempt in range(2):
        try:
            with urllib.request.urlopen(req, timeout=60) as resp:
                raw = resp.read()
                try:
                    return resp.status, json.loads(raw or b"{}")
                except json.JSONDecodeError:
                    return resp.status, {"raw": raw.decode("utf-8", "replace")[:400]}
        except urllib.error.HTTPError as err:
            raw = err.read()
            try:
                return err.code, json.loads(raw or b"{}")
            except json.JSONDecodeError:
                return err.code, {"raw": raw.decode("utf-8", "replace")[:400]}
        except Exception as exc:  # noqa: BLE001
            # A dropped TCP connection on a read — or on a request that the
            # permission layer refuses before its handler runs — is a transport
            # artefact, not a verdict. Retry once in those two cases only: a
            # mutating POST is never replayed behind the caller's back.
            if attempt == 0 and (method == "GET" or retry):
                time.sleep(0.25)
                continue
            raise RuntimeError(
                f"environment unavailable ({type(exc).__name__}: {exc}) on {method} {path}"
            ) from exc


def denied_call(method: str, path: str, body=None, token: str = ""):
    """Call a route that must refuse the caller before any side effect."""
    return call(method, path, body, token, retry=True)


def app_error(body):
    if not isinstance(body, dict):
        return None, ""
    return body.get("code"), str(body.get("message") or "")[:160]


def login(username: str, password: str) -> tuple[str, str]:
    st, body = call("POST", "/api/v1/auth/login", {"username": username, "password": password})
    data = (body.get("data") or {}) if isinstance(body, dict) else {}
    token = data.get("token") or ""
    refresh = data.get("refresh_token") or ""
    if st != 200 or not token:
        detail = f"HTTP {st}" if st != 200 else "HTTP 200 without a token"
        print(f"quality_ops_contract: login failed for {username!r}: {detail}", file=sys.stderr)
        raise SystemExit(2)
    return token, refresh


def seed_events(conn, tenant_id: str, user_id: str, stamp: str) -> list[str]:
    """Insert three synthetic ledger rows into the disposable tenant only."""
    now = datetime.now(timezone.utc)
    day = now.replace(hour=0, minute=0, second=0, microsecond=0)
    week_start = day - timedelta(days=day.weekday())
    created = (week_start - timedelta(days=5)).strftime("%Y-%m-%dT%H:%M:%SZ")
    event_ids: list[str] = []
    rows = []
    for idx, (status, citations, similarity) in enumerate(
        [("no_answer", 0, 0.0), ("completed", 1, 0.82), ("failed", 0, 0.0)], start=1
    ):
        eid = f"ev222a{stamp}{idx}"
        rid = f"req-v222-{stamp}-{idx}"
        question = f"V222 contract sampling question {idx} ({status})"
        qhash = hashlib.sha256(question.encode("utf-8")).hexdigest()
        event_ids.append(eid)
        rows.append(
            (
                eid, rid, tenant_id, user_id,
                "chat", "v222-contract-app", f"sess-{stamp}",
                question, qhash, "V222 contract answer excerpt",
                status, citations, "{}", "",
                similarity, 120, 10, 5,
                created, created, "open", 0,
            )
        )
    with conn.cursor() as cur:
        cur.executemany(
            "INSERT INTO rgx_knowledge_ops_event "
            "(id, request_id, tenant_id, user_id, app_type, app_id, session_id, question, "
            "question_hash, answer_excerpt, status, citations_count, answerability_json, "
            "abstain_reason, top_similarity, duration_ms, tokens_in, tokens_out, created_at, "
            "updated_at, review_status, resolution_duration_ms) "
            "VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, "
            "%s, %s, %s, %s)",
            rows,
        )
        cur.execute(
            "SELECT COUNT(*) FROM rgx_knowledge_ops_event WHERE tenant_id = %s", (tenant_id,)
        )
        seeded = cur.fetchone()[0]
    conn.commit()
    if seeded != 3:
        raise RuntimeError(f"seeded {seeded} events, want 3")
    return event_ids


def cleanup_db(conn, tenant_id: str) -> int:
    """Delete every tenant-owned row (audit chain stays immutable), then the tenant."""
    removed = 0
    with conn.cursor() as cur:
        cur.execute(
            "SELECT table_name FROM information_schema.columns "
            "WHERE table_schema = current_schema() AND column_name = 'tenant_id' "
            "AND table_name NOT IN ('rgx_audit_log', 'rgx_audit_anchor') "
            "ORDER BY table_name"
        )
        tables = [r[0] for r in cur.fetchall()]
        for table in tables:
            ident = '"' + str(table).replace('"', '""') + '"'
            cur.execute(f"DELETE FROM {ident} WHERE tenant_id = %s", (tenant_id,))
            removed += cur.rowcount if cur.rowcount and cur.rowcount > 0 else 0
        cur.execute("DELETE FROM rgx_tenant WHERE id = %s", (tenant_id,))
        removed += cur.rowcount if cur.rowcount and cur.rowcount > 0 else 0
    conn.commit()
    return removed


def finish(seeded: bool) -> int:
    passed = sum(1 for r in RESULTS if r["kind"] == "pass")
    failed = sum(1 for r in RESULTS if r["kind"] == "fail")
    unchecked = sum(1 for r in RESULTS if r["kind"] == "unchecked")
    measured = passed + failed
    summary = {
        "suite": "live.api.quality-ops-contract",
        "stamp": STAMP,
        "passed": passed,
        "failed": failed,
        "unchecked": unchecked,
        "measured": measured,
        "seeded": seeded,
        "results": RESULTS,
    }
    os.makedirs(OUT, exist_ok=True)
    with open(os.path.join(OUT, "summary.json"), "w", encoding="utf-8") as fh:
        json.dump(summary, fh, ensure_ascii=False, indent=2)
    print(
        f"== {passed}/{measured} PASS, failed={failed}, unchecked={unchecked}, "
        f"evidence={OUT}"
    )
    if failed:
        return 1
    if measured < MEASURED_FLOOR:
        print(
            f"quality_ops_contract: only {measured} measured checks (< floor {MEASURED_FLOOR}) "
            "— setup problem, not a pass",
            file=sys.stderr,
        )
        return 2
    return 0


def main() -> int:
    # Everything that rejects a run must happen before the first HTTP call.
    require_env()
    conn = connect_db()
    os.makedirs(OUT, exist_ok=True)

    admin_token, admin_refresh = login(USER, PASSWORD)
    user_pw = "Verify#2026a" + STAMP[-4:]
    tenant_id = ""
    tenant_admin_id = ""
    business_user_id = ""
    governance_role_id = ""
    governance_user_id = ""
    ta = ""
    ta_refresh = ""
    bu = ""
    bu_refresh = ""
    gv = ""
    gv_refresh = ""
    seeded = conn is not None
    seeded_event_ids: list[str] = []
    seeded_event_a = ""
    seeded_event_b = ""
    batch_id = ""
    expected_sampled = 0
    eval_set_id = ""
    eval_case_id = ""

    try:
        st, body = call("POST", "/api/v1/tenants", {"name": f"qo-contract-{STAMP}"}, admin_token)
        tenant_id = ((body.get("data") or {}) if isinstance(body, dict) else {}).get("id") or ""
        record(
            "setup.create-tenant",
            st == 200 and body.get("code") == 0 and bool(tenant_id),
            f"HTTP {st} id={tenant_id}",
        )

        admin_name = f"qo-admin-{STAMP}"
        st, body = call(
            "POST",
            "/api/v1/users",
            {
                "username": admin_name,
                "password": user_pw,
                "role": "tenant_admin",
                "tenant_id": tenant_id,
                "email": f"{admin_name}@example.invalid",
            },
            admin_token,
        )
        tenant_admin_id = ((body.get("data") or {}) if isinstance(body, dict) else {}).get("id") or ""
        record(
            "setup.create-tenant-admin",
            st == 200 and body.get("code") == 0 and bool(tenant_admin_id),
            f"HTTP {st} id={tenant_admin_id}",
        )

        business_name = f"qo-user-{STAMP}"
        st, body = call(
            "POST",
            "/api/v1/users",
            {
                "username": business_name,
                "password": user_pw,
                "role": "business_user",
                "tenant_id": tenant_id,
                "email": f"{business_name}@example.invalid",
            },
            admin_token,
        )
        business_user_id = ((body.get("data") or {}) if isinstance(body, dict) else {}).get("id") or ""
        record(
            "setup.create-business-user",
            st == 200 and body.get("code") == 0 and bool(business_user_id),
            f"HTTP {st} id={business_user_id}",
        )

        governance_role_name = f"qo-gov-role-{STAMP}"
        st, body = call(
            "POST",
            "/api/v1/roles",
            {
                "name": governance_role_name,
                "scope": "tenant",
                "description": "temporary quality-ops governance reader for contract probe",
            },
            admin_token,
        )
        governance_role_id = ((body.get("data") or {}) if isinstance(body, dict) else {}).get("id") or ""
        record(
            "setup.create-governance-role",
            st == 200 and body.get("code") == 0 and bool(governance_role_id),
            f"HTTP {st} id={governance_role_id}",
        )

        st, body = call(
            "PUT",
            f"/api/v1/roles/{governance_role_id}/permissions",
            {
                "permissions": [
                    {"action": "read", "resource": "knowledge-ops", "effect": "allow"},
                    {"action": "manage", "resource": "knowledge-ops", "effect": "allow"},
                    {"action": "governance.read", "resource": "tenant", "effect": "allow"},
                ]
            },
            admin_token,
        )
        record(
            "setup.grant-governance-permissions",
            st == 200 and body.get("code") == 0,
            f"HTTP {st} code={body.get('code') if isinstance(body, dict) else None}",
        )

        governance_name = f"qo-gov-{STAMP}"
        st, body = call(
            "POST",
            "/api/v1/users",
            {
                "username": governance_name,
                "password": user_pw,
                "role": governance_role_id,
                "tenant_id": tenant_id,
                "email": f"{governance_name}@example.invalid",
            },
            admin_token,
        )
        governance_user_id = ((body.get("data") or {}) if isinstance(body, dict) else {}).get("id") or ""
        record(
            "setup.create-governance-user",
            st == 200 and body.get("code") == 0 and bool(governance_user_id),
            f"HTTP {st} id={governance_user_id}",
        )

        if conn is not None:
            try:
                seeded_event_ids = seed_events(conn, tenant_id, tenant_admin_id, STAMP)
                expected_sampled = 3
                seeded_event_a = seeded_event_ids[0]
                seeded_event_b = seeded_event_ids[1]
                record(
                    "setup.seed-events",
                    True,
                    f"seeded={len(seeded_event_ids)} rows in disposable tenant {tenant_id}",
                )
            except Exception as exc:  # noqa: BLE001
                record("setup.seed-events", False, f"{type(exc).__name__}: {exc}")
        else:
            gap(
                "setup.seed-events",
                "RGX_APP_POSTGRES_DSN is not set: the suite does not write directly to the "
                "deployment database; sampling-lifecycle and localization-on-event cells stay unchecked",
            )

        if not (
            tenant_id and tenant_admin_id and business_user_id
            and governance_role_id and governance_user_id
        ):
            record(
                "setup.disposable-tenant-ready",
                False,
                "cannot continue without the disposable tenant/users and governance reader",
            )
            return finish(seeded)

        ta, ta_refresh = login(admin_name, user_pw)
        bu, bu_refresh = login(business_name, user_pw)
        gv, gv_refresh = login(governance_name, user_pw)

        # -- sampling run / batches / items ---------------------------------
        if seeded:
            st, body = call("POST", "/api/v1/knowledge-ops/samples/run", {}, ta)
            data = (body.get("data") or {}) if isinstance(body, dict) else {}
            batch = data.get("batch") or {}
            result = data.get("result") or {}
            batch_id = batch.get("id") or ""
            record(
                "samples.run",
                st == 200
                and body.get("code") == 0
                and bool(batch_id)
                and result.get("batch_id") == batch_id
                and result.get("added") == expected_sampled
                and batch.get("sampled_count") == expected_sampled,
                f"HTTP {st} batch={batch_id} quota={batch.get('quota')} "
                f"sampled={batch.get('sampled_count')} added={result.get('added')} "
                f"expected={expected_sampled}",
            )

            st2, body2 = call("POST", "/api/v1/knowledge-ops/samples/run", {}, ta)
            batch2 = ((body2.get("data") or {}) if isinstance(body2, dict) else {}).get("batch") or {}
            record(
                "samples.run-idempotent-batch",
                st2 == 200 and batch2.get("id") == batch_id,
                f"HTTP {st2} batch={batch2.get('id')} same={batch2.get('id') == batch_id}",
            )
        else:
            gap(
                "samples.run",
                "RGX_APP_POSTGRES_DSN is not set: sampling run is skipped so no batch is left behind",
            )
            gap(
                "samples.run-idempotent-batch",
                "RGX_APP_POSTGRES_DSN is not set: sampling run is skipped so no batch is left behind",
            )

        st, body = call("GET", "/api/v1/knowledge-ops/samples/batches?page=1&page_size=20", token=ta)
        page = (body.get("data") or {}) if isinstance(body, dict) else {}
        ids = [r.get("id") for r in (page.get("items") or [])]
        batches_ok = (batch_id in ids) if seeded else (not ids and page.get("total") == 0)
        record(
            "samples.list-batches",
            st == 200 and body.get("code") == 0 and batches_ok and isinstance(page.get("total"), int),
            f"HTTP {st} total={page.get('total')} has_batch={batch_id in ids}",
        )

        if seeded:
            st, body = call(
                "GET", f"/api/v1/knowledge-ops/samples/batches/{batch_id}/items?page=1&page_size=50", token=ta
            )
            page = (body.get("data") or {}) if isinstance(body, dict) else {}
            sample_items = page.get("items") or []
            record(
                "samples.list-items",
                st == 200
                and body.get("code") == 0
                and page.get("total") == expected_sampled
                and len(sample_items) == expected_sampled,
                f"HTTP {st} total={page.get('total')} rows={len(sample_items)} expected={expected_sampled}",
            )
        else:
            gap(
                "samples.list-items",
                "RGX_APP_POSTGRES_DSN is not set: sampling run is skipped so no batch exists to list",
            )

        if seeded:
            sample_item_a = sample_items[0].get("id") if len(sample_items) > 0 else ""
            sample_item_b = sample_items[1].get("id") if len(sample_items) > 1 else ""
            sample_item_c = sample_items[2].get("id") if len(sample_items) > 2 else ""
            sample_event_b = sample_items[1].get("event_id") if len(sample_items) > 1 else ""
            item_a = sample_items[0].get("event_id") if len(sample_items) > 0 else ""
            # Prefer the ledger event recorded on the sample item; fall back to the
            # first seeded row when item lookup reordered the sample.
            if item_a in seeded_event_ids:
                seeded_event_a = item_a
            elif sample_items and sample_items[0].get("event_id"):
                seeded_event_a = sample_items[0].get("event_id")

            st, body = call(
                "POST",
                f"/api/v1/knowledge-ops/samples/items/{sample_item_a}/assign",
                {"assignee_id": business_user_id},
                ta,
            )
            assigned = (body.get("data") or {}) if isinstance(body, dict) else {}
            record(
                "samples.assign-item",
                st == 200
                and body.get("code") == 0
                and assigned.get("assigned_to") == business_user_id,
                f"HTTP {st} item={sample_item_a} assignee={assigned.get('assigned_to')}",
            )

            st, body = call(
                "GET", "/api/v1/notifications?category=approval&page=1&page_size=20", token=bu
            )
            notice_page = (body.get("data") or {}) if isinstance(body, dict) else {}
            assigned_notices = [
                row
                for row in (notice_page.get("items") or [])
                if row.get("event_type") == "quality.sample_assigned"
                and row.get("resource_id") == sample_item_a
            ]
            notice = assigned_notices[0] if assigned_notices else {}
            record(
                "samples.assign-notification",
                st == 200
                and body.get("code") == 0
                and bool(assigned_notices)
                and notice.get("action_url") == f"/knowledge-ops/sampling/{sample_item_a}",
                f"HTTP {st} notices={len(assigned_notices)} event={notice.get('event_type')} "
                f"url={notice.get('action_url')}",
            )

            st, body = call(
                "POST",
                f"/api/v1/knowledge-ops/samples/items/{sample_item_a}/review",
                {"status": "passed", "attribution": "", "note": "v222 contract pass"},
                ta,
            )
            reviewed = (body.get("data") or {}) if isinstance(body, dict) else {}
            record(
                "samples.review-item-passed",
                st == 200 and body.get("code") == 0 and reviewed.get("review_status") == "passed",
                f"HTTP {st} item={sample_item_a} status={reviewed.get('review_status')}",
            )

            st, body = call(
                "POST",
                f"/api/v1/knowledge-ops/samples/items/{sample_item_b}/review",
                {"status": "issue", "attribution": "knowledge", "note": "v222 contract issue"},
                ta,
            )
            reviewed_b = (body.get("data") or {}) if isinstance(body, dict) else {}
            record(
                "samples.review-item-issue",
                st == 200
                and body.get("code") == 0
                and reviewed_b.get("review_status") == "issue"
                and reviewed_b.get("attribution") == "knowledge",
                f"HTTP {st} item={sample_item_b} status={reviewed_b.get('review_status')} "
                f"attribution={reviewed_b.get('attribution')}",
            )

            st, body = call(
                "POST",
                "/api/v1/eval-sets",
                {
                    "name": f"qo-evalset-{STAMP}",
                    "description": "v222 contract eval set",
                    "app_type": "chat",
                    "cases": [{"question": "v222 seed question"}],
                },
                ta,
            )
            eval_set_id = ((body.get("data") or {}) if isinstance(body, dict) else {}).get("id") or ""
            record(
                "setup.create-eval-set",
                st == 200 and body.get("code") == 0 and bool(eval_set_id),
                f"HTTP {st} id={eval_set_id}",
            )

            st, body = call(
                "POST",
                f"/api/v1/knowledge-ops/samples/items/{sample_item_b}/convert",
                {"eval_set_id": eval_set_id},
                ta,
            )
            eval_case = (body.get("data") or {}) if isinstance(body, dict) else {}
            eval_case_id = eval_case.get("id") or ""
            record(
                "samples.convert-item",
                st == 200
                and body.get("code") == 0
                and bool(eval_case_id)
                and eval_case.get("eval_set_id") == eval_set_id
                and eval_case.get("source") == "badcase",
                f"HTTP {st} eval_case={eval_case_id} set={eval_case.get('eval_set_id')}",
            )
        else:
            for name in (
                "samples.assign-item",
                "samples.assign-notification",
                "samples.review-item-passed",
                "samples.review-item-issue",
                "setup.create-eval-set",
                "samples.convert-item",
            ):
                gap(name, "RGX_APP_POSTGRES_DSN is not set: the disposable tenant has no sampled items")

        # -- error contracts -------------------------------------------------
        st, body = call(
            "POST",
            "/api/v1/knowledge-ops/samples/items/v222missingitem/review",
            {"status": "passed", "attribution": "", "note": ""},
            ta,
        )
        code, msg = app_error(body)
        record(
            "samples.review-unknown-item",
            st == 404 and code == 404 and msg == "quality sample item not found",
            f"HTTP {st} code={code} message={msg!r}",
        )

        if seeded:
            # Validation happens after the item lookup, so the invalid-input
            # cells need a real reviewable item; invalid input mutates nothing,
            # so the third sampled item serves both negative cases.
            st, body = call(
                "POST",
                f"/api/v1/knowledge-ops/samples/items/{sample_item_c}/review",
                {"status": "bogus", "attribution": "", "note": ""},
                ta,
            )
            code, msg = app_error(body)
            record(
                "samples.review-invalid-status",
                st == 400 and code == 40090 and msg == "review status must be passed or issue",
                f"HTTP {st} item={sample_item_c} code={code} message={msg!r}",
            )

            st, body = call(
                "POST",
                f"/api/v1/knowledge-ops/samples/items/{sample_item_c}/review",
                {"status": "issue", "attribution": "bogus", "note": ""},
                ta,
            )
            code, msg = app_error(body)
            record(
                "samples.review-invalid-attribution",
                st == 400
                and code == 40090
                and msg == "issue attribution must be knowledge, retrieval or generation",
                f"HTTP {st} item={sample_item_c} code={code} message={msg!r}",
            )
        else:
            for name in ("samples.review-invalid-status", "samples.review-invalid-attribution"):
                gap(
                    name,
                    "RGX_APP_POSTGRES_DSN is not set: invalid review input is checked after "
                    "the item lookup, so no reviewable item exists to reach the 40090 contract",
                )

        st, body = call(
            "POST",
            "/api/v1/knowledge-ops/samples/items/v222missingitem/assign",
            {"assignee_id": tenant_admin_id},
            ta,
        )
        code, msg = app_error(body)
        record(
            "samples.assign-unknown-item",
            st == 404 and code == 404 and msg == "quality sample item not found",
            f"HTTP {st} code={code} message={msg!r}",
        )

        st, body = call(
            "POST",
            "/api/v1/knowledge-ops/samples/items/v222missingitem/convert",
            {"eval_set_id": "v222missingevalset"},
            ta,
        )
        code, msg = app_error(body)
        record(
            "samples.convert-unknown-item",
            st == 404 and code == 404 and msg == "quality sample item not found",
            f"HTTP {st} code={code} message={msg!r}",
        )

        st, body = call(
            "POST",
            "/api/v1/knowledge-ops/samples/items/v222missingitem/convert",
            {"eval_set_id": ""},
            ta,
        )
        code, msg = app_error(body)
        record(
            "errors.convert-requires-eval-set",
            st == 400 and code == 40090 and msg == "eval_set_id is required",
            f"HTTP {st} code={code} message={msg!r}",
        )

        if seeded:
            st, body = call(
                "GET",
                f"/api/v1/knowledge-ops/samples/batches/{batch_id}/items?page=1&page_size=10",
                token=ta,
            )
            code, msg = app_error(body)
            record(
                "samples.list-batches-items-valid-batch",
                st == 200 and body.get("code") == 0 and isinstance((body.get("data") or {}).get("items"), list),
                f"HTTP {st} code={code} message={msg!r}",
            )
        else:
            gap(
                "samples.list-batches-items-valid-batch",
                "RGX_APP_POSTGRES_DSN is not set: no batch exists",
            )

        st, body = call(
            "GET", "/api/v1/knowledge-ops/samples/batches/v222missingbatch/items", token=ta
        )
        code, msg = app_error(body)
        record(
            "samples.list-items-unknown-batch",
            st == 404 and code == 404 and msg == "quality sample batch not found",
            f"HTTP {st} code={code} message={msg!r}",
        )

        st, body = call("GET", "/api/v1/knowledge-ops/events?page=1&page_size=50", token=ta)
        page = (body.get("data") or {}) if isinstance(body, dict) else {}
        event_rows = page.get("items") or []
        events_ok = (
            page.get("total") == expected_sampled and len(event_rows) == expected_sampled
            if seeded
            else page.get("total") == 0 and not event_rows
        )
        record(
            "events.list",
            st == 200 and body.get("code") == 0 and events_ok,
            f"HTTP {st} total={page.get('total')} rows={len(event_rows)} expected={expected_sampled}",
        )

        # -- weekly reports --------------------------------------------------
        # The tenant_admin has knowledge-ops permissions but no explicit
        # tenant-wide governance read, so the tenant-wide weekly report must
        # fail closed before the governance-delegated reader succeeds.
        st, body = call("GET", "/api/v1/knowledge-ops/weekly-reports?page=1&page_size=20", token=ta)
        code, msg = app_error(body)
        record(
            "weekly.tenant-admin-denied-list",
            st == 403
            and code == 403
            and msg == "weekly quality report requires governance.read on tenant",
            f"HTTP {st} code={code} message={msg!r}",
        )
        st, body = call("POST", "/api/v1/knowledge-ops/weekly-reports/generate", {}, ta)
        code, msg = app_error(body)
        record(
            "weekly.tenant-admin-denied-generate",
            st == 403
            and code == 403
            and msg == "weekly quality report requires governance.read on tenant",
            f"HTTP {st} code={code} message={msg!r}",
        )

        report_id = ""
        if seeded:
            st, body = call("POST", "/api/v1/knowledge-ops/weekly-reports/generate", {}, gv)
            data = (body.get("data") or {}) if isinstance(body, dict) else {}
            report = data.get("report") or {}
            report_id = report.get("id") or ""
            content = report.get("content") or {}
            keys = set(content.keys()) if isinstance(content, dict) else set()
            needed = {
                "week_start", "week_end", "as_of", "empty_tenant", "answer_quality",
                "datasets", "citation_audits", "answer_judge",
            }
            record(
                "weekly.generate",
                st == 200
                and data.get("created") is True
                and bool(report_id)
                and report.get("version") == 1
                and needed <= keys,
                f"HTTP {st} id={report_id} v={report.get('version')} "
                f"created={data.get('created')} keys={sorted(keys)}",
            )

            sampling_block = content.get("sampling") if isinstance(content, dict) else None
            record(
                "weekly.sampling-reflects-batch",
                isinstance(sampling_block, dict)
                and sampling_block.get("batch_id") == batch_id
                and sampling_block.get("sampled_count") == expected_sampled,
                f"sampling={sampling_block} expected={expected_sampled}",
            )

            for forbidden in ("score", "overall_score", "composite_score", "health"):
                present = isinstance(content, dict) and forbidden in content
                record(f"weekly.no-collapsed-{forbidden}", not present, f"present={present}")

            st, body = call("POST", "/api/v1/knowledge-ops/weekly-reports/generate", {}, gv)
            data = (body.get("data") or {}) if isinstance(body, dict) else {}
            report2 = data.get("report") or {}
            record(
                "weekly.regenerate-bumps-version",
                st == 200
                and data.get("created") is False
                and report2.get("id") == report_id
                and report2.get("version") == report.get("version", 0) + 1,
                f"HTTP {st} v={report2.get('version')} created={data.get('created')}",
            )

            st, body = call("GET", f"/api/v1/knowledge-ops/weekly-reports/{report_id}", token=gv)
            gotten = (body.get("data") or {}) if isinstance(body, dict) else {}
            record(
                "weekly.get",
                st == 200 and gotten.get("id") == report_id and isinstance(gotten.get("content"), dict),
                f"HTTP {st} id={gotten.get('id')} v={gotten.get('version')}",
            )
        else:
            for name in (
                "weekly.generate",
                "weekly.sampling-reflects-batch",
                "weekly.no-collapsed-score",
                "weekly.no-collapsed-overall_score",
                "weekly.no-collapsed-composite_score",
                "weekly.no-collapsed-health",
                "weekly.regenerate-bumps-version",
                "weekly.get",
            ):
                gap(
                    name,
                    "RGX_APP_POSTGRES_DSN is not set: weekly generation is skipped so no report is left behind",
                )

        st, body = call("GET", "/api/v1/knowledge-ops/weekly-reports?page=1&page_size=20", token=gv)
        page = (body.get("data") or {}) if isinstance(body, dict) else {}
        ids = [r.get("id") for r in (page.get("items") or [])]
        reports_ok = (report_id in ids) if seeded else (not ids and page.get("total") == 0)
        record(
            "weekly.list",
            st == 200 and reports_ok,
            f"HTTP {st} total={page.get('total')} has_report={report_id in ids}",
        )

        st, body = call("GET", "/api/v1/knowledge-ops/weekly-reports/v222missingreport", token=gv)
        code, msg = app_error(body)
        record(
            "weekly.get-unknown",
            st == 404 and code == 404 and msg == "weekly quality report not found",
            f"HTTP {st} code={code} message={msg!r}",
        )

        # -- feedback localization -------------------------------------------
        if seeded:
            st, body = call(
                "GET", f"/api/v1/knowledge-ops/events/{seeded_event_a}/localization", token=ta
            )
            loc = (body.get("data") or {}) if isinstance(body, dict) else {}
            loc_event = loc.get("event") or {}
            loc_diag = loc.get("diagnosis") or {}
            record(
                "localization.existing-event",
                st == 200
                and body.get("code") == 0
                and loc_event.get("id") == seeded_event_a
                and isinstance(loc_diag.get("attribution"), str)
                and bool(loc_diag.get("attribution"))
                and isinstance(loc.get("citations"), list),
                f"HTTP {st} event={loc_event.get('id')} attribution={loc_diag.get('attribution')}",
            )

            st, body = call(
                "GET", f"/api/v1/knowledge-ops/events/{sample_event_b}/localization", token=ta
            )
            loc_b = (body.get("data") or {}) if isinstance(body, dict) else {}
            loc_case = loc_b.get("eval_case") or {}
            record(
                "localization.linked-eval-case",
                st == 200
                and body.get("code") == 0
                and loc_case.get("eval_case_id") == eval_case_id
                and loc_case.get("eval_set_id") == eval_set_id,
                f"HTTP {st} event={sample_event_b} eval_case={loc_case.get('eval_case_id')}",
            )
        else:
            for name in ("localization.existing-event", "localization.linked-eval-case"):
                gap(name, "RGX_APP_POSTGRES_DSN is not set: no disposable-tenant ledger event exists")

        st, body = call(
            "GET", "/api/v1/knowledge-ops/events/v222missingevent/localization", token=ta
        )
        code, msg = app_error(body)
        record(
            "localization.unknown-event",
            st == 404 and code == 404 and msg == "knowledge ops event not found",
            f"HTTP {st} code={code} message={msg!r}",
        )

        st, body = call(
            "GET", "/api/v1/knowledge-ops/events/" + ("x" * 40) + "/localization", token=ta
        )
        code, msg = app_error(body)
        record(
            "localization.oversize-id-400",
            st == 400 and code == 40000 and msg == "event id is required",
            f"HTTP {st} code={code} message={msg!r}",
        )

        # -- eval judge ------------------------------------------------------
        st, body = call("GET", "/api/v1/eval-judge/runs?page=1&page_size=20", token=ta)
        page = (body.get("data") or {}) if isinstance(body, dict) else {}
        record(
            "eval-judge.list-runs",
            st == 200
            and body.get("code") == 0
            and isinstance(page.get("items"), list)
            and isinstance(page.get("total"), int),
            f"HTTP {st} total={page.get('total')} rows={len(page.get('items') or [])}",
        )

        st, body = call("GET", "/api/v1/eval-judge/runs/v222missingrun", token=ta)
        code, msg = app_error(body)
        record(
            "eval-judge.get-unknown-run",
            st == 404 and code == 404 and msg == "answer judge run not found",
            f"HTTP {st} code={code} message={msg!r}",
        )

        st, body = call("POST", "/api/v1/eval-judge/runs", {"evaluation_run_id": ""}, ta)
        code, msg = app_error(body)
        record(
            "eval-judge.request-requires-run-id",
            st == 400 and code == 40090 and msg == "evaluation_run_id is required",
            f"HTTP {st} code={code} message={msg!r}",
        )

        st, body = call("POST", "/api/v1/eval-judge/runs", [], ta)
        code, msg = app_error(body)
        record(
            "eval-judge.invalid-payload",
            st == 400 and code == 40090 and msg == "invalid answer judge request payload",
            f"HTTP {st} code={code} message={msg!r}",
        )

        st, body = call(
            "POST", "/api/v1/eval-judge/runs", {"evaluation_run_id": "v222missingevalrun"}, ta
        )
        code, msg = app_error(body)
        record(
            "eval-judge.request-unknown-run",
            st == 404 and code == 404 and msg == "evaluation run not found",
            f"HTTP {st} code={code} message={msg!r}",
        )

        # -- access controls -------------------------------------------------
        st, body = call("GET", "/api/v1/knowledge-ops/samples/batches", token="")
        code, _ = app_error(body)
        record(
            "access.bearer-required-sampling",
            st == 401 and code == 401,
            f"HTTP {st} code={code}",
        )

        st, body = call("GET", "/api/v1/knowledge-ops/weekly-reports", token="")
        code, _ = app_error(body)
        record(
            "access.bearer-required-weekly",
            st == 401 and code == 401,
            f"HTTP {st} code={code}",
        )

        for label, method, path, payload in [
            ("read-sampling-batches", "GET", "/api/v1/knowledge-ops/samples/batches", None),
            (
                "read-sampling-items",
                "GET",
                f"/api/v1/knowledge-ops/samples/batches/{batch_id}/items",
                None,
            ),
            ("write-samples-run", "POST", "/api/v1/knowledge-ops/samples/run", {}),
            ("read-weekly", "GET", "/api/v1/knowledge-ops/weekly-reports", None),
            ("write-weekly-generate", "POST", "/api/v1/knowledge-ops/weekly-reports/generate", {}),
            (
                "read-localization",
                "GET",
                "/api/v1/knowledge-ops/events/v222missingevent/localization",
                None,
            ),
            ("read-judge-runs", "GET", "/api/v1/eval-judge/runs", None),
            ("write-judge-run", "POST", "/api/v1/eval-judge/runs", {"evaluation_run_id": "x"}),
        ]:
            st, body = denied_call(method, path, payload, bu)
            code, msg = app_error(body)
            record(
                f"access.business-user-denied-{label}",
                st == 403 and code == 403 and msg == "insufficient permission",
                f"HTTP {st} code={code} message={msg!r}",
            )

    finally:
        for refresh in (gv_refresh, bu_refresh, ta_refresh, admin_refresh):
            if refresh:
                try:
                    call("POST", "/api/v1/auth/logout", {"refresh_token": refresh})
                except Exception:  # noqa: BLE001
                    pass
        for user_id in (governance_user_id, business_user_id, tenant_admin_id):
            if user_id:
                try:
                    call("DELETE", f"/api/v1/users/{user_id}", token=admin_token)
                except Exception:  # noqa: BLE001
                    pass
        if governance_role_id:
            try:
                call("DELETE", f"/api/v1/roles/{governance_role_id}", token=admin_token)
            except Exception:  # noqa: BLE001
                pass
        if tenant_id:
            try:
                call("DELETE", f"/api/v1/tenants/{tenant_id}?force=true", token=admin_token)
            except Exception:  # noqa: BLE001
                pass
            if conn is not None:
                try:
                    cleanup_db(conn, tenant_id)
                except Exception as exc:  # noqa: BLE001
                    print(f"cleanup warning: {type(exc).__name__}: {exc}", file=sys.stderr)
        if conn is not None:
            try:
                conn.close()
            except Exception:  # noqa: BLE001
                pass

    return finish(seeded)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except SystemExit:
        raise
    except Exception as exc:  # noqa: BLE001
        import traceback

        traceback.print_exc()
        print(f"quality_ops_contract: setup error: {exc}", file=sys.stderr)
        sys.exit(2)
