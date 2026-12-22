#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""P2 新面（R19 模板治理 / R20 定时计划）真实环境冒烟。

为什么单独一支脚本：这两面都**不需要模型调用**（模板发布是元数据写入，定时计划是纯函数
算术 + 一次性落库），而 `report_live_verify.py` 一轮要 20 分钟以上（5 节 × 2 版）。
把「新路由 + 新列 + 新错误码」压在秒级冒烟里，生成链的回归仍由主探针负责。

覆盖：
  - R19 工作区发布新版本 / 同内容幂等（created=false 不涨版本）/ PUT 幂等 / 退休仍列出；
    以及「平台基线不 tenant 运行期可改」这条守卫（400 + 44101/44105）。
  - R20 `GET/PUT/DELETE /api/v1/reports/:id/schedule`：空计划回 null、创建 201、
    `next_run_at` 服务端算且以 Z 结尾（UTC）、改 cadence 200、非法 cadence/越界
    tz_offset_min → 400/44105、DELETE 幂等 204。

不自建租户就跑不出 R19：单租户测试环境的 admin 本身在平台租户里，平台目录对它只读，
这是 R19 的有意设计。所以本脚本会建一个 `p2-smoke-*` 租户 + 其 tenant_admin，
结束后删除；数据集与报告同样自建自删（doc 44 §3）。

