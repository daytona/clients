// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

// Sandbox waits read sandboxes one by one only when nothing else can tell.
//
// The client rules of contract/sandbox-events-protocol.json: while the events
// socket works, a wait costs no HTTP read of its sandbox (liveness,
// final_check, confirm); when it does not, the waits of a socket are read
// together with GET /sandboxes/batch-wait (fallback, mint_refused). Every test
// counts the requests it sees. The Python and TypeScript twins are
// test_events_socket_only.py and events-socket-only.test.ts.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.daytona.com/sdk/v2/internal/events"
)

// socketOnlyAPI counts what the waits ask the API for: single reads, batch
// reads and ticket mints. status gives a sandbox's wire status ("" = not
// found; a batch read calls it with mu held); mint answers the ticket mint;
// frames are pushed to the open socket.
type socketOnlyAPI struct {
	t      *testing.T
	mu     sync.Mutex
	status func(id string) string
	mint   func(count int) (int, http.Header)
	// answer gives the status a subscribe's snapshot reports (status when nil).
	answer func(id string) string
	// unanswered, when set, leaves the nth subscribe frame (from 1)
	// without snapshots.
	unanswered func(n int) bool

	singleReads []string
	batches     []map[string][]string
	rawQueries  []string
	mints       []time.Time
	subscribes  [][]string
	sockets     int
	frames      chan string
	holdBatch   func(ids string) <-chan struct{}
	// batchHeaders gives each batch-wait answer's headers (by request number,
	// called with mu held); batchStatus, when set, fails the request.
	batchHeaders func(n int) http.Header
	batchStatus  int
	// failureCode, when set, is the code of a refused mint or batch request
	// (else the status text).
	failureCode string
	finished    sync.WaitGroup
}

func newSocketOnlyAPI(t *testing.T, status func(string) string) *socketOnlyAPI {
	t.Helper()
	return &socketOnlyAPI{
		t: t, status: status, frames: make(chan string, 64),
		mint: func(int) (int, http.Header) { return http.StatusOK, nil },
	}
}

func (a *socketOnlyAPI) server() *httptest.Server {
	server := httptest.NewServer(a.handler())
	a.t.Cleanup(server.Close)
	return server
}

// pipeClient builds a client on the same fake served in memory, events on,
// its events socket over net.Pipe, so a test can run in synctest's virtual
// time.
func (a *socketOnlyAPI) pipeClient(t *testing.T) *Client {
	t.Helper()
	on := true
	client := newTestClient(t, &httptest.Server{URL: "http://pipe.example"},
		WithHTTPClient(&http.Client{Transport: handlerTransport{t: t, handler: a.handler()}}),
		WithSandboxEvents(SandboxEventsConfig{Enabled: &on}))
	reader := client.batches()
	reader.gatherQuiet, reader.gatherMax = batchGatherQuiet, batchGatherMax
	t.Cleanup(func() {
		require.NoError(t, client.Close())
		a.finished.Wait()
	})
	return client
}

func (a *socketOnlyAPI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /events/{region}/ticket", func(w http.ResponseWriter, _ *http.Request) {
		a.mu.Lock()
		a.mints = append(a.mints, time.Now())
		status, header := a.mint(len(a.mints))
		code := a.failureCode
		a.mu.Unlock()
		if code == "" {
			code = http.StatusText(status)
		}
		for key, values := range header {
			w.Header()[key] = values
		}
		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			writeJSON(a.t, w, map[string]string{"code": code, "message": "refused", "source": "API"})
			return
		}
		writeJSON(a.t, w, map[string]string{"ticket": "test-ticket"})
	})
	mux.HandleFunc("GET /events/{region}", a.socket)
	mux.HandleFunc("GET /sandboxes/batch-wait", func(w http.ResponseWriter, r *http.Request) {
		ids := r.URL.Query().Get("ids")
		a.mu.Lock()
		a.batches = append(a.batches, r.URL.Query())
		a.rawQueries = append(a.rawQueries, r.URL.RawQuery)
		hold, failure, code := a.holdBatch, a.batchStatus, a.failureCode
		var headers http.Header
		if a.batchHeaders != nil {
			headers = a.batchHeaders(len(a.batches))
		}
		a.mu.Unlock()
		if failure != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(failure)
			if code == "" {
				code = http.StatusText(failure)
			}
			writeJSON(a.t, w, map[string]string{"code": code, "message": "refused", "source": "API"})
			return
		}
		for key, values := range headers {
			w.Header()[key] = values
		}
		if hold != nil {
			if until := hold(ids); until != nil {
				select {
				case <-until:
				case <-r.Context().Done():
					return
				}
			}
		}
		found := []map[string]any{}
		a.mu.Lock()
		for _, id := range strings.Split(ids, ",") {
			if status := a.status(id); status != "" {
				detail := sandboxFixture(id)
				detail["status"] = status
				found = append(found, detail)
			}
		}
		a.mu.Unlock()
		writeJSON(a.t, w, map[string]any{"sandboxes": found})
	})
	mux.HandleFunc("GET /sandboxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.singleReads = append(a.singleReads, r.PathValue("id"))
		status := a.status(r.PathValue("id"))
		a.mu.Unlock()
		if status == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		detail := sandboxFixture(r.PathValue("id"))
		detail["status"] = status
		writeJSON(a.t, w, detail)
	})
	mux.HandleFunc("DELETE /sandboxes/{id}", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(a.t, w, struct{}{})
	})
	return mux
}

// socket answers every subscribed id with a snapshot of its status and pushes
// the frames sent to a.frames.
func (a *socketOnlyAPI) socket(w http.ResponseWriter, r *http.Request) {
	a.finished.Add(1)
	defer a.finished.Done()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"daytona.events.v1"}})
	if err != nil {
		return
	}
	defer closeEventsTestSocket(a.t, conn)
	// A subscribe frame may carry up to 64 KiB.
	conn.SetReadLimit(1 << 20)
	a.mu.Lock()
	a.sockets++
	a.mu.Unlock()
	ctx := r.Context()
	var write sync.Mutex
	send := func(ctx context.Context, frame string) error {
		write.Lock()
		defer write.Unlock()
		return conn.Write(ctx, websocket.MessageText, []byte(frame))
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-a.frames:
				if send(ctx, frame) != nil {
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
		if json.Unmarshal(data, &frame) != nil || frame.Type != "subscribe" {
			continue
		}
		ids := make([]string, 0, len(frame.IDs))
		for _, entry := range frame.IDs {
			ids = append(ids, entry.ID)
		}
		a.mu.Lock()
		a.subscribes = append(a.subscribes, ids)
		answer, unanswered := a.answer, a.unanswered
		n := len(a.subscribes)
		a.mu.Unlock()
		if unanswered != nil && unanswered(n) {
			continue
		}
		if answer == nil {
			answer = a.status
		}
		// Versions leave room for the frames pushed between two subscribes.
		version += 100
		for _, id := range ids {
			snapshot := fmt.Sprintf(`{"type":"snapshot","id":%q,"status":%q,"version":%d}`, id, answer(id), version)
			if send(ctx, snapshot) != nil {
				return
			}
		}
	}
}

func (a *socketOnlyAPI) counts() (single, batches, mints, sockets int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.singleReads), len(a.batches), len(a.mints), a.sockets
}

func (a *socketOnlyAPI) client(t *testing.T, server *httptest.Server, eventsOn bool) *Client {
	t.Helper()
	client := newTestClient(t, server, WithSandboxEvents(SandboxEventsConfig{Enabled: &eventsOn}))
	reader := client.batches()
	reader.gatherQuiet, reader.gatherMax = batchGatherQuiet, batchGatherMax
	t.Cleanup(func() {
		require.NoError(t, client.Close())
		a.finished.Wait()
	})
	return client
}

func sandboxIDs(count int) []string {
	ids := make([]string, count)
	for index := range ids {
		ids[index] = "sb" + strconv.Itoa(index) + "-region-a"
	}
	return ids
}

// waitAll runs wait for every id at once and returns each result.
func waitAll(t *testing.T, client *Client, ids []string, wait func(*Sandbox) error) ([]*Sandbox, []error) {
	t.Helper()
	sandboxes := make([]*Sandbox, len(ids))
	results := make([]error, len(ids))
	var group sync.WaitGroup
	for index, id := range ids {
		sandbox, err := client.lifecycleSandbox(id)
		require.NoError(t, err)
		sandboxes[index] = sandbox
		group.Go(func() { results[index] = wait(sandbox) })
	}
	group.Wait()
	return sandboxes, results
}

func TestSocketOnly_aThousandWaitsOnAHealthySocketReadNothingOverHTTP(t *testing.T) {
	// Given: a socket that answers every subscribe with booting, and no
	// transition. Each wait reaches its final check (the last quarter of its
	// budget) and re-subscribes; the snapshot decides.
	api := newSocketOnlyAPI(t, func(string) string { return "booting" })
	client := api.client(t, api.server(), true)
	ids := sandboxIDs(1000)
	// When: a 4 s budget, whose final check's window (500 ms) leaves each
	// id's own answer room on a loaded machine.
	_, results := waitAll(t, client, ids, func(sandbox *Sandbox) error {
		return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 4 * time.Second})
	})
	// Then: no sandbox is read over HTTP, one ticket is minted, every
	// subscribe frame carries at most 1000 ids, and each id is subscribed
	// again by its final check.
	for _, err := range results {
		require.ErrorIs(t, err, ErrRequestTimeout)
	}
	single, batches, mints, _ := api.counts()
	require.Zero(t, single)
	require.Zero(t, batches)
	require.Equal(t, 1, mints)
	api.mu.Lock()
	defer api.mu.Unlock()
	subscribed := map[string]int{}
	for _, frame := range api.subscribes {
		require.LessOrEqual(t, len(frame), 1000)
		for _, id := range frame {
			subscribed[id]++
		}
	}
	for _, id := range ids {
		require.GreaterOrEqual(t, subscribed[id], 2, id)
	}
}

func TestSocketOnly_theFinalCheckSnapshotSettlesATransitionTheSocketMissed(t *testing.T) {
	// Given: the first subscribe's snapshot says booting; the sandbox then
	// starts without an event for it, so only a later snapshot shows it.
	var answered atomic.Int32
	api := newSocketOnlyAPI(t, func(string) string { return "running" })
	api.answer = func(string) string {
		if answered.Add(1) == 1 {
			return "booting"
		}
		return "running"
	}
	client := api.client(t, api.server(), true)
	sandbox, err := client.lifecycleSandbox("sbx-region-a")
	require.NoError(t, err)
	// When
	err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: 2 * time.Second})
	// Then: the final check's re-subscribe brought the snapshot that decided,
	// with no HTTP read.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	single, batches, _, _ := api.counts()
	require.Zero(t, single)
	require.Zero(t, batches)
	api.mu.Lock()
	defer api.mu.Unlock()
	require.GreaterOrEqual(t, len(api.subscribes), 2)
}

