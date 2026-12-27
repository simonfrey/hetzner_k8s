"""Static configuration: cities, providers and their plans.

Plans are listed cheapest first. For tiered providers (USC, Wellhub) a venue
that is in a plan is also in every more expensive plan.
"""
import json
import os

# Every German municipality with a place of 1,000+ inhabitants, largest first
# (built by tools/build_cities.py from GeoNames, CC BY 4.0). util.city_of puts
# each studio into one of them.
with open(os.path.join(os.path.dirname(__file__), "cities.json"), encoding="utf-8") as _f:
    CITIES = [{"id": i, "name": n, "lat": lat, "lng": lng, "pop": pop} for i, n, lat, lng, pop in json.load(_f)]

# Bounding box of Germany (south, north, west, east).
GERMANY = (47.2, 55.1, 5.8, 15.1)

# Raise this when the scraped area or the raw format changes: running
# deployments then rescrape right away instead of at the next monthly run.
SCOPE = "de-2"

# key -> display info. "plans" is filled at scrape time for Wellhub (its plan
# list comes from its API); the others are fixed here.
PROVIDERS = {
    "usc": {
        "name": "Urban Sports Club",
        "access": "private",
        "plans": [
            {"key": "essential", "name": "Essential", "usc_plan_type": 1},
            {"key": "classic", "name": "Classic", "usc_plan_type": 2},
            {"key": "premium", "name": "Premium", "usc_plan_type": 3},
            {"key": "max", "name": "Max", "usc_plan_type": 6},
        ],
    },
    "wellpass": {
        "name": "EGYM Wellpass",
        "access": "employer",
        # Not tiers: Plus1 is the add-on membership for a partner or family
        # member, and only some venues accept it.
        "plans": [
            {"key": "wellpass", "name": "Wellpass"},
            {"key": "plus1", "name": "Plus1"},
        ],
    },
    "wellhub": {
        "name": "Wellhub",
        "access": "employer",
        "plans": [],  # from the API, e.g. Starter, Basic, Silver, Gold, Gold+, Platinum, Diamond
    },
    "epassi": {
        "name": "Epassi (Hansefit)",
        "access": "employer",
        "plans": [{"key": "epassi", "name": "Epassi"}],
    },
    "classpass": {
        "name": "ClassPass",
        "access": "private",
        # Credits, not tiers: every studio takes every plan, only the price differs.
        "plans": [{"key": "classpass", "name": "ClassPass"}],
    },
}

USER_AGENT = (
    "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) "
    "Chrome/131.0 Safari/537.36 gympass-overlap/1.0 (+https://simon-frey.com/gemeinsam-trainieren)"
)
