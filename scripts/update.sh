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
LOG="${REPO}/build/update.log"

DATA=""
DIR_OPTS=()  # which hub
OPTIONS=()   # how it was started, besides
WANTED="stable"
BACKUP=""    # the copy of the database
APP_WAS_OPEN=0
SWAPPED=0

# shellcheck source=scripts/build-fingerprint.sh
source "${REPO}/scripts/build-fingerprint.sh"

info() { printf '[update] %s\n' "$*"; }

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
    ${DIR_OPTS[@]+"${DIR_OPTS[@]}"} ${OPTIONS[@]+"${OPTIONS[@]}"}
}

# runs_this says whether the hub that answers is the one in BIN.
runs_this() {
  local url got
  url="$(nova status --json 2>/dev/null | field httpUrl)" || return 1
  got="$(curl -fsS --noproxy '*' --retry 3 --max-time 10 "${url}/healthz" 2>/dev/null | field buildId)" || return 1
  [[ "${got}" == "$(nova_exec_build_id "${BIN}")" ]]
}

# database_in_use is about others than process $1. An error of lsof counts too.
database_in_use() {
  [[ -f "${DATA}/nova.sqlite" ]] || return 1
  local users
  users="$(lsof -w -t -- "${DATA}/nova.sqlite" 2>&1)" || true
  [[ -n "${users}" ]] && grep -qvx "${1:-none}" <<<"${users}"
}