func TestSocketOnly_aLiveTerminalEventIsConfirmedByOneRead(t *testing.T) {
	for _, test := range []struct {
		name, read string
		want       SandboxState
	}{
		{"confirmed", "failed", SandboxStateError},
		{"contradicted", "running", SandboxStateStarted},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: the socket reports failed; the read that confirms it shows
			// test.read (a terminal report may be provisional).
			// The snapshots say booting; only the confirming read is
			// answered with test.read (status is then called with mu held).
			api := newSocketOnlyAPI(t, func(string) string { return test.read })
			api.answer = func(string) string { return "booting" }
			client := api.client(t, api.server(), true)
			sandbox, err := client.lifecycleSandbox("sbx-region-a")
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) }()
			require.Eventually(t, func() bool {
				api.mu.Lock()
				defer api.mu.Unlock()
				return len(api.subscribes) == 1
			}, 5*time.Second, 5*time.Millisecond)
			// When
			api.frames <- `{"type":"event","id":"sbx-region-a","status":"failed","version":150}`
			err = <-done
			// Then: one plain read decided.
			if test.want == SandboxStateError {
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, test.want, sandbox.State())
			single, batches, _, _ := api.counts()
			require.Equal(t, 1, single)
			require.Zero(t, batches)
		})
	}
}

func TestSocketOnly_aRefusedMintReadsTheWaitsInBatchesOfTwoHundred(t *testing.T) {
	for _, count := range []int{1, 450} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			// Given: the mint answers 404, so the socket's waits are read with
			// batch-wait; the sandboxes start after two rounds.
			perRound := (count + batchMaxIDs - 1) / batchMaxIDs
			var api *socketOnlyAPI
			api = newSocketOnlyAPI(t, func(string) string {
				// Called with api.mu held.
				if len(api.batches)/perRound >= 2 {
					return "running"
				}
				return "booting"
			})
			api.mint = func(int) (int, http.Header) { return http.StatusNotFound, nil }
			client := api.client(t, api.server(), true)
			// When
			sandboxes, results := waitAll(t, client, sandboxIDs(count), func(sandbox *Sandbox) error {
				return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second})
			})
			// Then: never one by one; at most 200 ids per request, each held for
			// the one target, and one request per 200 ids per round.
			for index, err := range results {
				require.NoError(t, err)
				require.Equal(t, SandboxStateStarted, sandboxes[index].State())
			}
			single, batches, _, sockets := api.counts()
			require.Zero(t, single)
			require.Zero(t, sockets)
			require.LessOrEqual(t, batches, 3*perRound)
			api.mu.Lock()
			defer api.mu.Unlock()
			for _, batch := range api.batches {
				require.LessOrEqual(t, len(strings.Split(batch["ids"][0], ",")), batchMaxIDs)
				require.Equal(t, []string{"running"}, batch["wait"])
			}
		})
	}
}

func TestSocketOnly_disabledEventsUseTheSameBatchedReads(t *testing.T) {
	// Given
	api := newSocketOnlyAPI(t, func(string) string { return "running" })
	client := api.client(t, api.server(), false)
	// When
	_, results := waitAll(t, client, sandboxIDs(250), func(sandbox *Sandbox) error {
		return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second})
	})
	// Then
	for _, err := range results {
		require.NoError(t, err)
	}
	// The grouping, not the request count: waits that register after the
	// first request's gather window form a batch of their own.
	single, _, mints, _ := api.counts()
	require.Zero(t, single)
	require.Zero(t, mints)
	api.mu.Lock()
	defer api.mu.Unlock()
	read := map[string]int{}
	for _, batch := range api.batches {
		ids := strings.Split(batch["ids"][0], ",")
		require.LessOrEqual(t, len(ids), batchMaxIDs)
		for _, id := range ids {
			read[id]++
		}
	}
	require.Len(t, read, 250)
	for id, times := range read {
		require.Equal(t, 1, times, id)
	}
	require.GreaterOrEqual(t, len(api.batches), 2)
}

func TestSocketOnly_anIDTheBatchOmitsIsNotFoundAndDestroyedForADelete(t *testing.T) {
	// Given
	api := newSocketOnlyAPI(t, func(string) string { return "" })
	client := api.client(t, api.server(), false)
	gone, err := client.lifecycleSandbox("gone-region-a")
	require.NoError(t, err)
	missing, err := client.lifecycleSandbox("missing-region-a")
	require.NoError(t, err)
	// When / Then
	require.NoError(t, gone.Delete(t.Context(), &LifecycleWaitOptions{Timeout: 10 * time.Second}))
	require.Equal(t, SandboxStateDestroyed, gone.State())
	require.ErrorIs(t, missing.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}), ErrNotFound)
	single, _, _, _ := api.counts()
	require.Zero(t, single)
}

func TestSocketOnly_aRateLimitedMintIsNotAFailedConnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: three mints refused with a two-second retry hint (the next mint
		// more than a second away, so the waits read meanwhile), then a ticket.
		api := newSocketOnlyAPI(t, func(string) string { return "booting" })
		api.mint = func(count int) (int, http.Header) {
			if count <= 3 {
				return http.StatusTooManyRequests, http.Header{"Retry-After": {"2"}}
			}
			return http.StatusOK, nil
		}
		client := api.pipeClient(t)
		sandbox, err := client.lifecycleSandbox("sbx-region-a")
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) }()
		// When: the socket opens after the refusals.
		time.Sleep(3 * 2400 * time.Millisecond)
		synctest.Wait()
		api.mu.Lock()
		require.Len(t, api.subscribes, 1)
		api.mu.Unlock()
		_, readsMeanwhile, _, _ := api.counts()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		_, readsAfter, _, _ := api.counts()
		// Newer than every snapshot the stale sweep's re-subscribes drew.
		api.frames <- `{"type":"snapshot","id":"sbx-region-a","status":"running","version":1000000}`
		// Then: the wait was read in batches meanwhile, not after the socket
		// opened; each mint waited out the hint; three refusals did not open the
		// failed-connect fallback window.
		require.NoError(t, <-done)
		require.Positive(t, readsMeanwhile)
		require.Equal(t, readsMeanwhile, readsAfter)
		single, _, mints, sockets := api.counts()
		require.Zero(t, single)
		require.Equal(t, 4, mints)
		require.Equal(t, 1, sockets)
		api.mu.Lock()
		defer api.mu.Unlock()
		// Each mint waits out the hint, lengthened by at most 20% (the hub's
		// draw, which has no hook here; the back-off draw, at most 1 s for
		// these refusals, is below it).
		for index := 1; index < len(api.mints); index++ {
			gap := api.mints[index].Sub(api.mints[index-1])
			require.GreaterOrEqual(t, gap, 2*time.Second)
			require.LessOrEqual(t, gap, 2400*time.Millisecond)
		}
	})
}

func TestSocketOnly_aWaitThatStartsWhileABatchIsHeldJoinsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a held batch stays on the wire.
		api := newPipeAPI(t)
		api.status = func(string) string { return "running" }
		api.holdBatch = func(ids string) <-chan struct{} {
			if ids == "held-region-a" {
				return make(chan struct{}) // until the request is cancelled
			}
			return nil
		}
		client := api.clientWithEvents(t, false)
		client.batches().random = func() float64 { return 0 }
		held, err := client.lifecycleSandbox("held-region-a")
		require.NoError(t, err)
		late, err := client.lifecycleSandbox("late-region-a")
		require.NoError(t, err)
		heldDone := make(chan error, 1)
		began := time.Now()
		go func() { heldDone <- held.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) }()
		synctest.Wait()
		require.Len(t, api.batches, 1)
		// When
		require.NoError(t, late.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}))
		// Then: the held request was re-issued with both ids exactly the
		// minimum interval after it began (no jitter), and both waits took
		// its answer.
		require.Equal(t, batchMinInterval, time.Since(began))
		require.NoError(t, <-heldDone)
		api.mu.Lock()
		defer api.mu.Unlock()
		require.Len(t, api.batches, 2)
		ids := strings.Split(api.batches[1].Get("ids"), ",")
		slices.Sort(ids)
		require.Equal(t, []string{"held-region-a", "late-region-a"}, ids)
	})
}

func TestSocketOnly_theClientConstantsFollowTheContract(t *testing.T) {
	data, err := os.ReadFile("../contract/sandbox-events-protocol.json")
	if errors.Is(err, os.ErrNotExist) && os.Getenv("DAYTONA_SDK_GO_REQUIRE_FIXTURES") == "" {
		t.Skip("protocol drift requires the repository's contract fixture")
	}
	require.NoError(t, err)
	var contract struct {
		ClientRules map[string]json.RawMessage `json:"client_rules"`
		Limits      struct {
			MaxIDsPerFrame int `json:"max_ids_per_frame"`
			SubscribeRate  int `json:"subscribe_ids_per_second_per_socket"`
			SubscribeBurst int `json:"subscribe_burst_per_socket"`
		} `json:"limits"`
	}
	require.NoError(t, json.Unmarshal(data, &contract))
	require.NotContains(t, contract.ClientRules, "early_probe")
	var liveness struct {
		PingAfter    int64 `json:"client_ping_after_ms"`
		PongDeadline int64 `json:"client_pong_deadline_ms"`
	}
	require.NoError(t, json.Unmarshal(contract.ClientRules["liveness"], &liveness))
	var fallback struct {
		AfterFailedConnects int    `json:"after_failed_connects"`
		SocketRetry         int64  `json:"socket_retry_s"`
		BatchMaxIDs         int    `json:"batch_max_ids"`
		HeldTimeout         int64  `json:"held_timeout_ms"`
		MinInterval         int64  `json:"min_interval_ms"`
		MaxInterval         int64  `json:"max_interval_ms"`
		Rule                string `json:"rule"`
	}
	require.NoError(t, json.Unmarshal(contract.ClientRules["fallback"], &fallback))
	var backoff struct {
		Base int64 `json:"base_ms"`
		Cap  int64 `json:"cap_ms"`
	}
	require.NoError(t, json.Unmarshal(contract.ClientRules["reconnect_backoff"], &backoff))

	rules := events.ClientRules
	require.Equal(t, liveness.PingAfter, rules.PingAfter.Milliseconds())
	require.Equal(t, liveness.PongDeadline, rules.PongDeadline.Milliseconds())
	require.Equal(t, liveness.PongDeadline, waitPongDeadline.Milliseconds())
	require.Equal(t, fallback.AfterFailedConnects, rules.FailedConnects)
	require.Equal(t, fallback.SocketRetry, int64(rules.FallbackDelay/time.Second))
	require.Equal(t, batchMaxIDs, fallback.BatchMaxIDs)
	require.Equal(t, fallback.HeldTimeout, batchHold.Milliseconds())
	require.Equal(t, fallback.MinInterval, batchMinInterval.Milliseconds())
	require.Equal(t, fallback.MaxInterval, batchMaxInterval.Milliseconds())
	require.Contains(t, fallback.Rule, strconv.Itoa(batchMaxQueryBytes)+"-byte query-string limit")
	// The mint's only permanent 501 is the code the hub keys on.
	require.Contains(t, fallback.Rule, "or 501 with code "+CodeWorkloadPlaneElsewhere+
		" (this base URL serves no sandboxes), all permanent for that socket")
	// The fallback is per socket, and a permanent one is never tried again.
	require.Contains(t, fallback.Rule, "the socket's waiters, and only that socket's")
	require.Contains(t, fallback.Rule, "a socket whose mint answered a permanent 404 or 501 is not tried again")
	require.Contains(t, fallback.Rule, "a 501 with another code included, counts as a failed connect")
	require.Contains(t, fallback.Rule, batchCellsFailedHeader)
	var finalCheck struct {
		Rule string `json:"rule"`
	}
	require.NoError(t, json.Unmarshal(contract.ClientRules["final_check"], &finalCheck))
	require.Contains(t, finalCheck.Rule, fmt.Sprintf("min(%d ms, budget/4)", waitFinalCheck.Milliseconds()))
	require.Contains(t, finalCheck.Rule, "min(client_pong_deadline_ms, half the budget left at the re-subscribe)")
	require.Equal(t, contract.Limits.MaxIDsPerFrame, rules.MaxFrameIDs)
	require.Equal(t, contract.Limits.SubscribeRate, rules.SubscribeRate)
	require.Equal(t, contract.Limits.SubscribeBurst, rules.SubscribeBurst)
	require.Equal(t, backoff.Base, rules.BackoffBase.Milliseconds())
	require.Equal(t, backoff.Cap, rules.BackoffCap.Milliseconds())
	// The confirm back-off and the two jitters.
	var confirm string
	require.NoError(t, json.Unmarshal(contract.ClientRules["confirm"], &confirm))
	steps := make([]string, 0, len(confirmRereadAfter))
	for _, step := range confirmRereadAfter {
		steps = append(steps, fmt.Sprintf("%g s", step.Seconds()))
	}
	pct := int(math.Round(batchJitter * 100))
	require.Contains(t, confirm, fmt.Sprintf(
		"a back-off of %s, then every %g s, each step lengthened by a random 0-%d%%, never shortened",
		strings.Join(steps, ", "), confirmRereadMax.Seconds(), 2*pct))
	require.Contains(t, confirm,
		"The lengthening is drawn once per confirming request and shared by every id that request read")
	var jitters struct {
		Jitter string `json:"jitter"`
	}
	require.NoError(t, json.Unmarshal(contract.ClientRules["fallback"], &jitters))
	require.Equal(t, fmt.Sprintf("+0-%d%%", 2*pct), jitters.Jitter)
	require.NoError(t, json.Unmarshal(contract.ClientRules["final_check"], &jitters))
	require.Equal(t, fmt.Sprintf("+-%d%%", pct), jitters.Jitter)
	// The confirming reads' collection window, and the two retry jitters.
	require.Contains(t, confirm, fmt.Sprintf("fall due within a %d ms collection window", confirmWindow.Milliseconds()))
	require.Contains(t, confirm, "at most fallback.batch_max_ids ids")
	// A frame version_rule drops is no report.
	require.Contains(t, confirm, "A frame version_rule drops is no report: it triggers no read and leaves the back-off")
	// A burst's cost is a lower bound: the confirming batches are cut at the
	// query-string limit too.
	require.Contains(t, confirm, fmt.Sprintf("costs at least ceil(N / batch_max_ids) requests per round per endpoint, "+
		"not N, and more when the ids' encoded length reaches the %d,%03d-byte query-string limit first",
		batchMaxQueryBytes/1000, batchMaxQueryBytes%1000))
	var mintRefused string
	require.NoError(t, json.Unmarshal(contract.ClientRules["mint_refused"], &mintRefused))
	require.Contains(t, mintRefused, fmt.Sprintf("the Retry-After lengthened by a random 0-%d%%", 2*pct))
	require.Contains(t, mintRefused, "the backoff resets only when a socket opens")
	var retry struct {
		Jitter string `json:"socket_retry_jitter"`
	}
	require.NoError(t, json.Unmarshal(contract.ClientRules["fallback"], &retry))
	require.Equal(t, fmt.Sprintf("+0-%d%%", 2*pct), retry.Jitter)
}

