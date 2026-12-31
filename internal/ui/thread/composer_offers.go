package thread

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/blockedit"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// composerOffer is a command or mention in the list above the composer.
type composerOffer struct {
	key, label string
	typed      bool // The draft has all of it already, so Enter sends.
	pick       func()
	row        func(p theme.Palette)
}

// composerOfferQuery is what the end of a draft asks the list for.
type composerOfferQuery struct {
	kind  string // "/", "@" or none
	query string
	at    string // the draft up to it, which stays while it is typed
}

func (cs *composerState) typedOfferQuery() composerOfferQuery {
	draft := cs.Draft.Get()
	if p, ok := SlashPrefix(draft); ok {
		return composerOfferQuery{kind: "/", query: p, at: "/"}
	}
	if q, ok := MentionQuery(draft); ok {
		return composerOfferQuery{kind: "@", query: q, at: strings.TrimSuffix(draft, q)}
	}
	return composerOfferQuery{}
}

// offerQuery is typedOfferQuery, or none while its list is closed or the caret
// is elsewhere.
func (cs *composerState) offerQuery() composerOfferQuery {
	q := cs.typedOfferQuery()
	doc := ui.Untrack(func() *blockedit.Doc { return cs.editor.document(cs.Draft.Peek()) }).Document()
	anchor, caret := doc.Selection()
	if q.at == cs.offersClosed.Get() || anchor != caret || caret < doc.Text().Len()-utf8.RuneCountInString(q.query) {
		return composerOfferQuery{}
	}
	return q
}

// closeOffers keeps the list closed for what the draft ends in now.
func (cs *composerState) closeOffers() {
	cs.offersClosed.Set(ui.Untrack(cs.typedOfferQuery).at)
}

func (cs *composerState) offers(st *state.AppState, opts composerOptions, q composerOfferQuery) []composerOffer {
	switch q.kind {
	case "/":
		return slashOffers(st, cs, opts, q.query)
	case "@":
		return mentionOffers(st, cs, opts, q.query)
	}
	return nil
}

// markedOffer is the offer that the arrows marked, -1 once new files pushed it
// out. Before the arrows it is the one typed in full, else the first.
func markedOffer(list []composerOffer, key string) int {
	if key != "" {
		return slices.IndexFunc(list, func(o composerOffer) bool { return o.key == key })
	}
	return max(0, slices.IndexFunc(list, func(o composerOffer) bool { return o.typed }))
}

// offerKey does what key does in the list, if one is open.
func (cs *composerState) offerKey(st *state.AppState, opts composerOptions, key ui.Key) bool {
	switch key {
	case ui.KeyUp, ui.KeyDown, ui.KeyEnter, ui.KeyTab, ui.KeyEscape:
	default:
		return false
	}
	list := ui.Untrack(func() []composerOffer { return cs.offers(st, opts, cs.offerQuery()) })
	if len(list) == 0 {
		return false
	}
	i := markedOffer(list, cs.offerMarked.Peek())
	if i < 0 && key != ui.KeyEscape {
		cs.offerMarked.Set("") // Nothing is picked that wasn't marked on screen.
		return true
	}
	switch key {
	case ui.KeyUp:
		cs.offerMarked.Set(list[(i+len(list)-1)%len(list)].key)
	case ui.KeyDown:
		cs.offerMarked.Set(list[(i+1)%len(list)].key)
	case ui.KeyEscape:
		cs.closeOffers()
	case ui.KeyEnter:
		if list[i].typed {
			return false
		}
		list[i].pick()
	case ui.KeyTab:
		list[i].pick()
	}
	return true
}

const composerOffersMaxHeight = 320

