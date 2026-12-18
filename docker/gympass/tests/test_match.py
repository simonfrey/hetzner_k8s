import unittest

from gympass.categories import categorize
from gympass.match import classify, merge, similarity


def venue(provider, vid, name, lat, lng):
    return {"provider": provider, "id": vid, "name": name, "lat": lat, "lng": lng,
            "city": "berlin", "plans": 1, "addr": None, "cats": [], "url": None}


class SimilarityTest(unittest.TestCase):
    def test_same_venue_spelled_differently(self):
        self.assertGreaterEqual(similarity("Holmes Place Gendarmenmarkt", "Holmes Place Berlin Gendarmenmarkt"), 0.9)
        self.assertGreaterEqual(similarity("BOULDERKLUB Kreuzberg", "Boulderklub Kreuzberg GmbH"), 0.9)
        self.assertGreaterEqual(similarity("Fit X Berlin-Mitte", "FitX Mitte"), 0.7)

    def test_different_venues(self):
        self.assertLess(similarity("Yoga Sky", "Kraftwerk Gym"), 0.35)
        # Only a generic word in common is not enough for a rule match.
        self.assertLess(similarity("Yoga Mitte", "Peace Yoga"), 0.7)

    def test_shared_place_name_is_not_enough(self):
        from gympass.match import classify, similarity
        sim = similarity("LAUFMAMALAUF Arthur-Bretschneider-Park Leipzig", "G-FÜHLT Training Arthur-Brettschneider-Park")
        self.assertNotEqual(classify(sim, 50), "yes")

    def test_classify(self):
        self.assertEqual(classify(0.95, 200), "yes")
        self.assertEqual(classify(0.75, 50), "yes")
        self.assertEqual(classify(0.5, 100), "ask")
        self.assertEqual(classify(0.1, 100), "no")


class MergeTest(unittest.TestCase):
    def test_one_listing_per_provider(self):
        listings = [
            venue("usc", "1", "Holmes Place Gendarmenmarkt", 52.5136, 13.3925),
            venue("wellpass", "a", "Holmes Place Berlin Gendarmenmarkt", 52.5137, 13.3926),
            venue("wellpass", "b", "Holmes Place Gendarmenmarkt Spa", 52.5136, 13.3925),
            venue("epassi", "x", "Kraftwerk Gym", 52.5300, 13.4000),
        ]
        groups, stats = merge(listings, {})
        sizes = sorted(len(g) for g in groups)
        self.assertEqual(sizes, [1, 1, 2])
        for g in groups:
            provs = [v["provider"] for v in g]
            self.assertEqual(len(provs), len(set(provs)))

    def test_cached_llm_answer_is_used(self):
        a = venue("usc", "1", "Sportpark Nord Studio", 52.5, 13.4)
        b = venue("wellhub", "2", "Nordfit", 52.5002, 13.4)
        cache = {"usc:1|wellhub:2": True}
        groups, _ = merge([a, b], cache)
        self.assertEqual(len(groups), 1)


class CategoryTest(unittest.TestCase):
    def test_categorize(self):
        self.assertEqual(categorize("BOULDER_HALL"), ["climb"])
        self.assertIn("yoga", categorize("YOGA_STUDIO", "PILATES"))
        self.assertIn("gym", categorize("GYM", "FITNESS"))


if __name__ == "__main__":
    unittest.main()
