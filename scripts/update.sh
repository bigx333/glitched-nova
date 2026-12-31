#!/usr/bin/env bash
# Updates Nova on this Mac: builds the wanted version while the hub still runs,
# stops the hub, copies its database, and starts the new version with the options
# of the last start. If that fails, the old version and its database come back.
#
# The wanted version is the branch "stable". Only on the Captain's word does a
# crew thread fast-forward it, after a release check. Whoever can push to it runs
# code with the user's rights on their Mac.
#
# It has to work with macOS's own bash 3.2 and tools.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
APP="${REPO}/build/darwin-arm64/Glitched Nova.app"
BIN="${APP}/Contents/MacOS/Glitched Nova"
NEXT="${REPO}/build/update" # a worktree, to build in
NEXT_APP="${NEXT}/build/darwin-arm64/Glitched Nova.app"
OLD_APP="${REPO}/build/previous.app"
LOCK="${REPO}/build/update.lock"

DATA="${HOME}/.glitched-nova"
DIR_OPTS=()  # which hub
OPTIONS=()   # how it was started
WANTED="stable"
BACKUP=""    # the copy of the database
APP_WAS_OPEN=0
SWAPPED=0

# shellcheck source=scripts/build-fingerprint.sh
source "${REPO}/scripts/build-fingerprint.sh"

# The terminal may be closed by now.
info() { printf '[update] %s\n' "$*" 2>/dev/null || true; }

# die is for before the hub is stopped.
die() {
  printf '[update] Nothing was updated: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: ./scripts/update.sh [commit] [--dev | --data-dir <dir>]

Update Nova to the tested version (the branch "stable"), or to a commit, and
restart it with the options of its last start. If the hub and the app are on two
Macs, run it on the hub's first.
EOF
}

describe() { git -C "${REPO}" log -1 --format='%h (%cd)' --date=short "$1"; }

# field reads a value from JSON.
field() { sed -n "s/.*\"$1\": *\"\{0,1\}\([^\",}]*\).*/\1/p" | head -n 1; }

nova() { "${BIN}" "$1" ${DIR_OPTS[@]+"${DIR_OPTS[@]}"} ${2+"$2"}; }

start_hub() {
  "${REPO}/scripts/start.sh" --no-build --hub-only --no-pair --wait "${NOVA_UPDATE_WAIT:-600}" \
    ${OPTIONS[@]+"${OPTIONS[@]}"}
}

# runs_this says whether the hub that answers is the one in BIN.
runs_this() {
  local url got
  url="$(nova status --json 2>/dev/null | field httpUrl)" || return 1
  got="$(curl -fsS --noproxy '*' --retry 3 --max-time 10 "${url}/healthz" 2>/dev/null | field buildId)" || return 1
  [[ "${got}" == "$(nova_exec_build_id "${BIN}")" ]]
}

database_in_use() {
  [[ -n "$(lsof -t -- "${DATA}/nova.sqlite" 2>/dev/null)" ]]
}

query() { sqlite3 -readonly "${DATA}/nova.sqlite" "$1" 2>/dev/null; }

check_space() {
  [[ -f "${DATA}/nova.sqlite" ]] || return 0
  local need free
  need="$(du -ck "${DATA}/nova.sqlite"* | awk 'END { print $1 }')"
  free="$(df -Pk "${DATA}" | awk 'END { print $4 }')"
  [[ "${free}" -gt "${need}" ]] ||
    die "a copy of the database needs $((need / 1024 + 1)) MB, and only $((free / 1024)) MB are free"
}

# app_pids lists this clone's app, if it uses this hub's data folder. An open app
# starts a hub by itself when its own disappears, and without --remote.
app_pids() {
  ps -axww -o pid=,command= |
    WANT="${BIN}${DIR_OPTS[*]+ ${DIR_OPTS[*]}}" awk '{ pid = $1; sub(/^ *[0-9]+ /, ""); if ($0 == ENVIRON["WANT"]) print pid }'
}

quit_app() {
  local pids i
  pids="$(app_pids)"
  [[ -n "${pids}" ]] || return 0
  APP_WAS_OPEN=1
  info "Closing the app..."
  # shellcheck disable=SC2086
  kill -TERM ${pids} 2>/dev/null || true
  for ((i = 0; i < 100; i++)); do
    [[ -n "$(app_pids)" ]] || return 0
    sleep 0.1
  done
  return 1
}

open_app() {
  [[ "${APP_WAS_OPEN}" -eq 1 ]] || return 0
  "${REPO}/scripts/start.sh" --no-build ${DIR_OPTS[@]+"${DIR_OPTS[@]}"} >/dev/null 2>&1 ||
    info "The app didn't open. Open it yourself."
}

