// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const credentialWarningLine = "Warning: A sandbox environment variable may contain a raw API key, token, password, or other secret. Raw environment values are readable by sandbox code and may be persisted. Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. https://www.daytona.io/docs/en/secrets/\n"

type credentialWarningCase struct {
	name  string
	env   map[string]string
	warns bool
}

func fixtureQuoted(value string) string {
	quoted, _ := json.Marshal(value)
	return string(quoted)
}

func genericCredentialWarningCases() []credentialWarningCase {
	jwt := strings.Join([]string{"eyJ" + strings.Repeat("h", 8), strings.Repeat("p", 12), strings.Repeat("s", 12)}, ".")
	private := strings.Join([]string{"-----BEGIN " + "PRIVATE KEY-----", "fixture-body", "-----END " + "PRIVATE KEY-----"}, "\n")
	public := strings.Join([]string{"-----BEGIN " + "PUBLIC KEY-----", "fixture-body", "-----END " + "PUBLIC KEY-----"}, "\n")
	cases := []credentialWarningCase{
		{"generic API key", map[string]string{"ACME_API_KEY": "opaque-fixture"}, true},
		{"other provider name", map[string]string{"OTHER_ANTHROPIC_API_KEY": "opaque-fixture"}, true},
		{"OpenAI key", map[string]string{"OPENAI_API_KEY": "opaque-fixture"}, true},
		{"GitHub token", map[string]string{"GITHUB_TOKEN": "opaque-fixture"}, true},
		{"cloud secret", map[string]string{"AWS_SECRET_ACCESS_KEY": "opaque-fixture"}, true},
		{"cloud session token", map[string]string{"AWS_SESSION_TOKEN": "opaque-fixture"}, true},
		{"database password", map[string]string{"DATABASE_PASSWORD": "opaque-fixture"}, true},
		{"database pass", map[string]string{"DATABASE_PASS": "opaque-fixture"}, true},
		{"database pwd", map[string]string{"DB_PWD": "opaque-fixture"}, true},
		{"client secret", map[string]string{"CLIENT_SECRET": "opaque-fixture"}, true},
		{"signing key", map[string]string{"JWT_SIGNING_KEY": "opaque-fixture"}, true},
		{"encryption key", map[string]string{"ENCRYPTION_KEY": "opaque-fixture"}, true},
		{"cookie", map[string]string{"SESSION_COOKIE": "opaque-fixture"}, true},
		{"credentials", map[string]string{"CREDENTIALS": "opaque-fixture"}, true},
		{"key primary", map[string]string{"API_KEY_PRIMARY": "opaque-fixture"}, true},
		{"secret value", map[string]string{"SECRET_VALUE": "opaque-fixture"}, true},
		{"camel API key", map[string]string{"myApiKey": "opaque-fixture"}, true},
		{"camel client secret", map[string]string{"myClientSecret": "opaque-fixture"}, true},
		{"nonword delimiters", map[string]string{"service.auth-value": "opaque-fixture"}, true},
		{"ordinary controls", map[string]string{"LOG_LEVEL": "info", "MONKEY": "banana", "KEYBOARD_LAYOUT": "us", "TOKENIZERS_PARALLELISM": "false", "MAX_TOKENS": "100"}, false},
		{"public names", map[string]string{"PUBLIC_KEY": "ordinary", "SSH_PUBLIC_KEY": "ordinary", "STRIPE_PUBLISHABLE_KEY": "ordinary", "servicePublicKey": "ordinary", "service.publishable-key": "ordinary"}, false},
		{"reference names", map[string]string{"CLIENT_ID": "ordinary", "GOOGLE_APPLICATION_CREDENTIALS_FILE": "ordinary", "API_KEY_REF": "ordinary", "TOKEN_REFERENCE": "ordinary"}, false},
		{"JWT under metadata name", map[string]string{"TOKEN_FILE": jwt}, true},
		{"private frame under public name", map[string]string{"SSH_PUBLIC_KEY": private}, true},
		{"embedded private frame", map[string]string{"CONFIG": `{"private_key":` + fixtureQuoted(private) + `}`}, true},
		{"public frame", map[string]string{"CUSTOM": public}, false},
		{"incomplete private frame", map[string]string{"CUSTOM": "-----BEGIN " + "PRIVATE KEY-----\nfixture"}, false},
		{"blank private frame", map[string]string{"CUSTOM": "-----BEGIN " + "PRIVATE KEY-----\n \t\n-----END " + "PRIVATE KEY-----"}, false},
		{"mismatched private frame", map[string]string{"CUSTOM": "-----BEGIN " + "RSA PRIVATE KEY-----\nfixture\n-----END " + "EC PRIVATE KEY-----"}, false},
		{"postgres password URI", map[string]string{"DATABASE_URL": "postgresql://user:opaque-fixture@db.example.test/app"}, true},
		{"mysql password URI", map[string]string{"DATABASE_URL": "mysql://user:opaque-fixture@db.example.test/app"}, true},
		{"redis password URI", map[string]string{"REDIS_URL": "redis://user:opaque-fixture@cache.example.test:6379"}, true},
		{"https password URI", map[string]string{"SERVICE_URL": "https://user:opaque-fixture@example.test"}, true},
		{"token username URI", map[string]string{"SERVICE_URL": "https://opaque-fixture@example.test"}, true},
		{"last userinfo separator", map[string]string{"SERVICE_URL": "https://user:first@second@example.test"}, true},
		{"API key query", map[string]string{"SERVICE_URL": "https://example.test/?api_key=opaque-fixture"}, true},
		{"token query mixed scheme", map[string]string{"SERVICE_URL": "HtTpS://example.test/?access_token=opaque-fixture"}, true},
		{"password query", map[string]string{"SERVICE_URL": "https://example.test/?password=opaque-fixture"}, true},
		{"signature query", map[string]string{"SERVICE_URL": "https://example.test/?X-Amz-Signature=opaque-fixture"}, true},
		{"sig query", map[string]string{"SERVICE_URL": "https://example.test/?sig=opaque-fixture"}, true},
		{"key query", map[string]string{"SERVICE_URL": "https://example.test/?KEY=opaque-fixture"}, true},
		{"recognizable query value", map[string]string{"SERVICE_URL": "https://example.test/?mode=" + jwt}, true},
		{"malformed percent credential URI", map[string]string{"SERVICE_URL": "https://user:opaque%zz@example.test/?token=%zz"}, true},
		{"URL controls", map[string]string{"API_KEY": "redis://cache.example.test:6379/0?mode=read&token_count=2&public_key=ordinary&design=ordinary#token=opaque-fixture"}, false},
		{"empty URL password", map[string]string{"PASSWORD": "postgresql://user:@db.example.test/app"}, false},
		{"empty URL userinfo", map[string]string{"TOKEN": "https://@example.test/?token="}, false},
		{"placeholder URL credentials", map[string]string{"DATABASE_URL": "postgresql://user:dtn_secret_fixture@db.example.test/app?api_key=dtns_fixture&token=rlps_fixture&password=ChAnGeMe"}, false},
		{"malformed percent ordinary URI", map[string]string{"API_KEY": "https://example.test/%zz?mode=%zz"}, false},
		{"fragment is not scanned", map[string]string{"TOKEN": "https://example.test/#password=opaque-fixture"}, false},
		{"no recursive query scan", map[string]string{"SERVICE_URL": "https://example.test/?next=https://user:opaque-fixture@other.example.test"}, false},
		{"public format", map[string]string{"CUSTOM": "pk_live_" + strings.Repeat("a", 24)}, false},
		{"short token prefix", map[string]string{"CUSTOM": "ghp_" + strings.Repeat("a", 19)}, false},
		{"invalid token suffix", map[string]string{"CUSTOM": "ghp_" + strings.Repeat("a", 20) + "!"}, false},
		{"case sensitive token prefix", map[string]string{"CUSTOM": "GHP_" + strings.Repeat("a", 24)}, false},
		{"short JWT segment", map[string]string{"CUSTOM": strings.Join([]string{"eyJ" + "abcde", "short", "signature"}, ".")}, false},
		{"placeholder beats recognizable suffix", map[string]string{"API_KEY": "dtn_secret_" + jwt}, false},
	}
	for _, suffix := range []string{"ID", "NAME", "TYPE", "METHOD", "SCHEME", "TTL", "PATH", "FILE", "FILENAME", "DIR", "DIRECTORY", "URL", "URI", "ENDPOINT", "HOST", "DOMAIN", "PORT", "COUNT", "LENGTH", "SIZE", "LIMIT", "ENABLED", "DISABLED", "REQUIRED", "PRESENT", "EXISTS", "FORMAT", "ALGORITHM", "VERSION", "EXPIRY", "EXPIRES", "DURATION", "TIMEOUT", "PREFIX", "SUFFIX", "REF", "REFERENCE", "ARN", "POLICY", "SECURE", "HTTPONLY", "SAMESITE"} {
		cases = append(cases, credentialWarningCase{"metadata " + suffix, map[string]string{"API_KEY_" + suffix: "ordinary"}, false})
	}
	for _, prefix := range []string{"sk-", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "npm_", "sk_live_", "sk_test_", "rk_live_", "rk_test_", "xoxb-", "xoxp-", "xoxa-", "xoxr-", "xoxs-", "xapp-", "AIza", "ya29."} {
		cases = append(cases, credentialWarningCase{"opaque format " + prefix, map[string]string{"CUSTOM": prefix + strings.Repeat("a", 20)}, true})
	}
	for _, prefix := range []string{"AKIA", "ASIA"} {
		cases = append(cases, credentialWarningCase{"cloud format " + prefix, map[string]string{"CUSTOM": prefix + strings.Repeat("A1", 8)}, true})
	}
	for _, prefix := range []string{"dtn_", "dtno_", "dtnv_"} {
		for _, size := range []int{32, 64} {
			cases = append(cases, credentialWarningCase{"Daytona format " + prefix + strings.Repeat("x", size/32), map[string]string{"CUSTOM": prefix + strings.Repeat("a", size)}, true})
		}
	}
	cases = append(cases, credentialWarningCase{"invitation format", map[string]string{"CUSTOM": "dtni_" + strings.Repeat("a", 43)}, true})
	for _, kind := range []string{"RSA PRIVATE KEY", "EC PRIVATE KEY", "DSA PRIVATE KEY", "OPENSSH PRIVATE KEY", "ENCRYPTED PRIVATE KEY", "PGP PRIVATE KEY BLOCK"} {
		frame := strings.Join([]string{"-----BEGIN " + kind + "-----", "fixture-body", "-----END " + kind + "-----"}, "\n")
		cases = append(cases, credentialWarningCase{"private frame " + kind, map[string]string{"CUSTOM": frame}, true})
	}
	return cases
}