func TestSocketOnly_anIDAPartialBatchOmitsKeepsWaitingAndIsReadAgain(t *testing.T) {
	// Given: the first answer could not read some endpoints and omits the
	// sandbox; the second finds it.
	var api *socketOnlyAPI
	api = newSocketOnlyAPI(t, func(string) string {
		if len(api.batches) <= 1 {
			return ""
		}
		return "running"
	})
	api.batchHeaders = func(n int) http.Header {
		if n == 1 {
			return http.Header{"X-Daytona-Cells-Failed": {"endpoint-b"}}
		}
		return nil
	}
	client := api.client(t, api.server(), false)
	client.batches().gatherQuiet, client.batches().gatherMax = 0, 0
	sandbox, err := client.lifecycleSandbox("abc-region-a")
	require.NoError(t, err)
	// When / Then
	require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}))
	require.Equal(t, SandboxStateStarted, sandbox.State())
	_, batches, _, _ := api.counts()
	require.Equal(t, 2, batches)
	// A delete wait does not report destroyed for an unknown id either.
	api.mu.Lock()
	api.status = func(string) string { return "" }
	api.batchHeaders = func(int) http.Header { return http.Header{"X-Daytona-Cells-Failed": {"endpoint-b"}} }
	api.mu.Unlock()
	kept, err := client.lifecycleSandbox("kept-region-a")
	require.NoError(t, err)
	require.ErrorIs(t, kept.Delete(t.Context(), &LifecycleWaitOptions{Timeout: 1500 * time.Millisecond}), ErrRequestTimeout)
	require.NotEqual(t, SandboxStateDestroyed, kept.State())
}

func TestSocketOnly_theIDsOfTwoEndpointsAreReadInSeparateRequests(t *testing.T) {
	api := newSocketOnlyAPI(t, func(string) string { return "running" })
	client := api.client(t, api.server(), false)
	// When
	_, results := waitAll(t, client, []string{"a1-region-a", "a2-region-a", "b1-region-b"}, func(sandbox *Sandbox) error {
		return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
	})
	// Then
	for _, err := range results {
		require.NoError(t, err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	groups := make([]string, 0, len(api.batches))
	for _, batch := range api.batches {
		ids := strings.Split(batch["ids"][0], ",")
		slices.Sort(ids)
		groups = append(groups, strings.Join(ids, ","))
	}
	slices.Sort(groups)
	require.Equal(t, []string{"a1-region-a,a2-region-a", "b1-region-b"}, groups)
}

func TestSocketOnly_aBatchWhoseIDsPassTheByteLimitIsSplit(t *testing.T) {
	api := newSocketOnlyAPI(t, func(string) string { return "running" })
	client := api.client(t, api.server(), false)
	ids := make([]string, 100)
	for index := range ids {
		ids[index] = fmt.Sprintf("%s%03d-region-a", strings.Repeat("x", 140), index)
	}
	// When
	_, results := waitAll(t, client, ids, func(sandbox *Sandbox) error {
		return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
	})
	// Then: two requests, each under the API's query-string limit.
	for _, err := range results {
		require.NoError(t, err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	require.Len(t, api.batches, 2)
	read := make([]string, 0, len(ids))
	for index, batch := range api.batches {
		carried := strings.Split(batch["ids"][0], ",")
		read = append(read, carried...)
		require.Less(t, len(api.rawQueries[index]), batchMaxQueryBytes)
		// At most 200 ids and the id byte budget per request.
		cost := 0
		for _, id := range carried {
			cost += idCost(id)
		}
		require.LessOrEqual(t, len(carried), batchMaxIDs)
		require.LessOrEqual(t, cost, batchMaxIDBytes)
	}
	slices.Sort(read)
	expected := slices.Clone(ids)
	slices.Sort(expected)
	require.Equal(t, expected, read)
}

func TestSocketOnly_aFailedBatchRequestIsNeverANotFound(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			// Given: the batch request itself fails.
			api := newSocketOnlyAPI(t, func(string) string { return "" })
			api.batchStatus = status
			client := api.client(t, api.server(), false)
			sandbox, err := client.lifecycleSandbox("abc-region-a")
			require.NoError(t, err)
			// When
			err = sandbox.Delete(t.Context(), &LifecycleWaitOptions{Timeout: 10 * time.Second})
			// Then: the request's error, never a destroyed sandbox. A 404 means
			// the API (or a proxy) serves no batched reads: that is no missing
			// sandbox, so it is a 501 NOT_IMPLEMENTED, not ErrNotFound.
			var detail *Error
			require.ErrorAs(t, err, &detail)
			if status == http.StatusNotFound {
				require.NotErrorIs(t, err, ErrNotFound)
				require.ErrorIs(t, err, ErrNotImplemented)
				require.Equal(t, [3]any{501, CodeNotImplemented, "SDK"}, [3]any{detail.StatusCode, detail.Code, detail.Source})
				require.Contains(t, detail.Err.Error(), "HTTP 404")
			} else {
				require.Equal(t, status, detail.StatusCode)
			}
			require.NotEqual(t, SandboxStateDestroyed, sandbox.State())
			_, batches, _, _ := api.counts()
			require.Equal(t, 1, batches)
			if status == http.StatusNotFound {
				// A plain wait gets the same error, not a not-found.
				other, otherErr := client.lifecycleSandbox("def-region-a")
				require.NoError(t, otherErr)
				otherErr = other.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
				require.NotErrorIs(t, otherErr, ErrNotFound)
				require.ErrorIs(t, otherErr, ErrNotImplemented)
			}
		})
	}
}

func TestSocketOnly_waitsThatRegisterOneAfterAnotherShareHeldRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: 1,000 waits arriving one every 2 ms, the sandboxes never ready
		// and every held request answered only at its timeout.
		var mu sync.Mutex
		inflight, maxInflight, requests := 0, 0, 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			ids := strings.Split(r.URL.Query().Get("ids"), ",")
			mu.Lock()
			requests++
			inflight++
			maxInflight = max(maxInflight, inflight)
			mu.Unlock()
			defer func() {
				mu.Lock()
				inflight--
				mu.Unlock()
			}()
			hold, err := strconv.Atoi(r.URL.Query().Get("timeout_ms"))
			assert.NoError(t, err)
			timer := time.NewTimer(time.Duration(hold) * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
			items := make([]map[string]any, 0, len(ids))
			for _, id := range ids {
				detail := sandboxFixture(id)
				detail["status"] = "booting"
				items = append(items, detail)
			}
			writeJSON(t, w, map[string]any{"sandboxes": items})
		})
		client := sandbox.client
		var group sync.WaitGroup
		for index := range 1000 {
			waiting, err := client.lifecycleSandbox(fmt.Sprintf("sb%d-region-a", index))
			require.NoError(t, err)
			group.Go(func() {
				assert.ErrorIs(t, waiting.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}), ErrRequestTimeout)
			})
			time.Sleep(2 * time.Millisecond)
		}
		group.Wait()
		// Then: at most ceil(n/200) held at once; each batch is re-issued at
		// most once a second while waits arrive (2 s), then held.
		require.LessOrEqual(t, maxInflight, 5)
		require.LessOrEqual(t, requests, 5*12)
	})
}

