// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"net"
	"os"
	"strings"
	"testing"
)

const procNetHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode"

func TestPeerUIDFromTableFindsTheIPv4ClientSocket(t *testing.T) {
	// Given /proc/net/tcp with the listener, the connection's server side and its client
	// side (127.0.0.1:40000 -> 127.0.0.1:8080) owned by uid 1001.
	table := strings.Join([]string{
		procNetHeader,
		"   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1 1 0 100 0 0 10 0",
		"   1: 0100007F:1F90 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 2 1 0 20 4 30 10 -1",
		"   2: 0100007F:9C40 0100007F:1F90 01 00000000:00000000 00:00000000 00000000  1001        0 3 1 0 20 4 30 10 -1",
	}, "\n")

	// When the owner of the client 127.0.0.1:40000 is looked up.
	uid, known := peerUIDFromTable(strings.NewReader(table), "127.0.0.1:40000", "127.0.0.1:8080")

	// Then it is the client socket's owner, not the listener's.
	if !known || uid != 1001 {
		t.Fatalf("uid = %d, %v; want 1001", uid, known)
	}
	if _, known := peerUIDFromTable(strings.NewReader(table), "127.0.0.1:40001", "127.0.0.1:8080"); known {
		t.Error("a client socket that is not in the table was found")
	}
}

func TestPeerUIDFromTableFindsTheIPv6ClientSocket(t *testing.T) {
	// Given /proc/net/tcp6 with the listener on ::1, the connection's server side and its
	// client side ([::1]:40000 -> [::1]:8080) owned by uid 1001.
	loopback := "00000000000000000000000001000000"
	table := strings.Join([]string{
		procNetHeader,
		"   0: " + loopback + ":1F90 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1 1 0 100 0 0 10 0",
		"   1: " + loopback + ":1F90 " + loopback + ":9C40 01 00000000:00000000 00:00000000 00000000  1000        0 2 1 0 20 4 30 10 -1",
		"   2: " + loopback + ":9C40 " + loopback + ":1F90 01 00000000:00000000 00:00000000 00000000  1001        0 3 1 0 20 4 30 10 -1",
	}, "\n")

	// When the owner of the client [::1]:40000 is looked up.
	uid, known := peerUIDFromTable(strings.NewReader(table), "[::1]:40000", "[::1]:8080")

	// Then it is the client socket's owner, not the listener's.
	if !known || uid != 1001 {
		t.Fatalf("uid = %d, %v; want 1001", uid, known)
	}
	if _, known := peerUIDFromTable(strings.NewReader(table), "127.0.0.1:40000", "127.0.0.1:8080"); known {
		t.Error("an IPv4 client was found in an IPv6 table")
	}
}

func TestLoopbackPeerUIDIsTheCurrentUserForOwnConnections(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			if host == "::1" && !ipv6LoopbackAvailable() {
				t.Skip("this host has no IPv6 loopback")
			}
			// Given a loopback connection this process opened.
			listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			client, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			server, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()

			// When the owner of its client socket is looked up.
			uid, known := loopbackPeerUID(server.RemoteAddr().String(), server.LocalAddr().String())

			// Then it is this process's user (where /proc/net lists it).
			if !known {
				t.Skip("/proc/net does not list the connection here")
			}
			if uid != os.Getuid() {
				t.Fatalf("uid = %d, want %d", uid, os.Getuid())
			}
		})
	}
}
