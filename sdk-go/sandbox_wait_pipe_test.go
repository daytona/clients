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
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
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
	// frames records when each client frame arrived, and its type.
	frames []pipeFrame
	// connections is closed by dropConnection: the open socket ends.
	connections chan struct{}
	// hangUpgrades makes every upgrade after the first block until the
	// request ends (a reconnect that hangs).
	hangUpgrades bool
	// eventFirst, when set, gives a status for the nth subscribe frame (from
	// 1; "" for none): its ids then get an event with that status at a newer
	// version before the snapshot that answers the subscribe (the stream
	// leaves their order open).
	eventFirst func(n int) string
	// mint, when set, answers the nth ticket mint (from 1) with a status and
	// headers; a status other than 200 is an error body.
	mint  func(n int) (int, http.Header)
	mints int
	// batchAt and upgradeAt record when each batched read and each socket
	// upgrade arrived; batches records each batched read's query.
	batchAt, upgradeAt []time.Time
	batches            []url.Values
	// status, when set, gives a read's status for an id ("booting" if unset).
	status func(id string) string
	// holdBatch, when set, holds a batched read for ids until the channel it
	// returns closes (nil: answered at once) or the request ends.
	holdBatch func(ids string) <-chan struct{}
}

type pipeFrame struct {
	at   time.Time
	kind string
	ids  int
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

// handlerTransport serves requests with handler in memory: an events socket
// upgrade over net.Pipe (whose waits take part in synctest's virtual time),
// living until the test ends; any other request synchronously.
type handlerTransport struct {
	t       *testing.T
	handler http.Handler
}

func (h handlerTransport) serveSocket(w http.ResponseWriter, r *http.Request, served chan<- struct{}) {
	defer close(served)
	h.handler.ServeHTTP(w, r)
}

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		left, right := net.Pipe()
		w := &pipeHijack{httptest.NewRecorder(), right, make(chan struct{})}
		served := make(chan struct{})
		// The socket outlives the upgrade request: it ends with the test.
		go h.serveSocket(w, r.WithContext(h.t.Context()), served) //nolint:contextcheck // the test's lifetime, not the request's
		select {
		case <-w.ready:
		case <-served:
			// Refused before the upgrade.
			require.NoError(h.t, left.Close())
			return w.Result(), nil
		}
		response := w.Result()
		response.Body = left
		return response, nil
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	return w.Result(), nil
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
		a.mu.Lock()
		a.mints++
		n, mint := a.mints, a.mint
		a.mu.Unlock()
		if mint != nil {
			if status, header := mint(n); status != http.StatusOK {
				w := httptest.NewRecorder()
				for key, values := range header {
					w.Header()[key] = values
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				writeJSON(a.t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "message": "busy"})
				return w.Result(), nil
			}
		}
		return a.respond(r, map[string]string{"ticket": "test-ticket"})
	case strings.HasPrefix(r.URL.Path, "/events/"):
		a.mu.Lock()
		a.upgrades++
		a.upgradeAt = append(a.upgradeAt, time.Now())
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
	var hold <-chan struct{}
	if r.URL.Path == "/sandboxes/batch-wait" {
		a.batchAt = append(a.batchAt, time.Now())
		a.batches = append(a.batches, r.URL.Query())
		if a.holdBatch != nil {
			hold = a.holdBatch(r.URL.Query().Get("ids"))
		}
	}
	a.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		item := sandboxFixture(id)
		item["status"] = "booting"
		a.mu.Lock()
		if a.status != nil {
			item["status"] = a.status(id)
		}
		a.mu.Unlock()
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
		a.mu.Lock()
		a.frames = append(a.frames, pipeFrame{at: time.Now(), kind: frame.Type, ids: len(frame.IDs)})
		a.mu.Unlock()
		switch frame.Type {
		case "subscribe":
			a.mu.Lock()
			a.subscribe++
			n, first := a.subscribe, a.eventFirst
			a.mu.Unlock()
			version++
			event := ""
			if first != nil {
				event = first(n)
			}
			if event != "" {
				version++
			}
			for _, entry := range frame.IDs {
				if event != "" {
					out <- fmt.Appendf(nil, `{"type":"event","id":%q,"status":%q,"version":%d}`, entry.ID, event, version)
					out <- fmt.Appendf(nil, `{"type":"snapshot","id":%q,"status":"booting","version":%d}`, entry.ID, version-1)
					continue
				}
				out <- fmt.Appendf(nil, `{"type":"snapshot","id":%q,"status":"booting","version":%d}`, entry.ID, version)
			}
		case "ping":
			out <- []byte(`{"type":"pong"}`)
		}
	}
}

func (a *pipeAPI) client(t *testing.T) *Client {
	return a.clientWithEvents(t, true)
}

