"""EGYM Wellpass: its gym finder API returns every partner in one response."""
import logging

from ..categories import categorize
from ..config import PROVIDERS
from ..util import city_of, http

log = logging.getLogger("gympass.wellpass")
URL = "https://gymfinder.int.api.egym.com/v1/gym/overview?searchFilter=wellpass&limit=50000"


# Federal states as the API names them. Entries without a state count by time zone.
STATES = {"BB", "BE", "BW", "BY", "HB", "HE", "HH", "MV", "NDS", "NRW", "RP", "SA", "SH", "SL", "SN", "TH"}


def in_germany(g):
    return g["sp"] in STATES if g.get("sp") else g.get("tz") in (None, "Europe/Berlin")


def fetch():
    data = http(URL, headers={"Origin": "https://locations.egym.com", "Referer": "https://locations.egym.com/"}, timeout=180)
    gyms = data["gyms"]
    log.info("wellpass: %d gyms in total", len(gyms))
    venues = []
    for g in gyms:
        if not in_germany(g):
            continue
        cid = city_of(g.get("lat"), g.get("lng"))
        if not cid:
            continue
        mt = set(g.get("mt") or [])
        mask = (1 if "UNLIMITED" in mt else 0) | (2 if "PLUS_1" in mt else 0)
        if not mask:
            continue
        acts = [a.get("a", "") for a in g.get("ac") or []]
        venues.append({
            "id": g["id"],
            "name": g["a"].strip(),
            "lat": g["lat"],
            "lng": g["lng"],
            "city": cid,
            "plans": mask,
            "addr": None,
            "cats": categorize(g.get("st", ""), *acts),
            "url": f"https://de.egym-wellpass.com/de-de/gym-finder/{g['slug']}",
        })
    return {"plans": PROVIDERS["wellpass"]["plans"], "venues": venues}
