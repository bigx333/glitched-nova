package pages

import (
	"context"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// pushSettings is what the hub said about notifications that it sends to phones.
// It lasts as long as the card, which is made anew for another hub.
type pushSettings struct {
	rev     *ui.Signal[int]
	status  *protocol.PushStatus // nil until it is known
	problem string
	busy    bool // one call at a time, as every answer replaces the status
	gone    bool // the card
	tell    func(string)

	open              *ui.Signal[bool] // the form for the key
	services, account *ui.Signal[string]
}

func newPushSettings() *pushSettings {
	return &pushSettings{rev: ui.NewSignal(0), open: ui.NewSignal(false), services: ui.NewSignal(""), account: ui.NewSignal("")}
}

func (f *pushSettings) bump() { f.rev.Set(f.rev.Peek() + 1) }

func (f *pushSettings) fail(problem string) {
	f.problem = problem
	f.tell(problem)
	f.bump()
}

// close ends the form. The key doesn't stay in it.
func (f *pushSettings) close() {
	f.services.Set("")
	f.account.Set("")
	f.open.Set(false)
	f.problem = ""
	f.bump()
}

// call asks the hub, whose every answer has all there is to show.
func (f *pushSettings) call(st *state.AppState, method string, params any, done func()) {
	if f.busy || f.gone {
		return
	}
	f.busy, f.problem = true, ""
	f.bump()
	var status protocol.PushStatus
	hubRPC(st, time.Minute, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, method, params, &status)
	}, func(err error) {
		if f.gone {
			return
		}
		f.busy = false
		switch {
		case err == nil:
			f.status = &status
			f.tell(status.KeyProblem)
			if done != nil {
				done()
			}
		case strings.Contains(err.Error(), "unknown RPC method"):
			f.fail("The hub runs an older version of Nova, which can't send notifications to phones. Update it first.")
		default:
			if method != protocol.MethodPushStatus {
				f.load(st) // It may have changed the list nevertheless.
			}
			f.fail(hubSays(err))
		}
		f.bump()
	})
}

func (f *pushSettings) load(st *state.AppState) {
	f.call(st, protocol.MethodPushStatus, struct{}{}, nil)
}

func (f *pushSettings) save(st *state.AppState) {
	p := protocol.PushSetKeysParams{GoogleServices: strings.TrimSpace(f.services.Peek()), ServiceAccount: strings.TrimSpace(f.account.Peek())}
	if p.GoogleServices == "" || p.ServiceAccount == "" {
		f.fail("Paste the contents of both files.")
		return
	}
	f.call(st, protocol.MethodPushSetKeys, p, f.close)
}

func (f *pushSettings) test(st *state.AppState, phone protocol.PushPhone) {
	f.call(st, protocol.MethodPushTest, protocol.PushPhoneParams{PhoneID: phone.ID}, func() {
		st.PushToast(state.ToastSuccess, "Test sent", "Google took it for "+phone.Name+".")
	})
}

func (f *pushSettings) remove(st *state.AppState, phone protocol.PushPhone) {
	title, body := "Remove "+phone.Name+"?", "It gets no more notifications from this hub."
	if phone.SignInID != "" {
		title = "Sign " + phone.Name + " out?"
		body += " It is also signed out of the hub at once, and has to be paired again to connect."
	} else {
		body += " It signed in with the hub's own token, so it stays signed in and is listed again the next time it connects."
	}
	st.Confirm(title, body, "Remove", func() {
		f.call(st, protocol.MethodPushSignOut, protocol.PushSignOutParams{PhoneID: phone.ID, SignInID: phone.SignInID}, nil)
	})
}

