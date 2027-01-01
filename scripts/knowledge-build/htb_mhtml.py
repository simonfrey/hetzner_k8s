"""Convert saved Hack The Box Academy pages (.mhtml) to clean Markdown.

HTB pages are MHTML archives of the logged-in Academy UI: the useful content is
one `.training-module` div surrounded by nav chrome, a VPN/target panel and
answer-submission forms. We keep only the module div, drop the chrome, turn
`pre.language-X` blocks into fenced code, tables into GFM, and scrub the saved
account's shell-prompt username.

Module-overview pages (no `.training-module`) become a short index doc listing
the module's sections.
"""
from __future__ import annotations

import email
import email.policy
import re

from bs4 import BeautifulSoup, NavigableString, Tag

from common import Doc, scrub_base64

USERNAME = "Iamtryingtothinkofagoodusername"

# Tags that are pure UI chrome inside the content area.
DROP_TAGS = {"script", "style", "svg", "button", "input", "select", "option",
             "label", "nav", "form", "noscript", "img", "iframe", "template"}
# Class fragments that mark answer forms / VPN / target / latency chrome.
DROP_CLASS_RE = re.compile(
    r"(question|answer|submit-button|target-|latency|cheatSheet|vpn|module-button|"
    r"spawn|terminate|pwnbox|multiselect|card-footer|streak|fa-)", re.I)

LANG_RE = re.compile(r"language-([\w-]+)")
LANG_MAP = {
    "shell-session": "console", "powershell-session": "powershell",
    "cmd-session": "bat", "shell": "bash", "js": "javascript",
    "prompt": "text", "txt": "text",
}


def _load_html(path: str) -> tuple[str, str | None]:
    with open(path, "rb") as fh:
        msg = email.message_from_binary_file(fh, policy=email.policy.default)
    url = msg.get("Snapshot-Content-Location")
    for part in msg.walk():
        if part.get_content_type() == "text/html":
            return part.get_payload(decode=True).decode("utf-8", "replace"), url
    return "", url


def _scrub(text: str) -> str:
    text = text.replace(USERNAME, "student")
    # collapse the runs of whitespace the UI leaves behind
    return text


def _lang(cls: list[str]) -> str:
    for c in cls:
        m = LANG_RE.match(c)
        if m:
            raw = m.group(1)
            return LANG_MAP.get(raw, raw)
    return ""


def _code_text(pre: Tag) -> str:
    # HTB wraps output/commands in <span> highlight tokens; text content is exact.
    txt = pre.get_text()
    txt = txt.replace("\u00a0", " ")
    return txt.rstrip("\n")


def _table_md(table: Tag) -> str:
    rows = []
    for tr in table.find_all("tr"):
        cells = tr.find_all(["th", "td"])
        if not cells:
            continue
        rows.append([re.sub(r"\s+", " ", c.get_text(" ", strip=True)) for c in cells])
    if not rows:
        return ""
    ncol = max(len(r) for r in rows)
    rows = [r + [""] * (ncol - len(r)) for r in rows]
    out = ["| " + " | ".join(rows[0]) + " |", "| " + " | ".join(["---"] * ncol) + " |"]
    for r in rows[1:]:
        out.append("| " + " | ".join(c.replace("|", "\\|") for c in r) + " |")
    return "\n".join(out)


def _inline(node) -> str:
    """Render inline content (text, <code>, <a>, <strong>, <em>) to Markdown."""
    parts = []
    for child in node.children:
        if isinstance(child, NavigableString):
            parts.append(str(child))
        elif isinstance(child, Tag):
            if child.name == "code":
                parts.append(f"`{child.get_text()}`")
            elif child.name in ("strong", "b"):
                parts.append(f"**{_inline(child)}**")
            elif child.name in ("em", "i"):
                t = _inline(child).strip()
                parts.append(f"*{t}*" if t else "")
            elif child.name == "a":
                href = child.get("href", "")
                label = _inline(child).strip()
                parts.append(f"[{label}]({href})" if href.startswith("http") else label)
            elif child.name == "br":
                parts.append("  \n")
            else:
                parts.append(_inline(child))
    return re.sub(r"[ \t]+", " ", "".join(parts)).strip()


