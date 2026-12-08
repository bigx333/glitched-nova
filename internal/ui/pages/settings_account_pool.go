package pages

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

// poolAddPanel is which inline add form a provider card shows.
type poolAddPanel int

const (
	poolPanelNone poolAddPanel = iota
	poolPanelClaudeOAuth
	poolPanelClaudeAPIKey
)

// accountPoolState is the Account pool page's widget state. Pool data lives
// on AppState.PoolStatus; this holds drafts and in-flight logins only.
type accountPoolState struct {
	Busy         *ui.Signal[string] // key of the action in flight, "" when idle
	ConfirmID    *ui.Signal[string] // account whose Remove awaits confirmation
	AdvancedOpen *ui.Signal[bool]
	Threshold    *ui.Signal[string]
	AnthropicURL *ui.Signal[string]
	CodexURL     *ui.Signal[string]
	Clock        *ui.Signal[int] // ticks so reset countdowns stay current

	ClaudePanel *ui.Signal[poolAddPanel]
	ClaudeLogin *ui.Signal[protocol.PoolClaudeLoginStartResult]
	ClaudeCode  *ui.Signal[string]
	APIKey      *ui.Signal[string]
	APIKeyLabel *ui.Signal[string]

	CodexLogin   *ui.Signal[protocol.PoolCodexLoginStartResult]
	CodexTick    *ui.Signal[int]
	CodexMessage *ui.Signal[string]
}

func newAccountPoolState() accountPoolState {
	return accountPoolState{
		Busy:         ui.NewSignal(""),
		ConfirmID:    ui.NewSignal(""),
		AdvancedOpen: ui.NewSignal(false),
		Threshold:    ui.NewSignal(""),
		AnthropicURL: ui.NewSignal(""),
		CodexURL:     ui.NewSignal(""),
		Clock:        ui.NewSignal(0),
		ClaudePanel:  ui.NewSignal(poolPanelNone),
		ClaudeLogin:  ui.NewSignal(protocol.PoolClaudeLoginStartResult{}),
		ClaudeCode:   ui.NewSignal(""),
		APIKey:       ui.NewSignal(""),
		APIKeyLabel:  ui.NewSignal(""),
		CodexLogin:   ui.NewSignal(protocol.PoolCodexLoginStartResult{}),
		CodexTick:    ui.NewSignal(0),
		CodexMessage: ui.NewSignal(""),
	}
}

var poolProviders = []protocol.PoolProvider{protocol.PoolProviderClaude, protocol.PoolProviderCodex}

func poolProviderName(p protocol.PoolProvider) string {
	if p == protocol.PoolProviderCodex {
		return "Codex"
	}
	return "Claude"
}

// refreshPoolStatus reloads pool.status into AppState.
func refreshPoolStatus(st *state.AppState, onDone func(error)) {
	var res protocol.PoolStatus
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPoolStatus, nil, &res)
	}, func(err error) {
		if err == nil {
			st.SetPoolStatus(&res)
		}
		if onDone != nil {
			onDone(err)
		}
	})
}

// poolAction runs one pool RPC with busy tracking and an error toast, then
// reloads the pool status. onOK runs on the UI thread after a success.
func poolAction(st *state.AppState, ps *accountPoolState, busyKey, failTitle string, call func(ctx context.Context) error, onOK func()) {
	ps.Busy.Set(busyKey)
	runRPC(st, call, func(err error) {
		if ps.Busy.Peek() == busyKey {
			ps.Busy.Set("")
		}
		if err != nil {
			st.PushToast(state.ToastError, failTitle, err.Error())
		} else if onOK != nil {
			onOK()
		}
		refreshPoolStatus(st, nil)
	})
}

func poolSetConfig(st *state.AppState, ps *accountPoolState, busyKey string, u protocol.PoolConfigUpdate, onOK func()) {
	poolAction(st, ps, busyKey, "Could not update pool settings", func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPoolConfigSet, u, nil)
	}, onOK)
}

func poolAccountsFor(st *state.AppState, prov protocol.PoolProvider) []protocol.PoolAccountSummary {
	if st.PoolStatus == nil {
		return nil
	}
	var out []protocol.PoolAccountSummary
	for _, a := range st.PoolStatus.Accounts {
		if a.Provider == prov {
			out = append(out, a)
		}
	}
	slices.SortStableFunc(out, func(a, b protocol.PoolAccountSummary) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		return int(a.CreatedAt - b.CreatedAt)
	})
	return out
}

func poolRouted(st *state.AppState, prov protocol.PoolProvider) bool {
	if st.PoolStatus == nil {
		return false
	}
	if prov == protocol.PoolProviderCodex {
		return st.PoolStatus.Routing.Codex
	}
	return st.PoolStatus.Routing.Claude
}