// clientWithEvents builds a client on the pipe API, with the events stream
// on or off; with it off, every wait is read in batches.
func (a *pipeAPI) clientWithEvents(t *testing.T, on bool) *Client {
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

// framePace reports the subscribe frames, the most subscribe frames and the
// most frames of any kind in any one second.
func (a *pipeAPI) framePace() (subscribes, subscribesPerSecond, framesPerSecond int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	frameAt := make([]time.Time, 0, len(a.frames))
	var subscribeAt []time.Time
	for _, frame := range a.frames {
		frameAt = append(frameAt, frame.at)
		if frame.kind == "subscribe" {
			subscribeAt = append(subscribeAt, frame.at)
		}
	}
	return len(subscribeAt), mostInASecond(subscribeAt), mostInASecond(frameAt)
}

func mostInASecond(at []time.Time) int {
	most, first := 0, 0
	for last := range at {
		for at[last].Sub(at[first]) >= time.Second {
			first++
		}
		most = max(most, last-first+1)
	}
	return most
}

func TestHealthySocket_shortFinalCheckWindowsKeepTheFlushPace(t *testing.T) {
	run := func(t *testing.T, scene func(t *testing.T, client *Client)) (subscribes, perSecond, all int) {
		synctest.Test(t, func(t *testing.T) {
			api := newPipeAPI(t)
			client := api.client(t)
			scene(t, client)
			subscribes, perSecond, all = api.framePace()
			api.mu.Lock()
			defer api.mu.Unlock()
			require.Equal(t, 1, api.upgrades)
			require.Zero(t, api.reads)
		})
		return subscribes, perSecond, all
	}
	t.Run("1,000 waits with a 300 ms budget together", func(t *testing.T) {
		// Their final checks' windows (about 37 ms) are shorter than the
		// flush delay; the flushes they bring forward stay one flush delay
		// apart.
		subscribes, _, _ := run(t, func(t *testing.T, client *Client) {
			waitAll(t, client, sandboxIDs(1000), func(sandbox *Sandbox) error {
				return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 300 * time.Millisecond})
			})
		})
		require.LessOrEqual(t, subscribes, 4)
	})
	t.Run("10,000 waits with a 300 ms budget, one a millisecond", func(t *testing.T) {
		_, perSecond, all := run(t, func(t *testing.T, client *Client) {
			var group sync.WaitGroup
			for _, id := range sandboxIDs(10000) {
				sandbox, err := client.lifecycleSandbox(id)
				require.NoError(t, err)
				group.Go(func() {
					assert.ErrorIs(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 300 * time.Millisecond}), ErrRequestTimeout)
				})
				time.Sleep(time.Millisecond)
			}
			group.Wait()
		})
		require.LessOrEqual(t, perSecond, 21)
		require.LessOrEqual(t, all, 100)
	})
	t.Run("50 loops of 200 ms waits", func(t *testing.T) {
		subscribes, perSecond, all := run(t, func(t *testing.T, client *Client) {
			stop := time.Now().Add(5 * time.Second)
			var group sync.WaitGroup
			for _, id := range sandboxIDs(50) {
				sandbox, err := client.lifecycleSandbox(id)
				require.NoError(t, err)
				group.Go(func() {
					for time.Now().Before(stop) {
						assert.ErrorIs(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 200 * time.Millisecond}), ErrRequestTimeout)
					}
				})
			}
			group.Wait()
		})
		require.GreaterOrEqual(t, subscribes, 40)
		require.LessOrEqual(t, perSecond, 21)
		require.LessOrEqual(t, all, 100)
	})
}

func TestHealthySocket_anOlderSnapshotAfterANewerEventStillAnswersTheFinalCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a socket that answers every subscribe with a newer event
		// first, then the older snapshot that answers the subscribe.
		api := newPipeAPI(t)
		api.eventFirst = func(int) string { return "booting" }
		client := api.client(t)
		sandbox, err := client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		// When
		err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: the older snapshot still answers the final check's
		// re-subscribe (the hub replays the newer state it holds, as of that
		// subscribe): nothing is read.
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Zero(t, api.readCount())
	})
}

func TestHealthySocket_aNewerTerminalEventBeforeTheOlderSnapshotIsConfirmedByARead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the first subscribe's answers are a newer failed event, then
		// the older snapshot (booting), which replays the held failed as of
		// the subscribe; the sandbox reads booting.
		api := newPipeAPI(t)
		api.eventFirst = func(n int) string {
			if n == 1 {
				return "failed"
			}
			return ""
		}
		client := api.client(t)
		sandbox, err := client.lifecycleSandbox("sbx")
		require.NoError(t, err)
		// When
		err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Second})
		// Then: the terminal state, answering or not, decides nothing by
		// itself: one confirming read refutes it, and the wait runs out.
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Equal(t, 1, api.readCount())
	})
}
