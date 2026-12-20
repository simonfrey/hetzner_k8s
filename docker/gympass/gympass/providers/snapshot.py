"""Provider data collected by hand in a browser (ClassPass, Wellhub).

Both providers refuse plain HTTP clients, so their studio lists come as JSON
snapshots: <snapshot dir>/<provider>.json with "scraped_at" and "venues"
(optionally "cities": ids of the cities that were fully covered). The pipeline
reuses a snapshot on every run until a newer one replaces it.
"""
import os

from ..util import read_json

DIRS = [d for d in (os.environ.get("GYMPASS_SNAPSHOT_DIR"),
                    os.path.join(os.path.dirname(__file__), "..", "..", "snapshots"),
                    "/data/snapshots") if d]


def load(key):
    for d in DIRS:
        doc = read_json(os.path.join(d, f"{key}.json"))
        if doc:
            return doc
    return None
