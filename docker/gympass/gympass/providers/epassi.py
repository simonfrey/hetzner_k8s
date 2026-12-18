"""Epassi (formerly Hansefit): fitness discovery API, paged search by bounding box.

The API returns at most 100 per page and stops at 10,000 results per query,
so a box with more results is split in four.
"""
import logging
import time

from ..categories import categorize
from ..config import CITIES, PROVIDERS
from ..util import bbox, city_of, http

log = logging.getLogger("gympass.epassi")
URL = "https://api.epassi.com/fitness-discovery-service/api/v1/studios"
HEADERS = {"Origin": "https://epassi.de", "Referer": "https://epassi.de/", "Accept-Language": "de-DE"}
MAX_RESULTS = 10000


def _box(south, north, west, east, out, depth=0):
    body = {"north": north, "south": south, "east": east, "west": west}
    page = 0
    while True:
        d = http(f"{URL}?page={page}&size=100", data=body, headers=HEADERS)
        total = (d.get("page") or {}).get("totalElements", 0)
        if page == 0 and total >= MAX_RESULTS and depth < 6:
            mlat, mlng = (south + north) / 2, (west + east) / 2
            for s, n, w, e in ((south, mlat, west, mlng), (south, mlat, mlng, east),
                               (mlat, north, west, mlng), (mlat, north, mlng, east)):
                _box(s, n, w, e, out, depth + 1)
            return
        studios = (d.get("_embedded") or {}).get("studios") or []
        for s in studios:
            out[s["id"]] = s
        page += 1
        if not studios or page >= (d.get("page") or {}).get("totalPages", 0):
            return
        time.sleep(0.3)


def fetch():
    raw = {}
    for city in CITIES:
        south, north, west, east = bbox(city)
        before = len(raw)
        _box(south, north, west, east, raw)
        log.info("epassi %s: %d studios", city["id"], len(raw) - before)
    venues = []
    for s in raw.values():
        cid = city_of(s.get("latitude"), s.get("longitude"))
        if not cid or s.get("status", "PUBLISHED") != "PUBLISHED":
            continue
        addr = ", ".join(x for x in (s.get("street"), " ".join(y for y in (s.get("postalCode"), s.get("city")) if y)) if x)
        tags = [t.get("l1Slug", "") for t in s.get("taxonomyTags") or []]
        venues.append({
            "id": s["id"],
            "name": s["studioName"].strip(),
            "lat": s["latitude"],
            "lng": s["longitude"],
            "city": cid,
            "plans": 1,
            "addr": addr or None,
            "cats": categorize(s.get("primaryCategory", ""), s.get("venueType", ""), *tags),
            "url": f"https://epassi.de/studio-finden/{s['slug']}" if s.get("slug") else None,
        })
    return {"plans": PROVIDERS["epassi"]["plans"], "venues": venues}