func TestSocketOnly_aBatchedReadKeepsTheFieldsItsSparseItemLacks(t *testing.T) {
	// Given: a full read gave the handle its labels, lifecycle policy, spot,
	// run timestamps and fork origin; the batch-wait item carries none of them.
	full := sandboxFixture("sbx")
	full["status"], full["labels"], full["spot"], full["persistent"] = "booting", map[string]string{"team": "a"}, true, true
	full["forked_from"], full["started_at"] = "src-region-a", "2026-12-01T10:00:00Z"
	full["lifecycle_policy"] = map[string]any{"idle_expiry_seconds": 900, "on_idle_timeout": "stop", "wake_on_request": false}
	// As the API serves it: no extras and no toolbox URL, the run timestamps
	// null; a field it does carry (a changed cpu) replaces the handle's.
	sparse := sandboxFixture("sbx")
	sparse["status"], sparse["cpu"] = "running", 4
	delete(sparse, "labels")
	delete(sparse, "toolbox_proxy_url")
	for _, key := range []string{"started_at", "stopped_at", "updated_at", "last_activity_at"} {
		sparse[key] = nil
	}
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx":        jsonHandler(t, full),
		"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{sparse}}),
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.Get(t.Context(), "sbx", nil)
	require.NoError(t, err)
	// When
	require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}))
	// Then
	info := sandbox.Info()
	require.Equal(t, SandboxStateStarted, info.State)
	require.Equal(t, map[string]string{"team": "a"}, info.Labels)
	require.NotNil(t, info.Spot)
	require.True(t, *info.Spot)
	require.NotNil(t, info.Persistent)
	require.Equal(t, "src-region-a", info.ForkedFrom)
	require.False(t, info.StartedAt.IsZero())
	require.NotNil(t, info.LifecyclePolicy)
	require.InDelta(t, 4.0, info.Resources.CPU, 0)
}

func TestSocketOnly_aBatchedReadOfAHandleWithUnknownLabelsKeepsThemUnknown(t *testing.T) {
	// Given: a lifecycle handle that has not read its labels; the batch-wait
	// item omits them.
	sparse := sandboxFixture("sbx")
	delete(sparse, "labels")
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{sparse}}),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	// When
	require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}))
	// Then
	require.Nil(t, sandbox.Info().Labels)
}

func TestSocketOnly_aBatchItemWithAMalformedToolboxURLFailsTheWait(t *testing.T) {
	item := sandboxFixture("sbx")
	item["toolbox_proxy_url"] = "ftp://toolbox.invalid"
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
	})
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
	require.ErrorIs(t, err, ErrBadRequest)
}

func TestSocketOnly_aHandleIDInAnotherSpellingMatchesTheCanonicalAnswer(t *testing.T) {
	raw, err := hex.DecodeString("3f2b8c4e1a2b4c3d9e8f0a1b2c3d4e5f")
	require.NoError(t, err)
	body := base58Encode(raw)
	canonical := "sbx_" + body + "-region-a"
	for name, handleID := range map[string]string{
		"uuid": "3f2b8c4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f", "base58-tagged": body + "-region-a", "base58-bare": body,
	} {
		t.Run(name, func(t *testing.T) {
			// Given: still deleting at the first answer, gone at the second.
			var mu sync.Mutex
			answers := []string{"deleting", ""}
			batches := 0
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"DELETE /sandboxes/{id}": jsonHandler(t, map[string]string{}),
				"GET /sandboxes/batch-wait": func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					batches++
					status := ""
					if len(answers) > 0 {
						status, answers = answers[0], answers[1:]
					}
					mu.Unlock()
					items := []any{}
					if status != "" {
						detail := sandboxFixture(canonical)
						detail["status"] = status
						items = append(items, detail)
					}
					writeJSON(t, w, map[string]any{"sandboxes": items})
				},
			})
			client := newTestClient(t, fake.Server)
			client.batches().random = func() float64 { return 0 }
			// When
			require.NoError(t, client.Delete(t.Context(), handleID, &LifecycleWaitOptions{Timeout: 10 * time.Second}))
			// Then: only the second (empty) answer found it gone.
			mu.Lock()
			require.Equal(t, 2, batches)
			answers = []string{"running"}
			mu.Unlock()
			// And a wait for started takes the canonical answer as its own.
			started, startedErr := client.lifecycleSandbox(handleID)
			require.NoError(t, startedErr)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			require.NoError(t, started.Wait(ctx, &WaitOptions{Timeout: 10 * time.Second}))
			require.Equal(t, SandboxStateStarted, started.State())
		})
	}
}

func TestSocketOnly_sandboxIdentityMatchesEverySpelling(t *testing.T) {
	raw, err := hex.DecodeString("000000001a2b4c3d9e8f0a1b2c3d4e5f")
	require.NoError(t, err)
	body := base58Encode(raw)
	want := hex.EncodeToString(raw)
	for _, spelling := range []string{
		"00000000-1a2b-4c3d-9e8f-0a1b2c3d4e5f", want, "sbx_" + body + "-region-a", body + "-us-west-1", "sbx_" + body, body,
	} {
		require.Equal(t, want, sandboxIdentity(spelling), spelling)
	}
	require.Equal(t, "sb1-region-a", sandboxIdentity("sb1-region-a"))
}

func base58Encode(raw []byte) string {
	value := new(big.Int).SetBytes(raw)
	base, mod := big.NewInt(58), new(big.Int)
	var digits []byte
	for value.Sign() > 0 {
		value.DivMod(value, base, mod)
		digits = append([]byte{base58Alphabet[mod.Int64()]}, digits...)
	}
	zeros := 0
	for zeros < len(raw) && raw[zeros] == 0 {
		zeros++
	}
	return strings.Repeat("1", zeros) + string(digits)
}

func TestSocketOnly_aReconnectInsideTheFinalChecksWindowDoesNotSkipItsRead(t *testing.T) {
	for _, test := range []struct {
		name         string
		move         bool
		resubscribes int
	}{
		// The socket is replaced in the same session: it subscribes the id
		// again and stays silent.
		{"a reconnect", false, 1},
		// Routing moves the watch to another session, which then delivers
		// the answer to a subscribe it sent before the move for its own
		// watches (sent after this wait's re-subscribe): that answers none of
		// this wait's requests, so the check starts over there.
		{"a move", true, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the socket goes silent; just after the final check's
				// re-subscribe (at 7.5 s of a 10 s budget) its socket is
				// replaced (opened again, LastFrameAt now).
				began := time.Now()
				var reads atomic.Int32
				sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads.Add(1)
					writeJSON(t, w, sandboxFixture("sbx"))
				})
				var moves atomic.Uint64
				var sent atomic.Pointer[time.Time]
				source := &waitTestSource{events: make(chan stateObservation, 4)}
				source.sentAt = func() time.Time {
					if at := sent.Load(); at != nil {
						return *at
					}
					return began
				}
				source.moves = moves.Load
				source.onResubscribe = func() {
					now := time.Now()
					sent.Store(&now)
					if len(source.resubscribes()) != 1 {
						return
					}
					time.AfterFunc(10*time.Millisecond, func() {
						reopened := time.Now()
						// The new socket subscribes the id again.
						sent.Store(&reopened)
						if test.move {
							moves.Add(1)
							source.events <- stateObservation{
								State: SandboxStateStarting, RawState: "booting", Version: 2,
								Answered: now.Add(5 * time.Millisecond),
							}
						}
					})
				}
				sandbox.client.stateSource = source
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
				// Then: opening a socket is no frame, and the other session's
				// own answer is not this wait's: the one read happens.
				require.NoError(t, err)
				require.Equal(t, int32(1), reads.Load())
				require.Len(t, source.resubscribes(), test.resubscribes)
			})
		})
	}
}

func TestSocketOnly_aMalformedItemFailsOnlyItsOwnWait(t *testing.T) {
	bad := sandboxFixture("bad-region-a")
	bad["labels"] = map[string]any{"team": 7}
	good := sandboxFixture("good-region-a")
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{bad, good}}),
	})
	client := newTestClient(t, fake.Server)
	client.batches().gatherQuiet, client.batches().gatherMax = batchGatherQuiet, batchGatherMax
	_, results := waitAll(t, client, []string{"bad-region-a", "good-region-a"}, func(sandbox *Sandbox) error {
		return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second})
	})
	require.ErrorIs(t, results[0], ErrBadRequest)
	require.NoError(t, results[1])
}

func TestSocketOnly_theFinalChecksReadStopsAfterOnePartialAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reads := 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads++
			w.Header().Set("X-Daytona-Cells-Failed", "b")
			writeJSON(t, w, map[string]any{"sandboxes": []any{}})
		})
		sandbox.client.stateSource = &waitTestSource{events: make(chan stateObservation)}
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Equal(t, 1, reads)
		// The partial answer is the timeout's cause, as in Python and
		// TypeScript.
		var timeout *Error
		require.ErrorAs(t, err, &timeout)
		var cause *Error
		require.ErrorAs(t, timeout.Err, &cause)
		require.Equal(t, CodeServiceUnavailable, cause.Code)
		require.Contains(t, cause.Message, "some endpoints went unread")
	})
}

func TestSocketOnly_anIDTheServerAnswersAtOnceLeavesTheHeldBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: waiting for running, the sandbox is stopped: a held
		// wait=running answers at once while it stays so.
		var queries []url.Values
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			queries = append(queries, r.URL.Query())
			detail := sandboxFixture("sbx")
			detail["status"] = "stopped"
			writeJSON(t, w, detail)
		})
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second})
		// Then: after the first held read, the id is read unheld.
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.Equal(t, "running", queries[0].Get("wait"))
		for _, query := range queries[1:] {
			require.Empty(t, query.Get("wait"))
		}
	})
}

func TestSocketOnly_theFinalCheckReadsInsideTheBudgetWithItsJitter(t *testing.T) {
	plus := func(d time.Duration) time.Duration { return d + d/10 }
	resubscribe, silence := finalCheckSchedule(time.Minute, plus)
	require.Equal(t, 43500*time.Millisecond, resubscribe)
	require.Equal(t, 51750*time.Millisecond, resubscribe+silence)
	resubscribe, _ = finalCheckSchedule(time.Minute, func(d time.Duration) time.Duration { return d - d/10 })
	require.Equal(t, 46500*time.Millisecond, resubscribe)
}

func TestSocketOnly_theFinalChecksSilenceWindowStartsWhenTheResubscribeGoesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a silent socket whose subscribe frames go out 3 s after they
		// are queued (the subscribe budget, say).
		began := time.Now()
		var reads []time.Duration
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads = append(reads, time.Since(began))
			writeJSON(t, w, sandboxFixture("sbx"))
		})
		var sent atomic.Pointer[time.Time]
		source := &waitTestSource{events: make(chan stateObservation)}
		source.onResubscribe = func() {
			go func() {
				time.Sleep(3 * time.Second)
				now := time.Now()
				sent.Store(&now)
			}()
		}
		source.sentAt = func() time.Time {
			if at := sent.Load(); at != nil {
				return *at
			}
			return began
		}
		sandbox.client.stateSource = source
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: queued at 45 s, sent at 48 s; the window is min(10 s, half of
		// the 12 s left then): the one read is at 54 s, not 52.5 s.
		require.NoError(t, err)
		require.Equal(t, []time.Duration{54 * time.Second}, reads)
	})
}

func TestSocketOnly_theFinalCheckReadsWhenItsResubscribeCannotGoOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a silent socket that dropped and whose reconnect hangs, so
		// the final check's re-subscribe never goes out (and the session is
		// not reading in batches: its next connect is not far away).
		began := time.Now()
		var reads []time.Duration
		var queries []url.Values
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			reads = append(reads, time.Since(began))
			queries = append(queries, r.URL.Query())
			writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
		})
		source := &waitTestSource{events: make(chan stateObservation)}
		source.sentAt = func() time.Time { return began }
		sandbox.client.stateSource = source
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: queued at 45 s; not out within min(10 s, half of the 15 s
		// left then), it reads once at 52.5 s, unheld, inside the budget.
		require.NoError(t, err)
		require.Equal(t, []time.Duration{52500 * time.Millisecond}, reads)
		require.Empty(t, queries[0].Get("wait"))
		require.Empty(t, queries[0].Get("wait_exact"))
	})
}

