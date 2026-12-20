// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
)

// procNetTables are the socket tables a loopback client can appear in. An IPv6 socket
// connected to ::ffff:127.0.0.1 is listed only in tcp6, although the server reports its
// address as 127.0.0.1.
var procNetTables = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// openProcNet opens a socket table; tests replace it.
var openProcNet = func(path string) (io.ReadCloser, error) { return os.Open(path) }

// loopbackPeerUID returns the user that owns the client socket of a connection from
// remoteAddr to the listener at localAddr; known is false when no table lists it.
func loopbackPeerUID(remoteAddr, localAddr string) (uid int, known bool) {
	tables := make([]io.Reader, 0, len(procNetTables))
	for _, path := range procNetTables {
		f, err := openProcNet(path)
		if err != nil {
			continue
		}
		defer f.Close()
		tables = append(tables, f)
	}

	return peerUIDFromTables(tables, remoteAddr, localAddr)
}

// peerUIDFromTables finds, in /proc/net/tcp or tcp6 tables, the socket whose local address
// is remoteAddr and whose remote address is localAddr. IPv4 addresses also match their
// IPv4-mapped form (::ffff:a.b.c.d) in tcp6.
func peerUIDFromTables(tables []io.Reader, remoteAddr, localAddr string) (int, bool) {
	clientIP, clientPort, ok := splitAddr(remoteAddr)
	if !ok {
		return 0, false
	}
	serverIP, serverPort, ok := splitAddr(localAddr)
	if !ok {
		return 0, false
	}

	for _, table := range tables {
		scanner := bufio.NewScanner(table)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			// sl local_address rem_address st tx_queue:rx_queue tr:tm->when retrnsmt uid ...
			if len(fields) < 8 || !procNetAddrIs(fields[1], clientIP, clientPort) || !procNetAddrIs(fields[2], serverIP, serverPort) {
				continue
			}
			uid, err := strconv.Atoi(fields[7])
			if err != nil {
				return 0, false
			}
			return uid, true
		}
	}
	return 0, false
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
