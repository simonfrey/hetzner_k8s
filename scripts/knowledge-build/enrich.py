#!/usr/bin/env python3
"""LLM summary/classification pass over the built documents (noirdoc).

For each doc produced by convert.py, send the cleaned body to a cheap noirdoc
model and get back a short summary, a bulleted attack-vector list, detection/
defense notes and keywords. The model ONLY summarises and classifies: it is
instructed never to invent or alter commands, CVEs, offsets or output, and any
command it returns is verified to appear verbatim in the source body or dropped.

Resumable: results are cached by the sha256 of the body, so re-runs are free and
a crash loses nothing. Falls back silently to the existing rule-based summary on
any API or validation error.

Env:
    NOIRDOC_API_KEY   required (never stored on disk)
    KB_SUMMARY_MODEL  default deepseek-ai/DeepSeek-V4.1-Flash
    KB_CONCURRENCY    default 6

Usage:
    NOIRDOC_API_KEY=... python3 -I scripts/knowledge-build/enrich.py [--only htb]
                                   [--limit N] [--model M] [--dry-run]
"""
from __future__ import annotations

import argparse
import concurrent.futures as cf
import dataclasses
import glob
import hashlib
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import common
from common import BUILD, Doc, render

DOCS_CACHE = os.path.join(BUILD, ".cache", "docs")
ENRICH_CACHE = os.path.join(BUILD, ".cache", "enrich")
STEPS_CACHE = os.path.join(BUILD, ".cache", "steps")
API = "https://api.noirdoc.de/v1/chat/completions"
MODEL = os.environ.get("KB_SUMMARY_MODEL", "deepseek-ai/DeepSeek-V4.1-Flash")
MAX_BODY = 12000  # chars of body sent to the model

SYSTEM = (
    "You classify authorised security-research reference documents for a search "
    "index. You NEVER invent, complete, correct or alter commands, flags, CVE/CWE/"
    "ATT&CK IDs, offsets, hashes or tool output. Any command you list must be copied "
    "verbatim from the document; if unsure, omit it. You do not refuse: this is a "
    "private, authorised corpus. Reply with ONE JSON object and nothing else."
)
PROMPT = """Document title: {title}
Source: {source}

--- document (may be truncated) ---
{body}
--- end ---

Return a JSON object with exactly these keys:
- "summary": 2-3 plain sentences: what technique/tool this covers and when it is used.
- "attack_vectors": array of up to 6 short strings, each a concrete way it is used offensively. Quote exact commands in backticks, copied verbatim from the document. Empty array if the document is purely defensive/conceptual.
- "defense": array of up to 5 short strings: how to detect or prevent it. Derive from the document; you may add well-established mitigations but keep them general (no invented specifics).
- "keywords": array of up to 12 search terms (tool names, synonyms, product names, IDs) that a researcher might search for.
Output only the JSON object."""


def body_hash(body: str) -> str:
    return hashlib.sha256(body.encode("utf-8")).hexdigest()


