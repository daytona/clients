// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// How many requests a wait spends: the reads the server answers at once are
// spaced out, a stop's long poll is held through stopping, a fork waits for the
// state its source moves to, a held process wait round needs no record read,
// and a failed token refresh is not retried on every call.
// sdk-python/tests/test_wait_request_budget.py and
// sdk-typescript/tests/wait-request-budget.test.ts hold the same expectations.

func TestPollSpacingDoublesWhileTheStateStays(t *testing.T) {
	// Given a fresh spacing.
	var spacing pollSpacing
	// When the same state is answered at once six times, then a new one.
	pauses := make([]time.Duration, 0, 6)
	for range 6 {
		pauses = append(pauses, spacing.observe("pending", 0))
	}
	changed := spacing.observe("running", 0)
	// Then the spacing doubles up to two seconds and resets on the change.
	require.Equal(t, []time.Duration{
		200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond,
		1600 * time.Millisecond, 2 * time.Second, 2 * time.Second,
	}, pauses)
	require.Equal(t, 200*time.Millisecond, changed)
}

func TestPollSpacingFollowsALongReadAtOnce(t *testing.T) {
	// Given a spacing that already grew.
	var spacing pollSpacing
	spacing.observe("pending", 0)
	spacing.observe("pending", 0)
	// When a read the server held answers the same state.
	pause := spacing.observe("pending", waitSlice)
	// Then no pause is due before the next read.
	require.Zero(t, pause)
}

func TestPollSpacingDoublesForReadsSlowerThanItsFloor(t *testing.T) {
	// Given a slow network: every read takes 300 ms.
	var spacing pollSpacing
	pauses := make([]time.Duration, 0, 5)
	for range 5 {
		pauses = append(pauses, spacing.observe("pending", 300*time.Millisecond))
	}
	// Then the next read still starts the grown spacing after this one began.
	require.Equal(t, []time.Duration{
		0, 100 * time.Millisecond, 500 * time.Millisecond, 1300 * time.Millisecond, 1700 * time.Millisecond,
	}, pauses)
}

func TestProcessWaitExpiredRound(t *testing.T) {
	exitCode := 124
	for _, test := range []struct {
		name       string
		noTimeout  bool
		result     WaitResult
		lastRound  bool
		deadline   time.Time
		skipRecord bool
	}{
		{"bare, no deadline", true, WaitResult{Reason: ProcessReasonTimedOut}, false, time.Time{}, true},
		{"bare, budget left", true, WaitResult{Reason: ProcessReasonTimedOut}, false, time.Now().Add(time.Hour), true},
		{"execution timeout", false, WaitResult{Reason: ProcessReasonTimedOut}, false, time.Time{}, false},
		{"exit code", true, WaitResult{Reason: ProcessReasonTimedOut, ExitCode: &exitCode}, false, time.Time{}, false},
		{"signal", true, WaitResult{Reason: ProcessReasonTimedOut, RawSignal: "KILL"}, false, time.Time{}, false},
		{"last round", true, WaitResult{Reason: ProcessReasonTimedOut}, true, time.Now().Add(time.Hour), false},
		{"answered after the budget", true, WaitResult{Reason: ProcessReasonTimedOut}, false, time.Now().Add(-time.Millisecond), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			handle := &ProcessHandle{}
			handle.noExecutionTimeout.Store(test.noTimeout)
			result := test.result
			require.Equal(t, test.skipRecord, handle.expiredRound(&result, test.lastRound, test.deadline))
		})
	}
}

