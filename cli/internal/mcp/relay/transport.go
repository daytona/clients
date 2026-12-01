// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

const (
	relayHeader  = "X-Daytona-Relay"
	callerHeader = "X-Daytona-Client-IP"
)

type callerKey struct{}

// WithCaller attaches an API-key caller to this request only. Omit it for
// derived credentials. An invalid or zoned address fails closed at RoundTrip.
// Public-address acceptance remains the API's responsibility.
func WithCaller(ctx context.Context, address netip.Addr) context.Context {
	return context.WithValue(ctx, callerKey{}, address)
}

// Transport signs requests only to its configured API bases. Build it with
// NewTransport or NewClient; configuration and secret bytes are immutable.
type Transport struct {
	secret [32]byte
	bases  []apiBase
	next   http.RoundTripper
	now    func() time.Time
}

func (t *Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	// RoundTrippers own the request body even when rejecting before transmission.
	dispatched := false
	defer func() {
		if !dispatched && request.Body != nil {
			// The validation error takes precedence over a rejected body's close error.
			request.Body.Close()
		}
	}()
	if request.Response != nil {
		return nil, ErrRedirect
	}
	if !t.approves(request) {
		return nil, ErrDestination
	}
	if request.RequestURI != "" {
		return nil, ErrTarget
	}
	target, err := requestTarget(request.URL)
	if err != nil {
		return nil, err
	}
	auth, err := authorization(request)
	if err != nil {
		return nil, err
	}
	address := ""
	if caller, ok := request.Context().Value(callerKey{}).(netip.Addr); ok {
		if !caller.IsValid() || caller.Zone() != "" {
			return nil, ErrCaller
		}
		address = caller.Unmap().String()
	}
	if address == "" && (strings.HasPrefix(auth, "Bearer dtn_") || strings.HasPrefix(auth, "Bearer dtn1_")) {
		return nil, ErrCaller
	}
	method := request.Method
	if method == "" {
		method = http.MethodGet
	}
	for _, b := range []byte(method) {
		if !strings.ContainsRune("!#$%&'*+-.^_`|~0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", rune(b)) {
			return nil, ErrMethod
		}
	}
	seconds := t.now().Unix()
	if seconds < 0 {
		return nil, ErrTimestamp
	}
	timestamp := strconv.FormatInt(seconds, 10)
	authHash := sha256.Sum256([]byte(auth))
	message := strings.Join([]string{"v1", timestamp, method, target, address, hex.EncodeToString(authHash[:])}, "\n")
	mac := hmac.New(sha256.New, t.secret[:])
	// hash.Hash.Write cannot fail.
	mac.Write([]byte(message))
	out := request.Clone(request.Context())
	for _, headers := range []http.Header{out.Header, out.Trailer} {
		for name := range headers {
			if strings.EqualFold(name, relayHeader) || strings.EqualFold(name, callerHeader) {
				delete(headers, name)
			}
		}
	}
	out.Header.Set(relayHeader, "v1;t="+timestamp+";mac="+hex.EncodeToString(mac.Sum(nil)))
	if address != "" {
		out.Header.Set(callerHeader, address)
	}
	dispatched = true
	return t.next.RoundTrip(out)
}

func authorization(r *http.Request) (string, error) {
	var value string
	count := 0
	for name, values := range r.Header {
		if strings.EqualFold(name, "Authorization") {
			count += len(values)
			if len(values) == 1 {
				value = values[0]
			}
		}
	}
	for name := range r.Trailer {
		if strings.EqualFold(name, "Authorization") {
			return "", ErrAuthorization
		}
	}
	if count != 1 || len(value) > 16*1024+7 || !strings.HasPrefix(value, "Bearer ") || len(value) == 7 {
		return "", ErrAuthorization
	}
	for _, b := range []byte(value[7:]) {
		if b <= ' ' || b >= 0x7f {
			return "", ErrAuthorization
		}
	}
	return value, nil
}
