#!/usr/bin/env python3
"""Recording OpenAI-compatible provider used only for audit evidence.

Listens on 127.0.0.1:8899. Records each /v1/chat/completions request body to
RECORDER_LOG as one JSON line (plus a small header subset, never auth). Replies
with a canned streaming completion so no live model is invoked.
"""
import json
import os
import sys
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LOG = os.environ.get("RECORDER_LOG", "requests.jsonl")
MODEL = "recorder-model"
# Optional JSON tool call for the first agent request, used by provenance
# probes (otherwise the recorder asks mpm_system health_check).
TOOL_ARGS = os.environ.get("RECORDER_ARGS_JSON")


def log(record):
    with open(LOG, "a", encoding="utf-8") as f:
        f.write(json.dumps(record, ensure_ascii=False) + "\n")


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        pass

    def _read_body(self):
        length = int(self.headers.get("Content-Length") or 0)
        if length:
            return self.rfile.read(length)
        if (self.headers.get("Transfer-Encoding") or "").lower() == "chunked":
            data = b""
            while True:
                line = self.rfile.readline().strip()
                size = int(line.split(b";")[0], 16)
                if size == 0:
                    self.rfile.readline()
                    break
                data += self.rfile.read(size)
                self.rfile.readline()
            return data
        return b""

    def do_GET(self):
        if self.path.rstrip("/") == "/v1/models":
            body = json.dumps({
                "object": "list",
                "data": [{"id": MODEL, "object": "model", "owned_by": "audit"}],
            }).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_POST(self):
        raw = self._read_body()
        try:
            body = json.loads(raw.decode("utf-8"))
        except Exception:
            body = {"_unparsed": raw.decode("utf-8", "replace")}
        log({
            "t": time.time(),
            "path": self.path,
            "headers": {
                k: v for k, v in self.headers.items()
                if k.lower() in ("content-type", "user-agent", "accept", "x-stainless-lang")
            },
            "body": body,
        })
        if self.path.rstrip("/").endswith("/chat/completions"):
            self._completion(body)
        else:
            self.send_response(404)
            self.send_header("Content-Length", "0")
            self.end_headers()

    def _completion(self, body):
        stream = bool(body.get("stream"))
        mode = os.environ.get("RECORDER_MODE", "text")
        msgs = body.get("messages") or []
        has_tool_result = any(m.get("role") == "tool" for m in msgs if isinstance(m, dict))
        is_compaction = any(
            isinstance(m, dict) and m.get("role") == "user"
            and "You MUST summarize the conversation above" in (m.get("content") or "")
            for m in msgs
        )
        if mode == "compaction" and is_compaction:
            summary = (
                "## Objective\n- Complete the disposable audit probe.\n\n"
                "## Requirements\n- Reply exactly as instructed.\n\n"
                "## Decisions\n- (none)\n\n"
                "## Work State\n### Completed\n- (none)\n\n"
                "### Active\n- Awaiting the final reply.\n\n"
                "### Blocked\n- (none)\n\n"
                "## Next Move\n1. Reply exactly: E2E_DONE\n\n"
                "## Relevant Files\n- (none)\n\n"
                "## Important Context\n- (none)\n"
            )
            if not stream:
                payload = {
                    "id": "chatcmpl-audit",
                    "object": "chat.completion",
                    "created": int(time.time()),
                    "model": MODEL,
                    "choices": [{"index": 0, "message": {"role": "assistant", "content": summary}, "finish_reason": "stop"}],
                    "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
                }
                data = json.dumps(payload).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)
                return
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Cache-Control", "no-cache")
            self.send_header("Connection", "keep-alive")
            self.send_header("Transfer-Encoding", "chunked")
            self.end_headers()

            def chunk3(obj):
                data = ("data: " + json.dumps(obj) + "\n\n").encode()
                self.wfile.write(("%x\r\n" % len(data)).encode() + data + b"\r\n")
                self.wfile.flush()

            base = {"id": "chatcmpl-audit", "object": "chat.completion.chunk", "created": int(time.time()), "model": MODEL}
            chunk3({**base, "choices": [{"index": 0, "delta": {"role": "assistant", "content": summary}, "finish_reason": None}]})
            chunk3({**base, "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}],
                    "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
            done = b"data: [DONE]\n\n"
            self.wfile.write(("%x\r\n" % len(done)).encode() + done + b"\r\n")
            self.wfile.write(b"0\r\n\r\n")
            self.wfile.flush()
            return
        want_tool = mode == "toolcall" and not has_tool_result
        if want_tool and not stream:
            payload = {
                "id": "chatcmpl-audit",
                "object": "chat.completion",
                "created": int(time.time()),
                "model": MODEL,
                "choices": [{
                    "index": 0,
                    "message": {
                        "role": "assistant",
                        "content": None,
                        "tool_calls": [{
                            "id": "call_audit_1",
                            "type": "function",
                            "function": {
                                "name": "mpm_memory" if TOOL_ARGS else "mpm_system",
                                "arguments": TOOL_ARGS or json.dumps({"action": "health_check", "params": {}}),
                            },
                        }],
                    },
                    "finish_reason": "tool_calls",
                }],
                "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
            }
            data = json.dumps(payload).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return
        if want_tool and stream:
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Cache-Control", "no-cache")
            self.send_header("Connection", "keep-alive")
            self.send_header("Transfer-Encoding", "chunked")
            self.end_headers()

            def chunk2(obj):
                data = ("data: " + json.dumps(obj) + "\n\n").encode()
                self.wfile.write(("%x\r\n" % len(data)).encode() + data + b"\r\n")
                self.wfile.flush()

            base = {
                "id": "chatcmpl-audit",
                "object": "chat.completion.chunk",
                "created": int(time.time()),
                "model": MODEL,
            }
            chunk2({**base, "choices": [{"index": 0, "delta": {"role": "assistant", "content": ""}, "finish_reason": None}]})
            chunk2({**base, "choices": [{"index": 0, "delta": {"tool_calls": [{
                "index": 0,
                "id": "call_audit_1",
                "type": "function",
                "function": {"name": "mpm_memory" if TOOL_ARGS else "mpm_system", "arguments": TOOL_ARGS or json.dumps({"action": "health_check", "params": {}})},
            }]}, "finish_reason": None}]})
            chunk2({**base, "choices": [{"index": 0, "delta": {}, "finish_reason": "tool_calls"}],
                    "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
            done = b"data: [DONE]\n\n"
            self.wfile.write(("%x\r\n" % len(done)).encode() + done + b"\r\n")
            self.wfile.write(b"0\r\n\r\n")
            self.wfile.flush()
            return
        if not stream:
            payload = {
                "id": "chatcmpl-audit",
                "object": "chat.completion",
                "created": int(time.time()),
                "model": MODEL,
                "choices": [{
                    "index": 0,
                    "message": {"role": "assistant", "content": "E2E_DONE"},
                    "finish_reason": "stop",
                }],
                "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
            }
            data = json.dumps(payload).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "keep-alive")
        self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()

        def chunk(obj):
            data = ("data: " + json.dumps(obj) + "\n\n").encode()
            self.wfile.write(("%x\r\n" % len(data)).encode() + data + b"\r\n")
            self.wfile.flush()

        base = {
            "id": "chatcmpl-audit",
            "object": "chat.completion.chunk",
            "created": int(time.time()),
            "model": MODEL,
        }
        chunk({**base, "choices": [{"index": 0, "delta": {"role": "assistant", "content": ""}, "finish_reason": None}]})
        chunk({**base, "choices": [{"index": 0, "delta": {"content": "E2E_DONE"}, "finish_reason": None}]})
        chunk({**base, "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}],
               "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
        done = b"data: [DONE]\n\n"
        self.wfile.write(("%x\r\n" % len(done)).encode() + done + b"\r\n")
        self.wfile.write(b"0\r\n\r\n")
        self.wfile.flush()


if __name__ == "__main__":
    port = int(os.environ.get("RECORDER_PORT", "8899"))
    open(LOG, "w").close()
    ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
