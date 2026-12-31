#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd -P)"
APP_BUNDLE="${REPO_ROOT}/build/darwin-arm64/Glitched Nova.app"
NOVA_BIN="${APP_BUNDLE}/Contents/MacOS/Glitched Nova"
BUILD_STAMP_FILE="${APP_BUNDLE}/Contents/Resources/.build-stamp"

# shellcheck source=scripts/build-fingerprint.sh
source "${SCRIPT_DIR}/build-fingerprint.sh"

DEFAULT_REMOTE_LISTEN="0.0.0.0:3773"

FORCE_BUILD=0
SKIP_BUILD=0
APP_REBUILT=0
DEV_MODE=0
CUSTOM_DATA_DIR=""
LISTEN_ADDR=""
REMOTE_MODE=0
PAIR_MODE=0
HUB_ONLY=0
STOP_MODE=0
NO_PAIR=0
START_WAIT=""

info() {
  printf '[nova] %s\n' "$*"
}

warn() {
  printf '[nova] warning: %s\n' "$*" >&2
}

die() {
  printf '[nova] error: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: ./scripts/start.sh [options]

Start the Glitched Nova hub daemon (novad) and native macOS GUI.

Options:
  --build              Force rebuild of Glitched Nova.app even if sources have not changed
  --no-build           Skip source staleness check (still builds if Glitched Nova.app is missing)
  --dev                Use isolated dev data directory (~/.glitched-nova-dev, NOVA_DEV=1)
  --data-dir <dir>     Use a custom daemon/GUI data directory
  --listen <addr>      Hub listen address (e.g. 0.0.0.0:3773 or <tailscale-ip>:3773)
  --remote             Enable remote access: listen on 0.0.0.0:3773 (or --listen),
                       create/reuse a 0600 token at <data-dir>/remote-token,
                       and print a fresh pairing code plus Tailscale/LAN URLs
  --pair               Generate and print a fresh NOVA-XXXX-XXXX pairing code
  --hub-only           Start only the hub daemon without launching the GUI window
  --stop               Stop the running hub daemon cleanly
  --no-pair            With --remote: don't create a pairing code
  --wait <seconds>     Start a new hub and give it this long to get ready. If it
                       doesn't, end it and fail. Fail too if another hub runs.
                       Exit code 3: it was ready and ended; 4: it can't be ended
  -h, --help           Show this help message

Examples:
  # Start local hub daemon + macOS GUI (auto-rebuilds .app when repo sources change)
  ./scripts/start.sh

  # Start in isolated dev mode (~/.glitched-nova-dev)
  ./scripts/start.sh --dev

  # Start for phone / multi-machine testing with a one-time pairing code
  ./scripts/start.sh --remote

  # Start a headless remote hub on a specific Tailscale IP and print a pairing code
  ./scripts/start.sh --remote --listen 100.64.0.10:3773 --hub-only

  # Rebuild the app bundle and launch hub + GUI
  ./scripts/start.sh --build

  # Stop a running hub daemon
  ./scripts/start.sh --stop
  ./scripts/start.sh --dev --stop
EOF
}

