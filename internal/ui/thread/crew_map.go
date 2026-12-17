package thread

import (
	"fmt"
	"math"
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type crewNode struct {
	id, title, provider string
	status              protocol.ThreadStatus
	kind                protocol.ThreadKind
}

func (n crewNode) marker(p theme.Palette) (string, s.Color) {
	switch n.status {
	case protocol.ThreadStatusWorking:
		return "Working", p.AccentInk
	case protocol.ThreadStatusWaiting:
		return "Needs you", p.Tint(p.Amber).Ink
	case protocol.ThreadStatusError:
		return "Error", p.DangerInk
	default:
		return "Idle", p.TextSecondary
	}
}

// Keep the timeline and its scroll position mounted while the map is open.
// More than six members or a narrow tile uses a scrollable roster.
func renderCrewMap(st *state.AppState, id string, closeMap func()) {
	zoom := ui.NewSignal(100)
	crew := ui.NewMemoFunc(func() []crewNode {
		st.Track(state.DomainThreads, state.DomainData)
		th, ok := st.FindThread(id)
		if !ok {
			return nil
		}
		members, _ := st.CaptainCrew(*th)
		nodes := make([]crewNode, 0, len(members))
		for _, m := range members {
			nodes = append(nodes, crewNode{m.ID, homeThreadTitle(m), m.ProviderID, m.Status, m.Kind})
		}
		return nodes
	}, slices.Equal)
	open := func(n crewNode) {
		if n.kind == protocol.ThreadKindThread || n.kind == "" {
			st.OpenOrFocusThread(n.id)
			return
		}
		kind := state.PaneTask
		if n.kind == protocol.ThreadKindSideThread {
			kind = state.PaneSideThread
		}
		st.OpenPaneTab(id, "", state.PaneTab{Kind: kind, Title: n.title, ResourceID: n.id, Closable: true})
	}
	ui.Column().Key("crew-map-"+id).Style(s.Grow(1), s.Basis(0), s.Width(s.Fill), s.Background(func() s.Color { return theme.Current().Panel }), s.Padding(theme.Space12), s.Gap(theme.Space8), s.Overflow(s.Clip), theme.Enter(theme.EnterPop)).Children(func() {
		field := ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.Basis(0), s.Overflow(s.Clip))
		size := field.Size()
		orbit := func() bool { w := size.Get(); return w.Width >= 460 && w.Height >= 330 && len(crew.Get()) <= 6 }
		field.Children(func() {
			ui.Show(orbit, func() {
				ui.Dynamic(func() {
					nodes := crew.Get()
					pal := theme.Current()
					z := float32(zoom.Get()) / 100
					points := make([]ui.Point, len(nodes))
					for i := range points {
						a := 2*math.Pi*float64(i)/float64(len(points)) - math.Pi/2
						if len(points)%2 == 0 {
							a += math.Pi / float64(len(points))
						}
						points[i] = ui.Point{X: .5 + .327*z*float32(math.Cos(a)), Y: .5 + .325*z*float32(math.Sin(a))}
					}
					ui.Box().Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(s.Fill)).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
						drawCrewOrbit(p, r, pal, nodes, points, z)
					})
					node := func(pos ui.Point, n crewNode, captain bool) {
						label, ink := n.marker(pal)
						width := func() float32 { return min(146, size.Get().Width*.255) }
						btn := ui.ButtonBase().Key("crew-node-"+n.id).
							Label("Open "+n.title).Tooltip(n.title).
							Style(s.Position(s.Absolute), s.Width(width),
								s.Left(func() float32 { return pos.X*size.Get().Width - width()/2 }),
								s.Top(func() float32 { return min(pos.Y*size.Get().Height-19, size.Get().Height-83) }),
								s.Direction(s.Vertical), s.Align(s.Center), s.Gap(theme.Space4),
								s.Cursor(s.CursorPointer), s.Hover(s.Background(pal.Hover)), s.Radius(theme.CardRadius), theme.HoverFade,
							).OnClick(func() {
							if captain {
								closeMap()
							} else {
								open(n)
							}
						})
						btn.Children(func() {
							ui.Box().Style(s.Width(38), s.Height(38), s.Radius(theme.PillRadius), s.Align(s.Center), s.Justify(s.Center), s.Background(pal.Card.Mix(ink, .08)), s.BorderWidth(theme.HairlineWidth), s.BorderColor(ink.Alpha(.6)), s.Shadow(s.BoxShadow{Blur: 16, Color: ink.Alpha(.18)})).Children(func() {
								if captain {
									theme.AppLogo(32)
								} else {
									theme.ProviderTile(n.provider, 22)
								}
							})
							if captain {
								return
							}
							theme.TideGlass(ui.Box()).Style(s.MaxWidth(s.Fill), s.Radius(theme.CardRadius), s.Padding(theme.Space6, theme.Space8)).PassThrough(true).Children(func() {
								theme.Label(theme.SmallStrong, n.title, pal.Text).Style(s.SingleLine(true), s.Shrink(1))
							})
							theme.Label(theme.Caption, label, ink)
						})
					}
					node(ui.Point{X: .5, Y: .5}, crewNode{id: id, title: "Captain"}, true)
					for i, n := range nodes {
						node(points[i], n, false)
					}
				})
				ui.Row().Style(s.Position(s.Absolute), s.Top(0), s.Right(0), s.Align(s.Center)).Children(func() {
					theme.IconButton("minus", "Zoom out", false).Disabled(func() bool { return zoom.Get() <= 85 }).OnClick(func() { zoom.Set(zoom.Peek() - 5) })
					theme.ButtonFrame("crew-reset", theme.ButtonGhost, theme.SizeCompact, false).Label("Reset zoom").OnClick(func() { zoom.Set(100) }).Children(func() { theme.Small.Apply(ui.Textf("%d%%", zoom)) })
					theme.IconButton("plus", "Zoom in", false).Disabled(func() bool { return zoom.Get() >= 110 }).OnClick(func() { zoom.Set(zoom.Peek() + 5) })
				})
			}, func() {
				ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
					ui.Dynamic(func() {
						pal := theme.Current()
						for _, n := range crew.Get() {
							theme.ListRow("crew-row-"+n.id, theme.ListRowSpec{Height: theme.RowHeightTwoLine}).Label("Open " + n.title).OnClick(func() { open(n) }).Children(func() {
								theme.ProviderTile(n.provider, 20)
								theme.Label(theme.BodyStrong, n.title, pal.Text).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true))
								label, ink := n.marker(pal)
								theme.Label(theme.Small, label, ink)
							})
						}
					})
				})
			})
		})
		theme.TideGlass(ui.Row()).Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(theme.Space12), s.Gap(theme.Space8), s.NoShrink(true)).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(theme.Space4)).Children(func() {
				theme.BodyStrong.Apply(ui.Text(func() string {
					total := len(crew.Get())
					if total == 0 {
						return "No crew threads assigned"
					}
					working := 0
					for _, n := range crew.Get() {
						if n.status == protocol.ThreadStatusWorking {
							working++
						}
					}
					return fmt.Sprintf("Crew · %d working of %d", working, total)
				})).Style(s.SingleLine(true))
				theme.Small.Apply(ui.Text(func() string {
					if orbit() && zoom.Get() < 100 {
						return "Everyone agrees at this scale."
					}
					if len(crew.Get()) > 1 {
						return "Negotiations begin at merge."
					}
					return "Captain"
				})).Style(s.SingleLine(true), s.TextColor(func() s.Color { return theme.Current().TextSecondary }))
			})
			ui.Dynamic(func() {
				for _, n := range crew.Get() {
					if n.status == protocol.ThreadStatusWaiting {
						theme.Button("crew-review", theme.ButtonSpec{Label: "Review", Variant: theme.ButtonPrimary}).OnClick(func() { open(n) })
						return
					}
				}
				theme.Button("crew-back", theme.ButtonSpec{Label: "Open thread", Variant: theme.ButtonSecondary}).OnClick(closeMap)
			})
		})
	})
}

