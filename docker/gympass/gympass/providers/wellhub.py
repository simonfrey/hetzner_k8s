"""Wellhub (formerly Gympass): the partner search behind wellhub.com/de-de/search.

/v4/search takes its query as "encryptedParams": CryptoJS AES with a
passphrase that ships in the site's public JS bundle (NEXT_PUBLIC_ENCRYPT_KEY).
It returns the 200 venues nearest to a point within `radius` km and has no
paging, so each city is covered with a quadtree: a cell whose query comes back
full is split in four.
"""
import base64
import hashlib
import json
import logging
import math
import os
import time
import urllib.parse

from cryptography.hazmat.primitives import padding
from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes

from ..categories import categorize
from ..config import CITIES
from ..util import city_of, haversine_km, http
from . import snapshot

log = logging.getLogger("gympass.wellhub")
BFF = "https://mep-partner-bff.wellhub.com"
HEADERS = {"Origin": "https://wellhub.com", "Referer": "https://wellhub.com/"}
# Public client-side constant from wellhub.com's JS bundle; override if it rotates.
ENCRYPT_KEY = os.environ.get("WELLHUB_ENCRYPT_KEY", "CLVk3CQbzefBQTAJ")
LIMIT = 200
MIN_CELL_KM = 0.15


def _cryptojs_encrypt(plaintext, passphrase):
    """CryptoJS.AES.encrypt(text, passphrase): OpenSSL "Salted__" format, EVP_BytesToKey(MD5)."""
    salt = os.urandom(8)
    d, prev = b"", b""
    while len(d) < 48:
        prev = hashlib.md5(prev + passphrase.encode() + salt).digest()
        d += prev
    key, iv = d[:32], d[32:48]
    padder = padding.PKCS7(128).padder()
    data = padder.update(plaintext.encode()) + padder.finalize()
    enc = Cipher(algorithms.AES(key), modes.CBC(iv)).encryptor()
    ct = enc.update(data) + enc.finalize()
    return base64.b64encode(b"Salted__" + salt + ct).decode()


def _search(lat, lng, radius_km):
    params = {"lat": f"{lat:.6f}", "lon": f"{lng:.6f}", "locale": "de-de",
              "limit": str(LIMIT), "radius": str(max(1, math.ceil(radius_km)))}
    # The site URL-encodes the ciphertext and then URLSearchParams encodes it again.
    enc = urllib.parse.quote(_cryptojs_encrypt(json.dumps(params, separators=(",", ":")), ENCRYPT_KEY), safe="")
    url = f"{BFF}/v4/search?" + urllib.parse.urlencode({"encryptedParams": enc, "locale": "de-de"})
    return http(url, headers=HEADERS)


def _cover(city, lat, lng, half_km, out, stats):
    radius = half_km * math.sqrt(2)
    res = _search(lat, lng, radius)
    stats["requests"] += 1
    for v in res:
        out[v["id"]] = v
    time.sleep(0.4)
    if len(res) < LIMIT or half_km / 2 < MIN_CELL_KM:
        if len(res) >= LIMIT:
            stats["saturated"] += 1
        return
    q = half_km / 2
    dlat = q / 111.0
    dlng = q / (111.0 * math.cos(math.radians(lat)))
    for sy in (-1, 1):
        for sx in (-1, 1):
            clat, clng = lat + sy * dlat, lng + sx * dlng
            # Skip sub-cells that lie completely outside the city circle.
            if haversine_km(clat, clng, city["lat"], city["lng"]) - q * math.sqrt(2) > city["radius_km"]:
                continue
            _cover(city, clat, clng, q, out, stats)


# Cheapest first; the snapshot only has each studio's cheapest plan name.
SNAPSHOT_PLANS = ["Starter", "Basic", "Silver", "Gold", "Gold+", "Platinum", "Diamond"]


def _plan_key(name):
    return name.lower().replace("+", "plus").replace(" ", "")


def _from_snapshot(snap):
    plans = [{"key": _plan_key(n), "name": n} for n in SNAPSHOT_PLANS]
    rank = {n: i for i, n in enumerate(SNAPSHOT_PLANS)}
    full = (1 << len(plans)) - 1
    venues = []
    for v in snap["venues"]:
        cid = city_of(v.get("lat"), v.get("lng"))
        if not cid or v.get("plan") not in rank:
            continue
        venues.append({
            "id": v["id"],
            "name": v["name"].strip(),
            "lat": v["lat"],
            "lng": v["lng"],
            "city": cid,
            "plans": full & ~((1 << rank[v["plan"]]) - 1),
            "addr": (v.get("address") or "").replace(", Deutschland", "") or None,
            "cats": categorize(*(v.get("activities") or [])),
            "url": f"https://wellhub.com/de-de/search/partners/{v['id']}",
        })
    return {"plans": plans, "venues": venues, "scraped_at": snap["scraped_at"], "cities": snap.get("cities")}


def fetch():
    # The search API refuses scripted clients (403); a browser snapshot wins if there is one.
    snap = snapshot.load("wellhub")
    if snap:
        return _from_snapshot(snap)
    plans_raw = http(f"{BFF}/v2/search/plans?locale=de-de", headers=HEADERS)
    plans_raw = [p for p in plans_raw if (p.get("bigNumbers") or {}).get("total_gyms", 0) > 0]
    plans_raw.sort(key=lambda p: float(p.get("price") or 0))
    plans = [{"key": _plan_key(p["name"]), "name": p["name"]} for p in plans_raw]
    rank = {p["name"]: i for i, p in enumerate(plans_raw)}
    full = (1 << len(plans)) - 1

    raw = {}
    for city in CITIES:
        stats = {"requests": 0, "saturated": 0}
        before = len(raw)
        _cover(city, city["lat"], city["lng"], city["radius_km"], raw, stats)
        log.info("wellhub %s: %d venues, %d requests, %d saturated cells",
                 city["id"], len(raw) - before, stats["requests"], stats["saturated"])

    venues = []
    for v in raw.values():
        loc = v.get("location") or {}
        cid = city_of(loc.get("lat"), loc.get("lon"))
        plan_name = (v.get("starterPlan") or {}).get("name")
        if not cid or plan_name not in rank:
            continue
        low = rank[plan_name]
        venues.append({
            "id": v["id"],
            "name": v["name"].strip(),
            "lat": loc["lat"],
            "lng": loc["lon"],
            "city": cid,
            "plans": full & ~((1 << low) - 1),
            "addr": (v.get("fullAddress") or "").replace(", Deutschland", "") or None,
            "cats": categorize(*(v.get("activities") or [])),
            "url": None,  # wellhub.com has no public per-venue page
        })
    return {"plans": plans, "venues": venues}