func (p *Pages) renderSettingsAccountPool(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Settings.Pool
	c := ui.Current()
	if st.PoolStatus == nil {
		refreshPoolStatus(st, nil)
	}

	// Reset countdowns move with the clock, not only with new data.
	ui.Dynamic(func() {
		n := ps.Clock.Get()
		cancel := c.After(30*time.Second, func() { ps.Clock.Set(n + 1) })
		ui.OnCleanup(cancel)
	})

	loaded := func() bool {
		st.Track(state.DomainData)
		return st.PoolStatus != nil
	}

	setGroupTitle("Routing policy", func() {
		ui.Dynamic(func() {
			busy := ps.Busy.Get() == "refresh-all"
			theme.Button("pool-refresh-all", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "arrow.clockwise", Label: "Refresh all", Loading: busy}).
				OnClick(func() { poolRefreshAll(st, ps) })
		})
	})

	ui.Show(func() bool { return !loaded() }, func() {
		setBox("pool-unavailable").Children(func() {
			setBoxHeader("Account pool unavailable", "The daemon did not report pool status. Update novad, then select Refresh all.", nil)
		})
	})

	ui.Show(loaded, func() {
		p.renderPoolPolicyCard(st, ps, pal)
		for _, prov := range poolProviders {
			p.renderPoolProviderCard(st, ps, c, prov, pal)
		}
		p.renderPoolAdvanced(st, ps, q, pal)
	})
}

func poolRefreshAll(st *state.AppState, ps *accountPoolState) {
	if st.PoolStatus == nil {
		ps.Busy.Set("refresh-all")
		refreshPoolStatus(st, func(err error) {
			ps.Busy.Set("")
			if err != nil {
				st.PushToast(state.ToastError, "Could not load the account pool", err.Error())
			}
		})
		return
	}
	ids := make([]string, 0, len(st.PoolStatus.Accounts))
	for _, a := range st.PoolStatus.Accounts {
		ids = append(ids, a.ID)
	}
	poolAction(st, ps, "refresh-all", "Could not refresh usage", func(ctx context.Context) error {
		var errs []string
		for _, id := range ids {
			if err := st.Backend.Call(ctx, protocol.MethodPoolAccountRefreshUsage, protocol.PoolAccountRefreshParams{ID: id}, nil); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if len(errs) > 0 {
			return errors.New(strings.Join(errs, "; "))
		}
		return nil
	}, nil)
}

func (p *Pages) renderPoolPolicyCard(st *state.AppState, ps *accountPoolState, pal *ui.Memo[theme.Palette]) {
	setBox("pool-policy-card").Children(func() {
		setBoxHeader("Routing mode", "Pooled Claude and Codex traffic goes to one ready account at a time. When an account runs out, the next one takes over.", nil)
		ui.Row().Key("pool-mode-row").Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
			poolModeTile(st, ps, pal, "pool-mode-sequential", protocol.PoolRoutingSequential, "Sequential",
				"Uses accounts in priority order. A conversation stays on its account until that account runs out.")
			poolModeTile(st, ps, pal, "pool-mode-weekly-reset", protocol.PoolRoutingWeeklyReset, "Weekly reset",
				"Prefers the usable account whose weekly quota resets soonest, so quota that would expire is spent first. Returns to it when shorter limits clear.")
		})

		ui.Dynamic(func() {
			st.Track(state.DomainData)
			if st.PoolStatus == nil || st.PoolStatus.Parent == nil {
				return
			}
			parent := *st.PoolStatus.Parent
			busy := ps.Busy.Get()
			setInset("pool-parent-banner").Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
						theme.Label(theme.BodyStrong, "Parent pool detected", style.Color{})
						theme.Label(theme.Small, poolParentSummary(parent), style.Color{}).
							Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
					})
					ui.Row().Style(style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
						for _, mode := range []protocol.PoolParentMode{protocol.PoolParentProxy, protocol.PoolParentIsolate} {
							key := "pool-parent-" + string(mode)
							label := "Proxy"
							if mode == protocol.PoolParentIsolate {
								label = "Isolate"
							}
							v := theme.ButtonSecondary
							if parent.Mode == mode {
								v = theme.ButtonPrimary
							}
							theme.Button(key, theme.ButtonSpec{Variant: v, Size: theme.SizeCompact, Label: label, Loading: busy == key}).
								OnClick(func() {
									m := mode
									poolSetConfig(st, ps, key, protocol.PoolConfigUpdate{ParentMode: &m}, nil)
								})
						}
					})
				})
			})
		})
	})
}

func poolParentSummary(parent protocol.PoolParentStatus) string {
	var serves []string
	if parent.Availability.Claude {
		serves = append(serves, "Claude")
	}
	if parent.Availability.Codex {
		serves = append(serves, "Codex")
	}
	what := "no providers"
	if len(serves) > 0 {
		what = strings.Join(serves, " and ")
	}
	if parent.Mode == protocol.PoolParentIsolate {
		return fmt.Sprintf("%s serves %s. Isolate keeps this daemon on its own accounts.", parent.BaseURL, what)
	}
	return fmt.Sprintf("%s serves %s. Proxy sends pooled traffic through the parent.", parent.BaseURL, what)
}

