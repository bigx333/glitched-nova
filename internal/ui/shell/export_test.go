package shell

import "github.com/egoist/mygo"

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