func TestSocketOnly_anOpenConnectionWaitsForTheResubscribesSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a silent socket with an open connection whose final-check
		// re-subscribe goes out 9 s after it is queued (the client's own
		// subscribe budget, say), after its 7.5 s window.
		began := time.Now()
		var reads []time.Duration
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			reads = append(reads, time.Since(began))
			writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
		})
		var sent atomic.Pointer[time.Time]
		open := true
		source := &waitTestSource{events: make(chan stateObservation), connected: &open}
		source.onResubscribe = func() {
			go func() {
				time.Sleep(9 * time.Second)
				now := time.Now()
				sent.Store(&now)
			}()
		}
		source.sentAt = func() time.Time {
			if at := sent.Load(); at != nil {
				return *at
			}
			return began
		}
		sandbox.client.stateSource = source
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
		// Then: no read at 52.5 s; queued at 45 s and sent at 54 s, its
		// silence window is min(10 s, half of the 6 s left): one read at 57 s.
		require.NoError(t, err)
		require.Equal(t, []time.Duration{57 * time.Second}, reads)
	})
}

func TestSocketOnly_aConnectionThatClosesAfterTheWindowWithTheResubscribeUnsentReadsOnce(t *testing.T) {
	for _, test := range []struct {
		name  string
		drop  time.Duration
		reads []time.Duration
	}{
		{name: "stays open", reads: nil},
		{name: "closes at 55 s", drop: 55 * time.Second, reads: []time.Duration{55 * time.Second}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the final check's re-subscribe never goes out; the
				// connection is open when its window ends (52.5 s).
				began := time.Now()
				var reads []time.Duration
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					reads = append(reads, time.Since(began))
					writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
				})
				open := true
				source := &waitTestSource{events: make(chan stateObservation), connected: &open}
				source.sentAt = func() time.Time { return began }
				sandbox.client.stateSource = source
				if test.drop > 0 {
					go func() {
						time.Sleep(test.drop)
						source.setOpen(false)
					}()
				}
				// When
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: time.Minute})
				// Then: no read while the connection is open; its close, the
				// re-subscribe still unsent, reads once, inside the budget.
				if test.reads == nil {
					require.ErrorIs(t, err, ErrRequestTimeout)
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, test.reads, reads)
			})
		})
	}
}

func TestSocketOnly_aFinalCheckWindowShorterThanTheFlushDelaySendsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a 200 ms budget, whose final check (at 150 ms) has a 25 ms
		// window; and a 1 min budget, whose window is 7.5 s.
		for _, test := range []struct {
			budget time.Duration
			within time.Duration
		}{{200 * time.Millisecond, 25 * time.Millisecond}, {time.Minute, 7500 * time.Millisecond}} {
			sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
			})
			source := &waitTestSource{events: make(chan stateObservation)}
			sandbox.client.stateSource = source
			// When
			if err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: test.budget}); err != nil {
				require.ErrorIs(t, err, ErrRequestTimeout)
			}
			// Then: the re-subscribe names its window, which the hub sends
			// at once when shorter than its flush delay.
			source.mu.Lock()
			require.Equal(t, []time.Duration{test.within}, source.within)
			source.mu.Unlock()
		}
	})
}

func TestSocketOnly_aBatchResultAfterTheDeadlineDoesNotEndTheWait(t *testing.T) {
	// Given: a wait whose budget is spent, and a batched read's answer showing
	// the target that the observer takes only now.
	fake := newFakeServer(t, nil)
	sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
	require.NoError(t, err)
	w, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	w.deadline = time.Now().Add(-time.Millisecond)
	observer := &waitObserver{w: w, retry: &waitReadRetry{}}
	item, err := parseSandbox([]byte(`{"id":"sbx","name":"sbx","class":"linux","status":"running","cpu":1,"cores_max":1,` +
		`"memory_mib":1024,"disk_mib":1024,"port_map":[],"region_id":"region-a"}`))
	require.NoError(t, err)
	// When
	done, err := observer.onRead(t.Context(), &batchResult{detail: item, found: true})
	// Then: the wait timed out, as the Python and TypeScript timers settle it.
	require.True(t, done)
	require.ErrorIs(t, err, ErrRequestTimeout)
}

func TestSocketOnly_anIDTooLongForAnyBatchFailsItsWaitWithoutARequest(t *testing.T) {
	fake := newFakeServer(t, nil)
	client := newTestClient(t, fake.Server, WithSandboxEvents(SandboxEventsConfig{Enabled: new(bool)}))
	sandbox, err := client.lifecycleSandbox(strings.Repeat("x", 11000))
	require.NoError(t, err)
	err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second})
	require.ErrorIs(t, err, ErrBadRequest)
	require.Empty(t, fake.requests())
}

func TestSocketOnly_everyLifecycleCallRefusesAnUnreadableIDBeforeAnyRequest(t *testing.T) {
	raw, err := hex.DecodeString("1a2b4c3d9e8f0a1b2c3d4e5f60718293")
	require.NoError(t, err)
	for _, id := range []string{"vol_" + base58Encode(raw), strings.Repeat("x", 11000)} {
		fake := newFakeServer(t, nil)
		client := newTestClient(t, fake.Server, WithSandboxEvents(SandboxEventsConfig{Enabled: new(bool)}))
		sandbox, lookupErr := client.lifecycleSandbox(id)
		require.NoError(t, lookupErr)
		noWait := &LifecycleWaitOptions{Timeout: NoWait}
		calls := map[string]func() error{
			"Start":         func() error { return sandbox.Start(t.Context(), nil) },
			"Start NoWait":  func() error { return sandbox.Start(t.Context(), noWait) },
			"Stop NoWait":   func() error { return sandbox.Stop(t.Context(), noWait) },
			"Pause NoWait":  func() error { return sandbox.Pause(t.Context(), noWait) },
			"Resume NoWait": func() error { return sandbox.Resume(t.Context(), noWait) },
			"Restart":       func() error { return sandbox.Restart(t.Context(), nil) },
			"Delete NoWait": func() error { return sandbox.Delete(t.Context(), noWait) },
			"Client.Delete": func() error { return client.Delete(t.Context(), id, noWait) },
			// A fork too, before it reads its source.
			"Fork":        func() error { _, forkErr := sandbox.Fork(t.Context(), nil); return forkErr },
			"Fork NoWait": func() error { _, forkErr := sandbox.Fork(t.Context(), &ForkOptions{Wait: NoWait}); return forkErr },
		}
		for name, call := range calls {
			require.ErrorIs(t, call(), ErrBadRequest, name)
		}
		require.Empty(t, fake.requests())
	}
}

func TestSocketOnly_noTwoRoundsOfABatchStartCloserThanTheMinimumInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the draw that shortened the interval most under the old ±10%.
		var starts []time.Time
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			starts = append(starts, time.Now())
			detail := sandboxFixture("sbx")
			detail["status"] = "booting"
			writeJSON(t, w, map[string]any{"sandboxes": []any{detail}})
		})
		sandbox.client.batches().random = func() float64 { return 0 }
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
		// Then: the minimum interval stays a floor.
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.GreaterOrEqual(t, len(starts), 3)
		for index := 1; index < len(starts); index++ {
			require.GreaterOrEqual(t, starts[index].Sub(starts[index-1]), batchMinInterval)
		}
	})
}

func TestSocketOnly_anItemNamingNoIDIsSkippedAndDecidesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the first answer carries only an item without an id.
		rounds := 0
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			rounds++
			if rounds == 1 {
				nameless := sandboxFixture("x")
				delete(nameless, "id")
				writeJSON(t, w, map[string]any{"sandboxes": []any{nameless}})
				return
			}
			writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
		})
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
		// Then: the id was unknown (not missing) in that round, and read again.
		require.NoError(t, err)
		require.Equal(t, 2, rounds)
	})
}

func TestSocketOnly_aFailedBatchRequestIsRetriedOnlyWhenTransient(t *testing.T) {
	for _, test := range []struct {
		status int
		code   string
		ends   bool
	}{
		{http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", false},
		// Every 429 from batch-wait is transient, whatever its code.
		{http.StatusTooManyRequests, "LIMIT_EXCEEDED", false},
		{http.StatusBadRequest, "BAD_REQUEST", true},
		{http.StatusNotImplemented, "WORKLOAD_PLANE_ELSEWHERE", true},
	} {
		t.Run(strconv.Itoa(test.status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rounds := 0
				var at []time.Time
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
					rounds++
					at = append(at, time.Now())
					if rounds == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(test.status)
						writeJSON(t, w, map[string]string{"code": test.code, "message": "refused", "source": "API"})
						return
					}
					writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
				})
				err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
				if test.ends {
					var detail *Error
					require.ErrorAs(t, err, &detail)
					require.Equal(t, test.code, detail.Code)
					require.NotErrorIs(t, err, ErrNotFound)
					require.Equal(t, 1, rounds)
				} else {
					require.NoError(t, err)
					require.Equal(t, 2, rounds)
					// A 503 without Retry-After holds until the next round.
					require.GreaterOrEqual(t, at[1].Sub(at[0]), batchMinInterval)
				}
			})
		})
	}
}

func TestSocketOnly_aMint501ThenABatch501EndsTheWaitAtOnce(t *testing.T) {
	// Given: the mint answers 501 WORKLOAD_PLANE_ELSEWHERE, and so does the
	// batched read that follows.
	api := newSocketOnlyAPI(t, func(string) string { return "booting" })
	api.mint = func(int) (int, http.Header) { return http.StatusNotImplemented, nil }
	api.batchStatus, api.failureCode = http.StatusNotImplemented, "WORKLOAD_PLANE_ELSEWHERE"
	client := api.client(t, api.server(), true)
	sandbox, err := client.lifecycleSandbox("sbx-region-a")
	require.NoError(t, err)
	// When
	err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
	// Then
	var detail *Error
	require.ErrorAs(t, err, &detail)
	require.Equal(t, "WORKLOAD_PLANE_ELSEWHERE", detail.Code)
	_, batches, _, _ := api.counts()
	require.Equal(t, 1, batches)
}

func TestSocketOnly_anIDTooLongForAnyRequestFailsBeforeASubscribe(t *testing.T) {
	api := newSocketOnlyAPI(t, func(string) string { return "running" })
	client := api.client(t, api.server(), true)
	sandbox, err := client.lifecycleSandbox(strings.Repeat("x", 11000))
	require.NoError(t, err)
	err = sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second})
	require.ErrorIs(t, err, ErrBadRequest)
	single, batches, mints, sockets := api.counts()
	require.Zero(t, single+batches+mints+sockets)
}

