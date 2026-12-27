"""Scrape every provider, match, write studios.json(.gz) into the data dir."""
import logging
import os
import time
from datetime import datetime, timezone

from . import match, providers
from .categories import CATEGORIES
from .config import CITIES, PROVIDERS, SCOPE
from .util import read_json, write_json

log = logging.getLogger("gympass.pipeline")

# Priority for the display name and address of a merged venue.
NAME_ORDER = ["epassi", "wellpass", "usc", "wellhub", "classpass"]
ADDR_ORDER = ["epassi", "wellhub", "classpass"]


def scrape(data_dir, only=None):
    """Fetch providers into data_dir/raw/<key>.json. A failing provider keeps its last data."""
    for key, mod in providers.ALL.items():
        if only and key not in only:
            continue
        t0 = time.time()
        try:
            res = mod.fetch()
        except Exception:  # noqa: BLE001
            log.exception("scrape %s failed, keeping previous data", key)
            continue
        # Snapshot providers bring the date the data was collected.
        res.setdefault("scraped_at", datetime.now(timezone.utc).isoformat(timespec="seconds"))
        res["scope"] = SCOPE
        write_json(os.path.join(data_dir, "raw", f"{key}.json"), res)
        log.info("scraped %s: %d venues in %.0fs", key, len(res["venues"]), time.time() - t0)


def build(data_dir):
    raws = {k: read_json(os.path.join(data_dir, "raw", f"{k}.json")) for k in providers.ALL}
    listings = []
    for key, raw in raws.items():
        if not raw:
            log.warning("no data for %s yet", key)
            continue
        for v in raw["venues"]:
            listings.append({**v, "provider": key})

    cache_path = os.path.join(data_dir, "llm-cache.json")
    llm_cache = read_json(cache_path, {})
    groups, stats = match.merge(listings, llm_cache)
    write_json(cache_path, llm_cache)
    log.info("match stats: %s", stats)

    venues = []
    for g in groups:
        by = {v["provider"]: v for v in g}
        name = next(by[p]["name"] for p in NAME_ORDER if p in by)
        addr = next((by[p]["addr"] for p in ADDR_ORDER if p in by and by[p]["addr"]), None)
        cats = sorted({c for v in g for c in v["cats"]})
        out = {
            "n": name,
            "lat": round(sum(v["lat"] for v in g) / len(g), 5),
            "lng": round(sum(v["lng"] for v in g) / len(g), 5),
            "c": g[0]["city"],
            "p": {},
        }
        if addr:
            out["a"] = addr
        if cats:
            out["k"] = cats
        for p, v in by.items():
            entry = {"m": v["plans"]}
            if v.get("url"):
                entry["u"] = v["url"]
            if v["name"] != name:
                entry["n"] = v["name"]
            out["p"][p] = entry
        venues.append(out)
    venues.sort(key=lambda v: (v["c"], v["n"].lower()))

    used = {v["c"] for v in venues}
    doc = {
        # Only current when every provider was fetched with it: a rebuild with one
        # new snapshot must not pass old data of the others off as current.
        "scope": SCOPE if all(r.get("scope") == SCOPE for r in raws.values() if r) else None,
        "generated_at": datetime.now(timezone.utc).isoformat(timespec="seconds"),
        "providers": {
            k: {
                "name": PROVIDERS[k]["name"],
                "access": PROVIDERS[k]["access"],
                "plans": [{"key": p["key"], "name": p["name"]} for p in raws[k]["plans"]],
                "scraped_at": raws[k]["scraped_at"],
                "count": len(raws[k]["venues"]),
                # Cities a partial snapshot covers (None = all).
                **({"cities": raws[k]["cities"]} if raws[k].get("cities") else {}),
            }
            for k in providers.ALL if raws.get(k)
        },
        "cities": [{"id": c["id"], "name": c["name"], "lat": c["lat"], "lng": c["lng"]} for c in CITIES if c["id"] in used],
        "categories": CATEGORIES,
        "stats": stats,
        "venues": venues,
    }
    write_json(os.path.join(data_dir, "studios.json"), doc, gz=True)
    log.info("wrote %d venues", len(venues))
    return doc


def run(data_dir, only=None):
    scrape(data_dir, only)
    doc = build(data_dir)
    # The LLM answers a limited number of new pairs per build; repeat until all are done.
    for _ in range(10):
        if not doc["stats"]["llm_asked"] or not doc["stats"]["llm_pending"]:
            break
        doc = build(data_dir)
    return doc
