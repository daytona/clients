// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/mcp/relay"
)

func TestConstructorRejectsMalformedSecretsWithoutEchoingThem(t *testing.T) {
	for i, secret := range []string{"", "sensitive-secret", strings.Repeat("z", 64), strings.Repeat("a", 62), strings.Repeat("b", 66), " " + strings.Repeat("c", 64)} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			// Given a malformed secret.
			config := configFor(t, "https://api.example.test")
			config.SecretHex = secret

			// When constructing the signer.
			transport, err := relay.NewTransport(nil, config)

			// Then only a fixed, value-free configuration error is exposed.
			require.ErrorIs(t, err, relay.ErrSecret)
			require.Equal(t, relay.ErrSecret.Error(), err.Error())
			require.Nil(t, transport)
		})
	}
}

func TestConstructorRejectsMalformedBasesWithoutEchoingThem(t *testing.T) {
	for i, base := range []string{
		"", "/relative", "ftp://api.example.test", "https://user:sensitive@api.example.test",
		"https://api.example.test#sensitive", "https://api.example.test?q=sensitive",
		"https://api.example.test?", "https://api.example.test/a/../b", "https://api.example.test/%2e",
		"https://api.example.test:0", "https://api.example.test:65536", "https://api.example.test:",
		"https://[fe80::1%25eth0]", "https://api.example.test/%xx",
	} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			// Given an ambiguous or invalid approved base.
			config := configFor(t, base)

			// When configuring the client.
			client, err := relay.NewClient(nil, config)

			// Then no raw URL or embedded secret enters the error.
			require.ErrorIs(t, err, relay.ErrDestination)
			require.Equal(t, relay.ErrDestination.Error(), err.Error())
			require.Nil(t, client)
		})
	}
}

func TestConstructorRequiresAnExplicitAPIBase(t *testing.T) {
	// Given a secret without any configured API base.
	config := configFor(t, "https://api.example.test")
	config.APIBaseURLs = nil

	// When constructing a signer.
	transport, err := relay.NewTransport(nil, config)

	// Then an empty allowlist never means all hosts.
	require.ErrorIs(t, err, relay.ErrDestination)
	require.Nil(t, transport)
}

func TestClientDefaultsIncludeTimeoutAndRedirectPolicy(t *testing.T) {
	// Given no preconfigured client.
	config := configFor(t, "https://api.example.test")
	config.Now = nil

	// When constructed.
	client, err := relay.NewClient(nil, config)

	// Then production defaults retain a bound and refuse redirects.
	require.NoError(t, err)
	require.Equal(t, 60*time.Second, client.Timeout)
	require.ErrorIs(t, client.CheckRedirect(nil, nil), http.ErrUseLastResponse)
}