func TestForkWaitTargetsFollowTheSourceTransition(t *testing.T) {
	memoryOff := false
	for _, test := range []struct {
		state   SandboxState
		class   SandboxClass
		memory  *bool
		targets []SandboxState
	}{
		{SandboxStateStarted, SandboxClassLinux, nil, []SandboxState{SandboxStateStarted}},
		{SandboxStateCreating, SandboxClassLinux, nil, []SandboxState{SandboxStateStarted}},
		{SandboxStateQueued, SandboxClassLinux, nil, []SandboxState{SandboxStateStarted}},
		{SandboxStateStarting, SandboxClassMacOS, nil, []SandboxState{SandboxStateStarted}},
		{SandboxStatePaused, SandboxClassLinux, nil, []SandboxState{SandboxStatePaused}},
		{SandboxStatePausing, SandboxClassLinux, nil, []SandboxState{SandboxStatePaused}},
		{SandboxStatePausing, SandboxClassLinux, &memoryOff, []SandboxState{SandboxStateStopped}},
		{SandboxStatePaused, SandboxClassMacOS, nil, []SandboxState{SandboxStateStopped}},
		{SandboxStatePaused, SandboxClassUnknown, nil, []SandboxState{SandboxStatePaused, SandboxStateStopped}},
		{SandboxStatePausing, SandboxClassUnknown, &memoryOff, []SandboxState{SandboxStateStopped}},
		{SandboxStateStopping, SandboxClassLinux, nil, []SandboxState{SandboxStateStopped}},
		{SandboxStateUnknown, SandboxClassLinux, nil, []SandboxState{SandboxStateStarted, SandboxStatePaused, SandboxStateStopped}},
		{SandboxStateError, SandboxClassLinux, nil, []SandboxState{SandboxStateStarted, SandboxStatePaused, SandboxStateStopped}},
	} {
		t.Run(string(test.state)+"/"+string(test.class), func(t *testing.T) {
			require.Equal(t, test.targets, forkWaitTargets(SandboxInfo{State: test.state, Class: test.class}, test.memory))
		})
	}
}

func TestStopReadsStoppingOnceThenHoldsUntilStopped(t *testing.T) {
	// Given a stop the first read finds still stopping.
	stopping, stopped := sandboxFixture("sbx"), sandboxFixture("sbx")
	stopping["status"], stopped["status"] = "stopping", "stopped"
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/stop": jsonHandler(t, map[string]string{"id": "sbx", "status": "stopping"}),
		"GET /sandboxes/sbx":       sequence(jsonHandler(t, stopping), jsonHandler(t, stopped)),
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.newSandbox(sandboxInit{Info: SandboxInfo{ID: "sbx", State: SandboxStateStarted, RawState: "running"}})
	require.NoError(t, err)
	// When the stop waits without the events stream.
	require.NoError(t, sandbox.Stop(t.Context(), nil))
	// Then the second read holds with wait_exact: stopping no longer answers it.
	requests := fake.requests()
	require.Len(t, requests, 3)
	require.Equal(t, "stopped", requests[1].Query.Get("wait"))
	require.Empty(t, requests[1].Query.Get("wait_exact"))
	require.Equal(t, "stopped", requests[2].Query.Get("wait_exact"))
	require.Empty(t, requests[2].Query.Get("wait"))
	require.Equal(t, SandboxStateStopped, sandbox.State())
}

func TestForkOfASourceReadWhileItStartsWaitsForStarted(t *testing.T) {
	// Given a source read that lags the start the API already saw: it is
	// forked as a running sandbox, so its fork comes up started.
	source, pending, running := sandboxFixture("src"), sandboxFixture("fork"), sandboxFixture("fork")
	source["status"], source["persistent"] = "pending", true
	pending["status"], running["status"] = "pending", "running"
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/src":       jsonHandler(t, source),
		"POST /sandboxes/src/fork": jsonHandler(t, map[string]string{"id": "fork", "status": "pending", "forked_from": "src"}),
		"GET /sandboxes/fork":      sequence(jsonHandler(t, pending), jsonHandler(t, running)),
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.newSandbox(sandboxInit{Info: SandboxInfo{ID: "src", Class: SandboxClassLinux}})
	require.NoError(t, err)
	// When it forks with the default readiness wait.
	started := time.Now()
	fork, err := sandbox.Fork(t.Context(), nil)
	// Then the wait ends at started instead of waiting out its budget for stopped.
	require.NoError(t, err)
	require.Equal(t, SandboxStateStarted, fork.State())
	require.Less(t, time.Since(started), 10*time.Second)
	requests := fake.requests()
	require.Equal(t, "running", requests[len(requests)-1].Query.Get("wait"))
}

