#!/usr/bin/env bash
# Test several approved pull requests together on GitHub, as main would be with them.
#
#   scripts/test-group.sh <name> <pr>@<approved commit>...
#   scripts/test-group.sh --run <run ID>
#
# It merges them onto main in a temporary branch, ci/group-<name>, and runs ci.yml
# there, which takes about 10 minutes. The working tree isn't touched, and nothing is
# merged into main. With DRY_RUN=1 it only looks for conflicts and pushes nothing.
# --run reports on the run of an earlier group again, after gh run rerun --failed.
#
# The last line on stdout is for scripts, with "-" for what isn't known:
#   result=<passed|failed|conflict|error|dry-run> commit= tree= main= main_now= run=
# The exit status is 0 for passed and dry-run. After the real merges, main has exactly
# the files that were tested if this prints the same tree:
#   git fetch origin main && git rev-parse 'origin/main^{tree}'
set -euo pipefail

[[ $# -ge 2 && "$1" =~ ^[a-z0-9-]+$ ]] || { sed -n '2,16p' "$0" >&2; exit 2; }
repo=bigx333/glitched-nova
branch="ci/group-$1"
shift
result=error main="" commit="" tree="" main_now="" run="" pushing="" starting=""
say() { echo "test-group: $*" >&2; }
die() { say "$@"; exit 1; }
remote() { git ls-remote origin "$1" | cut -f1; } # the commit of a ref, "" without one

# Cancel the run if it may still be going.
stop() {
  local i
  for i in 1 2 3 4 5; do # GitHub can take some seconds to list a new run.
    [[ -z "${run}" ]] || break
    [[ "${i}" == 1 ]] || sleep 3
    run="$(gh run list -R "${repo}" --commit "${commit}" --json databaseId -q '.[0].databaseId // ""')"
  done
  [[ -n "${run}" ]] && gh run cancel "${run}" -R "${repo}" >/dev/null 2>&1 && return
  [[ -n "${run}" && "$(gh run view "${run}" -R "${repo}" --json status -q .status)" == completed ]] && return
  say "a run may still be going: https://github.com/${repo}/actions/${run:+runs/${run}}"
}

finish() {
  local status=$?
  trap '' INT TERM HUP
  set +e
  if [[ -n "${pushing}" ]]; then
    [[ -z "${starting}" || "${result}" != error ]] || stop
    # Only if it is ours: no other has our commit.
    local there
    if ! there="$(remote "refs/heads/${branch}")" ||
      { [[ "${there}" == "${commit}" ]] && ! git push -q --force-with-lease="refs/heads/${branch}:${commit}" origin ":refs/heads/${branch}"; }; then
      say "${branch} may be left over. Delete it with: git push origin --delete ${branch}"
    fi
  fi
  echo "result=${result} commit=${commit:--} tree=${tree:--} main=${main:--} main_now=${main_now:--} run=${run:--}"
  exit "${status}"
}
trap finish EXIT
trap 'exit 130' INT TERM HUP

if [[ "${branch}" == ci/group---run ]]; then
  run="$1"
  commit="$(gh run view "${run}" -R "${repo}" --json headSha,headBranch,event,workflowName -q 'select(.workflowName == "CI" and .event == "workflow_dispatch" and (.headBranch | startswith("ci/group-"))) | .headSha')"
  [[ -n "${commit}" ]] || die "run ${run} isn't one of a group"
  git fetch -q origin "${commit}"
  tree="$(git rev-parse "${commit}^{tree}")"
  main="${commit}" # Below the merges that this script made.
  while [[ "$(git log -1 --format=%s "${main}")" == "Test #"*" in ci/group-"* ]]; do
    main="$(git rev-parse "${main}^1")"
  done
  [[ "${main}" != "${commit}" ]] || die "run ${run} isn't one of a group"
else
  left="$(git ls-remote origin 'refs/heads/ci/group-*' | cut -f2)"
  for ref in ${left}; do
    say "${ref#refs/heads/} exists. If no test-group.sh is using it, delete it with: git push origin --delete ${ref#refs/heads/}"
    [[ "${ref}" != "refs/heads/${branch}" ]] || die "choose another name, or delete that branch first"
  done

  main="$(remote refs/heads/main)"
  git fetch -q origin "${main}"
  echo "main    ${main}"
  merged="${main}" mac=""
  unique="${RANDOM}${RANDOM}-$$" # So that no other group has the same commit.
  for arg in "$@"; do
    [[ "${arg}" =~ ^([0-9]+)@([0-9a-f]{40})$ ]] || die "${arg} isn't like 833@<the 40 digits of its approved commit>"
    pr="${BASH_REMATCH[1]}" want="${BASH_REMATCH[2]}"
    head="$(remote "refs/pull/${pr}/head")"
    [[ "${head}" == "${want}" ]] || die "#${pr} is at ${head:-no commit}, not at the approved ${want}"
    git fetch -q origin "${want}"
    if ! out="$(git merge-tree --write-tree --name-only "${merged}" "${want}")"; then
      [[ "${out}" =~ ^[0-9a-f]{40} ]] || die "#${pr} couldn't be merged"
      result=conflict
      die "#${pr} conflicts with main or with a pull request before it:"$'\n'"$(tail -n +2 <<<"${out}")"
    fi
    merged="$(git commit-tree "${out}" -p "${merged}" -p "${want}" -m "Test #${pr} in ${branch} (${unique})")"
    echo "#${pr}    ${want}"
    label="$(gh pr view "${pr}" -R "${repo}" --json labels -q 'any(.labels[]; .name == "test on mac")')"
    if [[ "${label}" == true ]]; then
      mac+="#${pr} has the label \"test on mac\""$'\n'
    fi
  done
  commit="${merged}"
  tree="$(git rev-parse "${commit}^{tree}")"
  printf 'commit  %s\ntree    %s\n' "${commit}" "${tree}"
  mac+="$("$(dirname "$0")/needs-mac.sh" "${main}" "${commit}")"
  [[ -z "${mac}" ]] || printf 'This can depend on macOS, and is tested on Linux only:\n%s\n' "${mac}"
  if [[ -n "${DRY_RUN:-}" ]]; then
    result=dry-run
    exit 0
  fi

  pushing=1
  # The empty lease refuses a branch that is there already.
  git push -q --force-with-lease="refs/heads/${branch}:" origin "${commit}:refs/heads/${branch}" || die "${branch} couldn't be pushed"
  starting=1
  url="$(gh workflow run ci.yml -R "${repo}" --ref "${branch}")"
  run="$(grep -oE '[0-9]+$' <<<"${url}")" || die "gh didn't name the run that it started"
  echo "run     ${url}"
fi

for ((i = 0; ; i++)); do
  state="$(gh run view "${run}" -R "${repo}" --json status,conclusion,headSha -q '"\(.status) \(.conclusion) \(.headSha)"' 2>/dev/null)" || state=""
  [[ "${state}" != completed\ * ]] || break
  ((i < 180)) || die "the run didn't end within an hour"
  sleep 20
done
[[ "${state##* }" == "${commit}" ]] || die "the run tested ${state##* }, not ${commit}"

# The log of a job without the job, step and time before each line, and without
# characters that could change the terminal.
log() { gh run view "${run}" -R "${repo}" --job "$1" "$2" | awk '{ sub(/^[^\t]*\t[^\t]*\t[^ ]* ?/, ""); print }' | LC_ALL=C tr -d '\000-\010\013-\037'; }

# What citest says: the first and last lines of each failed test's output, then the
# summary without its table.
digest() {
  awk '
    function flush(i) {
      for (i = 1; i <= n; i++) {
        if (i <= 12 || i > n - 6) print "  " lines[i]
        else if (i == 13) print "  ... " n - 18 " more lines"
      }
      n = 0
    }
    /^### (All packages ran|Failed): / { flush(); summary = 1; print "" }
    summary && /^\|/ { exit }
    summary { if ($0 != "") print; next }
    /^##### / {
      flush()
      show = !(NF == 2 && shown[$2]) && ++blocks <= 20 # a package after its tests says nothing new
      shown[$2] = 1
      if (show) print "\n" $0
      next
    }
    show && $0 != "" && !/^=== / { lines[++n] = $0 }
    END { flush() }'
}

jobs="$(gh run view "${run}" -R "${repo}" --json jobs -q '.jobs[] | "\(.databaseId)|\(.conclusion)|\(.name)|\([.steps[] | select(.conclusion == "failure").name] | join(", "))"')"
green=1 complete=""
while IFS="|" read -r id conclusion name step; do
  if [[ "${conclusion}" != success ]]; then
    green=""
    printf '\n%s: %s%s\n' "${name}" "${conclusion}" "${step:+ (${step})}"
  fi
  said=""
  if [[ "${name}" == "Test summary" ]]; then
    said="$(log "${id}" --log | digest)" || true
    echo "${said}"
    [[ "${conclusion}" != success || "${said}" != *"### All packages ran: "* ]] || complete=1
  fi
  # For the step "Test", the summary has what failed.
  if [[ "${conclusion}" == failure && "${step}" != Test && "${said}" != *"### "* ]]; then
    log "${id}" --log-failed | tail -n 25 | sed 's/^/  /' || true
  fi
done <<<"${jobs}"

case "${state}" in
  "completed success "*)
    if [[ -n "${green}" && -n "${complete}" ]]; then
      result=passed
    else
      say "the run succeeded, but not all of its jobs ran, or its summary can't be read"
    fi
    ;;
  "completed failure "*) result=failed ;;
  *) say "the run ended without a result: ${state}" ;;
esac
main_now="$(remote refs/heads/main)" || true
echo
if [[ -z "${main_now}" ]]; then
  say "couldn't look whether main has moved"
elif [[ "${main_now}" != "${main}" ]]; then
  echo "main has moved to ${main_now}. This result holds only for ${main}."
fi
[[ "${result}" == passed ]]
