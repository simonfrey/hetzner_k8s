"""Shared helpers for the knowledge-build pipeline.

Turns raw third-party security corpora into uniform, RAG-ready Markdown.
Pure stdlib except bs4/lxml/pyyaml (used by the format converters, not here).

Every produced document follows one template: a compact, visible metadata
block (Source/Topic/Platforms/Tools/ATT&CK) that stays small enough to land in
Open WebUI's first chunk, then Summary, Attack vectors / Commands, Detection &
Defense, and Keywords. Tool names, CVE/CWE/ATT&CK IDs and commands are written
as literal text so the (enriched-off) BM25 half of hybrid search can hit them.
"""
from __future__ import annotations

import os
import re
import unicodedata
from dataclasses import dataclass, field

# --- paths -----------------------------------------------------------------

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
RAW = os.path.join(ROOT, "knowledge", "raw")
BUILD = os.path.join(ROOT, "knowledge", "build")


# Only raster-image data URIs are bloat. data:text, x-httpd-php, svg etc. are
# themselves attack payloads (LFI data:// RCE, SVG onload XSS) and are KEPT.
# No \s in the class, so a blob never spans a newline / swallows a code fence.
DATA_URI_RE = re.compile(
    r'(data:image/(?:png|jpe?g|gif|webp|bmp|x-icon|vnd\.[\w.+-]+);base64,)[A-Za-z0-9+/=]{200,}')


def scrub_base64(text: str) -> str:
    """Shorten only long embedded raster-image data URIs (rendering noise)."""
    return DATA_URI_RE.sub(lambda m: m.group(1) + "<base64-image-stripped>", text)


def safe_under(base: str, path: str) -> str:
    """Resolve *path* and refuse anything that escapes *base* (symlinks incl.)."""
    real = os.path.realpath(path)
    if real != base and not real.startswith(base + os.sep):
        raise ValueError(f"path escapes {base}: {path}")
    return real


# --- slugs -----------------------------------------------------------------

def slugify(text: str, maxlen: int = 80) -> str:
    text = unicodedata.normalize("NFKD", text).encode("ascii", "ignore").decode()
    text = text.lower()
    text = re.sub(r"[^a-z0-9]+", "-", text).strip("-")
    text = re.sub(r"-{2,}", "-", text)
    return text[:maxlen].strip("-") or "untitled"


def docname(source: str, *parts: str) -> str:
    """Topic-prefixed flat filename, e.g. htb__kerberos__kerberoasting.md."""
    bits = [slugify(source)]
    for p in parts:
        if not p:
            continue
        sl = slugify(p)
        if sl and sl != (bits[-1] if bits else None):
            bits.append(sl)
    return "__".join(bits) + ".md"


# --- extractors (run on cleaned body text) ---------------------------------

CVE_RE = re.compile(r"\bCVE-\d{4}-\d{3,7}\b", re.I)
CWE_RE = re.compile(r"\bCWE-\d{1,5}\b", re.I)
# ATT&CK technique/sub-technique, e.g. T1003 or T1003.001
ATTACK_RE = re.compile(r"\bT\d{4}(?:\.\d{3})?\b")