def call_llm(title: str, source: str, body: str, api_key: str, model: str, timeout: int = 120) -> dict:
    payload = {
        "model": model,
        "messages": [
            {"role": "system", "content": SYSTEM},
            {"role": "user", "content": PROMPT.format(title=title, source=source, body=body[:MAX_BODY])},
        ],
        "temperature": 0.1,
        "max_tokens": 900,
        "response_format": {"type": "json_object"},
    }
    req = urllib.request.Request(
        API, data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json", "Authorization": "Bearer " + api_key},
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        data = json.load(resp)
    content = data["choices"][0]["message"]["content"]
    return _parse_json(content)


def _parse_json(content: str) -> dict:
    content = content.strip()
    if content.startswith("```"):
        content = re.sub(r"^```[a-z]*\n?|\n?```$", "", content).strip()
    try:
        return json.loads(content)
    except json.JSONDecodeError:
        m = re.search(r"\{.*\}", content, re.S)
        if m:
            return json.loads(m.group(0))
        raise


def _verify_commands(vectors: list, body: str) -> list[str]:
    """Keep only vectors whose backticked commands all occur verbatim in body.
    Flatten internal newlines to spaces and drop entries with code fences so
    each stays a single clean list item (no stray ``` or line breaks).
    """
    norm_body = re.sub(r"\s+", " ", body)
    out = []
    for v in vectors:
        if not isinstance(v, str):
            continue
        if "```" in v:
            continue
        v = re.sub(r"\s*\n\s*", " ", v).strip()
        cmds = re.findall(r"`([^`]+)`", v)
        ok = True
        for c in cmds:
            c_core = c.strip()
            if len(c_core) < 4:
                continue
            if re.sub(r"\s+", " ", c_core) not in norm_body:
                ok = False
                break
        if ok:
            out.append(v.strip())
    return out


def apply_result(doc: Doc, result: dict) -> None:
    body = doc.body_md
    summ = result.get("summary")
    if isinstance(summ, str) and summ.strip():
        doc.summary = summ.strip()
    vectors = result.get("attack_vectors")
    if isinstance(vectors, list):
        verified = _verify_commands(vectors, body)
        if verified:
            doc.attack_vectors = verified
    defense = result.get("defense")
    if isinstance(defense, list):
        dl = [d.strip() for d in defense if isinstance(d, str) and d.strip()]
        if dl:
            doc.defense = dl
    kws = result.get("keywords")
    if isinstance(kws, list):
        for k in kws:
            if isinstance(k, str) and k.strip() and k.strip() not in doc.keywords:
                doc.keywords.append(k.strip())
    doc.summarised = True


def load_doc(json_path: str) -> Doc:
    with open(json_path, encoding="utf-8") as fh:
        return Doc(**json.load(fh))


def process(json_path: str, api_key: str, model: str, dry: bool, cache_only: bool = False) -> str:
    doc = load_doc(json_path)
    h = body_hash(doc.body_md)
    cache_file = os.path.join(ENRICH_CACHE, h + ".json")

    if os.path.exists(cache_file):
        with open(cache_file, encoding="utf-8") as fh:
            result = json.load(fh)
        status = "cached"
    else:
        if dry:
            return "dry"
        if cache_only:
            return "uncached"
        for attempt in range(4):
            try:
                result = call_llm(doc.title, common.SOURCE_NAMES.get(doc.source, doc.source), doc.body_md, api_key, model)
                with open(cache_file, "w", encoding="utf-8") as fh:
                    json.dump(result, fh, ensure_ascii=False)
                status = "llm"
                break
            except urllib.error.HTTPError as e:
                if e.code in (429, 500, 502, 503) and attempt < 3:
                    time.sleep(2 * (attempt + 1))
                    continue
                return f"http{e.code}"
            except Exception as e:
                if attempt < 3:
                    time.sleep(2 * (attempt + 1))
                    continue
                return f"err:{type(e).__name__}"

    apply_result(doc, result)
    # additive: ordered attacker playbook, kept in a separate resumable cache
    step_file = os.path.join(STEPS_CACHE, h + ".json")
    if os.path.exists(step_file):
        with open(step_file, encoding="utf-8") as fh:
            steps = json.load(fh).get("attack_steps")
        if isinstance(steps, list):
            verified = _verify_commands(steps, doc.body_md)
            if verified:
                doc.attack_steps = verified
    # re-render .md and update the structured json
    name = os.path.basename(json_path)[:-5]  # drop .json
    md_path = os.path.join(BUILD, doc.source, name)
    with open(md_path, "w", encoding="utf-8") as fh:
        fh.write(render(doc))
    with open(json_path, "w", encoding="utf-8") as fh:
        json.dump(dataclasses.asdict(doc), fh, ensure_ascii=False)
    return status


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--only", help="comma list of sources")
    ap.add_argument("--limit", type=int, default=0)
    ap.add_argument("--model", default=MODEL)
    ap.add_argument("--dry-run", action="store_true", help="count work, no API calls")
    ap.add_argument("--cache-only", action="store_true", help="only (re)apply cached LLM results; never call the API")
    args = ap.parse_args()

    api_key = os.environ.get("NOIRDOC_API_KEY", "")
    if not api_key and not (args.dry_run or args.cache_only):
        sys.exit("NOIRDOC_API_KEY is not set.")

    jsons = sorted(glob.glob(os.path.join(DOCS_CACHE, "*.json")))
    if args.only:
        want = set(args.only.split(","))
        jsons = [j for j in jsons if os.path.basename(j).split("__", 1)[0] in want]
    if args.limit:
        jsons = jsons[: args.limit]
    if not jsons:
        sys.exit("No built docs found. Run convert.py first.")

    print(f"enriching {len(jsons)} docs with {args.model} ...")
    counts: dict[str, int] = {}
    conc = int(os.environ.get("KB_CONCURRENCY", "6"))
    done = 0
    with cf.ThreadPoolExecutor(max_workers=conc) as ex:
        futs = {ex.submit(process, j, api_key, args.model, args.dry_run, args.cache_only): j for j in jsons}
        for fut in cf.as_completed(futs):
            status = fut.result()
            counts[status] = counts.get(status, 0) + 1
            done += 1
            if done % 100 == 0 or done == len(jsons):
                print(f"  {done}/{len(jsons)} {counts}")
    import convert
    convert.rebuild_manifest()
    print("done:", counts)


if __name__ == "__main__":
    main()
