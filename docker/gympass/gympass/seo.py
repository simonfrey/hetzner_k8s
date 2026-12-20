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
MIN_CITY = 10  # fewer shared studios in a city: no page of its own (would be thin)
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
            by_city = Counter(v["c"] for v in venues)
            self.pairs[slug] = {"a": a, "b": b, "slug": slug, "venues": venues, "by_city": by_city,
                                "city_pages": [c for c, k in by_city.most_common() if k >= MIN_CITY]}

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
        if not city or city["id"] not in pair["city_pages"]:
            return None
        return 200, self._pair(pair, city)

    def sitemap(self):
        urls = [f"{BASE_URL}/"]
        for slug, pair in sorted(self.pairs.items()):
            urls.append(f"{BASE_URL}/{slug}/")
            urls += [f"{BASE_URL}/{slug}/{cid}/" for cid in sorted(pair["city_pages"])]
        body = "".join(f"<url><loc>{escape(u)}</loc><lastmod>{self.updated}</lastmod></url>" for u in urls)
        return ('<?xml version="1.0" encoding="UTF-8"?>\n'
                f'<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">{body}</urlset>\n')

    def _footer_links(self):
        if not self.pairs:
            return ""
        pairs = sorted(self.pairs.values(), key=lambda p: (p["a"]["label"], p["b"]["label"]))
        compare = "".join(
            f'<li><a href="/gympass/{p["slug"]}/">{escape(p["a"]["label"])} vs {escape(p["b"]["label"])}</a></li>'
            for p in pairs)
        # The same pages, worded the way people ask: the employer pass is usually "mine",
        # the self-booked Urban Sports Club the friend's (and the other way round for USC pairs).
        friend = "".join(
            f'<li><a href="/gympass/{p["slug"]}/">I have {escape(p["b"]["label"])}, my friend has '
            f'{escape(p["a"]["label"])}: where can we train?</a></li>' for p in pairs)
        return ('<div class="footer-links">'
                f'<nav class="compare-links" aria-label="Train with a friend"><h2>Train with a friend</h2><ul>{friend}</ul></nav>'
                f'<nav class="compare-links" aria-label="Compare memberships"><h2>Compare memberships</h2><ul>{compare}</ul></nav>'
                "</div>")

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

    # ---- helpers for the text -----------------------------------------------
    def _count(self, p, city=None):
        return sum(1 for v in self.doc["venues"] if self._has(v, p) and (not city or v["c"] == city))

    def _upgrade(self, pair, city=None):
        """(label, extra studios) for the next higher plan of either side, if that adds studios."""
        out = []
        for side, other in (("a", "b"), ("b", "a")):
            p = pair[side]
            higher = next((q for q in self.passes if q["prov"] == p["prov"] and q["idx"] == p["idx"] + 1), None)
            if not higher:
                continue
            n = sum(1 for v in self.doc["venues"] if self._has(v, higher) and self._has(v, pair[other])
                    and (not city or v["c"] == city))
            base = sum(1 for v in pair["venues"] if not city or v["c"] == city)
            if n > base:
                out.append((p["label"], higher["label"], n - base))
        return out

    @staticmethod
    def _pct(part, whole):
        return f"{round(100 * part / whole)}%" if whole else "0%"

    def _facts(self, items):
        return '<dl class="facts">' + "".join(
            f"<div><dt>{escape(k)}</dt><dd>{escape(v)}</dd></div>" for k, v in items) + "</dl>"

    def _faq(self, provs):
        qa = [("Do we need the same membership to train together?",
               "No. Every platform pays the studio for your check-in, so two people with different memberships "
               "can visit the same studio as long as it is on both lists. Studios can limit visits per platform, "
               "and some courses must be booked in the app of your own platform.")]
        if "wellpass" in provs or "epassi" in provs or "wellhub" in provs:
            qa.append(("Can I get Wellpass, Wellhub or Epassi privately?",
                       "No, these three are only available through an employer that booked them. "
                       "Urban Sports Club is the one you can sign up for yourself."))
        if "classpass" in provs:
            qa.append(("How does ClassPass fit in?",
                       "ClassPass works with credits instead of plan tiers: every ClassPass studio takes every plan, "
                       "a visit just costs more or fewer credits. So every listed studio counts as shared."))
        partial = [p for p in sorted(provs) if self.doc["providers"].get(p, {}).get("cities")]
        for p in partial:
            info = self.doc["providers"][p]
            names = " and ".join(self.cities[c]["name"] for c in info["cities"] if c in self.cities)
            qa.append((f"Why does {info['name']} only show {names}?",
                       f"The {info['name']} data was collected for {names} so far. Other cities follow; until then "
                       f"{info['name']} studios elsewhere are missing here."))
        if "usc" in provs:
            qa.append(("Which Urban Sports Club plan do I need?",
                       "The plans build on each other: Classic includes all Essential studios, Premium all Classic "
                       "studios, Max everything. Pick the plan in the tool above to see what you share."))
        qa.append(("How current is this?",
                   f"The studio lists are loaded from the providers' public studio finders every month (last "
                   f"update {self.updated or 'in progress'}). Studios listed under different names are matched "
                   "automatically, so check the app before you go."))
        return '<div class="faq"><h3>Questions</h3>' + "".join(
            f"<details><summary>{escape(q)}</summary><p>{escape(a)}</p></details>" for q, a in qa) + "</div>"

    def _city_chips(self, pair, current=None):
        links = []
        for cid in pair["city_pages"]:
            name = escape(self.cities[cid]["name"])
            k = pair["by_city"][cid]
            if cid == current:
                links.append(f'<li><span aria-current="page">{name} <small>{k}</small></span></li>')
            else:
                links.append(f'<li><a href="/gympass/{pair["slug"]}/{cid}/">{name} <small>{k}</small></a></li>')
        return '<ul class="chips">' + "".join(links) + "</ul>" if links else ""

    # ---- overview -------------------------------------------------------------
    def _overview(self):
        n = len(self.doc["venues"])
        provs = [p["name"] for p in self.doc["providers"].values()]
        names = (", ".join(provs[:-1]) + " and " + provs[-1] if len(provs) > 1 else "".join(provs)) or "all platforms"
        multi = sum(1 for v in self.doc["venues"] if len(v["p"]) > 1)
        desc = (f"You have Urban Sports Club, your friend gets Wellpass from work? See the {n:,} studios of {names} "
                f"on one map and find where you can train together.")
        # matrix: shared studios for every pair
        labels = [p for p in self.passes if any(p in (q["a"], q["b"]) for q in self.pairs.values())]
        head = "".join(f"<th scope=\"col\">{escape(p['label'])}</th>" for p in labels)
        rows = []
        for a in labels:
            cells = []
            for b in labels:
                pair = self.pairs.get(f'{a["slug"]}-vs-{b["slug"]}') or self.pairs.get(f'{b["slug"]}-vs-{a["slug"]}')
                cells.append(f'<td><a href="/gympass/{pair["slug"]}/">{len(pair["venues"]):,}</a></td>' if pair
                             else "<td>–</td>")
            rows.append(f"<tr><th scope=\"row\">{escape(a['label'])}</th>{''.join(cells)}</tr>")
        matrix = (f'<div class="matrix-wrap"><table class="matrix"><caption>Studios that accept both memberships '
                  f'(click a number)</caption><thead><tr><td></td>{head}</tr></thead><tbody>{"".join(rows)}</tbody>'
                  f"</table></div>") if labels else ""
        facts = self._facts([("Studios", f"{n:,}"), ("On several platforms", f"{multi:,}"),
                             ("Cities", str(len(self.cities))), ("Updated", self.updated or "in progress")])
        seo = (f'<section class="seo"><div class="seo-main"><h2>Where can we train together?</h2>'
               f"<p>Gym memberships in Germany are split across platforms: Urban Sports Club you book yourself, "
               f"EGYM Wellpass, Wellhub and Epassi come from your employer. Friends and colleagues often end up on "
               f"different ones. This tool matches the studio lists of all platforms, so you see the studios where "
               f"everyone in your group can check in.</p>{facts}{matrix}</div>"
               f'<div class="seo-side">{self._faq(set(self.doc["providers"]))}</div></section>')
        return self._page(title="Urban Sports Club, Wellpass, Wellhub, Epassi, ClassPass: find gyms you can share",
                          description=desc, canonical=f"{BASE_URL}/", heading=SITE_NAME,
                          intro="Pick your membership and your friends'. See every studio where all of you can train.",
                          preset="", query="", seo_html=seo, jsonld=self._jsonld(SITE_NAME, desc, f"{BASE_URL}/"))

    # ---- one comparison (optionally one city) -----------------------------------
    def _pair(self, pair, city=None):
        a, b = pair["a"]["label"], pair["b"]["label"]
        cid = city["id"] if city else None
        venues = pair["venues"]
        if city:  # same rule as the app's search box, which the page fills with the city name
            q = city["name"].lower()
            venues = [v for v in venues if q in " ".join(
                [v["n"], v.get("a") or "", self.cities.get(v["c"], {}).get("name", "")]
                + [e.get("n") or "" for e in v["p"].values()]).lower()]
        n = len(venues)
        na, nb = self._count(pair["a"], cid), self._count(pair["b"], cid)
        where = f" in {city['name']}" if city else ""
        cat_names = self.doc["categories"]
        cats = Counter(k for v in venues for k in v.get("k", []))
        top_cats = [cat_names.get(k, k) for k, _ in cats.most_common(3)]
        url = f"{BASE_URL}/{pair['slug']}/" + (f"{cid}/" if city else "")

        answer = (f"Yes: {n:,} studio{'' if n == 1 else 's'}{where} {'accepts' if n == 1 else 'accept'} both {a} and {b}. That is {self._pct(n, na)} of the "
                  f"{na:,} {a} studios{where} and {self._pct(n, nb)} of the {nb:,} {b} studios.")
        if top_cats:
            answer += f" Most of them offer {', '.join(c.lower() for c in top_cats[:-1])}" + \
                      (f" or {top_cats[-1].lower()}." if len(top_cats) > 1 else f"{top_cats[0].lower()}.")
        tips = "".join(f"<p>Tip: with {escape(hi)} instead of {escape(lo)} you would share {k:,} more studios"
                       f"{escape(where)}.</p>" for lo, hi, k in self._upgrade(pair, cid))
        if city:
            facts = self._facts([("Shared studios", f"{n:,}"), (f"of {a}", self._pct(n, na)),
                                 (f"of {b}", self._pct(n, nb)), ("Updated", self.updated)])
            desc = (f"{n:,} studios in {city['name']} accept both {a} and {b}"
                    + (f", mostly {top_cats[0].lower()}" if top_cats else "") + ". See them on a map, updated monthly.")
            more = (f'<h3>Other cities</h3>{self._city_chips(pair, cid)}'
                    f'<p><a href="/gympass/{pair["slug"]}/">{escape(a)} vs {escape(b)}: all cities</a></p>')
        else:
            top = pair["by_city"].most_common(1)[0]
            facts = self._facts([("Shared studios", f"{n:,}"), (f"of {a}", self._pct(n, na)),
                                 (f"of {b}", self._pct(n, nb)),
                                 ("Most in", f"{self.cities[top[0]]['name']} ({top[1]})")])
            desc = (f"Can {a} and {b} members train together? Yes, in {n:,} studios, most of them in "
                    f"{self.cities[top[0]]['name']}. See them on a map, updated monthly.")
            more = f"<h3>By city</h3>{self._city_chips(pair)}"
        seo = (f'<section class="seo"><div class="seo-main">'
               f"<h2>Can {escape(a)} and {escape(b)} members train together{escape(where)}?</h2>"
               f"<p>{escape(answer)}</p>{tips}{facts}{more}</div>"
               f'<div class="seo-side">{self._faq({pair["a"]["prov"], pair["b"]["prov"]})}</div></section>')
        title = f"{a} vs {b}{where}: {n:,} shared studios"
        return self._page(title=title, description=desc, canonical=url, heading=f"{a} vs {b}{where}",
                          intro=f"{n:,} studios{where} accept both. Change the memberships to compare your own.",
                          preset=f'You:{pair["a"]["id"]};Friend:{pair["b"]["id"]}',
                          query=city["name"] if city else "", seo_html=seo, jsonld=self._jsonld(title, desc, url))