func poolModeTile(st *state.AppState, ps *accountPoolState, pal *ui.Memo[theme.Palette], key string, mode protocol.PoolRoutingMode, title, desc string) {
	active := func() bool {
		st.Track(state.DomainData)
		return st.PoolStatus != nil && st.PoolStatus.Config.RoutingMode == mode
	}
	ui.ButtonBase().Key(key).
		Label(title).
		Style(
			style.Grow(1), style.Basis(240), style.Padding(theme.Space12), style.Gap(theme.Space4),
			style.Radius(theme.RowRadius), style.Cursor(style.CursorPointer),
			style.BorderWidth(1),
			style.BorderColor(func() style.Color {
				if active() {
					return pal.Get().Accent
				}
				return pal.Get().Hairline
			}),
			style.Background(func() style.Color {
				if active() {
					return pal.Get().Accent.Alpha(0.08)
				}
				return style.Color{}
			}),
		).
		OnClick(func() {
			if active() {
				return
			}
			m := mode
			poolSetConfig(st, ps, key, protocol.PoolConfigUpdate{RoutingMode: &m}, nil)
		}).
		Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					theme.Label(theme.BodyStrong, title, style.Color{})
					ui.Show(active, func() { theme.TonalChip(theme.ToneAccent, "Active") })
				})
				theme.Label(theme.Small, desc, style.Color{}).
					Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			})
		})
}

func (p *Pages) renderPoolProviderCard(st *state.AppState, ps *accountPoolState, c *ui.Context, prov protocol.PoolProvider, pal *ui.Memo[theme.Palette]) {
	name := poolProviderName(prov)
	pid := string(prov)

	routing := ui.NewSignal(poolRouted(st, prov))
	ui.Watch(func() bool {
		st.Track(state.DomainData)
		return poolRouted(st, prov)
	}, func(v, _ bool) {
		if routing.Peek() != v {
			routing.Set(v)
		}
	})

	setGroupTitle(name+" accounts", nil)
	setBox("pool-provider-" + pid).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12)).Children(func() {
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(theme.Space12)).Children(func() {
				theme.ProviderTile(pid, 28)
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
					theme.Label(theme.BodyStrong, "Route "+name+" through the pool", style.Color{})
					theme.Label(theme.Small, "When on, "+name+" threads use pooled accounts instead of the local CLI login.", style.Color{}).
						Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.MaxWidth(settingsDescWidth))
				})
			})
			ui.Switch(routing, "").
				Key("pool-routing-" + pid).
				Label(name + " pool routing").
				OnChange(func() {
					enabled := routing.Peek()
					poolAction(st, ps, "routing-"+pid, "Could not change "+name+" routing", func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodPoolRoutingSet, protocol.PoolRoutingSetParams{Provider: prov, Enabled: enabled}, nil)
					}, nil)
				})
		})

		ui.Row().Key("pool-add-row-"+pid).Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
			ui.Dynamic(func() {
				busy := ps.Busy.Get()
				theme.Button("pool-add-import-"+pid, theme.ButtonSpec{Variant: theme.ButtonSecondary, Icon: "square.and.arrow.down", Label: "Import local", Loading: busy == "import-"+pid,
					Tooltip: "Copy the " + name + " CLI login from this machine"}).
					Label("Import local " + name + " login").
					OnClick(func() {
						poolAction(st, ps, "import-"+pid, "Could not import the "+name+" login", func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodPoolAccountAdd, protocol.PoolAccountAddParams{Provider: prov, SourceKind: protocol.PoolAccountSourceImport}, nil)
						}, func() { st.PushToast(state.ToastSuccess, "Account imported", name+" login added to the pool.") })
					})
				theme.Button("pool-add-login-"+pid, theme.ButtonSpec{Variant: theme.ButtonSecondary, Icon: "person.crop.circle.badge.plus", Label: "Sign in", Loading: busy == "login-"+pid}).
					Label("Sign in to " + name).
					OnClick(func() { poolStartLogin(st, ps, prov) })
				if prov == protocol.PoolProviderClaude {
					theme.Button("pool-add-apikey-claude", theme.ButtonSpec{Variant: theme.ButtonSecondary, Icon: "key", Label: "Add API key"}).
						OnClick(func() {
							ps.ClaudePanel.Set(poolPanelClaudeAPIKey)
						})
				}
			})
		})

		if prov == protocol.PoolProviderClaude {
			poolClaudePanels(st, ps, c, pal)
		} else {
			poolCodexPanel(st, ps, c, pal)
		}

		ui.Show(func() bool {
			st.Track(state.DomainData)
			return len(poolAccountsFor(st, prov)) == 0
		}, func() {
			theme.Label(theme.Small, "No "+name+" accounts yet. Import the local login, sign in, or add an API key.", style.Color{}).
				Style(style.TextColor(func() style.Color { return pal.Get().TextMuted }))
		})

		setRows("pool-rows-"+pid, func() {
			ui.For(func() []string {
				st.Track(state.DomainData)
				accts := poolAccountsFor(st, prov)
				ids := make([]string, len(accts))
				for i, a := range accts {
					ids[i] = a.ID
				}
				return ids
			}, func(id string) string { return id }, func(id string) {
				poolAccountRow(st, ps, prov, id, pal)
			})
		})
	})
}

