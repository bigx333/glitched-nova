---
name: verify-nova
description: "Drive the real Glitched Nova macOS desktop app, novad HTTP/WS daemon, nova CLI, and stdio MCP server in an isolated sandbox to prove UI, CLI, persistence, and RPC behavior. Use whenever verifying a fix, feature, or regression in Glitched Nova."
---

# Verify Glitched Nova

Drive Glitched Nova through its real native macOS UI (via MyGo's `plugins/automation` Unix socket and `mygo-automation`), its local daemon (`nova daemon` / `novad`), its CLI (`nova status`, `nova pair`, `nova hub`), and its stdio MCP server (`nova mcp`). Read [features/README.md](features/README.md) before driving a journey.

## Surfaces and Isolation

- **Primary surface:** Native macOS desktop app (`cmd/nova`, `Glitched Nova`), driven through `mygo-automation` when built with `-tags e2e` (`cmd/nova/automation_e2e.go`).
- **Secondary surfaces:** Local/headless daemon (`nova daemon` / `cmd/novad` HTTP + WebSocket RPC), CLI (`nova status|stop|pair|hub|mcp|browser-mcp`), and embedded browser MCP (`nova browser-mcp`).
- **Side-by-side isolation:** Verification instances can run alongside the user's production (`~/.glitched-nova`, port `28480`) or dev (`~/.glitched-nova-dev`, port `28481`) daemon and desktop app because `control-nova launch` isolates every shared boundary:
  - `--data-dir /tmp/<run-id>/data` gives `novad` an ephemeral localhost port, its own SQLite WAL database (`nova.sqlite`), `daemon.lock`, `daemon.json`, and `0600` bearer tokens.
  - `XDG_RUNTIME_DIR=/tmp/<run-id>/rt` isolates MyGo's `RequestSingleInstanceLock()` socket so a running production `Glitched Nova.app` never intercepts the verification launch. Keep `<run-id>` at most 28 characters so the lock socket path stays under 100 bytes.
  - `HOME=/tmp/<run-id>/gui-home` isolates `mygo.App.Path(PathUserData)` (`preferences.json` and `window-state.json`) so verification never overwrites `~/Library/Application Support/Glitched Nova`.
  - `NOVA_DISABLE_KEYCHAIN=1` prevents macOS Keychain access.
  - `MYGO_AUTOMATION=/tmp/<run-id>/ui.sock` opens a `0600` automation socket unique to the run.
- **Never drive a user's running instance.** Always launch a fresh isolated instance with `control-nova launch` and verify isolation with `control-nova doctor`.

## Launch

Always use a unique `NOVA_VERIFY_RUN_ID` (28 chars max, `[A-Za-z0-9._-]+`) and keep `EVIDENCE_DIR` outside `/tmp/$NOVA_VERIFY_RUN_ID`.

```bash
export CONTROL=".agents/skills/verify-nova/scripts/control-nova"
export NOVA_VERIFY_RUN_ID="nv-$(date +%H%M%S)-$$"
export EVIDENCE_DIR="/tmp/nova-evidence/${NOVA_VERIFY_RUN_ID}"

"$CONTROL" launch --run-id "$NOVA_VERIFY_RUN_ID" --evidence-dir "$EVIDENCE_DIR"
```

What `launch` does from an empty data directory:
1. Builds `-tags e2e` `nova` and the module-matched `mygo-automation` binary into `/tmp/nova-verify-bin/<repo-hash>/` (incremental Go build; catches uncommitted edits).
2. Starts `nova daemon --data-dir /tmp/<run-id>/data`, initializing SQLite WAL migrations, `host-id`, `ipc-token`, `ipc-token-agent`, and `daemon.json`.
3. Waits until `nova status --data-dir ... --json` reports `"running": true` and `"ready": true`.
4. Starts the isolated e2e GUI, waits for `/tmp/<run-id>/ui.sock`, attaches `mygo-automation` session `<run-id>`, waits for `"What should we build?"`, and waits for initial daemon hydration (`"Loading models…"` gone) so `IssueStates`, `Projects`, and `MemoryTopics` are hydrated before the first interaction.

For CLI, HTTP, or MCP-only verification that does not need a macOS window, launch headless:

```bash
"$CONTROL" launch --run-id "$NOVA_VERIFY_RUN_ID" --evidence-dir "$EVIDENCE_DIR" --headless
```

Teardown is always `"$CONTROL" cleanup --run-id "$NOVA_VERIFY_RUN_ID"`. Run cleanup after every run, including failed attempts.

## Doctor

Run this read-only check before driving any feature and whenever behavior looks unexpected:

```bash
"$CONTROL" doctor --run-id "$NOVA_VERIFY_RUN_ID"
```

`doctor` verifies without mutating state:
- `DATA_DIR` is not `~/.glitched-nova` or `~/.glitched-nova-dev`, and daemon port is not `28480` or `28481`.
- The built `nova` binary matches the checkout's current git `HEAD`.
- Recorded `DAEMON_PID` is alive, `nova status --json` reports `running: true` and `ready: true`, and `GET <httpUrl>/healthz` returns HTTP `200`.
- Unless `--headless`, recorded `GUI_PID` is alive, `UI_SOCK` exists, and `mygo-automation windows` lists `"Glitched Nova"`.

If `doctor` fails, stop and run `cleanup`, then re-launch.

## Drive

Use `.agents/skills/verify-nova/scripts/control-nova` for all interactions. The UI loop is **snapshot -> act with `--settle` -> read diff -> verify side effects**.

- **UI commands (`control-nova ui ...`)** wrap `mygo-automation` for this run's session:
  - Inspect controls: `"$CONTROL" ui snapshot -i` (or `snapshot --full` for bounds and full text).
  - Prefer stable `key=<key>` selectors over `@eN` refs or coordinates. Real Glitched Nova keys include:
    - Top bar & sidebar: `topbar-cmdk`, `sb-search-btn`, `sb-new-thread-btn`, `sb-settings-btn`, `topnav-threads`, `topnav-issues`, `topnav-pulls`, `topnav-automations`, `topnav-drive` (the default labeled list; the same pages are `bnav-<page>` when "Pages at top" is off), `conn-badge`.
    - Home composer: `home-textarea`, `home-send-btn`, `home-project-select`, `home-model-picker`, `home-perm-picker`.
    - Command Palette: `cmdk-input`, `cmdk-results`, `cmdk-row-<id>`.
    - Issues: `issues-new-btn`, `issues-view-mode`, `issues-search`, `new-iss-title`, `new-iss-desc`, `new-iss-submit`, `iss-cm-draft`, `iss-cm-post`, `iss-det-close`.
    - Drive & Memory: `drv-tab-files`, `drv-tab-memory`, `mem-new-btn`, `mem-ed-title`, `mem-ed-desc`, `mem-ed-body`, `mem-save-btn`, `mem-forget-btn`, `mem-restore-btn`, `mem-show-forgotten`.
    - Add Project & Settings: `add-proj-folder-path`, `add-proj-folder-name`, `add-proj-folder-submit`, `ssec-projects`, `ssec-appearance`, `ssec-general`, `ssb-search`.
  - Act and settle: `"$CONTROL" ui press key=topnav-issues --settle`, `"$CONTROL" ui fill key=new-iss-title "Fix parser" --settle`, `"$CONTROL" ui key Escape --settle`.
  - Wait for async RPC updates instead of sleeping: `"$CONTROL" ui wait --text "Fix parser" --timeout 5000`.
  - Capture screenshot: `"$CONTROL" ui screenshot "$EVIDENCE_DIR/step.png"`.
- **CLI commands (`control-nova cli ...`)** run the built `nova` against the isolated `--data-dir`:
  - `"$CONTROL" cli status --json`
  - `"$CONTROL" cli pair --json`
  - `"$CONTROL" cli hub list --json`
- **MCP commands (`control-nova mcp ...`)** send real stdio JSON-RPC 2.0 calls to `nova mcp --data-dir`:
  - `"$CONTROL" mcp list` (calls `tools/list`)
  - `"$CONTROL" mcp issue_list '{}'` (invokes via `tool_call`)
  - `"$CONTROL" mcp memory_list '{}'`
- **Read-only SQLite inspection (`control-nova sql ...`)** queries `<data-dir>/nova.sqlite` in `mode=ro`:
  - `"$CONTROL" sql "SELECT id, code, title FROM issues"`
  - `"$CONTROL" sql "SELECT id, name, root_path FROM projects"`
- **Disposable Git repo fixture (`control-nova seed-repo`)** creates a local Git repo inside `/tmp/<run-id>/fixtures/<name>` with branch `main` and an initial commit.

### Limits of `mygo-automation`

- Context menus, Dock menus, and tray menus cannot be driven via `mygo-automation`. Do not right-click to open context menus; use `ui.NewTester` in `go test` for context menu coverage.
- Live AI provider turns (Claude, Codex, Antigravity) and Docker sandboxes require external credentials/daemons and are verified via `./scripts/run-evals.sh` (`//go:build eval`), not this local harness.

## Evidence

Store all proof artifacts in `${EVIDENCE_DIR}` (default `/tmp/nova-evidence/${NOVA_VERIFY_RUN_ID}`). Never place proof artifacts inside `/tmp/${NOVA_VERIFY_RUN_ID}` because `cleanup` deletes `/tmp/${NOVA_VERIFY_RUN_ID}`.

Proof standards:
- **Real user path:** Drive controls and commands a user actually touches. Never call internal setters or test-only endpoints to fake state.
- **Action and result:** Capture before/after snapshots or diffs showing the user action and resulting UI/CLI state, plus at least one screenshot (`control-nova ui screenshot`) for UI journeys.
- **Side effects verified:** Confirm persisted mutations through an independent read-only view (`control-nova mcp`, `control-nova sql`, or reading files written under `/tmp/<run-id>/data/memory/`). A toast or optimistic UI update alone is not proof.
- **Production boundaries only:** Do not mock `novad`, SQLite, or the UI shell. When testing pairing or safe/dry-run paths, observe actual side effects (HTTP status, DB rows, files written) rather than trusting command names.
- **Artifact survival:** After `cleanup`, verify the files in `${EVIDENCE_DIR}` still exist.

## Cleanup

Always tear down after every run (and after failed attempts):

```bash
"$CONTROL" cleanup --run-id "$NOVA_VERIFY_RUN_ID"
```

What `cleanup` does:
- Closes the `mygo-automation` session for `<run-id>`.
- Stops only the exact `GUI_PID` recorded at launch (verifying `ps -p <pid> -o command=` matches the built `nova` binary path before signaling).
- Stops only the isolated daemon via `nova stop --data-dir /tmp/<run-id>/data`, falling back to the verified `DAEMON_PID`.
- Never kills by process name (`pkill` / `killall`).
- Removes `/tmp/<run-id>` scratch state (`data`, `rt`, `gui-home`, `fixtures`, `ui.sock`, logs).
- Preserves `${EVIDENCE_DIR}` untouched and prints its path.

## Helpers

| Helper | Purpose | Example |
| --- | --- | --- |
| `.agents/skills/verify-nova/scripts/control-nova build` | Build `-tags e2e` `nova` and module-matched `mygo-automation` | `"$CONTROL" build` |
| `.agents/skills/verify-nova/scripts/control-nova launch` | Start isolated daemon (+ GUI unless `--headless`) and wait for ready | `"$CONTROL" launch --run-id nv-1 --evidence-dir /tmp/nova-evidence/nv-1` |
| `.agents/skills/verify-nova/scripts/control-nova doctor` | Read-only health, isolation, and build check | `"$CONTROL" doctor --run-id nv-1` |
| `.agents/skills/verify-nova/scripts/control-nova ui` | Run `mygo-automation` in the run's session | `"$CONTROL" ui --run-id nv-1 snapshot -i` |
| `.agents/skills/verify-nova/scripts/control-nova cli` | Run `nova` CLI against the isolated `--data-dir` | `"$CONTROL" cli --run-id nv-1 status --json` |
| `.agents/skills/verify-nova/scripts/control-nova mcp` | Call `nova mcp` over stdio JSON-RPC 2.0 | `"$CONTROL" mcp --run-id nv-1 issue_list '{}'` |
| `.agents/skills/verify-nova/scripts/control-nova sql` | Run read-only SQLite SELECT on `<data-dir>/nova.sqlite` | `"$CONTROL" sql --run-id nv-1 "SELECT id, title FROM issues"` |
| `.agents/skills/verify-nova/scripts/control-nova seed-repo` | Create disposable local Git repo in scratch fixtures | `"$CONTROL" seed-repo --run-id nv-1 sample-repo` |
| `.agents/skills/verify-nova/scripts/control-nova cleanup` | Stop recorded GUI + daemon and delete scratch dir (keeps evidence) | `"$CONTROL" cleanup --run-id nv-1` |

## Feature Map

See [features/README.md](features/README.md) for the maintained user-facing journeys:
- [Command Palette](features/command-palette.md)
- [Issues Tracker](features/issues.md)
- [Drive & Memory](features/drive-memory.md)
- [Projects & Settings](features/projects-and-settings.md)
- [Daemon CLI, Pairing & MCP](features/daemon-cli-and-mcp.md)