# copy_database needs a stopped hub. On APFS, cp -c takes no time and no space.
copy_database() {
  [[ -f "${DATA}/nova.sqlite" ]] || return 0
  local dir f
  dir="${DATA}/backups/$(date -u +%Y%m%dT%H%M%SZ)-$(git -C "${REPO}" rev-parse --short "${OLD}")"
  (umask 077 && mkdir -p "${DATA}/backups" && mkdir "${dir}") || return 1
  for f in nova.sqlite nova.sqlite-wal; do
    [[ -f "${DATA}/${f}" ]] || continue
    cp -c "${DATA}/${f}" "${dir}/${f}" 2>/dev/null || cp "${DATA}/${f}" "${dir}/${f}" || return 1
    cmp -s "${DATA}/${f}" "${dir}/${f}" || return 1
  done
  BACKUP="${dir}"
}

# restore_database keeps what the new version made of the database, in "failed".
restore_database() {
  [[ -n "${BACKUP}" ]] || return 0
  local f
  mkdir -p "${BACKUP}/failed" || return 1
  for f in nova.sqlite-shm nova.sqlite-wal nova.sqlite; do
    [[ ! -f "${DATA}/${f}" ]] || mv "${DATA}/${f}" "${BACKUP}/failed/${f}" || return 1
  done
  for f in nova.sqlite-wal nova.sqlite; do
    [[ ! -f "${BACKUP}/${f}" ]] || mv "${BACKUP}/${f}" "${DATA}/${f}" || return 1
  done
}

checkout_old() { git -C "${REPO}" checkout -q "${OLD_REF}"; }

# go_back ends with a running hub, whatever failed.
go_back() {
  local why="$1" i note=""
  info "${why}. Going back to $(describe "${OLD}")..."
  if [[ "${SWAPPED}" -eq 1 ]]; then
    if database_in_use; then
      note=" Another Nova uses the database, so that was left as it is. A copy from before is in ${BACKUP}."
    elif ! restore_database; then
      note=" The database couldn't be put back. Its copy is in ${BACKUP}."
    fi
    if [[ -d "${OLD_APP}" ]]; then
      { [[ ! -d "${APP}" ]] || mv "${APP}" "${NEXT_APP}"; } && mv "${OLD_APP}" "${APP}" ||
        note="${note} The old app is in ${OLD_APP}."
    fi
  fi
  checkout_old || note="${note} The clone couldn't be set back to ${OLD_REF}."
  # The old hub may still be on its way out.
  for ((i = 0; i < 5; i++)); do
    if nova status >/dev/null 2>&1 || start_hub; then
      if runs_this; then
        info "Update failed, Nova still runs $(describe "${OLD}"): ${why}.${note}"
      else
        info "Update failed, and a hub of another version runs: ${why}.${note}"
      fi
      open_app
      return 1
    fi
    sleep 5
  done
  info "Update failed, and NO HUB RUNS: ${why}.${note} See ${DATA}/daemon.log, then run ./scripts/start.sh ${OPTIONS[*]-}"
  return 1
}

# replace does all that needs the hub to be stopped.
replace() {
  info "Stopping the hub..."
  nova stop || { go_back "the hub didn't stop"; return 1; }
  ! database_in_use || { go_back "another program uses ${DATA}/nova.sqlite"; return 1; }
  info "Copying the database..."
  copy_database || { go_back "the database couldn't be copied"; return 1; }
  SWAPPED=1
  mv "${APP}" "${OLD_APP}" && mv "${NEXT_APP}" "${APP}" || { go_back "the new app couldn't be put in place"; return 1; }
  start_hub || { go_back "the new version didn't start"; return 1; }
  runs_this || { go_back "the hub that answers isn't the new version"; return 1; }

  # Two copies stay.
  find "${DATA}/backups" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sed "s|.*/||" | grep -E '^[0-9]{8}T[0-9]{6}Z-' | sort -r | tail -n +3 | while IFS= read -r old; do
    rm -rf -- "${DATA}/backups/${old}"
  done || true
  open_app
  local res="${APP}/Contents/Resources" behind
  behind="$(query "SELECT count(*) FROM hosts WHERE enabled = 1 AND json_extract(sandbox_json, '\$.sandboxState') = 'running'
    AND build_id NOT IN ('', '$(nova_exec_build_id "${res}/novad-linux-amd64")', '$(nova_exec_build_id "${res}/novad-linux-arm64")')")" || behind=0
  [[ "${behind:-0}" -eq 0 ]] || info "${behind} running sandbox(es) keep the old version until they are stopped and started."
  info "Nova now runs $(describe HEAD)."
}

