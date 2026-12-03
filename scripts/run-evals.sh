#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd -P)"

PATTERN="^TestEval_"
TIMEOUT="10m"
PATTERN_SET=0

usage() {
  cat <<'EOF'
Usage: ./scripts/run-evals.sh [TestEval_Pattern] [--timeout 10m]

Run Glitched Nova opt-in live evaluations (`-tags=eval`) with clear output and
summary reporting.

Arguments:
  TestEval_Pattern     Optional `go test -run` regex (default: ^TestEval_)

Options:
  --timeout <dur>      Go test timeout duration (default: 10m)
  -h, --help           Show this help message

Available evals:
  TestEval_AntigravityMCPSchemaAndTurn
  TestEval_ClaudeBasicTurnWithMCP
  TestEval_CodexBasicTurnWithMCP
  TestEval_LocalCaptainBootstrap
  TestEval_DockerSandboxCaptainE2E
  TestEval_ClarifyNeedsYouAndConfirmWake
  TestEval_CaptainReactorCrewWake
  TestEval_ProviderSwitchContextHandoff

Examples:
  ./scripts/run-evals.sh
  ./scripts/run-evals.sh TestEval_ClarifyNeedsYouAndConfirmWake
  ./scripts/run-evals.sh TestEval_CaptainReactorCrewWake --timeout 5m
  ./scripts/run-evals.sh 'TestEval_(Clarify|CaptainReactor|ProviderSwitch)' --timeout 12m
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --timeout)
      if [[ $# -lt 2 || -z "$2" ]]; then
        printf '[run-evals] error: --timeout requires a duration argument (e.g. 10m)\n' >&2
        exit 2
      fi
      TIMEOUT="$2"
      shift 2
      ;;
    --timeout=*)
      TIMEOUT="${1#--timeout=}"
      if [[ -z "${TIMEOUT}" ]]; then
        printf '[run-evals] error: --timeout requires a non-empty duration\n' >&2
        exit 2
      fi
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    -*)
      printf '[run-evals] error: unknown option: %s\n' "$1" >&2
      printf 'Run "%s --help" for usage.\n' "$0" >&2
      exit 2
      ;;
    *)
      if [[ "${PATTERN_SET}" -eq 1 ]]; then
        printf '[run-evals] error: unexpected extra positional argument: %s\n' "$1" >&2
        printf 'Run "%s --help" for usage.\n' "$0" >&2
        exit 2
      fi
      PATTERN="$1"
      PATTERN_SET=1
      shift
      ;;
  esac
done

START_EPOCH="$(date +%s)"

printf '============================================================\n'
printf 'Glitched Nova Live Evals\n'
printf '  Repo:    %s\n' "${REPO_ROOT}"
printf '  Pattern: %s\n' "${PATTERN}"
printf '  Timeout: %s\n' "${TIMEOUT}"
printf '  Command: CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout="%s" -run "%s" ./evals/...\n' "${TIMEOUT}" "${PATTERN}"
printf '============================================================\n\n'

cd "${REPO_ROOT}"
set +e
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout="${TIMEOUT}" -run "${PATTERN}" ./evals/...
STATUS=$?
set -e

END_EPOCH="$(date +%s)"
ELAPSED="$((END_EPOCH - START_EPOCH))"

printf '\n============================================================\n'
if [[ "${STATUS}" -eq 0 ]]; then
  printf 'Eval Summary: PASS (elapsed=%ss, pattern=%s)\n' "${ELAPSED}" "${PATTERN}"
else
  printf 'Eval Summary: FAIL (exit=%s, elapsed=%ss, pattern=%s)\n' "${STATUS}" "${ELAPSED}" "${PATTERN}"
fi
printf '============================================================\n'

exit "${STATUS}"