func TestWaitForSeveralStatesSpacesOutReadsOfAnUnchangedState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a sandbox that stays pending for three reads.
		pending, stopped := sandboxFixture("sbx"), sandboxFixture("sbx")
		pending["status"], stopped["status"] = "pending", "stopped"
		began := time.Now()
		var reads []time.Duration
		var queries []string
		answer := sequence(jsonHandler(t, pending), jsonHandler(t, pending), jsonHandler(t, pending), jsonHandler(t, stopped))
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			reads = append(reads, time.Since(began))
			queries = append(queries, r.URL.RawQuery)
			answer(w, r)
		})
		// When it waits for either of two states (plain reads, no long poll).
		require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{SandboxStateStopped, SandboxStatePaused}}))
		// Then the batched reads are a second apart after the first, growing
		// to two seconds while the state stays.
		require.Equal(t, []time.Duration{0, time.Second, 3 * time.Second, 5 * time.Second}, reads)
		require.Equal(t, []string{"", "", "", ""}, queries)
	})
}

func TestWaitRetriesAFailedReadNoSoonerThanItsSpacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given two unchanged answers (spacing 2 s), a transient failure, then the target.
		pending, stopped := sandboxFixture("sbx"), sandboxFixture("sbx")
		pending["status"], stopped["status"] = "pending", "stopped"
		began := time.Now()
		var reads []time.Duration
		answer := sequence(jsonHandler(t, pending), jsonHandler(t, pending),
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				writeJSON(t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "source": SourceAPI, "message": "busy"})
			},
			jsonHandler(t, stopped))
		sandbox := virtualWaitSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			reads = append(reads, time.Since(began))
			answer(w, r)
		})
		// When it waits for either of two states.
		require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{SandboxStateStopped, SandboxStatePaused}}))
		// Then the failed read is retried after the grown spacing (2 s), not
		// the 200 ms backoff.
		require.Equal(t, []time.Duration{0, time.Second, 3 * time.Second, 5 * time.Second}, reads)
	})
}

func TestProcessWaitReadsNoRecordAfterARoundThatExpired(t *testing.T) {
	// Given a process with no execution timeout whose first round expires.
	sandbox, fake := processTestSandbox(t, map[string]http.HandlerFunc{
		"POST /processes": jsonHandler(t, processFixture("p")),
		"GET /processes/p/wait": sequence(
			jsonHandler(t, map[string]string{"reason": "timed_out"}),
			jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 0}),
		),
		"GET /processes/p": func(http.ResponseWriter, *http.Request) {
			t.Error("unexpected process record read")
		},
	})
	handle, err := sandbox.Process().Start(t.Context(), "sleep 1", nil)
	require.NoError(t, err)
	// When it waits with a budget longer than one round.
	result, err := handle.Wait(t.Context(), &WaitProcessOptions{Timeout: 10 * time.Minute})
	// Then `timed_out` is read as an expired round, without a record read.
	require.NoError(t, err)
	require.Equal(t, ProcessReasonExited, result.Reason)
	require.Len(t, fake.requests(), 3)
}

func TestProcessGetThatShowsNoExecutionTimeoutSparesTheWaitsRecordRead(t *testing.T) {
	// Given a reconnected handle whose Get showed no execution timeout.
	sandbox, fake := processTestSandbox(t, map[string]http.HandlerFunc{
		"GET /processes/p": jsonHandler(t, processFixture("p")),
		"GET /processes/p/wait": sequence(
			jsonHandler(t, map[string]string{"reason": "timed_out"}),
			jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 0}),
		),
	})
	handle, err := sandbox.Process().Connect("p")
	require.NoError(t, err)
	_, err = handle.Get(t.Context())
	require.NoError(t, err)
	// When its wait's first round answers a bare timed_out.
	result, err := handle.Wait(t.Context(), &WaitProcessOptions{Timeout: 10 * time.Minute})
	// Then no record read follows that round.
	require.NoError(t, err)
	require.Equal(t, ProcessReasonExited, result.Reason)
	paths := make([]string, 0, 3)
	for _, request := range fake.requests() {
		paths = append(paths, request.Path)
	}
	require.Equal(t, []string{"/processes/p", "/processes/p/wait", "/processes/p/wait"}, paths)
}