def _walk(node: Tag, out: list[str], depth: int = 2, skip_heading: str | None = None) -> None:
    for child in node.children:
        if not isinstance(child, Tag):
            continue
        if child.name in DROP_TAGS:
            continue
        cls = child.get("class", [])
        if any(DROP_CLASS_RE.search(c) for c in cls):
            continue
        name = child.name
        if name in ("h1", "h2", "h3", "h4", "h5", "h6"):
            lvl = min(max(int(name[1]) , 2), 6)
            t = _inline(child)
            if t and skip_heading and t.strip() == skip_heading.strip():
                continue  # drop headings identical to the doc title
            if t:
                out.append(f"\n{'#' * lvl} {t}\n")
        elif name == "p":
            t = _inline(child)
            if t:
                out.append(t + "\n")
        elif name == "pre":
            lang = _lang(cls) or _lang(child.find("code").get("class", []) if child.find("code") else [])
            code = _code_text(child)
            if code.strip():
                out.append(f"```{lang}\n{code}\n```\n")
        elif name in ("ul", "ol"):
            for i, li in enumerate(child.find_all("li", recursive=False), 1):
                marker = "-" if name == "ul" else f"{i}."
                t = _inline(li)
                if t:
                    out.append(f"{marker} {t}")
            out.append("")
        elif name == "table":
            md = _table_md(child)
            if md:
                out.append(md + "\n")
        elif name == "pre":
            pass
        elif name in ("div", "section", "article", "main"):
            # window_container wraps code blocks; recurse into generic containers
            _walk(child, out, depth, skip_heading)
        elif name == "blockquote":
            t = _inline(child)
            if t:
                out.append("> " + t.replace("\n", "\n> ") + "\n")


# Trailing Academy UI that is not caught by class (skills-assessment answer
# forms, target-spawn panels, module-overview enrolment chrome).
_CHROME_MARKERS = [
    r"\n#{2,4}\s*Questions\b",
    r"\nAnswer the question\(s\) below",
    r"\nClick here to spawn the target",
    r"\n[^\n]*\bspawns? left\b",
    r"\nSubmit your answer",
    r"\nRelevant Paths\n",
    r"\nProjected Cost\n",
]
_CHROME_RE = re.compile("|".join(_CHROME_MARKERS))


def _truncate_chrome(body: str) -> str:
    m = _CHROME_RE.search(body)
    return body[: m.start()] if m else body


def _first_para(md: str) -> str:
    for block in re.split(r"\n\s*\n", md):
        b = block.strip()
        if b and not b.startswith(("#", "|", "```", "-", "*", ">", "!")):
            return re.sub(r"\s+", " ", b)[:600]
    return ""


def _title(section_name: str, soup: BeautifulSoup, mod: Tag | None) -> str:
    if mod:
        h1 = mod.find(["h1", "h2"])
        if h1 and h1.get_text(strip=True):
            return h1.get_text(strip=True)
    return section_name


def convert(path: str, module: str, section: str) -> Doc | None:
    html, url = _load_html(path)
    if not html:
        return None
    html = _scrub(html)
    soup = BeautifulSoup(html, "lxml")
    mod = soup.select_one(".training-module")

    title = _title(section, soup, mod)
    out: list[str] = []
    if mod:
        _walk(mod, out, depth=2, skip_heading=title)
    else:
        # overview / multi-page fallback: description + section list
        main = soup.select_one(".module-content, article, main")
        if main:
            _walk(main, out, depth=2, skip_heading=title)

    body = "\n".join(out)
    body = _truncate_chrome(body)
    body = scrub_base64(body)
    body = re.sub(r"\n{3,}", "\n\n", body).strip()
    if len(body) < 40:
        return None

    doc = Doc(
        source="htb",
        title=f"{module}: {title}" if module and title and module not in title else (title or section),
        body_md=body,
        url=url or "",
        licence="Hack The Box, used with permission — do not redistribute",
        topic=module,
        name_parts=[module, section],
    )
    doc.auto_extract()
    doc.summary = _first_para(body)
    return doc
