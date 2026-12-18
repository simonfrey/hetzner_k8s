"""Ask an LLM (noirdoc, OpenAI-compatible) whether two listings are the same venue."""
import json
import logging
import os
import re
from concurrent.futures import ThreadPoolExecutor, as_completed

from .util import http

log = logging.getLogger("gympass.llm")
BASE = os.environ.get("NOIRDOC_BASE_URL", "https://api.noirdoc.de/v1")
MODEL = os.environ.get("NOIRDOC_MODEL", "qwen/qwen3.8-27b-no-thinking")
BATCH = 20
WORKERS = int(os.environ.get("NOIRDOC_WORKERS", "4"))

PROMPT = """You match fitness venues listed on different fitness membership platforms
(Urban Sports Club, EGYM Wellpass, Wellhub, Epassi). For each numbered pair decide
whether both listings are the SAME physical venue (same studio/gym/pool at the same
place, possibly with a differently written name, a chain name plus location, or an
added class name). Different businesses in the same building, or different branches
of a chain, are NOT the same.

Answer only with JSON: {"results": [{"i": <number>, "same": true|false}, ...]}

Pairs:
"""


def enabled():
    return bool(os.environ.get("NOIRDOC_API_KEY"))


def _describe(v):
    parts = [f'"{v["name"]}"', f'on {v["provider"]}']
    if v.get("addr"):
        parts.append(f'address: {v["addr"]}')
    if v.get("cats"):
        parts.append("categories: " + ",".join(v["cats"]))
    return ", ".join(parts)


def _ask(chunk, key):
    """One request for up to BATCH pairs. Returns {index_in_chunk: bool}."""
    lines = [f"{i}. A: {_describe(a)} | B: {_describe(b)} | distance: {d:.0f} m"
             for i, (a, b, d) in enumerate(chunk)]
    body = {
        "model": MODEL,
        "temperature": 0,
        "response_format": {"type": "json_object"},
        "messages": [{"role": "user", "content": PROMPT + "\n".join(lines)}],
    }
    res = http(f"{BASE}/chat/completions", data=body, headers={"Authorization": f"Bearer {key}"}, timeout=180)
    text = res["choices"][0]["message"]["content"]
    text = re.sub(r"^```(?:json)?|```$", "", text.strip()).strip()
    out = {}
    for r in json.loads(text).get("results", []):
        if not isinstance(r, dict) or not isinstance(r.get("same"), bool):
            continue
        i = int(r.get("i", -1))
        if 0 <= i < len(chunk):
            out[i] = r["same"]
    return out


def decide(pairs):
    """pairs: list of (a, b, distance_m). Returns a list of bools (None if unknown)."""
    out = [None] * len(pairs)
    key = os.environ["NOIRDOC_API_KEY"]
    starts = list(range(0, len(pairs), BATCH))
    done = 0
    with ThreadPoolExecutor(max_workers=WORKERS) as pool:
        futures = {pool.submit(_ask, pairs[s:s + BATCH], key): s for s in starts}
        for fut in as_completed(futures):
            s = futures[fut]
            try:
                for i, same in fut.result().items():
                    out[s + i] = same
            except Exception as e:  # noqa: BLE001 - one bad batch must not stop the run
                log.warning("llm batch at %d failed: %s", s, e)
            done += 1
            if done % 25 == 0 or done == len(starts):
                log.info("llm: %d/%d batches", done, len(starts))
    return out