func poolStartLogin(st *state.AppState, ps *accountPoolState, prov protocol.PoolProvider) {
	pid := string(prov)
	if prov == protocol.PoolProviderClaude {
		var res protocol.PoolClaudeLoginStartResult
		ps.Busy.Set("login-" + pid)
		runRPC(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodPoolLoginClaudeStart, nil, &res)
		}, func(err error) {
			ps.Busy.Set("")
			if err != nil {
				st.PushToast(state.ToastError, "Could not start the Claude sign-in", err.Error())
				return
			}
			ps.ClaudeCode.Set("")
			ps.ClaudeLogin.Set(res)
			ps.ClaudePanel.Set(poolPanelClaudeOAuth)
		})
		return
	}
	var res protocol.PoolCodexLoginStartResult
	ps.Busy.Set("login-" + pid)
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPoolLoginCodexStart, nil, &res)
	}, func(err error) {
		ps.Busy.Set("")
		if err != nil {
			st.PushToast(state.ToastError, "Could not start the Codex sign-in", err.Error())
			return
		}
		ps.CodexMessage.Set("")
		ps.CodexTick.Set(0)
		ps.CodexLogin.Set(res)
	})
}

func poolClaudePanels(st *state.AppState, ps *accountPoolState, c *ui.Context, pal *ui.Memo[theme.Palette]) {
	ui.Show(func() bool { return ps.ClaudePanel.Get() == poolPanelClaudeOAuth }, func() {
		setInset("pool-claude-oauth").Children(func() {
			theme.Label(theme.BodyStrong, "Sign in to Claude", style.Color{})
			theme.Label(theme.Small, "Open the link, approve access, then paste the code the final page shows.", style.Color{}).
				Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			ui.Text(func() string { return ps.ClaudeLogin.Get().AuthorizeURL }).
				Style(theme.Mono.StyleAttr(), style.SingleLine(true), style.Width(style.Fill), style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			ui.Row().Style(style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
				setButton("pool-claude-open-url", "safari", "Open browser", false, func() {
					c.OpenURL(ps.ClaudeLogin.Peek().AuthorizeURL)
				})
				setButton("pool-claude-copy-url", "doc.on.doc", "Copy URL", false, func() {
					c.WriteClipboard(ps.ClaudeLogin.Peek().AuthorizeURL)
					st.PushToast(state.ToastSuccess, "Sign-in link copied", "")
				})
			})
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				setMonoField(ps.ClaudeCode).Placeholder("Paste the code").Key("pool-claude-code-input").Label("Claude authorization code").Style(style.Grow(1))
				ui.Dynamic(func() {
					busy := ps.Busy.Get() == "claude-complete"
					theme.Button("pool-claude-code-submit", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Complete", Loading: busy}).
						OnClick(func() { poolCompleteClaudeLogin(st, ps) })
				})
				setAction("pool-claude-login-cancel", theme.ButtonGhost, "", "Cancel", func() {
					ps.ClaudePanel.Set(poolPanelNone)
					ps.ClaudeLogin.Set(protocol.PoolClaudeLoginStartResult{})
					ps.ClaudeCode.Set("")
				})
			})
		})
	})

	ui.Show(func() bool { return ps.ClaudePanel.Get() == poolPanelClaudeAPIKey }, func() {
		setInset("pool-claude-apikey").Children(func() {
			theme.Label(theme.BodyStrong, "Add an Anthropic API key", style.Color{})
			theme.Label(theme.Small, "The key is stored by the daemon and never shown again.", style.Color{}).
				Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			setFieldLabel("API key")
			setMonoField(ps.APIKey).Password(true).Placeholder("sk-ant-…").Key("pool-apikey-input").Label("Anthropic API key").Style(style.Width(style.Fill))
			setFieldLabel("Label (optional)")
			setField(ps.APIKeyLabel).Placeholder("e.g. Team key").Key("pool-apikey-label").Label("API key label").Style(style.Width(style.Fill))
			ui.Row().Style(style.Gap(theme.Space8)).Children(func() {
				ui.Dynamic(func() {
					busy := ps.Busy.Get() == "apikey"
					theme.Button("pool-apikey-submit", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Save", Loading: busy}).
						Label("Save API key").
						OnClick(func() { poolSaveAPIKey(st, ps) })
				})
				setAction("pool-apikey-cancel", theme.ButtonGhost, "", "Cancel", func() {
					ps.ClaudePanel.Set(poolPanelNone)
					ps.APIKey.Set("")
					ps.APIKeyLabel.Set("")
				}).Label("Cancel API key")
			})
		})
	})
}

func poolCompleteClaudeLogin(st *state.AppState, ps *accountPoolState) {
	code := strings.TrimSpace(ps.ClaudeCode.Peek())
	if code == "" {
		st.PushToast(state.ToastError, "Paste the authorization code first", "")
		return
	}
	params := protocol.PoolClaudeLoginCompleteParams{SessionID: ps.ClaudeLogin.Peek().SessionID, Pasted: code}
	var acct protocol.PoolAccountSummary
	poolAction(st, ps, "claude-complete", "Claude sign-in failed", func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPoolLoginClaudeComplete, params, &acct)
	}, func() {
		ps.ClaudePanel.Set(poolPanelNone)
		ps.ClaudeLogin.Set(protocol.PoolClaudeLoginStartResult{})
		ps.ClaudeCode.Set("")
		st.PushToast(state.ToastSuccess, "Claude account added", acct.Label)
	})
}

