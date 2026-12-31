// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// procNetTables are the socket tables a loopback client can appear in. An IPv6 socket
// connected to ::ffff:127.0.0.1 is listed only in tcp6, although the server reports its
// address as 127.0.0.1.
var procNetTables = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// openProcNet opens a socket table; tests replace it.
var openProcNet = func(path string) (io.ReadCloser, error) { return os.Open(path) }

/*
peerTables returns the socket tables the owner lookup reads for this login. It runs when the
login starts, before its port is open, so no other user can influence the answer. A table
that does not exist or that this user may not read is left out; with none left, the lookup
is not available on this host and the cookie binding alone applies. A table that fails for
any other reason is kept, so that its reads fail, and refuse, at request time.
*/
func peerTables() []string {
	var tables []string
	for _, path := range procNetTables {
		f, err := openProcNet(path)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			continue
		}
		if err == nil {
			_ = f.Close()
		}
		tables = append(tables, path)
	}
	return tables
}

/*
loopbackPeerUID returns the user that owns the client socket of a connection from remoteAddr
to the listener at localAddr, read from tables. listed is false when the tables were read
and do not list it. err is set when a table could not be read: another user can cause that
(by exhausting this process's file descriptors), so it never means "not listed".
*/
func loopbackPeerUID(tables []string, remoteAddr, localAddr string) (uid int, listed bool, err error) {
	readers := make([]io.Reader, 0, len(tables))
	for _, path := range tables {
		f, err := openProcNet(path)
		if err != nil {
			return 0, false, err
		}
		defer f.Close()
		readers = append(readers, f)
	}

	return peerUIDFromTables(readers, remoteAddr, localAddr)
}

// peerUIDFromTables finds, in /proc/net/tcp or tcp6 tables, the socket whose local address
// is remoteAddr and whose remote address is localAddr. IPv4 addresses also match their
// IPv4-mapped form (::ffff:a.b.c.d) in tcp6.
func peerUIDFromTables(tables []io.Reader, remoteAddr, localAddr string) (int, bool, error) {
	clientIP, clientPort, ok := splitAddr(remoteAddr)
	if !ok {
		return 0, false, fmt.Errorf("unexpected client address %q", remoteAddr)
	}
	serverIP, serverPort, ok := splitAddr(localAddr)
	if !ok {
		return 0, false, fmt.Errorf("unexpected server address %q", localAddr)
	}

	// Every table is read to its end before a match counts: on a read error the scanner still
	// returns the partial last line, whose owner field may be cut short.
	uid, listed := 0, false
	for _, table := range tables {
		scanner := bufio.NewScanner(table)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			// sl local_address rem_address st tx_queue:rx_queue tr:tm->when retrnsmt uid ...
			if listed || len(fields) < 8 || !procNetAddrIs(fields[1], clientIP, clientPort) || !procNetAddrIs(fields[2], serverIP, serverPort) {
				continue
			}
			owner, err := strconv.Atoi(fields[7])
			if err != nil {
				return 0, false, fmt.Errorf("unexpected socket owner %q", fields[7])
			}
			uid, listed = owner, true
		}
		if err := scanner.Err(); err != nil {
			return 0, false, err
		}
	}
	return uid, listed, nil
}

func splitAddr(addr string) (net.IP, uint16, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, 0, false
	}
	ip := net.ParseIP(host)
	p, err := strconv.ParseUint(port, 10, 16)
	if ip == nil || err != nil {
		return nil, 0, false
	}
	return ip, uint16(p), true
}

/*
procNetAddrIs reports whether field, an address of /proc/net/tcp or tcp6, is ip and port.
The kernel prints the address as 32-bit words in the host's byte order, and the port in
big-endian hex. net.IP.Equal treats an IPv4 address and its IPv4-mapped IPv6 form as equal.
*/
func procNetAddrIs(field string, ip net.IP, port uint16) bool {
	addr, portHex, ok := strings.Cut(field, ":")
	if !ok {
		return false
	}
	got, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil || uint16(got) != port {
		return false
	}
	words, err := hex.DecodeString(addr)
	if err != nil || (len(words) != net.IPv4len && len(words) != net.IPv6len) {
		return false
	}
	raw := make(net.IP, len(words))
	for i := 0; i < len(words); i += 4 {
		binary.NativeEndian.PutUint32(raw[i:], binary.BigEndian.Uint32(words[i:]))
	}
	return raw.Equal(ip)
}

// tcpState returns the kernel's TCP state of conn's socket (tcpEstablished, ...).
func tcpState(conn net.Conn) (uint8, bool) {
	if limited, ok := conn.(*limitConn); ok {
		conn = limited.Conn
	}
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return 0, false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return 0, false
	}
	var info *unix.TCPInfo
	var infoErr error
	if err := raw.Control(func(fd uintptr) {
		info, infoErr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
	}); err != nil || infoErr != nil {
		return 0, false
	}
	return info.State, true
}