func TestProcessWaitReadsTheRecordAfterTheRoundThatSpendsTheBudget(t *testing.T) {
	// Given a process with no execution timeout and a budget shorter than a round.
	sandbox, fake := processTestSandbox(t, map[string]http.HandlerFunc{
		"POST /processes":       jsonHandler(t, processFixture("p")),
		"GET /processes/p/wait": jsonHandler(t, map[string]string{"reason": "timed_out"}),
		"GET /processes/p":      jsonHandler(t, processFixture("p")),
	})
	handle, err := sandbox.Process().Start(t.Context(), "sleep 600", nil)
	require.NoError(t, err)
	// When its only round ends timed_out.
	result, err := handle.Wait(t.Context(), &WaitProcessOptions{Timeout: 50 * time.Millisecond})
	// Then the record is read after it, so a process that ended with it is reported.
	require.NoError(t, err)
	require.Equal(t, ProcessReasonTimedOut, result.Reason)
	paths := make([]string, 0, 3)
	for _, request := range fake.requests() {
		paths = append(paths, request.Path)
	}
	require.Equal(t, []string{"/processes", "/processes/p/wait", "/processes/p"}, paths[:3])
}

func TestProcessStartWithAMalformedRecordKeepsReadingTheRecord(t *testing.T) {
	// Given a create response the SDK cannot parse in full.
	record := processFixture("p")
	delete(record, "createdAt")
	sandbox, fake := processTestSandbox(t, map[string]http.HandlerFunc{
		"POST /processes": jsonHandler(t, record),
		"GET /processes/p/wait": sequence(
			jsonHandler(t, map[string]string{"reason": "timed_out"}),
			jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 0}),
		),
		"GET /processes/p": jsonHandler(t, processFixture("p")),
	})
	handle, err := sandbox.Process().Start(t.Context(), "sleep 1", nil)
	require.Error(t, err)
	require.NotNil(t, handle)
	// When the caller waits on the handle it got back.
	_, err = handle.Wait(t.Context(), &WaitProcessOptions{Timeout: 10 * time.Minute})
	// Then the unparsed record proved nothing: the round is checked against the record.
	require.NoError(t, err)
	paths := make([]string, 0, 4)
	for _, request := range fake.requests() {
		paths = append(paths, request.Path)
	}
	require.Equal(t, []string{"/processes", "/processes/p/wait", "/processes/p", "/processes/p/wait"}, paths)
}

func TestProcessWaitReadsTheRecordOfAProcessWithAnExecutionTimeout(t *testing.T) {
	// Given a process with its own execution timeout.
	record := processFixture("p")
	record["timeoutMs"] = 600000
	sandbox, fake := processTestSandbox(t, map[string]http.HandlerFunc{
		"POST /processes": jsonHandler(t, record),
		"GET /processes/p/wait": sequence(
			jsonHandler(t, map[string]string{"reason": "timed_out"}),
			jsonHandler(t, map[string]any{"reason": "exited", "exitCode": 0}),
		),
		"GET /processes/p": jsonHandler(t, record),
	})
	handle, err := sandbox.Process().Start(t.Context(), "sleep 1", &ProcessStartOptions{ExecutionTimeout: 10 * time.Minute})
	require.NoError(t, err)
	// When it waits.
	result, err := handle.Wait(t.Context(), &WaitProcessOptions{Timeout: 10 * time.Minute})
	// Then `timed_out` may be its own deadline: the record decides.
	require.NoError(t, err)
	require.Equal(t, ProcessReasonExited, result.Reason)
	paths := make([]string, 0, 4)
	for _, request := range fake.requests() {
		paths = append(paths, request.Path)
	}
	require.Equal(t, []string{"/processes", "/processes/p/wait", "/processes/p", "/processes/p/wait"}, paths)
}