# read_options finds out how the hub was started, or fails.
read_options() {
  local pid="$1" line port=28480
  case "${DIR_OPTS[*]-}" in *--data-dir*) port=0 ;; --dev) port=28481 ;; esac
  if [[ -n "${pid}" && "$(head -n 1 "${DATA}/start-options" 2>/dev/null)" != "${pid}" ]]; then
    # The app starts a hub without options.
    [[ "$(ps -ww -o command= -p "${pid}")" == "${BIN} daemon --data-dir ${DATA} --port ${port}" ]]
    return
  fi
  [[ -f "${DATA}/start-options" && "$(sed -n 2p "${DATA}/start-options")" == "${DIR_OPTS[*]-}" ]] || return 1
  while IFS= read -r line; do OPTIONS+=("${line}"); done < <(tail -n +3 "${DATA}/start-options")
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
# starts a hub by itself when its own disappears, and without --remote. One that
# start.sh hasn't opened has a "?", unless it clearly has another folder.
app_pids() {
  ps -axww -o pid=,command= | BIN="${BIN}" DATA="${DATA}" OPTS="${DIR_OPTS[*]+ ${DIR_OPTS[*]}}" awk '
    { pid = $1; sub(/^ *[0-9]+ /, "") }
    index($0, ENVIRON["BIN"]) != 1 { next }
    { opts = substr($0, length(ENVIRON["BIN"]) + 1) }
    opts == ENVIRON["OPTS"] { print pid; next }
    opts ~ /^ -/ && (opts !~ /^( --dev)?( --data-dir \/.*)?$/ || index(opts " ", " --data-dir " ENVIRON["DATA"] " ")) { print "?" pid }'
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

checkout_old() { git -C "${REPO}" checkout -q --no-overwrite-ignore "${OLD_REF}"; }

# quoted is the folder's options and $@, for the user to paste.
quoted() { printf ' %q' ${DIR_OPTS[@]+"${DIR_OPTS[@]}"} "$@" | sed "s/ ''\$//"; }

# go_back ends with a running hub, whatever failed. $2 is start.sh's exit code. It
# returns 0 if the new version runs after all.
go_back() {
  local why="$1" i note=""
  if [[ "${2:-0}" -eq 4 ]]; then
    info "Update failed: the new hub hangs and can't be ended, so nothing was put back. Restart this Mac, then run ./scripts/start.sh$(quoted ${OPTIONS[@]+"${OPTIONS[@]}"}). The database from before is in ${BACKUP}."
    return 1
  fi
  if [[ "${SWAPPED}" -eq 1 ]]; then
    # Once it was ready, the database can have new work.
    if [[ "${2:-0}" -eq 3 ]]; then
      info "The new hub ended. Starting it again..."
      start_hub && return 0
      [[ "$?" -ne 4 ]] || { go_back "${why}" 4; return; }
    fi
    if nova status >/dev/null 2>&1; then
      # An app that was opened meanwhile, say, has started it.
      info "${why}. Another hub has started, so $(describe HEAD) stays. The database from before is in ${BACKUP}. To have your options again, run ./scripts/start.sh --stop$(quoted) and then ./scripts/start.sh$(quoted ${OPTIONS[@]+"${OPTIONS[@]}"})"
      return 1
    fi
  fi
  info "${why}. Going back to $(describe "${OLD}")..."
  if [[ "${SWAPPED}" -eq 1 ]]; then
    if database_in_use; then
      note=" Another program uses the database, so that was left as it is. A copy from before is in ${BACKUP}."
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
  info "Update failed, and NO HUB RUNS: ${why}.${note} See ${DATA}/daemon.log, then run ./scripts/start.sh$(quoted ${OPTIONS[@]+"${OPTIONS[@]}"})"
  return 1
}

# replace does all that needs the hub to be stopped.
replace() {
  info "Stopping the hub..."
  nova stop || { go_back "the hub didn't stop"; return; }
  ! database_in_use || { go_back "another program uses ${DATA}/nova.sqlite"; return; }
  info "Copying the database..."
  copy_database || { go_back "the database couldn't be copied"; return; }
  SWAPPED=1
  mv "${APP}" "${OLD_APP}" && mv "${NEXT_APP}" "${APP}" || { go_back "the new app couldn't be put in place"; return; }
  start_hub || go_back "the new version didn't start" "$?" || return
  # It was ready, so from here on the database can have new work in it.

  # Two copies stay, and each with a "failed" one, which may have work in it.
  find "${DATA}/backups" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sed "s|.*/||" | grep -E '^[0-9]{8}T[0-9]{6}Z-' | sort -r | tail -n +3 | while IFS= read -r old; do
    [[ -d "${DATA}/backups/${old}/failed" ]] || rm -rf -- "${DATA}/backups/${old}"
  done || true
  open_app
  local res="${APP}/Contents/Resources" behind
  behind="$(query "SELECT count(*) FROM hosts WHERE enabled = 1 AND json_extract(sandbox_json, '\$.sandboxState') = 'running'
    AND build_id NOT IN ('', '$(nova_exec_build_id "${res}/novad-linux-amd64")', '$(nova_exec_build_id "${res}/novad-linux-arm64")')")" || behind=0
  [[ "${behind:-0}" -eq 0 ]] || info "${behind} running sandbox(es) keep the old version until they are stopped and started."
  info "Nova now runs $(describe HEAD)."
}

main() {
  local commit runs cards hub pid rc tool dev="" dir="${NOVA_DATA_DIR:-}"
  case "${NOVA_DEV:-}" in 1|[Tt][Rr][Uu][Ee]|[Yy][Ee][Ss]|[Oo][Nn]) dev=1 ;; esac
  unset NOVA_DEV NOVA_DATA_DIR # it gives them as options
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      --dev) dev=1; shift ;;
      --data-dir) [[ $# -ge 2 ]] || die "--data-dir needs a folder"; dir="$2"; shift 2 ;;
      -*) die "unknown option $1" ;;
      *) WANTED="$1"; shift ;;
    esac
  done
  DATA="${HOME}/.glitched-nova${dev:+-dev}"
  [[ -z "${dev}" ]] || DIR_OPTS=(--dev)
  if [[ -n "${dir}" ]]; then
    DATA="$(cd "${dir}" 2>/dev/null && pwd)" || die "there is no folder ${dir}"
    DIR_OPTS+=(--data-dir "${DATA}")
  fi

  # 1. What could go wrong is looked at first.
  for tool in git lsof curl sqlite3; do
    command -v "${tool}" >/dev/null 2>&1 || die "${tool} is missing"
  done
  [[ -x "${BIN}" ]] || die "Nova isn't built here yet. Start it once with ./scripts/start.sh"
  mkdir "${LOCK}" 2>/dev/null || die "another update runs. If none does, one was cut off: remove ${LOCK}"
  trap 'rmdir "${LOCK}"' EXIT

  [[ -z "$(git -C "${REPO}" status --porcelain --untracked-files=no)" ]] ||
    die "these files have local changes. Commit them to a branch or undo them:
