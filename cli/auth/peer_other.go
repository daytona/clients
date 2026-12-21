// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !linux

package auth

import "net"

// peerTables is empty here: there is no socket-owner lookup, and the cookie binding alone
// applies.
func peerTables() []string { return nil }

// loopbackPeerUID cannot tell the owner of a loopback client socket here.
func loopbackPeerUID([]string, string, string) (int, bool, error) { return 0, false, nil }

// tcpState cannot read a socket's TCP state here.
func tcpState(net.Conn) (uint8, bool) { return 0, false }
