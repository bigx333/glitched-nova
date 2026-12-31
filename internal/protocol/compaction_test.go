package protocol

import "testing"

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