func credentialOperationCases() []credentialWarningCase {
	return []credentialWarningCase{
		{"generic password", map[string]string{"DATABASE_PASSWORD": "opaque-fixture"}, true},
		{"generic secret", map[string]string{"CLIENT_SECRET": "opaque-fixture"}, true},
		{"standard token", map[string]string{"CUSTOM": "ghp_" + strings.Repeat("a", 20)}, true},
		{"credential URI", map[string]string{"DATABASE_URL": "postgresql://user:opaque-fixture@db.example.test/app"}, true},
		{"multiline private key", map[string]string{"PUBLIC_KEY": strings.Join([]string{"-----BEGIN " + "PRIVATE KEY-----", "fixture-body", "-----END " + "PRIVATE KEY-----"}, "\n")}, true},
		{"metadata and public key", map[string]string{"TOKEN_COUNT": "4", "API_KEY_FILE": "ordinary", "SSH_PUBLIC_KEY": "ordinary"}, false},
		{"uncredentialed URI", map[string]string{"PASSWORD": "redis://cache.example.test:6379?mode=read"}, false},
		{"Secret reference", map[string]string{"API_KEY": "dtn_secret_fixture"}, false},
	}
}

func TestSandboxCreateRawCredentialWarnings(t *testing.T) {
	anthropic := strings.Join([]string{"sk", "ant", "fixture"}, "-")
	openrouter := strings.Join([]string{"sk", "or", "v1", "fixture"}, "-")
	cases := []credentialWarningCase{
		{"anthropic key", map[string]string{"ANTHROPIC_API_KEY": " opaque-fixture "}, true},
		{"anthropic token case insensitive", map[string]string{"anthropic_auth_token": "opaque-fixture"}, true},
		{"claude oauth token", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "header.payload.signature"}, true},
		{"openrouter key", map[string]string{"OpenRouter_Api_Key": "opaque-fixture"}, true},
		{"anthropic custom name", map[string]string{"CUSTOM_PROVIDER": " " + anthropic + " "}, true},
		{"openrouter custom name", map[string]string{"CUSTOM_PROVIDER": openrouter}, true},
		{"multiple redacted hits", map[string]string{anthropic + "-name": openrouter, "ANTHROPIC_API_KEY": "opaque-fixture", "OPENROUTER_API_KEY": openrouter}, true},
		{"empty", map[string]string{"ANTHROPIC_API_KEY": ""}, false},
		{"blank", map[string]string{"ANTHROPIC_AUTH_TOKEN": " \t\n "}, false},
		{"ordinary variable", map[string]string{"MODE": "production"}, false},
		{"prefixed provider name", map[string]string{"MY_ANTHROPIC_API_KEY": "opaque-fixture"}, true},
		{"secret placeholder", map[string]string{"ANTHROPIC_API_KEY": " dtn_secret_fixture "}, false},
		{"short secret placeholder", map[string]string{"OPENROUTER_API_KEY": " dtns_fixture "}, false},
		{"legacy secret placeholder", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": " rlps_fixture "}, false},
		{"test dummy", map[string]string{"ANTHROPIC_API_KEY": " TeSt "}, false},
		{"dummy", map[string]string{"ANTHROPIC_API_KEY": "DUMMY"}, false},
		{"placeholder dummy", map[string]string{"ANTHROPIC_API_KEY": "placeholder"}, false},
		{"hyphen dummy", map[string]string{"ANTHROPIC_API_KEY": "YOUR-API-KEY"}, false},
		{"underscore dummy", map[string]string{"ANTHROPIC_API_KEY": "your_api_key"}, false},
		{"changeme dummy", map[string]string{"ANTHROPIC_API_KEY": "ChangeMe"}, false},
		{"http url", map[string]string{"ANTHROPIC_API_KEY": "http://example.test/token"}, false},
		{"https url", map[string]string{"OPENROUTER_API_KEY": "https://example.test/token"}, false},
		{"uppercase http url", map[string]string{"ANTHROPIC_API_KEY": "HTTP://example.test/token"}, false},
		{"mixed-case http url", map[string]string{"ANTHROPIC_AUTH_TOKEN": "hTtP://example.test/token"}, false},
		{"uppercase https url", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": " HTTPS://example.test/token "}, false},
		{"mixed-case https url", map[string]string{"OPENROUTER_API_KEY": "hTtPs://example.test/token"}, false},
		{"absolute path", map[string]string{"ANTHROPIC_API_KEY": "/run/provider-token"}, false},
		{"relative path", map[string]string{"ANTHROPIC_API_KEY": "./provider-token"}, false},
		{"parent path", map[string]string{"ANTHROPIC_API_KEY": "../provider-token"}, false},
		{"home path", map[string]string{"ANTHROPIC_API_KEY": "~/provider-token"}, false},
		{"windows backslash path", map[string]string{"ANTHROPIC_API_KEY": `C:\provider-token`}, false},
		{"windows slash path", map[string]string{"ANTHROPIC_API_KEY": "z:/provider-token"}, false},
		{"windows unc path", map[string]string{"ANTHROPIC_API_KEY": `\\server\share\token`}, false},
		{"windows rooted path", map[string]string{"ANTHROPIC_API_KEY": `\token`}, false},
		{"windows relative path", map[string]string{"ANTHROPIC_AUTH_TOKEN": `.\token`}, false},
		{"windows parent path", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": `..\token`}, false},
		{"windows home path", map[string]string{"OPENROUTER_API_KEY": `~\token`}, false},
		{"bare anthropic prefix", map[string]string{"CUSTOM_PROVIDER": strings.Join([]string{"sk", "ant", ""}, "-")}, false},
		{"bare openrouter prefix", map[string]string{"CUSTOM_PROVIDER": strings.Join([]string{"sk", "or", "v1", ""}, "-")}, false},
	}
	for _, tc := range append(cases, genericCredentialWarningCases()...) {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"sandbox", "create", "--no-wait"}
			for name, value := range tc.env {
				args = append(args, "--env", name+"="+value)
			}
			stdout, stderr, err := runCLI(t, args, credentialCreateRequests("/sandboxes", "linux", map[string]any{"env": tc.env}))
			require.NoError(t, err)
			require.JSONEq(t, sandboxDetailFixture("11111111-1111-1111-1111-111111111111", "linux", "pending"), stdout)
			if tc.warns {
				require.Equal(t, credentialWarningLine, stderr)
			} else {
				require.Empty(t, stderr)
			}
		})
	}
}

