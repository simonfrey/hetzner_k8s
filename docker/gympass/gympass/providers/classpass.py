"""ClassPass: credits instead of tiers, so one plan and every studio is in it.

Data comes from a browser snapshot (see snapshot.py); classpass.com answers
scripted requests with a bot challenge.
"""
from ..categories import categorize
from ..config import PROVIDERS
from ..util import city_of
from . import snapshot


def fetch():
    snap = snapshot.load("classpass")
    if not snap:
        raise RuntimeError("no ClassPass snapshot")
    venues = []
    for v in snap["venues"]:
        cid = city_of(v.get("lat"), v.get("lng"))
        if not cid:
            continue
        place = " ".join(x for x in (v.get("zip"), v.get("city")) if x)
        venues.append({
            "id": v["id"],
            "name": v["name"].strip(),
            "lat": v["lat"],
            "lng": v["lng"],
            "city": cid,
            "plans": 1,
            "addr": ", ".join(x for x in (v.get("street"), place) if x) or None,
            "cats": categorize(v.get("activities") or ""),
            "url": f"https://classpass.com/studios/{v['alias']}" if v.get("alias") else None,
        })
    return {"plans": PROVIDERS["classpass"]["plans"], "venues": venues,
            "scraped_at": snap["scraped_at"], "cities": snap.get("cities")}
