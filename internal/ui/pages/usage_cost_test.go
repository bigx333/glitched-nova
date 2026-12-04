package pages

import "testing"

func TestFormatUsageCost(t *testing.T) {
	cases := []struct {
		cost           float64
		runs, unpriced int
		want           string
	}{
		{1.5, 3, 0, "$1.50"},
		{1.5, 3, 1, "$1.50+"},
		{0, 2, 2, "n/a"},
	}
	for _, c := range cases {
		if got := formatUsageCost(c.cost, c.runs, c.unpriced); got != c.want {
			t.Errorf("formatUsageCost(%v, %d, %d) = %q, want %q", c.cost, c.runs, c.unpriced, got, c.want)
		}
	}
}
