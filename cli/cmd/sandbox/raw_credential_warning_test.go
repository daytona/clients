// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package sandbox

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	apiclient "github.com/daytona/clients/api-client-go"
	"github.com/daytona/clients/cli/config"
	"github.com/spf13/pflag"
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

func TestCreateCmdRawCredentialWarning(t *testing.T) {
	raw := strings.Join([]string{"sk", "ant", "fixture"}, "-")
	customName := strings.Join([]string{"sk", "or", "v1", "fixture-name"}, "-")
	requests := make(chan apiclient.CreateSandbox, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/sandbox":
			var req apiclient.CreateSandbox
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode create request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			requests <- req
			_ = json.NewEncoder(w).Encode(apiclient.Sandbox{
				Id: "sandbox-1", OrganizationId: "org-test", Name: "sandbox-1", User: "user",
				Env: map[string]string{}, Labels: map[string]string{}, Target: "us",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/sandbox/sandbox-1/ports/22222/preview-url":
			_ = json.NewEncoder(w).Encode(apiclient.PortPreviewUrl{Url: "https://preview.example.test"})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	configDir := t.TempDir()
	t.Setenv("DAYTONA_CONFIG_DIR", configDir)
	t.Setenv(config.DAYTONA_API_URL_ENV_VAR, server.URL+"/api")
	t.Setenv(config.DAYTONA_API_KEY_ENV_VAR, "fixture-api-key")
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []credentialWarningCase{
		{"multiple redacted credentials", map[string]string{"ANTHROPIC_API_KEY": " " + raw + " ", customName: raw}, true},
		{"labels are not environment", nil, false},
		{"blank", map[string]string{"API_KEY": " \t\n "}, false},
		{"dummy", map[string]string{"PASSWORD": "ChAnGeMe"}, false},
		{"Secret placeholders", map[string]string{"API_KEY": " dtn_secret_fixture ", "SECRET": "dtns_fixture", "TOKEN": "rlps_fixture"}, false},
		{"paths", map[string]string{"API_KEY": "/run/token", "PASSWORD": `C:\token`, "SECRET": `\\server\share\token`}, false},
		{"old custom prefix", map[string]string{"CUSTOM": raw}, true},
		{"bare prefix", map[string]string{"CUSTOM": strings.Join([]string{"sk", "ant", ""}, "-")}, false},
	}
	for _, tc := range append(cases, genericCredentialWarningCases()...) {
		t.Run(tc.name, func(t *testing.T) {
			originalEnv, originalLabels := envFlag, labelsFlag
			originalOut, originalErr := SandboxCmd.OutOrStdout(), SandboxCmd.ErrOrStderr()
			changedFlags := map[*pflag.Flag]bool{}
			CreateCmd.Flags().VisitAll(func(flag *pflag.Flag) {
				changedFlags[flag] = flag.Changed
				flag.Changed = false
			})
			var restoredFlags []func()
			for _, name := range []string{"env", "label"} {
				flag := CreateCmd.Flags().Lookup(name)
				originalValue, originalChanged := flag.Value, flag.Changed
				isolated := pflag.NewFlagSet("credential-warning", pflag.ContinueOnError)
				if name == "env" {
					isolated.StringArrayVar(&envFlag, name, nil, flag.Usage)
				} else {
					isolated.StringArrayVar(&labelsFlag, name, nil, flag.Usage)
				}
				flag.Value, flag.Changed = isolated.Lookup(name).Value, false
				restoredFlags = append(restoredFlags, func() { flag.Value, flag.Changed = originalValue, originalChanged })
			}
			t.Cleanup(func() {
				for _, restore := range restoredFlags {
					restore()
				}
				for flag, changed := range changedFlags {
					flag.Changed = changed
				}
				envFlag, labelsFlag = originalEnv, originalLabels
				SandboxCmd.SetArgs(nil)
				SandboxCmd.SetOut(originalOut)
				SandboxCmd.SetErr(originalErr)
			})
			var stdout, stderr bytes.Buffer
			SandboxCmd.SetOut(&stdout)
			SandboxCmd.SetErr(&stderr)
			args := []string{"create", "--label", "OPENROUTER_API_KEY=" + raw}
			for name, value := range tc.env {
				args = append(args, "--env", name+"="+value)
			}
			SandboxCmd.SetArgs(args)
			processStdout, err := os.CreateTemp(t.TempDir(), "stdout-*")
			if err != nil {
				t.Fatal(err)
			}
			oldStdout := os.Stdout
			os.Stdout = processStdout
			t.Cleanup(func() { os.Stdout = oldStdout; _ = processStdout.Close() })
			if err := SandboxCmd.Execute(); err != nil {
				t.Fatalf("create failed: %v", err)
			}
			if _, err := processStdout.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			actualStdout, err := io.ReadAll(processStdout)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case req := <-requests:
				if !reflect.DeepEqual(tc.env, req.GetEnv()) {
					t.Fatalf("create env changed: got %v, want %v", req.GetEnv(), tc.env)
				}
			default:
				t.Fatal("create request was not sent")
			}
			wantWarning := ""
			if tc.warns {
				wantWarning = credentialWarningLine
			}
			if stderr.String() != wantWarning {
				t.Fatalf("stderr = %q, want redacted warning %q", stderr.String(), wantWarning)
			}
			combinedStdout := stdout.String() + string(actualStdout)
			for _, forbidden := range []string{raw, customName, "Warning:", "ANTHROPIC_API_KEY", "OPENROUTER_API_KEY"} {
				if strings.Contains(combinedStdout, forbidden) {
					t.Fatalf("stdout disclosed %q", forbidden)
				}
			}
			for name, value := range tc.env {
				if strings.Contains(combinedStdout, name) || (value != "" && strings.Contains(combinedStdout, value)) {
					t.Fatal("stdout disclosed environment")
				}
			}
			if !strings.Contains(combinedStdout, "Sandbox 'sandbox-1' created successfully") {
				t.Fatalf("successful create result missing: %q", combinedStdout)
			}
		})
	}
}
