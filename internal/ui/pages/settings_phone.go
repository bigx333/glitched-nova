package pages

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The phone shows the sections of this package on screens of its own. The
// settings, their state and how they are saved are the same code; only the
// building blocks of settings_style.go look different there.

// PhoneKit builds the parts of a settings section in the phone's look: one
// column, and controls at least 44 points high.
type PhoneKit struct {
	GroupTitle func(title string, trailing func()) ui.Element
	Surface    func(el ui.Element) ui.Element // the card behind a group
	// Row shows a control beside the title and description, or under them
	// when it is too wide for that.
	Row    func(key, title, desc string, control func())
	Button func(key any, spec theme.ButtonSpec) ui.Element
	Field  func(value *ui.Signal[string], spec theme.FieldSpec) *ui.TextInputElement
	Area   func(value *ui.Signal[string]) *ui.TextAreaElement // grows with its text
	Switch func(on *ui.Signal[bool]) ui.Element
	// Choice is one of labels, all visible. It calls SetChanged on its
	// element after pick.
	Choice func(labels []string, selected func() int, pick func(int)) ui.Element
	// Model shows the model that current returns, and has one choose another.
	Model func(current func() (provID, modelID string), choose func(provID, modelID string))
	// CodeLink and OnLink follow the links in Markdown.
	CodeLink func(code string) (dest string, ok bool)
	OnLink   func(dest string)
	// UseHub switches to a machine, or asks for what that takes.
	UseHub func(e state.MachineEntry)
	// NewThread starts a chat on a machine.
	NewThread func(hostID string)
	// OpenBoat shows the account of boat.dev on a screen of its own.
	OpenBoat func()
	// OpenProject shows a project on a screen of its own, and AddProject the
	// ways to add one.
	OpenProject func(id string)
	AddProject  func()
	// ChangeFolder has the user choose another folder for a project.
	ChangeFolder func(p protocol.Project)
	// Notifications builds the switch of the phone's own notifications. The
	// hub's preference is that of the desktop apps.
	Notifications func()
}

// PhoneOmits names what the desktop's settings have and the phone leaves
// out, by the key of the row, card or button, each with the reason.
var PhoneOmits = map[string]string{
	"gen-ext-editor":      "The editor opens on the computer that runs the desktop app.",
	"gen-keep-running":    "It is about quitting the desktop app, and is kept on that computer.",
	"set-bg-image-browse": "The picture is a file of the desktop's computer; its path can be typed.",
	"notif-permflow-card": "The permissions are those of macOS.",
}

const desktopOnly = "Only for the desktop app; the phone looks the same."

// phoneNotes ends the description of a setting that the hub keeps for every
// app and the phone itself doesn't use, by the key of its row.
var phoneNotes = map[string]string{
	"gen-sidebar-layout":     desktopOnly,
	"gen-pages-pos":          desktopOnly,
	"gen-floating-browser":   desktopOnly,
	"gen-prompt-suggestions": "On the phone, tap the suggestion to fill it in.",
	"app-diff-layout":        desktopOnly,
	"th-subagents":           "Only for the desktop app; the phone has no thread tabs.",
	"sc-opt-meta":            "Only for the desktop app.",
	"mod-enter-key":          "Only for the desktop app; on the phone, Return starts a new line.",
	"notif-sys":              "This switch is for this phone alone.",
	"app-bg":                 "The phone shows only Aurora; the others are for the desktop app.",
}

// phoneKits holds the kit of each window that is a phone's, by a value that
// is one per window. Only the UI thread uses it.
var phoneKits = map[ui.Reader[ui.Insets]]*PhoneKit{}

func phoneKit() *PhoneKit {
	if len(phoneKits) == 0 {
		return nil
	}
	return phoneKits[ui.Current().SafeArea()]
}

func phoneOmits(key string) bool {
	return phoneKit() != nil && PhoneOmits[key] != ""
}

// desktopKeys is a hint about the keyboard, which the phone leaves out.
func desktopKeys(hint string) string {
	if phoneKit() != nil {
		return ""
	}
	return hint
}

