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

/*
loopbackPeerUID returns the user that owns the client socket of a connection from
remoteAddr to the listener at localAddr, read from /proc/net/tcp or /proc/net/tcp6; known
is false when it cannot be told.
*/
func loopbackPeerUID(remoteAddr, localAddr string) (uid int, known bool) {
	table := "/proc/net/tcp"
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil && net.ParseIP(host).To4() == nil {
		table = "/proc/net/tcp6"
	}

	f, err := os.Open(table)
	if err != nil {
		return 0, false
	}
	defer f.Close()

	return peerUIDFromTable(f, remoteAddr, localAddr)
}

// peerUIDFromTable finds, in a /proc/net/tcp or /proc/net/tcp6 table, the socket whose
// local address is remoteAddr and whose remote address is localAddr.
func peerUIDFromTable(table io.Reader, remoteAddr, localAddr string) (int, bool) {
	clientIP, clientPort, ok := splitAddr(remoteAddr)
	if !ok {
		return 0, false
	}
	serverIP, serverPort, ok := splitAddr(localAddr)
	if !ok || len(clientIP) != len(serverIP) {
		return 0, false
	}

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
	return 0, false
}

// splitAddr parses host:port into the IP as /proc/net lists it (4 bytes for IPv4, 16 for
// IPv6) and the port.
func splitAddr(addr string) (net.IP, uint16, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, 0, false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil, 0, false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, 0, false
	}
	return ip, uint16(p), true
}

/*
procNetAddrIs reports whether field, an address of /proc/net/tcp or /proc/net/tcp6, is ip
and port. The kernel prints the address as 32-bit words in native byte order, so both byte
orders are accepted; the port is big-endian hex.
*/
func procNetAddrIs(field string, ip net.IP, port uint16) bool {
	var little, big strings.Builder
	for word := 0; word+4 <= len(ip); word += 4 {
		fmt.Fprintf(&little, "%02X%02X%02X%02X", ip[word+3], ip[word+2], ip[word+1], ip[word])
		fmt.Fprintf(&big, "%02X%02X%02X%02X", ip[word], ip[word+1], ip[word+2], ip[word+3])
	}
	suffix := fmt.Sprintf(":%04X", port)
	return strings.EqualFold(field, little.String()+suffix) || strings.EqualFold(field, big.String()+suffix)
}
