// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func jwtWithClaims(claims string) string {
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"HS256"}`)) + "." + enc.EncodeToString([]byte(claims)) + ".c2ln"
}

func TestPreviewTokenExpiry(t *testing.T) {
	expiresAt, ok := previewTokenExpiry(jwtWithClaims(`{"exp":1790000000.9999,"sub":"x"}`))
	require.True(t, ok)
	require.Equal(t, time.UnixMilli(1790000000999).UTC(), expiresAt, "whole milliseconds, floored")

	for name, token := range map[string]string{
		"opaque":         "opaque-preview-token",
		"two segments":   "a.b",
		"empty segment":  "a..c",
		"padded":         jwtWithClaims(`{"exp":1}`) + "=",
		"bad base64":     "a.!!!.c",
		"not an object":  jwtWithClaims(`[1]`),
		"null":           jwtWithClaims(`null`),
		"no exp":         jwtWithClaims(`{"sub":"x"}`),
		"string exp":     jwtWithClaims(`{"exp":"1790000000"}`),
		"bool exp":       jwtWithClaims(`{"exp":true}`),
		"zero exp":       jwtWithClaims(`{"exp":0}`),
		"negative exp":   jwtWithClaims(`{"exp":-5}`),
		"overflow exp":   jwtWithClaims(`{"exp":1e400}`),
		"past year 9999": jwtWithClaims(`{"exp":253402300800}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, ok := previewTokenExpiry(token)
			require.False(t, ok)
		})
	}
}

func TestSandboxPreviewURL_printsTheTokenExpiry(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		apiExpiry   string
		want        string
	}{
		{"jwt", jwtWithClaims(`{"exp":1790000000}`), "", "2026-09-21T14:13:20Z"},
		{"fractional exp", jwtWithClaims(`{"exp":1790000000.25}`), "", "2026-09-21T14:13:20.25Z"},
		{"opaque", "opaque-token", "", ""},
		{"api expiry wins", jwtWithClaims(`{"exp":1790000000}`), "2030-01-01T00:00:00Z", "2030-01-01T00:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/sandboxes/sbx":
					_, _ = w.Write([]byte(`{"id":"sbx","class":"linux","name":"box","status":"running","region_id":"region-b","image":{"id":"img_py312","name":"python:3.12"},"labels":{},"lifecycle_policy":{"wake_on_request":false},"spot":false,"port_map":[],"disk_mib":1024,"memory_mib":512,"cpu":1,"cores_max":1,"toolbox_proxy_url":"https://toolbox.example"}`))
				case "/sandboxes/sbx/ports/8080/preview-url":
					extra := ""
					if tc.apiExpiry != "" {
						extra = `,"expires_at":"` + tc.apiExpiry + `"`
					}
					_, _ = w.Write([]byte(`{"url":"https://8080-sbx.example/?a=1&b=2","token":"` + tc.token + `","future":1` + extra + `}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			base := []string{"--api-url", server.URL, "--api-key", "k", "sandbox", "port", "preview-url", "sbx", "8080"}

			stdout, stderr, code := run(t, cfgDir(t), nil, append([]string{"-o", "json"}, base...)...)
			require.Equal(t, 0, code, stderr)
			object := mustJSON(t, stdout)
			require.Equal(t, tc.token, object["token"])
			require.Equal(t, float64(1), object["future"], "the API's fields pass through")
			require.Contains(t, stdout, "?a=1&b=2", "no HTML escaping")
			if tc.want == "" {
				require.NotContains(t, object, "expires_at")
			} else {
				require.Equal(t, tc.want, object["expires_at"])
			}

			stdout, stderr, code = run(t, cfgDir(t), nil, append([]string{"-o", "table"}, base...)...)
			require.Equal(t, 0, code, stderr)
			if tc.want == "" {
				require.NotContains(t, stdout, "expires_at")
			} else {
				// The table shows the same instant as JSON, milliseconds included.
				require.Regexp(t, `expires_at\s+`+regexp.QuoteMeta(tc.want)+`\n`, stdout)
			}
		})
	}
}