expand_path() {
  local raw="$1"
  case "${raw}" in
    "~")
      printf '%s\n' "${HOME}"
      ;;
    "~/"*)
      printf '%s/%s\n' "${HOME}" "${raw#~/}"
      ;;
    /*)
      printf '%s\n' "${raw}"
      ;;
    *)
      printf '%s/%s\n' "$(pwd -P)" "${raw}"
      ;;
  esac
}

is_truthy() {
  case "${1:-}" in
    1|[Tt][Rr][Uu][Ee]|[Yy][Ee][Ss]|[Oo][Nn]) return 0 ;;
    *) return 1 ;;
  esac
}

is_loopback_listen() {
  local addr="$1"
  local host="${addr%:*}"
  host="${host#[}"
  host="${host%]}"
  case "${host}" in
    ""|"127."*|"localhost"|"::1") return 0 ;;
    *) return 1 ;;
  esac
}

extract_port() {
  local raw="$1"
  # Strip scheme and path if a URL was passed.
  local hostport="${raw#*://}"
  hostport="${hostport%%/*}"
  local port="${hostport##*:}"
  case "${port}" in
    ""|*[!0-9]*) return 1 ;;
    *) printf '%s\n' "${port}" ;;
  esac
}

json_get_string() {
  local json="$1"
  local key="$2"
  if command -v jq >/dev/null 2>&1; then
    printf '%s\n' "${json}" | jq -r --arg k "${key}" '.[$k] // empty' 2>/dev/null || true
    return 0
  fi
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import json, sys
data = json.loads(sys.stdin.read())
val = data.get(sys.argv[1], "")
if isinstance(val, str):
    sys.stdout.write(val)
' "${key}" <<<"${json}" 2>/dev/null || true
    return 0
  fi
  printf '%s\n' "${json}" | sed -n "s/.*\"${key}\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" | head -n 1
}

json_get_int() {
  local json="$1"
  local key="$2"
  if command -v jq >/dev/null 2>&1; then
    printf '%s\n' "${json}" | jq -r --arg k "${key}" '.[$k] // empty' 2>/dev/null || true
    return 0
  fi
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import json, sys
data = json.loads(sys.stdin.read())
val = data.get(sys.argv[1], "")
if isinstance(val, int) and not isinstance(val, bool):
    sys.stdout.write(str(val))
' "${key}" <<<"${json}" 2>/dev/null || true
    return 0
  fi
  printf '%s\n' "${json}" | sed -n "s/.*\"${key}\"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p" | head -n 1
}

detect_tailscale_ip() {
  local ts_ip=""
  if command -v tailscale >/dev/null 2>&1; then
    ts_ip="$(tailscale ip -4 2>/dev/null | head -n 1 || true)"
  elif [[ -x "/Applications/Tailscale.app/Contents/MacOS/Tailscale" ]]; then
    ts_ip="$("/Applications/Tailscale.app/Contents/MacOS/Tailscale" ip -4 2>/dev/null | head -n 1 || true)"
  fi
  if [[ -z "${ts_ip}" ]] && command -v ifconfig >/dev/null 2>&1; then
    # Fallback: match CGNAT 100.64.0.0/10 addresses assigned to utun interfaces.
    ts_ip="$(ifconfig 2>/dev/null | awk '
      /^utun[0-9]+:/ { in_utun = 1; next }
      /^[a-zA-Z0-9]/ { in_utun = 0 }
      in_utun && $1 == "inet" {
        split($2, o, ".")
        if (o[1] == 100 && o[2] >= 64 && o[2] <= 127) {
          print $2
          exit
        }
      }
    ' || true)"
  fi
  printf '%s\n' "${ts_ip}"
}

detect_lan_ip() {
  local ip=""
  local iface=""
  if command -v route >/dev/null 2>&1 && command -v ipconfig >/dev/null 2>&1; then
    iface="$(route -n get default 2>/dev/null | awk '/interface:/ { print $2; exit }' || true)"
    if [[ -n "${iface}" ]]; then
      ip="$(ipconfig getifaddr "${iface}" 2>/dev/null || true)"
    fi
  fi
  if [[ -z "${ip}" ]] && command -v ipconfig >/dev/null 2>&1; then
    ip="$(ipconfig getifaddr en0 2>/dev/null || ipconfig getifaddr en1 2>/dev/null || true)"
  fi
  printf '%s\n' "${ip}"
}

generate_random_hex() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 32
    return 0
  fi
  if [[ -r /dev/urandom ]]; then
    od -An -N32 -tx1 /dev/urandom | tr -d ' \n'
    printf '\n'
    return 0
  fi
  die "unable to generate random remote token (neither openssl nor /dev/urandom available)"
}

ensure_remote_token() {
  local token_file="$1"
  mkdir -p "${EFFECTIVE_DATA_DIR}"
  chmod 700 "${EFFECTIVE_DATA_DIR}"

  if [[ ! -s "${token_file}" ]]; then
    local tok
    tok="$(generate_random_hex)"
    (
      umask 077
      printf '%s\n' "${tok}" >"${token_file}.tmp.$$"
      chmod 600 "${token_file}.tmp.$$"
      mv -f "${token_file}.tmp.$$" "${token_file}"
    )
    info "Created 0600 remote token at ${token_file}"
  else
    chmod 600 "${token_file}"
  fi
}

ensure_app_built() {
  local want_stamp=""
  local have_stamp=""
  local reason=""

  if [[ "${FORCE_BUILD}" -eq 1 ]]; then
    reason="--build"
  elif [[ ! -x "${NOVA_BIN}" ]]; then
    reason="Glitched Nova.app not found"
  elif [[ "${SKIP_BUILD}" -eq 0 ]]; then
    want_stamp="$(nova_repo_build_fingerprint "${REPO_ROOT}")"
    if [[ -r "${BUILD_STAMP_FILE}" ]]; then
      have_stamp="$(tr -d '[:space:]' <"${BUILD_STAMP_FILE}")"
    fi
    if [[ -z "${have_stamp}" ]]; then
      reason="missing build stamp"
    elif [[ "${have_stamp}" != "${want_stamp}" ]]; then
      reason="repo sources changed since last build"
    fi
  fi

  if [[ -n "${reason}" ]]; then
    info "Building Glitched Nova.app (${reason}) via scripts/build-macos.sh..."
    "${SCRIPT_DIR}/build-macos.sh"
    [[ -x "${NOVA_BIN}" ]] || die "expected binary not found after build: ${NOVA_BIN}"
    APP_REBUILT=1
  elif [[ -n "${have_stamp}" ]]; then
    info "Glitched Nova.app is up to date (${have_stamp:0:12})"
  fi
}

# Parse command-line options.
while [[ $# -gt 0 ]]; do
  case "$1" in
    --build)
      FORCE_BUILD=1
      SKIP_BUILD=0
      shift
      ;;
    --no-build)
      SKIP_BUILD=1
      FORCE_BUILD=0
      shift
      ;;
    --dev)
      DEV_MODE=1
      shift
      ;;
    --data-dir)
      [[ $# -ge 2 ]] || die "--data-dir requires a directory argument"
      CUSTOM_DATA_DIR="$2"
      shift 2
      ;;
    --data-dir=*)
      CUSTOM_DATA_DIR="${1#--data-dir=}"
      [[ -n "${CUSTOM_DATA_DIR}" ]] || die "--data-dir requires a non-empty directory"
      shift
      ;;
    --listen)
      [[ $# -ge 2 ]] || die "--listen requires an address argument (e.g. 0.0.0.0:3773)"
      LISTEN_ADDR="$2"
      shift 2
      ;;
    --listen=*)
      LISTEN_ADDR="${1#--listen=}"
      [[ -n "${LISTEN_ADDR}" ]] || die "--listen requires a non-empty address"
      shift
      ;;
    --remote)
      REMOTE_MODE=1
      PAIR_MODE=1
      shift
      ;;
    --pair)
      PAIR_MODE=1
      shift
      ;;
    --hub-only)
      HUB_ONLY=1
      shift
      ;;
    --stop)
      STOP_MODE=1
      shift
      ;;
    --no-pair)
      NO_PAIR=1
      shift
      ;;
    --wait)
      [[ $# -ge 2 && -n "$2" && -z "${2//[0-9]/}" ]] || die "--wait requires a number of seconds"
      START_WAIT="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf '[nova] error: unknown option: %s\n' "$1" >&2
      printf 'Run "%s --help" for usage.\n' "$0" >&2
      exit 2
      ;;
  esac
done

if [[ "${DEV_MODE}" -eq 1 ]]; then
  export NOVA_DEV=1
elif is_truthy "${NOVA_DEV:-}"; then
  DEV_MODE=1
fi

if [[ "${REMOTE_MODE}" -eq 1 && -z "${LISTEN_ADDR}" ]]; then
  LISTEN_ADDR="${DEFAULT_REMOTE_LISTEN}"
fi

# Resolve effective data directory consistently with internal/daemon/lifecycle/paths.go.
if [[ -n "${CUSTOM_DATA_DIR}" ]]; then
  CUSTOM_DATA_DIR="$(expand_path "${CUSTOM_DATA_DIR}")"
  EFFECTIVE_DATA_DIR="${CUSTOM_DATA_DIR}"
elif [[ -n "${NOVA_DATA_DIR:-}" ]]; then
  EFFECTIVE_DATA_DIR="$(expand_path "${NOVA_DATA_DIR}")"
elif [[ "${DEV_MODE}" -eq 1 ]]; then
  EFFECTIVE_DATA_DIR="${HOME}/.glitched-nova-dev"
else
  EFFECTIVE_DATA_DIR="${HOME}/.glitched-nova"
fi

# Common CLI flags passed to status/stop/pair/daemon.
# Omit --data-dir when using the default prod/dev path so novad keeps its default fixed port (28480/28481).
CLI_ARGS=()
if [[ "${DEV_MODE}" -eq 1 ]]; then
  CLI_ARGS+=("--dev")
fi
if [[ -n "${CUSTOM_DATA_DIR}" ]]; then
  CLI_ARGS+=("--data-dir" "${CUSTOM_DATA_DIR}")
fi

# Handle --stop cleanly.
if [[ "${STOP_MODE}" -eq 1 ]]; then
  if [[ ! -x "${NOVA_BIN}" ]]; then
    if [[ "${FORCE_BUILD}" -eq 1 ]]; then
      ensure_app_built
    else
      die "Glitched Nova binary not found at ${NOVA_BIN}; run with --build or build the app first"
    fi
  fi
  info "Stopping hub daemon (dataDir=${EFFECTIVE_DATA_DIR})..."
  "${NOVA_BIN}" stop ${CLI_ARGS[@]+"${CLI_ARGS[@]}"}
  exit 0
fi

# 1. Ensure Glitched Nova.app is built.
ensure_app_built

# 2. Start hub daemon detached if not already running healthy.
LOG_FILE="${EFFECTIVE_DATA_DIR}/daemon.log"
DAEMON_INFO_FILE="${EFFECTIVE_DATA_DIR}/daemon.json"
REMOTE_TOKEN_FILE="${EFFECTIVE_DATA_DIR}/remote-token"

# save_options keeps the ID of the hub's process, how its folder was chosen (which
# decides its port), and its other options, one word per line, so that update.sh can
# start the next version the same way.
save_options() {
  local file="${EFFECTIVE_DATA_DIR}/start-options" folder=()
  if [[ "${DEV_MODE}" -eq 1 ]]; then folder+=(--dev); fi
  if [[ -n "${CUSTOM_DATA_DIR}${NOVA_DATA_DIR:-}" ]]; then folder+=(--data-dir "${EFFECTIVE_DATA_DIR}"); fi
  {
    printf '%s\n' "$1" "${folder[*]-}"
    if [[ "${REMOTE_MODE}" -eq 1 ]]; then printf '%s\n' --remote; fi
    if [[ -n "${LISTEN_ADDR}" ]]; then printf '%s\n' --listen "${LISTEN_ADDR}"; fi
  } >"${file}.tmp.$$" && mv -f "${file}.tmp.$$" "${file}" || warn "couldn't save the start options for update.sh"
}

# end_child ends the hub that this script has started, and waits until it has.
end_child() {
  local i
  for ((i = 0; i < 300; i++)); do
    # Its number may be another program's by now.
    [[ "$(ps -o ppid= -p "$1" 2>/dev/null | tr -d ' ')" == "$$" ]] || return 0
    case "${i}" in
      0) kill -TERM "$1" 2>/dev/null || true ;;
      200) kill -KILL "$1" 2>/dev/null || true ;;
    esac
    sleep 0.1
  done
  warn "the new hub (pid=$1) can't be ended"
  exit 4
}

# was_ready says whether hub $1 has got ready, also if it has ended since: then
# its database can have new work. An orderly end removes daemon.json, not the log.
was_ready() {
  grep -Eq "\"pid\": *$1(,|\$)" "${DAEMON_INFO_FILE}" 2>/dev/null ||
    grep -q "listening on .*pid=$1)" "${LOG_FILE}" 2>/dev/null
}

start_hub() {
  local status_json=""
  if [[ -f "${DAEMON_INFO_FILE}" ]] && status_json="$("${NOVA_BIN}" status ${CLI_ARGS[@]+"${CLI_ARGS[@]}"} --json 2>/dev/null)"; then
    [[ -z "${START_WAIT}" ]] || die "another hub runs already"
    local running_pid running_url running_port running_build_id expected_build_id
    running_pid="$(json_get_int "${status_json}" "pid")"
    running_url="$(json_get_string "${status_json}" "httpUrl")"
    running_port="$(json_get_int "${status_json}" "port")"
    running_build_id="$(json_get_string "$(cat "${DAEMON_INFO_FILE}" 2>/dev/null || true)" "buildId")"
    expected_build_id="$(nova_exec_build_id "${NOVA_BIN}" || true)"

    local need_restart=0
    if [[ "${APP_REBUILT}" -eq 1 || "${FORCE_BUILD}" -eq 1 ]]; then
      need_restart=1
    elif [[ -n "${expected_build_id}" && -n "${running_build_id}" && "${running_build_id}" != "${expected_build_id}" ]]; then
      need_restart=1
    fi

    if [[ "${need_restart}" -eq 1 ]]; then
      info "Restarting hub daemon to run latest binary (stopping pid=${running_pid:-?}, dataDir=${EFFECTIVE_DATA_DIR})..."
      "${NOVA_BIN}" stop ${CLI_ARGS[@]+"${CLI_ARGS[@]}"} || warn "failed to stop previous hub daemon cleanly; attempting restart"
      local stop_wait=0
      while [[ -f "${DAEMON_INFO_FILE}" && "${stop_wait}" -lt 20 ]]; do
        sleep 0.1
        stop_wait=$((stop_wait + 1))
      done
    else
      info "Hub daemon already running (pid=${running_pid:-?}, url=${running_url:-unknown}, dataDir=${EFFECTIVE_DATA_DIR})"
      if [[ -n "${LISTEN_ADDR}" ]]; then
        local wanted_port=""
        wanted_port="$(extract_port "${LISTEN_ADDR}" || true)"
        if [[ -n "${wanted_port}" && -n "${running_port}" && "${wanted_port}" != "${running_port}" ]]; then
          warn "running hub is on port ${running_port}, not requested --listen ${LISTEN_ADDR}; run with --stop first to rebind"
        elif [[ "${REMOTE_MODE}" -eq 1 ]]; then
          warn "hub was already running; if it was started loopback-only, run with --stop first and re-run with --remote"
        fi
      fi
      return 0
    fi
  fi

  mkdir -p "${EFFECTIVE_DATA_DIR}"
  chmod 700 "${EFFECTIVE_DATA_DIR}"

  local daemon_args=()
  if [[ ${#CLI_ARGS[@]} -gt 0 ]]; then
    daemon_args+=("${CLI_ARGS[@]}")
  fi
  if [[ -n "${LISTEN_ADDR}" ]]; then
    daemon_args+=("--listen" "${LISTEN_ADDR}")
  fi
  if [[ "${REMOTE_MODE}" -eq 1 ]]; then
    ensure_remote_token "${REMOTE_TOKEN_FILE}"
    daemon_args+=("--remote-token-file" "${REMOTE_TOKEN_FILE}")
  fi

  info "Starting hub daemon (dataDir=${EFFECTIVE_DATA_DIR}${LISTEN_ADDR:+, listen=${LISTEN_ADDR}})..."
  nohup "${NOVA_BIN}" daemon ${daemon_args[@]+"${daemon_args[@]}"} >>"${LOG_FILE}" 2>&1 </dev/null &
  local daemon_pid=$!
  disown "${daemon_pid}" 2>/dev/null || true

  local attempt=0
  local max_attempts=40
  if [[ -n "${START_WAIT}" ]]; then max_attempts=$((START_WAIT * 4)); fi
  while [[ "${attempt}" -lt "${max_attempts}" ]]; do
    if [[ -f "${DAEMON_INFO_FILE}" ]] && status_json="$("${NOVA_BIN}" status ${CLI_ARGS[@]+"${CLI_ARGS[@]}"} --json 2>/dev/null)"; then
      local ready_pid ready_url
      ready_pid="$(json_get_int "${status_json}" "pid")"
      ready_url="$(json_get_string "${status_json}" "httpUrl")"
      if [[ "${ready_pid}" == "${daemon_pid}" ]]; then
        save_options "${daemon_pid}"
      elif [[ -n "${START_WAIT}" ]]; then
        end_child "${daemon_pid}"
        die "another hub (pid=${ready_pid:-?}) answers instead of the new one"
      fi
      info "Hub daemon ready (pid=${ready_pid:-${daemon_pid}}, url=${ready_url:-unknown})"
      return 0
    fi

    if ! kill -0 "${daemon_pid}" 2>/dev/null; then
      # Re-check status once in case another instance won the lock.
      if [[ -z "${START_WAIT}" && -f "${DAEMON_INFO_FILE}" ]] && status_json="$("${NOVA_BIN}" status ${CLI_ARGS[@]+"${CLI_ARGS[@]}"} --json 2>/dev/null)"; then
        local ready_pid ready_url
        ready_pid="$(json_get_int "${status_json}" "pid")"
        ready_url="$(json_get_string "${status_json}" "httpUrl")"
        info "Hub daemon ready (pid=${ready_pid:-?}, url=${ready_url:-unknown})"
        return 0
      fi
      printf '[nova] error: hub daemon exited before becoming healthy (log: %s)\n' "${LOG_FILE}" >&2
      if [[ -f "${LOG_FILE}" ]]; then
        printf '%s\n' '--- daemon.log (tail) ---' >&2
        tail -n 40 "${LOG_FILE}" >&2 || true
        printf '%s\n' '-------------------------' >&2
      fi
      if [[ -n "${START_WAIT}" ]] && was_ready "${daemon_pid}"; then exit 3; fi
      exit 1
    fi

    sleep 0.25
    attempt=$((attempt + 1))
  done

  printf '[nova] error: hub daemon did not report healthy within %ss (log: %s)\n' "$((max_attempts / 4))" "${LOG_FILE}" >&2
  if [[ -n "${START_WAIT}" ]]; then end_child "${daemon_pid}"; fi
  if [[ -f "${LOG_FILE}" ]]; then
    printf '%s\n' '--- daemon.log (tail) ---' >&2
    tail -n 40 "${LOG_FILE}" >&2 || true
    printf '%s\n' '-------------------------' >&2
  fi
  if [[ -n "${START_WAIT}" ]] && was_ready "${daemon_pid}"; then exit 3; fi
  exit 1
}

print_pairing_info() {
  local pair_json=""
  pair_json="$("${NOVA_BIN}" pair ${CLI_ARGS[@]+"${CLI_ARGS[@]}"} --json)" \
    || die "failed to generate pairing code"

  local code expires_at host_id local_addr ts_addr
  code="$(json_get_string "${pair_json}" "code")"
  expires_at="$(json_get_string "${pair_json}" "expiresAt")"
  host_id="$(json_get_string "${pair_json}" "hostId")"
  local_addr="$(json_get_string "${pair_json}" "localAddress")"
  ts_addr="$(json_get_string "${pair_json}" "tailscaleAddress")"

  local port=""
  if [[ -n "${local_addr}" ]]; then
    port="$(extract_port "${local_addr}" || true)"
  fi
  if [[ -z "${port}" && -n "${LISTEN_ADDR}" ]]; then
    port="$(extract_port "${LISTEN_ADDR}" || true)"
  fi

  local ts_ip="" lan_ip=""
  ts_ip="$(detect_tailscale_ip || true)"
  lan_ip="$(detect_lan_ip || true)"

  printf '\n'
  printf '=== Glitched Nova Pairing ===\n'
  printf '  Pairing code: %s\n' "${code}"
  if [[ -n "${expires_at}" ]]; then
    printf '  Expires at:   %s\n' "${expires_at}"
  fi
  if [[ -n "${host_id}" ]]; then
    printf '  Host ID:      %s\n' "${host_id}"
  fi
  if [[ -n "${local_addr}" ]]; then
    printf '  Local URL:    %s\n' "${local_addr}"
  fi
  if [[ -n "${ts_addr}" ]]; then
    printf '  Tailscale:    %s\n' "${ts_addr}"
  fi
  if [[ "${REMOTE_MODE}" -eq 1 ]] || { [[ -n "${LISTEN_ADDR}" ]] && ! is_loopback_listen "${LISTEN_ADDR}"; }; then
    if [[ -n "${ts_ip}" && -n "${port}" ]]; then
      local ts_ip_url="http://${ts_ip}:${port}"
      if [[ "${ts_ip_url}" != "${ts_addr}" ]]; then
        printf '  Tailscale IP: %s\n' "${ts_ip_url}"
      fi
    fi
    if [[ -n "${lan_ip}" && -n "${port}" ]]; then
      printf '  LAN URL:      http://%s:%s\n' "${lan_ip}" "${port}"
    fi
  fi
  if [[ "${REMOTE_MODE}" -eq 1 ]]; then
    printf '  Remote token: %s\n' "${REMOTE_TOKEN_FILE}"
  fi
  printf '=============================\n\n'
}

restart_stale_prod_gui() {
  local pids=()
  local pid cmd
  while IFS= read -r pid; do
    [[ -n "${pid}" ]] || continue
    cmd="$(ps -p "${pid}" -o command= 2>/dev/null || true)"
    # Match only the default GUI process for this bundle, never the daemon or --dev/--data-dir instances.
    if [[ "${cmd}" == "${NOVA_BIN}" ]]; then
      pids+=("${pid}")
    fi
  done < <(pgrep -f "${NOVA_BIN}" 2>/dev/null || true)

  if [[ ${#pids[@]} -eq 0 ]]; then
    return 0
  fi

  info "Restarting running Glitched Nova GUI to load rebuilt app (pid=${pids[*]})..."
  kill -TERM "${pids[@]}" 2>/dev/null || true
  local wait_i=0
  while [[ "${wait_i}" -lt 30 ]]; do
    local alive=0
    for pid in "${pids[@]}"; do
      if kill -0 "${pid}" 2>/dev/null; then
        alive=1
        break
      fi
    done
    [[ "${alive}" -eq 0 ]] && break
    sleep 0.1
    wait_i=$((wait_i + 1))
  done
}

launch_gui() {
  if [[ "${DEV_MODE}" -eq 0 && -z "${CUSTOM_DATA_DIR}" ]]; then
    if [[ "${APP_REBUILT}" -eq 1 ]]; then
      restart_stale_prod_gui
    fi
    info "Launching Glitched Nova GUI (${APP_BUNDLE})..."
    if command -v open >/dev/null 2>&1; then
      open "${APP_BUNDLE}"
      return 0
    fi
  fi

  local gui_args=()
  if [[ "${DEV_MODE}" -eq 1 ]]; then
    gui_args+=("--dev")
  fi
  if [[ -n "${CUSTOM_DATA_DIR}" ]]; then
    gui_args+=("--data-dir" "${CUSTOM_DATA_DIR}")
  fi

  local gui_desc="default"
  if [[ ${#gui_args[@]} -gt 0 ]]; then
    gui_desc="${gui_args[*]}"
  fi
  local gui_log="${EFFECTIVE_DATA_DIR}/gui.log"
  info "Launching Glitched Nova GUI directly (${gui_desc})..."
  nohup "${NOVA_BIN}" ${gui_args[@]+"${gui_args[@]}"} >>"${gui_log}" 2>&1 </dev/null &
  disown "$!" 2>/dev/null || true
}

start_hub

if [[ "${PAIR_MODE}" -eq 1 && "${NO_PAIR}" -eq 0 ]]; then
  print_pairing_info
fi

if [[ "${HUB_ONLY}" -eq 0 ]]; then
  launch_gui
fi