// phoneDesc is the description of a row, with its note on a phone.
func phoneDesc(key, desc string) string {
	if note := phoneNotes[key]; note != "" && phoneKit() != nil {
		return desc + " " + note
	}
	return desc
}

// RenderPhoneSettings builds the settings of a section for a phone's screen,
// without a heading or a scroll view.
func (p *Pages) RenderPhoneSettings(st *state.AppState, section string, kit *PhoneKit) {
	p.phoneScreen(st, kit, func(q func() string, pal *ui.Memo[theme.Palette]) {
		p.renderSettingsSection(st, section, q, pal)
	})
}

// RenderPhoneHubSettings builds what the desktop has under its machines: the
// settings of the hub itself, the sandbox providers and the deleted machines.
func (p *Pages) RenderPhoneHubSettings(st *state.AppState, kit *PhoneKit) {
	p.phoneScreen(st, kit, func(q func() string, pal *ui.Memo[theme.Palette]) {
		p.followBoatSignIn(st)
		p.renderHubSettingsCard(st, q, pal)
		p.renderSandboxProvidersCard(st, q, pal)
		p.renderDeletedMachinesCard(st, q, pal)
	})
}

// RenderPhoneMachine builds one machine with all that can be done with it.
func (p *Pages) RenderPhoneMachine(st *state.AppState, key string, kit *PhoneKit) {
	p.phoneScreen(st, kit, func(q func() string, pal *ui.Memo[theme.Palette]) {
		setCard("set-machine-card", func() {
			ui.Dynamic(func() {
				st.Track(state.DomainData, state.DomainConnection)
				_ = p.Settings.devicesRev.Get()
				for _, e := range state.UnifiedMachines(st) {
					if e.Key == key {
						p.renderMachineRow(st, e, q, pal)
					}
				}
			})
		})
	})
}

// RenderPhoneProject builds the settings of a project.
func (p *Pages) RenderPhoneProject(st *state.AppState, id string, kit *PhoneKit) {
	ss := &p.Settings.projectSettingsState
	p.phoneScreen(st, kit, func(q func() string, pal *ui.Memo[theme.Palette]) {
		ui.Watch(func() uint64 { return st.Track(state.DomainData) }, func(_, _ uint64) {
			ss.SelectedProjectID.Set(id)
			ss.reconcile(st)
		})
		ss.fetchWorktrees(st, id, true) // chats make them in the background
		renderProjectDetail(st, ss, id, q, pal)
	})
}

// RenderPhoneSandbox builds one sandbox with all that can be done with it.
func (p *Pages) RenderPhoneSandbox(st *state.AppState, id string, kit *PhoneKit) {
	p.phoneScreen(st, kit, func(q func() string, pal *ui.Memo[theme.Palette]) {
		setCard("set-sandbox-card", func() {
			ui.Show(func() bool {
				st.Track(state.DomainData)
				_, ok := sandboxByID(st, id)
				return ok
			}, func() {
				sb, _ := sandboxByID(st, id)
				p.renderSandboxRow(st, sb, q, pal)
			})
		})
	})
}

// RenderPhoneBoat builds the account of boat.dev, or the sign-in there.
func (p *Pages) RenderPhoneBoat(st *state.AppState, kit *PhoneKit) {
	p.phoneScreen(st, kit, func(func() string, *ui.Memo[theme.Palette]) {
		ss := p.Settings
		cred := func() protocol.SandboxCredentialStatus {
			st.Track(state.DomainData)
			_ = ss.devicesRev.Get()
			return sandboxCredStatus(st, boatID)
		}
		p.followBoatSignIn(st)
		ss.closeBoatOnceSettled(st, func() bool { return cred().Configured })
		setCard("set-boat-card", func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(theme.Space16), s.Gap(theme.Space16)).Children(func() {
				ss.renderBoatAccount(st, cred)
			})
		})
	})
}

// followBoatSignIn ends a sign-in at boat.dev when the hub says how it went.
func (p *Pages) followBoatSignIn(st *state.AppState) {
	ui.Watch(func() uint64 { return st.Track(state.DomainData, state.DomainConnection) }, func(_, _ uint64) {
		p.Settings.syncBoatSignIn(st)
	})
}

