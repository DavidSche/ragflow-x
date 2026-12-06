#!/usr/bin/env python3
"""外部工单系统的最小替身（练习用，不依赖任何三方库）。

画布里的 Invoke 节点向 `POST /api/workorders` 发 JSON；本服务把它逐行追加到
`workorders.jsonl`，并用同一份内容生成一个工单号返回。这样「画布到底发了什么」
不是猜的——它就在文件里，且与返回值同一个来源。

跑法见 `doc/user/zh-CN/agent-lab/README.md`「练习五」。
"""
import json, os, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LOG = os.environ.get("WORKORDER_LOG", "/app/workorders.jsonl")


class Handler(BaseHTTPRequestHandler):
    def _json(self, status, payload):
        body = json.dumps(payload, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path.rstrip("/") in ("/health", "/"):
            return self._json(200, {"status": "ok", "log": LOG, "count": len(self._records())})
        # GET /api/workorders is the read-back side: it answers with exactly the
        # records that were appended, so a demo can prove "the canvas really sent
        # this" without asking anyone to open a shell in the container.
        if self.path.rstrip("/") == "/api/workorders":
            return self._json(200, {"items": self._records()})
        return self._json(404, {"error": "not found"})

    @staticmethod
    def _records():
        if not os.path.exists(LOG):
            return []
        out = []
        with open(LOG, encoding="utf-8") as f:
            for line in f:
                line = line.strip()
                if line:
                    try:
                        out.append(json.loads(line))
                    except json.JSONDecodeError:
                        out.append({"_unparsed": line})
        return out

    def do_POST(self):
        if self.path.rstrip("/") != "/api/workorders":
            return self._json(404, {"error": "not found"})
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode("utf-8", "replace")
        try:
            payload = json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            payload = {"_unparsed": raw}
        record = {"received_at": time.strftime("%Y-%m-%dT%H:%M:%S"), "payload": payload}
        with open(LOG, "a", encoding="utf-8") as f:
            f.write(json.dumps(record, ensure_ascii=False) + "\n")
        seq = sum(1 for _ in open(LOG, encoding="utf-8")) if os.path.exists(LOG) else 1
        return self._json(200, {"accepted": True, "workorder_id": f"WO-{seq:04d}", "echo": payload})

    def log_message(self, fmt, *args):
        print("%s %s" % (self.address_string(), fmt % args), flush=True)


if __name__ == "__main__":
    port = int(os.environ.get("PORT", "8000"))
    print(f"workorder stand-in listening on :{port}, log={LOG}", flush=True)
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()