func TestSocketOnly_waitsReadInBatchesWhileTheNextConnectIsFarAway(t *testing.T) {
	for _, retryAfter := range []int{30, 2} {
		t.Run(strconv.Itoa(retryAfter), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the mint answers 503 with a retry hint, then a
				// ticket; the socket answers every subscribe at once.
				api := newPipeAPI(t)
				api.mint = func(count int) (int, http.Header) {
					if count == 1 {
						return http.StatusServiceUnavailable, http.Header{"Retry-After": {strconv.Itoa(retryAfter)}}
					}
					return http.StatusOK, nil
				}
				client := api.client(t)
				sandbox, err := client.lifecycleSandbox("sbx-region-a")
				require.NoError(t, err)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				began := time.Now()
				go func() { done <- sandbox.Wait(ctx, &WaitOptions{Timeout: time.Minute}) }()

				// When: the hint passes (and, with the 2 s hint, the socket
				// opens and answers).
				time.Sleep(time.Duration(retryAfter)*1200*time.Millisecond + 5*time.Second)
				synctest.Wait()

				// Then: the next connect is far away, so the first batched
				// read goes out at once, when the mint is refused, not after
				// the hint.
				api.mu.Lock()
				batchAt, upgradeAt := slices.Clone(api.batchAt), slices.Clone(api.upgradeAt)
				api.mu.Unlock()
				require.NotEmpty(t, batchAt)
				require.Equal(t, time.Duration(0), batchAt[0].Sub(began))
				require.Len(t, upgradeAt, 1)
				// The socket opens exactly when the hint has passed: a failed
				// connect's hint is a floor over its back-off draw (at most
				// 250 ms on the first attempt), and is not lengthened.
				require.Equal(t, time.Duration(retryAfter)*time.Second, upgradeAt[0].Sub(began))
				// Its first frame stops the batched reads: none after it.
				for _, at := range batchAt {
					require.False(t, at.After(upgradeAt[0]), "a batched read %s after the socket opened", at.Sub(upgradeAt[0]))
				}
				require.Greater(t, len(batchAt), 1, "the reads went on while the connect was far away")
				cancel()
				<-done
			})
		})
	}
}

func TestSocketOnly_anIDOfAnotherKindFailsAloneAndNeverPoisonsABatch(t *testing.T) {
	// Given: 199 waits on untagged sandbox ids and one on a volume id; the API
	// refuses a whole batch that carries the volume id with 400. The volume id
	// is refused before any request, so in a passing run the handler's 400
	// branch never runs: it is the server behaviour that refusal guards
	// against (without it, the volume id joins a batch and that 400 fails all
	// 200 waits). A server failing one item of a batch is
	// TestSocketOnly_aMalformedItemFailsOnlyItsOwnWait.
	raw, err := hex.DecodeString("1a2b4c3d9e8f0a1b2c3d4e5f60718293")
	require.NoError(t, err)
	volume := "vol_" + base58Encode(raw)
	var mu sync.Mutex
	var asked []string
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/batch-wait": func(w http.ResponseWriter, r *http.Request) {
			ids := r.URL.Query().Get("ids")
			mu.Lock()
			asked = append(asked, ids)
			mu.Unlock()
			if strings.Contains(ids, "vol_") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(t, w, map[string]string{"code": "BAD_REQUEST", "message": "a volume id is not a sandbox id"})
				return
			}
			items := []any{}
			for _, id := range strings.Split(ids, ",") {
				items = append(items, sandboxFixture(id))
			}
			writeJSON(t, w, map[string]any{"sandboxes": items})
		},
	})
	client := newTestClient(t, fake.Server)
	client.batches().gatherQuiet, client.batches().gatherMax = batchGatherQuiet, batchGatherMax
	ids := make([]string, 0, 200)
	for index := range 199 {
		ids = append(ids, fmt.Sprintf("%08x-1a2b-4c3d-9e8f-0a1b2c3d4e5f", index))
	}
	ids = append(ids, volume)
	// When
	_, results := waitAll(t, client, ids, func(sandbox *Sandbox) error {
		return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second})
	})
	// Then
	for _, err := range results[:199] {
		require.NoError(t, err)
	}
	require.ErrorIs(t, results[199], ErrBadRequest)
	require.Contains(t, results[199].Error(), "volume")
	mu.Lock()
	defer mu.Unlock()
	for _, batch := range asked {
		require.NotContains(t, batch, "vol_")
	}
}

func TestSocketOnly_onlyWellFormedIDsOfAnotherKindAreRefused(t *testing.T) {
	raw, err := hex.DecodeString("1a2b4c3d9e8f0a1b2c3d4e5f60718293")
	require.NoError(t, err)
	body := base58Encode(raw)
	require.Equal(t, "volume", otherKind("vol_"+body))
	require.Equal(t, "snapshot", otherKind("snap_"+body+"-region-a"))
	require.Equal(t, "image", otherKind("img_"+body))
	require.Equal(t, "function", otherKind("fn_"+body))
	// A separator with no region tag after it is no well-formed id.
	for _, id := range []string{
		"sbx_" + body, body, "vol_short", "volume-region-a", "1a2b4c3d-9e8f-0a1b-2c3d-4e5f60718293", "vol_" + body + "-",
	} {
		require.Empty(t, otherKind(id), id)
	}
}

func TestSocketOnly_aBatchItemsErrorFollowsPresence(t *testing.T) {
	for _, test := range []struct {
		name string
		sent any
		want string
	}{
		{"absent", nil, "an earlier failure"},
		{"null", "null", ""},
		{"text", "disk full", "disk full"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Sent (a string or null), error replaces the handle's; omitted,
			// it keeps the handle's.
			item := sandboxFixture("sbx")
			switch test.sent {
			case nil:
			case "null":
				item["error"] = nil
			default:
				item["error"] = test.sent
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			sandbox.info.Error = "an earlier failure"
			require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}))
			require.Equal(t, test.want, sandbox.Info().Error)
		})
	}
}

// slowFirstCredential resolves its first bearer late, as a token exchange
// would.
type slowFirstCredential struct {
	calls atomic.Int32
	delay time.Duration
}

func (c *slowFirstCredential) bearer(context.Context) (string, error) {
	if c.calls.Add(1) == 1 {
		time.Sleep(c.delay)
	}
	return "test-key", nil
}

func (*slowFirstCredential) unauthorized(context.Context, string) (string, error) { return "", nil }

func TestSocketOnly_aBatchRoundIsTimedFromWhenItsRequestGoesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the first round's request goes out 300 ms after it was
		// scheduled (its credential resolves late); later ones at once.
		var starts []time.Time
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			starts = append(starts, time.Now())
			detail := sandboxFixture("sbx")
			detail["status"] = "booting"
			writeJSON(t, w, map[string]any{"sandboxes": []any{detail}})
		})
		sandbox.client.batches().random = func() float64 { return 0 }
		sandbox.client.apiClient.auth = &slowFirstCredential{delay: 300 * time.Millisecond}
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second})
		// Then: rounds are spaced from when each request went out.
		require.ErrorIs(t, err, ErrRequestTimeout)
		require.GreaterOrEqual(t, len(starts), 3)
		for index := 1; index < len(starts); index++ {
			require.GreaterOrEqual(t, starts[index].Sub(starts[index-1]), batchMinInterval)
		}
	})
}

func TestSocketOnly_aBurstOfTerminalReportsIsConfirmedInBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: 500 waits; every read shows booting, so each failed report is
		// refuted and re-read on the back-off (shortened here).
		rereads, rereadMax := confirmRereadAfter, confirmRereadMax
		confirmRereadAfter, confirmRereadMax = []time.Duration{time.Second}, 2*time.Second
		t.Cleanup(func() { confirmRereadAfter, confirmRereadMax = rereads, rereadMax })
		var started atomic.Bool
		api := newSocketOnlyAPI(t, func(string) string {
			if started.Load() {
				return "running"
			}
			return "booting"
		})
		// Room for every report, so pushing them never blocks the test.
		api.frames = make(chan string, 1024)
		client := api.pipeClient(t)
		// The 500 reports arrive at one virtual instant: one collection window
		// holds them all. No back-off lengthening.
		client.confirmBatches().random = func() float64 { return 0 }
		ids := sandboxIDs(500)
		done := make(chan error, len(ids))
		for _, id := range ids {
			sandbox, err := client.lifecycleSandbox(id)
			require.NoError(t, err)
			go func() { done <- sandbox.Wait(context.Background(), &WaitOptions{Timeout: WaitForever}) }()
		}
		// Every subscribe has gone out (the flushes are paced) and been
		// answered.
		time.Sleep(time.Second)
		synctest.Wait()
		api.mu.Lock()
		subscribed := map[string]bool{}
		for _, frame := range api.subscribes {
			for _, id := range frame {
				subscribed[id] = true
			}
		}
		api.mu.Unlock()
		require.Len(t, subscribed, len(ids))
		// When: the socket reports every one failed at once.
		for _, id := range ids {
			api.frames <- `{"type":"event","id":"` + id + `","status":"failed","version":100000}`
		}
		readIDs := func() int {
			api.mu.Lock()
			defer api.mu.Unlock()
			total := 0
			for _, batch := range api.batches {
				total += len(strings.Split(batch["ids"][0], ","))
			}
			return total
		}
		// Then: the first reads are unheld batches of at most 200 ids (3 for one
		// endpoint), and so are the re-reads; no plain read.
		time.Sleep(confirmWindow)
		synctest.Wait()
		require.Equal(t, len(ids), readIDs())
		api.mu.Lock()
		first := append([]map[string][]string(nil), api.batches...)
		api.mu.Unlock()
		require.Len(t, first, 3)
		for _, batch := range first {
			require.NotContains(t, batch, "wait")
			require.NotContains(t, batch, "wait_exact")
			require.NotContains(t, batch, "timeout_ms")
		}
		// The re-reads (the shortened 1 s step) go out together too.
		time.Sleep(time.Second + confirmWindow)
		synctest.Wait()
		require.Equal(t, 2*len(ids), readIDs())
		single, batches, _, _ := api.counts()
		require.Zero(t, single)
		require.Equal(t, 6, batches)
		started.Store(true)
		for range ids {
			require.NoError(t, <-done)
		}
	})
}

func TestSocketOnly_aBatchedConfirmationDecidesEachIDAsItsPlainReadWould(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		statuses := map[string]string{"a1-region-a": "failed", "a2-region-a": "", "a3-region-a": "running"}
		api := newSocketOnlyAPI(t, func(id string) string { return statuses[id] })
		api.answer = func(string) string { return "booting" }
		client := api.pipeClient(t)
		// The three reports arrive at one virtual instant: one window holds them.
		results := map[string]chan error{}
		for id := range statuses {
			sandbox, err := client.lifecycleSandbox(id)
			require.NoError(t, err)
			result := make(chan error, 1)
			results[id] = result
			go func() { result <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) }()
		}
		// Every subscribe has gone out (the flushes are paced) and been
		// answered.
		time.Sleep(time.Second)
		synctest.Wait()
		api.mu.Lock()
		subscribed := map[string]bool{}
		for _, frame := range api.subscribes {
			for _, id := range frame {
				subscribed[id] = true
			}
		}
		api.mu.Unlock()
		require.Len(t, subscribed, len(statuses))
		// Newer than every snapshot the subscribes and the stale sweep drew.
		for id := range statuses {
			api.frames <- `{"type":"event","id":"` + id + `","status":"failed","version":1000000}`
		}
		var terminal *SandboxTerminalStateError
		require.ErrorAs(t, <-results["a1-region-a"], &terminal)
		require.ErrorIs(t, <-results["a2-region-a"], ErrNotFound)
		require.NoError(t, <-results["a3-region-a"])
		single, batches, _, _ := api.counts()
		require.Zero(t, single)
		require.Equal(t, 1, batches)
	})
}

