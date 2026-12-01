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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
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
	finished     sync.WaitGroup
}

func newSocketOnlyAPI(t *testing.T, status func(string) string) *socketOnlyAPI {
	t.Helper()
	return &socketOnlyAPI{
		t: t, status: status, frames: make(chan string, 64),
		mint: func(int) (int, http.Header) { return http.StatusOK, nil },
	}
}

func (a *socketOnlyAPI) server() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /events/{region}/ticket", func(w http.ResponseWriter, _ *http.Request) {
		a.mu.Lock()
		a.mints = append(a.mints, time.Now())
		status, header := a.mint(len(a.mints))
		a.mu.Unlock()
		for key, values := range header {
			w.Header()[key] = values
		}
		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			writeJSON(a.t, w, map[string]string{"code": http.StatusText(status), "message": "refused", "source": "API"})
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
		hold, failure := a.holdBatch, a.batchStatus
		var headers http.Header
		if a.batchHeaders != nil {
			headers = a.batchHeaders(len(a.batches))
		}
		a.mu.Unlock()
		if failure != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(failure)
			writeJSON(a.t, w, map[string]string{"code": http.StatusText(failure), "message": "refused", "source": "API"})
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
		a.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	})
	mux.HandleFunc("DELETE /sandboxes/{id}", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(a.t, w, struct{}{})
	})
	server := httptest.NewServer(mux)
	a.t.Cleanup(server.Close)
	return server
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
		answer := a.answer
		a.mu.Unlock()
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
	// When
	_, results := waitAll(t, client, ids, func(sandbox *Sandbox) error {
		return sandbox.Wait(t.Context(), &WaitOptions{Timeout: 1200 * time.Millisecond})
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
	// Given: the sandbox starts without an event for it.
	var mu sync.Mutex
	status := "booting"
	api := newSocketOnlyAPI(t, func(string) string {
		mu.Lock()
		defer mu.Unlock()
		return status
	})
	client := api.client(t, api.server(), true)
	sandbox, err := client.lifecycleSandbox("sbx-region-a")
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 2 * time.Second}) }()
	require.Eventually(t, func() bool {
		api.mu.Lock()
		defer api.mu.Unlock()
		return len(api.subscribes) == 1
	}, 5*time.Second, 5*time.Millisecond)
	mu.Lock()
	status = "running"
	mu.Unlock()
	// When
	err = <-done
	// Then
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, sandbox.State())
	single, batches, _, _ := api.counts()
	require.Zero(t, single)
	require.Zero(t, batches)
}

func TestSocketOnly_aTerminalEventIsConfirmedByASnapshotNotARead(t *testing.T) {
	for _, test := range []struct {
		name, confirmed string
		want            SandboxState
	}{
		{"confirmed", "failed", SandboxStateError},
		{"contradicted", "running", SandboxStateStarted},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: the socket reports failed; the subscribe that confirms it
			// answers test.confirmed.
			var mu sync.Mutex
			subscribes := 0
			api := newSocketOnlyAPI(t, func(string) string { return "booting" })
			api.answer = func(string) string {
				mu.Lock()
				defer mu.Unlock()
				subscribes++
				if subscribes == 1 {
					return "booting"
				}
				return test.confirmed
			}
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
			// Then: a fresh subscribe was sent, and its snapshot decided.
			if test.want == SandboxStateError {
				var terminal *SandboxTerminalStateError
				require.ErrorAs(t, err, &terminal)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, test.want, sandbox.State())
			single, batches, _, _ := api.counts()
			require.Zero(t, single)
			require.Zero(t, batches)
			api.mu.Lock()
			defer api.mu.Unlock()
			require.Len(t, api.subscribes, 2)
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
	single, batches, mints, _ := api.counts()
	require.Zero(t, single)
	require.Zero(t, mints)
	require.Equal(t, 2, batches)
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
	// Given: three mints refused with a one-second retry hint, then a ticket.
	api := newSocketOnlyAPI(t, func(string) string { return "booting" })
	api.mint = func(count int) (int, http.Header) {
		if count <= 3 {
			return http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}}
		}
		return http.StatusOK, nil
	}
	client := api.client(t, api.server(), true)
	sandbox, err := client.lifecycleSandbox("sbx-region-a")
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) }()
	// When: the socket opens after the refusals.
	require.Eventually(t, func() bool {
		api.mu.Lock()
		defer api.mu.Unlock()
		return len(api.subscribes) == 1
	}, 10*time.Second, 5*time.Millisecond)
	_, readsMeanwhile, _, _ := api.counts()
	time.Sleep(1500 * time.Millisecond)
	_, readsAfter, _, _ := api.counts()
	api.frames <- `{"type":"snapshot","id":"sbx-region-a","status":"running","version":150}`
	// Then: the wait was read in batches meanwhile, not after the socket
	// opened; each mint waited out the hint; three refusals did not open the
	// failed-connect fallback window.
	require.NoError(t, <-done)
	require.Positive(t, readsMeanwhile)
	require.LessOrEqual(t, readsAfter, readsMeanwhile+1)
	single, _, mints, sockets := api.counts()
	require.Zero(t, single)
	require.Equal(t, 4, mints)
	require.Equal(t, 1, sockets)
	api.mu.Lock()
	defer api.mu.Unlock()
	for index := 1; index < len(api.mints); index++ {
		require.GreaterOrEqual(t, api.mints[index].Sub(api.mints[index-1]), 990*time.Millisecond)
	}
}

func TestSocketOnly_aWaitThatStartsWhileABatchIsHeldIsReadAtOnce(t *testing.T) {
	// Given: a held batch stays on the wire.
	release := make(chan struct{})
	api := newSocketOnlyAPI(t, func(string) string { return "running" })
	api.holdBatch = func(ids string) <-chan struct{} {
		if ids == "held-region-a" {
			return release
		}
		return nil
	}
	client := api.client(t, api.server(), false)
	held, err := client.lifecycleSandbox("held-region-a")
	require.NoError(t, err)
	late, err := client.lifecycleSandbox("late-region-a")
	require.NoError(t, err)
	heldDone := make(chan error, 1)
	go func() { heldDone <- held.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}) }()
	require.Eventually(t, func() bool {
		_, batches, _, _ := api.counts()
		return batches == 1
	}, 5*time.Second, 5*time.Millisecond)
	// When
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.NoError(t, late.Wait(ctx, &WaitOptions{Timeout: 30 * time.Second}))
	// Then: the late wait got a request of its own.
	api.mu.Lock()
	require.Len(t, api.batches, 2)
	require.Equal(t, "late-region-a", api.batches[1]["ids"][0])
	api.mu.Unlock()
	select {
	case err = <-heldDone:
		t.Fatalf("the held wait ended early: %v", err)
	default:
	}
	close(release)
	require.NoError(t, <-heldDone)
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
			return http.Header{"X-Daytona-Cells-Failed": {"cell-b"}}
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
	api.batchHeaders = func(int) http.Header { return http.Header{"X-Daytona-Cells-Failed": {"cell-b"}} }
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
		read = append(read, strings.Split(batch["ids"][0], ",")...)
		require.Less(t, len(api.rawQueries[index]), batchMaxQueryBytes)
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
			// Then: the request's error, never a destroyed sandbox.
			var detail *Error
			require.ErrorAs(t, err, &detail)
			require.Equal(t, status, detail.StatusCode)
			require.NotEqual(t, SandboxStateDestroyed, sandbox.State())
			_, batches, _, _ := api.counts()
			require.Equal(t, 1, batches)
		})
	}
}
