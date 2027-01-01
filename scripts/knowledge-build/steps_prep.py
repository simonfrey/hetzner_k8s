#!/usr/bin/env python3
"""Prepare ATTACK-PATH batches for Sonnet subagents (additive to enrichment).

Like subagent_prep.py, but it packs only the multi-step sources (htb, wstg,
payloads) that do not yet have an attack-path cache entry, keyed by body sha256.
A subagent writes knowledge/build/.cache/steps/<hash>.json with
{"attack_steps": [...]}; enrich.py --cache-only then merges it (verifying every
backticked command appears verbatim in the body) and re-renders the .md.

    python3 -I scripts/knowledge-build/steps_prep.py [--batch-bytes 150000]
                                                     [--body-chars 6000]
                                                     [--sources htb,wstg,payloads]
"""
from __future__ import annotations
import argparse, glob, hashlib, json, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from common import BUILD, SOURCE_NAMES

DOCS_CACHE = os.path.join(BUILD, ".cache", "docs")
STEPS_CACHE = os.path.join(BUILD, ".cache", "steps")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--batch-bytes", type=int, default=150_000)
    ap.add_argument("--body-chars", type=int, default=6000)
    ap.add_argument("--sources", default="htb,wstg,payloads",
                    help="comma list of source codes to include")
    ap.add_argument("--out", default=os.path.join(BUILD, ".cache", "step-batches"))
    args = ap.parse_args()
    want = {s.strip() for s in args.sources.split(",") if s.strip()}
    os.makedirs(args.out, exist_ok=True)
    os.makedirs(STEPS_CACHE, exist_ok=True)
    for old in glob.glob(os.path.join(args.out, "batch_*.json")):
        os.remove(old)

    pending = []
    for jp in sorted(glob.glob(os.path.join(DOCS_CACHE, "*.json"))):
        with open(jp, encoding="utf-8") as fh:
            d = json.load(fh)
        if d.get("source") not in want:
            continue
        body = d.get("body_md", "")
        h = hashlib.sha256(body.encode("utf-8")).hexdigest()
        if os.path.exists(os.path.join(STEPS_CACHE, h + ".json")):
            continue  # already has an attack path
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

    print(f"sources: {sorted(want)}")
    print(f"pending docs: {len(pending)}")
    print(f"batches: {len(batches)} -> {args.out}")
    if batches:
        print(f"batch sizes (docs): min {min(len(b) for b in batches)}, "
              f"max {max(len(b) for b in batches)}")


if __name__ == "__main__":
    main()
