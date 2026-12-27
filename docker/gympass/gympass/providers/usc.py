"""Urban Sports Club: the venue map endpoint, once per area and plan.

GET /de/studios-map?plan_type=<1|2|3|6> returns the venues within 25 km of the
city that is selected in the PHP session. The city_id query parameter is
ignored there; the city is selected by loading /de/venues?city_id=<id> with the
same cookie jar first. That page also lists all cities (about 2,000 in Germany)
with their coordinates, from which cover() picks enough to reach every one.
"""
from http.cookiejar import CookieJar
import html
import json
import logging
import re
import time
import urllib.request
from collections import deque
from concurrent.futures import ThreadPoolExecutor

from ..config import PROVIDERS
from ..util import city_of, haversine_km, http

log = logging.getLogger("gympass.usc")
BASE = "https://urbansportsclub.com"
COVER_KM = 15  # a city this close to a queried one is covered, with 10 km around it
PAUSE_S = 0.7
WORKERS = 3  # areas at the same time
MAX_FAILED = 0.02  # share of areas that may fail before the run counts as failed


def german_cities(page):
    """[(id, name, lat, lng)] from the city dropdown and the map data of /de/venues."""
    options = re.search(r'<optgroup label="Deutschland">(.*?)</optgroup>', page, re.S).group(1)
    centers = json.loads(html.unescape(re.search(r'data-city-centers="([^"]*)"', page).group(1)))
    return [(int(i), html.unescape(n).strip(), centers[i]["lat"], centers[i]["lng"])
            for i, n in re.findall(r'value="(\d+)">([^<]+)', options) if i in centers]


def cover(cities, km=COVER_KM):
    """Greedy set cover: a subset of cities so that every city is within km of one of them."""
    near = [{j for j, b in enumerate(cities)
             if abs(a[2] - b[2]) * 111 <= km + 1 and haversine_km(a[2], a[3], b[2], b[3]) <= km} for a in cities]
    left, out = set(range(len(cities))), []
    while left:
        best = max(range(len(cities)), key=lambda i: len(near[i] & left))
        left -= near[best]
        out.append(cities[best])
    return out


def _area(city_id, plans):
    """[(plan index, venues)] around one city."""
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(CookieJar()))
    http(f"{BASE}/de/venues?city_id={city_id}", headers={"Accept": "text/html"}, opener=opener, raw=True, timeout=120)
    out = []
    for idx, plan in reversed(list(enumerate(plans))):
        time.sleep(PAUSE_S)
        data = http(f"{BASE}/de/studios-map?city_id={city_id}&plan_type={plan['usc_plan_type']}",
                    headers={"X-Requested-With": "XMLHttpRequest"}, opener=opener, timeout=240)["data"]
        if data.get("cityId") != city_id:
            raise RuntimeError(f"usc returned city {data.get('cityId')} instead of {city_id}")
        out.append((idx, data["venues"]))
        if not data["venues"]:
            break  # nothing in the biggest plan left: nothing in the smaller ones
    return out


def _collect(jobs, german, venues, failed):
    """Add the venues of every finished area to venues (key -> record)."""
    total = len(jobs)
    for n in range(1, total + 1):
        name, job = jobs.popleft()  # drop each result after use, all of them together are large
        try:
            res = job.result()
        except Exception as e:  # noqa: BLE001 - one area must not stop the whole run
            log.warning("usc %s failed: %s", name, e)
            failed.append(name)
            if len(failed) > MAX_FAILED * total:
                raise RuntimeError(f"usc: too many failed areas: {', '.join(failed)}") from e
            continue
        for idx, got in res:
            for v in got:
                loc = v.get("location") or {}
                lat, lng = loc.get("lat"), loc.get("lng")
                # The 25 km reach over the border.
                if v.get("cityId") not in german:
                    continue
                cid = city_of(lat, lng)
                if not cid:
                    continue
                # addressId: a venue with several locations has one slug but
                # one entry per address.
                key = f"{v['slug']}:{v.get('addressId')}"
                rec = venues.setdefault(key, {
                    "id": key,
                    "name": v["name"].strip(),
                    "lat": lat,
                    "lng": lng,
                    "city": cid,
                    "plans": 0,
                    "addr": None,
                    "cats": [],
                    "url": f"{BASE}/de/venues/{v['slug']}",
                })
                rec["plans"] |= 1 << idx
        if n % 25 == 0 or n == total:
            log.info("usc %d/%d areas, %d venues", n, total, len(venues))


def fetch():
    plans = PROVIDERS["usc"]["plans"]
    page = http(f"{BASE}/de/venues", headers={"Accept": "text/html"}, raw=True, timeout=120).decode("utf-8")
    cities = german_cities(page)
    if len(cities) < 100:
        raise RuntimeError(f"usc: only {len(cities)} German cities found")
    german = {c[0] for c in cities}
    areas = cover(cities)
    log.info("usc: %d areas for %d cities", len(areas), len(cities))
    venues, failed = {}, []
    with ThreadPoolExecutor(max_workers=WORKERS) as pool:
        jobs = deque((name, pool.submit(_area, city_id, plans)) for city_id, name, _, _ in areas)
        try:
            _collect(jobs, german, venues, failed)
        except BaseException:
            pool.shutdown(wait=False, cancel_futures=True)
            raise
    # Tiers are cumulative: a venue in Classic is also in Premium and Max,
    # even if one response missed it.
    for rec in venues.values():
        low = (rec["plans"] & -rec["plans"]).bit_length() - 1
        rec["plans"] = ((1 << len(plans)) - 1) & ~((1 << low) - 1)
    return {"plans": [{"key": p["key"], "name": p["name"]} for p in plans], "venues": list(venues.values())}
