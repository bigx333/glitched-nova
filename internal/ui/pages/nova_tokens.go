package pages

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// hairlineH builds a horizontal separator inside a surface.
func hairlineH() ui.Element { return theme.Divider() }

// hairlineV builds a vertical separator inside a surface.
func hairlineV() ui.Element { return theme.VerticalDivider() }
