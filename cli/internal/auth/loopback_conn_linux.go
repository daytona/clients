// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// TCP states as in the kernel's TCP_INFO (include/net/tcp_states.h).
const (
	tcpEstablished = 1
	tcpClose       = 7
)

// connClosed reports, from the kernel's TCP state, whether c's client is
// gone: before the response (written=false) anything but ESTABLISHED (the
// client reset it, or closed its side, as a request abandoned in the accept
// queue has); after it, only a reset connection. When the state cannot be
// read, the client is not known to be gone: a client that reset its
// connection can then still bind the login (it holds the cookie but cannot
// use it once gone; the user's browser then stops the login as a second one).
func connClosed(c net.Conn, written bool) bool {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	var state uint8
	var infoErr error
	if err := raw.Control(func(fd uintptr) {
		var info *unix.TCPInfo
		info, infoErr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
		if infoErr == nil {
			state = info.State
		}
	}); err != nil || infoErr != nil {
		return false
	}
	if written {
		return state == tcpClose
	}
	return state != tcpEstablished
}
