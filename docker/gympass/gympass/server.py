"""Static file server for /gemeinsam-trainieren plus a background thread that refreshes the data.

/gemeinsam-trainieren/            -> web/index.html (and the other files in web/)
/gemeinsam-trainieren/studios.json -> <data dir>/studios.json (gzip version when the client accepts it)
/gemeinsam-trainieren/healthz     -> 200
/gympass...          -> 301 to the same page below /gemeinsam-trainieren
/gemeinsam-trainieren/sitemap.xml and the comparison pages -> rendered by seo.py
"""
import hashlib
import logging
import mimetypes
import os
import re
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from . import llm, pipeline, seo
from .config import SCOPE
from .providers import snapshot
from .util import read_json

log = logging.getLogger("gympass.server")
PREFIX = "/gemeinsam-trainieren"
OLD_PREFIX = "/gympass"  # the address until 2026-12-27; shared links must keep working


class Handler(BaseHTTPRequestHandler):
    web_dir = ""
    data_dir = ""
    _site = None
    _site_key = None
    _site_lock = threading.Lock()

    def template(self):
        """index.html with ?v=<content hash> on app.js and style.css, so browsers
        (iOS Safari keeps them a long time) load the new files after a deploy."""
        with open(os.path.join(self.web_dir, "index.html"), encoding="utf-8") as f:
            t = f.read()
        for name in ("app.js", "style.css"):
            with open(os.path.join(self.web_dir, name), "rb") as f:
                v = hashlib.sha256(f.read()).hexdigest()[:10]
            t = t.replace(f"{PREFIX}/{name}", f"{PREFIX}/{name}?v={v}")
        return t

    def site(self):
        """seo.Site for the current studios.json and template; None while there is no data yet."""
        data = os.path.join(self.data_dir, "studios.json")
        tpl = os.path.join(self.web_dir, "index.html")
        try:
            key = (os.path.getmtime(data), os.path.getmtime(tpl))
        except OSError:
            return None
        with Handler._site_lock:
            if Handler._site_key != key:
                Handler._site = seo.Site(read_json(data), self.template())
                Handler._site_key = key
            return Handler._site

    def _html(self, status, body, ctype="text/html; charset=utf-8"):
        raw = body.encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(raw)))
        self.send_header("Cache-Control", "no-cache")
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(raw)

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
            return self._error(404, "Seite nicht gefunden")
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

    def _moved(self, location):
        self.send_response(301)
        self.send_header("Location", location)
        self.send_header("Cache-Control", "public, max-age=86400")
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_GET(self):  # noqa: N802
        path = self.path.split("?", 1)[0].split("#", 1)[0]
        if path == OLD_PREFIX or path.startswith(OLD_PREFIX + "/"):
            # Same page, same query, new address. Browsers carry the #... part over themselves.
            rel = path[len(OLD_PREFIX):] or "/"
            if not rel.endswith("/") and "." not in rel.rsplit("/", 1)[-1]:
                rel += "/"
            query = self.path.split("#", 1)[0].partition("?")[2]
            return self._moved(PREFIX + rel + ("?" + query if query else ""))
        if path == PREFIX:
            self.send_response(301)
            self.send_header("Location", PREFIX + "/")
            self.end_headers()
            return
        if not path.startswith(PREFIX + "/"):
            return self._error(404, "Seite nicht gefunden")
        rel = path[len(PREFIX) + 1:]
        if rel == "healthz":
            return self._error(200, "ok")
        if rel == "studios.json":
            p = os.path.join(self.data_dir, "studios.json")
            if not os.path.exists(p):
                return self._error(503, "Die Studiodaten werden gerade erstellt. Bitte in einer Stunde nochmal versuchen.")
            return self._send(p, "application/json", "public, max-age=3600", gz_path=p + ".gz")
        if rel == "sitemap.xml" or rel == "" or "." not in rel.rsplit("/", 1)[-1]:
            return self._page(rel)
        if rel.startswith("og/"):
            return self._image(rel)
        full = os.path.realpath(os.path.join(self.web_dir, rel))
        if not full.startswith(os.path.realpath(self.web_dir) + os.sep) or not os.path.isfile(full):
            return self._error(404, "Seite nicht gefunden")
        ctype = mimetypes.guess_type(full)[0] or "application/octet-stream"
        if ctype.startswith("text/") or ctype in ("application/javascript",):
            ctype += "; charset=utf-8"
        cache = "public, max-age=86400" if rel.startswith("vendor/") else "public, max-age=300"
        self._send(full, ctype, cache)

    do_HEAD = do_GET

    def _image(self, rel):
        """/gemeinsam-trainieren/og/start.png and /gemeinsam-trainieren/og/<comparison>[/<city>].png, drawn by og.py."""
        m = re.fullmatch(r"og/([a-z0-9-]+(?:/[a-z0-9-]+)?)\.png", rel)
        site = self.site() if m else None
        if m and site is None:
            return self._error(503, "Die Studiodaten werden gerade erstellt. Bitte in einer Stunde nochmal versuchen.")
        png = site.image("" if m[1] == "start" else m[1]) if m else None
        if png is None:
            return self._error(404, "Seite nicht gefunden")
        self.send_response(200)
        self.send_header("Content-Type", "image/png")
        self.send_header("Content-Length", str(len(png)))
        self.send_header("Cache-Control", "public, max-age=86400")  # the URL has the data date as ?v=
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(png)

    def _page(self, rel):
        if rel != "sitemap.xml" and not re.fullmatch(r"[a-z0-9-]+(/[a-z0-9-]+)*/?|", rel):
            return self._error(404, "Seite nicht gefunden")
        site = self.site()
        if site is None and rel == "":
            # First start, no data yet: the overview still renders, the app shows the 503 of studios.json.
            site = seo.Site({"providers": {}, "cities": [], "categories": {}, "venues": []}, self.template())
        if site is None:
            return self._error(503, "Die Studiodaten werden gerade erstellt. Bitte in einer Stunde nochmal versuchen.")
        if rel == "sitemap.xml":
            return self._html(200, site.sitemap(), "application/xml; charset=utf-8")
        if rel and not rel.endswith("/"):
            self.send_response(301)
            self.send_header("Location", f"{PREFIX}/{rel}/")
            self.end_headers()
            return
        page = site.render(rel)
        if page is None:
            return self._error(404, "Seite nicht gefunden")
        self._html(*page)


