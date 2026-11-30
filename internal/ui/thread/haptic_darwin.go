//go:build darwin && !ios

package thread

import (
	"sync"
	"testing"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// MyGo has no haptics, so the trackpad's are AppKit's own, called through
// the Objective-C runtime: NSHapticFeedbackManager's default performer
// plays the pattern macOS uses for a value stepping between levels. Only a
// Force Touch trackpad plays it, while a finger is on it; the Touch Bar
// has no haptic engine.

const (
	hapticGeneric     = 0 // NSHapticFeedbackPatternGeneric
	hapticLevelChange = 2 // NSHapticFeedbackPatternLevelChange
	hapticNow         = 1 // NSHapticFeedbackPerformanceTimeNow
)

var (
	hapticOnce          sync.Once
	selDefaultPerformer objc.SEL
	selPerform          objc.SEL
	selIsMainThread     objc.SEL
	hapticManager       objc.Class
	nsThreadClass       objc.Class
)

func initHaptics() {
	hapticOnce.Do(func() {
		if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL|purego.RTLD_NOW); err == nil {
			selDefaultPerformer = objc.RegisterName("defaultPerformer")
			selPerform = objc.RegisterName("performFeedbackPattern:performanceTime:")
			selIsMainThread = objc.RegisterName("isMainThread")
			hapticManager = objc.GetClass("NSHapticFeedbackManager")
			nsThreadClass = objc.GetClass("NSThread")
		}
	})
}

func performHaptic(pattern int) {
	if testing.Testing() {
		return
	}
	initHaptics()
	if hapticManager == 0 {
		return
	}
	if nsThreadClass != 0 && !objc.Send[bool](objc.ID(nsThreadClass), selIsMainThread) {
		return
	}
	performer := objc.ID(hapticManager).Send(selDefaultPerformer)
	if performer != 0 {
		performer.Send(selPerform, pattern, hapticNow)
	}
}

// haptic plays a level-change tick on the trackpad. It runs on the main
// thread, where the view runs.
func haptic() {
	performHaptic(hapticLevelChange)
}

// hapticBump plays the generic pattern, a firmer bump, for something
// weighty: Full access granted.
func hapticBump() {
	performHaptic(hapticGeneric)
}
