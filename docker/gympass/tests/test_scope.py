import json
import os
import tempfile
import unittest
from unittest import mock

from gympass import pipeline
from gympass.config import SCOPE


class ScopeTest(unittest.TestCase):
    def test_snapshot_rebuild_keeps_old_data_outdated(self):
        v = {"id": "1", "name": "Studio", "lat": 52.5, "lng": 13.4, "city": "berlin", "plans": 1, "addr": None, "cats": []}
        raw = {"plans": [{"key": "a", "name": "A"}], "venues": [v]}
        mod = mock.Mock(fetch=lambda: dict(raw))
        with tempfile.TemporaryDirectory() as d, \
                mock.patch.object(pipeline.providers, "ALL", {"usc": mod, "classpass": mod}):
            os.makedirs(os.path.join(d, "raw"))
            with open(os.path.join(d, "raw", "usc.json"), "w") as f:
                json.dump({**raw, "scraped_at": "2026-12-18"}, f)  # scraped before SCOPE existed
            pipeline.scrape(d, only=["classpass"])
            self.assertIsNone(pipeline.build(d)["scope"])
            pipeline.scrape(d)
            self.assertEqual(pipeline.build(d)["scope"], SCOPE)


if __name__ == "__main__":
    unittest.main()
