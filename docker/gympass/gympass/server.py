"""Static file server for /gympass plus a background thread that refreshes the data.

/gympass/            -> web/index.html (and the other files in web/)
/gympass/studios.json -> <data dir>/studios.json (gzip version when the client accepts it)
/gympass/healthz     -> 200
"""
import logging
import mimetypes
import os
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from . import llm, pipeline
from .util import read_json

log = logging.getLogger("gympass.server")
PREFIX = "/gympass"


class Handler(BaseHTTPRequestHandler):
    web_dir = ""
    data_dir = ""

    def log_message(self, fmt, *args):  # quieter than the default stderr access log
        pass

    def _send(self, path, ctype, cache, gz_path=None):
        use_gz = gz_path and os.path.exists(gz_path) and "gzip" in self.headers.get("Accept-Encoding", "")
        real = gz_path if use_gz else path
        try:
            st = os.stat(real)
            with open(real, "rb") as f:
                body = f.read()
        except FileNotFoundError:
            return self._error(404, "not found")
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", cache)
        self.send_header("Last-Modified", self.date_time_string(st.st_mtime))
        self.send_header("X-Content-Type-Options", "nosniff")
        if use_gz:
            self.send_header("Content-Encoding", "gzip")
            self.send_header("Vary", "Accept-Encoding")
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def _error(self, code, msg):
        body = msg.encode()
        self.send_response(code)
        self.send_header("Content-Type", "text/plain; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def do_GET(self):  # noqa: N802
        path = self.path.split("?", 1)[0].split("#", 1)[0]
        if path == PREFIX:
            self.send_response(301)
            self.send_header("Location", PREFIX + "/")
            self.end_headers()
            return
        if not path.startswith(PREFIX + "/"):
            return self._error(404, "not found")
        rel = path[len(PREFIX) + 1:] or "index.html"
        if rel == "healthz":
            return self._error(200, "ok")
        if rel == "studios.json":
            p = os.path.join(self.data_dir, "studios.json")
            if not os.path.exists(p):
                return self._error(503, "data is being generated, try again in an hour")
            return self._send(p, "application/json", "public, max-age=3600", gz_path=p + ".gz")
        full = os.path.realpath(os.path.join(self.web_dir, rel))
        if not full.startswith(os.path.realpath(self.web_dir) + os.sep) or not os.path.isfile(full):
            return self._error(404, "not found")
        ctype = mimetypes.guess_type(full)[0] or "application/octet-stream"
        if ctype.startswith("text/") or ctype in ("application/javascript",):
            ctype += "; charset=utf-8"
        cache = "public, max-age=86400" if rel.startswith("vendor/") else "public, max-age=300"
        self._send(full, ctype, cache)

    do_HEAD = do_GET


def refresher(data_dir, interval_s):
    """Rebuild when studios.json is missing or older than interval_s."""
    # Matching only (no scrape) when the last build left pairs for the LLM
    # unasked, e.g. because the API key secret was created after the first run.
    doc = read_json(os.path.join(data_dir, "studios.json"))
    if doc and (doc.get("stats") or {}).get("llm_pending") and llm.enabled():
        log.info("re-matching: %d pairs were not asked yet", doc["stats"]["llm_pending"])
        try:
            pipeline.build(data_dir)
        except Exception:  # noqa: BLE001
            log.exception("re-matching failed")
    while True:
        p = os.path.join(data_dir, "studios.json")
        age = time.time() - os.path.getmtime(p) if os.path.exists(p) else None
        if age is None or age > interval_s:
            log.info("refreshing data (age: %s)", "none" if age is None else f"{age / 3600:.1f}h")
            try:
                pipeline.run(data_dir)
            except Exception:  # noqa: BLE001
                log.exception("refresh failed")
        time.sleep(3600)


def serve(web_dir, data_dir, port, interval_s, refresh=True):
    Handler.web_dir, Handler.data_dir = web_dir, data_dir
    if refresh:
        threading.Thread(target=refresher, args=(data_dir, interval_s), daemon=True).start()
    log.info("listening on :%d", port)
    ThreadingHTTPServer(("", port), Handler).serve_forever()