func TestSandboxTokenRefreshFailureIsRetriedAfterAPause(t *testing.T) {
	// Given a still-valid token inside its refresh lead and a failing mint.
	var mu sync.Mutex
	mints := 0
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/access-token": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			mints++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			writeJSON(t, w, map[string]string{"code": "RATE_LIMITED", "source": SourceAPI, "message": "slow down"})
		},
		"GET /toolbox/sbx/files": jsonHandler(t, struct{}{}),
	})
	client := newTestClient(t, fake.Server)
	now := time.Now()
	expiry := now.Add(50 * time.Second)
	sandbox, err := client.newSandbox(sandboxInit{
		Info: SandboxInfo{ID: "sbx"}, ToolboxURL: fake.Server.URL + "/toolbox",
		AccessToken: "old", AccessTokenExpiresAt: expiry, FromCreate: true,
	})
	require.NoError(t, err)
	sandbox.auth.cache.now = func() time.Time { return now }
	// When three calls follow the failed refresh, the last after the retry hint.
	require.NoError(t, sandbox.toolbox().do(t.Context(), toolboxRequest{Path: "/files"}))
	now = now.Add(10 * time.Second)
	require.NoError(t, sandbox.toolbox().do(t.Context(), toolboxRequest{Path: "/files"}))
	mu.Lock()
	require.Equal(t, 1, mints)
	mu.Unlock()
	now = now.Add(21 * time.Second)
	require.NoError(t, sandbox.toolbox().do(t.Context(), toolboxRequest{Path: "/files"}))
	// Then the still-valid token served every call, and only the call after
	// the hint retried the mint.
	mu.Lock()
	require.Equal(t, 2, mints)
	mu.Unlock()
	for _, request := range fake.requests() {
		if request.Path == "/toolbox/sbx/files" {
			require.Equal(t, "Bearer old", request.Header.Get("Authorization"))
		}
	}
}

func TestSandboxTokenRefreshFailureSendsTheCachesLatestToken(t *testing.T) {
	// Given a still-valid token inside its refresh lead, and a mint that fails
	// after a concurrent 401 re-mint replaced the cached token.
	var cache atomic.Pointer[tokenCache]
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/access-token": func(w http.ResponseWriter, _ *http.Request) {
			replaced := cache.Load()
			replaced.mu.Lock()
			replaced.value = cachedToken{token: "new", expiresAt: time.Now().Add(time.Hour)}
			replaced.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			writeJSON(t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "source": SourceAPI, "message": "busy"})
		},
		"GET /toolbox/sbx/files": jsonHandler(t, struct{}{}),
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.newSandbox(sandboxInit{
		Info: SandboxInfo{ID: "sbx"}, ToolboxURL: fake.Server.URL + "/toolbox",
		AccessToken: "old", AccessTokenExpiresAt: time.Now().Add(50 * time.Second), FromCreate: true,
	})
	require.NoError(t, err)
	cache.Store(&sandbox.auth.cache)
	// When a call follows the failed refresh.
	require.NoError(t, sandbox.toolbox().do(t.Context(), toolboxRequest{Path: "/files"}))
	// Then it sends the token the re-mint left, not the one read before the refresh.
	calls := 0
	for _, request := range fake.requests() {
		if request.Path == "/toolbox/sbx/files" {
			calls++
			require.Equal(t, "Bearer new", request.Header.Get("Authorization"))
		}
	}
	require.Equal(t, 1, calls)
}

func TestSandboxTokenRefreshItsOnlyCallerAbandonedIsNotRetriedAtOnce(t *testing.T) {
	// Given a still-valid token inside its refresh lead, and a mint that fails
	// after the only caller waiting on it gave up.
	var mu sync.Mutex
	mints := 0
	release := make(chan struct{})
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/sbx/access-token": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			mints++
			mu.Unlock()
			<-release
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			writeJSON(t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "source": SourceAPI, "message": "busy"})
		},
		"GET /toolbox/sbx/files": jsonHandler(t, struct{}{}),
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.newSandbox(sandboxInit{
		Info: SandboxInfo{ID: "sbx"}, ToolboxURL: fake.Server.URL + "/toolbox",
		AccessToken: "old", AccessTokenExpiresAt: time.Now().Add(50 * time.Second), FromCreate: true,
	})
	require.NoError(t, err)
	abandoned, cancel := context.WithCancel(t.Context())
	cancel()
	token, err := sandbox.auth.bearer(abandoned)
	require.NoError(t, err)
	require.Equal(t, "old", token)
	// The abandoned caller started the shared mint, which runs on without it.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return mints == 1
	}, 5*time.Second, 10*time.Millisecond)
	close(release)
	require.Eventually(t, func() bool {
		sandbox.auth.cache.mu.Lock()
		defer sandbox.auth.cache.mu.Unlock()
		return sandbox.auth.cache.flight == nil
	}, 5*time.Second, 10*time.Millisecond)
	// When the next call follows while the pause lasts.
	require.NoError(t, sandbox.toolbox().do(t.Context(), toolboxRequest{Path: "/files"}))
	// Then it sends the held token and no mint of its own.
	mu.Lock()
	require.Equal(t, 1, mints)
	mu.Unlock()
	for _, request := range fake.requests() {
		if request.Path == "/toolbox/sbx/files" {
			require.Equal(t, "Bearer old", request.Header.Get("Authorization"))
		}
	}
}