func drawCrewOrbit(p *ui.Painter, r ui.Rect, pal theme.Palette, nodes []crewNode, points []ui.Point, z float32) {
	x, y := r.X+r.W/2, r.Y+r.H/2
	radius := min(r.W, r.H) * .15 * z
	theme.DrawGlowDot(p, x, y, radius*2.7, pal.Accent, .24)
	for i := 2; i <= 4; i++ {
		var path ui.Path
		path.Circle(x, y, radius*float32(i)*.69)
		p.StrokePath(&path, theme.HairlineWidth, pal.Border)
	}
	theme.DrawCaptainHalo(p, x, y, radius)
	t := p.Now().Sub(time.Unix(0, 0)).Seconds()
	for i, n := range nodes {
		_, ink := n.marker(pal)
		dx, dy := r.W*(points[i].X-.5), r.H*(points[i].Y-.5)
		a, b := dx*.5+dy*.25, dy*.5-dx*.25
		var path ui.Path
		path.MoveTo(x, y).QuadTo(x+a, y+b, x+dx, y+dy)
		p.StrokePath(&path, theme.HairlineWidth, ink.Alpha(.48))
		if n.status == protocol.ThreadStatusWorking && !p.Preferences().ReduceMotion {
			f := float32(math.Mod(t*.48+.34*float64(i), 1))
			u, v := x+2*(1-f)*f*a+f*f*dx, y+2*(1-f)*f*b+f*f*dy
			theme.DrawGlowDot(p, u, v, 11, ink, .7)
			p.Fill(ui.Rect{X: u - 2, Y: v - 2, W: 4, H: 4}, ink, 2)
			p.AnimationFrameRate(30)
		}
	}
}
