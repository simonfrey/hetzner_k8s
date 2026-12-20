"""Static configuration: cities, providers and their plans.

Plans are listed cheapest first. For tiered providers (USC, Wellhub) a venue
that is in a plan is also in every more expensive plan.
"""

# Metro areas that get scraped. usc_city_id is the id in USC's city dropdown
# (https://urbansportsclub.com/de/venues). radius_km is the circle around
# lat/lng that counts as the city for every provider.
CITIES = [
    {"id": "berlin", "name": "Berlin", "lat": 52.5163, "lng": 13.3777, "radius_km": 22, "usc_city_id": 1},
    {"id": "hamburg", "name": "Hamburg", "lat": 53.5511, "lng": 9.9937, "radius_km": 18, "usc_city_id": 3},
    {"id": "muenchen", "name": "München", "lat": 48.1374, "lng": 11.5755, "radius_km": 16, "usc_city_id": 2},
    {"id": "koeln", "name": "Köln", "lat": 50.9375, "lng": 6.9603, "radius_km": 14, "usc_city_id": 9},
    {"id": "frankfurt", "name": "Frankfurt am Main", "lat": 50.1109, "lng": 8.6821, "radius_km": 13, "usc_city_id": 8},
    {"id": "stuttgart", "name": "Stuttgart", "lat": 48.7758, "lng": 9.1829, "radius_km": 12, "usc_city_id": 4},
    {"id": "duesseldorf", "name": "Düsseldorf", "lat": 51.2277, "lng": 6.7735, "radius_km": 12, "usc_city_id": 11},
    {"id": "leipzig", "name": "Leipzig", "lat": 51.3397, "lng": 12.3731, "radius_km": 12, "usc_city_id": 13},
    {"id": "nuernberg", "name": "Nürnberg", "lat": 49.4521, "lng": 11.0767, "radius_km": 12, "usc_city_id": 12},
    {"id": "hannover", "name": "Hannover", "lat": 52.3759, "lng": 9.7320, "radius_km": 12, "usc_city_id": 17},
    {"id": "dresden", "name": "Dresden", "lat": 51.0504, "lng": 13.7373, "radius_km": 12, "usc_city_id": 18},
    {"id": "bremen", "name": "Bremen", "lat": 53.0793, "lng": 8.8017, "radius_km": 12, "usc_city_id": 14},
    {"id": "essen", "name": "Essen", "lat": 51.4556, "lng": 7.0116, "radius_km": 11, "usc_city_id": 16},
    {"id": "dortmund", "name": "Dortmund", "lat": 51.5136, "lng": 7.4653, "radius_km": 11, "usc_city_id": 15},
    {"id": "bonn", "name": "Bonn", "lat": 50.7374, "lng": 7.0982, "radius_km": 9, "usc_city_id": 22},
]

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
    "Chrome/131.0 Safari/537.36 gympass-overlap/1.0 (+https://simon-frey.com/gympass)"
)
