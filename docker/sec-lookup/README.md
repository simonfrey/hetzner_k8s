# sec-lookup

Exact answers about security records for the models in Open WebUI. Open WebUI
reads `/openapi.json` and offers each operation as a tool.

| Tool | Path | Source |
| --- | --- | --- |
| `lookup_cve` | `/cve?id=` | NVD API, else CVE.org; CISA KEV; FIRST EPSS |
| `search_cves` | `/cves?keywords=` | NVD API; CISA KEV |
| `lookup_weakness` | `/weakness?query=` | CWE and CAPEC from MITRE |
| `lookup_technique` | `/technique?query=` | ATT&CK Enterprise (STIX) from MITRE |
| `search_sigma` | `/sigma?query=` | Latest SigmaHQ release |

- CVEs are asked live and kept in memory for 6 hours. NVD allows 5 requests in
  30 seconds without a key; further ones wait.
- The other catalogues are loaded at the start and once a day. If a download
  fails, the old data stays and only that one is tried again, first after 2
  minutes, then less often.
- The CISA list comes from their GitHub mirror `cisagov/kev-data`, because
  www.cisa.gov refuses requests from data centres.
- Nothing is stored on disk and there are no secrets. `/healthz` shows what is
  loaded.
- There is no login: only Open WebUI may reach it (NetworkPolicy).

Run it locally: `LISTEN=127.0.0.1:8080 go run .`

This product uses the NVD API but is not endorsed or certified by the NVD.
ATT&CK, CWE and CAPEC are © The MITRE Corporation, reproduced with its
permission. Sigma rules are under the Detection Rule License 1.1.
