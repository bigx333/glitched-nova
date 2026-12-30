#!/usr/bin/env bash
# Release check with made-up data, on a VM of its own. In a clone of the repo:
#   run.sh prepare NEW [OLD PR]   build novad and the test app of each version
#   run.sh seed                   make a hub and a machine with OLD, and with PR
#   run.sh check                  all scenarios, side by side
#   run.sh build                  vets, phone types and the release's builds of NEW
# Each scenario has a network of its own, so ports and the outside don't matter.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd); R=${RC_DIR:-$HOME/rc}; mkdir -p "$R"
repo=$(git -C "$here" rev-parse --show-toplevel)
export HOME_REAL=$HOME

env_lib() { MYGO_NATIVE_SQLITECORE="$R/libSqlitecore.so" "$@"; }
daemon() { # version, data dir, port
  env -i HOME="$2/home" PATH="$here/bin:/usr/bin:/bin" NOVA_SKIP_SHELL_PATH=1 MYGO_NATIVE_SQLITECORE="$R/libSqlitecore.so" NOVA_DISABLE_KEYCHAIN=1 GIT_CONFIG_GLOBAL="$R/gitconfig" \
    "$R/bin/$1/novad" daemon --data-dir "$2/data" --port "$3" >>"$2/novad.log" 2>&1 &
}
up() { # dir, hub version, machine version
  mkdir -p "$1"/{hub,machine}/home
  daemon "$3" "$1/machine" 28592; daemon "$2" "$1/hub" 28591
  for who in "hub 28591" "machine 28592"; do set -- "$1" $who
    for _ in $(seq 150); do curl -fsS "http://127.0.0.1:$3/healthz" >/dev/null 2>&1 && break; sleep 0.1; done
    curl -fsS "http://127.0.0.1:$3/healthz" >/dev/null || { echo "FAIL the $2 did not start"; tail -5 "$1/$2/novad.log"; return 1; }
  done
}
down() { local p; p=$(jobs -p); [ -z "$p" ] || kill $p 2>/dev/null; wait 2>/dev/null; }
same() { diff "$1" "$2" >"$2.diff" && echo "ok   $3: the app sees the same" || { echo "FAIL $3: the app sees something else"; head -${LINES_SHOWN:-12} "$2.diff"; }; }
db() { echo "--- $3"; for w in hub machine; do echo "[$w]"; python3 "$here/dbdiff.py" "$1/$w/data/nova.sqlite" "$2/$w/data/nova.sqlite" || echo "FAIL $3: rows are lost ($w)"; done; }
copy() { mkdir -p "$2"; cp -a "$1/hub" "$1/machine" "$2/"; }

