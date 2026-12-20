// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"net"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPeerUIDFromTableFindsTheClientSocket(t *testing.T) {
	// Given /proc/net/tcp with the listener, the connection's server side and
	// its client side (127.0.0.1:40000 -> 127.0.0.1:8080) owned by uid 1001.
	table := strings.Join([]string{
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode",
		"   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1 1 0 100 0 0 10 0",
		"   1: 0100007F:1F90 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 2 1 0 20 4 30 10 -1",
		"   2: 0100007F:9C40 0100007F:1F90 01 00000000:00000000 00:00000000 00000000  1001        0 3 1 0 20 4 30 10 -1",
	}, "\n")

	// When the owner of the client 127.0.0.1:40000 is looked up.
	uid, known := peerUIDFromTable(strings.NewReader(table), "127.0.0.1:40000", 8080)

	// Then it is the client socket's owner, not the listener's.
	require.True(t, known)
	require.Equal(t, 1001, uid)
	_, known = peerUIDFromTable(strings.NewReader(table), "127.0.0.1:40001", 8080)
	require.False(t, known)
}

func TestLoopbackPeerUIDIsTheCurrentUserForOwnConnections(t *testing.T) {
	// Given a loopback connection this process opened.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	client, err := net.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	defer func() { _ = client.Close() }()
	server, err := ln.Accept()
	require.NoError(t, err)
	defer func() { _ = server.Close() }()

	// When the owner of its client socket is looked up.
	uid, known := loopbackPeerUID(server.RemoteAddr().String(), ln.Addr().(*net.TCPAddr).Port)

	// Then it is this process's user (where /proc/net/tcp lists it).
	if !known {
		t.Skip("/proc/net/tcp does not list the connection here")
	}
	require.Equal(t, os.Getuid(), uid)
}
