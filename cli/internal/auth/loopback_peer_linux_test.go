// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPeerUIDFromTablesFindsTheClientSocket(t *testing.T) {
	// Given /proc/net/tcp with the listener, the connection's server side and
	// its client side (127.0.0.1:40000 -> 127.0.0.1:8080) owned by uid 1001,
	// and /proc/net/tcp6 with an IPv6 client (::ffff:127.0.0.1:40002) owned
	// by uid 1002.
	tcp := strings.Join([]string{
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode",
		"   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1 1 0 100 0 0 10 0",
		"   1: 0100007F:1F90 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 2 1 0 20 4 30 10 -1",
		"   2: 0100007F:9C40 0100007F:1F90 01 00000000:00000000 00:00000000 00000000  1001        0 3 1 0 20 4 30 10 -1",
	}, "\n")
	tcp6 := strings.Join([]string{
		"  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode",
		"   0: 0000000000000000FFFF00000100007F:9C42 0000000000000000FFFF00000100007F:1F90 01 00000000:00000000 00:00000000 00000000  1002        0 4 1 0 20 4 30 10 -1",
	}, "\n")
	tables := func() []io.Reader { return []io.Reader{strings.NewReader(tcp), strings.NewReader(tcp6)} }

	// When the owners of the clients are looked up.
	uid4, known4, err4 := peerUIDFromTables(tables(), "127.0.0.1:40000", 8080)
	uid6, known6, err6 := peerUIDFromTables(tables(), "127.0.0.1:40002", 8080)
	_, unknown, errUnknown := peerUIDFromTables(tables(), "127.0.0.1:40001", 8080)

	// Then each is its client socket's owner, not the listener's.
	require.NoError(t, errors.Join(err4, err6, errUnknown))
	require.True(t, known4)
	require.Equal(t, 1001, uid4)
	require.True(t, known6)
	require.Equal(t, 1002, uid6)
	require.False(t, unknown)
}

func TestProcNetAddrIsReadsOnlyTheHostByteOrder(t *testing.T) {
	// 127.0.0.1 and 1.0.0.127 are the same bytes in opposite orders: exactly
	// one of the two spellings is this host's.
	loopback := net.IPv4(127, 0, 0, 1)
	require.NotEqual(t, procNetAddrIs("0100007F:1F90", loopback, 8080), procNetAddrIs("7F000001:1F90", loopback, 8080))
}

// dialLoopback opens a loopback connection to ln from a socket of family.
func dialLoopback(t *testing.T, ln net.Listener, family int) net.Conn {
	t.Helper()
	port := ln.Addr().(*net.TCPAddr).Port
	fd, err := syscall.Socket(family, syscall.SOCK_STREAM, 0)
	if family == syscall.AF_INET6 && errors.Is(err, syscall.EAFNOSUPPORT) {
		t.Skip("this host has no IPv6 sockets")
	}
	require.NoError(t, err)
	var sa syscall.Sockaddr = &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}
	if family == syscall.AF_INET6 {
		sa = &syscall.SockaddrInet6{Port: port, Addr: [16]byte{10: 0xff, 11: 0xff, 12: 127, 15: 1}}
	}
	if err := syscall.Connect(fd, sa); err != nil {
		_ = syscall.Close(fd)
		t.Skipf("cannot connect from this socket family here: %v", err)
	}
	f := os.NewFile(uintptr(fd), "client")
	defer func() { _ = f.Close() }()
	conn, err := net.FileConn(f)
	require.NoError(t, err)
	return conn
}

