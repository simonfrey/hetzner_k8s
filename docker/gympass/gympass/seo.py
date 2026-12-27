"""Server-side rendered landing pages for search engines.

/gemeinsam-trainieren/                                  overview, links to every comparison
/gemeinsam-trainieren/<pass-a>-vs-<pass-b>/              e.g. urban-sports-club-classic-vs-egym-wellpass
/gemeinsam-trainieren/<pass-a>-vs-<pass-b>/<city>/       the same comparison for one city
/gemeinsam-trainieren/sitemap.xml                       all of the above

Each page is web/index.html with a page-specific title, description, canonical
URL, heading, preset memberships for the tool and a text section with the real
numbers from studios.json, so the content is crawlable without JavaScript.
"""
import json
import os
import threading
from collections import Counter, OrderedDict
from html import escape
from itertools import combinations

from . import og
from .config import GERMANY
from .util import slug

BASE_URL = os.environ.get("GYMPASS_BASE_URL", "https://simon-frey.com/gemeinsam-trainieren")
MIN_CITY = 10  # fewer shared studios in a city: no page of its own (would be thin)
SITE_NAME = "Gemeinsam trainieren"

MAX_IMAGES = 150  # share images kept in memory, about 60 KB each
MAX_CHIPS = 40  # city links per comparison page; the sitemap has all of them


def _n(k):
    return f"{k:,}".replace(",", ".")


def _date(iso):
    return ".".join(reversed(iso.split("-")))


def _and(items):
    items = list(items)
    return " und ".join([", ".join(items[:-1]), items[-1]] if len(items) > 1 else items)


def _plan_label(provider, plan):
    return provider["name"] if plan["name"].lower() in provider["name"].lower() else f'{provider["name"]} {plan["name"]}'


