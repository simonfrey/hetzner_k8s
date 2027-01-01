"""Clean upstream Markdown (payloads, wstg, cheatsheets, atomic) into the template.

These already contain commands and (wstg/cheatsheets) defensive guidance, so we
mostly normalise: flatten images to alt text, make relative links absolute,
demote the top H1 (the template supplies the title), and keep code fences.
"""
from __future__ import annotations

import os
import re

from common import Doc, scrub_base64, slugify

IMG_RE = re.compile(r"!\[([^\]]*)\]\([^)]*\)")
LINK_RE = re.compile(r"(?<!\!)\[([^\]]+)\]\((?!https?://|#)([^)]+)\)")
H1_RE = re.compile(r"^#\s+(.+?)\s*$", re.M)
FRONTMATTER = re.compile(r"\A---\n.*?\n---\n", re.S)

CFG = {
    "payloads": dict(repo="swisskyrepo/PayloadsAllTheThings", licence="MIT",
                     base="https://github.com/swisskyrepo/PayloadsAllTheThings/blob/master/"),
    "wstg": dict(repo="OWASP/wstg", licence="CC-BY-SA-4.0",
                 base="https://github.com/OWASP/wstg/blob/master/"),
    "cheatsheets": dict(repo="OWASP/CheatSheetSeries", licence="CC-BY-SA-4.0",
                        base="https://github.com/OWASP/CheatSheetSeries/blob/master/"),
    "atomic": dict(repo="redcanaryco/atomic-red-team", licence="MIT",
                   base="https://github.com/redcanaryco/atomic-red-team/blob/master/"),
}
TOPIC = {
    "payloads": "Exploitation techniques (PayloadsAllTheThings)",
    "wstg": "Web application security testing (OWASP WSTG)",
    "cheatsheets": "Secure design & defense (OWASP Cheat Sheets)",
    "atomic": "Adversary emulation tests (Atomic Red Team)",
}
# These sources are defensive by nature; flag so convert can skip the attack-only framing.
DEFENSIVE = {"cheatsheets"}


def _first_para(md: str) -> str:
    for block in re.split(r"\n\s*\n", md):
        b = block.strip()
        if b and not b.startswith(("#", "|", "```", "-", "*", ">")):
            if re.fullmatch(r"\[[^\]]+\]\([^)]+\)", b):  # a lone link line
                continue
            return re.sub(r"\s+", " ", b)[:600]
    return ""


def convert(path: str, source: str, rel: str) -> Doc | None:
    cfg = CFG[source]
    raw = open(path, encoding="utf-8", errors="replace").read()
    raw = FRONTMATTER.sub("", raw)
    # NOTE: do not strip <!-- --> comments: in this corpus they are often the
    # payload/secret being discussed, and an unclosed <!-- in prose would eat
    # real content (incl. code fences).
    raw = scrub_base64(raw)
    # upstream sometimes writes inline code as a single ```...``` line -> make it `...`
    raw = re.sub(r"(?m)^```(\S[^`\n]*?)```\s*$", lambda mo: f"`{mo.group(1)}`", raw)

    m = H1_RE.search(raw)
    title = m.group(1).strip() if m else os.path.splitext(os.path.basename(path))[0]
    title = re.sub(r"`", "", title)

    body = raw
    if m:
        # drop the first H1 only (keep deeper headers)
        body = body[:m.start()] + body[m.end():]
    body = IMG_RE.sub(lambda mo: (f"*(image: {mo.group(1)})*" if mo.group(1) else ""), body)
    body = LINK_RE.sub(lambda mo: f"[{mo.group(1)}]({cfg['base']}{os.path.dirname(rel)}/{mo.group(2)})", body)
    body = re.sub(r"\n{3,}", "\n\n", body).strip()
    if len(body) < 40:
        return None

    # name parts: directory + file stem (keeps topic prefix meaningful)
    stem = os.path.splitext(os.path.basename(rel))[0]
    parent = os.path.basename(os.path.dirname(rel))
    parts = [parent, stem] if parent and parent not in (".", source) else [stem]

    doc = Doc(
        source=source,
        title=title,
        body_md=body,
        url=cfg["base"] + rel,
        licence=cfg["licence"],
        topic=TOPIC[source],
        name_parts=parts,
    )
    doc.auto_extract()
    # rule-based fallback summary (LLM may overwrite later)
    doc.summary = _first_para(body)
    # drop pure table-of-contents / link-list pages (no prose, no commands)
    if not doc.summary and "```" not in body:
        return None
    if source in DEFENSIVE:
        doc.defense = doc.defense or ["This is an OWASP defensive guide; apply the controls above."]
    return doc
