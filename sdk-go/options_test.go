// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNew_whenCredentialConfigurationVaries(t *testing.T) {
	cases := []struct {
		name              string
		key, jwt, project string
		options           []Option
		wantKey, wantJWT  string
		want              error
	}{
		{name: "missing", want: ErrAuthentication},
		{name: "ambient whitespace", key: " \t\n ", want: ErrAuthentication},
		{name: "trim ambient", key: " ambient \n", wantKey: "ambient"},
		{name: "trim ambient byte order mark", key: "\ufeffambient\n", wantKey: "ambient"},
		{name: "trim ambient jwt byte order mark", jwt: "\ufeffjwt", project: "\ufeffp", wantJWT: "jwt"},
		{name: "explicit byte order mark", options: []Option{WithAPIKey("\ufeffkey")}, want: ErrBadRequest},
		{name: "explicit key wins", jwt: "environment-jwt", options: []Option{WithAPIKey("explicit")}, wantKey: "explicit"},
		{name: "explicit jwt wins", key: "ambient", options: []Option{WithJWTToken("jwt"), WithProjectID("p")}, wantJWT: "jwt"},
		{name: "ambient collision", key: "key", jwt: "jwt", project: "p", want: ErrBadRequest},
		{name: "explicit collision", options: []Option{WithAPIKey("key"), WithJWTToken("jwt")}, want: ErrBadRequest},
		{name: "empty key", key: "ambient", options: []Option{WithAPIKey("")}, want: ErrBadRequest},
		{name: "empty jwt", options: []Option{WithJWTToken("")}, want: ErrBadRequest},
		{name: "empty project", key: "key", project: "p", options: []Option{WithProjectID("")}, want: ErrBadRequest},
		{name: "jwt missing project", jwt: "jwt", want: ErrBadRequest},
		{name: "explicit padded", options: []Option{WithAPIKey(" key\t\r\n")}, wantKey: "key"},
		{name: "explicit padded jwt", options: []Option{WithJWTToken("jwt\n"), WithProjectID("p")}, wantJWT: "jwt"},
		{name: "explicit internal space", options: []Option{WithAPIKey("k ey")}, wantKey: "k ey"},
		{name: "explicit blank", key: "ambient", options: []Option{WithAPIKey(" \t\n")}, want: ErrBadRequest},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// Given
			t.Setenv("DAYTONA_API_KEY", test.key)
			t.Setenv("DAYTONA_JWT_TOKEN", test.jwt)
			t.Setenv("DAYTONA_PROJECT_ID", test.project)
			t.Setenv("DAYTONA_API_URL", "")
			// When
			client, err := New(test.options...)
			// Then
			if test.want != nil {
				require.ErrorIs(t, err, test.want)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Equal(t, SourceSDK, detail.Source)
				return
			}
			require.NoError(t, err)
			defer func() { require.NoError(t, client.Close()) }()
			if test.wantKey != "" {
				require.Equal(t, test.wantKey, *client.config.apiKey)
			}
			if test.wantJWT != "" {
				require.Equal(t, test.wantJWT, *client.config.jwtToken)
			}
		})
	}
}

func TestNew_whenCredentialIsMalformed(t *testing.T) {
	const secret = "dtn_config_secret"
	cases := []struct{ value, suffix string }{
		{" \t\n", " must not be blank"},
		{secret + "\u00e9", " must be printable ASCII"},
		{secret + "\x00x", " must be printable ASCII"},
		{"dtn_\x01" + secret, " must be printable ASCII"},
		{secret + "\r\nX-Injected: 1", " must be printable ASCII"},
	}
	for _, test := range cases {
		for _, option := range []struct {
			name   string
			option Option
		}{{"WithAPIKey", WithAPIKey(test.value)}, {"WithJWTToken", WithJWTToken(test.value)}} {
			t.Run(option.name+"/"+test.value, func(t *testing.T) {
				// Given
				t.Setenv("DAYTONA_API_KEY", "")
				t.Setenv("DAYTONA_JWT_TOKEN", "")
				// When
				_, err := New(option.option, WithProjectID("project"))
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Equal(t, option.name+test.suffix, detail.Message)
				require.Equal(t, SourceSDK, detail.Source)
				require.NotContains(t, fmt.Sprintf("%+v %#v", err, detail), secret)
			})
		}
	}
	for _, variable := range []string{"DAYTONA_API_KEY", "DAYTONA_JWT_TOKEN"} {
		t.Run(variable, func(t *testing.T) {
			// Given: trimmed, then still not a header value
			t.Setenv("DAYTONA_API_KEY", "")
			t.Setenv("DAYTONA_JWT_TOKEN", "")
			t.Setenv(variable, "  "+secret+"\r\nX-Injected: 1\n")
			// When
			_, err := New(WithProjectID("project"))
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, variable+" must be printable ASCII", detail.Message)
			require.NotContains(t, err.Error(), secret)
		})
	}
}

