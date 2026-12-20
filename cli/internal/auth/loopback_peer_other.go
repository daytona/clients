// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !linux

package auth

// peerLookupSupported: no socket-owner lookup here; the cookie binding
// alone applies.
var peerLookupSupported = func() bool { return false }

// loopbackPeerUID cannot tell the owner of a loopback client socket here.
func loopbackPeerUID(string, int) (int, bool) { return 0, false }
