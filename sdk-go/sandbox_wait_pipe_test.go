// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

// pipeAPI serves the ticket mint, the events socket (over net.Pipe, whose
// waits take part in synctest's virtual time) and sandbox reads in memory.
// The socket answers every subscribed id at once with a booting snapshot.
type pipeAPI struct {
	t  *testing.T
	mu sync.Mutex
	// reads counts the sandbox ids read over HTTP (batched or plain).
	reads     int
	upgrades  int
	subscribe int
	// connections is closed by dropConnection: the open socket ends.
	connections chan struct{}
	// hangUpgrades makes every upgrade after the first block until the
	// request ends (a reconnect that hangs).
	hangUpgrades bool
}

func newPipeAPI(t *testing.T) *pipeAPI {
	return &pipeAPI{t: t, connections: make(chan struct{})}
}

type pipeHijack struct {
	*httptest.ResponseRecorder
	conn  net.Conn
	ready chan struct{}
}

func (w *pipeHijack) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	close(w.ready)
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

func (a *pipeAPI) dropConnection() {
	a.mu.Lock()
	defer a.mu.Unlock()
	close(a.connections)
	a.connections = make(chan struct{})
}

func (a *pipeAPI) readCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reads
}

func (a *pipeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/ticket"):
		return a.respond(r, map[string]string{"ticket": "test-ticket"})
	case strings.HasPrefix(r.URL.Path, "/events/"):
		a.mu.Lock()
		a.upgrades++
		hang := a.hangUpgrades && a.upgrades > 1
		dropped := a.connections
		a.mu.Unlock()
		if hang {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		left, right := net.Pipe()
		w := &pipeHijack{httptest.NewRecorder(), right, make(chan struct{})}
		// The socket outlives the upgrade request: it ends with the test.
		go a.socket(a.t.Context(), w, r, dropped) //nolint:contextcheck // the test's lifetime, not the request's

		<-w.ready
		response := w.Result()
		response.Body = left
		return response, nil
	}
	ids := strings.Split(r.URL.Query().Get("ids"), ",")
	if r.URL.Path != "/sandboxes/batch-wait" {
		ids = []string{strings.TrimPrefix(r.URL.Path, "/sandboxes/")}
	}
	a.mu.Lock()
	a.reads += len(ids)
	a.mu.Unlock()
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		item := sandboxFixture(id)
		item["status"] = "booting"
		items = append(items, item)
	}
	if r.URL.Path != "/sandboxes/batch-wait" {
		return a.respond(r, items[0])
	}
	return a.respond(r, map[string]any{"sandboxes": items})
}

func (a *pipeAPI) respond(r *http.Request, body any) (*http.Response, error) {
	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "application/json")
	writeJSON(a.t, w, body)
	if r.Context().Err() != nil {
		return nil, r.Context().Err()
	}
	return w.Result(), nil
}

func (a *pipeAPI) socket(parent context.Context, w *pipeHijack, r *http.Request, dropped <-chan struct{}) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"daytona.events.v1"}})
	if err != nil {
		return
	}
	defer closeEventsTestSocket(a.t, conn)
	conn.SetReadLimit(1 << 20)
	// The reader stays independent of the writer: an unbuffered net.Pipe
	// would otherwise deadlock where TCP does not.
	out := make(chan []byte, 1<<16)
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-dropped:
				return
			case payload := <-out:
				if conn.Write(ctx, websocket.MessageText, payload) != nil {
					return
				}
			}
		}
	}()
	version := 0
	for {
		_, data, readErr := conn.Read(ctx)
		if readErr != nil {
			return
		}
		var frame struct {
			Type string `json:"type"`
			IDs  []struct {
				ID string `json:"id"`
			} `json:"ids"`
		}
		if json.Unmarshal(data, &frame) != nil {
			continue
		}
		switch frame.Type {
		case "subscribe":
			a.mu.Lock()
			a.subscribe++
			a.mu.Unlock()
			version++
			for _, entry := range frame.IDs {
				out <- fmt.Appendf(nil, `{"type":"snapshot","id":%q,"status":"booting","version":%d}`, entry.ID, version)
			}
		case "ping":
			out <- []byte(`{"type":"pong"}`)
		}
	}
}

func (a *pipeAPI) client(t *testing.T) *Client {
	on := true
	client := newTestClient(t, &httptest.Server{URL: "http://pipe.example"},
		WithHTTPClient(&http.Client{Transport: a}), WithSandboxEvents(SandboxEventsConfig{Enabled: &on}))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	return client
}

func TestHealthySocket_shortBudgetsReadNothingOverHTTP(t *testing.T) {
	for _, budget := range []time.Duration{50 * time.Millisecond, 200 * time.Millisecond, 390 * time.Millisecond, 500 * time.Millisecond} {
		t.Run(budget.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a socket that answers every subscribe at once, and
				// final-check windows shorter than the subscribe flush delay.
				api := newPipeAPI(t)
				client := api.client(t)
				// When: ten waits, none of which sees its target.
				_, results := waitAll(t, client, sandboxIDs(10), func(sandbox *Sandbox) error {
					return sandbox.Wait(t.Context(), &WaitOptions{Timeout: budget})
				})
				// Then: each final check's re-subscribe goes out within its
				// window and is answered: nothing is read over HTTP.
				for _, err := range results {
					require.ErrorIs(t, err, ErrRequestTimeout)
				}
				require.Zero(t, api.readCount())
			})
		})
	}
}

func TestHealthySocket_aBusySubscribeBudgetReadsNothingOverHTTP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a socket that answers every subscribe at once, and 30,000
		// waits: their first subscribes, the stale sweep and the final checks
		// share the socket's subscribe budget, so re-subscribes go out late.
		api := newPipeAPI(t)
		client := api.client(t)
		// When
		_, results := waitAll(t, client, sandboxIDs(30000), func(sandbox *Sandbox) error {
			return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 3 * time.Second})
		})
		// Then: a re-subscribe the client's own pacing delays is waited for
		// on the open connection: nothing is read over HTTP.
		for _, err := range results {
			require.ErrorIs(t, err, ErrRequestTimeout)
		}
		require.Zero(t, api.readCount())
	})
}

func TestHealthySocket_aDropWhoseReconnectHangsReadsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: an answering socket that drops at 40 s; its reconnect hangs,
		// so the final check's re-subscribe (at 45 s) never goes out.
		api := newPipeAPI(t)
		api.hangUpgrades = true
		client := api.client(t)
		sandbox, err := client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		go func() {
			time.Sleep(40 * time.Second)
			api.dropConnection()
		}()
		// When
		err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: with no open connection, the window's end reads it once.
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Equal(t, 1, api.readCount())
	})
}