one_seed() { # version
  local d=$R/seed-$1; mkdir -p "$d/repos"; ip link set lo up
  for r in alpha alpha-copy alpha-there beta beta-there; do
    GIT_CONFIG_GLOBAL="$R/gitconfig" bash -c "git init -qb main '$d/repos/$r' && cd '$d/repos/$r' && git remote add origin https://github.com/example/${r%%-*}.git && echo made up > a.txt && git add . && git commit -qm First"
  done; mkdir -p "$d/repos/plain"
  up "$d" "$1" "$1" && "$R/bin/$1/rc" seed "$d/hub/data" "$d/machine/data" "$d/repos"; down
  "$R/bin/$1/rc" captain "$d/hub/data" && up "$d" "$1" "$1" && "$R/bin/$1/rc" crew "$d/hub/data" && sleep 2 && "$R/bin/$1/rc" snap "$d/hub/data" >"$d/snap" && env_lib "$R/bin/$1/rc" copy "$d/hub/data" "$d/app.sqlite" fill
  down; grep -h FAIL "$d/snap"; echo "$1: $(grep -c . "$d/snap") things listed"
}
upgrade() { # seed
  local s=$R/seed-$1 d=$W/up-$1; ip link set lo up; copy "$s" "$d"
  for n in 1 2; do up "$d" new new && "$R/bin/new/rc" snap "$d/hub/data" >"$d/snap$n"; down; copy "$d" "$d/after$n"; same "$s/snap" "$d/snap$n" "start $n with the new version"; done
  cp "$s"/app.sqlite* "$d/"; echo "--- the app's own copy, from $1"; up "$d" new new && for how in offline latest fill; do env_lib "$R/bin/new/rc" copy "$d/hub/data" "$d/app.sqlite" $how; done; env_lib "$R/bin/old/rc" copy "$d/hub/data" "$d/app.sqlite" offline; down
  db "$s" "$d/after1" "before the update, and after the first start"
  db "$d/after1" "$d/after2" "after the first start, and after the second"
  up "$d" new new && "$R/bin/new/rc" use "$d/hub/data" "new"; "$R/bin/new/rc" snap "$d/hub/data" >"$d/snap3"; down
  echo "--- back to the old version"
  up "$d" old old && { "$R/bin/old/rc" snap "$d/hub/data" >"$d/snap4"; same "$d/snap3" "$d/snap4" "the old version on the new data"; "$R/bin/old/rc" use "$d/hub/data" "old again"; "$R/bin/old/rc" snap "$d/hub/data" >"$d/snap5"; }; down
  up "$d" new new && { "$R/bin/new/rc" snap "$d/hub/data" >"$d/snap6"; same "$d/snap5" "$d/snap6" "the new version after the old one"; }; down
}
mix() { # name, hub, machine, app
  local d=$W/$1; ip link set lo up; copy "$R/seed-old" "$d"
  up "$d" "$2" "$3" && { "$R/bin/$4/rc" snap "$d/hub/data" >"$d/snap"; same "$R/seed-old/snap" "$d/snap" "hub $2, machine $3, app $4"; cp "$R"/seed-old/app.sqlite* "$d/"; for how in latest fill; do env_lib "$R/bin/$4/rc" copy "$d/hub/data" "$d/app.sqlite" $how; done; [ "$1" != old-app ] || { echo "--- the app is updated"; env_lib "$R/bin/new/rc" copy "$d/hub/data" "$d/app.sqlite" fill; }; "$R/bin/$4/rc" use "$d/hub/data" "$1"; "$R/bin/$4/rc" snap "$d/hub/data" | grep FAIL; }; down
}
slow() { # The machine is there but answers nothing, then it goes on.
  local d=$W/slow; ip link set lo up; copy "$R/seed-old" "$d"; up "$d" new "$1" || return
  "$R/bin/new/rc" snap "$d/hub/data" >"$d/snap"; "$R/bin/new/rc" list "$d/hub/data"
  local m; m=$(pgrep -f "[d]ata-dir $d/machine/data"); echo "--- the machine ($1) stops answering"; kill -STOP $m; "$R/bin/new/rc" list "$d/hub/data"
  echo "--- it answers again"; kill -CONT $m; sleep 1; "$R/bin/new/rc" snap "$d/hub/data" >"$d/snap2"; same "$d/snap" "$d/snap2" "after the pause"; down
}
fresh() { ip link set lo up; up "$W/fresh" new new; down; }
break_it() { # Does the check notice a lost message, thread and column?
  local d=$W/control; ip link set lo up; copy "$R/seed-old" "$d"; copy "$d" "$d/broken"
  sqlite3 "$d/broken/hub/data/nova.sqlite" "delete from messages where id in (select id from messages order by created_at limit 1 offset 9); delete from threads where title='Chat 1'; update projects set name='x' where name='Plain'"
  db "$d" "$d/broken" "with rows taken out"; up "$d/broken" new new && "$R/bin/new/rc" snap "$d/broken/hub/data" >"$d/snap"; down; same "$R/seed-old/snap" "$d/snap" "with rows taken out"
}
net() { if unshare -Urn true 2>/dev/null; then unshare -Urn "$0" "$@"; else sudo -n unshare -n setpriv --reuid "$(id -u)" --regid "$(id -g)" --init-groups --ambient-caps +net_admin --inh-caps +net_admin env HOME="$HOME" RC_DIR="$R" W="${W:-}" bash "$0" "$@"; fi; }

