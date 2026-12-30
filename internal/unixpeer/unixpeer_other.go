//go:build !darwin && !linux

package unixpeer

import "net"

func SameUser(net.Conn) error { return nil }
