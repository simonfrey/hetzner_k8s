# knowledge-build

Turns the raw security corpora downloaded by
[`scripts/knowledge-sources.sh`](../knowledge-sources.sh) into clean, uniform,
**RAG-ready Markdown** for the Open WebUI "Security Knowledge" collection.

Raw sources live in `knowledge/raw/` and the built documents in
`knowledge/build/` — both are gitignored (the upstream text must not be
republished). Only this pipeline code is committed.

## What it produces

One Markdown document per source item, all following the same template so
retrieval is predictable:

```markdown
# <Title>

**Source:** <name> · <upstream URL> · <licence>
**Topic:** … **Platforms:** … **Privileges:** …
**Tools:** nmap, impacket, …
**IDs:** T1558.003 CVE-… CWE-…

## Summary
2–3 sentences.

## Attack vectors
- concrete, how it is used offensively (verbatim commands in backticks)

## <original content, with commands in fenced code blocks>

## Detection & Defense
- how to detect / prevent it

## Keywords
tool names, synonyms, IDs
```

Design notes:

- Open WebUI (v0.13.0) re-chunks on upload with a **Markdown-header splitter**
  then a 1000-char recursive split, so documents use a clean `#`/`##`/`###`
  hierarchy and keep the metadata + summary block small (it should land in the
  first chunk).
- Hybrid search runs BM25 with **enriched texts off**, so only chunk *text* is
  keyword-indexed — tool names, CVE/CWE/ATT&CK IDs and commands are therefore
  written as literal text in the body, not hidden in metadata.
- Commands are preserved **verbatim**. The LLM pass never rewrites them.

## Sources handled

| source | raw format | converter |
|--------|-----------|-----------|
| `htb` | saved `.mhtml` Academy pages + cheat-sheet PDFs | `htb_mhtml.py`, `htb_pdf.py` |
| `payloads` | Markdown | `markdown_src.py` |
| `wstg` | Markdown | `markdown_src.py` |
| `cheatsheets` | Markdown | `markdown_src.py` |
| `atomic` | Markdown (`T*.md`) | `markdown_src.py` |
| `gtfobins` | YAML | `gtfobins.py` |
| `lolbas` | YAML | `lolbas.py` |

Sigma rules and the MITRE ATT&CK/CWE/CAPEC records are intentionally **not**
converted: they are served live by the `sec-lookup` tool, and ~190k records
would drown the guides in search.

## Usage

```sh
# 1. download the raw sources (writes knowledge/raw/)
scripts/knowledge-sources.sh

# 2. convert everything to knowledge/build/  (offline, deterministic)
python3 -I scripts/knowledge-build/convert.py --clean

# 3. add LLM summaries / attack-vector & defense bullets (optional, costs money)
export NOIRDOC_API_KEY=...            # never stored on disk
python3 -I scripts/knowledge-build/enrich.py

# subset / testing
python3 -I scripts/knowledge-build/convert.py --only htb,gtfobins --limit 20
python3 -I scripts/knowledge-build/enrich.py  --only gtfobins --dry-run
```

`-I` is used because the scripts read untrusted downloaded data.

### The LLM pass (`enrich.py`)

- Model: `deepseek-ai/DeepSeek-V4.1-Flash` (cheap). Override with
  `KB_SUMMARY_MODEL`. Concurrency via `KB_CONCURRENCY` (default 6).
- The model **only summarises and classifies**. It is told never to invent or
  alter commands, CVE/CWE/ATT&CK IDs, offsets or output; every command it
  returns is checked to appear verbatim in the source and dropped otherwise.
- **Resumable**: results are cached by the sha256 of each document body under
  `knowledge/build/.cache/enrich/`. Re-runs are free; a crash loses nothing.
  The cache survives `convert.py --clean` (which only clears built docs).
- On any API or parse error it falls back to the rule-based summary, so a
  document is always valid even without the LLM pass.

## Output layout

```
knowledge/build/
  <source>/<topic-slug>.md          rendered documents (upload these)
  MANIFEST.tsv                      path, source, title, tools, ids, platforms, bytes, summarised
  .cache/docs/<name>.json           structured form (re-rendered by enrich.py)
  .cache/enrich/<sha256>.json       cached LLM results (resumable)
```

## Uploading to Open WebUI

Preparation only; uploading to the live collection is manual. See
[`scripts/knowledge-upload.sh`](../knowledge-upload.sh) for an optional helper.