func poolSaveAPIKey(st *state.AppState, ps *accountPoolState) {
	key := strings.TrimSpace(ps.APIKey.Peek())
	if key == "" {
		st.PushToast(state.ToastError, "Enter an API key first", "")
		return
	}
	params := protocol.PoolAccountAddParams{
		Provider:   protocol.PoolProviderClaude,
		SourceKind: protocol.PoolAccountSourceAPIKey,
		APIKey:     key,
		Label:      strings.TrimSpace(ps.APIKeyLabel.Peek()),
	}
	poolAction(st, ps, "apikey", "Could not add the API key", func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPoolAccountAdd, params, nil)
	}, func() {
		ps.ClaudePanel.Set(poolPanelNone)
		ps.APIKey.Set("")
		ps.APIKeyLabel.Set("")
		st.PushToast(state.ToastSuccess, "API key added", "")
	})
}

func poolCodexPanel(st *state.AppState, ps *accountPoolState, c *ui.Context, pal *ui.Memo[theme.Palette]) {
	active := func() bool { return ps.CodexLogin.Get().SessionID != "" }

	// Poll the device login once per interval while it is open.
	ui.Dynamic(func() {
		login := ps.CodexLogin.Get()
		tick := ps.CodexTick.Get()
		if login.SessionID == "" {
			return
		}
		cancel := c.After(time.Second, func() {
			if ps.CodexLogin.Peek().SessionID != login.SessionID {
				return
			}
			next := tick + 1
			ps.CodexTick.Set(next)
			if login.ExpiresAt > 0 && time.Now().UnixMilli() >= login.ExpiresAt {
				ps.CodexLogin.Set(protocol.PoolCodexLoginStartResult{})
				ps.CodexMessage.Set("The code expired. Select Sign in to get a new one.")
				return
			}
			every := int(max(1, (login.IntervalMS+999)/1000))
			if next%every == 0 {
				poolPollCodex(st, ps, login.SessionID)
			}
		})
		ui.OnCleanup(cancel)
	})

	ui.Show(func() bool { return !active() && ps.CodexMessage.Get() != "" }, func() {
		ui.Text(func() string { return ps.CodexMessage.Get() }).
			Style(theme.Small.StyleAttr(), style.TextColor(func() style.Color { return pal.Get().Tone(theme.ToneDanger).Ink }))
	})

	ui.Show(active, func() {
		setInset("pool-codex-login").Children(func() {
			theme.Label(theme.BodyStrong, "Sign in to Codex", style.Color{})
			theme.Label(theme.Small, "Open the verification page and enter this code.", style.Color{}).
				Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			ui.Text(func() string { return ps.CodexLogin.Get().UserCode }).
				Style(theme.Mono.StyleAttr(), style.FontSize(24), style.LetterSpacing(2), style.TextColor(style.Palette.Text))
			ui.Row().Style(style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
				setButton("pool-codex-copy-code", "doc.on.doc", "Copy code", false, func() {
					c.WriteClipboard(ps.CodexLogin.Peek().UserCode)
					st.PushToast(state.ToastSuccess, "Code copied", "")
				})
				setButton("pool-codex-open-url", "safari", "Open verification page", false, func() {
					c.OpenURL(ps.CodexLogin.Peek().VerificationURI)
				})
				setAction("pool-codex-login-cancel", theme.ButtonGhost, "", "Cancel", func() {
					poolCancelCodex(st, ps)
				}).Label("Cancel Codex sign-in")
			})
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				theme.Spinner(12, style.Color{})
				ui.Text(func() string {
					_ = ps.CodexTick.Get()
					return poolCodexWaitingText(ps.CodexLogin.Get(), time.Now())
				}).Style(theme.Small.StyleAttr(), style.TextColor(func() style.Color { return pal.Get().TextMuted }))
			})
		})
	})
}

func poolCodexWaitingText(login protocol.PoolCodexLoginStartResult, now time.Time) string {
	if login.ExpiresAt <= 0 {
		return "Waiting for authorization…"
	}
	left := time.UnixMilli(login.ExpiresAt).Sub(now)
	if left < 0 {
		left = 0
	}
	return "Waiting for authorization · expires in " + state.FormatDurationShort(left.Round(time.Second))
}

func poolPollCodex(st *state.AppState, ps *accountPoolState, session string) {
	var res protocol.PoolCodexLoginPollResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPoolLoginCodexPoll, protocol.PoolCodexLoginPollParams{SessionID: session}, &res)
	}, func(err error) {
		if ps.CodexLogin.Peek().SessionID != session {
			return // cancelled or replaced while the poll ran
		}
		if err != nil {
			return // a transient failure; the next tick polls again
		}
		switch res.Status {
		case protocol.PoolLoginComplete:
			ps.CodexLogin.Set(protocol.PoolCodexLoginStartResult{})
			label := ""
			if res.Account != nil {
				label = res.Account.Label
			}
			st.PushToast(state.ToastSuccess, "Codex account added", label)
			refreshPoolStatus(st, nil)
		case protocol.PoolLoginError:
			ps.CodexLogin.Set(protocol.PoolCodexLoginStartResult{})
			ps.CodexMessage.Set(nonEmpty(res.Message, "Codex sign-in failed."))
		}
	})
}

