#!/usr/bin/env python3
"""Build RAG-ready Markdown from knowledge/raw/ into knowledge/build/.

Usage (run from anywhere; reads untrusted data, so use -I):
    python3 -I scripts/knowledge-build/convert.py [--only htb,payloads,...]
                                                  [--limit N] [--sigma]

Writes for each source item:
    knowledge/build/<source>/<topic-slug>.md    rendered document
    knowledge/build/.cache/docs/<slug>.json     structured Doc (for enrich.py)
and knowledge/build/MANIFEST.tsv.

The LLM summary pass is separate (enrich.py); run it after this. Without it,
every doc still has a rule-based summary and auto-extracted metadata.
"""
from __future__ import annotations

import argparse
import dataclasses
import glob
import json
import os
import sys
import traceback

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import common
from common import BUILD, RAW, Doc, render, safe_under

import gtfobins
import htb_mhtml
import htb_pdf
import lolbas
import markdown_src

DOCS_CACHE = os.path.join(BUILD, ".cache", "docs")
ENRICH_CACHE = os.path.join(BUILD, ".cache", "enrich")

ALL_SOURCES = ["htb", "payloads", "wstg", "cheatsheets", "atomic", "gtfobins", "lolbas"]


def _ensure_dirs():
    for d in (BUILD, DOCS_CACHE, ENRICH_CACHE):
        os.makedirs(d, exist_ok=True)


def dump(doc: Doc, used_names: set[str]) -> str:
    """Write doc.json + doc.md; return the served filename (collision-safe)."""
    name = doc.filename()
    stem, ext = os.path.splitext(name)
    i = 2
    while name in used_names:
        name = f"{stem}-{i}{ext}"
        i += 1
    used_names.add(name)

    src_dir = os.path.join(BUILD, doc.source)
    os.makedirs(src_dir, exist_ok=True)
    md_path = safe_under(BUILD, os.path.join(src_dir, name))
    with open(md_path, "w", encoding="utf-8") as fh:
        fh.write(render(doc))
    with open(os.path.join(DOCS_CACHE, name + ".json"), "w", encoding="utf-8") as fh:
        json.dump(dataclasses.asdict(doc), fh, ensure_ascii=False)
    return name


# --- per-source walkers (yield Doc) ----------------------------------------

def walk_htb():
    base = os.path.join(RAW, "htb")
    for path in sorted(glob.glob(os.path.join(base, "modules", "*", "*.mhtml"))):
        module = os.path.basename(os.path.dirname(path))
        section = os.path.splitext(os.path.basename(path))[0]
        try:
            d = htb_mhtml.convert(path, module, section)
            if d:
                yield d
        except Exception:
            print(f"  ! htb page failed: {path}\n{traceback.format_exc()}", file=sys.stderr)
    # module cheat-sheet PDFs (inside modules/) and course materials/
    for path in sorted(glob.glob(os.path.join(base, "modules", "*", "*.pdf"))):
        module = os.path.basename(os.path.dirname(path))
        try:
            d = htb_pdf.convert(path, module)
            if d:
                yield d
        except Exception:
            print(f"  ! htb pdf failed: {path}", file=sys.stderr)
    for path in sorted(glob.glob(os.path.join(base, "materials", "*.pdf"))):
        name = os.path.splitext(os.path.basename(path))[0]
        name = name.replace("_", " ").replace(".pdf", "").strip()
        try:
            d = htb_pdf.convert(path, name)
            if d:
                yield d
        except Exception:
            print(f"  ! htb material failed: {path}", file=sys.stderr)


def walk_gtfobins():
    for path in sorted(glob.glob(os.path.join(RAW, "gtfobins", "_gtfobins", "*"))):
        if os.path.isfile(path):
            d = gtfobins.convert(path)
            if d:
                yield d


def walk_lolbas():
    for path in sorted(glob.glob(os.path.join(RAW, "lolbas", "yml", "**", "*.yml"), recursive=True)):
        d = lolbas.convert(path)
        if d:
            yield d


