// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/require"
)

type heldImageWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	finish  chan struct{}
	once    sync.Once
}

func (w *heldImageWriter) Write(body []byte) (int, error) {
	if bytes.Contains(body, []byte(`"type":"image"`)) {
		w.once.Do(func() { close(w.entered); <-w.finish })
	}
	return w.ResponseRecorder.Write(body)
}

func imageProxy(t *testing.T, daemon *sandboxtest.Daemon) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Daytona-Relay") != "" || r.Header.Get("X-Daytona-Client-IP") != "" {
			t.Error("relay headers reached toolbox proxy")
		}
		forward := r.Clone(r.Context())
		target := *r.URL
		target.Path = strings.TrimPrefix(target.Path, "/proxy/s1")
		target.RawPath = ""
		forward.URL, forward.RequestURI = &target, ""
		response, err := daemon.Do(r.Context(), forward, 64<<20, sandboxtools.DoOptions{})
		if err != nil {
			http.Error(w, "daemon unavailable", http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		for name, values := range response.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.StatusCode)
		if _, err := io.Copy(w, response.Body); err != nil && r.Context().Err() == nil {
			t.Error(err)
		}
	}
}

func TestImageResultSlotIsHeldUntilHTTPStreamFinishes(t *testing.T) {
	// Given: seven images are held by other clients; the eighth is a real tool
	// response whose HTTP writer remains blocked on its final SSE event.
	daemon := sandboxtest.New(t)
	daemon.PutFile("/image", []byte("\x89PNG\r\n\x1a\n"))
	proxy := imageProxy(t, daemon)
	handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api-keys/current":
			keyAPI(w, r)
		case r.URL.Path == "/sandboxes/s1":
			fmt.Fprintf(w, `{"id":"s1","class":"linux","status":"running","region_id":"r","toolbox_proxy_url":"http://%s/proxy"}`, r.Host)
		case r.URL.Path == "/sandboxes/s1/access-token":
			fmt.Fprintf(w, `{"access_token":"sandbox-fixture","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case strings.HasPrefix(r.URL.Path, "/proxy/s1/"):
			proxy.ServeHTTP(w, r)
		default:
			t.Errorf("unexpected upstream request: %s", r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	env := sandboxtools.Env{Daemon: daemon, Grant: sandboxtools.Grant{FS: true}}
	args := json.RawMessage(`{"path":"/image"}`)
	for range 7 {
		result := sandboxtools.Run(t.Context(), handler.state, env, "sandbox_read_file", args, nil)
		require.False(t, result.Tool.IsError)
		defer result.Release()
	}
	writer := &heldImageWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), finish: make(chan struct{})}
	finish := sync.OnceFunc(func() { close(writer.finish) })
	defer finish()
	done := make(chan struct{})
	go func() {
		defer close(done)
		request := toolRequest("https://mcp.example/mcp", "sandbox_read_file", `{"sandbox":"s1","path":"/image"}`).WithContext(t.Context())
		handler.ServeHTTP(writer, request)
	}()
	select {
	case <-writer.entered:
	case <-done:
		t.Fatalf("image response was not streamed: %s", writer.Body.String())
	case <-time.After(10 * time.Second):
		t.Fatal("image response did not arrive")
	}
	// When: another image exhausts its explicit wait budget while the eighth
	// result is still being transmitted, then transmission is allowed to finish.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	blocked := sandboxtools.Run(ctx, handler.state, env, "sandbox_read_file", args, nil)
	defer blocked.Release()
	finish()
	<-done
	// Then: the slot was unavailable during the write and is reusable afterwards.
	require.True(t, blocked.Tool.IsError)
	require.Equal(t, "SERVICE_UNAVAILABLE", blocked.Code)
	require.Equal(t, "no", writer.Header().Get("X-Accel-Buffering"))
	freshCtx, freshCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer freshCancel()
	fresh := sandboxtools.Run(freshCtx, handler.state, env, "sandbox_read_file", args, nil)
	defer fresh.Release()
	require.False(t, fresh.Tool.IsError)
}