// renderPushCard builds the settings of the notifications that the hub sends to
// phones: its key, what they say, and the phones.
func renderPushCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	f := newPushSettings()
	f.tell = ui.Current().Announce
	ui.Watch(func() uint64 {
		st.Track(state.DomainConnection)
		return st.HubEpoch()
	}, func(uint64, uint64) { f.load(st) })
	ui.OnCleanup(func() {
		f.close()
		f.gone = true
	})
	line := func(text string, ink func(theme.Palette) style.Color) {
		theme.Label(theme.Small, text, style.Color{}).Style(style.Width(style.Fill), style.TextColor(func() style.Color { return ink(pal.Get()) }))
	}
	quiet := func(p theme.Palette) style.Color { return p.TextSecondary }
	warning := func(p theme.Palette) style.Color { return p.Tone(theme.ToneWarning).Ink }
	inset := func(children func()) {
		ui.Column().Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Gap(theme.Space12)).Children(children)
	}

	setGroupTitle("Notifications sent to phones", func() {
		ui.DynamicOn(f.rev.Get, func(int) {
			setSpecButton("push-refresh", theme.ButtonSpec{Variant: theme.ButtonSecondary, Icon: "arrow.clockwise", Label: "Refresh", Disabled: f.busy}).OnClick(func() { f.load(st) })
		})
	})
	setCard("push-card", func() {
		ui.DynamicOn(f.rev.Get, func(int) {
			ui.Column().Style(style.Width(style.Fill)).Children(func() {
				desc, action, ready := "The hub sends them through your own Firebase project, also while the app on the phone is closed.", "Set up", f.status != nil && (f.status.Firebase != nil || f.status.KeyProblem != "")
				if ready && f.status.KeyProblem != "" {
					desc, action = f.status.KeyProblem, "Replace key"
				} else if ready {
					desc, action = "Sent through the Firebase project "+f.status.Firebase.ProjectID+", with the key "+f.status.KeyID+". The key stays on the hub.", "Replace key"
				}
				settingRowItem("push-key", "Firebase key", desc, "push notifications phone firebase key android", q, pal, func() {
					if f.status == nil {
						return
					}
					setActions().Children(func() {
						setButton("push-key-open", "", action, false, func() { f.open.Set(true) })
						if ready {
							setSpecButton("push-key-remove", theme.ButtonSpec{Variant: theme.ButtonDanger, Label: "Remove key", Disabled: f.busy}).OnClick(func() {
								st.Confirm("Remove the Firebase key?", "The hub deletes it and sends no more notifications to phones.", "Remove key", func() {
									f.call(st, protocol.MethodPushRemoveKeys, struct{}{}, f.close)
								})
							})
						}
					})
				})
				if f.problem != "" {
					inset(func() { line(f.problem, warning) })
				}
			})
		})
		ui.Show(f.open.Get, func() {
			inset(func() {
				line("Paste the contents of two files from the Firebase console. The service account needs only the role Firebase Cloud Messaging API Admin.", quiet)
				area := func(value *ui.Signal[string], key, label string) {
					ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
						setFieldLabel(label)
						setTextArea(value, 96).Key(key).Label(label)
					})
				}
				area(f.services, "push-services", "google-services.json")
				area(f.account, "push-account", "Key of the service account (JSON)")
				ui.DynamicOn(f.rev.Get, func(int) {
					setLine(theme.Space8).Children(func() {
						setSpecButton("push-save", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Save key", Loading: f.busy, Disabled: f.busy}).
							OnClick(func() { f.save(st) })
						setAction("push-cancel", theme.ButtonGhost, "", "Cancel", f.close)
					})
				})
			})
		})
		settingRowItem("push-titles", "Show the thread's title", "Notifications sent to phones name the thread. Its title then goes through the servers of Google or Apple, and may show on a locked phone. Text from a chat is never sent.", "push notifications phone title privacy", q, pal, func() {
			prefSwitch(st, "set-push-titles", "Show the thread's title", func() bool {
				return !st.Preferences.PushHideTitles
			}, func(v bool) {
				st.Preferences.PushHideTitles = !v
			})
		})
		ui.DynamicOn(func() string {
			st.Track(state.DomainData)
			return st.PhonePushProblem
		}, func(why string) {
			if why != "" {
				inset(func() {
					line("Google can't reach this phone, so only the app itself can notify you: "+strings.TrimSuffix(why, ".")+".", warning)
				})
			}
		})
		ui.DynamicOn(f.rev.Get, func(int) {
			if f.status == nil {
				return
			}
			ui.Column().Style(style.Width(style.Fill)).Children(func() {
				if len(f.status.Phones) == 0 {
					inset(func() { line("No phone has registered for them yet.", quiet) })
				}
				for i, phone := range f.status.Phones {
					if i > 0 {
						hairlineH()
					}
					desc := "Last connected: " + state.FormatRelativeAgo(time.Now(), phone.SeenAt) + "."
					if phone.Problem != "" {
						desc += " " + phone.Problem
					}
					settingRowItem("push-phone-"+phone.ID, phone.Name, desc, "push notifications phone remove test", q, pal, func() {
						setActions().Children(func() {
							if f.status.Firebase != nil {
								setSpecButton("push-test-"+phone.ID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Send a test", Disabled: f.busy}).
									Label("Send a test to " + phone.Name).OnClick(func() { f.test(st, phone) })
							}
							setSpecButton("push-remove-"+phone.ID, theme.ButtonSpec{Variant: theme.ButtonDanger, Label: "Remove", Disabled: f.busy}).
								Label("Remove " + phone.Name).OnClick(func() { f.remove(st, phone) })
						})
					})
				}
			})
		})
	})
}