func poolCancelCodex(st *state.AppState, ps *accountPoolState) {
	session := ps.CodexLogin.Peek().SessionID
	ps.CodexLogin.Set(protocol.PoolCodexLoginStartResult{})
	ps.CodexMessage.Set("")
	if session == "" {
		return
	}
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPoolLoginCodexCancel, protocol.PoolCodexLoginCancelParams{SessionID: session}, nil)
	}, nil)
}

func poolAccountRow(st *state.AppState, ps *accountPoolState, prov protocol.PoolProvider, id string, pal *ui.Memo[theme.Palette]) {
	setListItem("pool-acct-"+id).Style(style.Padding(theme.Space12, 0), style.Align(style.Start)).Children(func() {
		ui.Dynamic(func() {
			st.Track(state.DomainData)
			_ = ps.Clock.Get()
			busy := ps.Busy.Get()
			confirm := ps.ConfirmID.Get() == id
			accts := poolAccountsFor(st, prov)
			idx := slices.IndexFunc(accts, func(a protocol.PoolAccountSummary) bool { return a.ID == id })
			if idx < 0 {
				return
			}
			a := accts[idx]
			now := time.Now()
			threshold := st.PoolStatus.Config.SwitchThreshold

			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space8)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Wrap(true), style.Gap(theme.Space6)).Children(func() {
					theme.Label(theme.BodyStrong, a.Label, style.Color{}).Style(style.SingleLine(true))
					if a.Email != "" && !strings.EqualFold(a.Email, a.Label) {
						theme.Label(theme.Small, a.Email, style.Color{}).
							Style(style.SingleLine(true), style.TextColor(func() style.Color { return pal.Get().TextMuted }))
					}
					theme.NeutralChip(poolTierLabel(a))
					tone, label := poolStatusChip(a, now, threshold)
					if tone == theme.ToneNeutral {
						theme.NeutralChip(label)
					} else {
						theme.TonalChip(tone, label)
					}
				})
				if a.Status == protocol.PoolStatusError && a.Error != "" {
					theme.Label(theme.Small, a.Error, style.Color{}).
						Style(style.TextColor(func() style.Color { return pal.Get().Tone(theme.ToneDanger).Ink }))
				}
				if windows := poolQuotaWindows(a); len(windows) > 0 {
					ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
						for _, w := range windows {
							ui.Column().Style(style.Grow(1), style.Basis(140), style.MinWidth(120)).Children(func() {
								usage.WindowRows("pool-q-"+id, theme.Palette{}, protocol.ProviderRateLimits{Windows: []protocol.RateLimitWindow{w}}, now)
							})
						}
					})
				}
			})

			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
				poolIconButton("pool-up-"+id, "chevron.up", "Move up", "Move "+a.Label+" up", idx == 0, false, func() {
					poolMove(st, ps, prov, id, -1)
				})
				poolIconButton("pool-down-"+id, "chevron.down", "Move down", "Move "+a.Label+" down", idx == len(accts)-1, false, func() {
					poolMove(st, ps, prov, id, 1)
				})
				poolIconButton("pool-refresh-"+id, "arrow.clockwise", "Refresh usage", "Refresh "+a.Label+" usage", false, busy == "refresh-"+id, func() {
					poolAction(st, ps, "refresh-"+id, "Could not refresh usage", func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodPoolAccountRefreshUsage, protocol.PoolAccountRefreshParams{ID: id}, nil)
					}, nil)
				})
				toggleLabel, method := "Disable", protocol.MethodPoolAccountDisable
				if !a.Enabled {
					toggleLabel, method = "Enable", protocol.MethodPoolAccountEnable
				}
				theme.Button("pool-toggle-"+id, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: toggleLabel, Loading: busy == "toggle-"+id}).
					Label(toggleLabel + " " + a.Label).
					OnClick(func() {
						poolAction(st, ps, "toggle-"+id, "Could not "+strings.ToLower(toggleLabel)+" the account", func(ctx context.Context) error {
							return st.Backend.Call(ctx, method, protocol.PoolAccountIDParams{ID: id}, nil)
						}, nil)
					})
				if confirm {
					theme.Button("pool-remove-confirm-"+id, theme.ButtonSpec{Variant: theme.ButtonPrimary, Size: theme.SizeCompact, Label: "Confirm remove", Loading: busy == "remove-"+id}).
						Label("Confirm remove " + a.Label).
						OnClick(func() {
							poolAction(st, ps, "remove-"+id, "Could not remove the account", func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodPoolAccountRemove, protocol.PoolAccountIDParams{ID: id}, nil)
							}, func() { ps.ConfirmID.Set("") })
						})
				} else {
					poolIconButton("pool-remove-"+id, "trash", "Remove", "Remove "+a.Label, false, false, func() {
						ps.ConfirmID.Set(id)
					})
				}
			})
		})
	})
}

func poolIconButton(key, icon, tooltip, name string, disabled, loading bool, onClick func()) {
	theme.Button(key, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: icon, Tooltip: tooltip, Disabled: disabled, Loading: loading}).
		Label(name).
		OnClick(onClick)
}

