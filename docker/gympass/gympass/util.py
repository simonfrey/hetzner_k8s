import gzip
import json
import logging
import math
import os
import re
import time
import urllib.error
import urllib.request

from .config import CITIES, USER_AGENT

log = logging.getLogger("gympass")


def http(url, *, data=None, headers=None, timeout=60, retries=3, method=None, opener=None, raw=False):
    """GET (or POST when data is given) and return the decoded JSON body (bytes with raw=True)."""
    hdrs = {"User-Agent": USER_AGENT, "Accept": "application/json", "Accept-Encoding": "gzip"}
    hdrs.update(headers or {})
    body = None
    if data is not None:
        body = json.dumps(data).encode()
        hdrs.setdefault("Content-Type", "application/json")
    last = None
    for attempt in range(retries):
        try:
            req = urllib.request.Request(url, data=body, headers=hdrs, method=method)
            with (opener or urllib.request.build_opener()).open(req, timeout=timeout) as r:
                body_bytes = r.read()
                if r.headers.get("Content-Encoding") == "gzip":
                    body_bytes = gzip.decompress(body_bytes)
                return body_bytes if raw else json.loads(body_bytes)
        except (urllib.error.URLError, TimeoutError, json.JSONDecodeError, ConnectionError) as e:
            last = e
            if isinstance(e, urllib.error.HTTPError) and 400 <= e.code < 500 and e.code != 429:
                raise
            wait = 5 * (attempt + 1)
            log.warning("request failed (%s), retry in %ss: %s", e, wait, url[:120])
            time.sleep(wait)
    raise last


def haversine_km(lat1, lng1, lat2, lng2):
    r = 6371.0
    p1, p2 = math.radians(lat1), math.radians(lat2)
    dp, dl = p2 - p1, math.radians(lng2 - lng1)
    a = math.sin(dp / 2) ** 2 + math.cos(p1) * math.cos(p2) * math.sin(dl / 2) ** 2
    return 2 * r * math.asin(math.sqrt(a))


def slug(s):
    s = s.lower().replace("+", " plus").replace("ü", "ue").replace("ö", "oe").replace("ä", "ae").replace("ß", "ss")
    return re.sub(r"[^a-z0-9]+", "-", s).strip("-")


_CELL = 0.25  # degrees; neighbouring cells reach at least 16 km
_grid = {}
for _c in CITIES:
    # Rough radius of the built-up area: Berlin 14 km, Bonn 6 km, a town of 5,000 1 km.
    _grid.setdefault((math.floor(_c["lat"] / _CELL), math.floor(_c["lng"] / _CELL)), []).append(
        (_c, 0.035 * _c["pop"] ** 0.4))


def city_of(lat, lng):
    """Id of the German city or town a point belongs to: the smallest distance to
    the edge of its (circular) built-up area. None if no place is near."""
    if lat is None or lng is None:
        return None
    gy, gx = math.floor(lat / _CELL), math.floor(lng / _CELL)
    best = min(((haversine_km(lat, lng, c["lat"], c["lng"]) - r, c["id"])
                for dy in (-1, 0, 1) for dx in (-1, 0, 1) for c, r in _grid.get((gy + dy, gx + dx), ())),
               default=None)
    return best[1] if best and best[0] <= 20 else None


def write_json(path, obj, *, gz=False):
    """Atomic write; with gz also writes path + '.gz' for the web server."""
    os.makedirs(os.path.dirname(path), exist_ok=True)
    data = json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode()
    tmp = path + ".tmp"
    with open(tmp, "wb") as f:
        f.write(data)
    if gz:
        with open(tmp + ".gz", "wb") as f:
            f.write(gzip.compress(data, 9))
        os.replace(tmp + ".gz", path + ".gz")
    os.replace(tmp, path)


def read_json(path, default=None):
    try:
        with open(path, "rb") as f:
            return json.load(f)
    except (FileNotFoundError, json.JSONDecodeError):
        return default
