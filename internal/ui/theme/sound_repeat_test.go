package theme

import (
	"testing"
	"time"
)

func TestSameSoundIsNotPlayedTwiceWithinASecond(t *testing.T) {
	sp, now := NewSoundPlayer(), time.Now()
	heard := func(name string, at time.Duration) bool {
		_, snd := sp.cue(name, now.Add(at))
		return snd != nil
	}
	if !heard("chime", 0) || heard("chime", 500*time.Millisecond) || !heard("knock", 500*time.Millisecond) || !heard("chime", 1100*time.Millisecond) {
		t.Fatal("want one chime a second, and other sounds beside it")
	}
}
