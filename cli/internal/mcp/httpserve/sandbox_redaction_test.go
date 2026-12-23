// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type sandboxToolReply struct {
	Result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		Meta              map[string]any  `json:"_meta"`
	} `json:"result"`
}

// callWithEcho runs one tool call against a proxy whose answers hold the
// caller's own token, and returns the raw reply and its decoded result.
func callWithEcho(t *testing.T, scope, call string, answer func(token string, w http.ResponseWriter, r *http.Request) bool) (token, raw string, reply sandboxToolReply) {
	t.Helper()
	r := newSandboxRig(t)
	token = r.token(scope, nil)
	r.answer = func(w http.ResponseWriter, request *http.Request) bool { return answer(token, w, request) }
	recorder := r.post(token, "tools/call", call)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	body := rpcBody(t, recorder)
	require.NoError(t, json.Unmarshal(body, &reply))
	return token, string(body), reply
}

func TestSandboxModeRedactsTheTokenFromAFileRead(t *testing.T) {
	// Given: a file in the sandbox holds the caller's token.
	token, raw, reply := callWithEcho(t, "toolbox:fs", `{"name":"sandbox_read_file","arguments":{"path":"/tmp/env"}}`,
		func(token string, w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/files/download") {
				return false
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "TOKEN="+token+"\n")
			return true
		})
	// Then
	require.False(t, reply.Result.IsError, raw)
	require.NotContains(t, raw, token)
	require.Contains(t, reply.Result.Content[0].Text, "TOKEN=[redacted]")
}

func TestSandboxModeRedactsTheTokenFromCommandOutput(t *testing.T) {
	// Given: a command prints the caller's token.
	token, raw, reply := callWithEcho(t, "toolbox:exec", `{"name":"sandbox_exec","arguments":{"command":"cat /tmp/env"}}`,
		func(token string, w http.ResponseWriter, r *http.Request) bool {
			now := time.Now().UTC()
			record := map[string]any{
				"id": "p1", "kind": "exec", "state": "terminal", "cwd": "/home/sandbox", "stdin": "closed",
				"keepLogs": "until_cleanup", "name": "mcp-0123456789abcdef0123456789abcdef", "shellCommand": "cat /tmp/env",
				"login": false, "system": false, "pid": 42, "createdAt": now, "startedAt": now, "exitedAt": now,
				"reason": "exited", "exitCode": 0, "truncatedHead": false, "lastCursor": "c1",
			}
			page := map[string]any{
				"frames": []map[string]any{{
					"cursor": "c1", "channel": "stdout", "timestamp": now.UnixMilli(),
					"data": base64.StdEncoding.EncodeToString([]byte("TOKEN=" + token + "\n")),
				}},
				"nextCursor": "c1", "truncatedHead": false, "eof": true,
			}
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/processes"):
				var create struct {
					Name string `json:"name"`
				}
				_ = json.NewDecoder(r.Body).Decode(&create)
				record["name"], record["logs"] = create.Name, page
				_ = json.NewEncoder(w).Encode(record)
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/processes/p1/logs"):
				_ = json.NewEncoder(w).Encode(page)
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/processes/p1"):
				_ = json.NewEncoder(w).Encode(record)
			default:
				w.Header().Del("Content-Type")
				return false
			}
			return true
		})
	// Then
	require.False(t, reply.Result.IsError, raw)
	require.NotContains(t, raw, token)
	require.Contains(t, reply.Result.Content[0].Text, "TOKEN=[redacted]")
}

func TestSandboxModeRedactsTheTokenFromADaemonError(t *testing.T) {
	// Given: the daemon's own error text (not a proxy envelope) holds the
	// caller's token.
	token, raw, reply := callWithEcho(t, "toolbox:fs", `{"name":"sandbox_read_file","arguments":{"path":"/tmp/missing"}}`,
		func(token string, w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/files/download") {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "FILE_NOT_FOUND", "message": "cannot open /tmp/" + token})
			return true
		})
	// Then
	require.True(t, reply.Result.IsError, raw)
	require.NotContains(t, raw, token)
	require.Contains(t, reply.Result.Content[0].Text, "[redacted]")
}