func TestWaitANewcomerPullsAnIdleBatchsNextRoundInToTheMinimumInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a batch whose interval grew to 2 s (rounds at 0, 1 and 3 s).
		began := time.Now()
		type round struct {
			at  time.Duration
			ids string
		}
		var mu sync.Mutex
		var rounds []round
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			ids := r.URL.Query().Get("ids")
			mu.Lock()
			rounds = append(rounds, round{time.Since(began), ids})
			mu.Unlock()
			split := strings.Split(ids, ",")
			items := make([]any, 0, len(split))
			for _, id := range split {
				item := sandboxFixture(id)
				item["status"] = "pending"
				items = append(items, item)
			}
			writeJSON(t, w, map[string]any{"sandboxes": items})
		})
		until := &WaitOptions{Until: []SandboxState{SandboxStateStopped, SandboxStatePaused}, Timeout: time.Minute}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 2)
		go func() { done <- sandbox.Wait(ctx, until) }()
		time.Sleep(3*time.Second + 20*time.Millisecond)
		synctest.Wait()
		// When: another wait joins the idle batch.
		other, err := sandbox.client.lifecycleSandbox("other")
		require.NoError(t, err)
		go func() { done <- other.Wait(ctx, until) }()
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		// Then: it is read at the minimum interval after the last round (4 s),
		// not after the grown one (5 s).
		mu.Lock()
		got := append([]round(nil), rounds...)
		mu.Unlock()
		require.GreaterOrEqual(t, len(got), 4)
		require.Equal(t, []time.Duration{0, time.Second, 3 * time.Second, 4 * time.Second},
			[]time.Duration{got[0].at, got[1].at, got[2].at, got[3].at})
		require.Equal(t, "sbx,other", got[3].ids)
		cancel()
		for range 2 {
			require.ErrorIs(t, <-done, context.Canceled)
		}
	})
}

func TestWaitANewcomerOnASandboxTheHeldRequestCarriesRidesIt(t *testing.T) {
	for _, sameID := range []bool{true, false} {
		t.Run(strconv.FormatBool(sameID), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: a held request (2 s, the first wait's budget) on the
				// wire, answered at 1.6 s.
				release := make(chan struct{})
				began := time.Now()
				var mu sync.Mutex
				var sent []string
				var sentAt []time.Duration
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					ids := r.URL.Query().Get("ids")
					mu.Lock()
					sent = append(sent, ids)
					sentAt = append(sentAt, time.Since(began))
					mu.Unlock()
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					split := strings.Split(ids, ",")
					items := make([]any, 0, len(split))
					for _, id := range split {
						items = append(items, sandboxFixture(id))
					}
					writeJSON(t, w, map[string]any{"sandboxes": items})
				})
				done := make(chan error, 16)
				go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 2 * time.Second}) }()
				synctest.Wait()
				// When: a new wait arrives every 100 ms for 1.5 s.
				for index := range 15 {
					time.Sleep(100 * time.Millisecond)
					id := "sbx"
					if !sameID {
						id = "sb" + strconv.Itoa(index)
					}
					other, err := sandbox.client.lifecycleSandbox(id)
					require.NoError(t, err)
					go func() { done <- other.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}) }()
				}
				time.Sleep(100 * time.Millisecond)
				synctest.Wait()
				mu.Lock()
				whileHeld := append([]string(nil), sent...)
				heldAt := append([]time.Duration(nil), sentAt...)
				mu.Unlock()
				close(release)
				for range 16 {
					require.NoError(t, <-done)
				}
				// Then: on the same sandbox each rode the one request while it
				// was held and took its answer; on other sandboxes it was
				// re-issued with them.
				if sameID {
					require.Equal(t, []string{"sbx"}, whileHeld)
					return
				}
				// Each re-issue carries every newcomer that registered before
				// it went out (newcomer i at (i+1) × 100 ms), sb0 included.
				require.GreaterOrEqual(t, len(whileHeld), 2)
				require.Contains(t, strings.Split(whileHeld[1], ","), "sb0")
				for request := 1; request < len(whileHeld); request++ {
					carried := strings.Split(whileHeld[request], ",")
					for index := range 15 {
						if time.Duration(index+1)*100*time.Millisecond < heldAt[request] {
							require.Contains(t, carried, "sb"+strconv.Itoa(index), "request %d at %v", request, heldAt[request])
						}
					}
				}
			})
		})
	}
}

