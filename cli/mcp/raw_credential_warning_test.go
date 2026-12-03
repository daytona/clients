// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	apiclient "github.com/daytona/clients/api-client-go"
	"github.com/daytona/clients/cli/config"
	mcpserver "github.com/mark3labs/mcp-go/server"
	log "github.com/sirupsen/logrus"
)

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

type mcpCredentialWarningCase struct {
	name     string
	env      map[string]string
	labels   map[string]string
	warns    bool
	reuse    bool
	invalid  bool
	redacted []string
}

func TestMCPCreateRawCredentialWarnings(t *testing.T) {
	anthropic := strings.Join([]string{"sk", "ant", "fixture"}, "-")
	openrouter := strings.Join([]string{"sk", "or", "v1", "fixture"}, "-")
	customName := anthropic + "-name"
	genericSentinel := strings.Join([]string{"mcp", "generic", "secret", "redaction", "sentinel"}, "-")
	uriSentinel := strings.Join([]string{"mcp", "uri", "password", "redaction", "sentinel"}, "-")
	pemSentinel := strings.Join([]string{"mcp", "private", "body", "redaction", "sentinel"}, "-")
	private := strings.Join([]string{"-----BEGIN " + "PRIVATE KEY-----", pemSentinel, "-----END " + "PRIVATE KEY-----"}, "\n")
	cases := []mcpCredentialWarningCase{
		{name: "anthropic key", env: map[string]string{"ANTHROPIC_API_KEY": " opaque-fixture "}, warns: true},
		{name: "anthropic token case insensitive", env: map[string]string{"anthropic_auth_token": "opaque-fixture"}, warns: true},
		{name: "claude oauth jwt", env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "header.payload.signature"}, warns: true},
		{name: "openrouter key", env: map[string]string{"OpenRouter_Api_Key": "opaque-fixture"}, warns: true},
		{name: "anthropic custom name", env: map[string]string{"CUSTOM_PROVIDER": " " + anthropic + " "}, warns: true},
		{name: "openrouter custom name", env: map[string]string{"CUSTOM_PROVIDER": openrouter}, warns: true},
		{name: "multiple redacted matches", env: map[string]string{customName: openrouter, "ANTHROPIC_API_KEY": anthropic}, warns: true},
		{name: "prefixed provider name", env: map[string]string{"MY_ANTHROPIC_API_KEY": "opaque-fixture"}, warns: true},
		{name: "blank and ordinary", env: map[string]string{"ANTHROPIC_API_KEY": "", "CLAUDE_CODE_OAUTH_TOKEN": " \t\n ", "MODE": "production"}},
		{name: "secret placeholders", env: map[string]string{"ANTHROPIC_API_KEY": " dtn_secret_fixture ", "ANTHROPIC_AUTH_TOKEN": " dtns_fixture ", "OPENROUTER_API_KEY": " rlps_fixture "}},
		{name: "dummy values", env: map[string]string{"ANTHROPIC_API_KEY": " TeSt ", "ANTHROPIC_AUTH_TOKEN": "DUMMY", "CLAUDE_CODE_OAUTH_TOKEN": "placeholder", "OPENROUTER_API_KEY": "YOUR-API-KEY"}},
		{name: "other dummy values", env: map[string]string{"ANTHROPIC_API_KEY": "your_api_key", "OPENROUTER_API_KEY": "ChangeMe"}},
		{name: "urls and paths", env: map[string]string{"ANTHROPIC_API_KEY": "http://example.test/token", "ANTHROPIC_AUTH_TOKEN": "https://example.test/token", "CLAUDE_CODE_OAUTH_TOKEN": "/run/token", "OPENROUTER_API_KEY": "./token"}},
		{name: "case-insensitive url schemes", env: map[string]string{"ANTHROPIC_API_KEY": "HTTP://example.test/token", "ANTHROPIC_AUTH_TOKEN": "hTtP://example.test/token", "CLAUDE_CODE_OAUTH_TOKEN": " HTTPS://example.test/token ", "OPENROUTER_API_KEY": "hTtPs://example.test/token"}},
		{name: "more paths", env: map[string]string{"ANTHROPIC_API_KEY": "../token", "ANTHROPIC_AUTH_TOKEN": "~/token", "CLAUDE_CODE_OAUTH_TOKEN": `C:\provider-token`, "OPENROUTER_API_KEY": "z:/provider-token"}},
		{name: "windows backslash paths", env: map[string]string{"ANTHROPIC_API_KEY": `\\server\share\token`, "ANTHROPIC_AUTH_TOKEN": `.\token`, "CLAUDE_CODE_OAUTH_TOKEN": `..\token`, "OPENROUTER_API_KEY": `~\token`}},
		{name: "windows rooted path", env: map[string]string{"ANTHROPIC_API_KEY": `\token`}},
		{name: "bare prefixes", env: map[string]string{"CUSTOM_A": strings.Join([]string{"sk", "ant", ""}, "-"), "CUSTOM_B": strings.Join([]string{"sk", "or", "v1", ""}, "-")}},
		{name: "labels are not environment", labels: map[string]string{"ANTHROPIC_API_KEY": anthropic}},
		{name: "reused sandbox ignores create environment", env: map[string]string{"ANTHROPIC_API_KEY": anthropic}, reuse: true},
		{name: "validation precedes warning", env: map[string]string{"ANTHROPIC_API_KEY": anthropic}, invalid: true},
		{
			name: "generic credential redaction sentinels",
			env: map[string]string{
				"PAYMENTS_CLIENT_SECRET": genericSentinel,
				"DATABASE_URL":           "postgresql://user:" + uriSentinel + "@db.example.test/app",
				"PUBLIC_KEY":             private,
			},
			warns: true, redacted: []string{genericSentinel, uriSentinel, pemSentinel},
		},
	}
	for _, tc := range genericCredentialWarningCases() {
		cases = append(cases, mcpCredentialWarningCase{name: tc.name, env: tc.env, warns: tc.warns})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requestMu sync.Mutex
			var requestCount int
			var requests []apiclient.CreateSandbox
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestMu.Lock()
				defer requestMu.Unlock()
				requestCount++
				w.Header().Set("Content-Type", "application/json")
				if tc.reuse && r.Method == http.MethodGet && r.URL.Path == "/api/sandbox/sandbox-1" {
					_ = json.NewEncoder(w).Encode(apiclient.Sandbox{Id: "sandbox-1", State: apiclient.SANDBOXSTATE_STARTED.Ptr()})
					return
				}
				if tc.invalid || r.Method != http.MethodPost || r.URL.Path != "/api/sandbox" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				var req apiclient.CreateSandbox
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("decode request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				requests = append(requests, req)
				_ = json.NewEncoder(w).Encode(apiclient.Sandbox{
					Id: "sandbox-1", OrganizationId: "org-test", Name: "sandbox-1", User: "user",
					Env: map[string]string{}, Labels: map[string]string{}, Target: "us",
				})
			}))
			t.Cleanup(server.Close)
			configDir := t.TempDir()
			t.Setenv("DAYTONA_CONFIG_DIR", configDir)
			t.Setenv(config.DAYTONA_API_URL_ENV_VAR, server.URL+"/api")
			t.Setenv(config.DAYTONA_API_KEY_ENV_VAR, "fixture-api-key")
			if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			previousLogOutput := log.StandardLogger().Out
			log.SetOutput(&stderr)
			t.Cleanup(func() { log.SetOutput(previousLogOutput) })
			processStdout, err := os.CreateTemp(t.TempDir(), "stdout-*")
			if err != nil {
				t.Fatal(err)
			}
			previousStdout := os.Stdout
			os.Stdout = processStdout
			t.Cleanup(func() { os.Stdout = previousStdout; _ = processStdout.Close() })
			arguments := map[string]any{}
			if tc.env != nil {
				arguments["env"] = tc.env
			}
			if tc.labels != nil {
				arguments["labels"] = tc.labels
			}
			if tc.reuse {
				arguments["id"] = "sandbox-1"
			}
			if tc.invalid {
				arguments["queueTimeout"] = 0
			}
			call, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": "create_sandbox", "arguments": arguments}})
			if err != nil {
				t.Fatal(err)
			}
			input := strings.Join([]string{
				`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"stdio-test","version":"test"}}}`,
				`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`,
				string(call),
			}, "\n") + "\n"
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			srv := NewDaytonaMCPServer()
			stdio := mcpserver.NewStdioServer(&srv.MCPServer)
			if err := stdio.Listen(ctx, strings.NewReader(input), &stdout); err != nil {
				t.Fatalf("stdio Listen: %v", err)
			}
			server.Close()
			if _, err := processStdout.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			unframedStdout, err := io.ReadAll(processStdout)
			if err != nil {
				t.Fatal(err)
			}
			if len(unframedStdout) != 0 {
				t.Fatalf("unframed MCP stdout: %q", unframedStdout)
			}
			responseCounts := map[int]int{}
			for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
				var response struct {
					JSONRPC string           `json:"jsonrpc"`
					ID      int              `json:"id"`
					Error   *json.RawMessage `json:"error"`
					Result  json.RawMessage  `json:"result"`
				}
				decoder := json.NewDecoder(strings.NewReader(line))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&response); err != nil {
					t.Fatalf("invalid JSON-RPC stdout %q: %v", line, err)
				}
				if err := decoder.Decode(&struct{}{}); err != io.EOF {
					t.Fatalf("trailing JSON-RPC stdout: %q", line)
				}
				if response.JSONRPC != "2.0" || (response.ID != 1 && response.ID != 2) {
					t.Fatalf("unexpected JSON-RPC envelope: %s", line)
				}
				responseCounts[response.ID]++
				if (response.Error != nil) == (len(response.Result) != 0) {
					t.Fatalf("JSON-RPC response must contain exactly one result or error: %s", line)
				}
				if response.ID == 1 {
					if response.Error != nil || len(response.Result) == 0 || response.Result[0] != '{' {
						t.Fatalf("unexpected initialize response: %s", line)
					}
					continue
				}
				var result struct {
					IsError bool `json:"isError"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				}
				if len(response.Result) != 0 {
					decoder := json.NewDecoder(bytes.NewReader(response.Result))
					decoder.DisallowUnknownFields()
					if err := decoder.Decode(&result); err != nil {
						t.Fatalf("invalid tool result: %s: %v", line, err)
					}
				}
				if tc.invalid {
					if response.Error == nil && !result.IsError {
						t.Fatalf("invalid input succeeded: %s", line)
					}
					continue
				}
				want := "Created new sandbox sandbox-1"
				if tc.reuse {
					want = "Reusing existing sandbox sandbox-1"
				}
				if response.Error != nil || result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" || result.Content[0].Text != want {
					t.Fatalf("unexpected tool response: %s", line)
				}
			}
			if responseCounts[1] != 1 || responseCounts[2] != 1 {
				t.Fatalf("JSON-RPC response counts = %v, want one initialize and one tools/call response", responseCounts)
			}
			wantRequests := 1
			if tc.invalid {
				wantRequests = 0
			}
			if requestCount != wantRequests {
				t.Fatalf("HTTP request count = %d, want %d", requestCount, wantRequests)
			}
			if !tc.reuse && !tc.invalid {
				if len(requests) != 1 {
					t.Fatalf("create request count = %d, want 1", len(requests))
				}
				if !reflect.DeepEqual(tc.env, requests[0].GetEnv()) {
					t.Fatalf("environment changed: got %v, want %v", requests[0].GetEnv(), tc.env)
				}
				if !reflect.DeepEqual(tc.labels, requests[0].GetLabels()) {
					t.Fatalf("labels changed: got %v, want %v", requests[0].GetLabels(), tc.labels)
				}
			} else if len(requests) != 0 {
				t.Fatal("create request sent for reused sandbox or invalid input")
			}
			warning := "Warning: A sandbox environment variable may contain a raw API key, token, password, or other secret. Raw environment values are readable by sandbox code and may be persisted. Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. https://www.daytona.io/docs/en/secrets/"
			wantWarning := ""
			if tc.warns {
				wantWarning = warning + "\n"
			}
			var warningOutput strings.Builder
			for _, line := range strings.SplitAfter(stderr.String(), "\n") {
				if strings.HasPrefix(line, "Warning:") {
					warningOutput.WriteString(line)
				}
			}
			if warningOutput.String() != wantWarning {
				t.Fatalf("warning output = %q, want %q", warningOutput.String(), wantWarning)
			}
			for _, forbidden := range []string{anthropic, openrouter, customName, "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENROUTER_API_KEY", "CUSTOM_PROVIDER"} {
				if strings.Contains(stdout.String()+stderr.String(), forbidden) {
					t.Fatalf("output disclosed %q", forbidden)
				}
			}
			output := stdout.String() + stderr.String()
			for name, value := range tc.env {
				if strings.Contains(output, name) || (tc.warns && value != "" && strings.Contains(output, value)) {
					t.Fatal("output disclosed credential environment")
				}
			}
			for _, sentinel := range tc.redacted {
				if strings.Contains(output, sentinel) {
					t.Fatal("output disclosed credential sentinel")
				}
			}
		})
	}
}
