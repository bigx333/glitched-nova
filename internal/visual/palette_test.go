package visual

import "testing"

func TestValidKind(t *testing.T) {
	for _, k := range []Kind{KindHTML, KindWidget, KindImage} {
		if !ValidKind(k) {
			t.Errorf("ValidKind(%q) = false, want true", k)
		}
	}
	for _, k := range []Kind{"", "svg", "HTML", "pdf"} {
		if ValidKind(k) {
			t.Errorf("ValidKind(%q) = true, want false", k)
		}
	}
}

func TestRGBHexRoundTrip(t *testing.T) {
	cases := []struct {
		in   string
		want RGB
		hex  string
		ok   bool
	}{
		{"#ff00aa", RGB{255, 0, 170}, "#ff00aa", true},
		{"#FF00AA", RGB{255, 0, 170}, "#ff00aa", true},
		{"00ff88", RGB{0, 255, 136}, "#00ff88", true},
		{"  #f0a  ", RGB{255, 0, 170}, "#ff00aa", true},
		{"abc", RGB{0xaa, 0xbb, 0xcc}, "#aabbcc", true},
		{"", RGB{}, "", false},
		{"#", RGB{}, "", false},
		{"#12345", RGB{}, "", false},
		{"#1234567", RGB{}, "", false},
		{"#gggggg", RGB{}, "", false},
	}
	for _, tc := range cases {
		got, ok := ParseHex(tc.in)
		if ok != tc.ok {
			t.Errorf("ParseHex(%q) ok=%v want %v", tc.in, ok, tc.ok)
			continue
		}
		if !ok {
			continue
		}
		if got != tc.want {
			t.Errorf("ParseHex(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
		if got.Hex() != tc.hex {
			t.Errorf("RGB(%+v).Hex() = %q, want %q", got, got.Hex(), tc.hex)
		}
	}
}

func TestValidTone(t *testing.T) {
	for _, name := range TokenNames {
		if !ValidTone(name) {
			t.Errorf("ValidTone(%q) = false, want true", name)
		}
	}
	for _, bad := range []string{"", "red", "blue", "#fff", "chart0", "chart7", "ACCENT"} {
		if ValidTone(bad) {
			t.Errorf("ValidTone(%q) = true, want false", bad)
		}
	}
}

func TestEnsureContrast(t *testing.T) {
	darkBg := RGB{0x11, 0x11, 0x16}
	lightBg := RGB{0xff, 0xff, 0xff}

	t.Run("dark bg nudges dim foreground brighter", func(t *testing.T) {
		dim := RGB{0x2b, 0x2b, 0x35}
		got := EnsureContrast(dim, darkBg, 3.0)
		if ratio := ContrastRatio(got, darkBg); ratio < 3.0 {
			t.Fatalf("EnsureContrast(%s on %s) -> %s has contrast %.2f, want >= 3.0", dim.Hex(), darkBg.Hex(), got.Hex(), ratio)
		}
		if got.R <= dim.R && got.G <= dim.G && got.B <= dim.B {
			t.Fatalf("expected brighter color on dark bg, got %s from %s", got.Hex(), dim.Hex())
		}
	})

	t.Run("dark bg handles foreground darker than bg", func(t *testing.T) {
		nearBlack := RGB{0x02, 0x02, 0x04}
		got := EnsureContrast(nearBlack, darkBg, 4.5)
		if ratio := ContrastRatio(got, darkBg); ratio < 4.5 {
			t.Fatalf("contrast %.2f < 4.5 for %s on %s", ratio, got.Hex(), darkBg.Hex())
		}
	})

	t.Run("light bg nudges pale foreground darker", func(t *testing.T) {
		pale := RGB{0xd8, 0xe4, 0xf2}
		got := EnsureContrast(pale, lightBg, 3.0)
		if ratio := ContrastRatio(got, lightBg); ratio < 3.0 {
			t.Fatalf("EnsureContrast(%s on %s) -> %s has contrast %.2f, want >= 3.0", pale.Hex(), lightBg.Hex(), got.Hex(), ratio)
		}
		if got.R >= pale.R && got.G >= pale.G && got.B >= pale.B {
			t.Fatalf("expected darker color on light bg, got %s from %s", got.Hex(), pale.Hex())
		}
	})

	t.Run("sufficient contrast stays unchanged", func(t *testing.T) {
		vivid := RGB{0x38, 0xbd, 0xf8}
		got := EnsureContrast(vivid, darkBg, 3.0)
		if got != vivid {
			t.Fatalf("expected unchanged %s, got %s", vivid.Hex(), got.Hex())
		}
	})
}

func TestChartPaletteDropsCollidingHueAndEnforcesContrast(t *testing.T) {
	darkBg := RGB{0x12, 0x13, 0x18}
	lightBg := RGB{0xfa, 0xfa, 0xfc}

	t.Run("violet accent drops violet from chart2..6 on dark bg", func(t *testing.T) {
		violetAccent := RGB{0x8b, 0x5c, 0xf6} // ~258 deg
		pal := ChartPalette(violetAccent, darkBg, true)
		violetPool := curatedDarkChartColors[3]
		for i := 1; i < len(pal); i++ {
			if pal[i] == violetPool {
				t.Fatalf("palette[%d] kept violet %s despite violet accent %s", i, violetPool.Hex(), violetAccent.Hex())
			}
		}
		for i, c := range pal {
			if ratio := ContrastRatio(c, darkBg); ratio < 3.0 {
				t.Errorf("dark palette[%d] (%s) contrast %.2f < 3.0", i, c.Hex(), ratio)
			}
		}
	})

	t.Run("teal accent drops teal from chart2..6 on light bg", func(t *testing.T) {
		tealAccent := RGB{0x14, 0xb8, 0xa6} // ~173 deg
		pal := ChartPalette(tealAccent, lightBg, false)
		tealPool := curatedLightChartColors[0]
		for i := 1; i < len(pal); i++ {
			if pal[i] == tealPool {
				t.Fatalf("palette[%d] kept teal %s despite teal accent %s", i, tealPool.Hex(), tealAccent.Hex())
			}
		}
		for i, c := range pal {
			if ratio := ContrastRatio(c, lightBg); ratio < 3.0 {
				t.Errorf("light palette[%d] (%s) contrast %.2f < 3.0", i, c.Hex(), ratio)
			}
		}
	})

	t.Run("low-contrast accent gets nudged on dark and light backgrounds", func(t *testing.T) {
		dimAccent := RGB{0x22, 0x24, 0x30}
		palDark := ChartPalette(dimAccent, darkBg, true)
		if ratio := ContrastRatio(palDark[0], darkBg); ratio < 3.0 {
			t.Fatalf("chart1 on dark bg has contrast %.2f, want >= 3.0", ratio)
		}

		paleAccent := RGB{0xe8, 0xee, 0xf8}
		palLight := ChartPalette(paleAccent, lightBg, false)
		if ratio := ContrastRatio(palLight[0], lightBg); ratio < 3.0 {
			t.Fatalf("chart1 on light bg has contrast %.2f, want >= 3.0", ratio)
		}
	})
}
