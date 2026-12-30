package mobile

import (
	"path"
	"strings"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// renderMessageFile is a file, a diff or a file of Drive that a message names.
// A tap opens it, as on the desktop.
func renderMessageFile(st *state.AppState, s *Shell, threadID, key string, f thread.MessageFile) {
	part := f.Part
	if part.Path == "" && part.Type != "diff_ref" {
		Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: f.Icon, Label: f.Label}).Style(mygostyle.Shrink(1), mygostyle.MinWidth(0), mygostyle.AlignSelf(mygostyle.Center))
		return
	}
	tappable(key, CompactHeight, func(face ui.Element, pressed *ui.Signal[bool]) {
		face.Style(
			mygostyle.MinWidth(0),
			mygostyle.Padding(0, 10),
			mygostyle.Gap(6),
			mygostyle.Radius(RadiusChip),
			mygostyle.Background(func() mygostyle.Color {
				if pressed.Get() {
					return theme.Current().Active
				}
				return theme.Current().Hover
			}),
		).Children(func() {
			theme.Icon(f.Icon, 13, mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted }), mygostyle.NoShrink(true))
			Label(Mono, f.Label, mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }), mygostyle.SingleLine(true), mygostyle.Shrink(1), mygostyle.MinWidth(0))
		})
	}).Label(f.Label).Style(mygostyle.MaxWidth(mygostyle.Percent(100)), mygostyle.Shrink(1)).OnClick(func() {
		mygo.Haptics.Selection()
		switch part.Type {
		case "diff_ref":
			id := threadID
			if part.Path != "" {
				id += "?" + part.Path
			}
			s.openPage(diffsPage, id)
		case "drive_ref":
			if panes.OpenImageFile(st, threadID, state.PaneTab{Kind: state.PaneDriveFile, ResourceID: part.VolumeID, Path: part.Path}) {
				return
			}
			at := driveAt{volume: part.VolumeID}
			if folder := path.Dir(strings.Trim(part.Path, "/")); at.volume != "" && folder != "." {
				at.folder = folder
			}
			perHub(s, newDriveUI).history.Set(false)
			s.openPage(drivePage, at.id())
		default:
			panes.OpenFileFromChat(st, threadID, part.Path, 0)
		}
	})
}
