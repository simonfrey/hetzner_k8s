import http.client
import threading
import unittest
from http.server import ThreadingHTTPServer

from gympass.server import Handler


class OldAddress(unittest.TestCase):
    """Links to /gympass are out in the world: each must lead to the same page at the new address."""

    def setUp(self):
        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def tearDown(self):
        self.srv.shutdown()
        self.srv.server_close()

    def get(self, path):
        c = http.client.HTTPConnection("127.0.0.1", self.srv.server_port, timeout=5)
        c.request("GET", path)
        r = c.getresponse()
        r.read()
        c.close()
        return r.status, r.getheader("Location")

    def test_moved(self):
        new = "/gemeinsam-trainieren"
        for old, want in {
            "/gympass": new + "/",
            "/gympass/": new + "/",
            "/gympass/a-vs-b": new + "/a-vs-b/",
            "/gympass/a-vs-b/berlin/": new + "/a-vs-b/berlin/",
            "/gympass/?utm_source=x&y=1": new + "/?utm_source=x&y=1",
            "/gympass/og/start.png?v=2026-12-27": new + "/og/start.png?v=2026-12-27",
            "/gympass/studios.json": new + "/studios.json",
        }.items():
            self.assertEqual(self.get(old), (301, want), old)

    def test_not_the_old_address(self):
        self.assertEqual(self.get("/gympassx")[0], 404)
        self.assertEqual(self.get(new := "/gemeinsam-trainieren/healthz")[0], 200, new)


if __name__ == "__main__":
    unittest.main()
