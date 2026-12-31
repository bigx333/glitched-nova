#!/usr/bin/env bash
# Run one package's tests in several processes at once.
#
#   scripts/test-shards.sh <package> [test binary flags...]
#   scripts/test-shards.sh ./cmd/nova
#   scripts/test-shards.sh ./internal/ui/panes -test.v
#
# UI tests share one signal graph per process, so t.Parallel cannot overlap
# them. They mostly wait rather than compute, so separate processes can. The
# package is compiled once, and every test runs exactly once.
#
# NOVA_TEST_SHARDS sets the number of processes (default: half the CPUs, 2-8).
#
# For scripts/citest: NOVA_TEST_PART=2/3 runs only the second third of the tests,
# and NOVA_TEST_RESULTS=<dir> puts the list of all tests and what each process did
# (as JSON, instead of its output) in a folder.
set -euo pipefail

[[ $# -ge 1 ]] || { sed -n '2,17p' "$0" >&2; exit 2; }
PKG="$1"
shift

cd "$(dirname "${BASH_SOURCE[0]}")/.."

cpus="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)"
shards=$((cpus / 2))
((shards < 2)) && shards=2
((shards > 8)) && shards=8
shards="${NOVA_TEST_SHARDS:-${shards}}"
[[ "${shards}" =~ ^[1-9][0-9]*$ ]] || { echo "test-shards: NOVA_TEST_SHARDS must be a positive number" >&2; exit 2; }

part="${NOVA_TEST_PART:-1/1}"
[[ "${part}" =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] && ((BASH_REMATCH[1] <= BASH_REMATCH[2])) || { echo "test-shards: NOVA_TEST_PART must be like 2/3" >&2; exit 2; }
results=""
if [[ -n "${NOVA_TEST_RESULTS:-}" ]]; then
  results="$(cd "${NOVA_TEST_RESULTS}" && pwd)"
fi

dir="$(go list -f '{{.Dir}}' "${PKG}")"
path="$(go list -f '{{.ImportPath}}' "${PKG}")"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT
go test -c -o "${tmp}/pkg.test" "${PKG}"
cd "${dir}"

# Listing runs the binary, so a failure here must stop the script.
"${tmp}/pkg.test" -test.list '.*' >"${tmp}/list"
grep -E '^(Test|Example|Fuzz)' "${tmp}/list" >"${tmp}/tests" || { echo "test-shards: no tests in ${PKG}"; exit 0; }
if [[ -n "${results}" ]]; then
  file="${results}/${path//\//_}.${part%/*}-of-${part#*/}"
  { echo "${path}"; cat "${tmp}/tests"; } >"${file}.list"
fi
awk -v part="${part}" 'BEGIN { split(part, p, "/") } (NR - 1) % p[2] == p[1] - 1' "${tmp}/tests" >"${tmp}/mine"
[[ -s "${tmp}/mine" ]] || { echo "test-shards: no tests in part ${part} of ${PKG}"; exit 0; }
awk -v n="${shards}" -v out="${tmp}/shard" '
  { i = (NR - 1) % n; re[i] = re[i] (re[i] == "" ? "" : "|") $0 }
  END { for (i in re) print "^(" re[i] ")$" > (out "." i) }
' "${tmp}/mine"

pids=() logs=()
for f in "${tmp}"/shard.*; do
  run=("${tmp}/pkg.test")
  log="${f}.log"
  if [[ -n "${results}" ]]; then
    run=(go tool test2json -t -p "${path}" "${tmp}/pkg.test" -test.v=test2json)
    log="${file}.${f##*.}.json"
  fi
  "${run[@]}" -test.count=1 -test.timeout=10m -test.run "$(cat "${f}")" "$@" >"${log}" 2>&1 &
  pids+=("$!")
  logs+=("${log}")
done

failed=0
for i in "${!pids[@]}"; do
  if ! wait "${pids[$i]}"; then
    failed=1
    [[ -n "${results}" ]] || cat "${logs[$i]}"
  elif [[ " $* " == *" -test.v"* ]]; then
    cat "${logs[$i]}"
  fi
done
count="$(wc -l <"${tmp}/mine" | tr -d ' ')"
if ((failed)); then
  echo "FAIL ${PKG} (${count} tests, ${#pids[@]} processes)"
  exit 1
fi
echo "ok ${PKG} (${count} tests, ${#pids[@]} processes)"
