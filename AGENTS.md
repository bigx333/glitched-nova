# Glitched Nova

Glitched Nova is a native Go desktop app built with MyGo (`github.com/egoist/mygo`) and a local or remote daemon (`cmd/novad`).

## UI architecture

- Read colors from `theme.Current()` or `theme.PaletteFromContext(c)` instead of writing literal hex values in views.
- Use the tokens and primitives in `internal/ui/theme` for typography, spacing, radii, and controls.

### Key visual files

Most of the app's visual identity lives in these files:

- **Tokens, surfaces, and primitives:** `internal/ui/theme/palette.go`, `internal/ui/theme/tokens.go`, `internal/ui/theme/surfaces.go`, `internal/ui/theme/components.go`, `internal/ui/theme/button.go`, `internal/ui/theme/glitched.go`.
- **Window chrome and shell:** `cmd/nova/gui.go` (`mygo.WindowOptions`), `internal/ui/shell/shell.go`, `internal/ui/shell/tabstrip.go`, `internal/ui/shell/sidebar.go`, `internal/ui/shell/overlays.go`.
- **Primary workspace:** `internal/ui/thread/home.go`, `internal/ui/thread/composer.go`, `internal/ui/thread/timeline.go`.

### Visual verification caveat

`ui.NewTester` and `scripts/ui-gallery.sh` render on a software rasterizer where `gpuAccelerated` is `false`. GPU-gated effects (`theme.Frosted`, `theme.WorkingGlow`, `theme.ShimmerText`, `plugins/glass`, and `.kage` shaders) fall back to flat fills there. To inspect glass, blur, or shader changes, capture screenshots from the real macOS GPU window using `.agents/skills/verify-nova/scripts/control-nova ui screenshot`.

### UI test invariants

- Keep WCAG contrast (`theme.ContrastText` and `theme.ContrastFaint`), live Light and Dark appearance switching without remounting, `ReduceMotion` handling, and no clipped or overlapping controls.
- Update matching label or layout tests when a change intentionally renames controls, reshapes toolbars, or moves navigation.

## Commands and skills

- Run UI tests: `scripts/test-ui.sh`. It runs all of `./internal/ui/...` and `./cmd/nova/...`, splitting the slow packages across processes.
- Run one slow UI package: `scripts/test-shards.sh ./cmd/nova`
- Before opening a PR or pushing to one, run the full suite as CI does on a Mac: `CGO_ENABLED=0 go test -race -count=1 ./...`
- CI runs the full suite on Linux for each push (`ci.yml`), and on a Mac for `main` and for PRs that touch what depends on macOS or have the label `test on mac` (`macos.yml`). Both also run by hand for a branch. `scripts/citest` divides the tests and checks that all of them ran.
- Test several approved PRs together on GitHub before merging them: `scripts/test-group.sh <name> <pr>@<approved commit>...`. After `gh run rerun --failed` on its run, `scripts/test-group.sh --run <run ID>` gives the result again.
- Run MyGo static checks: `go tool mygo vet .`
- Type-check the phone app for Android and iOS, without an NDK or Xcode: `go run ./scripts/phonetypes`
- Load MyGo version-matched guidance: `go tool mygo skills`
- Verify the real desktop app, daemon, CLI, and MCP server in an isolated sandbox: read `.agents/skills/verify-nova/SKILL.md`.