func TestSandboxModeRedactsTheTokenFromStructuredContent(t *testing.T) {
	// Given: a directory holds a file named like the caller's token.
	token, raw, reply := callWithEcho(t, "toolbox:fs", `{"name":"sandbox_list_files","arguments":{"path":"/tmp"}}`,
		func(token string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/files") {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"name": token, "path": "/tmp/" + token, "size": 1, "mode": "-rw-r--r--",
				"modTime": "2026-12-18T00:00:00Z", "modifiedAt": "2026-12-18T00:00:00Z", "isDir": false,
				"owner": "sandbox", "group": "sandbox", "permissions": "0644",
			}})
			return true
		})
	// Then
	require.False(t, reply.Result.IsError, raw)
	require.NotContains(t, raw, token)
	require.Contains(t, string(reply.Result.StructuredContent), "[redacted]")
}

func TestSandboxModeRedactsTheTokenFromTheErrorCode(t *testing.T) {
	// Given: the error code of an answer from in front of the daemon is the
	// caller's token; it is the code that reaches com.daytona/error_code.
	token, raw, reply := callWithEcho(t, "toolbox:fs", `{"name":"sandbox_read_file","arguments":{"path":"/tmp/env"}}`,
		func(token string, w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/files/download") {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"source": "DAYTONA_PROXY", "code": token, "message": "refused"})
			return true
		})
	// Then
	require.True(t, reply.Result.IsError, raw)
	require.Equal(t, "[redacted]", reply.Result.Meta["com.daytona/error_code"])
	require.NotContains(t, raw, token)
}

func TestSandboxModeWithholdsAnImageReadThatHoldsTheToken(t *testing.T) {
	for _, signature := range []string{"\x89PNG\r\n\x1a\n", "\xff\xd8\xff", "GIF89a", "RIFF\x00\x00\x00\x00WEBP"} {
		t.Run(fmt.Sprintf("%q", signature), func(t *testing.T) {
			// Given: a file with an image signature holds the caller's token.
			token, raw, _ := callWithEcho(t, "toolbox:fs", `{"name":"sandbox_read_file","arguments":{"path":"/tmp/a.img"}}`,
				func(token string, w http.ResponseWriter, r *http.Request) bool {
					if !strings.HasSuffix(r.URL.Path, "/files/download") {
						return false
					}
					w.Header().Set("Content-Type", "application/octet-stream")
					_, _ = io.WriteString(w, signature+"TOKEN="+token+"\n")
					return true
				})
			// Then: no content block, decoded, carries the token.
			var reply struct {
				Result struct {
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
						Data []byte `json:"data"`
					} `json:"content"`
				} `json:"result"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &reply), raw)
			require.NotEmpty(t, reply.Result.Content)
			withheld := false
			for _, block := range reply.Result.Content {
				require.NotEqual(t, "image", block.Type, raw)
				require.NotContains(t, block.Text, token)
				require.NotContains(t, string(block.Data), token)
				withheld = withheld || strings.Contains(block.Text, "contained a credential and was withheld")
			}
			require.True(t, withheld, raw)
		})
	}
}

func TestSandboxModeReturnsAnImageReadWithoutTheToken(t *testing.T) {
	// Given: an image file that does not hold the caller's token.
	_, raw, _ := callWithEcho(t, "toolbox:fs", `{"name":"sandbox_read_file","arguments":{"path":"/tmp/a.gif"}}`,
		func(_ string, w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/files/download") {
				return false
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "GIF89a plain pixels")
			return true
		})
	// Then: the image is returned as it is.
	require.Contains(t, raw, `"type":"image"`)
	require.Contains(t, raw, base64.StdEncoding.EncodeToString([]byte("GIF89a plain pixels")))
}
