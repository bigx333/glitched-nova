package usage

import (
	"testing"
	"time"
)

func TestResetTime(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{3 * time.Hour, "3:00 PM"},
		{4 * 24 * time.Hour, "Wed 12:00 PM"},
		{6 * 24 * time.Hour, "Fri 12:00 PM"},
		{6*24*time.Hour + time.Hour, "Fri, Dec 11 1:00 PM"},
	} {
		if got := ResetTime(now.Add(tc.in), now); got != tc.want {
			t.Errorf("ResetTime(+%v)=%q want %q", tc.in, got, tc.want)
		}
	}
}
