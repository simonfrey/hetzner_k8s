"""Server-side rendered landing pages for search engines.

/gympass/                                  overview, links to every comparison
/gympass/<pass-a>-vs-<pass-b>/              e.g. urban-sports-club-classic-vs-egym-wellpass
/gympass/<pass-a>-vs-<pass-b>/<city>/       the same comparison for one city
/gympass/sitemap.xml                       all of the above

Each page is web/index.html with a page-specific title, description, canonical
URL, heading, preset memberships for the tool and a text section with the real
numbers from studios.json, so the content is crawlable without JavaScript.
"""
import json
import os
import re
from collections import Counter
from html import escape
from itertools import combinations

BASE_URL = os.environ.get("GYMPASS_BASE_URL", "https://simon-frey.com/gympass")
SITE_NAME = "Gym pass overlap"

PROVIDER_TEXT = {
    "usc": "Urban Sports Club is a monthly membership you can book yourself. It comes in the plans Essential, Classic, "
           "Premium and Max; a higher plan includes every studio of the lower ones.",
    "wellpass": "EGYM Wellpass (formerly Qualitrain) is a corporate fitness benefit: you get it through your employer. "
                "Plus1 is the add-on membership for a partner or family member, and only some studios accept it.",
    "wellhub": "Wellhub (formerly Gympass) is a corporate fitness benefit with several plans; your employer decides "
               "which plans you can choose.",
    "epassi": "Epassi (formerly Hansefit) is a corporate fitness benefit that your employer books for you; it has one "
              "plan for all its studios.",
}


def _slug(s):
    s = s.lower().replace("+", " plus").replace("ü", "ue").replace("ö", "oe").replace("ä", "ae").replace("ß", "ss")
    return re.sub(r"[^a-z0-9]+", "-", s).strip("-")


def _plan_label(provider, plan):
    return provider["name"] if plan["name"].lower() in provider["name"].lower() else f'{provider["name"]} {plan["name"]}'