# Common offensive/defensive tool binaries worth indexing as keywords.
TOOLS = [
    "nmap", "netcat", "ncat", "socat", "curl", "wget", "ffuf", "gobuster",
    "feroxbuster", "dirb", "nikto", "sqlmap", "hydra", "medusa", "john",
    "hashcat", "responder", "impacket", "GetUserSPNs.py", "GetNPUsers.py",
    "secretsdump.py", "psexec.py", "wmiexec.py", "smbexec.py", "ntlmrelayx.py",
    "CrackMapExec", "crackmapexec", "netexec", "nxc", "evil-winrm", "bloodhound",
    "SharpHound", "rubeus", "Rubeus", "mimikatz", "kerbrute", "certipy",
    "PowerView", "powerview", "Invoke-Kerberoast", "ligolo", "chisel",
    "proxychains", "metasploit", "msfvenom", "meterpreter", "burp", "wpscan",
    "enum4linux", "smbclient", "rpcclient", "ldapsearch", "kerberoast",
    "pypykatz", "procdump", "comsvcs.dll", "rundll32", "certutil", "powershell",
    "wireshark", "tcpdump", "volatility", "ghidra", "radare2", "gdb", "frida",
    "objection", "apktool", "jadx", "adb", "scapy", "aircrack-ng", "reaver",
    "hostapd", "getST.py", "ticketer.py", "findDelegation.py", "sliver",
]
# Longest first so "GetUserSPNs.py" wins over "python", etc.
_TOOLS_SORTED = sorted(set(TOOLS), key=len, reverse=True)
_TOOL_RES = [(t, re.compile(r"(?<![\w.-])" + re.escape(t) + r"(?![\w-])", re.I)) for t in _TOOLS_SORTED]

PLATFORM_HINTS = {
    "windows": re.compile(r"\b(windows|powershell|\.exe\b|cmd\.exe|active directory|ntlm|kerberos|registry|lsass)\b", re.I),
    "linux": re.compile(r"\b(linux|/etc/|bash\b|chmod|chown|suid|sudo\b|/tmp/|cron)\b", re.I),
    "macos": re.compile(r"\b(macos|mac os|osx|plist|launchd)\b", re.I),
    "web": re.compile(r"\b(xss|sqli|sql injection|csrf|ssrf|web app|web application|same-origin|cors|cookie theft|http header)\b", re.I),
    "android": re.compile(r"\b(android|apk|dalvik|adb\b|frida)\b", re.I),
}
PRIV_HINTS = {
    "root": re.compile(r"\b(root|SYSTEM|administrator|privilege escalation|priv ?esc)\b", re.I),
    "user": re.compile(r"\b(unprivileged|low[- ]priv|standard user)\b", re.I),
}


def find_all(regexes_text: str, rx: re.Pattern) -> list[str]:
    seen, out = set(), []
    for m in rx.findall(regexes_text):
        key = m.upper()
        if key not in seen:
            seen.add(key)
            out.append(m.upper() if rx in (CVE_RE, CWE_RE) else m)
    return out


def extract_tools(text: str) -> list[str]:
    out = []
    for canonical, rx in _TOOL_RES:
        if rx.search(text):
            # normalise case to the canonical spelling
            name = canonical
            if name.lower() not in {o.lower() for o in out}:
                out.append(name)
    return out


def extract_ids(text: str) -> dict[str, list[str]]:
    return {
        "cve": find_all(text, CVE_RE),
        "cwe": find_all(text, CWE_RE),
        "attack": sorted(set(ATTACK_RE.findall(text))),
    }


def detect_platforms(text: str, default: list[str] | None = None) -> list[str]:
    hits = [p for p, rx in PLATFORM_HINTS.items() if rx.search(text)]
    return hits or (default or [])


def detect_privs(text: str) -> list[str]:
    return [p for p, rx in PRIV_HINTS.items() if rx.search(text)]


# --- the document model ----------------------------------------------------

@dataclass
class Doc:
    source: str          # htb, payloads, wstg, cheatsheets, atomic, gtfobins, lolbas, sigma
    title: str
    body_md: str         # the main content (commands, prose), already clean Markdown
    url: str = ""        # upstream URL or repo path
    licence: str = ""
    topic: str = ""
    name_parts: list[str] = field(default_factory=list)  # -> filename
    # Filled by enrich (LLM) or the rule-based fallback:
    summary: str = ""
    attack_vectors: list[str] = field(default_factory=list)
    attack_steps: list[str] = field(default_factory=list)   # ordered attacker playbook
    defense: list[str] = field(default_factory=list)
    # Auto-extracted, may be augmented by the LLM:
    tools: list[str] = field(default_factory=list)
    platforms: list[str] = field(default_factory=list)
    privs: list[str] = field(default_factory=list)
    ids: dict = field(default_factory=dict)
    keywords: list[str] = field(default_factory=list)
    summarised: bool = False  # True if the LLM summary was applied

    def filename(self) -> str:
        return docname(self.source, *self.name_parts)

    def auto_extract(self) -> None:
        scan = f"{self.title}\n{self.body_md}"
        self.tools = self.tools or extract_tools(scan)
        self.ids = self.ids or extract_ids(scan)
        self.platforms = self.platforms or detect_platforms(scan)
        self.privs = self.privs or detect_privs(scan)


