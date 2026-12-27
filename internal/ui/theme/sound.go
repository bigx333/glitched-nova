package theme

import (
	"math"
	"sort"
	"sync"
	"time"

	"github.com/egoist/mygo/audio"
)

const synthSampleRate = 48000

// SoundPlayer plays lightweight procedural completion and alert chimes via
// MyGo's pure-Go audio package without requiring external asset files.
type SoundPlayer struct {
	mu     sync.RWMutex
	sounds map[string]*audio.Sound
	volume float64
	muted  bool
	played map[string]time.Time // when each sound was last played
}

// NewSoundPlayer constructs a SoundPlayer preloaded with Nova's built-in cues.
func NewSoundPlayer() *SoundPlayer {
	sp := &SoundPlayer{
		sounds: make(map[string]*audio.Sound, 5),
		volume: 0.45,
	}
	sp.sounds["chime"] = synthNotes([]noteSpec{
		{freq: 587.33, start: 0.00, dur: 0.16, amp: 0.32}, // D5
		{freq: 880.00, start: 0.08, dur: 0.28, amp: 0.28}, // A5
	})
	sp.sounds["bloom"] = synthNotes([]noteSpec{
		{freq: 523.25, start: 0.00, dur: 0.20, amp: 0.28}, // C5
		{freq: 659.25, start: 0.06, dur: 0.24, amp: 0.26}, // E5
		{freq: 783.99, start: 0.12, dur: 0.32, amp: 0.24}, // G5
	})
	sp.sounds["droplet"] = synthNotes([]noteSpec{
		{freq: 987.77, start: 0.00, dur: 0.14, amp: 0.30}, // B5
	})
	sp.sounds["knock"] = synthNotes([]noteSpec{
		{freq: 330.00, start: 0.00, dur: 0.08, amp: 0.36},
		{freq: 440.00, start: 0.06, dur: 0.10, amp: 0.28},
	})
	sp.sounds["trio"] = synthNotes([]noteSpec{
		{freq: 523.25, start: 0.00, dur: 0.14, amp: 0.26},
		{freq: 659.25, start: 0.09, dur: 0.14, amp: 0.26},
		{freq: 1046.50, start: 0.18, dur: 0.28, amp: 0.24},
	})
	return sp
}

// Names returns the sorted list of built-in sound cue identifiers.
func (s *SoundPlayer) Names() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.sounds))
	for k := range s.sounds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SetVolume updates playback gain in [0, 1].
func (s *SoundPlayer) SetVolume(v float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	s.volume = v
}

// SetMuted enables or disables sound playback.
func (s *SoundPlayer) SetMuted(m bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.muted = m
}

// Play triggers the named sound cue non-blockingly. Unknown or empty names are no-ops.
func (s *SoundPlayer) Play(name string) {
	if s == nil || name == "" {
		return
	}
	vol, snd := s.cue(name, time.Now())
	if snd == nil {
		return
	}
	p := snd.NewPlayer()
	p.SetVolume(vol)
	p.Play()
}

// cue gives what Play should sound at now, or nil. The same sound isn't given
// twice within a second: after a break of the link the hub tells of every run
// that ended meanwhile, all at once.
func (s *SoundPlayer) cue(name string, now time.Time) (float64, *audio.Sound) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snd := s.sounds[name]
	if s.muted || s.volume <= 0 || snd == nil {
		return 0, nil
	}
	if last, ok := s.played[name]; ok && now.Sub(last) < time.Second {
		return 0, nil
	}
	if s.played == nil {
		s.played = make(map[string]time.Time)
	}
	s.played[name] = now
	return s.volume, snd
}

type noteSpec struct {
	freq  float64
	start float64 // seconds
	dur   float64 // seconds
	amp   float64
}

func synthNotes(notes []noteSpec) *audio.Sound {
	var totalSec float64
	for _, n := range notes {
		if end := n.start + n.dur; end > totalSec {
			totalSec = end
		}
	}
	frames := max(int(math.Ceil(totalSec*synthSampleRate)), 1)
	buf := make([]float32, frames)
	for _, n := range notes {
		startIdx := int(n.start * synthSampleRate)
		lenIdx := int(n.dur * synthSampleRate)
		for i := 0; i < lenIdx && startIdx+i < frames; i++ {
			t := float64(i) / synthSampleRate
			// Fast attack, smooth exponential decay for a clean marimba-like chime.
			attack := math.Min(1.0, t/0.008)
			decay := math.Exp(-5.5 * t / n.dur)
			env := attack * decay
			sig := math.Sin(2*math.Pi*n.freq*t) + 0.25*math.Sin(4*math.Pi*n.freq*t)
			buf[startIdx+i] += float32(n.amp * env * sig)
		}
	}
	// Soft clamp into [-1, 1].
	for i, v := range buf {
		if v > 0.95 {
			buf[i] = 0.95
		} else if v < -0.95 {
			buf[i] = -0.95
		}
	}
	return audio.NewSound(synthSampleRate, 1, buf)
}
