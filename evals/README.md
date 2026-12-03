# Glitched Nova Real-Model Evals

This directory contains opt-in end-to-end evaluations gated behind the `eval` Go build tag (`//go:build eval`). Normal `go test ./...` skips all live evaluations and runs only the lightweight package guard in `doc_test.go`.

## What the suite verifies (8 evals)

- **Provider CLI & MCP schemas (`mcp_and_providers_eval_test.go`)**:
  1. `TestEval_AntigravityMCPSchemaAndTurn`: Boots an in-process `novad` with Nova's stdio MCP server and runs a smoke turn against real local `agy` (Antigravity / `gemini-4-neon`), failing immediately on `400 INVALID_ARGUMENT`, `missing field`, or `function_declarations` schema errors.
  2. `TestEval_ClaudeBasicTurnWithMCP`: Runs a real smoke turn against local `claude` with Nova's stdio MCP server injected.
  3. `TestEval_CodexBasicTurnWithMCP`: Runs a real smoke turn against local `codex` with Nova's stdio MCP server injected.
- **Local Captain bootstrap (`captain_eval_test.go`)**:
  4. `TestEval_LocalCaptainBootstrap`: Launches a real local Captain (`AutoStart: true`) using the first installed and authenticated provider (`antigravity`, `claude`, or `codex`) and verifies bootstrap completion, `captain.list`, and `captain.crewList`.
- **Docker sandbox Captain E2E (`docker_sandbox_eval_test.go`)**:
  5. `TestEval_DockerSandboxCaptainE2E`: Provisions an ephemeral local Docker sandbox (`providerId: "docker", ephemeral: true`), verifies `provider.list` on the container host reports `claude` and `codex` available, exercises remote `captain.create`/`captain.list`/`captain.update`/`captain.crewList`, and confirms `thread.delete` removes the ephemeral container automatically.
- **Live orchestration & workflow evals (`workflow_eval_test.go`)**:
  6. `TestEval_ClarifyNeedsYouAndConfirmWake`: Prompts a live provider to invoke non-blocking `nova_clarify_questions` with options `"Alpha"` and `"Beta"`, verifies a pending `RequestKindClarify` card persists after turn completion, resolves it via `request.resolve` (`decision: "confirm"`, choosing `"Beta"`), and asserts the idle thread wakes automatically and acknowledges `"Beta"`.
  7. `TestEval_CaptainReactorCrewWake`: Creates a Captain and a child crew thread (`parentThreadId` + `captainId`), runs a real turn on the crew thread, and asserts `CaptainReactor` automatically wakes the Captain and persists a structured `TurnItemKindNotification` item on the Captain's timeline (with no fake user message).
  8. `TestEval_ProviderSwitchContextHandoff`: Requires at least 2 installed and authenticated local providers; sends turn 1 on provider A with a unique canary phrase (`NOVA_HANDOFF_CANARY_7429`), switches the same thread to provider B via `thread.update`, and asserts turn 2 recalls the canary via Nova's `Context handoff (full_thread_summary)` preamble.

Tests automatically skip (`t.Skipf`) when a required provider CLI is missing or unauthenticated, when fewer than 2 providers are available (for `TestEval_ProviderSwitchContextHandoff`), or when the local Docker socket is unreachable.

## Running evals

Use the helper script [`scripts/run-evals.sh`](../scripts/run-evals.sh) (recommended):

```sh
# Run all 8 live evals (default pattern: ^TestEval_, default timeout: 10m)
./scripts/run-evals.sh

# Run a single targeted eval
./scripts/run-evals.sh TestEval_ClarifyNeedsYouAndConfirmWake
./scripts/run-evals.sh TestEval_CaptainReactorCrewWake --timeout 5m
./scripts/run-evals.sh TestEval_ProviderSwitchContextHandoff --timeout 6m

# Run a subset by regex with a custom timeout
./scripts/run-evals.sh 'TestEval_(Clarify|CaptainReactor|ProviderSwitch)' --timeout 12m
```

Or invoke `go test` directly:

```sh
# Entire opt-in eval suite
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=10m ./evals/...

# Individual evals
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=3m -run TestEval_AntigravityMCPSchemaAndTurn ./evals/...
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=3m -run TestEval_ClaudeBasicTurnWithMCP ./evals/...
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=3m -run TestEval_CodexBasicTurnWithMCP ./evals/...
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=5m -run TestEval_LocalCaptainBootstrap ./evals/...
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=10m -run TestEval_DockerSandboxCaptainE2E ./evals/...
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=5m -run TestEval_ClarifyNeedsYouAndConfirmWake ./evals/...
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=5m -run TestEval_CaptainReactorCrewWake ./evals/...
CGO_ENABLED=0 go test -tags=eval -v -count=1 -timeout=6m -run TestEval_ProviderSwitchContextHandoff ./evals/...
```

## Optional environment overrides

- `NOVA_EVAL_ANTIGRAVITY_MODEL`: Override the Antigravity model (default: `gemini-4-neon`).
- `NOVA_EVAL_CLAUDE_MODEL`: Override the Claude model (default: provider default).
- `NOVA_EVAL_CODEX_MODEL`: Override the Codex model (default: provider default).
