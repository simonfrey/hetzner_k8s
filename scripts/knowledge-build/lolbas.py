"""LOLBAS YAML -> one Markdown doc per Windows living-off-the-land binary.

Commands carry a Description, Usecase, Category, Privileges, OS and MitreID.
We emit each command verbatim (attack vector) plus a reference table, and point
defense at the mapped ATT&CK technique.
"""
from __future__ import annotations

import os
import yaml

from common import Doc


def convert(path: str) -> Doc | None:
    with open(path, "rb") as fh:
        data = yaml.safe_load(fh)
    if not isinstance(data, dict):
        return None
    name = data.get("Name") or os.path.basename(path)
    desc = (data.get("Description") or "").strip()
    cmds = data.get("Commands") or []
    if not cmds:
        return None

    body, vectors, mitre = [], [], set()
    body.append("## Commands\n")
    rows = [("Command", "Usecase", "Category", "Priv", "ATT&CK")]
    for c in cmds:
        command = (c.get("Command") or "").strip()
        cdesc = (c.get("Description") or "").strip()
        usecase = (c.get("Usecase") or "").strip()
        cat = (c.get("Category") or "").strip()
        priv = (c.get("Privileges") or "").strip()
        mid = (c.get("MitreID") or "").strip()
        if mid:
            mitre.add(mid)
        if cdesc:
            body.append(f"**{cdesc}**")
        if command:
            body.append(f"```powershell\n{command}\n```")
            vectors.append(f"{usecase or cat or 'command'}: `{command}`")
        rows.append((f"`{command}`", usecase, cat, priv, mid))

    # reference table
    body.append("\n## Reference\n")
    body.append("| " + " | ".join(rows[0]) + " |")
    body.append("| " + " | ".join(["---"] * len(rows[0])) + " |")
    for r in rows[1:]:
        body.append("| " + " | ".join(x.replace("|", "\\|") for x in r) + " |")

    full = (data.get("Full_Path") or [])
    paths = ", ".join(p.get("Path", "") for p in full if isinstance(p, dict))

    defense = [
        f"Monitor execution of {name} with unusual arguments; it is a signed, built-in binary abused to bypass allow-listing.",
    ]
    if paths:
        defense.append(f"Known paths: {paths}. Baseline legitimate use and alert on the above command patterns.")
    if mitre:
        defense.append(f"Maps to ATT&CK {', '.join(sorted(mitre))} — apply the detections for those techniques.")

    doc = Doc(
        source="lolbas",
        title=f"LOLBAS: {name}",
        body_md="\n".join(body).strip(),
        url=f"https://lolbas-project.github.io/lolbas/",
        licence="GPL-3.0",
        topic="Windows living-off-the-land binaries (LOLBAS)",
        name_parts=[os.path.splitext(name)[0]],
        platforms=["windows"],
        attack_vectors=vectors[:20],
        defense=defense,
        keywords=[name, "lolbas", "living off the land", "AWL bypass"] + sorted(mitre),
    )
    doc.auto_extract()
    doc.ids.setdefault("attack", [])
    for m in sorted(mitre):
        if m not in doc.ids["attack"]:
            doc.ids["attack"].append(m)
    usecases = sorted({(c.get("Usecase") or "").strip() for c in cmds if c.get("Usecase")})
    doc.summary = (
        f"LOLBAS entry for the signed, built-in Windows binary {name}"
        + (f": {desc}" if desc else ".")
        + (f" Abused for: {', '.join(usecases[:6])}." if usecases else "")
        + " Used to bypass application allow-listing and blend in with legitimate activity."
    )
    return doc