func TestWaitANewcomerTheCarriedAnswerCouldMisleadNeverRides(t *testing.T) {
	sandbox := virtualBatchSandbox(t, nil)
	plain, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	plain.terminal = []SandboxState{SandboxStateError, SandboxStateDestroying, SandboxStateDestroyed}
	restart, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	restart.confirmHeld = true
	joined, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
	require.NoError(t, err)
	joined.terminal = []SandboxState{SandboxStateError, SandboxStateStopped, SandboxStatePaused}
	// Given: a held request on the wire carrying the sandbox.
	now := time.Now()
	slot := &batchSlot{asked: map[string]bool{sandboxIdentity("sbx"): true}, hold: time.Second}
	slot.wired.Store(&now)
	for _, test := range []struct {
		name  string
		wait  *sandboxWait
		rides bool
	}{{"plain", plain, true}, {"restart", restart, false}, {"resume", joined, false}} {
		member := &batchMember{id: "sbx", noRide: !test.wait.mayRide()}
		// Then: only a wait the answer cannot mislead rides it.
		require.Equal(t, test.rides, slot.rides(member), test.name)
	}
}

func TestWaitANewcomerThatMustNotRideIsNotAnsweredByTheRequestOnTheWire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a held request carrying sbx, answered 500 ms after it went
		// out (before a re-issue could cancel it, 1 s after it went out).
		began := time.Now()
		var mu sync.Mutex
		var sentAt []time.Duration
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			sentAt = append(sentAt, time.Since(began))
			mu.Unlock()
			select {
			case <-time.After(500 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
		})
		done := make(chan error, 2)
		go func() { done <- sandbox.Wait(t.Context(), &WaitOptions{Timeout: 10 * time.Second}) }()
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		// When: a wait that must not ride (a resume: stopped is a
		// terminal state a lagging read can show) joins the batch while that
		// request is on the wire.
		joined, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		joined.terminal = append(joined.terminal, SandboxStateStopped, SandboxStatePaused)
		joined.deadline = time.Now().Add(10 * time.Second)
		require.False(t, joined.mayRide())
		go func() { done <- joined.run(t.Context()) }()
		for range 2 {
			require.NoError(t, <-done)
		}
		// Then: the answer from before it joined did not end it: it was read
		// in a request of its own round, sent after it joined.
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, sentAt, 2)
		require.Greater(t, sentAt[1], 100*time.Millisecond)
	})
}

func TestWaitAFinalCheckReadIsNotAnsweredByTheRequestOnTheWire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: an unheld request carrying sbx (a wait for several states),
		// answered 500 ms after it went out (before a re-issue could cancel
		// it, 1 s after it went out).
		began := time.Now()
		var mu sync.Mutex
		var sentAt []time.Duration
		sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			sentAt = append(sentAt, time.Since(began))
			mu.Unlock()
			select {
			case <-time.After(500 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- sandbox.Wait(ctx, &WaitOptions{Until: []SandboxState{SandboxStateStarted, SandboxStateStopped}, Timeout: 10 * time.Second})
		}()
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		// When: a wait the answer could not mislead otherwise (a plain wait
		// for started) makes its final check's read while that request is on
		// the wire.
		final, err := sandbox.newWait("wait", []SandboxState{SandboxStateStarted})
		require.NoError(t, err)
		final.deadline = time.Now().Add(10 * time.Second)
		require.True(t, final.mayRide())
		observer := &waitObserver{w: final}
		observer.finalRead(ctx)
		defer observer.stopReading()
		result := <-observer.member.results
		// Then: the answer from before it read did not answer it: it was read
		// in a request sent after.
		require.NoError(t, result.err)
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, sentAt, 2)
		require.Greater(t, sentAt[1], 100*time.Millisecond)
		require.NoError(t, <-done)
	})
}

