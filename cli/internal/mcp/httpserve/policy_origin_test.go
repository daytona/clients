// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPolicyMatchesCanonicalOrigins(t *testing.T) {
	for _, tc := range []struct {
		configured, received string
		allowed              bool
	}{
		{"https://INSPECTOR.example", "https://inspector.EXAMPLE", true},
		{"HTTPS://inspector.example:443", "https://INSPECTOR.example", true},
		{"https://inspector.example", "https://inspector.example:443", true},
		{"http://inspector.example:80", "http://inspector.example", true},
		{"https://inspector.example:08443", "https://inspector.example:8443", true},
		{"https://[2001:db8:0::1]:443", "https://[2001:db8::1]", true},
		{"https://inspector.example", "http://inspector.example", false},
		{"https://inspector.example", "https://inspector.example:444", false},
		{"https://inspector.example", "https://inspector.example/", false},
		{"https://inspector.example", "https://user@inspector.example", false},
		{"https://inspector.example", "https://inspector.example?query", false},
		{"https://inspector.example", "https://inspector.example#fragment", false},
		{"https://inspector.example", "https://inspector.example.evil", false},
		{"null", "null", true},
		{"null", "NULL", false},
	} {
		t.Run(tc.configured+"/"+tc.received, func(t *testing.T) {
			// Given.
			policy, err := NewPolicy(PolicyConfig{AllowedOrigins: []string{tc.configured}})
			require.NoError(t, err)
			handler := policy.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
			}))
			request := httptest.NewRequest(http.MethodPost, "http://localhost:8080/mcp", nil)
			request.Header.Set("Origin", tc.received)
			recorder := httptest.NewRecorder()
			// When.
			handler.ServeHTTP(recorder, request)
			// Then.
			status := http.StatusForbidden
			if tc.allowed {
				status = http.StatusAccepted
			}
			require.Equal(t, status, recorder.Code)
		})
	}
}
