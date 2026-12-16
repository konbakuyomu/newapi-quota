"""One address for New API and the quota pages, the way the reverse proxy serves them in production.

    python3 front.py PORT NEWAPI_URL QUOTA_URL

/quota/... goes to the quota service with the prefix removed; everything else goes to New API.
The pages identify the visitor by New API's own login cookie, so they must share its origin.
"""
import sys, urllib.request, urllib.error
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT, NEWAPI, QUOTA = int(sys.argv[1]), sys.argv[2].rstrip("/"), sys.argv[3].rstrip("/")
HOP = {"connection", "keep-alive", "transfer-encoding", "content-length", "host", "accept-encoding"}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *a, **k):
        return None


opener = urllib.request.build_opener(NoRedirect)


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def forward(self):
        if self.path == "/quota":
            self.send_response(308)
            self.send_header("Location", "/quota/")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        target = QUOTA + self.path[len("/quota"):] if self.path.startswith("/quota/") else NEWAPI + self.path
        length = int(self.headers.get("Content-Length", 0))
        req = urllib.request.Request(target, data=self.rfile.read(length) if length else None, method=self.command)
        for k, v in self.headers.items():
            if k.lower() not in HOP:
                req.add_header(k, v)
        try:
            res = opener.open(req, timeout=60)
        except urllib.error.HTTPError as e:
            res = e
        body = res.read()
        self.send_response(res.status if hasattr(res, "status") else res.code)
        for k, v in res.headers.items():
            if k.lower() not in HOP:
                self.send_header(k, v)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    do_GET = do_POST = do_PUT = do_DELETE = forward


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
