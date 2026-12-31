package mobile

import (
	"math"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// setDraftText replaces the text in the composer, to go on writing.
func (s *Shell) setDraftText(text string) {
	s.DraftText = text
	s.draftTextSig.Set(text)
	s.touch()
	if s.ComposerEl != (ui.Element{}) {
		ui.Flush()
		s.ComposerEl.Focus()
	}
}

// phoneCommands are the slash commands that do something on the phone. /shell
// opens what it doesn't have.
var phoneCommands = []string{"/compact", "/clear", "/plan", "/diff", "/files", "/review", "/fork", "/rollback"}

// slashMatches are the commands and skills that start with prefix.
func slashMatches(st *state.AppState, threadID, prefix string) []thread.SlashCommand {
	return slices.DeleteFunc(thread.SlashCommands(st, threadID), func(c thread.SlashCommand) bool {
		return !strings.HasPrefix(c.Command, prefix) || !c.IsSkill && !slices.Contains(phoneCommands, c.Command)
	})
}

// runCommand does what text says if it is a built-in slash command.
func (s *Shell) runCommand(st *state.AppState, threadID, text string) bool {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	if cmd == "/clear" {
		return true
	}
	if cmd == "/plan" {
		s.togglePlan(st, threadID)
		return true
	}
	if threadID == "" {
		return false
	}
	switch cmd {
	case "/compact":
		st.CompactThread(threadID, s.history(st, threadID).Reload)
	case "/diff", "/files":
		s.setDraftText("") // before the page: the chat keeps what is in the composer
		if cmd == "/diff" {
			s.openPage(diffsPage, threadID)
		} else {
			s.openFiles(threadID)
		}
	case "/fork":
		chat.ForkThread(st, phoneRunCall(st), threadID, "", func(id string) { s.openThread(st, id) }, s.stays(st))
	case "/rollback":
		checkpoint := ""
		if len(fields) > 1 {
			checkpoint = fields[1]
		}
		to := "the latest checkpoint"
		if checkpoint != "" {
			to = "checkpoint " + checkpoint
		}
		askFirst(st, "Roll back?", "The files in this thread's folder go back to "+to+". What changed since then is lost, and a run that is going stops.", "Roll back", true, func() {
			thread.RollbackThread(st, threadID, checkpoint, s.history(st, threadID).Reload)
		})
	default:
		return false
	}
	return true
}

// togglePlan begins or ends the plan mode of a chat, or of the new one if
// threadID is "".
func (s *Shell) togglePlan(st *state.AppState, threadID string) {
	if s.DraftSettingsOf != "" { // They are of the thread that was open.
		s.draftBeforePlan = ""
	}
	before := s.draftBeforePlan
	if p, ok := thread.TogglePlan(st, threadID, s.newThreadParams(st).PermissionMode, &before); ok {
		th, _ := chatThread(st, threadID)
		changeThreadSettings(st, s, th, p)
		s.draftBeforePlan = before
	}
}

// draftLinks are the threads that the draft links. ok is false, and the user
// told why, if one of them can't be linked in this chat any more.
func (s *Shell) draftLinks(st *state.AppState, threadID, hostID string) (links []protocol.LinkedThreadRef, ok bool) {
	return linksOf(st, threadID, hostID, s.shownFiles())
}

func linksOf(st *state.AppState, threadID, hostID string, files []DraftFile) (links []protocol.LinkedThreadRef, ok bool) {
	for _, f := range files {
		if f.Thread.ThreadID != "" {
			links = append(links, f.Thread)
		}
	}
	return checkLinks(st, threadID, hostID, links, "Remove its link.")
}

func checkLinks(st *state.AppState, threadID, hostID string, links []protocol.LinkedThreadRef, hint string) (now []protocol.LinkedThreadRef, ok bool) {
	for _, l := range links {
		link, ok := thread.LinkableThread(st, hostID, threadID, l.ThreadID)
		if !ok {
			st.PushToast(state.ToastWarning, "Not sent", thread.LinkedThreadTitle(l)+" is on another machine or gone. "+hint)
			return nil, false
		}
		now = append(now, link)
	}
	return now, true
}

func (s *Shell) linkThread(st *state.AppState, threadID, hostID, linked string) {
	link, ok := thread.LinkableThread(st, hostID, threadID, linked)
	if !ok || slices.ContainsFunc(s.shownFiles(), func(f DraftFile) bool { return f.Thread.ThreadID == linked }) {
		return
	}
	s.draftFileKey++
	s.files().Set(append(slices.Clone(s.files().Peek()), DraftFile{Thread: link, Chat: s.DraftChat, key: s.draftFileKey}))
}

// draftOffer is a command or a mention for what the user is typing.
type draftOffer struct {
	key, icon, title, note, label string
	mono                          bool
	pick                          func()
}

// renderDraftOffers shows above the composer the slash commands and skills for
// a draft that starts with /, and what an @ at its end may mean. It takes its
// room from the messages, whose height is chatHeight. When there is less, as
// with the keyboard, it shrinks, so that the composer stays whole.
func renderDraftOffers(st *state.AppState, s *Shell, threadID string, chatHeight func() float32, place func() (hostID, projID string)) {
	folder := func() (host, root string) {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = s.track()
		hostID, projID := place()
		return thread.ChatFolder(st, threadID, projID, hostID)
	}
	type search struct {
		host, root, query string
		active            bool
	}
	searching := func() search {
		query, ok := thread.MentionQuery(s.draftTextSig.Get())
		if !ok {
			return search{}
		}
		host, root := folder()
		return search{host, root, query, true}
	}
	find := func(q, _ search) {
		if q.active {
			s.mentions.Find(st, q.host, q.root, q.query)
		}
	}
	ui.Watch(searching, find)
	ui.Current().Post(func() { find(ui.Untrack(searching), search{}) }) // for a draft from before

	offers := func() (offers []draftOffer) {
		if st.PendingLaunch(threadID) != nil {
			return nil
		}
		if prefix, ok := thread.SlashPrefix(s.draftTextSig.Get()); ok {
			for _, c := range slashMatches(st, threadID, prefix) {
				offers = append(offers, draftOffer{key: c.Command, icon: c.Icon, title: c.Command, note: c.Description, label: c.Command + " " + c.Label, mono: true, pick: func() {
					if text := c.Prompt(""); text != "" {
						s.setDraftText(text)
					} else if s.runCommand(st, threadID, c.Command) {
						s.setDraftText("")
					}
				}})
			}
			return offers
		}
		q := searching()
		if !q.active {
			return nil
		}
		_ = s.mentions.Rev()
		hostID, _ := place()
		for _, m := range s.mentions.Candidates(st, threadID, hostID, q.host, q.root, q.query) {
			offers = append(offers, draftOffer{key: m.Kind + m.Value, icon: m.Icon, title: m.Label, note: m.Kind, label: "Mention " + m.Label, pick: func() {
				text, linked := m.Insert(s.draftTextSig.Peek())
				if linked != "" {
					s.linkThread(st, threadID, hostID, linked)
				} else {
					s.chips.Add(m.Value)
				}
				s.setDraftText(text)
			}})
		}
		return offers
	}

	const gap float32 = 8 // below the list
	area := ui.Column().Key("mobile-draft-offers-area").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 12), mygostyle.MinHeight(0))
	rows := func() float32 { return (chatHeight() + area.Size().Get().Height - gap) / HitMin }
	area.Children(func() {
		ui.DynamicOn(func() bool { return rows() >= 1 }, func(fits bool) {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainData)
				if list := offers(); fits && len(list) > 0 {
					renderOfferList(list, gap, rows)
				}
			})
		})
	})
}

