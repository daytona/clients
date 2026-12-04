// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func rawCredentialTestSandbox(t *testing.T, fake *fakeServer, logger *slog.Logger) *Sandbox {
	t.Helper()
	client := newTestClient(t, fake.Server, WithLogger(logger))
	sandbox, err := client.newSandbox(sandboxInit{
		Info:    SandboxInfo{ID: "sbx"},
		Options: GetSandboxOptions{ToolboxURL: fake.Server.URL, AccessToken: "sandbox-fixture"},
	})
	require.NoError(t, err)
	return sandbox
}

func requireRawCredentialWarnings(t *testing.T, logged string, count int) {
	t.Helper()
	if count == 0 {
		require.Empty(t, logged)
		return
	}
	lines := strings.Split(strings.TrimSpace(logged), "\n")
	require.Len(t, lines, count)
	for _, line := range lines {
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		require.Equal(t, "WARN", record["level"])
		require.Equal(t, "A sandbox environment variable may contain a raw API key, token, password, or other secret. Raw environment values are readable by sandbox code and may be persisted. Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. https://www.daytona.io/docs/en/secrets/", record["msg"])
		require.Len(t, record, 3, "diagnostics must not disclose environment names or values")
	}
}

func TestRawCredentialWarningPolicy(t *testing.T) {
	anthropic := strings.Join([]string{"sk", "ant", "synthetic"}, "-")
	openRouter := strings.Join([]string{"sk", "or", "v1", "synthetic"}, "-")
	jwt := strings.Join([]string{"eyJ" + strings.Repeat("h", 9), strings.Repeat("p", 12), strings.Repeat("s", 12)}, ".")
	pem := func(label string) string {
		return "-----BEGIN " + label + "-----\n" + strings.Repeat("A", 32) + "\n-----END " + label + "-----"
	}
	structuredPEM, err := json.Marshal(map[string]string{"private_key": pem("PRIVATE KEY")})
	require.NoError(t, err)
	t.Setenv("ANTHROPIC_API_KEY", anthropic)
	cases := make([]struct {
		name  string
		key   string
		value string
		warn  bool
	}, 0, 256)
	cases = append(cases, []struct {
		name  string
		key   string
		value string
		warn  bool
	}{
		{"anthropic key", "ANTHROPIC_API_KEY", "opaque-synthetic", true},
		{"anthropic token", "anthropic_auth_token", "opaque-synthetic", true},
		{"claude OAuth JWT", "Claude_Code_Oauth_Token", jwt, true},
		{"openrouter key", "OPENROUTER_API_KEY", "opaque-synthetic", true},
		{"custom anthropic prefix", "PRIVATE_" + anthropic, " \t" + anthropic + "\n", true},
		{"custom openrouter prefix", "CUSTOM_AUTH", openRouter, true},
		{"empty", "ANTHROPIC_API_KEY", "", false},
		{"blank", "ANTHROPIC_API_KEY", " \t\n", false},
		{"secret placeholder", "CLAUDE_CODE_OAUTH_TOKEN", " \tdtn_secret_synthetic\n", false},
		{"bare secret placeholder", "OPENROUTER_API_KEY", "dtn_secret_", false},
		{"ordinary environment", "APP_MODE", "production", false},
		{"name alone", "PRIVATE_" + anthropic, "ordinary", false},
		{"prefixed provider name", "MY_ANTHROPIC_API_KEY", "opaque-synthetic", true},
		{"generic provider name", "OTHER_ANTHROPIC_API_KEY", "opaque-synthetic", true},
		{"anthropic prefix needs suffix", "CUSTOM", strings.Join([]string{"sk", "ant", ""}, "-"), false},
		{"short secret placeholder", "ANTHROPIC_API_KEY", " dtns_synthetic ", false},
		{"legacy secret placeholder", "OPENROUTER_API_KEY", " rlps_synthetic ", false},
		{"openrouter prefix needs suffix", "CUSTOM", strings.Join([]string{"sk", "or", "v1", ""}, "-"), false},
		{"http URL", "ANTHROPIC_API_KEY", " http://example.invalid/auth ", false},
		{"https URL", "ANTHROPIC_AUTH_TOKEN", "https://example.invalid/auth", false},
		{"uppercase https URL", "ANTHROPIC_API_KEY", " HTTPS://example.com/key ", false},
		{"mixed-case http URL", "OPENROUTER_API_KEY", "HtTp://example.invalid/auth", false},
		{"absolute path", "CLAUDE_CODE_OAUTH_TOKEN", "/run/auth", false},
		{"relative path", "OPENROUTER_API_KEY", "./auth", false},
		{"parent path", "ANTHROPIC_API_KEY", "../auth", false},
		{"home path", "ANTHROPIC_API_KEY", "~/auth", false},
		{"Windows slash path", "ANTHROPIC_API_KEY", "C:/auth", false},
		{"Windows backslash path", "ANTHROPIC_API_KEY", `z:\auth`, false},
		{"Windows UNC path", "ANTHROPIC_API_KEY", `\\server\share\auth`, false},
		{"Windows rooted path", "ANTHROPIC_AUTH_TOKEN", `\run\auth`, false},
		{"Windows relative path", "CLAUDE_CODE_OAUTH_TOKEN", `.\auth`, false},
		{"Windows parent path", "OPENROUTER_API_KEY", `..\auth`, false},
		{"Windows home path", "ANTHROPIC_API_KEY", `~\auth`, false},
		{"Windows drive-relative is not absolute", "ANTHROPIC_API_KEY", "C:auth", true},
		{"test dummy", "ANTHROPIC_API_KEY", " TeSt ", false},
		{"uppercase dummy placeholder", "ANTHROPIC_AUTH_TOKEN", "DUMMY", false},
		{"placeholder dummy", "CLAUDE_CODE_OAUTH_TOKEN", "Placeholder", false},
		{"hyphen dummy", "OPENROUTER_API_KEY", "your-api-key", false},
		{"underscore dummy", "ANTHROPIC_API_KEY", "YOUR_API_KEY", false},
		{"changeme dummy", "ANTHROPIC_API_KEY", "ChangeMe", false},
		{"dummy must match exactly", "ANTHROPIC_API_KEY", "test-synthetic", true},
		{"OpenAI format", "CUSTOM", "sk-" + strings.Repeat("a", 24), true},
		{"GitHub format ignores public name", "PUBLIC_KEY", "ghp_" + strings.Repeat("a", 24), true},
		{"GitLab format ignores metadata", "TOKEN_FILE", "glpat-" + strings.Repeat("b", 24), true},
		{"service format", "CUSTOM", "xoxb-" + strings.Repeat("c", 24), true},
		{"Google API format", "CUSTOM", "AIza" + strings.Repeat("d", 24), true},
		{"OAuth format", "CUSTOM", strings.Join([]string{"ya29", strings.Repeat("e", 24)}, "."), true},
		{"npm format", "CUSTOM", "npm_" + strings.Repeat("f", 24), true},
		{"Stripe secret format", "CUSTOM", "sk_live_" + strings.Repeat("g", 24), true},
		{"Stripe restricted format", "CUSTOM", "rk_test_" + strings.Repeat("h", 24), true},
		{"Stripe public format", "CUSTOM", "pk_live_" + strings.Repeat("i", 24), false},
		{"format boundary", "CUSTOM", "ghp_" + strings.Repeat("a", 20), true},
		{"short format", "CUSTOM", "ghp_" + strings.Repeat("a", 19), false},
		{"invalid format suffix", "CUSTOM", "ghp_" + strings.Repeat("a", 24) + "!", false},
		{"case-sensitive format", "CUSTOM", "GHP_" + strings.Repeat("a", 24), false},
		{"JWT format", "CUSTOM", jwt, true},
		{"short JWT segment", "CUSTOM", strings.Join([]string{"eyJ" + strings.Repeat("h", 9), "short", strings.Repeat("s", 12)}, "."), false},
		{"incomplete JWT", "CUSTOM", strings.Join([]string{"eyJ" + strings.Repeat("h", 9), strings.Repeat("p", 12)}, "."), false},
		{"embedded private PEM", "PUBLIC_KEY", string(structuredPEM), true},
		{"public PEM", "PUBLIC_KEY", pem("PUBLIC KEY"), false},
		{"certificate PEM", "CUSTOM", pem("CERTIFICATE"), false},
		{"incomplete PEM", "CUSTOM", "-----BEGIN " + "PRIVATE KEY-----", false},
		{"mismatched PEM", "CUSTOM", strings.Replace(pem("PRIVATE KEY"), "END PRIVATE", "END RSA PRIVATE", 1), false},
		{"empty private PEM", "CUSTOM", "-----BEGIN " + "PRIVATE KEY-----\n \t\n-----END PRIVATE KEY-----", false},
		{"postgres password URI", "DATABASE_URL", "postgresql://user:opaque-synthetic@example.invalid/db", true},
		{"mysql password URI", "CUSTOM", "mysql://user:opaque-synthetic@example.invalid/db", true},
		{"redis password URI", "CUSTOM", "redis://:opaque-synthetic@example.invalid:6379", true},
		{"HTTPS password URI", "CUSTOM", "https://user:opaque-synthetic@example.invalid", true},
		{"mixed-case credential scheme", "CUSTOM", "HtTpS://user:opaque-synthetic@example.invalid", true},
		{"token username URI", "CUSTOM", "https://opaque-synthetic@example.invalid", true},
		{"last authority separator", "CUSTOM", "https://user:opaque@part@example.invalid", true},
		{"malformed percent escape", "CUSTOM", "https://user:%zz@example.invalid", true},
		{"numeric port", "API_KEY", "redis://example.invalid:6379/0", false},
		{"ordinary query", "TOKEN", "https://example.invalid?mode=production", false},
		{"empty password URI", "TOKEN", "https://user:@example.invalid", false},
		{"empty userinfo URI", "TOKEN", "https://@example.invalid", false},
		{"dummy password URI", "TOKEN", "https://user:DuMmY@example.invalid", false},
		{"secret password URI", "TOKEN", "https://user:dtn_secret_synthetic@example.invalid", false},
		{"short secret password URI", "TOKEN", "https://dtns_synthetic@example.invalid", false},
		{"legacy secret password URI", "TOKEN", "https://user:rlps_synthetic@example.invalid", false},
		{"query API key", "CUSTOM", "https://example.invalid?api_key=opaque-synthetic", true},
		{"query exact key", "CUSTOM", "https://example.invalid?KEY=opaque-synthetic", true},
		{"query token", "CUSTOM", "https://example.invalid?a=1&access_token=opaque-synthetic", true},
		{"query password", "CUSTOM", "https://example.invalid?password=opaque-synthetic", true},
		{"query signature", "CUSTOM", "https://example.invalid?X-Amz-Signature=opaque-synthetic", true},
		{"query sig", "CUSTOM", "https://example.invalid?sig=opaque-synthetic", true},
		{"query format ignores name", "CUSTOM", "https://example.invalid?mode=" + "ghp_" + strings.Repeat("a", 24), true},
		{"query private PEM", "CUSTOM", "https://example.invalid?mode=" + pem("EC PRIVATE KEY"), true},
		{"query public PEM", "CUSTOM", "https://example.invalid?mode=" + pem("PUBLIC KEY"), false},
		{"query metadata", "CUSTOM", "https://example.invalid?token_ttl=3600&secret_name=service", false},
		{"query public name", "CUSTOM", "https://example.invalid?PUBLIC_KEY=ordinary&publishable-key=ordinary", false},
		{"empty query credential", "CUSTOM", "https://example.invalid?token=&password", false},
		{"dummy query credential", "CUSTOM", "https://example.invalid?token=placeholder", false},
		{"secret query credential", "CUSTOM", "https://example.invalid?token=dtn_secret_synthetic&key=dtns_synthetic&password=rlps_synthetic", false},
		{"fragment credentials ignored", "TOKEN", "https://example.invalid#token=opaque-synthetic", false},
		{"query after fragment ignored", "TOKEN", "https://example.invalid#?token=opaque-synthetic", false},
		{"short AWS identifier", "CUSTOM", "AKIA" + strings.Repeat("A1", 7), false},
		{"long AWS identifier", "CUSTOM", "ASIA" + strings.Repeat("A1", 9), false},
		{"lowercase AWS suffix", "CUSTOM", "AKIA" + strings.Repeat("a", 16), false},
		{"short Daytona format", "CUSTOM", "dtn_" + strings.Repeat("a", 31), false},
		{"invalid Daytona hex", "CUSTOM", "dtno_" + strings.Repeat("g", 32), false},
		{"short Daytona invitation", "CUSTOM", "dtni_" + strings.Repeat("a", 42), false},
		{"mixed-case metadata name", "api-key-enabled", "ordinary", false},
		{"dot metadata name", "database.password.file", "ordinary", false},
		{"query JWT format", "CUSTOM", "https://example.invalid?mode=" + jwt, true},
		{"query metadata format override", "CUSTOM", "https://example.invalid?token_file=" + "ghp_" + strings.Repeat("a", 24), true},
		{"query ASCII credential words", "CUSTOM", "https://example.invalid?CUSTOM_KEY=ordinary", false},
		{"query malformed escape credential", "CUSTOM", "https://example.invalid?token=%zz", true},
		{"query malformed escape ordinary", "TOKEN", "https://example.invalid?mode=%zz", false},
		{"query does not recurse", "TOKEN", "https://example.invalid?next=https://user:opaque-synthetic@example.invalid", false},
		{"fragment token ignored", "TOKEN", "https://example.invalid#token=" + jwt, false},
	}...)
	for _, key := range []string{
		"ACME_API_KEY", "OPENAI_API_KEY", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
		"DATABASE_PASSWORD", "DATABASE_PASS", "DB_PWD", "CLIENT_SECRET", "JWT_SIGNING_KEY", "ENCRYPTION_KEY",
		"SESSION_COOKIE", "CREDENTIALS", "API_KEY_PRIMARY", "SECRET_VALUE", "myApiKey", "myClientSecret",
		"ACCESSKEY", "privateKey", "signingKey", "encryptionKey", "masterKey", "sshKey", "AUTHORIZATION",
		"app.passwd", "app-passphrase", "APP_AUTH",
	} {
		cases = append(cases, struct {
			name, key, value string
			warn             bool
		}{"credential name " + key, key, "opaque-synthetic", true})
	}
	for _, key := range []string{
		"LOG_LEVEL", "MONKEY", "KEYBOARD_LAYOUT", "TOKENIZERS_PARALLELISM", "MAX_TOKENS", "CLIENT_ID",
		"PUBLIC_KEY", "PUBLICKEY", "SSH_PUBLIC_KEY", "STRIPE_PUBLISHABLE_KEY", "publishable.key",
		"GOOGLE_APPLICATION_CREDENTIALS_FILE",
	} {
		cases = append(cases, struct {
			name, key, value string
			warn             bool
		}{"benign name " + key, key, "ordinary", false})
	}
	for _, suffix := range []string{
		"ID", "NAME", "TYPE", "METHOD", "SCHEME", "TTL", "PATH", "FILE", "FILENAME", "DIR", "DIRECTORY",
		"URL", "URI", "ENDPOINT", "HOST", "DOMAIN", "PORT", "COUNT", "LENGTH", "SIZE", "LIMIT",
		"ENABLED", "DISABLED", "REQUIRED", "PRESENT", "EXISTS", "FORMAT", "ALGORITHM", "VERSION",
		"EXPIRY", "EXPIRES", "DURATION", "TIMEOUT", "PREFIX", "SUFFIX", "REF", "REFERENCE", "ARN",
		"POLICY", "SECURE", "HTTPONLY", "SAMESITE",
	} {
		cases = append(cases, struct {
			name, key, value string
			warn             bool
		}{"metadata " + suffix, "TOKEN_" + suffix, "ordinary", false})
	}
	for _, prefix := range []string{"AKIA", "ASIA"} {
		cases = append(cases, struct {
			name, key, value string
			warn             bool
		}{"AWS identifier " + prefix, "CUSTOM", prefix + strings.Repeat("A1", 8), true})
	}
	for _, prefix := range []string{"dtn_", "dtno_", "dtnv_"} {
		for _, size := range []int{32, 64} {
			cases = append(cases, struct {
				name, key, value string
				warn             bool
			}{"Daytona format " + prefix + strings.Repeat("x", size), "CUSTOM", prefix + strings.Repeat("a", size), true})
		}
	}
	cases = append(cases, struct {
		name, key, value string
		warn             bool
	}{"Daytona invitation", "CUSTOM", "dtni_" + strings.Repeat("a", 43), true})
	for _, label := range []string{"PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY", "DSA PRIVATE KEY", "OPENSSH PRIVATE KEY", "ENCRYPTED PRIVATE KEY", "PGP PRIVATE KEY BLOCK"} {
		cases = append(cases, struct {
			name, key, value string
			warn             bool
		}{"private PEM " + label, "CUSTOM", pem(label), true})
	}
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /env": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
	})
	var logged bytes.Buffer
	sandbox := rawCredentialTestSandbox(t, fake, slog.New(slog.NewJSONHandler(&logged, nil)))
	requestCount := 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logged.Reset()
			requestCount++
			env := map[string]string{tc.key: tc.value}
			before := maps.Clone(env)

			require.NoError(t, sandbox.UpdateEnv(t.Context(), env, nil))

			warnings := 0
			if tc.warn {
				warnings = 1
			}
			requireRawCredentialWarnings(t, logged.String(), warnings)
			require.Equal(t, before, env)
			requests := fake.requests()
			require.Len(t, requests, requestCount)
			var body struct{ Env map[string]string }
			require.NoError(t, json.Unmarshal(requests[requestCount-1].Body, &body))
			require.Equal(t, before, body.Env)
		})
	}
}

