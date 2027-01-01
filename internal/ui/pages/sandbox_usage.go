package pages

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// sandboxUsageLine is the line in the row of a sandbox provider, under its account,
// that says what the account has left or uses. It isn't there while text is empty.
func sandboxUsageLine(key string, text func() string, pal *ui.Memo[theme.Palette]) {
	ui.Show(func() bool { return text() != "" }, func() {
		theme.Small.Apply(ui.Text(text)).Key(key).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
	})
}

// sandboxAccountLine is the text for sandboxUsageLine. It leaves out what isn't known.
func sandboxAccountLine(a protocol.SandboxAccount) string {
	var parts []string
	if a.StartsPerDay > 0 {
		parts = append(parts, fmt.Sprintf("%d of %d starts left today", a.StartsLeft, a.StartsPerDay))
	}
	if a.WalletDollars != nil {
		parts = append(parts, "Wallet "+dollars(*a.WalletDollars))
	}
	if a.DiskLimitGiB > 0 {
		parts = append(parts, fmt.Sprintf("Disk %d of %d GiB", a.DiskGiB, a.DiskLimitGiB))
	} else if a.DiskGiB > 0 {
		parts = append(parts, fmt.Sprintf("Disk %d GiB", a.DiskGiB))
	}
	return strings.Join(parts, " · ")
}

func dollars(v float64) string {
	if v < 0 {
		return fmt.Sprintf("-$%.2f", -v)
	}
	return fmt.Sprintf("$%.2f", v)
}

// followSandboxAccount asks the hub about the account at a provider once its row
// shows, and after each change of the login or the hub. It returns what is known.
func (ss *settingsPageState) followSandboxAccount(st *state.AppState, id protocol.SandboxProviderID, cred func() protocol.SandboxCredentialStatus) func() protocol.SandboxAccount {
	type of struct {
		epoch     uint64
		connected bool
		login     string // a key can take the place of another
	}
	shown := func() of {
		c := cred()
		return of{st.HubEpoch(), c.Configured, c.MaskedHint}
	}
	set := func(a protocol.SandboxAccount) {
		all := maps.Clone(ss.sandboxAccounts.Peek())
		if all == nil {
			all = map[protocol.SandboxProviderID]protocol.SandboxAccount{}
		}
		all[id] = a
		ss.sandboxAccounts.Set(all)
	}
	ui.Watch(func() of {
		st.Track(state.DomainConnection, state.DomainData)
		return shown()
	}, func(now, _ of) {
		set(protocol.SandboxAccount{})
		if !now.connected || st.Backend == nil {
			return
		}
		pinned := pinBackendCall(st.Backend)
		var account protocol.SandboxAccount
		runRPC(st, func(ctx context.Context) error {
			return pinned(ctx, protocol.MethodSandboxAccount, protocol.SandboxAccountParams{ProviderID: id}, &account)
		}, func(err error) {
			if err == nil && now == ui.Untrack(shown) {
				set(account)
			}
		})
	})
	return func() protocol.SandboxAccount { return ss.sandboxAccounts.Get()[id] }
}
