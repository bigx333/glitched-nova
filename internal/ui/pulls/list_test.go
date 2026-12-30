package pulls

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

func TestChecksInWords(t *testing.T) {
	check := func(conclusion string) protocol.PullCheck { return protocol.PullCheck{Conclusion: conclusion} }
	for _, c := range []struct {
		checks []string
		tone   theme.Tone
		icon   string
		label  string
	}{
		{nil, theme.ToneNeutral, "", ""},
		{[]string{""}, theme.ToneWarning, "clock", "0/1"},
		{[]string{"success", "pending"}, theme.ToneWarning, "clock", "1/2"},
		{[]string{"success", "skipped", "neutral"}, theme.ToneSuccess, "checkmark", "3/3"},
		{[]string{"FAILURE", "", "cancelled"}, theme.ToneDanger, "xmark", "2 failed"},
	} {
		var checks []protocol.PullCheck
		for _, w := range c.checks {
			checks = append(checks, check(w))
		}
		got := SummarizeChecks(checks)
		if got.Icon != c.icon || got.Label != c.label || c.label != "" && got.Tone != c.tone {
			t.Errorf("%q: %+v", c.checks, got)
		}
	}
	skipTone, skipIcon := CheckTone(check("skipped"))
	waitTone, waitIcon := CheckTone(check("pending"))
	if skipTone == waitTone || skipIcon == waitIcon {
		t.Errorf("a skipped check looks like a pending one: %v %s", skipTone, skipIcon)
	}
}
