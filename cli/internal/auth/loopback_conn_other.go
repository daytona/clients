// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !linux

package auth

import "net"

// connClosed: the TCP state is not read here. Before the response, the
// request's cancellation tells that its client is gone; after it, only a
// failed write does, so a client that resets right after the response is
// written can still bind the login here (it got the cookie, but cannot use
// it once gone).
func connClosed(net.Conn, bool) bool { return false }
