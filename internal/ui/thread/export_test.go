package thread

import (
	"context"
	"time"

	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

// SetSentThumbRetryAfter overrides the failed-preview retry delay for a test.
func SetSentThumbRetryAfter(d time.Duration) (restore func()) {
	prev := sentThumbRetryAfter
	sentThumbRetryAfter = d
	sentThumbsRev.Set(sentThumbsRev.Peek() + 1)
	return func() {
		sentThumbRetryAfter = prev
		sentThumbsRev.Set(sentThumbsRev.Peek() + 1)
	}
}

// SetNowForTest pins the clock the limit banner and thread usage read.
func SetNowForTest(now time.Time) (restore func()) {
	prev := nowFn
	nowFn = func() time.Time { return now }
	nowTick.Set(nowTick.Peek() + 1)
	return func() {
		nowFn = prev
		nowTick.Set(nowTick.Peek() + 1)
	}
}

// CountBrowserToggleBuilds counts the builds of headers' browser toggles.
func CountBrowserToggleBuilds() (builds *int, restore func()) {
	n := 0
	onBrowserToggleBuilt = func() { n++ }
	return &n, func() { onBrowserToggleBuilt = nil }
}

// SetHistoryRetryPauseForTest shortens the wait between attempts to load a chat.
func SetHistoryRetryPauseForTest(d time.Duration) (restore func()) {
	prev := chat.RetryPause
	chat.RetryPause = d
	return func() { chat.RetryPause = prev }
}

func ReadFullToolOutputForTest(b state.Backend, threadID, itemID string) (string, error) {
	return chat.ReadToolOutput(context.Background(), b, threadID, itemID)
}
