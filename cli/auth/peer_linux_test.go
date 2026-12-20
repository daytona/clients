// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
)

const procNetHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode"

// procNetAddr spells ip:port as this host's kernel does in /proc/net/tcp and tcp6: 32-bit
// words in the host's byte order, and the port in big-endian hex.
func procNetAddr(ip net.IP, port uint16) string {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	var b strings.Builder
	for i := 0; i < len(ip); i += 4 {
		fmt.Fprintf(&b, "%08X", binary.NativeEndian.Uint32(ip[i:]))
	}
	fmt.Fprintf(&b, ":%04X", port)
	return b.String()
}

func procNetRow(local, remote string, uid int) string {
	return fmt.Sprintf("   0: %s %s 01 00000000:00000000 00:00000000 00000000  %d        0 1 1 0 20 4 30 10 -1", local, remote, uid)
}

func TestPeerUIDFromTablesFindsTheClientSocket(t *testing.T) {
	loopback4 := net.IPv4(127, 0, 0, 1).To4()
	mapped := net.IPv4(127, 0, 0, 1).To16()
	loopback6 := net.IPv6loopback
	// Given /proc/net/tcp with the listener's side and the client side of 127.0.0.1:40000 ->
	// 127.0.0.1:8080 (uid 1001), and /proc/net/tcp6 with an IPv6 socket connected to
	// ::ffff:127.0.0.1:8080 from ::ffff:127.0.0.1:40002 (uid 1002) and a ::1 client
	// [::1]:40003 -> [::1]:8080 (uid 1003).
	tcp := strings.Join([]string{
		procNetHeader,
		procNetRow(procNetAddr(loopback4, 8080), procNetAddr(loopback4, 40000), 1000),
		procNetRow(procNetAddr(loopback4, 40000), procNetAddr(loopback4, 8080), 1001),
	}, "\n")
	tcp6 := strings.Join([]string{
		procNetHeader,
		procNetRow(procNetAddr(mapped, 40002), procNetAddr(mapped, 8080), 1002),
		procNetRow(procNetAddr(loopback6, 8080), procNetAddr(loopback6, 40003), 1000),
		procNetRow(procNetAddr(loopback6, 40003), procNetAddr(loopback6, 8080), 1003),
	}, "\n")
	tables := func() []io.Reader { return []io.Reader{strings.NewReader(tcp), strings.NewReader(tcp6)} }

	for _, tc := range []struct {
		remote, local string
		uid           int
		known         bool
	}{
		{"127.0.0.1:40000", "127.0.0.1:8080", 1001, true},
		// The server reports an IPv6 socket connected to ::ffff:127.0.0.1 as 127.0.0.1.
		{"127.0.0.1:40002", "127.0.0.1:8080", 1002, true},
		{"[::1]:40003", "[::1]:8080", 1003, true},
		{"127.0.0.1:40001", "127.0.0.1:8080", 0, false},
		{"127.0.0.1:40003", "127.0.0.1:8080", 0, false},
	} {
		// When the owner of the client is looked up.
		uid, known := peerUIDFromTables(tables(), tc.remote, tc.local)

		// Then it is the client socket's owner, not the listener's.
		if uid != tc.uid || known != tc.known {
			t.Errorf("%s -> %s: uid = %d, %v; want %d, %v", tc.remote, tc.local, uid, known, tc.uid, tc.known)
		}
	}
}

func TestProcNetAddrIsReadsOnlyTheHostByteOrder(t *testing.T) {
	// 127.0.0.1 and 1.0.0.127 are the same bytes in opposite orders: exactly one of the
	// two spellings is this host's.
	loopback := net.IPv4(127, 0, 0, 1)
	if procNetAddrIs("0100007F:1F90", loopback, 8080) == procNetAddrIs("7F000001:1F90", loopback, 8080) {
		t.Error("both byte orders matched, or neither did")
	}
	if !procNetAddrIs(procNetAddr(loopback, 8080), loopback, 8080) {
		t.Error("the host's spelling did not match")
	}
}