class Site:
    """Everything derived from one studios.json; rebuilt when the file changes."""

    def __init__(self, doc, template):
        self.doc = doc
        self.template = template
        self._images = OrderedDict()
        self._images_lock = threading.Lock()
        self.updated = (doc.get("generated_at") or "")[:10]
        self.cities = {c["id"]: c for c in doc["cities"]}
        self.passes = []  # standalone memberships with data
        for key, prov in doc["providers"].items():
            for idx, plan in enumerate(prov["plans"]):
                if key == "wellpass" and plan["key"] == "plus1":
                    continue  # add-on, not a membership of its own
                label = _plan_label(prov, plan)
                self.passes.append({"id": f"{key}.{plan['key']}", "prov": key, "idx": idx,
                                    "label": label, "slug": slug(label.replace("(", "").replace(")", ""))})
        self.pairs = {}
        for a, b in combinations(self.passes, 2):
            if a["prov"] == b["prov"]:
                continue
            venues = [v for v in doc["venues"] if self._has(v, a) and self._has(v, b)]
            if not venues:
                continue
            pair_slug = f'{a["slug"]}-vs-{b["slug"]}'
            by_city = Counter(v["c"] for v in venues)
            self.pairs[pair_slug] = {"a": a, "b": b, "slug": pair_slug, "venues": venues, "by_city": by_city,
                                "city_pages": [c for c, k in by_city.most_common() if k >= MIN_CITY]}

    @staticmethod
    def _has(v, p):
        e = v["p"].get(p["prov"])
        return bool(e and (e["m"] >> p["idx"]) & 1)

    # ---- pages ------------------------------------------------------------
    def render(self, rel):
        """rel: path below /gemeinsam-trainieren/ ('' for the overview). Returns (status, html) or None for a redirect-less 404."""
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

    def image(self, rel):
        """Share image for the page at rel, or None if there is no such page."""
        parts = [p for p in rel.strip("/").split("/") if p]
        pair = self.pairs.get(parts[0]) if parts else None
        city = self.cities.get(parts[1]) if len(parts) == 2 else None
        if len(parts) > 2 or (parts and not pair) or (len(parts) == 2 and
                                                      (not city or city["id"] not in pair["city_pages"])):
            return None
        key = "/".join(parts)
        with self._images_lock:  # one at a time: drawing takes about half a second of CPU
            if key not in self._images:
                self._images[key] = self._draw(pair, city)
                if len(self._images) > MAX_IMAGES:
                    self._images.popitem(last=False)
            self._images.move_to_end(key)
            return self._images[key]

    def _draw(self, pair, city):
        def points(venues):
            return [(v["lat"], v["lng"]) for v in venues if not city or v["c"] == city["id"]]

        if not pair:
            multi = [v for v in self.doc["venues"] if len(v["p"]) > 1]
            return og.render(title=["Wo können wir zusammen trainieren?"], number=_n(len(self.doc["venues"])),
                             caption="Studios in ganz Deutschland", bounds=GERMANY,
                             back=points(self.doc["venues"]), front=points(multi))
        front = points(pair["venues"])
        caption = "gemeinsames Studio" if len(front) == 1 else "gemeinsame Studios"
        either = [v for v in self.doc["venues"] if self._has(v, pair["a"]) or self._has(v, pair["b"])]
        return og.render(title=[pair["a"]["label"], pair["b"]["label"]], number=_n(len(front)),
                         caption=caption + (f" in {city['name']}" if city else " in Deutschland"),
                         back=points(either), front=front, bounds=None if city else GERMANY)

    def sitemap(self):
        urls = [f"{BASE_URL}/"]
        for pair_slug, pair in sorted(self.pairs.items()):
            urls.append(f"{BASE_URL}/{pair_slug}/")
            urls += [f"{BASE_URL}/{pair_slug}/{cid}/" for cid in sorted(pair["city_pages"])]
        body = "".join(f"<url><loc>{escape(u)}</loc><lastmod>{self.updated}</lastmod></url>" for u in urls)
        return ('<?xml version="1.0" encoding="UTF-8"?>\n'
                f'<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">{body}</urlset>\n')

    def _footer_links(self):
        if not self.pairs:
            return ""
        pairs = sorted(self.pairs.values(), key=lambda p: (p["a"]["label"], p["b"]["label"]))
        compare = "".join(
            f'<li><a href="/gemeinsam-trainieren/{p["slug"]}/">{escape(p["a"]["label"])} vs. {escape(p["b"]["label"])}</a></li>'
            for p in pairs)
        # The same pages, worded the way people ask: the employer pass is usually "mine",
        # the self-booked Urban Sports Club the friend's.
        friend = "".join(
            f'<li><a href="/gemeinsam-trainieren/{p["slug"]}/">Ich habe {escape(p["b"]["label"])}, du hast '
            f'{escape(p["a"]["label"])}: Wo können wir trainieren?</a></li>' for p in pairs)
        return ('<div class="footer-links">'
                f'<nav class="compare-links" aria-label="Mit Freunden trainieren"><h2>Mit Freunden trainieren</h2><ul>{friend}</ul></nav>'
                f'<nav class="compare-links" aria-label="Mitgliedschaften vergleichen"><h2>Mitgliedschaften vergleichen</h2><ul>{compare}</ul></nav>'
                "</div>")

    def _page(self, *, title, description, canonical, heading, intro, preset, query, seo_html, jsonld):
        t = self.template
        rep = {
            "{{TITLE}}": escape(title),
            "{{DESCRIPTION}}": escape(description),
            "{{CANONICAL}}": escape(canonical),
            "{{IMAGE}}": escape(f"{BASE_URL}/og/{canonical[len(BASE_URL):].strip('/') or 'start'}.png?v={self.updated}"),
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
        return f"{round(100 * part / whole)} %" if whole else "0 %"

    def _facts(self, items):
        return '<dl class="facts">' + "".join(
            f"<div><dt>{escape(k)}</dt><dd>{escape(v)}</dd></div>" for k, v in items) + "</dl>"

    def _faq(self, provs):
        qa = [("Brauchen wir die gleiche Mitgliedschaft, um zusammen zu trainieren?",
               "Nein. Jeder Anbieter bezahlt das Studio für deinen Check-in. Ihr könnt also mit verschiedenen "
               "Mitgliedschaften ins selbe Studio, solange es bei beiden Anbietern gelistet ist. Manche Studios "
               "begrenzen die Besuche pro Anbieter, und manche Kurse musst du in der App deines Anbieters buchen.")]
        if "wellpass" in provs or "epassi" in provs or "wellhub" in provs:
            qa.append(("Kann ich Wellpass, Wellhub oder Epassi privat abschließen?",
                       "Nein, diese drei gibt es nur über einen Arbeitgeber, der sie gebucht hat. "
                       "Urban Sports Club und ClassPass kannst du selbst abschließen."))
        if "classpass" in provs:
            qa.append(("Wie funktioniert ClassPass?",
                       "ClassPass arbeitet mit Credits statt mit Tarifstufen: Jedes ClassPass-Studio steht in jedem "
                       "Tarif offen, ein Besuch kostet nur mehr oder weniger Credits. Deshalb zählt hier jedes "
                       "gelistete Studio."))
        partial = [p for p in sorted(provs) if self.doc["providers"].get(p, {}).get("cities")]
        for p in partial:
            info = self.doc["providers"][p]
            names = _and(self.cities[c]["name"] for c in info["cities"] if c in self.cities)
            qa.append((f"Warum gibt es {info['name']} nur für {names}?",
                       f"Die Studios von {info['name']} sind bisher nur für {names} erfasst. In anderen Städten "
                       f"fehlen sie hier noch."))
        if "usc" in provs:
            qa.append(("Welchen Urban-Sports-Club-Tarif brauche ich?",
                       "Die Tarife bauen aufeinander auf: Classic enthält alle Essential-Studios, Premium alle "
                       "Classic-Studios und Max alle Studios. Wähle oben deinen Tarif, um eure gemeinsamen Studios "
                       "zu sehen."))
        qa.append(("Wie aktuell sind die Daten?",
                   "Die Studiolisten von Urban Sports Club, Wellpass und Epassi werden jeden Monat aus den "
                   "öffentlichen Studiosuchen geladen, ClassPass und Wellhub in größeren Abständen. "
                   f"Letzte Aktualisierung: {_date(self.updated) or 'läuft gerade'}. Studios mit unterschiedlichen "
                   "Namen werden automatisch zugeordnet, schau also vor dem Besuch in der App nach."))
        return '<div class="faq"><h3>Fragen</h3>' + "".join(
            f"<details><summary>{escape(q)}</summary><p>{escape(a)}</p></details>" for q, a in qa) + "</div>"

    def _city_chips(self, pair, current=None):
        links = []
        for cid in pair["city_pages"][:MAX_CHIPS]:
            name = escape(self.cities[cid]["name"])
            k = pair["by_city"][cid]
            if cid == current:
                links.append(f'<li><span aria-current="page">{name} <small>{_n(k)}</small></span></li>')
            else:
                links.append(f'<li><a href="/gemeinsam-trainieren/{pair["slug"]}/{cid}/">{name} <small>{_n(k)}</small></a></li>')
        return '<ul class="chips">' + "".join(links) + "</ul>" if links else ""

    # ---- overview -------------------------------------------------------------
    def _overview(self):
        n = len(self.doc["venues"])
        names = _and(p["name"] for p in self.doc["providers"].values()) or "allen Anbietern"
        multi = sum(1 for v in self.doc["venues"] if len(v["p"]) > 1)
        desc = (f"Du hast Urban Sports Club, deine Freunde haben Wellpass über die Arbeit? {_n(n)} Studios von {names} "
                f"auf einer Karte: Finde heraus, wo ihr zusammen trainieren könnt.")
        # matrix: shared studios for every pair
        labels = [p for p in self.passes if any(p in (q["a"], q["b"]) for q in self.pairs.values())]
        head = "".join(f"<th scope=\"col\">{escape(p['label'])}</th>" for p in labels)
        rows = []
        for a in labels:
            cells = []
            for b in labels:
                pair = self.pairs.get(f'{a["slug"]}-vs-{b["slug"]}') or self.pairs.get(f'{b["slug"]}-vs-{a["slug"]}')
                cells.append(f'<td><a href="/gemeinsam-trainieren/{pair["slug"]}/">{_n(len(pair["venues"]))}</a></td>' if pair
                             else "<td>–</td>")
            rows.append(f"<tr><th scope=\"row\">{escape(a['label'])}</th>{''.join(cells)}</tr>")
        matrix = (f'<div class="matrix-wrap"><table class="matrix"><caption>Studios, die beide Mitgliedschaften '
                  f'akzeptieren (Zahl anklicken)</caption><thead><tr><td></td>{head}</tr></thead>'
                  f'<tbody>{"".join(rows)}</tbody></table></div>') if labels else ""
        facts = self._facts([("Studios", _n(n)), ("Bei mehreren Anbietern", _n(multi)),
                             ("Städte und Gemeinden", _n(len(self.cities))),
                             ("Stand", _date(self.updated) or "läuft gerade")])
        seo = (f'<section class="seo"><div class="seo-main"><h2>Wo können wir zusammen trainieren?</h2>'
               f"<p>Fitness-Mitgliedschaften verteilen sich in Deutschland auf mehrere Anbieter: Urban Sports Club "
               f"und ClassPass buchst du selbst, EGYM Wellpass, Wellhub und Epassi kommen vom Arbeitgeber. In vielen "
               f"Freundeskreisen und Teams hat deshalb jede Person etwas anderes. Diese Seite gleicht die Studiolisten "
               f"aller Anbieter ab und zeigt dir die Studios, in denen ihr alle einchecken könnt.</p>{facts}{matrix}</div>"
               f'<div class="seo-side">{self._faq(set(self.doc["providers"]))}</div></section>')
        return self._page(title="Urban Sports Club, Wellpass, Wellhub, Epassi, ClassPass: gemeinsame Studios finden",
                          description=desc, canonical=f"{BASE_URL}/", heading="Fitness-Mitgliedschaften vergleichen.",
                          intro="Wähle deine Mitgliedschaft und die deiner Freunde. Du siehst alle Studios, in denen "
                                "ihr zusammen trainieren könnt.",
                          preset="", query="", seo_html=seo, jsonld=self._jsonld(SITE_NAME, desc, f"{BASE_URL}/"))

    # ---- one comparison (optionally one city) -----------------------------------
    def _pair(self, pair, city=None):
        a, b = pair["a"]["label"], pair["b"]["label"]
        cid = city["id"] if city else None
        venues = [v for v in pair["venues"] if not city or v["c"] == cid]
        n = len(venues)
        na, nb = self._count(pair["a"], cid), self._count(pair["b"], cid)
        where = f" in {city['name']}" if city else ""
        cat_names = self.doc["categories"]
        cats = Counter(k for v in venues for k in v.get("k", []))
        top_cats = [cat_names.get(k, k) for k, _ in cats.most_common(3)]
        url = f"{BASE_URL}/{pair['slug']}/" + (f"{cid}/" if city else "")

        answer = (f"Ja: {_n(n)} {'Studio akzeptiert' if n == 1 else 'Studios akzeptieren'}{where} sowohl {a} als auch "
                  f"{b}. Das sind {self._pct(n, na)} der {_n(na)} Studios von {a}{where} und {self._pct(n, nb)} der "
                  f"{_n(nb)} Studios von {b}.")
        if top_cats:
            answer += f" Am häufigsten vertreten: {_and(top_cats)}."
        tips = "".join(f"<p>Tipp: Mit {escape(hi)} statt {escape(lo)} {'kommt' if k == 1 else 'kommen'}{escape(where)} "
                       f"{_n(k)} {'gemeinsames Studio' if k == 1 else 'gemeinsame Studios'} dazu.</p>"
                       for lo, hi, k in self._upgrade(pair, cid))
        facts = [("Gemeinsame Studios", _n(n)), (f"Anteil {a}", self._pct(n, na)), (f"Anteil {b}", self._pct(n, nb))]
        if city:
            facts.append(("Stand", _date(self.updated)))
            desc = (f"{_n(n)} {'Studio' if n == 1 else 'Studios'} in {city['name']} mit {a} und {b}"
                    + (f", am häufigsten: {top_cats[0]}" if top_cats else "") + ". Alle auf einer Karte.")
            more = (f'<h3>Andere Städte</h3>{self._city_chips(pair, cid)}'
                    f'<p><a href="/gemeinsam-trainieren/{pair["slug"]}/">{escape(a)} vs. {escape(b)}: alle Städte</a></p>')
        else:
            top = pair["by_city"].most_common(1)[0]
            facts.append(("Die meisten in", f"{self.cities[top[0]]['name']} ({_n(top[1])})"))
            desc = (f"Kann man mit {a} und {b} zusammen trainieren? Ja, in {_n(n)} "
                    f"{'Studio' if n == 1 else 'Studios'}, die meisten in {self.cities[top[0]]['name']}. "
                    f"Alle auf einer Karte.")
            chips = self._city_chips(pair)
            more = f"<h3>Nach Stadt</h3>{chips}" if chips else ""
        seo = (f'<section class="seo"><div class="seo-main">'
               f"<h2>Kann man mit {escape(a)} und {escape(b)}{escape(where)} zusammen trainieren?</h2>"
               f"<p>{escape(answer)}</p>{tips}{self._facts(facts)}{more}</div>"
               f'<div class="seo-side">{self._faq({pair["a"]["prov"], pair["b"]["prov"]})}</div></section>')
        title = f"{a} vs. {b}{where}: {_n(n)} {'gemeinsames Studio' if n == 1 else 'gemeinsame Studios'}"
        return self._page(title=title, description=desc, canonical=url, heading=f"{a} vs. {b}{where}",
                          intro=f"{_n(n)} {'Studio akzeptiert' if n == 1 else 'Studios akzeptieren'}{where} beide. "
                                "Ändere die Mitgliedschaften, um eure eigenen zu vergleichen.",
                          preset=f'Du:{pair["a"]["id"]};Person 2:{pair["b"]["id"]}',
                          query=city["name"] if city else "", seo_html=seo, jsonld=self._jsonld(title, desc, url))
