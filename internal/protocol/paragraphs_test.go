package protocol

import "testing"

func TestParagraphGap(t *testing.T) {
	for _, tc := range []struct{ before, next, want string }{
		{"One.", "Two.", "\n\n"},
		{"One.\n", "Two.", "\n"},
		{"One.", "\nTwo.", "\n"},
		{"One.\n", "\nTwo.", ""},
		{"One.\n\n", "Two.", ""},
		{"One.", "\n\n\nTwo.", ""},
		{"One.\r\n \r\n", "Two.", ""},
		{"One.", "    code", "\n\n"},
		{"", "Two.", ""},
		{"\n", "Two.", ""},
		{"One.", "", ""},
		{"One.", "\n", ""},
	} {
		if got := ParagraphGap(tc.before, tc.next); got != tc.want {
			t.Errorf("ParagraphGap(%q, %q) = %q, want %q", tc.before, tc.next, got, tc.want)
		}
	}
}
