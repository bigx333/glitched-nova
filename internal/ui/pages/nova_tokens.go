package pages

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// hairlineH builds a horizontal separator inside a surface.
func hairlineH(c *ui.Context) ui.Element { return theme.Divider(c) }

// hairlineV builds a vertical separator inside a surface.
func hairlineV(c *ui.Context) ui.Element { return theme.VerticalDivider(c) }