func credentialCreateRequests(path, class string, body map[string]any) []expectedRequest {
	return []expectedRequest{{
		method: http.MethodPost, path: path, status: http.StatusAccepted, bodyJSON: fixtureJSON(body),
		response: `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"11111111-1111-1111-1111-111111111111","name":"box","status":"pending","wait_cap_seconds":3}`,
	}, {
		method: http.MethodGet, path: "/sandboxes/11111111-1111-1111-1111-111111111111", status: http.StatusOK,
		response: sandboxDetailFixture("11111111-1111-1111-1111-111111111111", class, "pending"),
	}}
}

func TestSandboxCreateRawCredentialWarningUsesMergedFile(t *testing.T) {
	raw := strings.Join([]string{"sk", "ant", "fixture"}, "-")
	type fileCase struct {
		name  string
		args  []string
		file  map[string]any
		body  map[string]any
		warns bool
	}
	cases := []fileCase{
		{
			name: "file env and same-name attachment", args: []string{"create", "--secret", "ANTHROPIC_API_KEY"},
			file: map[string]any{"env": map[string]string{"ANTHROPIC_API_KEY": " " + raw + " "}},
			body: map[string]any{"env": map[string]string{"ANTHROPIC_API_KEY": " " + raw + " "}, "secrets": []string{"ANTHROPIC_API_KEY"}}, warns: true,
		},
		{
			name: "overridden file env is unused", args: []string{"create", "--env", "MODE=dev"},
			file: map[string]any{"env": map[string]string{"ANTHROPIC_API_KEY": raw}},
			body: map[string]any{"env": map[string]string{"MODE": "dev"}},
		},
		{
			name: "labels are not environment", args: []string{"create"},
			file: map[string]any{"labels": map[string]string{"ANTHROPIC_API_KEY": raw}},
			body: map[string]any{"labels": map[string]string{"ANTHROPIC_API_KEY": raw}},
		},
		{
			name: "macos file env", args: []string{"create-macos", "--reservation", "region-a:res-1"},
			file: map[string]any{"image": "base-macos", "env": map[string]string{"PRIVATE_PROVIDER": raw}},
			body: map[string]any{"image": "base-macos", "reservation": "region-a:res-1", "env": map[string]string{"PRIVATE_PROVIDER": raw}}, warns: true,
		},
		{
			name: "macos env flag", args: []string{"create-macos", "--reservation", "region-a:res-1", "--env", "PRIVATE_PROVIDER=" + raw},
			file: map[string]any{"image": "base-macos"},
			body: map[string]any{"image": "base-macos", "reservation": "region-a:res-1", "env": map[string]string{"PRIVATE_PROVIDER": raw}}, warns: true,
		},
	}
	for _, tc := range credentialOperationCases() {
		cases = append(cases, fileCase{
			name: tc.name, args: []string{"create"},
			file: map[string]any{"env": tc.env}, body: map[string]any{"env": tc.env}, warns: tc.warns,
		})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "create.json")
			require.NoError(t, os.WriteFile(path, []byte(fixtureJSON(tc.file)), 0o600))
			args := append([]string{"sandbox"}, tc.args...)
			args = append(args, "--file", path, "--no-wait")
			route, class := "/sandboxes", "linux"
			if tc.args[0] == "create-macos" {
				route, class = "/sandboxes/macos", "macos"
			}
			stdout, stderr, err := runCLI(t, args, credentialCreateRequests(route, class, tc.body))
			require.NoError(t, err)
			require.JSONEq(t, sandboxDetailFixture("11111111-1111-1111-1111-111111111111", class, "pending"), stdout)
			if tc.warns {
				require.Equal(t, credentialWarningLine, stderr)
			} else {
				require.Empty(t, stderr)
			}
		})
	}
}

