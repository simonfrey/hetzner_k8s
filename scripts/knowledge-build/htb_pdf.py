"""HTB module cheat-sheet PDFs -> Markdown.

These PDFs are dense two-column `Command | Description` references. Reflowing
wrapped cells into a GFM table fabricates wrong pairings (a wrapped command tail
lands in its own row), so we instead preserve pdftotext's `-layout` output
verbatim in a fenced block — every command is kept exactly and column alignment
is readable — and derive a best-effort attack-vector bullet list alongside.
"""
from __future__ import annotations

import os
import re
import subprocess

from common import Doc


def _pdftext(path: str) -> str:
    try:
        return subprocess.run(["pdftotext", "-layout", path, "-"],
                              capture_output=True, text=True, timeout=60).stdout
    except Exception:
        return ""


def _clean(text: str) -> tuple[str, list[str]]:
    lines, vectors = [], []
    for line in text.splitlines():
        s = line.rstrip()
        if not s.strip():
            if lines and lines[-1] != "":
                lines.append("")
            continue
        if re.match(r"\s*-{3,}\s*$", s) or re.match(r"\s*CHEAT ?SHEET\s*$", s, re.I):
            continue
        lines.append(s)
        m = re.match(r"\s*(\S.*?\S)\s{2,}(\S.*)$", s)
        if m and m.group(1) not in ("Command",):
            vectors.append(f"`{m.group(1).strip()}` — {m.group(2).strip()}")
    body = "\n".join(lines).strip()
    return body, vectors


def convert(path: str, module: str) -> Doc | None:
    text = _pdftext(path)
    body, vectors = _clean(text)
    if len(body) < 60:
        return None
    title = f"{module}: Cheat Sheet" if module else os.path.splitext(os.path.basename(path))[0]
    doc = Doc(
        source="htb",
        title=title,
        body_md="## Cheat sheet (command reference)\n\n```text\n" + body + "\n```",
        url="",
        licence="Hack The Box, used with permission — do not redistribute",
        topic=module or "HTB cheat sheet",
        name_parts=[module or os.path.splitext(os.path.basename(path))[0], "cheat-sheet"],
        attack_vectors=vectors[:40],
        keywords=["cheat sheet", "commands", module] if module else ["cheat sheet"],
    )
    doc.auto_extract()
    doc.summary = f"Command reference (cheat sheet) for the HTB {module} module." if module else ""
    return doc