// dialLoopback opens a connection to the listener at ip:port from a socket of family.
func dialLoopback(t *testing.T, family int, sa syscall.Sockaddr) net.Conn {
	t.Helper()

	fd, err := syscall.Socket(family, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Skipf("cannot open a socket of family %d here: %v", family, err)
	}
	if err := syscall.Connect(fd, sa); err != nil {
		_ = syscall.Close(fd)
		t.Skipf("cannot connect from socket family %d here: %v", family, err)
	}
	f := os.NewFile(uintptr(fd), "client")
	defer f.Close()
	conn, err := net.FileConn(f)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestLoopbackPeerUIDIsTheCurrentUserForOwnConnections(t *testing.T) {
	for _, tc := range []struct {
		name     string
		listen   string
		family   int
		sockaddr func(port int) syscall.Sockaddr
	}{
		{"IPv4 socket to 127.0.0.1", "127.0.0.1", syscall.AF_INET, func(port int) syscall.Sockaddr {
			return &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}
		}},
		{"IPv6 socket to ::ffff:127.0.0.1", "127.0.0.1", syscall.AF_INET6, func(port int) syscall.Sockaddr {
			return &syscall.SockaddrInet6{Port: port, Addr: [16]byte{10: 0xff, 11: 0xff, 12: 127, 15: 1}}
		}},
		{"IPv6 socket to ::1", "::1", syscall.AF_INET6, func(port int) syscall.Sockaddr {
			return &syscall.SockaddrInet6{Port: port, Addr: [16]byte{15: 1}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.listen == "::1" && !ipv6LoopbackAvailable() {
				t.Skip("this host has no IPv6 loopback")
			}
			// Given a loopback connection this process opened.
			listener, err := net.Listen("tcp", net.JoinHostPort(tc.listen, "0"))
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			client := dialLoopback(t, tc.family, tc.sockaddr(listener.Addr().(*net.TCPAddr).Port))
			defer client.Close()
			server, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()

			// When the owner of its client socket is looked up.
			uid, known := loopbackPeerUID(server.RemoteAddr().String(), server.LocalAddr().String())

			// Then it is found, and it is this process's user.
			if !known || uid != os.Getuid() {
				t.Fatalf("uid = %d, %v; want %d, true (server sees %s -> %s)", uid, known, os.Getuid(), server.RemoteAddr(), server.LocalAddr())
			}
		})
	}
}

/*
withProcNet replaces the socket tables the lookup reads: each table is the real one passed
through rewrite, or cannot be opened when rewrite is nil.
*/
func withProcNet(t *testing.T, rewrite func(table string) string) {
	t.Helper()

	previous := openProcNet
	openProcNet = func(path string) (io.ReadCloser, error) {
		if rewrite == nil {
			return nil, os.ErrPermission
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(strings.NewReader(rewrite(string(content)))), nil
	}
	t.Cleanup(func() { openProcNet = previous })
}

// ownedBy rewrites every socket row of a table to belong to uid.
func ownedBy(uid int) func(string) string {
	return func(table string) string {
		lines := strings.Split(table, "\n")
		for i, line := range lines {
			fields := strings.Fields(line)
			if i == 0 || len(fields) < 8 {
				continue
			}
			fields[7] = fmt.Sprint(uid)
			lines[i] = strings.Join(fields, " ")
		}
		return strings.Join(lines, "\n")
	}
}

func TestCallbackServerRefusesAKnownOtherUserOnTheRealLookup(t *testing.T) {
	// Given the socket tables list every client socket as another user's.
	withProcNet(t, ownedBy(otherUID()))
	server, outcome := startLogin(t)
	other := newBrowser(t, "127.0.0.1")

	// When such a client loads the start URL and sends a callback.
	start := get(t, other, server.StartURL())
	status := callback(t, other, server, valid("other-account-code"))

	// Then both are refused, and the login keeps waiting.
	if start.StatusCode != http.StatusForbidden || status != http.StatusForbidden {
		t.Errorf("start = %d, callback = %d; want %d for both", start.StatusCode, status, http.StatusForbidden)
	}
	assertStillWaiting(t, outcome)
}

func TestCallbackServerAcceptsAnOwnerTheTablesDoNotList(t *testing.T) {
	for name, rewrite := range map[string]func(string) string{
		// WSL 2 mirrored networking: the client has no Linux socket.
		"not listed": func(table string) string { return strings.SplitN(table, "\n", 2)[0] + "\n" },
		// Some sandboxes and Android: the tables cannot be read.
		"unreadable": nil,
	} {
		t.Run(name, func(t *testing.T) {
			// Given the socket tables do not tell who owns the client socket.
			withProcNet(t, rewrite)
			server, outcome := startLogin(t)

			// When the browser starts and completes the login, then the cookie binding
			// alone applies.
			browser := startedBrowser(t, server, "127.0.0.1")
			if status := callback(t, browser, server, valid("the-code")); status != http.StatusOK {
				t.Errorf("callback = %d, want %d", status, http.StatusOK)
			}
			assertCode(t, outcome, "the-code")
		})
	}
}