func TestLoopbackPeerUIDIsTheCurrentUserForOwnConnections(t *testing.T) {
	for _, tc := range []struct {
		name   string
		family int
	}{{"IPv4 socket", syscall.AF_INET}, {"IPv6 socket to ::ffff:127.0.0.1", syscall.AF_INET6}} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a loopback connection this process opened.
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer func() { _ = ln.Close() }()
			client := dialLoopback(t, ln, tc.family)
			defer func() { _ = client.Close() }()
			server, err := ln.Accept()
			require.NoError(t, err)
			defer func() { _ = server.Close() }()

			// When the owner of its client socket is looked up.
			uid, status := platformPeerOwner()(server.RemoteAddr().String(), ln.Addr().(*net.TCPAddr).Port)

			// Then it is found, and it is this process's user.
			require.Equal(t, peerListed, status)
			require.Equal(t, os.Getuid(), uid)
		})
	}
}

// fakeProcNet points the socket-owner lookup at a tcp and a tcp6 table,
// header only, and returns the tcp table's path.
func fakeProcNet(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "tcp"), filepath.Join(dir, "tcp6")}
	for _, path := range paths {
		require.NoError(t, os.WriteFile(path, []byte(procNetHeader+"\n"), 0o600))
	}
	prev := procNetTables
	procNetTables = paths
	t.Cleanup(func() { procNetTables = prev })
	return paths[0]
}

// failProcTableOpens makes table opens fail with err once the first
// succeeding opens have been made.
func failProcTableOpens(t *testing.T, succeeding int, err error) {
	t.Helper()
	prev := openProcTable
	var calls atomic.Int32
	openProcTable = func(path string) (io.ReadCloser, error) {
		if int(calls.Add(1)) > succeeding {
			return nil, &fs.PathError{Op: "open", Path: path, Err: err}
		}
		return prev(path)
	}
	t.Cleanup(func() { openProcTable = prev })
}

// procNetRow is a /proc/net/tcp row for a client 127.0.0.1:local connected
// to 127.0.0.1:remote, owned by uid, in this host's byte order.
func procNetRow(local, remote, uid int) string {
	var addr [4]byte
	binary.NativeEndian.PutUint32(addr[:], binary.BigEndian.Uint32([]byte{127, 0, 0, 1}))
	a := strings.ToUpper(hex.EncodeToString(addr[:]))
	return fmt.Sprintf("   0: %s:%04X %s:%04X 01 00000000:00000000 00:00000000 00000000 %5d        0 1 1 0 20 4 30 10 -1", a, local, a, remote, uid)
}

const procNetHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode"

// browserFromPort is a browser whose connections come from 127.0.0.1:port.
func browserFromPort(t *testing.T, port int) *http.Client {
	t.Helper()
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}}
	transport := &http.Transport{DialContext: dialer.DialContext, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	browser := newBrowser(t)
	browser.Transport = transport
	return browser
}

// freePort is a loopback port nothing listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

func TestLoopbackRefusesOnlyAListedOwnerOfAnotherUser(t *testing.T) {
	for _, tc := range []struct {
		name   string
		listed bool
		want   int
	}{
		// Every table read, none lists the socket (a relay from outside
		// them): the cookie binding alone applies.
		{"owner not listed", false, http.StatusFound},
		// Listed as another, non-root user: refused.
		{"owner listed as another user", true, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a browser connecting from a known port, and socket
			// tables that list its socket, or not.
			tcp := fakeProcNet(t)
			lb, err := ListenLoopback("expected")
			require.NoError(t, err)
			defer lb.Close()
			port := freePort(t)
			if tc.listed {
				require.NoError(t, os.WriteFile(tcp, []byte(procNetHeader+"\n"+procNetRow(port, lb.port(), otherUID())+"\n"), 0o600))
			}

			// When it loads the start URL.
			resp, err := browserFromPort(t, port).Get(lb.StartURL(fixtureAuthorizeURL))
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			// Then only the listed other user is refused.
			require.Equal(t, tc.want, resp.StatusCode)
		})
	}
}