func TestSocketOnly_aConfirmingBatchWhoseIDsPassTheByteLimitIsSplit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: 100 long region-tagged ids on a working socket: fewer than 200,
		// but their encoded length passes the id budget.
		// Snapshots show booting; the reads that confirm a report show running.
		api := newSocketOnlyAPI(t, func(string) string { return "running" })
		api.answer = func(string) string { return "booting" }
		client := api.pipeClient(t)
		// The reports arrive at one virtual instant: one window holds them.
		ids := make([]string, 100)
		for index := range ids {
			ids[index] = fmt.Sprintf("%s%03d-region-a", strings.Repeat("x", 140), index)
		}
		done := make(chan error, len(ids))
		for _, id := range ids {
			sandbox, err := client.lifecycleSandbox(id)
			require.NoError(t, err)
			go func() { done <- sandbox.Wait(context.Background(), &WaitOptions{Timeout: WaitForever}) }()
		}
		// Every subscribe has gone out (the flushes are paced) and been
		// answered.
		time.Sleep(time.Second)
		synctest.Wait()
		api.mu.Lock()
		subscribed := map[string]bool{}
		for _, frame := range api.subscribes {
			for _, id := range frame {
				subscribed[id] = true
			}
		}
		api.mu.Unlock()
		require.Len(t, subscribed, len(ids))
		// When: the socket reports every one failed at once.
		for _, id := range ids {
			api.frames <- `{"type":"event","id":"` + id + `","status":"failed","version":100000}`
		}
		for range ids {
			require.NoError(t, <-done)
		}
		// Then: the confirming reads take two requests, each under the API's
		// query-string limit, and no plain read.
		single, _, _, _ := api.counts()
		require.Zero(t, single)
		api.mu.Lock()
		defer api.mu.Unlock()
		require.Len(t, api.batches, 2)
		read := make([]string, 0, len(ids))
		for index, batch := range api.batches {
			carried := strings.Split(batch["ids"][0], ",")
			read = append(read, carried...)
			require.Less(t, len(api.rawQueries[index]), batchMaxQueryBytes)
			// At most 200 ids and the id byte budget per request.
			cost := 0
			for _, id := range carried {
				cost += idCost(id)
			}
			require.LessOrEqual(t, len(carried), batchMaxIDs)
			require.LessOrEqual(t, cost, batchMaxIDBytes)
		}
		slices.Sort(read)
		expected := slices.Clone(ids)
		slices.Sort(expected)
		require.Equal(t, expected, read)
	})
}

func TestSocketOnly_aBatchItemsSSHGatewayFollowsPresence(t *testing.T) {
	for _, carried := range []bool{false, true} {
		t.Run(strconv.FormatBool(carried), func(t *testing.T) {
			// Carried, the SSH gateway replaces the handle's; omitted, the
			// handle keeps it.
			item := sandboxFixture("sbx")
			if carried {
				item["ssh_gateway_host"], item["ssh_gateway_port"] = "ssh.new.example", 2222
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
			})
			sandbox, err := newTestClient(t, fake.Server).lifecycleSandbox("sbx")
			require.NoError(t, err)
			sandbox.info.SSHGatewayHost, sandbox.info.SSHGatewayPort = "ssh.old.example", 22
			require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}))
			want := map[bool][2]any{false: {"ssh.old.example", 22}, true: {"ssh.new.example", 2222}}[carried]
			require.Equal(t, want, [2]any{sandbox.Info().SSHGatewayHost, sandbox.Info().SSHGatewayPort})
		})
	}
}

func TestSocketOnly_aMalformedUnrequestedItemDoesNotMakeAnOmittedIDMissing(t *testing.T) {
	// Given: the batch answer omits the requested id and carries a malformed
	// item no request named, in a spelling that names no sandbox identity.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"DELETE /sandboxes/victim":  jsonHandler(t, map[string]string{}),
		"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{map[string]any{"id": "unexpected"}}}),
	})
	disabled := false
	client := newTestClient(t, fake.Server, WithSandboxEvents(SandboxEventsConfig{Enabled: &disabled}))
	sandbox, err := client.lifecycleSandbox("victim")
	require.NoError(t, err)
	// When
	err = sandbox.Delete(t.Context(), &LifecycleWaitOptions{Timeout: 1500 * time.Millisecond})
	// Then: the omitted id may be the item's other spelling: the delete does
	// not succeed.
	require.ErrorIs(t, err, ErrRequestTimeout)
	require.NotEqual(t, SandboxStateDestroyed, sandbox.State())
}

func TestSocketOnly_aNewBatchsGatherNeverPassesHalfItsEarliestBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a wait with 8 ms left, read in batches (the gather is 50 ms
		// at most).
		began := time.Now()
		var sentAt []time.Duration
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
			sentAt = append(sentAt, time.Since(began))
			writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
		})
		sandbox.client.batches().gatherQuiet, sandbox.client.batches().gatherMax = 50*time.Millisecond, 50*time.Millisecond
		sandbox.client.stateSource = readingSource{}
		// When
		err := sandbox.Wait(t.Context(), &WaitOptions{Timeout: 8 * time.Millisecond})
		// Then: its read went out within half its budget, and decided.
		require.NoError(t, err)
		require.Len(t, sentAt, 1)
		require.LessOrEqual(t, sentAt[0], 4*time.Millisecond)
	})
}

func TestSocketOnly_batchedReadsGrowWithSandboxesNotWaits(t *testing.T) {
	for _, test := range []struct {
		name               string
		waits, sandboxes   int
		requestsAfterStart int
	}{{"1000 waits on one sandbox", 1000, 1, 1}, {"1000 waits on 250 sandboxes", 1000, 250, 2}} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the sandboxes boot while every wait registers and
				// the first round reads them, then run.
				var running atomic.Bool
				api := newPipeAPI(t)
				api.status = func(string) string {
					if running.Load() {
						return "running"
					}
					return "booting"
				}
				client := api.clientWithEvents(t, false)
				ids := make([]string, test.waits)
				for index := range ids {
					ids[index] = "sb" + strconv.Itoa(index%test.sandboxes) + "-region-a"
				}
				results := make([]error, len(ids))
				var group sync.WaitGroup
				for index, id := range ids {
					sandbox, err := client.lifecycleSandbox(id)
					require.NoError(t, err)
					group.Go(func() { results[index] = sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) })
				}
				synctest.Wait()
				api.mu.Lock()
				before := len(api.batches)
				api.mu.Unlock()
				require.Positive(t, before)
				// When
				running.Store(true)
				group.Wait()
				for _, err := range results {
					require.NoError(t, err)
				}
				// Then: a batch counts each sandbox once, however many waits
				// it has: the round that sees them run carries each id once.
				api.mu.Lock()
				defer api.mu.Unlock()
				after := api.batches[before:]
				require.Len(t, after, test.requestsAfterStart)
				read := map[string]int{}
				for _, batch := range after {
					for _, id := range strings.Split(batch.Get("ids"), ",") {
						read[id]++
					}
				}
				require.Len(t, read, test.sandboxes)
				for id, times := range read {
					require.Equal(t, 1, times, id)
				}
			})
		})
	}
}

func TestSocketOnly_aHeldAnswerThatDecidesEveryWaitIsNotFollowedByAnotherRequest(t *testing.T) {
	for _, count := range []int{1, 200} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: waits on running sandboxes whose held request is
				// answered 1.5 s after it went out (longer than the minimum
				// interval, so a next round would be due at once). The waits
				// after the first join after its request went out: it is
				// re-issued with them at 1 s and held to 2.5 s. No jitter.
				release := make(chan struct{})
				api := newPipeAPI(t)
				api.status = func(string) string { return "running" }
				api.holdBatch = func(string) <-chan struct{} { return release }
				client := api.clientWithEvents(t, false)
				client.batches().random = func() float64 { return 0 }
				results := make([]error, count)
				var group sync.WaitGroup
				for index := range count {
					sandbox, err := client.lifecycleSandbox("sb" + strconv.Itoa(index) + "-region-a")
					require.NoError(t, err)
					group.Go(func() { results[index] = sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) })
					if index == 0 {
						// Its request goes out before the others register.
						synctest.Wait()
					}
				}
				began := time.Now()
				time.Sleep(2500 * time.Millisecond)
				synctest.Wait()
				api.mu.Lock()
				api.holdBatch = nil
				before := len(api.batches)
				require.Equal(t, began, api.batchAt[0])
				if count > 1 {
					require.Equal(t, 2, before)
					require.Equal(t, began.Add(batchMinInterval), api.batchAt[1])
					require.Len(t, strings.Split(api.batches[1].Get("ids"), ","), count)
				} else {
					require.Equal(t, 1, before)
				}
				api.mu.Unlock()
				// When
				close(release)
				group.Wait()
				for _, err := range results {
					require.NoError(t, err)
				}
				time.Sleep(5 * time.Second)
				synctest.Wait()
				// Then: the answer decided every wait, so no request follows
				// it.
				api.mu.Lock()
				defer api.mu.Unlock()
				require.Len(t, api.batches, before)
			})
		})
	}
}

func TestSocketOnly_aHeldAnswerIsFollowedAtOnceForTheWaitsItLeftWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: two waits for running in one held batch (re-issued with the
		// second at 1 s); one sandbox runs, the other is still booting when
		// the held request is answered at 2.5 s, 1.5 s after it went out. No
		// jitter.
		release := make(chan struct{})
		var booted atomic.Bool
		api := newPipeAPI(t)
		api.status = func(id string) string {
			if id == "late-region-a" && !booted.Load() {
				return "booting"
			}
			return "running"
		}
		api.holdBatch = func(string) <-chan struct{} { return release }
		client := api.clientWithEvents(t, false)
		client.batches().random = func() float64 { return 0 }
		done := make(chan error, 2)
		for _, id := range []string{"early-region-a", "late-region-a"} {
			sandbox, err := client.lifecycleSandbox(id)
			require.NoError(t, err)
			go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) }()
			// The first wait's request goes out before the second registers.
			synctest.Wait()
		}
		time.Sleep(2500 * time.Millisecond)
		synctest.Wait()
		api.mu.Lock()
		api.holdBatch = nil
		before := len(api.batches)
		api.mu.Unlock()
		require.Equal(t, 2, before)
		// When
		answered := time.Now()
		close(release)
		require.NoError(t, <-done)
		synctest.Wait()
		// Then: the next round goes out at once (the same instant), carrying
		// only the wait still waiting.
		api.mu.Lock()
		require.Len(t, api.batches, before+1)
		next, nextAt := api.batches[before].Get("ids"), api.batchAt[before]
		api.mu.Unlock()
		require.Equal(t, "late-region-a", next)
		require.Equal(t, answered, nextAt)
		booted.Store(true)
		require.NoError(t, <-done)
	})
}

// The UUID spellings of one sandbox the API decodes, and spellings it does not
// (each the same in all three SDKs).
const spellingUUID = "0b8e4a8e-5d0c-4c8a-9f3e-2d1c0b9a8e70"

