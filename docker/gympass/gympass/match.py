"""Merge the provider listings into one venue list.

1. Candidate pairs: listings of two different providers within MAX_DIST_M.
2. Rules: similar name and close enough -> same venue; clearly different -> not.
3. Unclear pairs go to the LLM (cached by listing ids, so each pair is asked once).
4. Greedy clustering, strongest pairs first, at most one listing per provider
   in a venue.
"""
import difflib
import logging
import math
import re
import unicodedata

from . import llm
from .config import CITIES
from .util import haversine_km

log = logging.getLogger("gympass.match")

MAX_DIST_M = 250
LLM_MAX_NEW_PAIRS = 6000  # per run; the rest is asked in the next run

_STOP = {
    "gmbh", "ev", "e", "v", "ug", "co", "kg", "ag", "mbh", "the", "and", "und", "der", "die", "das",
    "im", "in", "am", "an", "at", "by", "de", "du", "of", "fur", "fuer", "for", "main",
}
_GENERIC = {
    "fitness", "gym", "yoga", "studio", "sport", "sports", "club", "center", "centre", "zentrum",
    "bad", "schwimmbad", "hallenbad", "freibad", "sauna", "pilates", "boxing", "dance", "tanz",
    "crossfit", "box", "academy", "akademie", "training", "health", "spa", "physio", "therapie",
}
_CITY_TOKENS = {}  # city id -> tokens of its name


def _fold(s):
    s = s.lower().replace("ä", "ae").replace("ö", "oe").replace("ü", "ue").replace("ß", "ss")
    s = unicodedata.normalize("NFKD", s)
    return "".join(ch for ch in s if not unicodedata.combining(ch))


for _c in CITIES:
    _CITY_TOKENS[_c["id"]] = set(re.findall(r"[a-z0-9]+", _fold(_c["name"]))) | {_c["id"]}


def tokens(name, city=()):
    """Words of a studio name without filler words and the given city tokens."""
    toks = re.findall(r"[a-z0-9]+", _fold(name))
    keep = [t for t in toks if t not in _STOP and t not in city]
    return keep or toks


def _tok_eq(a, b):
    if a == b:
        return True
    if min(len(a), len(b)) >= 4 and (a.startswith(b) or b.startswith(a)):
        return True
    return min(len(a), len(b)) >= 5 and difflib.SequenceMatcher(None, a, b).ratio() >= 0.85


def similarity(a, b, cities=()):
    """cities: ids of the cities the two studios are in; their names don't count as similarity."""
    city = set().union(*(_CITY_TOKENS.get(c, ()) for c in cities))
    ta, tb = tokens(a, city), tokens(b, city)
    if not ta or not tb:
        return 0.0
    seq = difflib.SequenceMatcher(None, " ".join(sorted(ta)), " ".join(sorted(tb))).ratio()
    compact = difflib.SequenceMatcher(None, "".join(ta), "".join(tb)).ratio()
    small, big = (ta, tb) if len(ta) <= len(tb) else (tb, ta)
    hit = [t for t in small if any(_tok_eq(t, u) for u in big)]
    contain = len(hit) / len(small)
    distinct = [t for t in hit if t not in _GENERIC]
    if not distinct:
        contain *= 0.5  # only words like "fitness" or "yoga" in common
    elif small[0] not in hit:
        # The leading word is usually the brand; sharing only the rest (often a
        # place name like "Arthur-Bretschneider-Park") is a case for the LLM.
        contain *= 0.75
    return max(seq, compact, contain * 0.95)


def classify(sim, dist_m):
    """'yes', 'no' or 'ask' (LLM)."""
    if sim >= 0.9 and dist_m <= MAX_DIST_M:
        return "yes"
    if sim >= 0.7 and dist_m <= 100:
        return "yes"
    if dist_m <= 150 and sim >= 0.35:
        return "ask"
    if dist_m <= 40 and sim >= 0.2:
        return "ask"
    return "no"


def _pair_key(a, b):
    ka, kb = f"{a['provider']}:{a['id']}", f"{b['provider']}:{b['id']}"
    return "|".join(sorted((ka, kb)))


def merge(listings, llm_cache):
    """listings: flat list of venue dicts with 'provider'. Returns (venues, stats)."""
    # Spatial grid of about 250 m cells.
    cell = 0.0025
    grid = {}
    for i, v in enumerate(listings):
        grid.setdefault((math.floor(v["lat"] / cell), math.floor(v["lng"] / cell)), []).append(i)

    edges, ask = [], []
    for i, a in enumerate(listings):
        gy, gx = math.floor(a["lat"] / cell), math.floor(a["lng"] / cell)
        for dy in (-1, 0, 1):
            for dx in (-1, 0, 1):
                for j in grid.get((gy + dy, gx + dx), ()):
                    if j <= i:
                        continue
                    b = listings[j]
                    if a["provider"] == b["provider"]:
                        continue
                    d = haversine_km(a["lat"], a["lng"], b["lat"], b["lng"]) * 1000
                    if d > MAX_DIST_M:
                        continue
                    sim = similarity(a["name"], b["name"], (a["city"], b["city"]))
                    verdict = classify(sim, d)
                    if verdict == "yes":
                        edges.append((2 + sim - d / 10000, i, j))
                    elif verdict == "ask":
                        key = _pair_key(a, b)
                        cached = llm_cache.get(key)
                        if cached is True:
                            edges.append((1 + sim - d / 10000, i, j))
                        elif cached is None:
                            ask.append((sim, d, i, j, key))

    stats = {"listings": len(listings), "rule_matches": len(edges), "llm_cached": 0, "llm_asked": 0, "llm_pending": 0}
    stats["llm_cached"] = sum(1 for e in edges if e[0] < 2)
    if ask and llm.enabled():
        ask.sort(key=lambda x: (-x[0], x[1]))  # most likely matches first
        todo, rest = ask[:LLM_MAX_NEW_PAIRS], ask[LLM_MAX_NEW_PAIRS:]
        answers = llm.decide([(listings[i], listings[j], d) for _, d, i, j, _ in todo])
        for (sim, d, i, j, key), same in zip(todo, answers):
            if same is None:
                continue
            llm_cache[key] = same
            stats["llm_asked"] += 1
            if same:
                edges.append((1 + sim - d / 10000, i, j))
        stats["llm_pending"] = len(rest) + sum(1 for s in answers if s is None)
    else:
        stats["llm_pending"] = len(ask)

    # Greedy union, strongest first, one listing per provider per venue.
    parent = list(range(len(listings)))
    provs = [{v["provider"]} for v in listings]

    def find(x):
        while parent[x] != x:
            parent[x] = parent[parent[x]]
            x = parent[x]
        return x

    for _, i, j in sorted(edges, reverse=True):
        ri, rj = find(i), find(j)
        if ri == rj or provs[ri] & provs[rj]:
            continue
        parent[rj] = ri
        provs[ri] |= provs[rj]

    groups = {}
    for i in range(len(listings)):
        groups.setdefault(find(i), []).append(listings[i])
    stats["venues"] = len(groups)
    stats["multi_provider_venues"] = sum(1 for g in groups.values() if len(g) > 1)
    return list(groups.values()), stats