func TestWaitARetryHintOnASlowTransientFailureCountsFromItsArrival(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: the first batched read fails after 1.2 s with a
				// transient status and a 1 s retry hint.
				var mu sync.Mutex
				var sentAt []time.Time
				var failedAt time.Time
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					sentAt = append(sentAt, time.Now())
					first := len(sentAt) == 1
					mu.Unlock()
					if first {
						time.Sleep(1200 * time.Millisecond)
						mu.Lock()
						failedAt = time.Now()
						mu.Unlock()
						w.Header().Set("Retry-After", "1")
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(status)
						writeJSON(t, w, map[string]string{"code": "UNAVAILABLE", "message": "gateway"})
						return
					}
					writeJSON(t, w, map[string]any{"sandboxes": []any{sandboxFixture("sbx")}})
				})
				// When
				require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 30 * time.Second}))
				// Then: the next round went out at least 1 s after the failure
				// arrived, not 1 s after it was sent.
				mu.Lock()
				defer mu.Unlock()
				require.Len(t, sentAt, 2)
				require.GreaterOrEqual(t, sentAt[1].Sub(failedAt), time.Second)
			})
		})
	}
}

func TestWaitAHeldReadIsRenewedAfterItsRoundsLengthening(t *testing.T) {
	for _, draw := range []float64{0, 0.5} {
		t.Run(strconv.FormatFloat(draw, 'f', -1, 64), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: every held read returns at its 30 s hold with nothing
				// changed (booting), and each round's lengthening draws draw.
				var mu sync.Mutex
				var sentAt, answeredAt []time.Time
				sandbox := virtualBatchSandbox(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					sentAt = append(sentAt, time.Now())
					mu.Unlock()
					select {
					case <-time.After(30 * time.Second):
					case <-r.Context().Done():
						return
					}
					mu.Lock()
					answeredAt = append(answeredAt, time.Now())
					mu.Unlock()
					item := sandboxFixture("sbx")
					item["status"] = "booting"
					writeJSON(t, w, map[string]any{"sandboxes": []any{item}})
				})
				sandbox.client.batches().random = func() float64 { return draw }
				spread := 1 + 2*batchJitter*draw
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- sandbox.Wait(ctx, &WaitOptions{Timeout: WaitForever}) }()
				// When
				time.Sleep(95 * time.Second)
				synctest.Wait()
				// Then: the first answer is a change (the first status seen),
				// the interval is the minimum 1 s, and the second round waits
				// (spread - 1) x 1 s after it (a fleet refused together does
				// not renew in step); the second changed nothing, the interval
				// has grown to 2 s, and the third round waits (spread - 1) x
				// 2 s after it.
				mu.Lock()
				defer mu.Unlock()
				require.GreaterOrEqual(t, len(sentAt), 3)
				require.Equal(t, time.Duration((spread-1)*float64(time.Second)), sentAt[1].Sub(answeredAt[0]))
				require.Equal(t, time.Duration((spread-1)*float64(2*time.Second)), sentAt[2].Sub(answeredAt[1]))
				cancel()
				<-done
			})
		})
	}
}

func TestBatchSlotKeepsOnlyItsMembersStatuses(t *testing.T) {
	// Given: a slot with one long-lived member, through which 8 rounds of 150
	// short-lived members pass (each round answered, then they leave).
	stay := &batchMember{id: "stay"}
	slot := &batchSlot{interval: batchMinInterval, statuses: map[string]string{}, members: []*batchMember{stay}}
	observe := func(status string) sandboxObservation {
		return sandboxObservation{info: SandboxInfo{RawState: status}}
	}
	for round := range 8 {
		churn := make([]*batchMember, 0, 150)
		found := map[string]sandboxObservation{sandboxIdentity("stay"): observe("booting")}
		for n := range 150 {
			id := "churn-" + strconv.Itoa(round) + "-" + strconv.Itoa(n)
			churn = append(churn, &batchMember{id: id})
			found[sandboxIdentity(id)] = observe("booting")
		}
		slot.members = append([]*batchMember{stay}, churn...)
		// When: the round is answered, and its short-lived members leave.
		slot.answered(batchAnswer{found: found}, slot.members)
		slot.members = []*batchMember{stay}
	}
	// Then: only the members of the last answered round keep a status.
	slot.answered(batchAnswer{found: map[string]sandboxObservation{sandboxIdentity("stay"): observe("booting")}}, slot.members)
	require.Equal(t, map[string]string{"stay": "booting"}, slot.statuses)
}
