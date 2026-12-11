#!/usr/bin/env python3
"""演示实例（REST 源）：一个「制度库」集合接口 + 一组改数据的运维接口。

被 ragflow-x 的 `rest_json` 连接器当成真实外部 REST 源：
  * 列表：GET /api/v1/sops?page=1&limit=100  ->  {"code":0,"data":{"items":[...],"total":6}}
  * 单条：GET /api/v1/sops/{id}
  * 条目字段：id（业务 ID）、title、body、category、internal_memo（内部备注，不发布）、updated_at
  * 鉴权：设置 API_KEY 后，/api/v1/sops* 需要 `X-API-Key`

运维面（只有人和脚本用，连接器从不读）：改一条 / 增一条 / 硬删一条 / 重置。
演示「源侧变化 → 下一轮同步只看到这一条变化」全靠它。

  GET    /api/v1/_admin/state                 读回全部记录
  PUT    /api/v1/_admin/sops/{id}             改一条（自动推进 updated_at）
  POST   /api/v1/_admin/sops?at=head|tail     新增一条（at=head 插在首页之前）
  DELETE /api/v1/_admin/sops/{id}             硬删除
  POST   /api/v1/_admin/reset                 重置成 6 条种子

只依赖标准库；状态落在 STATE_FILE，所以「源里到底有什么」随时能读回来。
"""
import json
import os
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

STATE_FILE = os.environ.get("STATE_FILE", "/app/data/sops.json")
API_KEY = os.environ.get("API_KEY", "")
LOCK = threading.Lock()

BASE_TS = "2026-11-01T01:00:00Z"

SEED = [
    {"id": "SOP-WEB-01", "title": "班组安全活动日",
     "body": "班组每周开展一次安全活动，每次不少于三十分钟，记录班组名称、参加人与议题。",
     "category": "班组建设", "internal_memo": "内部备注：活动记录表编号 ACT-01。"},
    {"id": "SOP-WEB-02", "title": "隐患排查治理闭环",
     "body": "隐患登记后确定整改责任人与期限，整改完成经复查合格方可销号，重大隐患报属地部门备案。",
     "category": "隐患排查", "internal_memo": "内部备注：隐患台账编号 HZ-02。"},
    {"id": "SOP-WEB-03", "title": "劳保用品发放标准",
     "body": "安全帽每三十个月更换一次，防砸鞋每十二个月更换一次，发放记录由领用人签字确认。",
     "category": "个体防护", "internal_memo": "内部备注：供应商编号 PPE-03。"},
    {"id": "SOP-WEB-04", "title": "有限空间作业监护",
     "body": "有限空间作业全程设专人监护，监护人不得离开作业现场，作业中断超过三十分钟重新检测。",
     "category": "作业许可", "internal_memo": "内部备注：监护证编号 GUARD-04。"},
    {"id": "SOP-WEB-05", "title": "消防设施月度检查",
     "body": "灭火器每月检查压力表与铅封，消火栓每季度出水试验一次，检查结果录入消防档案。",
     "category": "消防安全", "internal_memo": "内部备注：消防档案编号 FIRE-05。"},
    {"id": "SOP-WEB-06", "title": "安全培训档案管理",
     "body": "三级安全教育、特种作业培训、年度再培训的记录与考核试卷一并归档，保存期限不少于三年。",
     "category": "教育培训", "internal_memo": "内部备注：培训档案编号 EDU-06。"},
]


def now_iso():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def seeded():
    return [dict(r, updated_at=BASE_TS) for r in SEED]


def load():
    if not os.path.exists(STATE_FILE):
        return seeded()
    with open(STATE_FILE, encoding="utf-8") as fh:
        return json.load(fh)


def save(rows):
    tmp = STATE_FILE + ".tmp"
    with open(tmp, "w", encoding="utf-8") as fh:
        json.dump(rows, fh, ensure_ascii=False, indent=2)
    os.replace(tmp, STATE_FILE)


