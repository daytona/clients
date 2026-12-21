// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const procNetHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode"

// procNetAddr spells ip:port as this host's kernel does in /proc/net/tcp and tcp6: 32-bit
// words in the host's byte order, and the port in big-endian hex.
// A 4-byte IP is spelled as in tcp, a 16-byte one (also IPv4-mapped) as in tcp6.
func procNetAddr(ip net.IP, port uint16) string {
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
		uid, known, err := peerUIDFromTables(tables(), tc.remote, tc.local)
		if err != nil {
			t.Fatalf("%s -> %s: %v", tc.remote, tc.local, err)
		}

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
	if !procNetAddrIs(procNetAddr(loopback.To4(), 8080), loopback, 8080) {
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
		table    string
		sockaddr func(port int) syscall.Sockaddr
	}{
		{"IPv4 socket to 127.0.0.1", "127.0.0.1", syscall.AF_INET, "/proc/net/tcp", func(port int) syscall.Sockaddr {
			return &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}
		}},
		{"IPv6 socket to ::ffff:127.0.0.1", "127.0.0.1", syscall.AF_INET6, "/proc/net/tcp6", func(port int) syscall.Sockaddr {
			return &syscall.SockaddrInet6{Port: port, Addr: [16]byte{10: 0xff, 11: 0xff, 12: 127, 15: 1}}
		}},
		{"IPv6 socket to ::1", "::1", syscall.AF_INET6, "/proc/net/tcp6", func(port int) syscall.Sockaddr {
			return &syscall.SockaddrInet6{Port: port, Addr: [16]byte{15: 1}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.listen == "::1" && !ipv6LoopbackAvailable() {
				t.Skip("this host has no IPv6 loopback")
			}
			// The tables the login would read on this host.
			tables := peerTables()
			if !slices.Contains(tables, tc.table) {
				t.Skipf("%s cannot be read here", tc.table)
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
			uid, known, err := loopbackPeerUID(tables, server.RemoteAddr().String(), server.LocalAddr().String())

			// Then it is found, and it is this process's user.
			if err != nil || !known || uid != os.Getuid() {
				t.Fatalf("uid = %d, %v, %v; want %d, true (server sees %s -> %s)", uid, known, err, os.Getuid(), server.RemoteAddr(), server.LocalAddr())
			}
		})
	}
}

// procNetOpener opens a socket table; tests switch between them while a login runs.
type procNetOpener func(path string) (io.ReadCloser, error)

// withProcNet makes the lookup open its socket tables with the opener the returned function
// was last given.
func withProcNet(t *testing.T, opener procNetOpener) func(procNetOpener) {
	t.Helper()

	var current atomic.Value
	current.Store(opener)
	previous := openProcNet
	openProcNet = func(path string) (io.ReadCloser, error) { return current.Load().(procNetOpener)(path) }
	t.Cleanup(func() { openProcNet = previous })
	return func(next procNetOpener) { current.Store(next) }
}

// rewritten opens the real table passed through rewrite.
func rewritten(rewrite func(table string) string) procNetOpener {
	return func(path string) (io.ReadCloser, error) {
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(strings.NewReader(rewrite(string(content)))), nil
	}
}

func unchanged(table string) string { return table }

// notListing keeps only a table's header line.
func notListing(table string) string { return strings.SplitN(table, "\n", 2)[0] + "\n" }

// failing fails to open every table with err.
func failing(err error) procNetOpener {
	return func(string) (io.ReadCloser, error) { return nil, err }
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

func TestPeerTablesLeavesOutOnlyMissingOrForbiddenTables(t *testing.T) {
	for _, tc := range []struct {
		name   string
		errs   map[string]error
		tables []string
	}{
		{"both readable", nil, procNetTables},
		{"no tcp6", map[string]error{"/proc/net/tcp6": fs.ErrNotExist}, procNetTables[:1]},
		{"no /proc", map[string]error{"/proc/net/tcp": fs.ErrNotExist, "/proc/net/tcp6": fs.ErrNotExist}, nil},
		{"not permitted", map[string]error{"/proc/net/tcp": fs.ErrPermission, "/proc/net/tcp6": syscall.EACCES}, nil},
		// Any other failure is kept, so that the lookup fails, and refuses, per request.
		{"too many open files", map[string]error{"/proc/net/tcp": syscall.EMFILE, "/proc/net/tcp6": syscall.EMFILE}, procNetTables},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withProcNet(t, func(path string) (io.ReadCloser, error) {
				if err := tc.errs[path]; err != nil {
					return nil, err
				}
				return io.NopCloser(strings.NewReader(procNetHeader)), nil
			})

			if got := peerTables(); !slices.Equal(got, tc.tables) {
				t.Errorf("peerTables() = %v, want %v", got, tc.tables)
			}
		})
	}
}

