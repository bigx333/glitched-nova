#!/usr/bin/env bash
# Builds the phone app for a desktop window: phone/build.sh OUTPUT
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
out="$(realpath -m "$1")"
cd "$here/../../.."
overlay="$(mktemp)"
printf '{"Replace":{"%s/cmd/nova/main.go":"%s/main.go.txt"}}' "$PWD" "$here" >"$overlay"
go build -tags e2e -overlay "$overlay" -o "$out" ./cmd/nova
rm "$overlay"
