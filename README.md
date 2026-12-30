# Glitched Nova

Native macOS desktop workspace and distributed daemon (`novad`) for orchestrating AI coding agents across local Git worktrees, remote VPS hosts, and cloud sandboxes.

## Architecture

```mermaid
flowchart LR
  App["Glitched Nova.app\n(MyGo native macOS UI)"]
  Local["Local novad Hub\n(127.0.0.1:27480)"]
  Remote["Remote VPS / Peer novad\n(Tailscale / HTTPS)"]
  Sandboxes["Cloud & Container Sandboxes\n(boat.dev · Docker · InstaBox)"]
  Drivers["Agent Drivers\n(Claude Code · Codex · Antigravity ACP)"]
  MCP["Built-in MCP Servers\n(nova: 52 tools · nova-browser: 9 tools)"]
  Vault["Zero-Exposure Secrets Vault\n(nova_request_credentials · Keychain)"]

  App <-->|HTTP + WS RPC| Local
  App <-->|X-Nova-Token / Pairing| Remote
  Local --> Drivers
  Remote --> Drivers
  Local --> Sandboxes
  Drivers <-->|stdio JSON-RPC 2.0| MCP
  Drivers -.->|env file only| Vault
```

### Core Components

- **Native Desktop App (`cmd/nova`, `Glitched Nova.app`):** Built with [MyGo](https://github.com/egoist/mygo) (bundle ID `dev.glitched.nova`, URL schemes `glitched-nova://` and `nova://`). Provides a multi-tab workspace, tiling side panes (files, diffs, terminal PTY, live preview, embedded browser), threads, captains, issues, pull requests, drive volumes, memory, and automations.
- **Local & Headless VPS Hub (`cmd/novad`):** Zero-GUI Go daemon backed by SQLite WAL, single-instance OS file locking, rotated `0600` bearer tokens, `X-Nova-Token` header auth, and one-time `NOVA-XXXX-XXXX` pairing codes. Runs locally on `127.0.0.1:27480` (`~/.glitched-nova`) or headless on Linux servers and sandboxes.
- **Multi-Provider Agent Drivers (`internal/daemon/provider`):** Native adapters for **Claude Code**, **OpenAI Codex**, and **Google Antigravity** over ACP (`agy acp --stdio`, client ID `glitched-nova`), plus workspace rule loading from `.nova/rules/*`, `.cursor/rules/*`, `AGENTS.md`, and `CLAUDE.md`.
- **Built-in MCP Servers (`internal/daemon/mcp`, `internal/browsermcp`):**
  - `nova` (`nova mcp`): **52 orchestration tools** covering threads, subagents, captains, crews, issues, pull requests, drive volumes, memory, automations, todos, clarification cards, credentials, ports, skills, hosts, and sandboxes.
  - `nova-browser` (`nova browser-mcp`): **9 browser automation tools** (`browser_tabs`, `browser_navigate`, `browser_snapshot`, `browser_screenshot`, `browser_click`, `browser_type`, `browser_select`, `browser_scroll`, `browser_wait_for`) driving Glitched Nova's embedded browser pane with per-thread tab leasing.
- **Zero-Exposure Credential Vault (`nova_request_credentials`):** Requests API keys, tokens, and passwords through a masked native takeover card. Secrets never enter chat history or model context: Claude Code receives them via `CLAUDE_ENV_FILE`, and other shells source `NOVA_SECRETS_ENV`. Hub and sandbox credentials are stored in the OS Keychain (`glitched-nova.hub`, `glitched-nova.sandbox`).
- **Cloud & Local Sandboxes (`internal/daemon/sandbox`):** Provision and bootstrap remote `novad` instances on **boat.dev** (full-root Ubuntu cloud VMs with OAuth2 + PKCE sign-in via `BOAT_OAUTH_CLIENT_ID` or Settings → Machines & sandboxes, snapshots, forks, desktop & browser streams, and warm stop/resume), **Docker / OrbStack** local containers and **InstaBox** cloud machines.
  - For InstaBox, create a [restricted API key](https://dashboard.instabox.sh/api-keys) with machine read, write and delete access. In Settings → Machines & sandboxes, configure InstaBox, test the key and save it. Alternatively, set `INSTABOX_API_KEY` on the hub.
  - Choose InstaBox for a fresh thread or pass `cloud:instabox` as the crew host. Each new InstaBox crew gets its own VM and Git worktree. A user can explicitly select an existing crew VM to share. If quota prevents provisioning, the launch fails. A blocked launch stays remote. Only a user-directed machine selection can start local work. Boat and Docker still provision a VM per crew by default and support `share_with`. Crew cannot use the Captain's own VM.
  - On an InstaBox `agent-browser` machine, open [Managed sandboxes](docs/instabox-settings.png) and use **Watch** for view-only access or **Desktop** for control. **Browser** opens Chromium and shows the entire VM desktop. **Copy SSH** puts a five-minute credential on the clipboard after confirmation. Treat it as a secret.
  - **Fork** copies the machine’s disks to a new VM. **Snapshot** saves a disk image. Select **InstaBox snapshots** to refresh the list, then **Restore to new VM** on a ready snapshot. Both fork and restore require an available machine slot. Disk copies may contain credentials. Grant `images:read` to list snapshots, `images:write` to save them and `images:delete` only if deletion is needed.
  - The default template is `agent-browser`. Leave the size at `default` on the free plan. Nova lists machines it labels as managed and connects to `novad` through a private HTTPS port.

## Quick Start

### Launch the Desktop App

```bash
# Start local hub daemon + macOS GUI (auto-rebuilds Glitched Nova.app when repo sources change)
./scripts/start.sh

# Start hub + GUI for remote/phone pairing (0.0.0.0:3773 + pairing code)
./scripts/start.sh --remote

# Update to the tested version (the branch "stable"), and restart with the same options
./scripts/update.sh

# Run in development mode (~/.glitched-nova-dev, port 27481)
go run ./cmd/nova --dev

# Connect directly to a remote VPS hub
nova --hub https://hub.example.com --hub-pair NOVA-XXXX-XXXX
```

### Android Emulator Quick Start

```bash
# First-time setup: install Android SDK packages + NDK and create a Nova_Pixel AVD
./scripts/start-android.sh --setup

# Boot/reuse emulator, start local Mac hub, wire adb reverse, run mygo dev, and auto-pair
./scripts/start-android.sh

# Pair with an isolated dev hub and also open the macOS desktop GUI
./scripts/start-android.sh --dev --with-gui

# Build and install a standalone APK instead of running live-reload mygo dev
./scripts/start-android.sh --build-only
```

### Run a Headless Linux / VPS Hub

```bash
# Start novad on a remote server (non-loopback listen requires a remote token)
export NOVA_REMOTE_TOKEN="$(openssl rand -hex 32)"
novad --listen 0.0.0.0:27480

# Generate a one-time pairing code on the server
novad pair --ttl 10m

# Register and switch to the remote hub from your Mac
nova hub add --url https://hub.example.com --pair NOVA-XXXX-XXXX
nova hub list
```

### Environment Variables

| Variable | Purpose |
| --- | --- |
| `NOVA_DATA_DIR` | Override daemon data directory (default `~/.glitched-nova`, dev `~/.glitched-nova-dev`) |
| `NOVA_DEV` | Set to `1` or `true` to launch in isolated dev mode |
| `NOVA_HUB_URL` | Default remote hub URL for GUI/CLI startup |
| `NOVA_HUB_TOKEN` | Bearer token for authenticating against a remote hub |
| `NOVA_REMOTE_TOKEN` | Static remote bearer token for non-loopback `novad` listeners |
| `NOVA_DISABLE_KEYCHAIN` | Disable OS Keychain access (headless CI / test environments) |
| `NOVA_STOP_DAEMON_ON_QUIT` | Set to `1` to stop the local daemon when quitting the desktop app |
| `NOVA_SECRETS_ENV` | Path to the zero-exposure secrets env file populated for agent shells |
| `NOVA_WORKTREES_DIR` | Override default Git worktree storage directory (`nova/*` branches) |

## Build & Test

```bash
# Static analysis (MyGo UI & Go vet checks)
go tool mygo vet .

# Full race-enabled unit and integration test suite
CGO_ENABLED=1 go test -race -count=1 ./...

# Cross-compile slim headless Linux novad binary
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w" -o dist/novad-linux-amd64 ./cmd/novad

# Build signed macOS desktop app bundle (build/darwin-arm64/Glitched Nova.app)
go tool mygo build -skip-dmg
codesign --verify --deep --strict "build/darwin-arm64/Glitched Nova.app"
```