// failingReader fails after its content.
type failingReader struct{ io.Reader }

func (r failingReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		return n, syscall.EIO
	}
	return n, err
}

func TestLoopbackPeerUIDReportsATableItCannotRead(t *testing.T) {
	// Given the tables cannot be opened, or a read fails partway.
	withProcNet(t, failing(syscall.EMFILE))
	_, _, openErr := loopbackPeerUID(procNetTables, "127.0.0.1:40000", "127.0.0.1:8080")
	_, _, readErr := peerUIDFromTables([]io.Reader{failingReader{strings.NewReader(procNetHeader + "\n")}}, "127.0.0.1:40000", "127.0.0.1:8080")

	// Then the lookup fails instead of reporting the client as not listed.
	if !errors.Is(openErr, syscall.EMFILE) || !errors.Is(readErr, syscall.EIO) {
		t.Errorf("errors = %v, %v; want EMFILE and EIO", openErr, readErr)
	}
}

func TestPeerUIDFromTablesFailsWhenAReadFailsAfterTheMatchingRow(t *testing.T) {
	loopback := net.IPv4(127, 0, 0, 1).To4()
	row := procNetRow(procNetAddr(loopback, 40000), procNetAddr(loopback, 8080), 10001)
	for name, tables := range map[string][]string{
		// The read fails partway through the owner field: "10001" is cut to "1000".
		"cut in the matching row": {procNetHeader + "\n" + row[:strings.Index(row, "10001")+4]},
		"after the matching row":  {procNetHeader + "\n" + row + "\n"},
		"in a later table":        {procNetHeader + "\n" + row + "\n", procNetHeader + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			readers := make([]io.Reader, len(tables))
			for i, table := range tables {
				readers[i] = strings.NewReader(table)
			}
			readers[len(readers)-1] = failingReader{readers[len(readers)-1]}

			uid, listed, err := peerUIDFromTables(readers, "127.0.0.1:40000", "127.0.0.1:8080")

			if !errors.Is(err, syscall.EIO) {
				t.Errorf("lookup = %d, %v, %v; want EIO", uid, listed, err)
			}
		})
	}
}

