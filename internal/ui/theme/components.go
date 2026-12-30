package theme

import (
	"sync"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
	"github.com/egoist/mygo/plugins/sfsymbols"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Minimal geometric SVG fallbacks for environments without macOS SF Symbols.
var (
	fallbackOnce sync.Once
	fallbackMap  map[string]*ui.SVG
	defaultIcon  *ui.SVG
)

func initFallbacks() {
	fallbackOnce.Do(func() {
		parse := func(path string) *ui.SVG {
			return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">` + path + `</svg>`))
		}
		defaultIcon = parse(`<circle cx="8" cy="8" r="5"/>`)
		fallbackMap = map[string]*ui.SVG{
			"sidebar.left":                       parse(`<rect x="2" y="2.5" width="12" height="11" rx="2"/><line x1="6" y1="2.5" x2="6" y2="13.5"/>`),
			"chevron.left":                       parse(`<polyline points="10 3.5 5.5 8 10 12.5"/>`),
			"chevron.right":                      parse(`<polyline points="6 3.5 10.5 8 6 12.5"/>`),
			"chevron.down":                       parse(`<polyline points="3.5 6 8 10.5 12.5 6"/>`),
			"chevron.up":                         parse(`<polyline points="3.5 10 8 5.5 12.5 10"/>`),
			"key":                                parse(`<circle cx="5.5" cy="10.5" r="3"/><path d="M7.7 8.3L13 3M10.5 5.5l2 2M12 4l1.5 1.5"/>`),
			"safari":                             parse(`<circle cx="8" cy="8" r="5.5"/><polygon points="10.8 5.2 9 9 5.2 10.8 7 7"/>`),
			"arrow.counterclockwise":             parse(`<path d="M3.5 8a4.5 4.5 0 1 0 1.6-3.4L3 6.3"/><polyline points="3 3 3 6.3 6.3 6.3"/>`),
			"arrow.down.circle":                  parse(`<circle cx="8" cy="8" r="5.5"/><path d="M8 5v5.5M5.8 8.5L8 10.7l2.2-2.2"/>`),
			"arrow.triangle.2.circlepath":        parse(`<path d="M3 7a5 5 0 0 1 9-2l1 1M13 9a5 5 0 0 1-9 2l-1-1"/><polyline points="13 3 13 6 10 6"/><polyline points="3 13 3 10 6 10"/>`),
			"person.crop.circle.badge.plus":      parse(`<path d="M8.5 13.4A5.5 5.5 0 1 1 13.4 8"/><circle cx="8" cy="6.5" r="1.8"/><path d="M4.5 12a4 4 0 0 1 4.5-2.3M12.5 10.5v4M10.5 12.5h4"/>`),
			"plus":                               parse(`<line x1="8" y1="3" x2="8" y2="13"/><line x1="3" y1="8" x2="13" y2="8"/>`),
			"xmark":                              parse(`<line x1="4" y1="4" x2="12" y2="12"/><line x1="12" y1="4" x2="4" y2="12"/>`),
			"magnifyingglass":                    parse(`<circle cx="7" cy="7" r="4.5"/><line x1="10.5" y1="10.5" x2="13.5" y2="13.5"/>`),
			"square.and.pencil":                  parse(`<path d="M11.5 2.5l2 2-7 7H4.5v-2l7-7z"/><path d="M3 13.5h10"/>`),
			"pin":                                parse(`<path d="M5.5 3h5l-1 4 2 2H4.5l2-2-1-4z"/><line x1="8" y1="9" x2="8" y2="13.5"/>`),
			"bubble.left.and.bubble.right":       parse(`<rect x="2" y="3" width="8" height="6.5" rx="1.5"/><path d="M6 11h6.5a1.5 1.5 0 0 0 1.5-1.5V6"/>`),
			"folder":                             parse(`<path d="M2 4.5a1.5 1.5 0 0 1 1.5-1.5h3l1.5 1.5h4.5A1.5 1.5 0 0 1 14 6v6a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 12V4.5z"/>`),
			"paperclip":                          parse(`<path d="M12.2 7.2L6.8 12.6a3 3 0 0 1-4.2-4.2l6.1-6.1a2 2 0 0 1 2.8 2.8L5.4 11.2a1 1 0 0 1-1.4-1.4l5.4-5.4"/>`),
			"photo":                              parse(`<rect x="2" y="3" width="12" height="10" rx="1.5"/><circle cx="5.5" cy="6.5" r="1"/><path d="M2.5 11.5l3.5-3 2 1.5 3-3 2.5 2.5"/>`),
			"doc.text":                           parse(`<path d="M4 2.5h5.5L13 6v7.5H4z"/><line x1="6" y1="8" x2="11" y2="8"/><line x1="6" y1="10.5" x2="9.5" y2="10.5"/>`),
			"doc":                                parse(`<path d="M4 2h5l3 3v9H4z"/><path d="M9 2v3h3"/>`),
			"tablecells":                         parse(`<rect x="2" y="3" width="12" height="10" rx="1.5"/><path d="M2 6.5h12M2 9.75h12M6.5 3v10"/>`),
			"curlybraces":                        parse(`<path d="M6.5 2.5H6A1.5 1.5 0 0 0 4.5 4v2.5L3 8l1.5 1.5V12A1.5 1.5 0 0 0 6 13.5h.5M9.5 2.5h.5A1.5 1.5 0 0 1 11.5 4v2.5L13 8l-1.5 1.5V12a1.5 1.5 0 0 1-1.5 1.5h-.5"/>`),
			"trash":                              parse(`<path d="M2.5 4.5h11M6 4.5V2.5h4v2M4 4.5l.75 9h6.5l.75-9M6.75 7v4M9.25 7v4"/>`),
			"terminal":                           parse(`<rect x="2" y="3" width="12" height="10" rx="2"/><polyline points="4.5 6.5 7 8.5 4.5 10.5"/><line x1="8.5" y1="10.5" x2="11.5" y2="10.5"/>`),
			"gearshape":                          parse(`<circle cx="8" cy="8" r="2.5"/><circle cx="8" cy="8" r="5.5"/>`),
			"arrow.up.left.and.arrow.down.right": parse(`<polyline points="9.5 3 13 3 13 6.5"/><line x1="8.5" y1="7.5" x2="13" y2="3"/><polyline points="6.5 13 3 13 3 9.5"/><line x1="7.5" y1="8.5" x2="3" y2="13"/>`),
			"arrow.down.right.and.arrow.up.left": parse(`<polyline points="12.5 6.5 9 6.5 9 3"/><line x1="13" y1="2.5" x2="9" y2="6.5"/><polyline points="3.5 9.5 7 9.5 7 13"/><line x1="3" y1="13.5" x2="7" y2="9.5"/>`),
			"sparkles":                           parse(`<path d="M8 2l1.4 4.2L13.5 8l-4.1 1.8L8 14l-1.4-4.2L2.5 8l4.1-1.8L8 2z"/>`),
			"bolt":                               parse(`<polygon points="9 2 4 9 8 9 7 14 12 7 8 7 9 2"/>`),
			"externaldrive":                      parse(`<rect x="2" y="4" width="12" height="8" rx="2"/><line x1="2" y1="9.5" x2="14" y2="9.5"/>`),
			"brain":                              parse(`<circle cx="6" cy="7" r="3.5"/><circle cx="10" cy="7" r="3.5"/><circle cx="8" cy="10" r="3"/>`),
			"compass":                            parse(`<circle cx="8" cy="8" r="5.5"/><polygon points="6.5 6.5 10.5 5.5 9.5 9.5 5.5 10.5"/>`),
			"circle.inset.filled":                parse(`<circle cx="8" cy="8" r="5.5"/><circle cx="8" cy="8" r="2"/>`),
			"arrow.triangle.pull":                parse(`<circle cx="4.5" cy="4" r="1.5"/><circle cx="4.5" cy="12" r="1.5"/><circle cx="11.5" cy="12" r="1.5"/><line x1="4.5" y1="5.5" x2="4.5" y2="10.5"/><path d="M11.5 10.5V6.5a2 2 0 0 0-2-2H8"/>`),
			"arrow.left.arrow.right":             parse(`<polyline points="5 2.5 2.5 5 5 7.5"/><line x1="2.5" y1="5" x2="13.5" y2="5"/><polyline points="11 8.5 13.5 11 11 13.5"/><line x1="13.5" y1="11" x2="2.5" y2="11"/>`),
			"camera":                             parse(`<path d="M2 5.5h2.8L6 3.5h4l1.2 2H14v7.5H2z"/><circle cx="8" cy="9" r="2.3"/>`),
			"line.3.horizontal.decrease.circle":  parse(`<circle cx="8" cy="8" r="5.5"/><line x1="5" y1="6.2" x2="11" y2="6.2"/><line x1="6" y1="8.2" x2="10" y2="8.2"/><line x1="7" y1="10.2" x2="9" y2="10.2"/>`),
			"link":                               parse(`<path d="M7 9a2.5 2.5 0 0 0 3.6 0l2-2A2.5 2.5 0 0 0 9 3.4l-1 1"/><path d="M9 7a2.5 2.5 0 0 0-3.6 0l-2 2A2.5 2.5 0 0 0 7 12.6l1-1"/>`),
			"macwindow":                          parse(`<rect x="2" y="3" width="12" height="10" rx="1.5"/><line x1="2" y1="6" x2="14" y2="6"/>`),
			"arrow.triangle.branch":              parse(`<circle cx="4.5" cy="3.5" r="1.5"/><circle cx="4.5" cy="12.5" r="1.5"/><circle cx="11.5" cy="5.5" r="1.5"/><line x1="4.5" y1="5" x2="4.5" y2="11"/><path d="M11.5 7c0 2.5-2 3.5-7 4"/>`),
			"ellipsis":                           parse(`<circle cx="4" cy="8" r="1"/><circle cx="8" cy="8" r="1"/><circle cx="12" cy="8" r="1"/>`),
			"checkmark":                          parse(`<polyline points="3.5 8.5 6.5 11.5 12.5 4.5"/>`),
			"exclamationmark.triangle":           parse(`<polygon points="8 2.5 14 13 2 13"/><line x1="8" y1="6.5" x2="8" y2="9.5"/>`),
			"rectangle.split.2x1":                parse(`<rect x="2" y="3" width="12" height="10" rx="2"/><line x1="8" y1="3" x2="8" y2="13"/>`),
			"rectangle.split.1x2":                parse(`<rect x="2" y="3" width="12" height="10" rx="2"/><line x1="2" y1="8" x2="14" y2="8"/>`),
			"globe":                              parse(`<circle cx="8" cy="8" r="5.5"/><line x1="2.5" y1="8" x2="13.5" y2="8"/><ellipse cx="8" cy="8" rx="2.5" ry="5.5"/>`),
			"person.crop.circle":                 parse(`<circle cx="8" cy="8" r="5.5"/><circle cx="8" cy="6.5" r="1.8"/><path d="M4.5 12a4 4 0 0 1 7 0"/>`),
			"shield":                             parse(`<path d="M8 2.5l5 2v3.5c0 3-2 4.8-5 5.8-3-1-5-2.8-5-5.8V4.5l5-2z"/>`),
			"doc.on.doc":                         parse(`<rect x="5" y="4.5" width="7.5" height="9" rx="1.5"/><path d="M3.5 11.5V3.5A1.5 1.5 0 0 1 5 2h5.5"/>`),
			"play":                               parse(`<polygon points="4.5 3 13 8 4.5 13"/>`),
			"play.fill":                          parse(`<polygon points="4.5 3 13 8 4.5 13"/>`),
			"arrow.turn.down.right":              parse(`<path d="M3.5 3v5.5a2 2 0 0 0 2 2h7"/><polyline points="9.5 7.5 12.5 10.5 9.5 13.5"/>`),
			"arrow.up":                           parse(`<line x1="8" y1="13" x2="8" y2="3"/><polyline points="4 7 8 3 12 7"/>`),
			"arrow.down":                         parse(`<line x1="8" y1="3" x2="8" y2="13"/><polyline points="4 9 8 13 12 9"/>`),
			"equal":                              parse(`<line x1="3.5" y1="6" x2="12.5" y2="6"/><line x1="3.5" y1="10" x2="12.5" y2="10"/>`),
			"minus":                              parse(`<line x1="3.5" y1="8" x2="12.5" y2="8"/>`),
			"stop.fill":                          parse(`<rect x="4" y="4" width="8" height="8" rx="1.5"/>`),
			"exclamationmark.square.fill":        parse(`<rect x="2.5" y="2.5" width="11" height="11" rx="2"/><line x1="8" y1="5" x2="8" y2="8.5"/><line x1="8" y1="10.7" x2="8" y2="11"/>`),
			"arrow.clockwise":                    parse(`<path d="M13 8a5 5 0 1 1-1.5-3.5L13 6"/><polyline points="13 3 13 6 10 6"/>`),
			"arrow.up.right.square":              parse(`<path d="M8.5 3H4.5A1.5 1.5 0 0 0 3 4.5v7A1.5 1.5 0 0 0 4.5 13h7a1.5 1.5 0 0 0 1.5-1.5V7.5"/><polyline points="10.5 2.5 13.5 2.5 13.5 5.5"/><line x1="7.5" y1="8.5" x2="13.5" y2="2.5"/>`),
			"arrow.right":                        parse(`<line x1="3" y1="8" x2="13" y2="8"/><polyline points="9 4 13 8 9 12"/>`),
			"clock":                              parse(`<circle cx="8" cy="8" r="5.5"/><polyline points="8 5 8 8 10.5 9.5"/>`),
			"sun.max":                            parse(`<circle cx="8" cy="8" r="3"/><line x1="8" y1="1.8" x2="8" y2="3.2"/><line x1="8" y1="12.8" x2="8" y2="14.2"/><line x1="1.8" y1="8" x2="3.2" y2="8"/><line x1="12.8" y1="8" x2="14.2" y2="8"/><line x1="3.6" y1="3.6" x2="4.6" y2="4.6"/><line x1="11.4" y1="11.4" x2="12.4" y2="12.4"/><line x1="12.4" y1="3.6" x2="11.4" y2="4.6"/><line x1="4.6" y1="11.4" x2="3.6" y2="12.4"/>`),
			"cloud":                              parse(`<path d="M4.5 12h7.5a2.5 2.5 0 0 0 .3-5 3.5 3.5 0 0 0-6.8-1A2.5 2.5 0 0 0 4.5 12z"/>`),
			"laptopcomputer":                     parse(`<rect x="3.5" y="3.5" width="9" height="6.5" rx="1"/><line x1="1.5" y1="12.5" x2="14.5" y2="12.5"/>`),
			"server.rack":                        parse(`<rect x="2.5" y="3" width="11" height="4.5" rx="1"/><rect x="2.5" y="8.5" width="11" height="4.5" rx="1"/><line x1="5" y1="5.25" x2="6" y2="5.25"/><line x1="5" y1="10.75" x2="6" y2="10.75"/>`),
			"shippingbox":                        parse(`<path d="M8 2l5.5 2.8v6.4L8 14l-5.5-2.8V4.8L8 2z"/><polyline points="2.5 4.8 8 7.6 13.5 4.8"/><line x1="8" y1="7.6" x2="8" y2="14"/>`),
			"questionmark.circle":                parse(`<circle cx="8" cy="8" r="5.5"/><path d="M6.4 6.6a1.6 1.6 0 1 1 2.3 1.5c-.5.3-.7.5-.7 1.1"/><line x1="8" y1="10.9" x2="8" y2="11"/>`),
			"moon.zzz":                           parse(`<path d="M10.5 10.5a4.5 4.5 0 0 1-5-5 4.5 4.5 0 1 0 5 5z"/><polyline points="8.5 3 11 3 8.5 5.5 11 5.5"/><polyline points="12 5 14 5 12 7 14 7"/>`),
			"calendar":                           parse(`<rect x="2.5" y="3.5" width="11" height="10" rx="1.5"/><line x1="2.5" y1="6.8" x2="13.5" y2="6.8"/><line x1="5.5" y1="2" x2="5.5" y2="4.5"/><line x1="10.5" y1="2" x2="10.5" y2="4.5"/>`),
			"slider.horizontal.3":                parse(`<line x1="2" y1="4" x2="14" y2="4"/><line x1="2" y1="8" x2="14" y2="8"/><line x1="2" y1="12" x2="14" y2="12"/><circle cx="10.5" cy="4" r="1.3" fill="currentColor"/><circle cx="5" cy="8" r="1.3" fill="currentColor"/><circle cx="9" cy="12" r="1.3" fill="currentColor"/>`),
			"paintbrush":                         parse(`<path d="M13.5 2.5L7 9"/><path d="M6.8 8.8a2.3 2.3 0 0 0-3.3 1.5c-.2 1.4-.6 2-1.5 2.7 2 .8 4.6.5 5.5-1a2.3 2.3 0 0 0-.7-3.2z"/>`),
			"bell":                               parse(`<path d="M4 11V7a4 4 0 0 1 8 0v4l1.2 1.2H2.8L4 11z"/><path d="M6.8 14.2h2.4"/>`),
			"bell.badge":                         parse(`<path d="M9 3.1A4 4 0 0 0 4 7v4l-1.2 1.2h10.4L12 11V9"/><path d="M6.8 14.2h2.4"/><circle cx="12" cy="4.5" r="1.7"/>`),
			"folder.badge.plus":                  parse(`<path d="M14 7.5V6a1.5 1.5 0 0 0-1.5-1.5H8L6.5 3h-3A1.5 1.5 0 0 0 2 4.5V12a1.5 1.5 0 0 0 1.5 1.5H8"/><path d="M12 9.5v5M9.5 12h5"/>`),
			"command":                            parse(`<path d="M6 6h4v4H6z"/><path d="M6 6H4.2A1.8 1.8 0 1 1 6 4.2V6zM10 6V4.2A1.8 1.8 0 1 1 11.8 6H10zM10 10h1.8a1.8 1.8 0 1 1-1.8 1.8V10zM6 10v1.8A1.8 1.8 0 1 1 4.2 10H6z"/>`),
			"cpu":                                parse(`<rect x="4" y="4" width="8" height="8" rx="1.5"/><path d="M6.3 2v2M9.7 2v2M6.3 12v2M9.7 12v2M2 6.3h2M2 9.7h2M12 6.3h2M12 9.7h2"/>`),
			"person.2":                           parse(`<circle cx="6" cy="5.5" r="2.2"/><path d="M2 13a4 4 0 0 1 8 0"/><path d="M10.5 3.6a2.2 2.2 0 0 1 0 3.9M11.8 9.6A4 4 0 0 1 14 13"/>`),
			"square.and.arrow.down":              parse(`<path d="M5.5 6H4a1 1 0 0 0-1 1v5.5a1 1 0 0 0 1 1h8a1 1 0 0 0 1-1V7a1 1 0 0 0-1-1h-1.5"/><line x1="8" y1="2" x2="8" y2="9.5"/><polyline points="5.8 7.5 8 9.7 10.2 7.5"/>`),
			"checklist":                          parse(`<polyline points="2 4.5 3.2 5.7 5.5 3"/><polyline points="2 11 3.2 12.2 5.5 9.5"/><line x1="8" y1="4.5" x2="14" y2="4.5"/><line x1="8" y1="11" x2="14" y2="11"/>`),
			"chart.bar":                          parse(`<rect x="2.5" y="8.5" width="2.6" height="5" rx=".6"/><rect x="6.7" y="5.5" width="2.6" height="8" rx=".6"/><rect x="10.9" y="2.5" width="2.6" height="11" rx=".6"/>`),
			"exclamationmark":                    parse(`<line x1="8" y1="3" x2="8" y2="10"/><line x1="8" y1="12.5" x2="8" y2="13"/>`),
			"arrow.uturn.backward":               parse(`<path d="M3 6h6.5a3.5 3.5 0 0 1 0 7H6"/><polyline points="6 3 3 6 6 9"/>`),
			"arrow.uturn.forward":                parse(`<path d="M13 6H6.5a3.5 3.5 0 0 0 0 7H10"/><polyline points="10 3 13 6 10 9"/>`),
			"arrow.left.arrow.right":             parse(`<line x1="3" y1="5.5" x2="13" y2="5.5"/><polyline points="10.5 3 13 5.5 10.5 8"/><line x1="13" y1="10.5" x2="3" y2="10.5"/><polyline points="5.5 8 3 10.5 5.5 13"/>`),
			"arrow.up.circle":                    parse(`<circle cx="8" cy="8" r="5.5"/><line x1="8" y1="11" x2="8" y2="5"/><polyline points="5.8 7.2 8 5 10.2 7.2"/>`),
			"arrow.up.right.square":              parse(`<rect x="2.5" y="2.5" width="11" height="11" rx="2"/><line x1="6" y1="10" x2="10" y2="6"/><polyline points="7 6 10 6 10 9"/>`),
			"checkmark.circle":                   parse(`<circle cx="8" cy="8" r="5.5"/><polyline points="5.5 8.3 7.3 10 10.5 6.3"/>`),
			"xmark.circle":                       parse(`<circle cx="8" cy="8" r="5.5"/><line x1="6" y1="6" x2="10" y2="10"/><line x1="10" y1="6" x2="6" y2="10"/>`),
			"info.circle":                        parse(`<circle cx="8" cy="8" r="5.5"/><line x1="8" y1="7.5" x2="8" y2="11"/><line x1="8" y1="5.1" x2="8" y2="5.2"/>`),
			"exclamationmark.octagon":            parse(`<polygon points="5.7 2.5 10.3 2.5 13.5 5.7 13.5 10.3 10.3 13.5 5.7 13.5 2.5 10.3 2.5 5.7"/><line x1="8" y1="5" x2="8" y2="8.5"/><line x1="8" y1="10.8" x2="8" y2="10.9"/>`),
			"line.3.horizontal.decrease.circle":  parse(`<circle cx="8" cy="8" r="5.5"/><line x1="5" y1="6" x2="11" y2="6"/><line x1="6" y1="8.2" x2="10" y2="8.2"/><line x1="7.2" y1="10.4" x2="8.8" y2="10.4"/>`),
			"circle.dashed":                      parse(`<circle cx="8" cy="8" r="5.5" stroke-dasharray="2 2.3"/>`),
			"square.dashed":                      parse(`<rect x="2.5" y="2.5" width="11" height="11" rx="2" stroke-dasharray="2 2.3"/>`),
			"square.grid.2x2":                    parse(`<rect x="2.5" y="2.5" width="4.5" height="4.5" rx="1"/><rect x="9" y="2.5" width="4.5" height="4.5" rx="1"/><rect x="2.5" y="9" width="4.5" height="4.5" rx="1"/><rect x="9" y="9" width="4.5" height="4.5" rx="1"/>`),
			"chevron.left.forwardslash.chevron.right": parse(`<polyline points="4.5 5 1.5 8 4.5 11"/><polyline points="11.5 5 14.5 8 11.5 11"/><line x1="9.3" y1="3.5" x2="6.7" y2="12.5"/>`),
			"sidebar.right":          parse(`<rect x="2" y="2.5" width="12" height="11" rx="2"/><line x1="10" y1="2.5" x2="10" y2="13.5"/>`),
			"bell.badge":             parse(`<path d="M4 11V7a4 4 0 0 1 5-3.9M12 8v3l1.2 1.2H2.8L4 11"/><path d="M6.8 14.2h2.4"/><circle cx="12" cy="4" r="1.7" fill="currentColor"/>`),
			"book":                   parse(`<path d="M8 4.5C6.5 3.3 4.5 3 2.5 3v9c2 0 4 .3 5.5 1.5 1.5-1.2 3.5-1.5 5.5-1.5V3c-2 0-4 .3-5.5 1.5z"/><line x1="8" y1="4.5" x2="8" y2="13.5"/>`),
			"camera":                 parse(`<path d="M2 5.5A1.5 1.5 0 0 1 3.5 4h1.7l1-1.5h3.6l1 1.5h1.7A1.5 1.5 0 0 1 14 5.5V11a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 11z"/><circle cx="8" cy="8" r="2.3"/>`),
			"cursorarrow.rays":       parse(`<path d="M6.5 6.5l7 2.6-3 1.4-1.4 3z"/><line x1="5.5" y1="2" x2="5.5" y2="3.8"/><line x1="2" y1="5.5" x2="3.8" y2="5.5"/><line x1="3" y1="3" x2="4.2" y2="4.2"/>`),
			"eye":                    parse(`<path d="M1.8 8S4 3.8 8 3.8 14.2 8 14.2 8 12 12.2 8 12.2 1.8 8 1.8 8z"/><circle cx="8" cy="8" r="1.9"/>`),
			"folder.badge.plus":      parse(`<path d="M8 13H3.5A1.5 1.5 0 0 1 2 11.5v-7A1.5 1.5 0 0 1 3.5 3h3L8 4.5h4.5A1.5 1.5 0 0 1 14 6v1.5"/><line x1="12" y1="9.5" x2="12" y2="14"/><line x1="9.8" y1="11.8" x2="14.2" y2="11.8"/>`),
			"link":                   parse(`<path d="M7 9a2.5 2.5 0 0 0 3.5 0l2-2A2.5 2.5 0 0 0 9 3.5l-1 1"/><path d="M9 7a2.5 2.5 0 0 0-3.5 0l-2 2A2.5 2.5 0 0 0 7 12.5l1-1"/>`),
			"pencil.tip.crop.circle": parse(`<circle cx="8" cy="8" r="5.5"/><path d="M6 11l.5-2.3L9.6 5.6l1.3 1.3-3.1 3.1z"/>`),
			"pip.exit":               parse(`<rect x="2" y="3" width="12" height="10" rx="1.5"/><rect x="8.5" y="8" width="3.5" height="3" rx=".5" fill="currentColor"/><polyline points="4.5 7.5 4.5 5.5 6.5 5.5"/><line x1="4.5" y1="5.5" x2="7" y2="8"/>`),
			"plus.bubble":            parse(`<path d="M3.5 3h9A1.5 1.5 0 0 1 14 4.5v5a1.5 1.5 0 0 1-1.5 1.5H7l-3 2.5V11h-.5A1.5 1.5 0 0 1 2 9.5v-5A1.5 1.5 0 0 1 3.5 3z"/><line x1="8" y1="5" x2="8" y2="9"/><line x1="6" y1="7" x2="10" y2="7"/>`),
			"text.bubble":            parse(`<path d="M3.5 3h9A1.5 1.5 0 0 1 14 4.5v5a1.5 1.5 0 0 1-1.5 1.5H7l-3 2.5V11h-.5A1.5 1.5 0 0 1 2 9.5v-5A1.5 1.5 0 0 1 3.5 3z"/><line x1="5" y1="6" x2="11" y2="6"/><line x1="5" y1="8.2" x2="9" y2="8.2"/>`),
			"text.quote":             parse(`<line x1="3" y1="3.5" x2="3" y2="12.5"/><line x1="6" y1="5" x2="13.5" y2="5"/><line x1="6" y1="8" x2="13.5" y2="8"/><line x1="6" y1="11" x2="10.5" y2="11"/>`),
			"text.alignleft":         parse(`<line x1="2.5" y1="4" x2="13.5" y2="4"/><line x1="2.5" y1="6.7" x2="9.5" y2="6.7"/><line x1="2.5" y1="9.4" x2="13.5" y2="9.4"/><line x1="2.5" y1="12" x2="9.5" y2="12"/>`),
			"tray.full":              parse(`<path d="M2 9l1.8-5h8.4L14 9v3a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 12z"/><path d="M2 9h3.5l1 1.8h3L10.5 9H14"/><line x1="5.5" y1="6.5" x2="10.5" y2="6.5"/>`),
			"wrench.and.screwdriver": parse(`<path d="M9.5 6.5L4 12a1.2 1.2 0 0 1-1.7-1.7L7.8 4.8A3 3 0 0 1 11.5 2.5L10 4l.5 1.7 1.7.5 1.5-1.5A3 3 0 0 1 9.5 6.5z"/><line x1="9.5" y1="9.5" x2="13" y2="13"/>`),
			"stop":                   parse(`<rect x="4" y="4" width="8" height="8" rx="1.5"/>`),
		}
		for name, svg := range map[string]string{
			"circle":        `<circle cx="8" cy="8" r="5.5"/>`,
			"hand":          `<path d="M5 8.5V4a1 1 0 0 1 2 0v3.5M7 7V2.8a1 1 0 0 1 2 0V7M9 7.2V3.6a1 1 0 0 1 2 0V8M11 7a1 1 0 0 1 2 0v3a4 4 0 0 1-4 4H8.3a4 4 0 0 1-3.2-1.6L2.7 9.2a1 1 0 0 1 1.5-1.3L5 8.7"/>`,
			"return":        `<path d="M13 4v3a2 2 0 0 1-2 2H3"/><polyline points="6 6 3 9 6 12"/>`,
			"sailboat.fill": `<path d="M2 11h12l-1.6 2.5H3.6z" fill="currentColor"/><path d="M8.6 2.5v7H13zM7.2 4.5v5H4z" fill="currentColor"/>`,
		} {
			fallbackMap[name] = parse(svg)
		}
		for name, like := range map[string]string{
			"arrow.up.forward.square": "arrow.up.right.square",
			"checkmark.circle.fill":   "checkmark.circle",
		} {
			fallbackMap[name] = fallbackMap[like]
		}
	})
}

func fallbackFor(name string) *ui.SVG {
	initFallbacks()
	if svg, ok := fallbackMap[name]; ok {
		return svg
	}
	return defaultIcon
}

// Icon renders a crisp macOS SF Symbol via plugins/sfsymbols with a geometric
// SVG fallback when running on non-macOS systems or for unmapped names.
func Icon(sfName string, size float32, color s.Color) ui.Element {
	if size <= 0 {
		size = 14
	}
	if color == (s.Color{}) {
		color = s.Palette.TextMuted
	}
	return ui.Untrack(func() sfsymbols.SymbolElement { return sfsymbols.Symbol(sfName) }).
		Size(size).
		Color(color).
		Weight(sfsymbols.Medium).
		Fallback(fallbackFor(sfName)).Element
}

// IconFilled renders the filled SF Symbol variant when available.
func IconFilled(sfName string, size float32, color s.Color) ui.Element {
	if size <= 0 {
		size = 14
	}
	if color == (s.Color{}) {
		color = s.Palette.Accent
	}
	return ui.Untrack(func() sfsymbols.SymbolElement { return sfsymbols.Symbol(sfName) }).
		Size(size).
		Color(color).
		Weight(sfsymbols.Medium).
		Fill().
		Fallback(fallbackFor(sfName)).Element
}

// ThinkingDots renders a subtle three-dot agent thinking indicator.
func ThinkingDots(size float32, color s.Color) ui.Element {
	if size <= 0 {
		size = 10
	}
	if color == (s.Color{}) {
		color = s.Palette.Accent
	}
	return loading.BouncingDots(loading.Options{
		Size:  size,
		Color: color,
	})
}

// Divider builds a horizontal hairline separator inside a surface.
func Divider() ui.Element {
	return ui.Box().
		Style(s.Width(s.Fill), s.Height(HairlineWidth), s.Background(func() s.Color { return Current().Hairline }), s.NoShrink(true))
}

// VerticalDivider builds a vertical hairline separator inside a surface.
func VerticalDivider() ui.Element {
	return ui.Box().
		Style(s.Width(HairlineWidth), s.Height(s.Fill), s.Background(func() s.Color { return Current().Hairline }), s.NoShrink(true))
}

// Keycap builds one keyboard key cap, as "⌘K".
func Keycap(label string) ui.Element {
	return ui.Row().
		Style(
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(0, 5),
			s.Height(18),
			s.MinWidth(18),
			s.Radius(KbdRadius),
			s.Background(func() s.Color { return Current().Hover }),
			s.BorderWidth(HairlineWidth),
			s.BorderColor(func() s.Color { return Current().Border }),
			s.NoShrink(true),
		).
		Children(func() {
			Caption.Apply(ui.Text(label)).Style(s.TextColor(func() s.Color { return Current().TextMuted }), s.SingleLine(true))
		})
}

// Kbd builds a row of key caps, one per key, as "⌘" and "K".
func Kbd(_ Palette, keys ...string) ui.Element {
	return ui.Row().Style(s.Gap(3), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		for _, k := range keys {
			Keycap(k)
		}
	})
}

// GlassPanel builds a Liquid Glass container using plugins/glass with a subtle hairline border.
func GlassPanel(radius float32) ui.Element {
	if radius <= 0 {
		radius = PanelRadius
	}
	return ui.Column().
		Style(s.Radius(radius), s.BorderWidth(HairlineWidth), s.BorderColor(func() s.Color { return Current().Border }), s.Overflow(s.Clip)).
		Material(glass.Glass{Style: glass.Regular, Clarity: 0.35})
}
