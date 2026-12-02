# Glitched Nova Real-Model Evals

This directory contains opt-in end-to-end evaluations gated behind the `eval` Go build tag (`//go:build eval`). Normal `go test ./...` skips all live evaluations and runs only the lightweight package guard in `doc_test.go`.

## What the suite verifies

- **Provider CLI & MCP schemas (`mcp_and_providers_eval_test.go`)**: Boots a real in-process `novad` server with Nova's built-in stdio MCP server and runs smoke turns against real local `agy` (Antigravity / `gemini-4-neon`), `claude`, and `codex` CLIs. Fails immediately on `400 INVALID_ARGUMENT`, `missing field`, or `function_declarations` schema errors.
- **Local Captain bootstrap (`captain_eval_test.go`)**: Launches a real local Captain (`AutoStart: true`) using the first installed and authenticated provider (`antigravity`, `claude`, or `codex`) and checks clean bootstrap completion, `captain.list`, and `captain.crewList`.
- **Docker sandbox Captain E2E (`docker_sandbox_eval_test.go`)**: Provisions an ephemeral local Docker sandbox (`providerId: "docker", ephemeral: true`), verifies `provider.list` on the container host reports `claude` and `codex` available, exercises remote `captain.create`/`captain.list`/`captain.update`/`captain.crewList`, and confirms `thread.delete` removes the ephemeral container automatically.

Tests automatically skip (`t.Skipf`) when a required provider CLI is missing, unauthenticated, or when the local Docker socket is unreachable.

## Running evals

Run the entire opt-in eval suite:

```sh
CGO_ENABLED=0 go test -tags=eval -v -timeout=10m ./evals/...
```

Run a single targeted eval:

```sh
# Antigravity (agy) MCP schema & turn smoke test
CGO_ENABLED=0 go test -tags=eval -v -timeout=3m -run TestEval_AntigravityMCPSchemaAndTurn ./evals/...

# Claude Code MCP smoke test
CGO_ENABLED=0 go test -tags=eval -v -timeout=3m -run TestEval_ClaudeBasicTurnWithMCP ./evals/...

# Codex CLI MCP smoke test
CGO_ENABLED=0 go test -tags=eval -v -timeout=3m -run TestEval_CodexBasicTurnWithMCP ./evals/...

# Local Captain bootstrap
CGO_ENABLED=0 go test -tags=eval -v -timeout=5m -run TestEval_LocalCaptainBootstrap ./evals/...

# Ephemeral Docker sandbox Captain E2E
CGO_ENABLED=0 go test -tags=eval -v -timeout=10m -run TestEval_DockerSandboxCaptainE2E ./evals/...
```

## Optional environment overrides

- `NOVA_EVAL_ANTIGRAVITY_MODEL`: Override the Antigravity model (default: `gemini-4-neon`).
- `NOVA_EVAL_CLAUDE_MODEL`: Override the Claude model (default: provider default).
- `NOVA_EVAL_CODEX_MODEL`: Override the Codex model (default: provider default).