// poolMove swaps an account with its neighbor and sends the full order.
func poolMove(st *state.AppState, ps *accountPoolState, prov protocol.PoolProvider, id string, delta int) {
	accts := poolAccountsFor(st, prov)
	ids := make([]string, len(accts))
	for i, a := range accts {
		ids[i] = a.ID
	}
	i := slices.Index(ids, id)
	j := i + delta
	if i < 0 || j < 0 || j >= len(ids) {
		return
	}
	ids[i], ids[j] = ids[j], ids[i]
	poolAction(st, ps, "move-"+id, "Could not reorder accounts", func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPoolAccountReorder, protocol.PoolAccountReorderParams{Provider: prov, AccountIDs: ids}, nil)
	}, nil)
}

func poolTierLabel(a protocol.PoolAccountSummary) string {
	if a.Kind == protocol.PoolAccountKindAPIKey {
		return "API key"
	}
	tier := strings.ToLower(a.SubscriptionType + " " + a.RateLimitTier)
	for _, t := range []struct{ match, label string }{{"max", "Max"}, {"pro", "Pro"}, {"plus", "Plus"}, {"team", "Team"}, {"enterprise", "Enterprise"}} {
		if strings.Contains(tier, t.match) {
			return t.label
		}
	}
	return "OAuth"
}

// poolStatusChip names an account's router state for its chip.
func poolStatusChip(a protocol.PoolAccountSummary, now time.Time, threshold float64) (theme.Tone, string) {
	if !a.Enabled || a.Status == protocol.PoolStatusDisabled {
		return theme.ToneNeutral, "Disabled"
	}
	switch a.Status {
	case protocol.PoolStatusHeld:
		return theme.ToneWarning, "Held"
	case protocol.PoolStatusExhausted:
		if at := poolExhaustedUntil(a, threshold); at != nil && at.After(now) {
			return theme.ToneDanger, "Exhausted · resets in " + state.FormatDurationShort(at.Sub(now))
		}
		return theme.ToneDanger, "Exhausted"
	case protocol.PoolStatusError:
		return theme.ToneDanger, "Error"
	}
	return theme.ToneSuccess, "Ready"
}

// poolExhaustedUntil returns when every window at or over threshold has
// reset, falling back to the router's hold.
func poolExhaustedUntil(a protocol.PoolAccountSummary, threshold float64) *time.Time {
	var latest *time.Time
	for _, w := range poolQuotaWindows(a) {
		if w.UsedPercent == nil || w.ResetsAt == nil || *w.UsedPercent < threshold*100 {
			continue
		}
		if latest == nil || w.ResetsAt.After(*latest) {
			latest = w.ResetsAt
		}
	}
	if latest == nil && a.HeldUntil != nil {
		t := time.UnixMilli(*a.HeldUntil)
		latest = &t
	}
	return latest
}

func poolWindow(id, label, scope string, kind protocol.RateLimitWindowKind, util *float64, resetMS *int64, status string) protocol.RateLimitWindow {
	w := protocol.RateLimitWindow{ID: id, Kind: kind, Label: label, Scope: scope, Status: status}
	if util != nil {
		pct := *util * 100
		w.UsedPercent = &pct
	}
	if resetMS != nil {
		t := time.UnixMilli(*resetMS)
		w.ResetsAt = &t
	}
	return w
}

func poolWindowLabel(w protocol.PoolLimitWindow) string {
	if w.WindowMinutes == nil {
		return strings.ToUpper(string(w.Slot[:1])) + string(w.Slot[1:])
	}
	m := *w.WindowMinutes
	switch {
	case m%1440 == 0:
		return strconv.Itoa(m/1440) + "D"
	case m%60 == 0:
		return strconv.Itoa(m/60) + "H"
	}
	return strconv.Itoa(m) + "M"
}

// poolQuotaWindows turns an account's observed quota into usage windows:
// 5H, 7D and per-family weekly for Claude; the reported windows for Codex.
func poolQuotaWindows(a protocol.PoolAccountSummary) []protocol.RateLimitWindow {
	var out []protocol.RateLimitWindow
	if a.Provider == protocol.PoolProviderCodex && len(a.LimitWindows) > 0 {
		for _, w := range a.LimitWindows {
			kind := protocol.RateLimitSession
			if w.WindowMinutes != nil && *w.WindowMinutes >= 1440 {
				kind = protocol.RateLimitWeekly
			}
			out = append(out, poolWindow(string(w.Slot), poolWindowLabel(w), "", kind, w.Utilization, w.ResetAt, w.Status))
		}
		return out
	}
	if a.FiveHourUtilization != nil || a.FiveHourResetAt != nil {
		out = append(out, poolWindow("five_hour", "5H", "", protocol.RateLimitSession, a.FiveHourUtilization, a.FiveHourResetAt, a.FiveHourStatus))
	}
	if a.SevenDayUtilization != nil || a.SevenDayResetAt != nil {
		out = append(out, poolWindow("seven_day", "7D", "", protocol.RateLimitWeekly, a.SevenDayUtilization, a.SevenDayResetAt, a.SevenDayStatus))
	}
	for _, f := range protocol.AllPoolModelFamilies() {
		q := a.FamilyWeekly.Get(f)
		if q == nil {
			continue
		}
		name := strings.ToUpper(string(f[:1])) + string(f[1:])
		out = append(out, poolWindow("family_"+string(f), name+" 7D", name, protocol.RateLimitWeekly, q.Utilization, q.ResetAt, q.Status))
	}
	return out
}

