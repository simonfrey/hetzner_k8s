#!/usr/bin/env bash
# OPTIONAL helper: bulk-upload the built documents in knowledge/build/ into the
# Open WebUI "Security Knowledge" collection. Preparation (convert.py/enrich.py)
# is the committed pipeline; uploading the actual content is a manual step the
# operator runs, because the upstream text is not redistributable.
#
# Nothing here is run automatically. It needs the admin credentials (from
# Terraform) and network access to the Open WebUI API (port-forward or in-cluster).
#
#   OWUI_URL=http://localhost:8080 \
#   OWUI_TOKEN=<admin api token> \
#   scripts/knowledge-upload.sh [knowledge/build]
#
# Get a token by signing in as admin via the API, or from the Open WebUI UI
# (Settings -> Account). The collection "Security Knowledge" is created by the
# app's setup job (gitops/apps/open-webui/config/setup.py); this script only
# adds files to it. Already-present files (same content hash) are skipped by the
# server. Run from a host that can reach the API, e.g. after:
#   kubectl -n open-webui port-forward svc/open-webui 8080:8080
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BUILD="${1:-$ROOT/knowledge/build}"
OWUI_URL="${OWUI_URL:?set OWUI_URL, e.g. http://localhost:8080}"
OWUI_TOKEN="${OWUI_TOKEN:?set OWUI_TOKEN to an Open WebUI admin API token}"
COLLECTION_NAME="${COLLECTION_NAME:-Security Knowledge}"

api() { curl -sS -H "Authorization: Bearer $OWUI_TOKEN" "$@"; }

echo "Looking up collection: $COLLECTION_NAME"
KID="$(api "$OWUI_URL/api/v1/knowledge/search?query=$(printf %s "$COLLECTION_NAME" | tr ' ' '+')" \
  | python3 -c 'import json,sys,os
d=json.load(sys.stdin)
name=os.environ["COLLECTION_NAME"]
print(next((i["id"] for i in d.get("items",[]) if i.get("name")==name), ""))')"
[ -n "$KID" ] || { echo "Collection '$COLLECTION_NAME' not found (is the setup job done?)." >&2; exit 1; }
echo "Collection id: $KID"

count=0
while IFS= read -r -d '' f; do
  # 1) upload the file, 2) attach it to the collection
  fid="$(api -F "file=@${f};type=text/markdown" "$OWUI_URL/api/v1/files/" \
    | python3 -c 'import json,sys; print(json.load(sys.stdin).get("id",""))')"
  if [ -z "$fid" ]; then echo "  ! upload failed: $f" >&2; continue; fi
  api -H 'Content-Type: application/json' \
    -d "{\"file_id\":\"$fid\"}" \
    "$OWUI_URL/api/v1/knowledge/$KID/file/add" >/dev/null || {
      echo "  ! attach failed: $f" >&2; continue; }
  count=$((count+1))
  [ $((count % 50)) -eq 0 ] && echo "  uploaded $count ..."
done < <(find "$BUILD" -name '*.md' -type f -print0)

echo "Done: $count documents uploaded to '$COLLECTION_NAME'."
