// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"time"
)

var jwtSegment = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// maxPreviewExpiryMs is the last millisecond of year 9999, the latest time
// time.Time's JSON encoding accepts; a later expiry stays unknown. The Python
// SDK has the same limit (datetime); the TypeScript and Go SDKs accept the
// JavaScript Date range, so they report expiries past 9999 that the CLI does
// not.
const maxPreviewExpiryMs = 253402300799999

// previewTokenExpiry reads the standard JWT `exp` claim of a preview token
// as advisory output, the way the SDKs' preview links do: whole
// milliseconds, floored. An opaque token, or one with no usable `exp`, has
// no known expiry. Token contents never decide anything else.
func previewTokenExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	for _, part := range parts {
		if !jwtSegment.MatchString(part) {
			return time.Time{}, false
		}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims map[string]json.RawMessage
	if json.Unmarshal(payload, &claims) != nil || claims == nil {
		return time.Time{}, false
	}
	var exp float64
	if raw, ok := claims["exp"]; !ok || json.Unmarshal(raw, &exp) != nil {
		return time.Time{}, false
	}
	if math.IsNaN(exp) || math.IsInf(exp, 0) || exp <= 0 {
		return time.Time{}, false
	}
	ms := math.Floor(exp * 1000)
	if ms > maxPreviewExpiryMs {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(ms)).UTC(), true
}
