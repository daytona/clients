// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package credname

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMatchesCredentialNamesInEverySpelling(t *testing.T) {
	for _, name := range []string{
		"access_token", "AccessToken", "API_KEY", "signature", "Password", "client_secret", "credentials", "log_url",
		"authorization", "Authorization", "Cookie", "set_cookie", "session_id", "sessionId", "bearer", "BearerValue",
		"jwt", "JWTToken", "id_jwt", "dsn", "DSN", "database-dsn", "connection_string", "connectionString",
		"Connection String", "cert", "tlsCert", "client_certificate", "ca_certs", "otp", "otp_code", "OTPSecret",
	} {
		require.True(t, Matches(name), name)
	}
}

func TestWordsMatchOnlyWholeWords(t *testing.T) {
	for _, name := range []string{
		"rootPath", "root_path", "footprint", "hotplug", "concert", "uncertain", "adjwtx", "dsnap", "name", "owner",
		"count", "region", "",
	} {
		require.False(t, Matches(name), name)
	}
}

func TestSplitBreaksAtCaseChangesAndSeparators(t *testing.T) {
	require.Equal(t, []string{"jwt", "token"}, split("JWTToken"))
	require.Equal(t, []string{"tls", "cert"}, split("tlsCert"))
	require.Equal(t, []string{"v2", "cert"}, split("v2Cert"))
	require.Equal(t, []string{"connection", "string"}, split("connection string"))
	require.Equal(t, []string{"otp"}, split("--OTP--"))
}