func TestSandboxCreateRawCredentialWarningFollowsValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "create.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"env":{"ANTHROPIC_API_KEY":"opaque-fixture","MODE":42}}`), 0o600))
	stdout, stderr, err := runCLI(t, []string{"sandbox", "create", "--file", path, "--no-wait"}, nil)
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Empty(t, stdout)
	require.Empty(t, stderr)
}

func TestSandboxExecRawCredentialWarning(t *testing.T) {
	withEmptyStdin(t)
	raw := strings.Join([]string{"sk", "or", "v1", "fixture"}, "-")
	cases := []credentialWarningCase{
		{"shell source is not scanned", nil, false},
		{"multiple structured credentials", map[string]string{"CUSTOM_PROVIDER": raw, "ANTHROPIC_AUTH_TOKEN": "opaque-fixture"}, true},
	}
	for _, tc := range append(cases, credentialOperationCases()...) {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"sandbox", "exec", "sbx"}
			expected := map[string]any{"argv": []string{"sh", "-c", "echo " + raw}, "stdin": "open"}
			if tc.env != nil {
				for name, value := range tc.env {
					args = append(args, "--env", name+"="+value)
				}
				expected["env"] = tc.env
			}
			args = append(args, "--", "sh", "-c", "echo "+raw)
			stdout, stderr, err := runToolboxCLI(t, args, []toolboxExpectedRequest{
				sessionSandboxDetail(),
				{method: http.MethodPost, path: "/test-tools/sbx/processes", status: http.StatusCreated, auth: true, query: url.Values{"logs": {"base64"}, "waitMs": {"1000"}}, response: `{"id":"proc","state":"terminal","kind":"exec","stdin":"closed","cwd":"/","keepLogs":"on_exit_ttl","truncatedHead":false,"createdAt":"2026-09-13T00:00:00Z","reason":"exited","exitCode":0,"logs":{"frames":[{"channel":"stdout","cursor":"c1","data":"aGVsbG8K","timestamp":1}],"nextCursor":"c1","truncatedHead":false,"eof":true}}`, check: func(t *testing.T, _ *http.Request, body []byte) {
					assert.JSONEq(t, fixtureJSON(expected), string(body))
				}},
			})
			require.NoError(t, err)
			require.Equal(t, "hello\n", stdout)
			if tc.warns {
				require.Equal(t, credentialWarningLine, stderr)
			} else {
				require.Empty(t, stderr)
			}
		})
	}
}