main() {
  local commit f runs cards pid rc
  unset NOVA_DEV NOVA_DATA_DIR # the options say it
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      --dev) DATA="${HOME}/.glitched-nova-dev"; DIR_OPTS=(--dev); shift ;;
      --data-dir)
        [[ $# -ge 2 && -d "$2" ]] || die "--data-dir needs the folder of a hub"
        DATA="$(cd "$2" && pwd -P)"; DIR_OPTS=(--data-dir "${DATA}"); shift 2 ;;
      -*) die "unknown option $1" ;;
      *) WANTED="$1"; shift ;;
    esac
  done

  # 1. What could go wrong is looked at first.
  for f in git lsof curl sqlite3; do
    command -v "${f}" >/dev/null 2>&1 || die "${f} is missing"
  done
  [[ -x "${BIN}" && -f "${DATA}/start-options" ]] ||
    die "it isn't known how this hub was started. Stop it with ./scripts/start.sh --stop, start it once with ./scripts/start.sh and your options, and try again"
  while IFS= read -r f; do OPTIONS+=("${f}"); done <"${DATA}/start-options"
  if ! mkdir "${LOCK}" 2>/dev/null; then
    pid="$(cat "${LOCK}/pid" 2>/dev/null || true)"
    [[ -z "${pid}" ]] || ! kill -0 "${pid}" 2>/dev/null || die "another update runs (process ${pid})"
  fi
  printf '%s\n' "$$" >"${LOCK}/pid"
  trap 'rm -f "${LOCK}/pid"; rmdir "${LOCK}" 2>/dev/null || true' EXIT

  [[ -z "$(git -C "${REPO}" status --porcelain --untracked-files=no)" ]] ||
    die "these files have local changes. Commit them to a branch or undo them:
$(git -C "${REPO}" status --short --untracked-files=no)"
  OLD="$(git -C "${REPO}" rev-parse HEAD)"
  OLD_REF="$(git -C "${REPO}" symbolic-ref -q --short HEAD || printf '%s' "${OLD}")"
  [[ -n "$(git -C "${REPO}" for-each-ref --count=1 --contains "${OLD}")" ]] ||
    die "no branch has the commit that is checked out. Give it one with: git branch my-changes"

  git -C "${REPO}" fetch -q origin || die "the new version couldn't be fetched"
  commit="$(git -C "${REPO}" rev-parse -q --verify "refs/remotes/origin/${WANTED}^{commit}" ||
    git -C "${REPO}" rev-parse -q --verify "${WANTED}^{commit}")" || die "there is no version \"${WANTED}\""
  if [[ "${commit}" == "${OLD}" ]] && runs_this &&
    [[ "$(cat "${APP}/Contents/Resources/.build-stamp" 2>/dev/null)" == "$(nova_repo_build_fingerprint "${REPO}")" ]]; then
    info "Nova already runs $(describe "${OLD}")."
    exit 0
  fi
  git -C "${REPO}" merge-base --is-ancestor "${OLD}" "${commit}" ||
    die "$(describe "${commit}") doesn't have all that is in $(describe "${OLD}"), and an older version can't use a newer database"
  # Git replaces ignored files without asking.
  while IFS= read -r f; do
    [[ ! -e "${REPO}/${f}" && ! -L "${REPO}/${f}" ]] || die "the new version would overwrite your file ${f}"
  done < <(git -C "${REPO}" -c core.quotePath=false diff --name-only --no-renames --diff-filter=A "${OLD}" "${commit}")
  check_space

  # 2. Build beside the version that runs.
  info "Updating from $(describe "${OLD}") to $(describe "${commit}")"
  info "Building it. Nova goes on meanwhile..."
  if [[ -f "${NEXT}/.git" ]]; then
    git -C "${NEXT}" checkout -q --force --detach "${commit}" || die "${NEXT} couldn't be brought to the new version"
  else
    git -C "${REPO}" worktree prune
    git -C "${REPO}" worktree add -q --detach "${NEXT}" "${commit}" || die "${NEXT} couldn't be made"
  fi
  "${NEXT}/scripts/build-macos.sh" || die "the build failed"
  "${NEXT_APP}/Contents/MacOS/Glitched Nova" version || die "the new version doesn't run on this Mac"
  check_space # The build took some.
  rm -rf -- "${OLD_APP}"

  # 3. Replace it. From here on it goes to its end.
  trap 'info "Too late to stop, this takes a moment..."' INT TERM HUP
  git -C "${REPO}" checkout -q --detach "${commit}" || die "the clone couldn't be brought to the new version"
  runs="$(nova status --json 2>/dev/null | field activeRuns)" || runs=0
  cards="$(query "SELECT count(*) FROM runtime_requests WHERE status = 'pending'")" || cards=0
  if [[ "${runs:-0}" -gt 0 || "${cards:-0}" -gt 0 ]]; then
    info "${runs:-0} turn(s) run on this hub and will be aborted. ${cards:-0} card(s) are open; you can still answer questions afterwards."
  fi
  if ! quit_app; then
    checkout_old || true
    die "the app didn't close"
  fi
  # In a process group of its own, Ctrl-C or a closed terminal doesn't reach it.
  set -m
  replace </dev/null &
  pid=$!
  set +m
  while :; do
    rc=0
    wait "${pid}" || rc=$?
    kill -0 "${pid}" 2>/dev/null || break
  done
  exit "${rc}"
}

main "$@"
