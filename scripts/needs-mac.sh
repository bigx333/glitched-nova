#!/usr/bin/env bash
# List the files changed between two commits that can depend on macOS, going by their
# name or by what is near the changed lines. For macos.yml and scripts/test-group.sh.
#
#   scripts/needs-mac.sh <from> <to>
set -euo pipefail

git diff --name-only --no-renames -z "$1" "$2" | while IFS= read -r -d '' file; do
  if [[ "$file" =~ ^(scripts/|resources/|mygo\.json$|go\.(mod|sum)$|cmd/nova/gui|\.github/workflows/macos\.yml$)|_(darwin|unix)(_test)?\.go$ ]] ||
    { [[ "$file" == *.go ]] && grep -qE 'darwin|import "C"' <<<"$(git diff -U15 "$1" "$2" -- "$file")"; }; then
    printf '%q\n' "$file"
  fi
done
