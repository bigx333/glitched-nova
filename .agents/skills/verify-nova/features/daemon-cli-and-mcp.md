# Daemon CLI, Pairing & MCP

Daemon CLI, Pairing & MCP lets a user and AI coding agents probe a local or headless `novad` hub, mint and redeem one-time `NOVA-XXXX-XXXX` pairing codes, list configured hubs, and invoke Nova's built-in stdio MCP orchestration tools.

## Sub-features

- `daemon-status` reports running state, readiness, PID, ephemeral port, HTTP/WS URLs, and protocol version.
- `daemon-pair-redeem` generates a one-time pairing code via `nova pair --json`, redeems it via `POST /api/pair/redeem`, and rejects replay of the spent code.
- `cli-hub-list` lists the active local hub profile via `nova hub list --json`.
- `mcp-stdio` answers JSON-RPC 2.0 `initialize`, `tools/list`, `tool_search`, and `tool_call` over `nova mcp`.

## How to get to it (user POV)

- Run `nova status --data-dir <dir> --json` (or `novad status`).
- Run `nova pair --data-dir <dir> --json` and redeem at `POST <httpUrl>/api/pair/redeem`.
- Run `nova hub list --data-dir <dir> --json`.
- Connect an MCP client over stdio to `nova mcp --data-dir <dir>`.

## Driving it with control-nova

Preconditions:

- Isolated Glitched Nova daemon is running (`"$CONTROL" launch --headless` or full GUI launch, and `"$CONTROL" doctor` reports `"ok": true`).

- **Probe daemon status.** Run `"$CONTROL" cli status --json > "$EVIDENCE_DIR/status.json"`. Exit code is `0`; JSON reports `"running": true`, `"ready": true`, `"protocolVersion": 1`, and an isolated `dataDir` and ephemeral `port`.
- **List hubs.** Run `"$CONTROL" cli hub list --json > "$EVIDENCE_DIR/hub-list.json"`. Exit code is `0`; JSON includes `"activeHubId": "local"` and the local hub profile.
- **Create and redeem pairing code.** Mint a one-time code, redeem it once, and verify replay is rejected:
  ```bash
  "$CONTROL" cli pair --json > "$EVIDENCE_DIR/pair.json"
  CODE="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["code"])' "$EVIDENCE_DIR/pair.json")"
  URL="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["localAddress"])' "$EVIDENCE_DIR/pair.json")"
  curl -fsS -X POST "$URL/api/pair/redeem" \
    -H "Content-Type: application/json" \
    -d "{\"code\":\"$CODE\"}" > "$EVIDENCE_DIR/pair-redeem.json"
  REPLAY_HTTP="$(curl -sS -o "$EVIDENCE_DIR/pair-replay.json" -w '%{http_code}' \
    -X POST "$URL/api/pair/redeem" \
    -H "Content-Type: application/json" \
    -d "{\"code\":\"$CODE\"}")"
  printf 'replay_http=%s\n' "$REPLAY_HTTP" > "$EVIDENCE_DIR/pair-replay-status.txt"
  ```
  First redemption returns HTTP `200` with `hostId`, `token`, and `protocolVersion`; second redemption returns a non-200 error (`401`/`400`) confirming single-use enforcement.
- **Verify token auth against `/healthz` and MCP stdio.** List eager MCP tools, search deferred tools, and execute a real RPC-backed tool call:
  ```bash
  "$CONTROL" mcp list > "$EVIDENCE_DIR/mcp-list.json"
  "$CONTROL" mcp tool_search '{"query":"issue"}' > "$EVIDENCE_DIR/mcp-search.json"
  "$CONTROL" mcp issue_list '{}' > "$EVIDENCE_DIR/mcp-issue-list.json"
  ```
  Exit code is `0` for all three; `mcp-list.json` returns the 7 eager core tools (`tool_search`, `tool_call`, `todos_set`, `clarify_questions`, `request_credentials`, `thread_read_item`, `html_render`), `mcp-search.json` discovers `issue_list`/`issue_create`, and `mcp-issue-list.json` returns a valid JSON result from `novad`.
- **Proof.** Verify all JSON and status artifacts exist in `$EVIDENCE_DIR` and confirm no secret token from `pair-redeem.json` is pasted verbatim into public PR comments or commit messages.

## Gotchas

- `nova pair` emits a live bearer token upon redemption (`pair-redeem.json`). Treat `$EVIDENCE_DIR/pair-redeem.json` as local proof only; redact `token` if sharing logs.
- `nova mcp` uses deferred tool discovery: `tools/list` intentionally returns only the 7 eager core tools (plus 4 captain tools when `--thread` is a Captain). Deferred tools like `issue_list` and `memory_list` are invoked through `tool_call` (which `control-nova mcp <tool>` wraps automatically).
- On a non-loopback `--listen` address (such as `0.0.0.0:3773`), `novad` refuses to start without `--remote-token-file` or `NOVA_REMOTE_TOKEN`. Verification runs always bind loopback (`127.0.0.1:<ephemeral>`).