func TestRawCredentialWarningFollowsValidation(t *testing.T) {
	for _, operation := range []string{"create resources", "create attachments", "update name", "update value", "update unset", "process", "exec", "session", "pty", "context", "code"} {
		t.Run(operation, func(t *testing.T) {
			fake := newFakeServer(t, nil)
			var logged bytes.Buffer
			sandbox := rawCredentialTestSandbox(t, fake, slog.New(slog.NewJSONHandler(&logged, nil)))
			env := map[string]string{"ANTHROPIC_API_KEY": "opaque-synthetic"}
			var err error
			switch operation {
			case "create resources":
				_, err = sandbox.client.Create(t.Context(), "image", &CreateOptions{Env: env, CPUArch: "invalid"})
			case "create attachments":
				_, err = sandbox.client.Create(t.Context(), "image", &CreateOptions{Env: env, Secrets: []string{""}})
			case "update name":
				env["BAD=NAME"] = "value"
				err = sandbox.UpdateEnv(t.Context(), env, nil)
			case "update value":
				env["OTHER"] = "value\x00"
				err = sandbox.UpdateEnv(t.Context(), env, nil)
			case "update unset":
				err = sandbox.UpdateEnv(t.Context(), env, &UpdateEnvOptions{Unset: []string{"BAD=NAME"}})
			case "process":
				_, err = sandbox.Process().StartArgs(t.Context(), []string{""}, &ProcessStartOptions{Env: env})
			case "exec":
				_, err = sandbox.Exec(t.Context(), "true", &ExecOptions{Env: env, Timeout: -1})
			case "session":
				_, err = sandbox.Process().CreateSession(t.Context(), &CreateSessionOptions{Env: env, Tag: "!"})
			case "pty":
				_, err = sandbox.PTY().Start(t.Context(), "", &PTYOptions{Env: env, Terminal: &TerminalSize{Cols: 0, Rows: 1}})
			case "context":
				_, err = sandbox.Interpreter().CreateContext(t.Context(), "python", &CreateInterpreterContextOptions{Env: env, ContextID: ".."})
			case "code":
				_, err = sandbox.RunCode(t.Context(), "1", &RunCodeOptions{Env: env, ContextID: "chosen", Language: "python"})
			}
			require.ErrorIs(t, err, ErrBadRequest)
			requireRawCredentialWarnings(t, logged.String(), 0)
			require.Empty(t, fake.requests())
		})
	}
}