func TestLoopbackRefusesARequestWhenTheTablesCannotBeRead(t *testing.T) {
	for _, err := range []error{syscall.EMFILE, syscall.ENOENT, syscall.EACCES} {
		t.Run(err.Error(), func(t *testing.T) {
			// Given tables that were readable when the login started and
			// cannot be opened when a request arrives (for example the
			// process ran out of file descriptors).
			fakeProcNet(t)
			failProcTableOpens(t, len(procNetTables), err)
			lb, err := ListenLoopback("expected")
			require.NoError(t, err)
			defer lb.Close()

			// When a browser loads the start URL, then it is refused, not
			// accepted unchecked.
			require.Equal(t, http.StatusServiceUnavailable, startStatus(t, lb))
		})
	}
}

func TestLoopbackUsesTheCookieAloneWhenNoTableIsReadableAtStart(t *testing.T) {
	for _, err := range []error{syscall.ENOENT, syscall.EACCES} {
		t.Run(err.Error(), func(t *testing.T) {
			// Given no table can be read when the login starts (no /proc,
			// a restricted sandbox).
			fakeProcNet(t)
			failProcTableOpens(t, 0, err)
			lb, err := ListenLoopback("expected")
			require.NoError(t, err)
			defer lb.Close()

			// Then requests are accepted, and the cookie binding applies.
			require.Equal(t, http.StatusFound, startStatus(t, lb))
		})
	}
}

func TestLoopbackKeepsATableThatFailedOtherwiseAtStart(t *testing.T) {
	// Given the tables fail with another error when the login starts.
	fakeProcNet(t)
	failProcTableOpens(t, 0, syscall.EMFILE)
	lb, err := ListenLoopback("expected")
	require.NoError(t, err)
	defer lb.Close()

	// Then the lookup is not switched off: requests are refused.
	require.Equal(t, http.StatusServiceUnavailable, startStatus(t, lb))
}

// failingReader fails every read with err.
type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }
func (failingReader) Close() error               { return nil }

func TestLoopbackLeavesOutATableWhoseReadIsRefusedAtStart(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		// Refused for lack of permission: left out, the cookie alone applies.
		{syscall.EACCES, http.StatusFound},
		// Any other read error: kept, so requests are refused unchecked.
		{syscall.EIO, http.StatusServiceUnavailable},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			// Given tables that open but cannot be read.
			fakeProcNet(t)
			prev := openProcTable
			openProcTable = func(string) (io.ReadCloser, error) { return failingReader{err: tc.err}, nil }
			t.Cleanup(func() { openProcTable = prev })
			lb, err := ListenLoopback("expected")
			require.NoError(t, err)
			defer lb.Close()

			// When a browser loads the start URL.
			require.Equal(t, tc.want, startStatus(t, lb))
		})
	}
}

// failAtEnd returns r's content, then fails with EIO instead of io.EOF.
type failAtEnd struct{ r io.Reader }

func (f failAtEnd) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if errors.Is(err, io.EOF) {
		return n, syscall.EIO
	}
	return n, err
}

func TestPeerUIDFromTablesFailsWhenAReadFailsAfterTheMatchingRow(t *testing.T) {
	row := procNetRow(40000, 8080, 10001)
	for name, tables := range map[string][]string{
		// The read fails partway through the owner field: "10001" is cut to "1000".
		"cut in the matching row": {procNetHeader + "\n" + row[:strings.Index(row, "10001")+4]},
		"after the matching row":  {procNetHeader + "\n" + row + "\n"},
		"in a later table":        {procNetHeader + "\n" + row + "\n", procNetHeader + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given socket tables whose last read fails with EIO.
			readers := make([]io.Reader, len(tables))
			for i, table := range tables {
				readers[i] = strings.NewReader(table)
			}
			readers[len(readers)-1] = failAtEnd{readers[len(readers)-1]}

			// When the client's owner is looked up.
			uid, listed, err := peerUIDFromTables(readers, "127.0.0.1:40000", 8080)

			// Then the lookup fails instead of reporting an owner.
			require.ErrorIs(t, err, syscall.EIO, "lookup = %d, %v", uid, listed)
		})
	}
}
