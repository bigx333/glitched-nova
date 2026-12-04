# Glitched Nova verification map

This directory is the maintained source for verifying user-facing behavior of Glitched Nova. Read this index before driving the app, then follow the matching feature file as the recipe.

## Baseline preconditions

- Set `CONTROL=".agents/skills/verify-nova/scripts/control-nova"`.
- Pick a unique short run ID (`<= 28` chars): `export NOVA_VERIFY_RUN_ID="nv-$(date +%H%M%S)-$$"`.
- Set an evidence directory outside `/tmp/$NOVA_VERIFY_RUN_ID`: `export EVIDENCE_DIR="/tmp/nova-evidence/${NOVA_VERIFY_RUN_ID}"`.
- Launch an isolated instance with `"$CONTROL" launch --run-id "$NOVA_VERIFY_RUN_ID" --evidence-dir "$EVIDENCE_DIR"` (add `--headless` only for daemon/CLI/MCP-only journeys).
- Run `"$CONTROL" doctor --run-id "$NOVA_VERIFY_RUN_ID"` and require `"ok": true` before driving any feature.
- Never drive a user's running `Glitched Nova.app` or `~/.glitched-nova` / `~/.glitched-nova-dev` daemon.

## Driving conventions

- Start every recipe from the baseline Home screen (`What should we build?`) unless its preconditions say otherwise.
- Prefer stable element keys (`key=<key>`) over ephemeral `@eN` refs or pixel coordinates.
- Pass `--settle` on UI actions (`press`, `fill`, `key`) and use `wait --text` or `wait key=<key>` for asynchronous daemon RPC updates instead of fixed sleeps.
- Run UI actions through `"$CONTROL" ui ...`.
- Run CLI actions through `"$CONTROL" cli ...`.
- Verify persisted state through a second independent view: `"$CONTROL" mcp ...`, `"$CONTROL" sql ...`, or reading files written under `/tmp/$NOVA_VERIFY_RUN_ID/data/`.
- Run `"$CONTROL" cleanup --run-id "$NOVA_VERIFY_RUN_ID"` after every run (including failed attempts) and verify files in `$EVIDENCE_DIR` survive teardown.

## Proof and skip reporting

- Capture both the user action (command + UI diff or CLI stdout/exit code) and the resulting observable state.
- UI proof includes a `snapshot -i` (or `--settle` diff) and a `screenshot` PNG in `$EVIDENCE_DIR` with Glitched Nova visible.
- CLI and MCP proof includes the exact command, stdout, stderr, and exit code saved in `$EVIDENCE_DIR`.
- Mutation proof includes a read-only second view of persisted state (`control-nova mcp`, `control-nova sql`, or files on disk) plus re-opening the item in the UI.
- Record the feature ID and entry point used alongside each artifact.
- Report an unreachable path with the attempted command and unmet precondition. Never report a skipped entry point as verified through a different path.

## Feature entry contract

Each feature file starts with an H1 title and one paragraph describing user-visible behavior. It uses exactly four H2 sections in this order:

1. `Sub-features` lists short IDs with one line per behavior.
2. `How to get to it (user POV)` lists every user entry point.
3. `Driving it with control-nova` starts with `Preconditions:` and uses labeled bullets pairing each user action with an exact command and observable result.
4. `Gotchas` lists traps that can waste or invalidate a verification run.

Keep implementation details out of the map. Name only user paths, stable handles, required state, commands, and observable proof.

## Features

- [Command Palette](./command-palette.md) covers toolbar, sidebar, and keyboard entry (`Cmd+K` / `Cmd+Shift+P`), search filtering, `>` action mode, navigation, and dismissal.
- [Issues Tracker](./issues.md) covers creating local issues, List and Board views, detail inspection, commenting, and SQLite/MCP persistence.
- [Drive & Memory](./drive-memory.md) covers creating, editing, live-previewing, saving to disk, forgetting, and restoring local agent memory topics.
- [Projects & Settings](./projects-and-settings.md) covers registering a local Git repository via the Add Project modal and Settings, verifying it appears in Home's project selector, and confirming SQLite persistence.
- [Daemon CLI, Pairing & MCP](./daemon-cli-and-mcp.md) covers daemon health probes, one-time pairing code generation and HTTP redemption with replay rejection, hub listing, and stdio MCP JSON-RPC calls.
