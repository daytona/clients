// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !linux

package auth

// platformPeerOwner: socket owners cannot be looked up here; the start
// link's cookie binding alone applies.
func platformPeerOwner() peerOwner {
	return func(string, int) (int, peerStatus) { return 0, peerUnsupported }
}
