"""GTFOBins YAML -> one Markdown doc per Unix binary.

Each binary lists functions (shell, file-read, file-write, download, sudo, suid,
capabilities, ...) with a `code` snippet and optional `comment`. We emit the code
verbatim in fenced blocks (these ARE the attack vectors) and add a short,
function-aware defense note.
"""
from __future__ import annotations

import os
import yaml

from common import Doc

FUNC_TITLES = {
    "shell": "Spawn a shell", "command": "Run a command",
    "reverse-shell": "Reverse shell", "non-interactive-reverse-shell": "Non-interactive reverse shell",
    "bind-shell": "Bind shell", "file-upload": "Upload a file",
    "file-download": "Download a file", "download": "Download a file",
    "file-write": "Write to a file", "file-read": "Read a file",
    "library-load": "Load a library", "suid": "Exploit SUID bit",
    "sudo": "Abuse sudo rights", "capabilities": "Abuse Linux capabilities",
    "limited-suid": "Exploit SUID (limited)",
}
DEFENSE = {
    "sudo": "Remove this binary from sudoers; it allows command execution as the sudo target user.",
    "suid": "Remove the SUID bit (`chmod u-s`); it allows privilege escalation.",
    "limited-suid": "Remove the SUID bit; it can be abused for privilege escalation.",
    "capabilities": "Drop the file capability (`setcap -r`); it can be abused for escalation.",
    "file-read": "Restrict read access and sudo/SUID on this binary to prevent arbitrary file disclosure.",
    "file-write": "Restrict this binary; it can write arbitrary files, enabling tampering or escalation.",
}


def convert(path: str) -> Doc | None:
    binary = os.path.splitext(os.path.basename(path))[0]
    with open(path, "rb") as fh:
        data = yaml.safe_load(fh)
    if not isinstance(data, dict):
        return None
    funcs = data.get("functions") or {}
    if not funcs:
        return None

    body, vectors, defense = [], [], []
    for fn, entries in funcs.items():
        title = FUNC_TITLES.get(fn, fn.replace("-", " ").title())
        body.append(f"\n## {title} (`{fn}`)\n")
        for e in entries or []:
            comment = (e.get("comment") or "").strip()
            code = (e.get("code") or "").strip()
            contexts = ", ".join(k for k in (e.get("contexts") or {}).keys()) if isinstance(e.get("contexts"), dict) else ""
            if comment:
                body.append(comment)
            if code:
                body.append(f"```bash\n{code}\n```")
                first = code.splitlines()[0]
                vectors.append(f"`{binary}` — {title.lower()}: `{first}`")
            if contexts:
                body.append(f"*Contexts: {contexts}.*")
        if fn in DEFENSE:
            defense.append(DEFENSE[fn])
    if not defense:
        defense.append(f"Audit where `{binary}` is reachable with elevated rights (sudo, SUID, capabilities) and remove what is not needed.")

    doc = Doc(
        source="gtfobins",
        title=f"GTFOBins: {binary}",
        body_md="\n".join(body).strip(),
        url=f"https://gtfobins.github.io/gtfobins/{binary}/",
        licence="GPL-3.0",
        topic="Unix binary abuse (GTFOBins)",
        name_parts=[binary],
        platforms=["linux"],
        attack_vectors=vectors[:20],
        defense=defense,
        keywords=[binary, "gtfobins", "privilege escalation", "living off the land"],
    )
    doc.auto_extract()
    fn_list = ", ".join(sorted(funcs.keys()))
    doc.summary = (
        f"GTFOBins entry for the Unix binary `{binary}`: how it can be abused "
        f"(functions: {fn_list}) to break out of restricted environments, read or "
        f"write files, or escalate privileges when reachable via sudo, SUID or capabilities."
    )
    return doc