func (p *Pages) RenderPhoneNewSandbox(st *state.AppState, kit *PhoneKit) {
	p.phoneScreen(st, kit, func(_ func() string, pal *ui.Memo[theme.Palette]) {
		setCard("set-new-sandbox-card", func() { p.renderNewSandboxForm(st, pal) })
	})
}

// RenderPhoneAddMachine builds the form for a machine of the hub, and the
// machines that the hub finds on its Tailscale network.
func (p *Pages) RenderPhoneAddMachine(st *state.AppState, kit *PhoneKit) {
	p.phoneScreen(st, kit, func(_ func() string, pal *ui.Memo[theme.Palette]) {
		ss := p.Settings
		setCard("set-add-machine-card", func() { p.renderAddMachineForm(st, pal) })
		setGroupTitle("Tailscale", nil)
		ui.DynamicOn(ss.TailscaleScanning.Get, func(scanning bool) {
			setSpecButton("mach-discover-ts", theme.ButtonSpec{Variant: theme.ButtonSecondary, Icon: "globe", Label: "Discover Tailscale", Loading: scanning, Disabled: scanning}).
				OnClick(func() { p.discoverTailscale(st) })
		})
		ui.Show(ss.TailscaleScanned.Get, func() {
			setBoxGap()
			setCard("set-tailscale-card", func() { p.renderTailscaleResults(st, pal) })
		})
	})
}

func (p *Pages) openThread(st *state.AppState, id string) {
	if p.phone != nil {
		p.phone.OnLink("thread:" + id)
		return
	}
	st.OpenOrFocusThread(id)
}

func (p *Pages) newThreadOn(st *state.AppState, hostID string) {
	if p.phone != nil {
		p.phone.NewThread(hostID)
		return
	}
	st.Navigate(state.Route{Kind: state.RouteNew, ID: hostID})
}

func phoneText(desktop, phone string) string {
	if phoneKit() != nil {
		return phone
	}
	return desktop
}

// setActions builds the row of buttons at the end of a line, which wraps on
// the phone.
func setActions() ui.Element {
	if phoneKit() != nil {
		return ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space6), s.Wrap(true))
	}
	return ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6), s.NoShrink(true))
}

func (p *Pages) phoneScreen(st *state.AppState, kit *PhoneKit, build func(q func() string, pal *ui.Memo[theme.Palette])) {
	window := ui.Current().SafeArea()
	phoneKits[window], p.phone = kit, kit
	ui.OnCleanup(func() {
		if phoneKits[window] == kit { // and not that of a screen after this one
			delete(phoneKits, window)
		}
	})
	p.ensureMarkdownLinks(st)
	p.MarkdownOpts.CodeLink, p.MarkdownOpts.OnLink = kit.CodeLink, kit.OnLink
	build(func() string { return "" }, pagePalette(st))
}

func setSurface(el ui.Element) ui.Element {
	if k := phoneKit(); k != nil {
		return k.Surface(el)
	}
	return theme.CardSurface(el, theme.Palette{})
}

func setSpecButton(key any, spec theme.ButtonSpec) ui.Element {
	if k := phoneKit(); k != nil {
		return k.Button(key, spec)
	}
	return theme.Button(key, spec)
}

func setFieldOf(value *ui.Signal[string], spec theme.FieldSpec) *ui.TextInputElement {
	if k := phoneKit(); k != nil {
		return k.Field(value, spec)
	}
	return theme.Field(value, spec)
}

// setTextArea builds a text field of several lines, height high on the desktop.
func setTextArea(value *ui.Signal[string], height float32) *ui.TextAreaElement {
	if k := phoneKit(); k != nil {
		return k.Area(value)
	}
	in := ui.TextArea(value)
	in.Style(s.Width(s.Fill), s.Height(height))
	return in
}

func setIconButton(key, icon, label string) ui.Element {
	if k := phoneKit(); k != nil {
		return k.Button(key, theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: icon, Tooltip: label})
	}
	return theme.IconButton(icon, label, false).Key(key)
}

func setSwitch(on *ui.Signal[bool]) ui.Element {
	if k := phoneKit(); k != nil {
		return k.Switch(on)
	}
	return ui.Switch(on, "")
}