func renderOfferList(list []draftOffer, gap float32, rows func() float32) {
	pop := ui.ScrollView().Key("mobile-draft-offers").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Margin(0, 0, gap, 0), mygostyle.MinHeight(0), mygostyle.MaxHeight(func() mygostyle.Length {
		// A row is cut off to show that there are more, in half if there is room.
		return mygostyle.Px(min(max(float32(math.Floor(float64(rows()-0.5)))+0.5, 1.5), rows(), 5.5) * HitMin)
	}))
	theme.PopoverSurface(pop, ui.Untrack(theme.Current)).Style(mygostyle.Radius(RadiusControl)).Children(func() {
		for _, o := range list {
			row := ui.Row().Key("mobile-offer-"+o.key).
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(HitMin), mygostyle.Padding(4, 12), mygostyle.Gap(10), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).
				Role(ui.RoleButton).
				Label(o.label).
				OnClick(func() {
					mygo.Haptics.Selection()
					o.pick()
				})
			PressFill(row, theme.Palette{}).Children(func() {
				theme.Icon(o.icon, 16, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
				title := Body
				if o.mono {
					title = Mono
				}
				name := Label(title, o.title, mygostyle.Palette.Text).Style(mygostyle.SingleLine(true))
				note := Label(Meta, o.note, mygostyle.Palette.TextMuted).Style(mygostyle.SingleLine(true))
				if o.mono {
					name.Style(mygostyle.NoShrink(true), mygostyle.MaxWidth(mygostyle.Percent(60)))
					note.Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				} else {
					name.Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
					note.Style(mygostyle.NoShrink(true))
				}
			})
		}
	})
}
