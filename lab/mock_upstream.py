"""A fake OpenAI-compatible upstream with fixed usage, so that every request has a known price.

    python3 mock_upstream.py PORT [fail]

With "fail" every request is answered 500. Otherwise a request whose last message is FAIL500 is
answered 500, and one whose last message is SLOW takes a second. GET /_seen lists what arrived.
"""
import json, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PROMPT, COMPLETION = 100000, 50000
FAIL = len(sys.argv) > 2 and sys.argv[2] == "fail"
seen = []
lock = threading.Lock()


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def send(self, status, body, kind="application/json"):
        self.send_response(status)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/_seen":
            with lock:
                self.send(200, json.dumps(seen).encode())
        else:
            self.send(200, json.dumps({"object": "list", "data": []}).encode())

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        data = json.loads(raw or b"{}")
        with lock:
            seen.append({"path": self.path, "model": data.get("model"), "keys": sorted(data.keys())})
        last = (data.get("messages") or [{}])[-1].get("content")
        if FAIL or last == "FAIL500":
            self.send(500, json.dumps({"error": {"message": "mock upstream failure", "type": "server_error"}}).encode())
            return
        if last == "SLOW":
            time.sleep(1.0)
        usage = {"prompt_tokens": PROMPT, "completion_tokens": COMPLETION, "total_tokens": PROMPT + COMPLETION}
        base = {"id": "chatcmpl-x", "created": int(time.time()), "model": data.get("model")}
        if data.get("stream"):
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Connection", "close")
            self.end_headers()
            base["object"] = "chat.completion.chunk"
            chunks = [dict(base, choices=[{"index": 0, "delta": {"content": p}, "finish_reason": None}]) for p in ("你", "好", "。")]
            chunks.append(dict(base, choices=[{"index": 0, "delta": {}, "finish_reason": "stop"}]))
            chunks.append(dict(base, choices=[], usage=usage))
            for chunk in chunks:
                self.wfile.write(("data: " + json.dumps(chunk, ensure_ascii=False) + "\n\n").encode())
                self.wfile.flush()
                time.sleep(0.02)
            self.wfile.write(b"data: [DONE]\n\n")
            self.wfile.flush()
            self.close_connection = True
            return
        time.sleep(0.05)
        self.send(200, json.dumps(dict(base, object="chat.completion", usage=usage, choices=[
            {"index": 0, "message": {"role": "assistant", "content": "OK"}, "finish_reason": "stop"}])).encode())


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