evidence：`tmp/p2-smoke-<stamp>/`；退出码 0 全 PASS / 1 有 FAIL / 2 环境不可用。
"""

from __future__ import annotations

import json
import os
import sys
import time
import uuid

import requests

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
BASE = os.environ.get("RGX_VERIFY_BASE", "").rstrip("/")
STAMP = os.environ.get("RGX_VERIFY_STAMP") or time.strftime("%y%m%d-%H%M%S")
# The gate hands every suite an EVIDENCE_DIR; a hand run gets the old tmp/ layout.
ROOT = os.environ.get("EVIDENCE_DIR") or os.path.join(REPO, "tmp", f"p2-smoke-{STAMP}")
os.makedirs(ROOT, exist_ok=True)

results = []


class Fail(Exception):
    pass


class Broken(Exception):
    pass


def expect(cond, msg):
    if not cond:
        raise Fail(msg)


def password():
    value = (os.environ.get("RGX_VERIFY_PASSWORD") or os.environ.get("RGX_PASSWORD") or "").strip()
    if not value:
        raise Broken("RGX_PASSWORD / RGX_VERIFY_PASSWORD is required")
    return value


def dump(name, obj):
    with open(os.path.join(ROOT, name + ".json"), "w", encoding="utf-8") as fh:
        json.dump(obj, fh, ensure_ascii=False, indent=2, default=str)


def main():
    if not BASE:
        raise Broken("RGX_BASE / RGX_VERIFY_BASE is required")
    session = requests.Session()
    token = ""

    def api(method, path, body=None, headers=None, expect_status=None):
        h = dict(headers or {})
        if token:
            h["Authorization"] = "Bearer " + token
        resp = session.request(method, BASE + path, json=body, headers=h, timeout=180)
        try:
            payload = resp.json()
        except ValueError:
            payload = {"_raw": resp.text[:400]}
        if expect_status is not None and resp.status_code != expect_status:
            raise Fail(f"{method} {path} 期望 {expect_status}，实得 {resp.status_code}："
                       f"{json.dumps(payload, ensure_ascii=False)[:300]}")
        return resp.status_code, payload

    def ok(method, path, body=None, headers=None):
        status, payload = api(method, path, body, headers)
        if not 200 <= status < 300 or payload.get("code") != 0:
            raise Fail(f"{method} {path} -> {status} {json.dumps(payload, ensure_ascii=False)[:300]}")
        return payload.get("data")

    def case(name, fn):
        started = time.time()
        try:
            detail = fn() or ""
            results.append((name, "PASS", round(time.time() - started, 1), detail))
            print(f"[PASS] {name} {detail}")
        except Fail as exc:
            results.append((name, "FAIL", round(time.time() - started, 1), str(exc)))
            print(f"[FAIL] {name} {exc}")
        except Broken:
            raise
        except Exception as exc:  # noqa: BLE001 - the report needs the raw cause
            results.append((name, "FAIL", round(time.time() - started, 1), repr(exc)))
            print(f"[FAIL] {name} {exc!r}")

    # -- login ------------------------------------------------------------
    status, payload = api("POST", "/api/v1/auth/login",
                         {"username": "admin", "password": password()}, expect_status=200)
    token = (payload.get("data") or {}).get("token") or ""
    if not token:
        raise Broken("login returned no token")

    created_report = {"id": ""}
    created_dataset = {"id": ""}
    created_tenant = {"id": ""}

    def templates_list():
        return ok("GET", "/api/v1/report-templates")

    def workspace_token():
        """单租户测试环境的 admin 就在平台租户里：平台目录对它只读（R19 有意设计）。
        要验工作区发布/退休，必须另起一个租户 —— 那是真实部署里租户的形状。"""
        name = f"p2-smoke-{STAMP}"
        tenant = ok("POST", "/api/v1/tenants", {"name": name})
        created_tenant["id"] = tenant["id"]
        username = f"p2-smoke-{STAMP}"
        ok("POST", "/api/v1/users", {
            "username": username, "password": "Verify#2026a", "role": "tenant_admin",
            "tenant_id": tenant["id"], "email": f"{username}@example.invalid"})
        status, payload = api("POST", "/api/v1/auth/login",
                              {"username": username, "password": "Verify#2026a"})
        token_ = (payload.get("data") or {}).get("token") or ""
        expect(token_, "新租户用户登录未返回 token")
        return token_

    def case_template_publish():
        """R19：工作区发布 → 同内容幂等 → PUT 幂等 → 退休仍列出。"""
        headers = {"Authorization": "Bearer " + workspace_token()}

        def ws(method, path, body=None):
            resp = session.request(method, BASE + path, json=body, headers=headers, timeout=120)
            payload = resp.json() if "json" in resp.headers.get("Content-Type", "") else {}
            expect(resp.status_code == 200,
                   f"{method} {path} 期望 200，实得 {resp.status_code}："
                   f"{json.dumps(payload, ensure_ascii=False)[:300]}")
            expect(payload.get("code") == 0,
                   f"{method} {path} code={payload.get('code')}："
                   f"{json.dumps(payload, ensure_ascii=False)[:300]}")
            return payload.get("data")

        rows = ws("GET", "/api/v1/report-templates")
        expect(isinstance(rows, list) and rows, "新租户看不到平台基线")
        platform_row = next(r for r in rows if r.get("source") == "platform")
        expect(platform_row.get("editable") is False,
               f"平台基线 editable={platform_row.get('editable')}（应 false）")

        key = f"smoke.{STAMP}"
        body = {"key": key, "payload": platform_row["payload"]}
        created = ws("POST", "/api/v1/report-templates", body)
        expect(created["created"] is True, f"首次发布 created={created['created']}")
        expect(created["template"]["version"] == 1,
               f"工作区版本应从 1 起：{created['template']['version']}")
        expect(created["template"]["source"] == "workspace",
               f"source={created['template']['source']}（应 workspace）")
        expect(created["template"]["editable"] is True, "自己发布的版本应 editable")
        dump("template-publish", created)

        replay = ws("POST", "/api/v1/report-templates", body)
        expect(replay["created"] is False, f"同内容重放 created={replay['created']}（应 false）")
        expect(replay["template"]["version"] == 1,
               f"同内容重放不得涨版本：{replay['template']['version']}")

        edited = ws("PUT", f"/api/v1/report-templates/{key}", {"payload": platform_row["payload"]})
        expect(edited["created"] is False and edited["template"]["version"] == 1,
               f"PUT 同内容应幂等：created={edited['created']} v={edited['template']['version']}")

        retired = ws("POST", f"/api/v1/report-templates/{key}/retire")
        expect(retired["template"]["retired"] is True, "退休后 retired 应 true")
        dump("template-retire", retired)

        listed = ws("GET", "/api/v1/report-templates")
        mine = [r for r in listed if r.get("template_key") == key]
        expect(mine and mine[0]["retired"] is True, "退休行必须仍列出（历史报告要可解释）")
        return f"key={key} v1→retired"

    def case_template_platform():
        """平台基线不可在工作区改：PUT 平台 key 必须被守卫拒绝。"""
        rows = templates_list()
        target = next((r for r in rows if r.get("source") == "platform"), None)
        if not target:
            return "平台基线未登记（工作区已全部 fork）"
        status, payload = api("PUT", f"/api/v1/report-templates/{target['template_key']}",
                              {"payload": target["payload"]})
        expect(status == 400, f"改平台基线期望 400，实得 {status}")
        expect(payload.get("code") in {44105, 44101},
               f"改平台基线错误码 {payload.get('code')}（应 44105/44101）")
        dump("template-platform-put", {"status": status, "body": payload})
        return f"{target['template_key']} -> {status}/{payload.get('code')}"

    def prepare_dataset():
        """冒烟只要一个「已解析且有 chunk」的数据集：自建、结尾删除。"""
        ds = ok("POST", "/api/v1/datasets", {"name": f"p2-smoke-{STAMP}"})
        ds_id = ds.get("id")
        created_dataset["id"] = ds_id
        doc = os.path.join(REPO, "test",
                           "山东省属企业及其下属企业安全生产风险点防控情况的报告-docs",
                           "山东科创企业安全风险点防控情况统计说明.md")
        expect(os.path.isfile(doc), f"语料缺文件：{doc}")
        with open(doc, "rb") as fh:
            blob = fh.read()
        resp = session.post(f"{BASE}/api/v1/datasets/{ds_id}/documents",
                            headers={"Authorization": "Bearer " + token},
                            files={"file": (os.path.basename(doc), blob)},
                            data={"source_key": os.path.basename(doc)}, timeout=300)
        payload = resp.json()
        expect(payload.get("code") == 0,
               f"上传失败：{json.dumps(payload, ensure_ascii=False)[:300]}")
        doc_id = (payload.get("data") or {}).get("id")
        ok("POST", f"/api/v1/datasets/{ds_id}/parse", {"document_ids": [doc_id]})
        deadline = time.time() + 300
        while time.time() < deadline:
            docs = ok("GET", f"/api/v1/datasets/{ds_id}/documents") or []
            row = next((d for d in docs if d.get("id") == doc_id), None)
            if row and str(row.get("status")) == "3" and int(row.get("chunk_count") or 0) > 0:
                return ds_id
            if row and str(row.get("status")) == "4":
                raise Fail(f"解析失败：{row.get('progress_msg')}")
            time.sleep(5)
        raise Fail("解析超时")

    def case_schedule_crud():
        """R20：一次性计划落库、next_run_at 由服务端算、更新/删除幂等。"""
        dataset_id = prepare_dataset()
        body = {
            "title": f"定时冒烟 {STAMP}", "question": "本季度差旅报销是否符合差旅制度？",
            "template_key": "report-compliance", "template_version": 0,
            "datasets": [{"role": "primary", "dataset_id": dataset_id}],
            "outline_confirmation": "required",
        }
        created = ok("POST", "/api/v1/reports", body, {"Idempotency-Key": str(uuid.uuid4())})
        report_id = created["report"]["id"]
        created_report["id"] = report_id

        empty = ok("GET", f"/api/v1/reports/{report_id}/schedule")
        expect(empty.get("schedule") is None, f"新报告应无计划：{empty}")

        _, payload = api("PUT", f"/api/v1/reports/{report_id}/schedule", {
            "cadence": "daily", "hour": 9, "minute": 30,
            "tz_offset_min": 480, "update_mode": "reuse_static", "enabled": True,
        }, expect_status=201)
        view = payload.get("data") or {}
        expect(view.get("cadence") == "daily", f"cadence={view.get('cadence')}")
        expect(view.get("update_mode") == "reuse_static", f"update_mode={view.get('update_mode')}")
        expect(str(view.get("next_run_at", "")).endswith("Z"),
               f"next_run_at 应 UTC 存储：{view.get('next_run_at')}")
        expect(not view.get("last_status"), f"新计划 last_status 应为空：{view.get('last_status')}")
        dump("schedule-created", view)

        weekly = ok("PUT", f"/api/v1/reports/{report_id}/schedule", {
            "cadence": "weekly", "weekday": 3, "hour": 8, "minute": 0,
            "tz_offset_min": 480, "update_mode": "full",
        })
        expect(weekly.get("cadence") == "weekly", f"改为 weekly 失败：{weekly.get('cadence')}")
        expect(weekly.get("weekday") == 3, f"weekday={weekly.get('weekday')}")

        bad_cadence, bad_body = api("PUT", f"/api/v1/reports/{report_id}/schedule",
                                    {"cadence": "hourly", "hour": 1, "minute": 0})
        expect(bad_cadence == 400 and bad_body.get("code") == 44105,
               f"非法 cadence 应 400/44105，实得 {bad_cadence}/{bad_body.get('code')}")
        bad_tz, bad_tz_body = api("PUT", f"/api/v1/reports/{report_id}/schedule",
                                  {"cadence": "daily", "hour": 1, "minute": 0, "tz_offset_min": 900})
        expect(bad_tz == 400 and bad_tz_body.get("code") == 44105,
               f"越界 tz_offset_min 应 400/44105，实得 {bad_tz}/{bad_tz_body.get('code')}")

        for round_ in (1, 2):
            resp = session.request("DELETE", f"{BASE}/api/v1/reports/{report_id}/schedule",
                                   headers={"Authorization": "Bearer " + token}, timeout=60)
            expect(resp.status_code == 204,
                   f"第 {round_} 次 DELETE 应 204，实得 {resp.status_code}")
        after = ok("GET", f"/api/v1/reports/{report_id}/schedule")
        expect(after.get("schedule") is None, f"删除后应回 null：{after}")
        return f"report={report_id} daily→weekly→null"

    case("R19-模板发布与退休", case_template_publish)
    case("R19-平台基线守卫", case_template_platform)
    case("R20-定时计划读写删", case_schedule_crud)

    # -- cleanup ----------------------------------------------------------
    if created_dataset["id"]:
        try:
            api("DELETE", f"/api/v1/datasets/{created_dataset['id']}")
        except Exception:  # noqa: BLE001
            pass
    if created_tenant["id"]:
        try:
            # The tenant owns its smoke tenant_admin (and audit/job rows); the product
            # only removes a non-empty tenant through the explicit force path.
            api("DELETE", f"/api/v1/tenants/{created_tenant['id']}?force=true")
        except Exception:  # noqa: BLE001
            pass
    if created_report["id"]:
        try:
            api("DELETE", f"/api/v1/reports/{created_report['id']}?force=true")
        except Exception:  # noqa: BLE001 - cleanup must not mask the result
            pass

    path = os.path.join(ROOT, "report.md")
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(f"# P2 新面冒烟 {STAMP}\n\n- 环境：{BASE}\n- 账号：admin\n\n")
        fh.write("| 用例 | 结果 | 耗时(s) | 详情 |\n| --- | --- | --- | --- |\n")
        for name, status, seconds, detail in results:
            fh.write(f"| {name} | {status} | {seconds} | {detail.replace('|', '/')[:200]} |\n")

    failed = [r for r in results if r[1] == "FAIL"]
    print(f"\n== {len(results) - len(failed)}/{len(results)} PASS，证据 {path}")
    return 1 if failed else 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Broken as exc:
        print(f"环境不可用：{exc}")
        sys.exit(2)
    except Exception:  # noqa: BLE001 - 未分类异常也是缺陷，但不能算「环境不可用」
        import traceback
        traceback.print_exc()
        sys.exit(1)