func renderComposerOffers(st *state.AppState, cs *composerState, opts composerOptions) {
	ui.Watch(cs.typedOfferQuery, func(q, old composerOfferQuery) {
		cs.offerMarked.Set("")
		if q.at != old.at && q.at != cs.offersClosed.Peek() {
			cs.offersClosed.Set("")
		}
	})
	ui.Show(func() bool { return cs.offerQuery().kind != "" }, func() {
		type offersKey struct {
			q          composerOfferQuery
			host, root string
			rev, data  uint64
		}
		ui.DynamicOn(func() offersKey {
			k := offersKey{q: cs.offerQuery()}
			k.q.at = "" // An edit before it leaves the list as it is.
			if st != nil {
				k.data = st.Track(state.DomainData, state.DomainThreads)
			}
			if k.q.kind == "@" {
				k.host, k.root = composerWorkspaceHost(st, cs, opts.ThreadID), composerWorkspaceRoot(st, cs, opts.ThreadID)
				k.rev = cs.Mentions.Rev()
			}
			return k
		}, func(k offersKey) {
			list := cs.offers(st, opts, k.q)
			if len(list) == 0 {
				return
			}
			p := ui.Untrack(theme.Current)
			head := theme.SectionLabelSpec{Title: "Slash commands"}
			if k.q.kind == "@" {
				head = theme.SectionLabelSpec{Title: "Mention file or symbol", Trailing: func() {
					theme.Label(theme.Mono, "@"+k.q.query, p.AccentInk).Style(style.SingleLine(true))
				}}
			}
			theme.PopoverSurface(ui.Column().Key(opts.KeyPrefix+"-offers"), p).
				Style(style.Width(style.Fill), style.Padding(theme.Space4), theme.Enter(theme.EnterPop)).
				Children(func() {
					theme.SectionLabel(head)
					ui.ScrollView().Key(opts.KeyPrefix+"-offers-list").Role(ui.RoleListBox).Label(head.Title).
						Style(style.Width(style.Fill), style.NoShrink(true), style.MaxHeight(composerOffersMaxHeight)).
						Children(func() {
							for i, o := range list {
								marked := func() bool { return markedOffer(list, cs.offerMarked.Get()) == i }
								row := theme.ListRow(opts.KeyPrefix+"-offer-"+strconv.Itoa(i), theme.ListRowSpec{}).
									Label(o.label).Role(ui.RoleOption).Checked(marked).OnClick(o.pick)
								row.Style(style.Background(func() style.Color {
									if marked() {
										return theme.Current().Active
									}
									return style.Transparent
								}))
								row.Children(func() { o.row(p) })
								ui.Watch(marked, func(on, _ bool) {
									if on {
										row.ScrollIntoView(ui.ScrollIntoViewOptions{})
									}
								})
							}
						})
				})
		})
	})
}

func mentionOffers(st *state.AppState, cs *composerState, opts composerOptions, query string) (out []composerOffer) {
	root := composerWorkspaceRoot(st, cs, opts.ThreadID)
	for _, m := range cs.Mentions.Candidates(st, opts.ThreadID, cs.HostID.Peek(), composerWorkspaceHost(st, cs, opts.ThreadID), root, query) {
		out = append(out, composerOffer{key: m.Kind + m.Value, label: "Mention " + m.Label, typed: m.Value == query, pick: func() {
			d, linked := m.Insert(cs.Draft.Peek())
			if linked == "" {
				cs.chips.Add(m.Value)
			}
			cs.Draft.Set(d)
			ui.Flush()
			if linked != "" { // as when dragged from the sidebar
				stageLinkedThread(st, cs, opts.ThreadID, linked)
				return
			}
			cs.focusDraftEnd()
		}, row: func(p theme.Palette) {
			theme.Icon(m.Icon, theme.IconControl, p.TextMuted)
			theme.Label(theme.Body, m.Label, p.Text).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			theme.NeutralChip(m.Kind)
		}})
	}
	return out
}

func slashOffers(st *state.AppState, cs *composerState, opts composerOptions, prefix string) (out []composerOffer) {
	for _, sc := range availableSlashCommands(st, opts) {
		if !strings.HasPrefix(sc.Command, prefix) {
			continue
		}
		out = append(out, composerOffer{key: sc.Command, label: sc.Command + " " + sc.Label, typed: sc.Command == prefix, pick: func() {
			if text := sc.Prompt(""); text != "" {
				cs.Draft.Set(text)
				ui.Flush()
				cs.focusDraftEnd()
				return
			}
			if !PlanWaits(st, opts.ThreadID, sc.Command) && runBuiltinSlashCommand(sc.Command, st, cs, opts) {
				cs.resetDraft("")
			}
		}, row: func(p theme.Palette) {
			theme.Icon(sc.Icon, theme.IconControl, p.TextMuted)
			theme.Label(theme.Mono, sc.Command, p.Text).Style(style.SingleLine(true), style.NoShrink(true))
			theme.Label(theme.Small, sc.Description, p.TextMuted).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			if sc.IsSkill {
				theme.TonalChip(theme.ToneAccent, "skill")
			}
		}})
	}
	return out
}

func (cs *composerState) focusDraftEnd() {
	if cs.Editor.Valid() {
		cs.editor.caretToEnd()
		cs.Editor.Focus()
	}
}
