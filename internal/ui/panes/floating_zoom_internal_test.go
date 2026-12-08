package panes

import "testing"

// TestFloatZoom: a float shows the page laid out floatLayoutWidth wide,
// scaled to its own width, no further down than minFloatZoom and never up.
func TestFloatZoom(t *testing.T) {
	for _, tc := range []struct {
		width float32
		want  float64
	}{
		{floatLayoutWidth, 1},
		{2 * floatLayoutWidth, 1},
		{640, 0.5},
		{800, 0.63},
		{480, 0.4}, // 0.375, held at the least zoom
		{100, 0.4},
		{0, 1}, // not laid out yet
	} {
		if got := floatZoom(tc.width); got != tc.want {
			t.Errorf("floatZoom(%v) = %v, want %v", tc.width, got, tc.want)
		}
	}
}
