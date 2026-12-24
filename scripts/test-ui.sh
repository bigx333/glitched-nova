#!/usr/bin/env bash
# Run every UI test: ./internal/ui/... and ./cmd/nova/...
#
#   scripts/test-ui.sh
#
# The two slowest packages run in several processes (see test-shards.sh) next
# to a plain `go test` of all the others. Every test runs once, uncached.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

SHARDED=(glitched-nova/cmd/nova glitched-nova/internal/ui/panes)

all="$(go list ./internal/ui/... ./cmd/nova/...)"
rest=()
while IFS= read -r pkg; do
  for s in "${SHARDED[@]}"; do
    [[ "${pkg}" == "${s}" ]] && continue 2
  done
  rest+=("${pkg}")
done <<<"${all}"

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

pids=() logs=()
go test -count=1 "${rest[@]}" >"${tmp}/rest" 2>&1 &
pids+=("$!") logs+=("${tmp}/rest")
for i in "${!SHARDED[@]}"; do
  scripts/test-shards.sh "${SHARDED[$i]}" >"${tmp}/${i}" 2>&1 &
  pids+=("$!") logs+=("${tmp}/${i}")
done

failed=0
for i in "${!pids[@]}"; do
  wait "${pids[$i]}" || failed=1
  grep -v 'no test files' "${logs[$i]}" || true
done
exit "${failed}"