def _walk_md(source: str, root: str, pattern: str, skip=()):
    for path in sorted(glob.glob(os.path.join(root, pattern), recursive=True)):
        base = os.path.basename(path)
        if base in skip:
            continue
        rel = os.path.relpath(path, root)
        d = markdown_src.convert(path, source, rel)
        if d:
            yield d


def walk_payloads():
    yield from _walk_md("payloads", os.path.join(RAW, "payloads"), "**/*.md",
                        skip=("CONTRIBUTING.md", "DISCLAIMER.md"))


def walk_wstg():
    yield from _walk_md("wstg", os.path.join(RAW, "wstg", "document"), "**/*.md")


def walk_cheatsheets():
    yield from _walk_md("cheatsheets", os.path.join(RAW, "cheatsheets", "cheatsheets"), "*.md")


def walk_atomic():
    root = os.path.join(RAW, "atomic", "atomics")
    for path in sorted(glob.glob(os.path.join(root, "T*", "T*.md"))):
        rel = os.path.relpath(path, root)
        d = markdown_src.convert(path, "atomic", rel)
        if d:
            yield d


WALKERS = {
    "htb": walk_htb, "gtfobins": walk_gtfobins, "lolbas": walk_lolbas,
    "payloads": walk_payloads, "wstg": walk_wstg, "cheatsheets": walk_cheatsheets,
    "atomic": walk_atomic,
}


def rebuild_manifest() -> int:
    """(Re)write MANIFEST.tsv from the structured json sidecars + rendered md."""
    import glob as _glob
    rows = [("path", "source", "title", "tools", "attack_ids", "platforms", "bytes", "summarised")]
    n = 0
    for jp in sorted(_glob.glob(os.path.join(DOCS_CACHE, "*.json"))):
        with open(jp, encoding="utf-8") as fh:
            d = json.load(fh)
        name = os.path.basename(jp)[:-5]
        md_path = os.path.join(BUILD, d["source"], name)
        size = os.path.getsize(md_path) if os.path.exists(md_path) else 0
        ids = d.get("ids") or {}
        rows.append((
            f"{d['source']}/{name}", d["source"], d.get("title", ""),
            ",".join((d.get("tools") or [])[:8]),
            ",".join((ids.get("attack") or []) + (ids.get("cve") or [])),
            ",".join(d.get("platforms") or []), str(size),
            "yes" if d.get("summarised") else "no",
        ))
        n += 1
    with open(os.path.join(BUILD, "MANIFEST.tsv"), "w", encoding="utf-8") as fh:
        for row in rows:
            fh.write("\t".join(c.replace("\t", " ").replace("\n", " ") for c in row) + "\n")
    return n


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--only", help="comma list of sources")
    ap.add_argument("--limit", type=int, default=0, help="cap docs per source (testing)")
    ap.add_argument("--clean", action="store_true", help="remove build/<source> first")
    args = ap.parse_args()

    sources = args.only.split(",") if args.only else ALL_SOURCES
    _ensure_dirs()

    if args.clean:
        import shutil
        for src in sources:
            d = os.path.join(BUILD, src)
            if os.path.isdir(d):
                shutil.rmtree(d)
            for jp in glob.glob(os.path.join(DOCS_CACHE, f"{common.slugify(src)}__*.json")):
                os.remove(jp)
        print(f"cleaned build dirs + sidecars for: {', '.join(sources)} (enrich cache kept)")

    used: set[str] = set()
    totals = {}
    for src in sources:
        walker = WALKERS.get(src)
        if not walker:
            print(f"unknown source: {src}", file=sys.stderr)
            continue
        n = 0
        for doc in walker():
            dump(doc, used)
            n += 1
            if args.limit and n >= args.limit:
                break
        totals[src] = n
        print(f"{src}: {n} docs")

    rebuild_manifest()
    print(f"total: {sum(totals.values())} docs -> {BUILD}")


if __name__ == "__main__":
    main()
