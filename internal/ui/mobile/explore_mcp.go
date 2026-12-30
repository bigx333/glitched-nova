package mobile

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/redact"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func renderMCPServers(st *state.AppState, s *Shell, es *exploreUI) {
	Button("mobile-mcp-new", ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "Add MCP server"}).Style(style.Width(style.Fill)).OnClick(func() { es.form.Set(true) })
	searchField("mobile-mcp-search", es.search, "Search MCP servers…", "Search MCP servers")
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainConnection)
		if notYet(st, st.MCPServers == nil, "MCP servers") {
			return
		}
		list := slices.DeleteFunc(slices.Clone(st.MCPServers), func(srv protocol.MCPServer) bool { return !state.MatchesMCPServer(es.search.Get(), srv) })
		if len(list) == 0 {
			text := "No MCP servers configured yet. Add your own or start from a template below."
			if len(st.MCPServers) > 0 {
				text = "No configured MCP servers match your search."
			}
			Label(Meta, text, style.Color{}).Style(style.Padding(0, 4))
			return
		}
		groupSection("mobile-mcp", "Configured", strconv.Itoa(len(list)), func() {
			for _, srv := range list {
				mcpServerRow(srv).OnClick(func() {
					mygo.Haptics.Selection()
					s.openPage(explorePage, exploreServer+srv.ID)
				})
			}
		})
	})
	ui.DynamicOn(es.search.Get, func(query string) {
		templates := slices.DeleteFunc(slices.Clone(state.MCPTemplates), func(t state.MCPTemplate) bool { return !t.Matches(query) })
		if len(templates) == 0 {
			return
		}
		groupSection("mobile-mcp-templates", "Starter templates", "", func() {
			for _, t := range templates {
				GroupRow("mcp-template-"+t.Name, GroupRowSpec{Title: t.Name, Subtitle: t.Description, Static: true, Trailing: func() {
					ui.DynamicOn(es.sending.Has(state.MCPAdding(t.Name)), func(busy bool) {
						Button("mcp-template-add-"+t.Name, ButtonSpec{Compact: true, Label: "Add", AccessLabel: "Add " + t.Name, Loading: busy, Disabled: busy}).OnClick(func() {
							mygo.Haptics.Light()
							st.AddMCPTemplate(&es.sending, t)
						})
					})
				}})
			}
		})
	})
}

// mcpServerRow is an MCP server in a Group. Set OnClick on the result.
func mcpServerRow(srv protocol.MCPServer) ui.Element {
	return exploreRow("mcp-"+srv.ID, "server.rack", srv.Name, state.MCPStatus(srv)+" · "+string(srv.Transport)+" · "+strconv.Itoa(len(srv.Tools))+" tools", srv.LastError)
}

func renderMCPServer(st *state.AppState, s *Shell, id string) {
	es := perHub(s, newExploreUI)
	server := func() protocol.MCPServer {
		_ = st.Track(state.DomainData)
		srv, _ := st.MCPServerByID(id)
		return srv
	}
	exploreScroll(st, s, "mobile-mcp-server", func() {
		ui.Show(func() bool { return server().ID != "" }, func() {
			enabledSwitch("MCP server enabled", func() bool { return server().Enabled }, es.sending.Has(state.MCPToggling(id)), func() { st.ToggleMCPServer(&es.sending, id) })
		})
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData, state.DomainConnection)
			srv, ok := st.MCPServerByID(id)
			if !ok {
				if !notYet(st, st.MCPServers == nil, "MCP servers") {
					EmptyState(theme.EmptyStateSpec{Icon: "server.rack", Title: "This MCP server is gone", Body: "It was deleted, or is on another hub."})
				}
				return
			}
			if srv.LastError != "" {
				Notice(theme.ToneDanger, srv.LastError)
			}
			probing := srv.Status == "connecting"
			Button("mobile-mcp-probe", ButtonSpec{Variant: ButtonPrimary, Icon: "bolt", Label: "Probe", Loading: probing, Disabled: probing}).Style(style.Width(style.Fill)).OnClick(func() {
				mygo.Haptics.Light()
				st.ProbeMCPServer(id)
			})
			Group(func() {
				factRow("Status", state.MCPStatus(srv))
				factRow("Transport", string(srv.Transport))
				if at := redact.MCPAddress(srv); at != "" {
					title := "URL"
					if srv.Command != "" {
						title = "Command"
					}
					factRow(title, at)
				}
			})
			if len(srv.Tools) > 0 {
				groupSection("mobile-mcp-tools", "Tools", strconv.Itoa(len(srv.Tools)), func() {
					for i, t := range srv.Tools {
						GroupRow("mcp-tool-"+strconv.Itoa(i), GroupRowSpec{Title: t.Name, Subtitle: t.Description, Static: true})
					}
				})
			}
			Button("mobile-mcp-delete", ButtonSpec{Variant: ButtonDanger, Icon: "xmark", Label: "Delete MCP server", Disabled: es.sending.Has(state.MCPToggling(id))()}).Style(style.Width(style.Fill)).OnClick(func() {
				st.Confirm(fmt.Sprintf("Delete MCP server %q?", srv.Name), "Its command or address, headers and variables, keys included, are deleted too.", "Delete", func() {
					st.DeleteMCPServer(id)
					if s.ActiveThreadID == "" && s.ActiveTab == TabMore && s.Page == (PageRef{explorePage, exploreServer + id}) {
						s.goBack(st)
					}
				})
			})
		})
	})
}

