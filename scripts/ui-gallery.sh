#!/usr/bin/env bash
# Render the UI gallery (cmd/nova TestUIGallery) to PNGs and write a contact
# sheet at <outdir>/index.html.
#
#   scripts/ui-gallery.sh [outdir]
#
# Default outdir: /tmp/nova-ui-gallery/<git short sha>[-dirty].
# NOVA_UI_GALLERY_ONLY=<substring> renders only matching scenes.
# NOVA_UI_GALLERY_JOBS=<n> sets the number of render processes (default: half
# the CPUs, at most 8).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd -P)"
cd "${REPO_ROOT}"

if [[ $# -ge 1 ]]; then
  OUT_DIR="$1"
else
  SHA="$(git rev-parse --short HEAD)"
  if [[ -n "$(git status --porcelain)" ]]; then
    SHA="${SHA}-dirty"
  fi
  OUT_DIR="/tmp/nova-ui-gallery/${SHA}"
fi
mkdir -p "${OUT_DIR}"
OUT_DIR="$(cd "${OUT_DIR}" && pwd -P)"
rm -f "${OUT_DIR}"/*.png

CPUS="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 2)"
JOBS=$((CPUS / 2))
((JOBS < 1)) && JOBS=1
((JOBS > 8)) && JOBS=8
JOBS="${NOVA_UI_GALLERY_JOBS:-${JOBS}}"
[[ "${JOBS}" =~ ^[1-9][0-9]*$ ]] || { echo "ui-gallery: NOVA_UI_GALLERY_JOBS must be a positive number" >&2; exit 2; }

# Compile once, then render in separate processes: Testers share one signal
# graph per process, so scenes cannot overlap inside one.
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT
go test -c -o "${WORK_DIR}/gallery.test" ./cmd/nova/
pids=()
for ((i = 0; i < JOBS; i++)); do
  (
    cd cmd/nova
    NOVA_UI_GALLERY="${OUT_DIR}" NOVA_UI_GALLERY_SHARD="${i}/${JOBS}" \
      exec "${WORK_DIR}/gallery.test" -test.run '^TestUIGallery$' -test.count=1 -test.timeout=10m
  ) >"${WORK_DIR}/${i}.log" 2>&1 &
  pids+=("$!")
done
failed=0
for i in "${!pids[@]}"; do
  wait "${pids[$i]}" || { failed=1; cat "${WORK_DIR}/${i}.log" >&2; }
done
((failed == 0)) || exit 1

{
  cat <<'HTML'
<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Nova UI gallery</title>
<style>
  :root { color-scheme: light dark; --bg: #fff; --fg: #111; --muted: #666; --line: #ddd; }
  @media (prefers-color-scheme: dark) { :root { --bg: #111; --fg: #eee; --muted: #999; --line: #333; } }
  body { margin: 0; padding: 16px; background: var(--bg); color: var(--fg); font: 14px/1.4 -apple-system, system-ui, sans-serif; }
  h1 { font-size: 18px; margin: 0 0 4px; }
  p.meta { color: var(--muted); margin: 0 0 16px; }
  section { border-top: 1px solid var(--line); padding: 12px 0; }
  h2 { font-size: 14px; margin: 0 0 8px; font-family: ui-monospace, monospace; }
  .pair { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  figure { margin: 0; }
  figcaption { color: var(--muted); font-size: 12px; font-family: ui-monospace, monospace; }
  img { width: 100%; height: auto; border: 1px solid var(--line); display: block; }
  @media (max-width: 800px) { .pair { grid-template-columns: 1fr; } }
</style>
</head>
<body>
<h1>Nova UI gallery</h1>
HTML
  printf '<p class="meta">%s &middot; %s &middot; 1440x900 @2x</p>\n' \
    "$(git rev-parse --short HEAD)$([[ -n "$(git status --porcelain)" ]] && echo ' (dirty)')" \
    "$(date -u '+%Y-%m-%d %H:%M UTC')"
  for dark in "${OUT_DIR}"/*-dark.png; do
    [[ -e "${dark}" ]] || continue
    base="$(basename "${dark}" -dark.png)"
    printf '<section id="%s">\n<h2>%s</h2>\n<div class="pair">\n' "${base}" "${base}"
    for mode in dark light; do
      f="${base}-${mode}.png"
      if [[ -e "${OUT_DIR}/${f}" ]]; then
        printf '<figure><a href="%s"><img src="%s" alt="%s" loading="lazy"></a><figcaption>%s</figcaption></figure>\n' "${f}" "${f}" "${f}" "${f}"
      fi
    done
    printf '</div>\n</section>\n'
  done
  printf '</body>\n</html>\n'
} > "${OUT_DIR}/index.html"

echo "UI gallery: ${OUT_DIR}/index.html ($(ls "${OUT_DIR}"/*.png | wc -l | tr -d ' ') images)"
