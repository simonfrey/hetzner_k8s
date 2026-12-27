import os
import struct
import unittest

from gympass import og, seo

TPL = ("<title>{{TITLE}}</title><meta content=\"{{DESCRIPTION}}\"><link href=\"{{CANONICAL}}\">"
       "<body data-preset=\"{{PRESET}}\" data-q=\"{{QUERY}}\"><h1>{{HEADING}}</h1>{{INTRO}}{{SEO}}"
       "<footer>{{FOOTER_LINKS}}</footer><script>{{JSONLD}}</script>")
DOC = {
    "generated_at": "2026-12-18T00:00:00Z",
    "providers": {
        "usc": {"name": "Urban Sports Club", "plans": [{"key": "essential", "name": "Essential"}, {"key": "classic", "name": "Classic"}]},
        "wellpass": {"name": "EGYM Wellpass", "plans": [{"key": "wellpass", "name": "Wellpass"}, {"key": "plus1", "name": "Plus1"}]},
    },
    "cities": [{"id": "berlin", "name": "Berlin"}, {"id": "koeln", "name": "Köln"}],
    "categories": {"gym": "Gym"},
    "venues": [
        {"n": "A <Gym>", "c": "berlin", "a": "Str 1", "k": ["gym"], "lat": 52.5, "lng": 13.4, "p": {"usc": {"m": 2}, "wellpass": {"m": 3}}},
        {"n": "B", "c": "koeln", "lat": 50.9, "lng": 7.0, "p": {"usc": {"m": 3}, "wellpass": {"m": 1}}},
        {"n": "C", "c": "berlin", "lat": 52.6, "lng": 13.3, "p": {"usc": {"m": 3}}},
    ],
}


class SeoTest(unittest.TestCase):
    def setUp(self):
        seo.MIN_CITY = 1
        self.site = seo.Site(DOC, TPL)

    def test_pairs_and_counts(self):
        self.assertEqual(set(self.site.pairs), {"urban-sports-club-essential-vs-egym-wellpass",
                                                "urban-sports-club-classic-vs-egym-wellpass"})
        self.assertEqual(len(self.site.pairs["urban-sports-club-classic-vs-egym-wellpass"]["venues"]), 2)

    def test_city_page_escapes_and_presets(self):
        status, html = self.site.render("urban-sports-club-classic-vs-egym-wellpass/berlin/")
        self.assertEqual(status, 200)
        self.assertIn("Ja: 1 Studio akzeptiert in Berlin sowohl", html)
        self.assertIn('data-preset="Du:usc.classic;Person 2:wellpass.wellpass"', html)
        self.assertIn("/gemeinsam-trainieren/urban-sports-club-classic-vs-egym-wellpass/berlin/", html)
        self.assertNotIn("{{", html)

    def test_unknown_and_empty_city_404(self):
        self.assertIsNone(self.site.render("nope-vs-nothing/"))
        self.assertIsNone(self.site.render("urban-sports-club-essential-vs-egym-wellpass/berlin/"))

    @unittest.skipUnless(os.path.isdir(og.FONTS), "fonts are only in the image")
    def test_share_images(self):
        for rel in ("", "urban-sports-club-classic-vs-egym-wellpass", "urban-sports-club-classic-vs-egym-wellpass/berlin"):
            png = self.site.image(rel)
            self.assertEqual(png[:8], b"\x89PNG\r\n\x1a\n")
            self.assertEqual(struct.unpack(">II", png[16:24]), (1200, 630))
        self.assertIsNone(self.site.image("nope"))
        self.assertIsNone(self.site.image("urban-sports-club-essential-vs-egym-wellpass/berlin"))

    def test_sitemap(self):
        xml = self.site.sitemap()
        self.assertIn("<loc>https://simon-frey.com/gemeinsam-trainieren/</loc>", xml)
        self.assertIn("urban-sports-club-classic-vs-egym-wellpass/koeln/", xml)
        self.assertIn("<lastmod>2026-12-18</lastmod>", xml)


if __name__ == "__main__":
    unittest.main()