class Site:
    """Everything derived from one studios.json; rebuilt when the file changes."""

    def __init__(self, doc, template):
        self.doc = doc
        self.template = template
        self.updated = (doc.get("generated_at") or "")[:10]
        self.cities = {c["id"]: c for c in doc["cities"]}
        self.passes = []  # standalone memberships with data
        for key, prov in doc["providers"].items():
            for idx, plan in enumerate(prov["plans"]):
                if key == "wellpass" and plan["key"] == "plus1":
                    continue  # add-on, not a membership of its own
                label = _plan_label(prov, plan)
                self.passes.append({"id": f"{key}.{plan['key']}", "prov": key, "idx": idx,
                                    "label": label, "slug": _slug(label.replace("(", "").replace(")", ""))})
        self.pairs = {}
        for a, b in combinations(self.passes, 2):
            if a["prov"] == b["prov"]:
                continue
            venues = [v for v in doc["venues"] if self._has(v, a) and self._has(v, b)]
            if not venues:
                continue
            slug = f'{a["slug"]}-vs-{b["slug"]}'
            self.pairs[slug] = {"a": a, "b": b, "slug": slug, "venues": venues,
                                "by_city": Counter(v["c"] for v in venues)}

    @staticmethod
    def _has(v, p):
        e = v["p"].get(p["prov"])
        return bool(e and (e["m"] >> p["idx"]) & 1)

    # ---- pages ------------------------------------------------------------
    def render(self, rel):
        """rel: path below /gympass/ ('' for the overview). Returns (status, html) or None for a redirect-less 404."""
        parts = [p for p in rel.strip("/").split("/") if p]
        if not parts:
            return 200, self._overview()
        pair = self.pairs.get(parts[0])
        if not pair or len(parts) > 2:
            return None
        if len(parts) == 1:
            return 200, self._pair(pair)
        city = self.cities.get(parts[1])
        if not city or not pair["by_city"].get(city["id"]):
            return None
        return 200, self._pair(pair, city)

    def sitemap(self):
        urls = [f"{BASE_URL}/"]
        for slug, pair in sorted(self.pairs.items()):
            urls.append(f"{BASE_URL}/{slug}/")
            urls += [f"{BASE_URL}/{slug}/{cid}/" for cid in sorted(pair["by_city"])]
        body = "".join(f"<url><loc>{escape(u)}</loc><lastmod>{self.updated}</lastmod></url>" for u in urls)
        return ('<?xml version="1.0" encoding="UTF-8"?>\n'
                f'<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">{body}</urlset>\n')

    def _footer_links(self):
        if not self.pairs:
            return ""
        items = "".join(
            f'<li><a href="/gympass/{p["slug"]}/">{escape(p["a"]["label"])} vs {escape(p["b"]["label"])}</a></li>'
            for p in sorted(self.pairs.values(), key=lambda p: (p["a"]["label"], p["b"]["label"])))
        return f'<nav class="compare-links" aria-label="Compare memberships"><h2>Compare memberships</h2><ul>{items}</ul></nav>'

    def _page(self, *, title, description, canonical, heading, intro, preset, query, seo_html, jsonld):
        t = self.template
        rep = {
            "{{TITLE}}": escape(title),
            "{{DESCRIPTION}}": escape(description),
            "{{CANONICAL}}": escape(canonical),
            "{{HEADING}}": escape(heading),
            "{{INTRO}}": escape(intro),
            "{{PRESET}}": escape(preset),
            "{{QUERY}}": escape(query),
            "{{SEO}}": seo_html,
            "{{FOOTER_LINKS}}": self._footer_links(),
            "{{JSONLD}}": json.dumps(jsonld, ensure_ascii=False).replace("</", "<\\/"),
        }
        for k, v in rep.items():
            t = t.replace(k, v)
        return t

    def _jsonld(self, name, description, url):
        return {"@context": "https://schema.org", "@type": "WebApplication", "name": name, "url": url,
                "description": description, "applicationCategory": "SportsApplication", "operatingSystem": "Any",
                "offers": {"@type": "Offer", "price": "0", "priceCurrency": "EUR"}, "dateModified": self.updated}

    def _overview(self):
        n = len(self.doc["venues"])
        provs = [p["name"] for p in self.doc["providers"].values()]
        names = (", ".join(provs[:-1]) + " and " + provs[-1] if len(provs) > 1 else "".join(provs)) or "all platforms"
        desc = (f"Compare fitness memberships with your friends: {n:,} studios from {names} in "
                f"{len(self.cities)} German cities. See where all of you can train together.")
        blurbs = "".join(f"<p>{escape(PROVIDER_TEXT[k])}</p>" for k in self.doc["providers"] if k in PROVIDER_TEXT)
        cities = ", ".join(c["name"] for c in self.doc["cities"])
        seo = (f'<section class="seo"><h2>Find studios you can use together</h2>'
               f"<p>You have Urban Sports Club, your friend gets EGYM Wellpass from work, and someone else has Epassi? "
               f"This tool puts the studio lists of the platforms side by side and shows the studios where every one "
               f"of you can check in. It covers {cities}.</p>{blurbs}"
               f"<p>The studio lists come from the providers' public studio finders and are updated monthly "
               f"(last update {self.updated or 'in progress'}). Studios that appear on several platforms under slightly different "
               f"names are matched automatically.</p></section>")
        return self._page(title=f"{SITE_NAME}: which gyms accept Urban Sports Club, Wellpass and Epassi?",
                          description=desc, canonical=f"{BASE_URL}/", heading=SITE_NAME,
                          intro="Add your memberships and your friends'. See every studio where all of you can train.",
                          preset="", query="", seo_html=seo, jsonld=self._jsonld(SITE_NAME, desc, f"{BASE_URL}/"))

    def _pair(self, pair, city=None):
        a, b = pair["a"]["label"], pair["b"]["label"]
        venues = pair["venues"]
        if city:  # same rule as the app's search box, which the page fills with the city name
            q = city["name"].lower()
            venues = [v for v in venues if q in " ".join(
                [v["n"], v.get("a") or "", self.cities.get(v["c"], {}).get("name", "")]
                + [e.get("n") or "" for e in v["p"].values()]).lower()]
        n = len(venues)
        where = f" in {city['name']}" if city else ""
        cats = Counter(k for v in venues for k in v.get("k", []))
        cat_names = self.doc["categories"]
        top_cats = ", ".join(f"{cat_names.get(k, k).lower()} ({c})" for k, c in cats.most_common(4))
        url = f"{BASE_URL}/{pair['slug']}/" + (f"{city['id']}/" if city else "")
        if city:
            desc = (f"{n:,} studios in {city['name']} accept both {a} and {b}"
                    + (f", most of them {cat_names.get(cats.most_common(1)[0][0], '').lower()}" if cats else "")
                    + ". Map, list and links to the providers, updated monthly.")
        else:
            top = ", ".join(f"{self.cities[c]['name']} ({k})" for c, k in pair["by_city"].most_common(3))
            desc = (f"Which gyms accept both {a} and {b}? {n:,} studios in {len(pair['by_city'])} German cities, "
                    f"e.g. {top}. Map and list, updated monthly.")
        title = f"{a} vs {b}{where}: {n:,} studios you can both use"

        blurbs = "".join(f"<p>{escape(PROVIDER_TEXT[p['prov']])}</p>"
                         for p in (pair["a"], pair["b"]) if p["prov"] in PROVIDER_TEXT)
        parts = [f'<section class="seo"><h2>Where can {escape(a)} and {escape(b)} members train together{escape(where)}?</h2>',
                 f"<p>{n:,} studios{escape(where)} accept both {escape(a)} and {escape(b)}."
                 + (f" The most common types are {escape(top_cats)}." if top_cats else "")
                 + " Add more memberships or friends in the tool above to narrow it down.</p>", blurbs]
        if not city:
            items = "".join(
                f'<li><a href="/gympass/{pair["slug"]}/{cid}/">{escape(a)} and {escape(b)} in '
                f'{escape(self.cities[cid]["name"])}</a>: {k} studios</li>'
                for cid, k in pair["by_city"].most_common())
            parts.append(f"<h3>Shared studios by city</h3><ul>{items}</ul>")
        else:
            rows = sorted(venues, key=lambda v: (-len(v["p"]), v["n"].lower()))[:60]
            items = "".join(f"<li><strong>{escape(v['n'])}</strong>" + (f", {escape(v['a'])}" if v.get("a") else "") + "</li>"
                            for v in rows)
            more = f"<p>…and {n - len(rows)} more in the list above.</p>" if n > len(rows) else ""
            parts.append(f"<h3>Studios in {escape(city['name'])} for {escape(a)} and {escape(b)}</h3>"
                         f"<ul class=\"studio-names\">{items}</ul>{more}"
                         f'<p><a href="/gympass/{pair["slug"]}/">{escape(a)} vs {escape(b)} in all cities</a></p>')
        parts.append(f"<p>Data from the providers' public studio finders, updated monthly (last update {self.updated}). "
                     "Studios listed on several platforms are matched automatically; check the provider's app "
                     "before you go.</p></section>")
        preset = f'You:{pair["a"]["id"]};Friend:{pair["b"]["id"]}'
        return self._page(title=title, description=desc, canonical=url, heading=f"{a} vs {b}{where}",
                          intro=f"{n:,} studios{where} accept both. Change the memberships to compare your own.",
                          preset=preset, query=city["name"] if city else "", seo_html="".join(parts),
                          jsonld=self._jsonld(title, desc, url))
