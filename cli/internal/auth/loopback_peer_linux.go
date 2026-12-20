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
)

// procNetTables are the socket tables a loopback client can appear in: an
// IPv6 socket connected to ::ffff:127.0.0.1 is listed only in tcp6.
var procNetTables = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// openProcTable opens one socket table; tests replace it.
var openProcTable = func(path string) (io.ReadCloser, error) { return os.Open(path) }

// platformPeerOwner decides, when the login starts, which socket tables this
// host has. Each table is opened and read in full: one that is missing, or
// whose open or read is refused for lack of permission (no /proc in a
// container, a restricted sandbox), is left out, and with none left the
// lookup is unsupported, as on platforms without one. A table that fails
// with any other error is kept. Every table kept must be readable for each
// request; a read that fails then refuses the request instead of skipping
// the check.
func platformPeerOwner() peerOwner {
	var tables []string
	for _, path := range procNetTables {
		err := probeProcTable(path)
		if err != nil && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission)) {
			continue
		}
		tables = append(tables, path)
	}
	if len(tables) == 0 {
		return func(string, int) (int, peerStatus) { return 0, peerUnsupported }
	}
	return func(remoteAddr string, port int) (int, peerStatus) {
		return readPeerOwner(tables, remoteAddr, port)
	}
}

// probeProcTable opens and reads one table to its end.
func probeProcTable(path string) error {
	f, err := openProcTable(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.Copy(io.Discard, f)
	return err
}

// readPeerOwner reads every table and looks up the client socket of a
// connection from remoteAddr to the loopback listener on port.
func readPeerOwner(tables []string, remoteAddr string, port int) (int, peerStatus) {
	readers := make([]io.Reader, 0, len(tables))
	for _, path := range tables {
		f, err := openProcTable(path)
		if err != nil {
			return 0, peerUnreadable
		}
		defer func() { _ = f.Close() }()
		readers = append(readers, f)
	}
	uid, found, err := peerUIDFromTables(readers, remoteAddr, port)
	switch {
	case err != nil:
		return 0, peerUnreadable
	case found:
		return uid, peerListed
	default:
		return 0, peerNotListed
	}
}

// peerUIDFromTables finds, in /proc/net/tcp or tcp6 tables, the socket whose
// local address is remoteAddr and whose remote address is 127.0.0.1:port
// (in tcp6, the IPv4-mapped ::ffff:127.0.0.1). An error means a table could
// not be read in full, or the address cannot be looked up.
func peerUIDFromTables(tables []io.Reader, remoteAddr string, port int) (int, bool, error) {
	host, peerPort, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return 0, false, err
	}
	ip := net.ParseIP(host)
	p, err := strconv.ParseUint(peerPort, 10, 16)
	if err != nil {
		return 0, false, err
	}
	if ip == nil {
		return 0, false, fmt.Errorf("unexpected client address %q", host)
	}
	loopback := net.IPv4(127, 0, 0, 1)
	// Every table is read to its end before a match counts: on a read error
	// the scanner still returns the partial last line, whose owner field may
	// be cut short.
	uid, listed := 0, false
	for _, table := range tables {
		scanner := bufio.NewScanner(table)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			// sl local_address rem_address st tx_queue:rx_queue tr:tm->when retrnsmt uid ...
			if listed || len(fields) < 8 || !procNetAddrIs(fields[1], ip, uint16(p)) || !procNetAddrIs(fields[2], loopback, uint16(port)) {
				continue
			}
			owner, err := strconv.Atoi(fields[7])
			if err != nil {
				return 0, false, err
			}
			uid, listed = owner, true
		}
		if err := scanner.Err(); err != nil {
			return 0, false, err
		}
	}
	return uid, listed, nil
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