func TestCallbackServerRefusesAKnownOtherUserOnTheRealLookup(t *testing.T) {
	// Given the socket tables list every client socket as another user's.
	withProcNet(t, rewritten(ownedBy(otherUID())))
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

func TestCallbackServerAcceptsAClientTheTablesDoNotList(t *testing.T) {
	// Given the socket tables are readable but do not list the client socket, as with
	// WSL 2 mirrored networking.
	withProcNet(t, rewritten(notListing))
	server, outcome := startLogin(t)

	// When the browser starts and completes the login, then the cookie binding alone
	// applies.
	browser := startedBrowser(t, server, "127.0.0.1")
	if status := callback(t, browser, server, valid("the-code")); status != http.StatusOK {
		t.Errorf("callback = %d, want %d", status, http.StatusOK)
	}
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerRefusesARequestWhenATableCannotBeReadThen(t *testing.T) {
	// Given the tables were readable when the login started, and another process has
	// since exhausted this process's file descriptors.
	use := withProcNet(t, rewritten(ownedBy(otherUID())))
	server, outcome := startLogin(t)
	use(failing(syscall.EMFILE))
	other := newBrowser(t, "127.0.0.1")

	// When a client loads the start URL and sends a callback.
	start := get(t, other, server.StartURL())
	status := callback(t, other, server, valid("other-account-code"))

	// Then both are refused, the start URL is not used up, and once the tables can be read
	// again the user's browser completes the login.
	if start.StatusCode != http.StatusServiceUnavailable || status != http.StatusServiceUnavailable {
		t.Errorf("start = %d, callback = %d; want %d for both", start.StatusCode, status, http.StatusServiceUnavailable)
	}
	assertStillWaiting(t, outcome)
	use(rewritten(unchanged))
	browser := startedBrowser(t, server, "127.0.0.1")
	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}

func TestCallbackServerUsesTheCookieAloneWhenNoTableWasReadableAtTheStart(t *testing.T) {
	for _, startErr := range []error{fs.ErrNotExist, syscall.EACCES} {
		t.Run(startErr.Error(), func(t *testing.T) {
			// Given no socket table could be read when the login started.
			use := withProcNet(t, failing(startErr))
			server, outcome := startLogin(t)

			// When the tables later list the client as another user's, or fail to open.
			use(rewritten(ownedBy(otherUID())))
			browser := startedBrowser(t, server, "127.0.0.1")
			use(failing(syscall.EMFILE))

			// Then that decision stands for the login: the cookie binding alone applies.
			if status := callback(t, browser, server, valid("the-code")); status != http.StatusOK {
				t.Errorf("callback = %d, want %d", status, http.StatusOK)
			}
			assertCode(t, outcome, "the-code")
		})
	}
}

// acceptedPair returns a loopback connection's client and server sides.
func acceptedPair(t *testing.T) (*net.TCPConn, net.Conn) {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	return client.(*net.TCPConn), server
}

func eventuallyState(t *testing.T, conn net.Conn, want uint8) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		state, ok := tcpState(conn)
		if ok && state == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("state = %d, %v; want %d", state, ok, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTCPStateFollowsTheClient(t *testing.T) {
	// A connection is established until its client closes it (CLOSE_WAIT) or resets it
	// (CLOSE).
	client, server := acceptedPair(t)
	eventuallyState(t, &limitConn{Conn: server, release: func() {}}, tcpEstablished)
	_ = client.Close()
	eventuallyState(t, server, tcpCloseWait)

	client, server = acceptedPair(t)
	_ = client.SetLinger(0)
	_ = client.Close()
	eventuallyState(t, server, tcpClose)
}

// holdSlots opens n idle connections to host:port and waits until the server has accepted
// them; the returned function closes them.
func holdSlots(t *testing.T, host, port string, n int) func() {
	t.Helper()

	held := make([]net.Conn, 0, n)
	release := func() {
		for _, conn := range held {
			_ = conn.Close()
		}
		held = held[:0]
	}
	t.Cleanup(release)
	for range n {
		conn, err := net.Dial("tcp", net.JoinHostPort(host, port))
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	time.Sleep(200 * time.Millisecond)
	return release
}

func TestCallbackServerLimitsConnectionsAndIgnoresAnAbandonedQueuedStart(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			if host == "::1" && !ipv6LoopbackAvailable() {
				t.Skip("this host has no IPv6 loopback")
			}
			// Given every connection slot of the listener is held.
			server, outcome := startLogin(t)
			release := holdSlots(t, host, server.port, maxLoginConnections)

			// When the user's browser loads the start URL, it is not served; it gives up.
			impatient := newBrowser(t, host)
			impatient.Timeout = 300 * time.Millisecond
			if response, err := impatient.Get(server.StartURL()); err == nil {
				_ = response.Body.Close()
				t.Fatalf("the start URL was served (%d) while every slot was held", response.StatusCode)
			}

			// Then, once the slots free up, the abandoned request does not start the login:
			// the browser's next load is the first one, and it completes the login.
			release()
			time.Sleep(200 * time.Millisecond)
			browser := startedBrowser(t, server, host)
			callback(t, browser, server, valid("the-code"))
			assertCode(t, outcome, "the-code")
			if err := server.Conflict(); err != nil {
				t.Errorf("Conflict = %v", err)
			}
		})
	}
}

func TestCallbackServerIgnoresAStartThatIsResetBeforeItIsServed(t *testing.T) {
	// Given a client that sends the start request and resets the connection while it waits
	// in the accept queue.
	server, outcome := startLogin(t)
	release := holdSlots(t, "127.0.0.1", server.port, maxLoginConnections)
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", server.port))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost:%s\r\n\r\n", server.startPath, server.port); err != nil {
		t.Fatal(err)
	}
	_ = conn.(*net.TCPConn).SetLinger(0)
	_ = conn.Close()

	// When it is served after the slots free up.
	release()
	time.Sleep(200 * time.Millisecond)

	// Then the user's browser is still the first one and completes the login.
	browser := startedBrowser(t, server, "127.0.0.1")
	callback(t, browser, server, valid("the-code"))
	assertCode(t, outcome, "the-code")
}