class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def _json(self, status, payload):
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _body(self):
        length = int(self.headers.get("Content-Length") or 0)
        if not length:
            return {}
        raw = self.rfile.read(length).decode("utf-8", "replace")
        try:
            return json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            return {}

    def _authed(self):
        if not API_KEY:
            return True
        return self.headers.get("X-API-Key") == API_KEY

    def do_GET(self):
        u = urlparse(self.path)
        q = parse_qs(u.query)
        path = u.path.rstrip("/")
        if path == "/health":
            return self._json(200, {"status": "ok", "count": len(load())})
        if path == "/api/v1/_admin/state":
            return self._json(200, {"items": load()})
        if not self._authed():
            return self._json(401, {"error": "missing or wrong X-API-Key"})
        if path == "/api/v1/sops":
            rows = load()
            try:
                page = max(1, int(q.get("page", ["1"])[0]))
                limit = max(1, min(1000, int(q.get("limit", ["100"])[0])))
            except ValueError:
                return self._json(400, {"error": "page/limit must be integers"})
            start = (page - 1) * limit
            return self._json(200, {"code": 0, "data": {"items": rows[start:start + limit], "total": len(rows)}})
        if u.path.startswith("/api/v1/sops/"):
            ident = u.path.rsplit("/", 1)[-1]
            for row in load():
                if row["id"] == ident:
                    return self._json(200, row)
            return self._json(404, {"error": "no such sop"})
        return self._json(404, {"error": "not found"})

    def do_PUT(self):
        if not self._authed():
            return self._json(401, {"error": "missing or wrong X-API-Key"})
        u = urlparse(self.path)
        if not u.path.startswith("/api/v1/_admin/sops/"):
            return self._json(404, {"error": "not found"})
        ident = u.path.rsplit("/", 1)[-1]
        patch = self._body()
        with LOCK:
            rows = load()
            for row in rows:
                if row["id"] != ident:
                    continue
                for key, val in patch.items():
                    if key in ("title", "body", "category"):
                        row[key] = val
                row["updated_at"] = now_iso()
                save(rows)
                return self._json(200, row)
        return self._json(404, {"error": "no such sop"})

    def do_POST(self):
        if not self._authed():
            return self._json(401, {"error": "missing or wrong X-API-Key"})
        u = urlparse(self.path)
        path = u.path.rstrip("/")
        if path == "/api/v1/_admin/reset":
            with LOCK:
                rows = seeded()
                save(rows)
            return self._json(200, {"ok": True, "count": len(rows)})
        if path != "/api/v1/_admin/sops":
            return self._json(404, {"error": "not found"})
        q = parse_qs(u.query)
        body = self._body()
        with LOCK:
            rows = load()
            next_id = "SOP-WEB-%02d" % (len(rows) + 1)
            while any(r["id"] == next_id for r in rows):
                next_id += "x"
            row = {
                "id": body.get("id") or next_id,
                "title": body.get("title") or "新增制度",
                "body": body.get("body") or "",
                "category": body.get("category") or "新增",
                "internal_memo": body.get("internal_memo") or "内部备注：新增记录。",
                "updated_at": now_iso(),
            }
            # at=head 让新条目插到第一条之前：整个分页窗口后移一格。身份若是
            # 「第几条」而不是业务 ID，这里就会表现成「六条全变了」。
            if q.get("at", ["tail"])[0] == "head":
                rows.insert(0, row)
            else:
                rows.append(row)
            save(rows)
        return self._json(200, row)

    def do_DELETE(self):
        if not self._authed():
            return self._json(401, {"error": "missing or wrong X-API-Key"})
        u = urlparse(self.path)
        if not u.path.startswith("/api/v1/_admin/sops/"):
            return self._json(404, {"error": "not found"})
        ident = u.path.rsplit("/", 1)[-1]
        with LOCK:
            rows = load()
            kept = [r for r in rows if r["id"] != ident]
            if len(kept) == len(rows):
                return self._json(404, {"error": "no such sop"})
            save(kept)
        return self._json(200, {"deleted": ident})


def main():
    port = int(os.environ.get("PORT", "8000"))
    if not os.path.exists(STATE_FILE):
        save(seeded())
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