func (p *Pages) renderPoolAdvanced(st *state.AppState, ps *accountPoolState, q func() string, pal *ui.Memo[theme.Palette]) {
	setGroupTitle("Advanced", func() {
		ui.Dynamic(func() {
			open := ps.AdvancedOpen.Get()
			icon, label := "chevron.down", "Show"
			if open {
				icon, label = "chevron.up", "Hide"
			}
			theme.Button("pool-advanced-toggle", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: icon, Label: label}).
				Label(label + " advanced pool settings").
				OnClick(func() {
					if !ps.AdvancedOpen.Peek() && st.PoolStatus != nil {
						cfg := st.PoolStatus.Config
						ps.Threshold.Set(strconv.FormatFloat(cfg.SwitchThreshold, 'f', -1, 64))
						ps.AnthropicURL.Set(cfg.AnthropicUpstreamBaseURL)
						ps.CodexURL.Set(cfg.CodexUpstreamBaseURL)
					}
					ps.AdvancedOpen.Set(!ps.AdvancedOpen.Peek())
				})
		})
	})

	ui.Show(func() bool { return ps.AdvancedOpen.Get() }, func() {
		setCard("pool-advanced-card", func() {
			settingRowItem("pool-threshold", "Quota switch threshold", "Move to the next account when a usage window reaches this fraction, from above 0 up to 1.", "threshold quota switch failover", q, pal, func() {
				setMonoField(ps.Threshold).Key("pool-threshold-input").Label("Switch threshold value").Style(style.Width(80))
				setButton("pool-threshold-save", "", "Save", false, func() {
					v, err := strconv.ParseFloat(strings.TrimSpace(ps.Threshold.Peek()), 64)
					if err != nil || !(v > 0 && v <= 1) {
						st.PushToast(state.ToastError, "Threshold must be above 0 and at most 1", "")
						return
					}
					poolSetConfig(st, ps, "threshold", protocol.PoolConfigUpdate{SwitchThreshold: &v}, nil)
				}).Label("Save threshold")
			})
			setBox("pool-upstreams").Style(style.Background(style.Color{})).Children(func() {
				setBoxHeader("Upstream base URLs", "Where pooled requests go. Change these only for a corporate proxy or a test server.", nil)
				setFieldLabel("Anthropic")
				setMonoField(ps.AnthropicURL).Key("pool-anthropic-url-input").Label("Anthropic upstream base URL").Style(style.Width(style.Fill))
				setFieldLabel("Codex")
				setMonoField(ps.CodexURL).Key("pool-codex-url-input").Label("Codex upstream base URL").Style(style.Width(style.Fill))
				ui.Row().Children(func() {
					setButton("pool-urls-save", "", "Save URLs", false, func() {
						a := strings.TrimSpace(ps.AnthropicURL.Peek())
						cx := strings.TrimSpace(ps.CodexURL.Peek())
						poolSetConfig(st, ps, "urls", protocol.PoolConfigUpdate{AnthropicUpstreamBaseURL: &a, CodexUpstreamBaseURL: &cx}, nil)
					})
				})
			})
			setBox("pool-tokens").Style(style.Background(style.Color{})).Children(func() {
				setBoxHeader("Machine tokens", "Each paired machine reaches this pool with its own token. Rotating keeps the old token valid for a short grace period.", nil)
				setRows("pool-token-rows", func() {
					ui.For(func() []protocol.PoolHubTokenSummary {
						st.Track(state.DomainData)
						if st.PoolStatus == nil {
							return nil
						}
						return slices.Clone(st.PoolStatus.Hosts)
					}, func(h protocol.PoolHubTokenSummary) string { return h.HostID }, func(h protocol.PoolHubTokenSummary) {
						name := nonEmpty(h.HostName, h.HostID)
						setListItem("pool-token-" + h.HostID).Children(func() {
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
								theme.Label(theme.BodyStrong, name, style.Color{}).Style(style.SingleLine(true))
								theme.Label(theme.Small, poolTokenMeta(h, time.Now()), style.Color{}).
									Style(style.TextColor(func() style.Color { return pal.Get().TextMuted }))
							})
							setButton("pool-rotate-"+h.HostID, "arrow.triangle.2.circlepath", "Rotate", false, func() {
								host := h.HostID
								poolAction(st, ps, "rotate-"+host, "Could not rotate the token", func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodPoolTokenRotate, protocol.PoolTokenRotateParams{HostID: host}, nil)
								}, func() { st.PushToast(state.ToastSuccess, "Token rotated", name) })
							}).Label("Rotate token for " + name)
						})
					})
				})
			})
		})
	})
}

func poolTokenMeta(h protocol.PoolHubTokenSummary, now time.Time) string {
	minted := time.UnixMilli(h.MintedAt)
	used := "never used"
	if h.LastUsedAt != nil {
		t := time.UnixMilli(*h.LastUsedAt)
		used = "used " + state.FormatLastSeen(&t, now)
	}
	return "Minted " + state.FormatLastSeen(&minted, now) + " · " + used
}
