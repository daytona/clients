// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !linux

package auth

// loopbackPeerUID cannot tell the owner of a loopback client socket here.
func loopbackPeerUID(string, string) (int, bool) { return 0, false }