func TestSessionCreateRawCredentialWarning(t *testing.T) {
	raw := strings.Join([]string{"sk", "ant", "fixture"}, "-")
	customName := strings.Join([]string{"sk", "or", "v1", "fixture-name"}, "-")
	cases := []credentialWarningCase{
		{"multiple redacted credentials", map[string]string{customName: " " + raw + " ", "CLAUDE_CODE_OAUTH_TOKEN": "header.payload.signature"}, true},
	}
	for _, tc := range append(cases, credentialOperationCases()...) {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"sandbox", "session", "create", "sbx"}
			for name, value := range tc.env {
				args = append(args, "--env", name+"="+value)
			}
			stdout, stderr, err := runToolboxCLI(t, args, []toolboxExpectedRequest{
				sessionSandboxDetail(),
				{method: http.MethodPost, path: "/test-tools/sbx/processes", status: http.StatusCreated, auth: true, response: sessionRecord, check: func(t *testing.T, _ *http.Request, body []byte) {
					assert.JSONEq(t, fixtureJSON(map[string]any{"kind": "session", "env": tc.env}), string(body))
				}},
			})
			require.NoError(t, err)
			if tc.warns {
				require.Equal(t, credentialWarningLine, stderr)
			} else {
				require.Empty(t, stderr)
			}
			var record map[string]any
			require.NoError(t, json.Unmarshal([]byte(stdout), &record))
			require.Equal(t, "s1", record["id"])
			require.Equal(t, "session", record["kind"])
			require.NotContains(t, stdout, raw)
			require.NotContains(t, stdout, customName)
			for name, value := range tc.env {
				require.NotContains(t, stdout, name)
				require.NotContains(t, stdout, value)
			}
		})
	}
}
