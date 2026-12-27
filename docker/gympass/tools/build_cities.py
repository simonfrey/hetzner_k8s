"""Build gympass/cities.json: one place per German municipality.

Input: cities1000.txt from https://download.geonames.org/export/dump/cities1000.zip
(GeoNames, CC BY 4.0) and optionally the HTML of https://urbansportsclub.com/de/venues,
whose city list has the usual German long forms ("Mülheim an der Ruhr").

    python3 tools/build_cities.py cities1000.txt [usc.html]
"""
import csv
import html
import json
import os
import re
import sys
from collections import Counter, defaultdict

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))
from gympass.util import haversine_km, slug  # noqa: E402

STATES = {"01": "Schleswig-Holstein", "02": "Hamburg", "03": "Niedersachsen", "04": "Bremen",
          "05": "Nordrhein-Westfalen", "06": "Hessen", "07": "Rheinland-Pfalz", "08": "Baden-Württemberg",
          "09": "Bayern", "10": "Saarland", "11": "Berlin", "12": "Brandenburg", "13": "Mecklenburg-Vorpommern",
          "14": "Sachsen", "15": "Sachsen-Anhalt", "16": "Thüringen"}
GERMAN = {"Munich": "München", "Nuremberg": "Nürnberg"}
IDS = {"Frankfurt am Main": "frankfurt"}  # ids that are already in published URLs


def main(geonames, usc=None):
    by_muni = defaultdict(list)
    with open(geonames, encoding="utf-8") as f:
        for r in csv.reader(f, delimiter="\t", quoting=csv.QUOTE_NONE):
            if r[8] == "DE" and r[7] in ("PPLC", "PPLA", "PPLA2", "PPLA3", "PPLA4", "PPL"):
                by_muni[r[13] or r[0]].append(r)
    places = []
    for rows in by_muni.values():
        r = max(rows, key=lambda r: (r[7] != "PPL", int(r[14])))  # seat of the municipality, else its largest place
        places.append({"name": GERMAN.get(r[1], r[1]), "lat": round(float(r[4]), 4), "lng": round(float(r[5]), 4),
                       "pop": int(r[14]), "state": STATES.get(r[13][:2], "")})
    places.sort(key=lambda p: -p["pop"])
    if usc:
        t = open(usc, encoding="utf-8").read()
        centers = json.loads(html.unescape(re.search(r'data-city-centers="([^"]*)"', t).group(1)))
        opts = re.search(r'<optgroup label="Deutschland">(.*?)</optgroup>', t, re.S).group(1)
        by_word = defaultdict(list)
        for p in places:
            by_word[re.split(r"\W", p["name"])[0]].append(p)
        for cid, name in re.findall(r'value="(\d+)">([^<]+)', opts):
            name, c = html.unescape(name).strip(), centers.get(cid)
            for p in by_word[re.split(r"\W", name)[0]]:
                if c and name != p["name"] and re.match(re.escape(p["name"]) + r"\b", name) \
                        and haversine_km(p["lat"], p["lng"], c["lat"], c["lng"]) < 6:
                    p["name"] = name
                    break
    # Unique names: the largest keeps the plain name if it is far bigger, the others get their state.
    for name, n in list(Counter(p["name"] for p in places).items()):
        if n > 1:
            same = [p for p in places if p["name"] == name]
            for p in same[1:] if same[0]["pop"] > 5 * same[1]["pop"] else same:
                p["name"] = f"{name} ({p['state']})"
    out, names, ids = [], set(), set()
    for p in places:
        cid = IDS.get(p["name"]) or slug(p["name"])
        if p["name"] in names or cid in ids:  # same name twice in one state: the smaller one is dropped
            print("dropped", p["name"], p["pop"], file=sys.stderr)
            continue
        names.add(p["name"])
        ids.add(cid)
        out.append([cid, p["name"], p["lat"], p["lng"], p["pop"]])
    path = os.path.join(os.path.dirname(__file__), "..", "gympass", "cities.json")
    with open(path, "w", encoding="utf-8") as f:
        f.write("[\n" + ",\n".join(json.dumps(c, ensure_ascii=False) for c in out) + "\n]\n")
    print(len(out), "places")


if __name__ == "__main__":
    main(*sys.argv[1:])
