//go:build !unix

package cliupdate

import "os/exec"

// ownGroup leaves cmd unchanged on platforms without Unix process groups.
func ownGroup(*exec.Cmd) (end func()) { return func() {} }

func signalZero(int) error { return nil }
