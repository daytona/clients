// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
)

// loopbackPeerUID returns the user that owns the client socket of a
// connection from remoteAddr to the loopback listener on port, read from
// /proc/net/tcp; known is false when it cannot be told.
func loopbackPeerUID(remoteAddr string, port int) (uid int, known bool) {
	f, err := os.Open("/proc/net/tcp")
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	return peerUIDFromTable(f, remoteAddr, port)
}

// peerUIDFromTable finds, in a /proc/net/tcp table, the socket whose local
// address is remoteAddr and whose remote address is 127.0.0.1:port.
func peerUIDFromTable(table io.Reader, remoteAddr string, port int) (int, bool) {
	host, peerPort, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return 0, false
	}
	ip := net.ParseIP(host).To4()
	p, err := strconv.ParseUint(peerPort, 10, 16)
	if ip == nil || err != nil {
		return 0, false
	}
	loopback := net.IPv4(127, 0, 0, 1).To4()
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
	return 0, false
}

// procNetAddrIs reports whether field, an address of /proc/net/tcp, is ip
// and port. The kernel prints the address as a native-order 32-bit hex
// number, so both byte orders are accepted; the port is big-endian hex.
func procNetAddrIs(field string, ip net.IP, port uint16) bool {
	little := fmt.Sprintf("%02X%02X%02X%02X:%04X", ip[3], ip[2], ip[1], ip[0], port)
	big := fmt.Sprintf("%02X%02X%02X%02X:%04X", ip[0], ip[1], ip[2], ip[3], port)
	return strings.EqualFold(field, little) || strings.EqualFold(field, big)
}
