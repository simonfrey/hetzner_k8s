#!/usr/bin/env bash
# Downloads the sources for the "Security Knowledge" of Open WebUI into
# knowledge/raw/, which git ignores. Only downloads: nothing in the sources is
# run, converted or uploaded.
#
#   scripts/knowledge-sources.sh                 all sources, pinned versions
#   scripts/knowledge-sources.sh wstg htb        only these
#   scripts/knowledge-sources.sh --latest ...    newest versions instead
#   scripts/knowledge-sources.sh --list          show the sources
#
# knowledge/raw/SOURCES.tsv records address, version, licence and date.
set -euo pipefail

# name | repository | pinned commit | licence | paths (empty: everything)
SOURCES='
htb|PeterCullenBurbery/hack-the-box-academy|bda40294b6e46f36d39337060ec81bf04f25157d|Hack The Box, used with their permission: do not publish|/modules/ /materials/
payloads|swisskyrepo/PayloadsAllTheThings|312b98eca820b031c679500d85619321c10f7bf5|MIT|
wstg|OWASP/wstg|9a1d67e34ab8f8bfcea503699f0e603741e8cc77|CC-BY-SA-4.0|/document/ /LICENSE*
cheatsheets|OWASP/CheatSheetSeries|0be0d90458d2123686a0087c728c71474ba30a7e|CC-BY-SA-4.0|/cheatsheets/ /LICENSE*
atomic|redcanaryco/atomic-red-team|a0e3f9bc69fed2fd711bd1f1aa87a40c33482fe6|MIT|/atomics/T*/T*.md /atomics/T*/T*.yaml /LICENSE*
gtfobins|GTFOBins/GTFOBins.github.io|acd524623f9c406acedd2754ebd9c2431f3675ad|GPL-3.0|/_gtfobins/ /LICENSE*
lolbas|LOLBAS-Project/LOLBAS|8790d516dfad22aff5329b51d37527302dba50f5|GPL-3.0|/yml/ /LICENSE*
'

root="$(cd "$(dirname "$0")/.." && pwd)"
raw="$root/knowledge/raw"
latest=no
wanted=()
for a in "$@"; do
  case "$a" in
    --latest) latest=yes ;;
    --list) awk -F'|' 'NF { printf "%-12s https://github.com/%s  (%s)\n", $1, $2, $4 }' <<<"$SOURCES"; exit ;;
    -h|--help) sed -n '2,12s/^# \{0,1\}//p' "$0"; exit ;;
    -*) echo "Unknown option: $a" >&2; exit 2 ;;
    *) grep -q "^$a|" <<<"$SOURCES" || { echo "Unknown source: $a (see --list)" >&2; exit 2; }
       wanted+=("$a") ;;
  esac
done

mkdir -p "$raw"
# The repository is public and these files must never end up in it.
git -C "$root" check-ignore -q "$raw" || { echo "knowledge/ is not in .gitignore, stopping." >&2; exit 1; }

export GIT_TERMINAL_PROMPT=0 GIT_LFS_SKIP_SMUDGE=1

fetch() {
  local name=$1 repo=$2 version=$3 licence=$4 paths=$5 dir="$raw/$1"
  if [ "$latest" = yes ]; then version=HEAD; fi
  if [ ! -d "$dir/.git" ]; then
    git init -q "$dir"
    git -C "$dir" remote add origin "https://github.com/$repo"
    # No links that point outside the folder and no hooks
    git -C "$dir" config core.symlinks false
    git -C "$dir" config core.hooksPath /dev/null
    git -C "$dir" config remote.origin.promisor true
    git -C "$dir" config remote.origin.partialclonefilter blob:none
  fi
  git -C "$dir" fetch -q --depth 1 --filter=blob:none origin "$version"
  if [ -n "$paths" ]; then
    # shellcheck disable=SC2086
    git -C "$dir" sparse-checkout set --no-cone $paths
  fi
  git -C "$dir" checkout -q --detach FETCH_HEAD
  printf '%s\thttps://github.com/%s\t%s\t%s\t%s\n' "$name" "$repo" "$(git -C "$dir" rev-parse HEAD)" "$licence" "$(date -u +%F)" >"$dir/.git/source.tsv"
  echo "$name: $(git -C "$dir" ls-files -t | grep -vc '^S') files, $(du -sh --exclude=.git "$dir" | cut -f1)"
}

pids=()
names=()
while IFS='|' read -r name repo version licence paths; do
  [ -n "$name" ] || continue
  if [ ${#wanted[@]} -gt 0 ] && [[ " ${wanted[*]} " != *" $name "* ]]; then continue; fi
  set -f # keep the patterns for git
  fetch "$name" "$repo" "$version" "$licence" "$paths" &
  pids+=($!)
  names+=("$name")
done <<<"$SOURCES"

failed=0
for i in "${!pids[@]}"; do
  wait "${pids[$i]}" || { echo "${names[$i]}: download failed, run the script again" >&2; failed=1; }
done
set +f
{ printf 'name\taddress\tversion\tlicence\tdownloaded\n'; cat "$raw"/*/.git/source.tsv 2>/dev/null || true; } >"$raw/SOURCES.tsv"
echo "Done: $raw (list in SOURCES.tsv)"
exit "$failed"
