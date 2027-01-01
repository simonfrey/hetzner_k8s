#!/usr/bin/env python3
"""Prepare enrichment batches for Sonnet subagents (noirdoc-free path).

Scans the structured doc sidecars, selects those with no enrich-cache entry yet
(keyed by body sha256, same key enrich.py uses), and writes fixed-size batch
files a subagent can process. Each batch entry carries the cache key (hash) and
a truncated body; the subagent writes knowledge/build/.cache/enrich/<hash>.json
with {summary, attack_vectors, defense, keywords}. enrich.py --cache-only then
applies them (and verifies every returned command appears verbatim in the body).

    python3 -I scripts/knowledge-build/subagent_prep.py [--batch-bytes 180000]
                                                        [--body-chars 6000]
                                                        [--out <dir>]
"""
from __future__ import annotations
import argparse, glob, hashlib, json, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from common import BUILD, SOURCE_NAMES

DOCS_CACHE = os.path.join(BUILD, ".cache", "docs")
ENRICH_CACHE = os.path.join(BUILD, ".cache", "enrich")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--batch-bytes", type=int, default=180_000, help="approx body chars per batch")
    ap.add_argument("--body-chars", type=int, default=6000, help="max body chars per doc")
    ap.add_argument("--out", default=os.path.join(BUILD, ".cache", "batches"))
    args = ap.parse_args()
    os.makedirs(args.out, exist_ok=True)
    for old in glob.glob(os.path.join(args.out, "batch_*.json")):
        os.remove(old)

    pending = []
    for jp in sorted(glob.glob(os.path.join(DOCS_CACHE, "*.json"))):
        with open(jp, encoding="utf-8") as fh:
            d = json.load(fh)
        body = d.get("body_md", "")
        h = hashlib.sha256(body.encode("utf-8")).hexdigest()
        if os.path.exists(os.path.join(ENRICH_CACHE, h + ".json")):
            continue  # already enriched (by noirdoc or an earlier subagent run)
        pending.append({
            "name": os.path.basename(jp)[:-5],
            "hash": h,
            "source": SOURCE_NAMES.get(d.get("source"), d.get("source")),
            "title": d.get("title", ""),
            "body": body[: args.body_chars],
        })

    batches, cur, cur_bytes = [], [], 0
    for item in pending:
        b = len(item["body"])
        if cur and cur_bytes + b > args.batch_bytes:
            batches.append(cur); cur, cur_bytes = [], 0
        cur.append(item); cur_bytes += b
    if cur:
        batches.append(cur)

    for i, batch in enumerate(batches):
        with open(os.path.join(args.out, f"batch_{i:03d}.json"), "w", encoding="utf-8") as fh:
            json.dump(batch, fh, ensure_ascii=False)

    print(f"pending docs: {len(pending)}")
    print(f"batches: {len(batches)} -> {args.out}")
    if batches:
        print(f"batch sizes (docs): min {min(len(b) for b in batches)}, "
              f"max {max(len(b) for b in batches)}")


if __name__ == "__main__":
    main()