def refresher(data_dir, interval_s):
    """Rebuild when studios.json is missing or older than interval_s."""
    # Matching only (no scrape) when the last build left pairs for the LLM
    # unasked, e.g. because the API key secret was created after the first run.
    # A deploy can bring newer browser snapshots (ClassPass, Wellhub): load just
    # those and rebuild now instead of waiting for the monthly run.
    fresh = [k for k in ("classpass", "wellhub")
             if (snap := snapshot.load(k)) and snap.get("scraped_at") !=
             (read_json(os.path.join(data_dir, "raw", f"{k}.json")) or {}).get("scraped_at")]
    if fresh and os.path.exists(os.path.join(data_dir, "studios.json")):
        log.info("new snapshots for %s, rebuilding", ", ".join(fresh))
        try:
            pipeline.scrape(data_dir, only=fresh)
            pipeline.build(data_dir)
        except Exception:  # noqa: BLE001
            log.exception("snapshot rebuild failed")
    doc = read_json(os.path.join(data_dir, "studios.json"))
    if doc and (doc.get("stats") or {}).get("llm_pending") and llm.enabled():
        log.info("re-matching: %d pairs were not asked yet", doc["stats"]["llm_pending"])
        try:
            pipeline.build(data_dir)
        except Exception:  # noqa: BLE001
            log.exception("re-matching failed")
    scope_tried = False  # once per start, so a provider that keeps failing doesn't cause an hourly rescrape
    while True:
        p = os.path.join(data_dir, "studios.json")
        age = time.time() - os.path.getmtime(p) if os.path.exists(p) else None
        # Data from before a change of the scraped area: rescrape now, serve the old data meanwhile.
        outdated = age is not None and not scope_tried and (read_json(p) or {}).get("scope") != SCOPE
        if age is None or age > interval_s or outdated:
            scope_tried = True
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