func TestNew_sendsAPaddedExplicitKeyTrimmed(t *testing.T) {
	// Given: a key read from a file, with its trailing newline
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		writeJSON(t, w, map[string]any{"targets": []any{}})
	}))
	defer server.Close()
	client := newTestClient(t, server, WithAPIKey(" dtn_file_key\n"))
	// When
	_, err := client.ListAuditActions(t.Context())
	// Then
	require.NoError(t, err)
	require.Equal(t, "Bearer dtn_file_key", authorization)
}

func TestNew_whenEndpointEnvironmentVaries(t *testing.T) {
	for _, test := range []struct{ input, expected string }{
		{"", DefaultAPIURL},
		{"  //  ", DefaultAPIURL},
		{" https://api.example/base/// \n", "https://api.example/base"},
		{"\ufeffhttps://api.example/\n", "https://api.example"},
	} {
		t.Run(test.input, func(t *testing.T) {
			// Given
			t.Setenv("DAYTONA_V2_API_URL", test.input)
			t.Setenv("DAYTONA_API_URL", "https://app.daytona.io/api")
			// When
			client, err := New(WithAPIKey("key"))
			// Then
			require.NoError(t, err)
			defer func() { require.NoError(t, client.Close()) }()
			require.Equal(t, test.expected, client.config.baseURL)
		})
	}
}

func TestNew_whenOptionsAreInvalid(t *testing.T) {
	for _, option := range []Option{
		nil, WithRequestTimeout(-10), WithMaxResponseBytes(-2), WithMaxResponseBytes(maxSafeInteger + 1),
		WithHTTPClient(nil), WithLogger(nil), WithSandboxEvents(SandboxEventsConfig{ReconcileInterval: -time.Second}),
		WithSandboxEvents(SandboxEventsConfig{IdleClose: NoWait}),
	} {
		// Given/When
		client, err := New(WithAPIKey("key"), option)
		// Then
		require.Nil(t, client)
		require.ErrorIs(t, err, ErrBadRequest)
	}
}

func TestClient_whenClosed(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, sandboxFixture("sbx"))})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.Get(t.Context(), "sbx", nil)
	require.NoError(t, err)
	require.NoError(t, client.Close())
	// When/Then
	require.NoError(t, client.Close())
	_, err = client.Get(t.Context(), ".", nil)
	require.ErrorIs(t, err, ErrClientClosed)
	require.ErrorIs(t, sandbox.Refresh(t.Context()), ErrClientClosed)
	require.ErrorIs(t, sandbox.toolbox().do(t.Context(), toolboxRequest{Path: "/files"}), ErrClientClosed)
	require.Len(t, fake.requests(), 1)
}

// ambientTrimCodePoints is what every SDK trims from both ends of a DAYTONA_*
// environment value: Python's whitespace and U+FEFF (Python and TypeScript
// test the same list).
var ambientTrimCodePoints = []rune{
	0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x85, 0xa0, 0x1680,
	0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
	0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff,
}

func TestAmbientText_trimsExactlyTheSharedSet(t *testing.T) {
	// Given every code point around a value
	var trimmed []rune
	for code := rune(0); code <= 0x10ffff; code++ {
		if code >= 0xd800 && code <= 0xdfff {
			continue
		}
		// When it is trimmed as an environment value
		if ambientText(string(code)+"k"+string(code)) == "k" {
			trimmed = append(trimmed, code)
		}
	}
	// Then exactly the shared set is removed
	require.Equal(t, ambientTrimCodePoints, trimmed)
}