// setCheck builds a check box in a list, and on the phone a switch.
func setCheck(key, name string, checked func() bool, toggle func(), pal *ui.Memo[theme.Palette]) {
	k := phoneKit()
	if k == nil {
		renderCheckToggle(key, checked, toggle, pal)
		return
	}
	on := ui.NewSignal(checked())
	ui.Watch(checked, func(v, _ bool) { on.Set(v) })
	k.Switch(on).Key(key).Label(name).OnChange(toggle)
}

// setCheckbox builds a box to check with its label, on the phone a switch.
func setCheckbox(on *ui.Signal[bool], label string) ui.Element {
	k := phoneKit()
	if k == nil {
		return ui.Checkbox(on, label)
	}
	return ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
		theme.Label(theme.Body, label, s.Color{})
		k.Switch(on).Label(label)
	})
}

// setBeside is on the phone the width that a row's content needs beside its
// controls: with less room they go under it.
func setBeside(width float32) s.Attr {
	if phoneKit() == nil {
		return s.MinWidth(0)
	}
	return s.Of(s.Basis(width), s.MinWidth(0))
}

// setBoxGap parts two boxes in a row, which the desktop's column does itself.
func setBoxGap() {
	if phoneKit() != nil {
		ui.Column().Style(s.Height(theme.Space12), s.NoShrink(true))
	}
}

// setTicks are the labels under a chart's bands: on the phone only as many as
// fit, away from the edges.
func setTicks(b chart.Band) []chart.Tick {
	ticks := b.Ticks()
	const fit = 5
	if phoneKit() == nil || len(ticks) <= fit {
		return ticks
	}
	every := (len(ticks) + fit - 1) / fit
	var out []chart.Tick
	for i, t := range ticks {
		if i%every == every/2 {
			out = append(out, t)
		}
	}
	return out
}

// setColorWell builds a color, which a phone needs as high as its fields.
func setColorWell(color *ui.Signal[s.Color]) ui.Element {
	well := ui.ColorWell(color)
	if phoneKit() != nil {
		well.Style(s.Width(52), s.Height(44), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true))
	}
	return well
}

// setSegmented builds a choice of one of labels, by its index.
func setSegmented(selected *ui.Signal[int], labels ...string) ui.Element {
	if k := phoneKit(); k != nil {
		return k.Choice(labels, selected.Get, selected.Set)
	}
	return theme.Segmented(selected, labels...)
}

// setSelect builds a drop-down of options, width wide on the desktop.
func setSelect(selected *ui.Signal[string], options []string, width float32) ui.Element {
	if k := phoneKit(); k != nil {
		return k.Choice(options, func() int {
			v := selected.Get()
			for i, o := range options {
				if o == v {
					return i
				}
			}
			return -1
		}, func(i int) { selected.Set(options[i]) })
	}
	return ui.Select(selected, options).Style(s.Width(width), s.Height(28))
}

// setChartChoice is what a chart chooses a point in, for chosen. A finger's
// choice ends as it leaves, before its day can be read, so the phone keeps
// the last one in chosen; the chart's own must end, or it takes Back.
func setChartChoice(chosen *ui.Signal[int]) *ui.Signal[int] {
	if phoneKit() == nil {
		return chosen
	}
	choice := ui.NewSignal(-1)
	ui.Watch(choice.Get, func(i, _ int) {
		if i >= 0 {
			chosen.Set(i)
		}
	})
	return choice
}

// setForget clears what was typed as its form goes away, by Back too: the
// phone keeps the state of its pages, and a secret must not wait in it.
func setForget(typed *ui.Signal[string]) {
	if phoneKit() != nil {
		ui.OnCleanup(func() { typed.Set("") })
	}
}

// setLine builds a line of a form: a row across the card, and on the phone
// its parts one under the other.
func setLine(gap float32) ui.Element {
	if phoneKit() != nil {
		return ui.Column().Style(s.Width(s.Fill), s.Gap(gap))
	}
	return ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(gap))
}

// setLineEnd builds what goes at the end of a setLine.
func setLineEnd(gap float32) ui.Element {
	if phoneKit() != nil {
		return setLine(gap)
	}
	return ui.Row().Style(s.Align(s.Center), s.Gap(gap))
}
