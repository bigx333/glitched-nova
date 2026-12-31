package protocol

import (
	"strings"
	"testing"
)

func TestFormatTokens(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0", 516: "516", 999: "999", 1_000: "1K", 6_700: "6.7K", 50_000: "50K", 301_800: "301.8K",
		400_000: "400K", 999_949: "999.9K", 999_950: "1M", 1_000_000: "1M", 1_250_000: "1.3M",
	} {
		if got := FormatTokens(n); got != want {
			t.Errorf("FormatTokens(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestIdleCompactionText(t *testing.T) {
	for _, tc := range []struct {
		before, after int64
		problem, want string
	}{
		{367_000, 21_400, "", "Compacted while idle · 367K → 21.4K tokens"},
		{367_000, 0, "", "Compacted while idle at 367K tokens"},
		{0, 0, "", "Compacted while idle"},
		{0, 0, "too short", "Couldn't compact while idle"},
	} {
		text := IdleCompactionText(tc.before, tc.after, tc.problem)
		line, more, _ := strings.Cut(text, "\n\n")
		if line != tc.want || tc.problem == "" && more != IdleCompactionReason || tc.problem != "" && more != tc.problem {
			t.Errorf("the text is %q, want the line %q", text, tc.want)
		}
		if !IsCompactionNote(Message{Role: RoleSystem, Status: "complete", Text: text, Parts: []ContentPart{{Type: PartCompact}}}) {
			t.Errorf("%q isn't a compaction note", line)
		}
	}
}
