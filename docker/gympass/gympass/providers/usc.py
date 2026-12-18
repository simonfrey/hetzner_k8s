"""Urban Sports Club: the venue map endpoint, once per city and plan.

GET /de/studios-map?plan_type=<1|2|3|6> returns the venues of the city that
is selected in the PHP session (plus a few from neighbouring towns). The
city_id query parameter is ignored there; the city is selected by loading
/de/venues?city_id=<id> with the same cookie jar first.
"""
from http.cookiejar import CookieJar
import logging
import time
import urllib.request

from ..config import CITIES, PROVIDERS
from ..util import city_of, http

log = logging.getLogger("gympass.usc")
BASE = "https://urbansportsclub.com"


def fetch():
    plans = PROVIDERS["usc"]["plans"]
    venues = {}
    for city in CITIES:
        opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(CookieJar()))
        http(f"{BASE}/de/venues?city_id={city['usc_city_id']}", headers={"Accept": "text/html"},
             opener=opener, raw=True, timeout=120)
        for idx, plan in enumerate(plans):
            url = f"{BASE}/de/studios-map?city_id={city['usc_city_id']}&plan_type={plan['usc_plan_type']}"
            data = http(url, headers={"X-Requested-With": "XMLHttpRequest"}, opener=opener, timeout=240)
            if data["data"].get("cityId") != city["usc_city_id"]:
                raise RuntimeError(f"usc returned city {data['data'].get('cityId')} instead of {city['usc_city_id']}")
            got = data["data"]["venues"]
            log.info("usc %s %s: %d venues", city["id"], plan["key"], len(got))
            for v in got:
                loc = v.get("location") or {}
                lat, lng = loc.get("lat"), loc.get("lng")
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
            time.sleep(2)
    # Tiers are cumulative: a venue in Classic is also in Premium and Max,
    # even if one response missed it.
    for rec in venues.values():
        low = (rec["plans"] & -rec["plans"]).bit_length() - 1
        rec["plans"] = ((1 << len(plans)) - 1) & ~((1 << low) - 1)
    return {"plans": [{"key": p["key"], "name": p["name"]} for p in plans], "venues": list(venues.values())}