var (
	decodedSpellings = []string{
		spellingUUID, strings.ToUpper(spellingUUID),
		strings.ReplaceAll(spellingUUID, "-", ""), strings.ToUpper(strings.ReplaceAll(spellingUUID, "-", "")),
		"{" + spellingUUID + "}", "{" + strings.ToUpper(spellingUUID) + "}",
		"urn:uuid:" + spellingUUID, "urn:uuid:" + strings.ToUpper(spellingUUID),
	}
	undecodedSpellings = []string{
		"URN:UUID:" + spellingUUID, "Urn:uuid:" + spellingUUID,
		"{" + strings.ReplaceAll(spellingUUID, "-", "") + "}", "urn:uuid:" + strings.ReplaceAll(spellingUUID, "-", ""),
		"urn:uuid:{" + spellingUUID + "}", "uuid:" + spellingUUID, "{" + spellingUUID, spellingUUID + "}",
		"0b8e4a8e5-d0c-4c8a-9f3e-2d1c0b9a8e70", "0b8e-4a8e-5d0c-4c8a-9f3e2d1c0b9a8e70",
	}
)

func TestSocketOnly_sandboxIdentityDecodesTheUUIDSpellingsTheAPIAccepts(t *testing.T) {
	hexText := strings.ReplaceAll(spellingUUID, "-", "")
	for _, spelling := range decodedSpellings {
		require.Equal(t, hexText, sandboxIdentity(spelling), spelling)
	}
	for _, spelling := range undecodedSpellings {
		require.Equal(t, spelling, sandboxIdentity(spelling), spelling)
	}
}

func TestSocketOnly_aDeleteByABracedOrURNSpellingMatchesTheCanonicalAnswer(t *testing.T) {
	raw, decodeErr := hex.DecodeString(strings.ReplaceAll(spellingUUID, "-", ""))
	require.NoError(t, decodeErr)
	canonical := "sbx_" + base58Encode(raw)
	for _, spelling := range []string{"{" + spellingUUID + "}", "urn:uuid:" + spellingUUID} {
		t.Run(spelling, func(t *testing.T) {
			// Given: the API decodes the spelling and answers with the
			// sandbox's canonical id, still deleting.
			item := sandboxFixture(canonical)
			item["status"] = "deleting"
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"DELETE /sandboxes/{id}":    jsonHandler(t, map[string]string{}),
				"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
			})
			disabled := false
			client := newTestClient(t, fake.Server, WithSandboxEvents(SandboxEventsConfig{Enabled: &disabled}))
			sandbox, err := client.lifecycleSandbox(spelling)
			require.NoError(t, err)
			// When
			err = sandbox.Delete(t.Context(), &LifecycleWaitOptions{Timeout: 1500 * time.Millisecond})
			// Then: the item answers the spelling: the delete is not done while
			// it is present.
			require.ErrorIs(t, err, ErrRequestTimeout)
			require.NotEqual(t, SandboxStateDestroyed, sandbox.State())
		})
	}
}

func TestSocketOnly_anUnrequestedItemBesideAnIDTheSDKCannotDecodeLeavesItUnknown(t *testing.T) {
	for _, test := range []struct {
		requested string
		missing   bool
	}{{"victim", false}, {spellingUUID, true}} {
		t.Run(test.requested, func(t *testing.T) {
			// Given: the answer omits the requested id and carries a
			// well-formed item no request named.
			item := sandboxFixture("11111111-2222-4333-8444-555555555555")
			item["status"] = "deleting"
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"DELETE /sandboxes/{id}":    jsonHandler(t, map[string]string{}),
				"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
			})
			disabled := false
			client := newTestClient(t, fake.Server, WithSandboxEvents(SandboxEventsConfig{Enabled: &disabled}))
			sandbox, err := client.lifecycleSandbox(test.requested)
			require.NoError(t, err)
			// When
			err = sandbox.Delete(t.Context(), &LifecycleWaitOptions{Timeout: 1500 * time.Millisecond})
			// Then: beside a requested id the SDK cannot decode, the item may be
			// its answer, so it is not concluded missing; when the requested id
			// decodes, the item is another sandbox and the delete is done.
			if test.missing {
				require.NoError(t, err)
				require.Equal(t, SandboxStateDestroyed, sandbox.State())
			} else {
				require.ErrorIs(t, err, ErrRequestTimeout)
				require.NotEqual(t, SandboxStateDestroyed, sandbox.State())
			}
		})
	}
}

func TestSocketOnly_bracedAndURNUUIDSpellingsCarryNoRegionTag(t *testing.T) {
	for _, spelling := range []string{"braced", "urn"} {
		t.Run(spelling, func(t *testing.T) {
			// Given: 500 sandboxes named by braced or URN UUIDs, whose
			// hyphens are the UUID's, not a region tag.
			spell := func(index int) string {
				uuidText := fmt.Sprintf("0b8e4a8e-%04x-4c8a-9f3e-2d1c0b9a8e70", index+1)
				if spelling == "braced" {
					return "{" + uuidText + "}"
				}
				return "urn:uuid:" + uuidText
			}
			require.Empty(t, regionOf(spell(0)))
			api := newSocketOnlyAPI(t, func(string) string { return "running" })
			client := api.client(t, api.server(), false)
			ids := make([]string, 500)
			for index := range ids {
				ids[index] = spell(index)
			}
			// When
			_, results := waitAll(t, client, ids, func(sandbox *Sandbox) error {
				return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second})
			})
			// Then: they share batches of up to 200, not one request each
			// under a bogus region.
			for _, err := range results {
				require.NoError(t, err)
			}
			_, batches, _, _ := api.counts()
			require.LessOrEqual(t, batches, 5)
		})
	}
}

func TestSocketOnly_onTheRealHubATargetDeliveredBeforeTheFinalChecksReadAnswersWins(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	// Given: a real API, socket and hub. The socket answers the first
	// subscribe (booting) and not the final check's re-subscribe, so the
	// check's one read goes out (at about 4.4 s of a 5 s budget, no jitter);
	// the read is held and will show an older failed.
	gate := make(chan struct{})
	api := newSocketOnlyAPI(t, func(string) string { return "failed" })
	api.answer = func(string) string { return "booting" }
	api.unanswered = func(n int) bool { return n > 1 }
	api.holdBatch = func(string) <-chan struct{} { return gate }
	client := api.client(t, api.server(), true)
	base, ok := client.stateSource.(*eventsStateSource)
	require.True(t, ok)
	watched := make(chan events.WatchLiveness, 1)
	client.stateSource = sourceFunc(func(ctx context.Context, id, region string) (
		<-chan stateObservation, func(), events.WatchLiveness,
	) {
		ch, release, live := base.watch(ctx, id, region)
		live.Jitter = func(d time.Duration) time.Duration { return d }
		watched <- live
		return ch, release, live
	})
	sandbox, err := client.lifecycleSandbox("sbx-region-a")
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second}) }()
	live := <-watched
	require.Eventually(t, func() bool {
		_, batches, _, _ := api.counts()
		return batches == 1
	}, 10*time.Second, 5*time.Millisecond)
	reader := client.batches()
	reader.mu.Lock()
	var member *batchMember
	for _, slots := range reader.slots {
		for _, slot := range slots {
			if len(slot.members) > 0 {
				member = slot.members[0]
			}
		}
	}
	reader.mu.Unlock()
	require.NotNil(t, member)
	// The wait is slow to apply the first frame (the confirmations book is
	// held), so the later ones, the target last, wait in the watch's
	// channel and backlog.
	book := client.confirmations()
	book.mu.Lock()
	held := true
	defer func() {
		if held {
			book.mu.Unlock()
		}
	}()
	api.frames <- `{"type":"event","id":"sbx-region-a","status":"booting","version":101}`
	require.Eventually(t, func() bool { return live.Delivered() >= 2 }, 5*time.Second, time.Millisecond)
	api.frames <- `{"type":"event","id":"sbx-region-a","status":"booting","version":102}`
	api.frames <- `{"type":"event","id":"sbx-region-a","status":"running","version":103}`
	require.Eventually(t, func() bool { return live.Delivered() >= 4 }, 5*time.Second, time.Millisecond)
	// When: the read's answer is ready together with the delivered target.
	close(gate)
	require.Eventually(t, func() bool { return len(member.results) == 1 }, 5*time.Second, time.Millisecond)
	book.mu.Unlock()
	held = false
	// Then: the target the hub delivered first wins over the read.
	require.NoError(t, <-done)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	_, batches, _, _ := api.counts()
	require.Equal(t, 1, batches)
}

func TestSocketOnly_aRoutingMoveRegroupsTheBatchedReadsByEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the mints answer 404, so every wait is read in batches; a's
		// region learned "old" and c's "new".
		api := newSocketOnlyAPI(t, func(string) string { return "booting" })
		api.mint = func(int) (int, http.Header) { return http.StatusNotFound, nil }
		client := api.pipeClient(t)
		source, ok := client.stateSource.(*eventsStateSource)
		require.True(t, ok)
		hub := source.hub
		hub.Learn("region-a", "old")
		hub.Learn("region-c", "new")
		ended := make(chan error, 2)
		for _, id := range []string{"a-region-a", "c-region-c"} {
			sandbox, err := client.lifecycleSandbox(id)
			require.NoError(t, err)
			go func() { ended <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}) }()
		}
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		api.mu.Lock()
		before := len(api.batches)
		api.mu.Unlock()
		require.Equal(t, 2, before)
		// When: a's region learns "new".
		hub.Learn("region-a", "new")
		time.Sleep(5 * time.Second)
		synctest.Wait()
		// Then: from a's next round on, a and c are read together (Go
		// re-places a member before its batch's next round, so c's batch may
		// send once more alone before that); no request mixes endpoints.
		api.mu.Lock()
		later := slices.Clone(api.batches[before:])
		api.mu.Unlock()
		require.GreaterOrEqual(t, len(later), 3)
		for index, batch := range later {
			ids := strings.Split(batch["ids"][0], ",")
			slices.Sort(ids)
			if index == 0 && len(ids) == 1 {
				require.Equal(t, []string{"c-region-c"}, ids)
				continue
			}
			require.Equal(t, []string{"a-region-a", "c-region-c"}, ids)
		}
		// The waits run out.
		for range 2 {
			require.ErrorIs(t, <-ended, ErrRequestTimeout)
		}
	})
}

func TestSocketOnly_aFailedConfirmingBatchRaisesTheReportNeverANotFound(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusNotImplemented, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: two Deletes on one socket; their failed reports fall
				// due together, so one batch-wait request confirms them.
				api := newSocketOnlyAPI(t, func(string) string { return "booting" })
				client := api.pipeClient(t)
				client.confirmBatches().random = func() float64 { return 0 }
				ids := []string{"a-region-a", "b-region-a"}
				done := make(chan error, len(ids))
				for _, id := range ids {
					sandbox, err := client.lifecycleSandbox(id)
					require.NoError(t, err)
					go func() { done <- sandbox.Delete(t.Context(), &LifecycleWaitOptions{Timeout: 30 * time.Second}) }()
				}
				time.Sleep(time.Second)
				synctest.Wait()
				// When: the request fails (a 404 of the route itself, a 501, a 503).
				api.mu.Lock()
				api.batchStatus = status
				api.mu.Unlock()
				for _, id := range ids {
					api.frames <- `{"type":"event","id":"` + id + `","status":"failed","version":100000}`
				}
				// Then: a failed confirming read leaves the report standing: each
				// Delete returns the reported state, never a completed delete.
				for range ids {
					var terminal *SandboxTerminalStateError
					require.ErrorAs(t, <-done, &terminal)
					require.Equal(t, SandboxStateError, terminal.State)
				}
				single, batches, _, _ := api.counts()
				require.Zero(t, single)
				require.Equal(t, 1, batches)
			})
		})
	}
}
