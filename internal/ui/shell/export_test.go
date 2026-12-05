package shell

import (
	"time"

	"github.com/egoist/mygo"
)

// SetMessageDialogForTest replaces the native mygo.Dialog.Message hook for
// deterministic unit testing and returns a restore function.
func SetMessageDialogForTest(fn func(mygo.MessageOptions) (mygo.MessageResult, error)) func() {
	dialogFnMu.Lock()
	prev := showMessageDialog
	showMessageDialog = fn
	dialogFnMu.Unlock()
	return func() {
		dialogFnMu.Lock()
		showMessageDialog = prev
		dialogFnMu.Unlock()
	}
}

// SetUsageNowForTest pins the clock the footer usage button reads.
func SetUsageNowForTest(now time.Time) (restore func()) {
	prev := usageNow
	usageNow = func() time.Time { return now }
	return func() { usageNow = prev }
}