// renderMCPSheet is the form of a new MCP server.
func renderMCPSheet(st *state.AppState, s *Shell) {
	es := perHub(s, newExploreUI)
	busy := func() bool { return es.sending.Has(state.MCPAdding(es.name.Get()))() }
	Sheet(es.form, SheetSpec{Detents: []float32{0.92}, Label: "MCP server form"}, func() {
		// The button is up here, so that the keyboard leaves room for the text.
		ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			Label(SheetTitle, "Add MCP server", style.Color{}).Style(style.Grow(1), style.Basis(0)).Role(ui.RoleHeading).Level(1)
			ui.Dynamic(func() {
				target := es.command
				if es.transport.Get() != 0 {
					target = es.url
				}
				off := busy() || strings.TrimSpace(es.name.Get()) == "" || strings.TrimSpace(target.Get()) == ""
				Button("mobile-mcp-add", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Add", AccessLabel: "Save MCP server", Loading: busy(), Disabled: off}).OnClick(func() {
					mygo.Haptics.Light()
					es.problem.Set("")
					st.AddMCPServer(&es.sending, state.MCPDraft{
						Name: es.name.Peek(), Transport: es.transport.Peek(), Command: es.command.Peek(), Args: es.args.Peek(), URL: es.url.Peek(),
					}, func(err error) {
						if err != nil {
							es.problem.Set(err.Error())
							return
						}
						for _, f := range []*ui.Signal[string]{es.name, es.command, es.args, es.url} {
							f.Set("")
						}
						es.form.Set(false)
					})
				})
			})
		})
		ui.ScrollView().Key("mobile-mcp-form").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Disabled(busy).Children(func() {
			sheetInset().Style(style.Gap(16), style.Padding(4, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.DynamicOn(es.problem.Get, func(why string) {
					if why != "" {
						Notice(theme.ToneDanger, "Not saved. "+why)
					}
				})
				Field("mobile-mcp-name", es.name, FieldSpec{Label: "Server name"}).Placeholder("My server")
				ui.DynamicOn(es.transport.Get, func(cur int) {
					Segmented("mobile-mcp-transport", cur, []Segment{{Label: "stdio"}, {Label: "HTTP"}, {Label: "SSE"}}, es.transport.Set)
				})
				ui.Show(func() bool { return es.transport.Get() == 0 }, func() {
					Field("mobile-mcp-command", es.command, FieldSpec{Label: "Command", Mono: true}).Placeholder("npx").Keyboard(ui.KeyboardASCII)
					Field("mobile-mcp-args", es.args, FieldSpec{Label: "Arguments", Mono: true}).Placeholder("-y @playwright/mcp@latest").Keyboard(ui.KeyboardASCII)
				}, func() {
					Field("mobile-mcp-url", es.url, FieldSpec{Label: "Server URL", Mono: true}).Placeholder("http://127.0.0.1:8080/mcp").Keyboard(ui.KeyboardURL)
				})
			})
		})
	})
}
