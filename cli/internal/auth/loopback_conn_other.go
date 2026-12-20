// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !linux

package auth

import "net"

// connClosed: the TCP state is not read here; the request's cancellation
// alone tells that its client is gone.
func connClosed(net.Conn, bool) bool { return false }