# --- rendering -------------------------------------------------------------

SOURCE_NAMES = {
    "htb": "Hack The Box Academy",
    "payloads": "PayloadsAllTheThings",
    "wstg": "OWASP Web Security Testing Guide",
    "cheatsheets": "OWASP Cheat Sheet Series",
    "atomic": "Atomic Red Team",
    "gtfobins": "GTFOBins",
    "lolbas": "LOLBAS",
    "sigma": "SigmaHQ",
}


def _attack_tags(ids: dict) -> str:
    bits = []
    bits += ids.get("attack", [])
    bits += ids.get("cve", [])
    bits += ids.get("cwe", [])
    return " ".join(bits)


def render(doc: Doc) -> str:
    src = SOURCE_NAMES.get(doc.source, doc.source)
    meta_src = f"{src}"
    if doc.url:
        meta_src += f" · {doc.url}"
    if doc.licence:
        meta_src += f" · {doc.licence}"

    lines = [f"# {doc.title}", ""]
    lines.append(f"**Source:** {meta_src}")
    row2 = []
    if doc.topic:
        row2.append(f"**Topic:** {doc.topic}")
    if doc.platforms:
        row2.append(f"**Platforms:** {', '.join(doc.platforms)}")
    if doc.privs:
        row2.append(f"**Privileges:** {', '.join(doc.privs)}")
    if row2:
        lines.append(" ".join(row2))
    if doc.tools:
        lines.append(f"**Tools:** {', '.join(doc.tools[:12])}")
    at = _attack_tags(doc.ids)
    if at:
        lines.append(f"**IDs:** {at}")
    lines.append("")

    if doc.summary:
        lines += ["## Summary", "", doc.summary.strip(), ""]

    if doc.attack_steps:
        lines += ["## Attack path", "",
                  "How an attacker chains this, in order (study it to know what to detect and block):", ""]
        lines += [f"{i}. {s.strip()}" for i, s in enumerate(doc.attack_steps, 1)]
        lines += [""]
    elif doc.attack_vectors:
        lines += ["## Attack vectors", ""]
        lines += [f"- {v.strip()}" for v in doc.attack_vectors]
        lines += [""]

    # Main content carries the verbatim commands under its own headers.
    lines += [doc.body_md.strip(), ""]

    if doc.defense:
        lines += ["## Detection & Defense", ""]
        lines += [f"- {d.strip()}" for d in doc.defense]
        lines += [""]

    kw = list(doc.keywords)
    for extra in (doc.tools, doc.ids.get("cve", []), doc.ids.get("cwe", []), doc.ids.get("attack", [])):
        for k in extra:
            if k not in kw:
                kw.append(k)
    if kw:
        lines += ["## Keywords", "", ", ".join(kw), ""]

    out = "\n".join(lines)
    out = re.sub(r"\n{3,}", "\n\n", out)
    return out.strip() + "\n"


def meta_block_len(rendered: str) -> int:
    """Chars from the title through the end of the Summary (first-chunk budget)."""
    idx = -1
    for h in ("## Attack path", "## Attack vectors"):
        j = rendered.find(h)
        if j >= 0 and (idx < 0 or j < idx):
            idx = j
    if idx < 0:
        idx = rendered.find("## ", rendered.find("## Summary") + 1)
    return idx if idx > 0 else len(rendered)
