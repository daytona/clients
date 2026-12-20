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

// peerLookupSupported reports whether socket owners can be looked up here:
// Linux lists them in /proc/net, unless no table is readable (no /proc in a
// container or chroot).
var peerLookupSupported = func() bool {
	for _, path := range procNetTables {
		if f, err := os.Open(path); err == nil {
			_ = f.Close()
			return true
		}
	}
	return false
}

// procNetTables are the socket tables a loopback client can appear in: an
// IPv6 socket connected to ::ffff:127.0.0.1 is listed only in tcp6.
var procNetTables = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// loopbackPeerUID returns the user that owns the client socket of a
// connection from remoteAddr to the loopback listener on port; known is
// false when no table lists it.
func loopbackPeerUID(remoteAddr string, port int) (uid int, known bool) {
	tables := make([]io.Reader, 0, len(procNetTables))
	for _, path := range procNetTables {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		defer func() { _ = f.Close() }()
		tables = append(tables, f)
	}
	return peerUIDFromTables(tables, remoteAddr, port)
}

// peerUIDFromTables finds, in /proc/net/tcp or tcp6 tables, the socket whose
// local address is remoteAddr and whose remote address is 127.0.0.1:port
// (in tcp6, the IPv4-mapped ::ffff:127.0.0.1).
func peerUIDFromTables(tables []io.Reader, remoteAddr string, port int) (int, bool) {
	host, peerPort, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return 0, false
	}
	ip := net.ParseIP(host)
	p, err := strconv.ParseUint(peerPort, 10, 16)
	if ip == nil || err != nil {
		return 0, false
	}
	loopback := net.IPv4(127, 0, 0, 1)
	for _, table := range tables {
		scanner := bufio.NewScanner(table)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			// sl local_address rem_address st tx_queue:rx_queue tr:tm->when retrnsmt uid ...
			if len(fields) < 8 || !procNetAddrIs(fields[1], ip, uint16(p)) || !procNetAddrIs(fields[2], loopback, uint16(port)) {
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

// procNetAddrIs reports whether field, an address of /proc/net/tcp or tcp6,
// is ip and port. The kernel prints the address as 32-bit words in the
// host's byte order, and the port in big-endian hex.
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
