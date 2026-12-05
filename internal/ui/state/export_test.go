package state

// SetAsyncDispatchForTest makes RenameThread run its backend call on a
// goroutine, as with a window attached, and hand its result to dispatch.
func (s *AppState) SetAsyncDispatchForTest(dispatch func(func())) {
	s.asyncDispatch = dispatch
}
