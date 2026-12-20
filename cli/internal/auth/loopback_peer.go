// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

// peerStatus is what a socket-owner lookup found for one request.
type peerStatus int

const (
	// peerUnsupported: this host gives no socket owners (no lookup on this
	// platform, or every table was missing or access-denied when the login
	// started); the start link's cookie binding alone applies.
	peerUnsupported peerStatus = iota
	// peerListed: the tables list the client socket's owner.
	peerListed
	// peerNotListed: every table was read and none lists the client socket,
	// so the connection comes from outside them (a relay such as WSL 2's
	// mirrored networking).
	peerNotListed
	// peerUnreadable: a table that was readable when the login started
	// could not be read now; the request cannot be checked.
	peerUnreadable
)

// peerOwner looks up the owner of the client socket of a connection from
// remoteAddr to the loopback listener on port.
type peerOwner func(remoteAddr string, port int) (uid int, status peerStatus)

// newPeerOwner decides, before the login's port exists (so no other local
// user can influence it), how this login looks up socket owners. Tests
// replace it.
var newPeerOwner = platformPeerOwner