case "$1" in
prepare)
  cp "$HOME/.cache/mygo/natives/81aad721b6fd3673bca25436d9521b2896e4b01e75fa6d41af1b52cd1485fd33/libSqlitecore.so" "$R/" # the one that the release bundles
  printf '[user]\n name = Made Up\n email = made-up@example.com\n' >"$R/gitconfig"
  i=0; for v in new old pr; do i=$((i+1)); c=("${2:?}" "${3:-be43223c}" "${4:-6fd3ff0f}"); sha=${c[$((i-1))]}
    [ -d "$R/src-$v" ] || git -C "$repo" worktree add -q --detach "$R/src-$v" "$sha"
    git -C "$R/src-$v" checkout -q --detach "$sha"; mkdir -p "$R/src-$v/cmd/rc" "$R/bin/$v"; cp "$here/rc/main.go" "$R/src-$v/cmd/rc/"
    (cd "$R/src-$v" && CGO_ENABLED=0 go build -o "$R/bin/$v/" ./cmd/novad ./cmd/rc && echo "$v $sha: $("$R/bin/$v/novad" version)") || echo "FAIL build of $v"
  done ;;
seed) stamp=$(date +%s); for v in old pr; do [ -d "$R/seed-$v" ] && mv "$R/seed-$v" "$R/earlier-$v-$stamp"; net one_seed $v & done; wait ;;
check) export W=$R/run-$(date +%H%M%S); mkdir -p "$W"
  net upgrade old >"$W/up-old.txt" 2>&1 & net upgrade pr >"$W/up-pr.txt" 2>&1 & 
  net mix old-machine new old new >"$W/old-machine.txt" 2>&1 & net mix old-hub old new old >"$W/old-hub.txt" 2>&1 &
  net mix old-app new new old >"$W/old-app.txt" 2>&1 &
  net slow new >"$W/slow.txt" 2>&1 & wait
  net fresh; python3 "$here/schema.py" new="$W/fresh/hub/data/nova.sqlite" after-old="$W/up-old/after1/hub/data/nova.sqlite" after-pr="$W/up-pr/after1/hub/data/nova.sqlite" >"$W/schema.txt"
  for f in "$W"/*.txt; do echo "=== $(basename "$f" .txt)"; cat "$f"; done; echo "daemon errors:"; grep -hiE 'panic|migrat|fatal|SQLITE' "$W"/*/*/novad.log | sort | uniq -c | sort -rn | head ;;
control) export W=$R/control-$(date +%H%M%S); mkdir -p "$W"; net break_it ;;
build) cd "$R/src-new" || exit 1; O=$R/out; mkdir -p "$O"; t() { local n=$1; shift; if "$@" >"$O/$n.log" 2>&1; then echo "ok   $n"; else echo "FAIL $n"; tail -15 "$O/$n.log"; fi; }
  { t go-vet go vet ./cmd/... ./internal/... ; t mygo-vet go tool mygo vet . ; t phonetypes go run ./scripts/phonetypes; } &
  { for a in amd64 arm64; do t "novad-linux-$a" env CGO_ENABLED=0 GOOS=linux GOARCH=$a go build -o "$O/novad-linux-$a" ./cmd/novad; done
    for a in amd64 arm64; do t "nova-darwin-$a" env CGO_ENABLED=0 GOOS=darwin GOARCH=$a go build -o "$O/nova-darwin-$a" ./cmd/nova; done
    t mygo-build go tool mygo build -skip-dmg; t nova-cli env HOME="$O" build/linux-amd64/glitched-nova version; } & wait ;;
one_seed|upgrade|mix|fresh|break_it|slow) "$@" ;;
esac
