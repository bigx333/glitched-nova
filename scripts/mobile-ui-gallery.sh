#!/usr/bin/env bash
# Render the phone UI gallery (internal/ui/mobile TestMobileUIGallery) to PNGs
# and write a contact sheet at <outdir>/index.html.
#
#   scripts/mobile-ui-gallery.sh [outdir]
#
# Default outdir: /tmp/nova-mobile-gallery/<git short sha>[-dirty].
# NOVA_MOBILE_UI_GALLERY_ONLY=<substring> renders only matching scenes.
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
  OUT_DIR="/tmp/nova-mobile-gallery/${SHA}"
fi
mkdir -p "${OUT_DIR}"
OUT_DIR="$(cd "${OUT_DIR}" && pwd -P)"
rm -f "${OUT_DIR}"/*.png

NOVA_MOBILE_UI_GALLERY="${OUT_DIR}" CGO_ENABLED=1 go test ./internal/ui/mobile/ -run '^TestMobileUIGallery$' -count=1

{
  cat <<'HTML'
<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Nova mobile gallery</title>
<style>
  :root { color-scheme: light dark; --bg: #fff; --fg: #111; --muted: #666; --line: #ddd; }
  @media (prefers-color-scheme: dark) { :root { --bg: #111; --fg: #eee; --muted: #999; --line: #333; } }
  body { margin: 0; padding: 16px; background: var(--bg); color: var(--fg); font: 14px/1.4 -apple-system, system-ui, sans-serif; }
  h1 { font-size: 18px; margin: 0 0 4px; }
  p.meta { color: var(--muted); margin: 0 0 16px; }
  main { display: grid; grid-template-columns: repeat(auto-fill, minmax(440px, 1fr)); gap: 16px; }
  section { border: 1px solid var(--line); border-radius: 12px; padding: 10px; }
  h2 { font-size: 13px; margin: 0 0 8px; font-family: ui-monospace, monospace; }
  .pair { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; }
  figure { margin: 0; }
  figcaption { color: var(--muted); font-size: 11px; font-family: ui-monospace, monospace; text-align: center; }
  img { width: 100%; height: auto; aspect-ratio: 390 / 844; border: 1px solid var(--line); border-radius: 18px; display: block; }
  @media (max-width: 480px) { main { grid-template-columns: 1fr; } }
</style>
</head>
<body>
<h1>Nova mobile gallery</h1>
HTML
  printf '<p class="meta">%s &middot; %s &middot; 390x844 @3x</p>\n<main>\n' \
    "$(git rev-parse --short HEAD)$([[ -n "$(git status --porcelain)" ]] && echo ' (dirty)')" \
    "$(date -u '+%Y-%m-%d %H:%M UTC')"
  for dark in "${OUT_DIR}"/*-dark.png; do
    [[ -e "${dark}" ]] || continue
    base="$(basename "${dark}" -dark.png)"
    printf '<section id="%s">\n<h2>%s</h2>\n<div class="pair">\n' "${base}" "${base}"
    for mode in dark light; do
      f="${base}-${mode}.png"
      if [[ -e "${OUT_DIR}/${f}" ]]; then
        printf '<figure><a href="%s"><img src="%s" alt="%s" loading="lazy"></a><figcaption>%s</figcaption></figure>\n' "${f}" "${f}" "${f}" "${mode}"
      fi
    done
    printf '</div>\n</section>\n'
  done
  printf '</main>\n</body>\n</html>\n'
} > "${OUT_DIR}/index.html"

echo "Mobile UI gallery: ${OUT_DIR}/index.html ($(ls "${OUT_DIR}"/*.png | wc -l | tr -d ' ') images)"
