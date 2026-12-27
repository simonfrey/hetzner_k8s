import unittest

from gympass.config import CITIES
from gympass.providers.usc import cover
from gympass.providers.wellpass import in_germany
from gympass.util import city_of


class CitiesTest(unittest.TestCase):
    def test_unique(self):
        self.assertEqual(len({c["id"] for c in CITIES}), len(CITIES))
        self.assertEqual(len({c["name"] for c in CITIES}), len(CITIES))

    def test_city_of(self):
        self.assertEqual(city_of(52.535, 13.2), "berlin")  # Spandau
        self.assertEqual(city_of(52.40, 13.06), "potsdam")
        self.assertEqual(city_of(49.477, 10.989), "fuerth")
        self.assertEqual(city_of(53.46, 9.98), "hamburg")  # Harburg
        self.assertIsNone(city_of(40.4, -3.7))
        self.assertIsNone(city_of(None, None))

    def test_cover_reaches_every_city(self):
        cities = [(1, "a", 50.0, 8.0), (2, "b", 50.05, 8.0), (3, "c", 50.1, 8.0), (4, "d", 52.0, 8.0)]
        self.assertEqual([c[0] for c in cover(cities, 10)], [2, 4])

    def test_wellpass_country(self):
        self.assertTrue(in_germany({"sp": "BY"}))
        self.assertTrue(in_germany({"tz": "Europe/Berlin"}))
        self.assertFalse(in_germany({"sp": "Tirol", "tz": "Europe/Vienna"}))


if __name__ == "__main__":
    unittest.main()