$(git -C "${REPO}" status --short --untracked-files=no)"
  OLD="$(git -C "${REPO}" rev-parse HEAD)"
  OLD_REF="$(git -C "${REPO}" symbolic-ref -q --short HEAD || printf '%s' "${OLD}")"
  [[ -n "$(git -C "${REPO}" for-each-ref --count=1 --contains "${OLD}")" ]] ||
    die "no branch has the commit that is checked out. Give it one with: git branch my-changes"

  if [[ "${WANTED}" == stable ]]; then
    commit="$(git -C "${REPO}" ls-remote origin refs/heads/stable)" || die "the new version couldn't be fetched"
    [[ -n "${commit}" ]] || die "there is no released version yet"
    git -C "${REPO}" fetch -q origin +refs/heads/stable:refs/remotes/origin/stable || die "the new version couldn't be fetched"
    commit="$(git -C "${REPO}" rev-parse refs/remotes/origin/stable)"
  else
    git -C "${REPO}" fetch -q origin || die "the new version couldn't be fetched"
    commit="$(git -C "${REPO}" rev-parse -q --verify "refs/remotes/origin/${WANTED}^{commit}" ||
      git -C "${REPO}" rev-parse -q --verify "${WANTED}^{commit}")" || die "there is no version \"${WANTED}\""
  fi
  if [[ "${commit}" == "${OLD}" ]] && runs_this &&
    [[ "$(cat "${APP}/Contents/Resources/.build-stamp" 2>/dev/null)" == "$(nova_repo_build_fingerprint "${REPO}")" ]]; then
    info "Nova already runs $(describe "${OLD}")."
    exit 0
  fi
  git -C "${REPO}" merge-base --is-ancestor "${OLD}" "${commit}" ||
    die "$(describe "${commit}") doesn't have all that is in $(describe "${OLD}"), and an older version can't use a newer database"
  hub="$(nova status --json 2>/dev/null | field pid)" || hub=""
  { [[ -z "${hub}" ]] || runs_this; } && read_options "${hub}" ||
    die "it isn't known how this hub was started. Stop it with ./scripts/start.sh --stop, start it once with ./scripts/start.sh and your options, and try again"
  check_space

  # 2. Build beside the version that runs.
  info "Updating from $(describe "${OLD}") to $(describe "${commit}")"
  info "Building it. Nova goes on meanwhile..."
  if [[ -f "${NEXT}/.git" ]]; then
    git -C "${NEXT}" checkout -q --no-overwrite-ignore --detach "${commit}" && [[ -z "$(git -C "${NEXT}" status --porcelain)" ]] ||
      die "${NEXT} has changes. That folder is for building only"
  else
    git -C "${REPO}" worktree add -q --force --detach "${NEXT}" "${commit}" || die "${NEXT} couldn't be made"
  fi
  "${NEXT}/scripts/build-macos.sh" || die "the build failed"
  "${NEXT_APP}/Contents/MacOS/Glitched Nova" version || die "the new version doesn't run on this Mac"
  [[ "$(app_pids)" != *"?"* ]] || die "the app was opened in an unusual way. Close it, and try again"
  check_space # The build took some.
  rm -rf -- "${OLD_APP}"
  [[ "$(nova status --json 2>/dev/null | field pid)" == "${hub}" ]] || die "the hub was started or stopped meanwhile. Try again"
  ! database_in_use "${hub}" || die "another program uses ${DATA}/nova.sqlite"

  # 3. Replace it. From here on it goes to its end.
  trap 'info "Too late to stop, this takes a moment..."' INT TERM HUP
  git -C "${REPO}" checkout -q --no-overwrite-ignore --detach "${commit}" || die "the clone couldn't be brought to the new version"
  runs="$(nova status --json 2>/dev/null | field activeRuns)" || runs=0
  cards="$(query "SELECT count(*) FROM runtime_requests WHERE status = 'pending'")" || cards=0
  if [[ "${runs:-0}" -gt 0 || "${cards:-0}" -gt 0 ]]; then
    info "${runs:-0} turn(s) run on this hub and will be aborted. ${cards:-0} card(s) are open; you can still answer questions afterwards."
  fi
  if ! quit_app; then
    checkout_old || true
    die "the app didn't close"
  fi
  # In a process group of its own and with a log for its output, neither Ctrl-C nor
  # a closed terminal reaches it. It has the lock from now on.
  : >"${LOG}"
  tail -f "${LOG}" &
  tool=$!
  trap - EXIT
  set -m
  (trap 'rmdir "${LOCK}"' EXIT; replace) </dev/null >"${LOG}" 2>&1 &
  pid=$!
  set +m
  while :; do
    rc=0
    wait "${pid}" || rc=$?
    kill -0 "${pid}" 2>/dev/null || break
  done
  sleep 1 # for tail
  kill "${tool}" 2>/dev/null || true
  exit "${rc}"
}

main "$@"
