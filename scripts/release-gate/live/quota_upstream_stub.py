#!/usr/bin/env python
# -*- coding: utf-8 -*-
"""quota.upstream-stub — 一个只会「答好」或「答坏」的 OpenAI 兼容上游。

`gateway_quota_refusal.py` 要回答的问题是「被拒绝的请求算不算一次配额」。
回答它需要两个上游行为，而且要**可重复地**出现：

  * `ok-probe`     — 200 + 一段带 usage 的答复（对照组：计费表真的会动）
  * `refuse-probe` — 502 + 一段供应商错误文档（被拒：什么也没服务出去）
  * `slow-probe`   — 先睡 SLOW_SECONDS 再答（客户端断连那一格用）

两者必须是**同一个端点**上的两个模型名，否则「同样一条路，一个算一个不算」
就无从比较：调用方改的只该是请求体里的 `model`。

只依赖标准库，可以在本机跑，也可以像 151 上那样丢进容器：

    python3 quota_upstream_stub.py --port 8000

退出码：0 = 正常结束（SIGINT），1 = 参数错误。
"""
import argparse
import json
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HITS = {"ok": 0, "refuse": 0, "slow": 0, "models": 0, "health": 0}
LOCK = threading.Lock()


def say(line):
    sys.stdout.write(str(line) + "\n")
    sys.stdout.flush()


def completion_body(model, tokens_in, tokens_out):
    return {
        "id": "chatcmpl-stub",
        "object": "chat.completion",
        "created": int(time.time()),
        "model": model,
        "choices": [
            {
                "index": 0,
                "message": {"role": "assistant", "content": "stub answer"},
                "finish_reason": "stop",
            }
        ],
        "usage": {
            "prompt_tokens": tokens_in,
            "completion_tokens": tokens_out,
            "total_tokens": tokens_in + tokens_out,
        },
    }


def sse_body(model, tokens_in, tokens_out):
    """A minimal OpenAI-shaped SSE stream: two content frames + one usage frame."""
    frames = []
    for chunk in ("stub ", "answer"):
        frames.append(
            {
                "id": "chatcmpl-stub",
                "object": "chat.completion.chunk",
                "created": int(time.time()),
                "model": model,
                "choices": [{"index": 0, "delta": {"content": chunk}}],
            }
        )
    frames.append(
        {
            "id": "chatcmpl-stub",
            "object": "chat.completion.chunk",
            "created": int(time.time()),
            "model": model,
            "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}],
            "usage": {
                "prompt_tokens": tokens_in,
                "completion_tokens": tokens_out,
                "total_tokens": tokens_in + tokens_out,
            },
        }
    )
    return "".join("data: %s\n\n" % json.dumps(f) for f in frames) + "data: [DONE]\n\n"


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    slow_seconds = 30.0

    def log_message(self, fmt, *args):  # noqa: A003 — BaseHTTPRequestHandler hook
        say("%s %s" % (self.command, self.path))

    def _send(self, status, body, content_type="application/json"):
        raw = body.encode("utf-8") if isinstance(body, str) else body
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):  # noqa: N802 — BaseHTTPRequestHandler hook
        if self.path.startswith("/health"):
            with LOCK:
                HITS["health"] += 1
                snapshot = dict(HITS)
            self._send(200, json.dumps({"ok": True, "hits": snapshot}))
            return
        if self.path.startswith("/v1/models"):
            with LOCK:
                HITS["models"] += 1
            self._send(
                200,
                json.dumps(
                    {
                        "object": "list",
                        "data": [
                            {"id": "ok-probe", "object": "model"},
                            {"id": "refuse-probe", "object": "model"},
                        ],
                    }
                ),
            )
            return
        self._send(404, json.dumps({"error": {"message": "no such path"}}))

    def do_POST(self):  # noqa: N802 — BaseHTTPRequestHandler hook
        if not self.path.startswith("/v1/chat/completions"):
            self._send(404, json.dumps({"error": {"message": "no such path"}}))
            return
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b"{}"
        try:
            req = json.loads(raw)
        except ValueError:
            self._send(400, json.dumps({"error": {"message": "bad json"}}))
            return
        model = str(req.get("model") or "")
        stream = bool(req.get("stream"))

        if "slow" in model:
            with LOCK:
                HITS["slow"] += 1
            time.sleep(self.slow_seconds)

        if "refuse" in model:
            with LOCK:
                HITS["refuse"] += 1
            # The provider's own error document, the shape an OpenAI SDK reads when
            # the endpoint is down. Nothing is served, so nothing is owed.
            self._send(
                502,
                json.dumps(
                    {
                        "error": {
                            "message": "stub: upstream exploded",
                            "type": "upstream_error",
                            "code": "upstream_down",
                        }
                    }
                ),
            )
            return

        with LOCK:
            HITS["ok"] += 1
        tokens_in, tokens_out = 10, 5
        if stream:
            self._send(
                200,
                sse_body(model, tokens_in, tokens_out),
                content_type="text/event-stream",
            )
            return
        self._send(200, json.dumps(completion_body(model, tokens_in, tokens_out)))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--host", default="0.0.0.0")
    parser.add_argument("--port", type=int, default=8000)
    parser.add_argument(
        "--slow-seconds",
        type=float,
        default=30.0,
        help="how long slow-probe sleeps before answering",
    )
    args = parser.parse_args(argv)
    Handler.slow_seconds = args.slow_seconds
    server = ThreadingHTTPServer((args.host, args.port), Handler)
    say("quota upstream stub listening on %s:%d" % (args.host, args.port))
    say("  ok-probe -> 200 (+usage)   refuse-probe -> 502   slow-probe -> sleep %.0fs" % args.slow_seconds)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        say("stopping")
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
