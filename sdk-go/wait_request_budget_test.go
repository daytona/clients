// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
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
	// Given a sandbox that stays pending for three reads.
	pending, stopped := sandboxFixture("sbx"), sandboxFixture("sbx")
	pending["status"], stopped["status"] = "pending", "stopped"
	var mu sync.Mutex
	var readAt []time.Time
	answer := sequence(jsonHandler(t, pending), jsonHandler(t, pending), jsonHandler(t, pending), jsonHandler(t, stopped))
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			readAt = append(readAt, time.Now())
			mu.Unlock()
			answer(w, r)
		},
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.newSandbox(sandboxInit{Info: SandboxInfo{ID: "sbx"}})
	require.NoError(t, err)
	// When it waits for either of two states (plain reads, no long poll).
	require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{SandboxStateStopped, SandboxStatePaused}}))
	// Then the reads are 200 ms apart after the first, doubling each time.
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, readAt, 4)
	for i, floor := range []time.Duration{200, 400, 800} {
		require.GreaterOrEqual(t, readAt[i+1].Sub(readAt[i]), floor*time.Millisecond-20*time.Millisecond)
	}
	for _, request := range fake.requests() {
		require.Empty(t, request.Query)
	}
}

func TestWaitRetriesAFailedReadNoSoonerThanItsSpacing(t *testing.T) {
	// Given two unchanged answers (spacing 400 ms), a transient failure, then the target.
	pending, stopped := sandboxFixture("sbx"), sandboxFixture("sbx")
	pending["status"], stopped["status"] = "pending", "stopped"
	var mu sync.Mutex
	var readAt []time.Time
	answer := sequence(jsonHandler(t, pending), jsonHandler(t, pending),
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			writeJSON(t, w, map[string]string{"code": "SERVICE_UNAVAILABLE", "source": SourceAPI, "message": "busy"})
		},
		jsonHandler(t, stopped))
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/sbx": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			readAt = append(readAt, time.Now())
			mu.Unlock()
			answer(w, r)
		},
	})
	client := newTestClient(t, fake.Server)
	sandbox, err := client.newSandbox(sandboxInit{Info: SandboxInfo{ID: "sbx"}})
	require.NoError(t, err)
	// When it waits for either of two states.
	require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Until: []SandboxState{SandboxStateStopped, SandboxStatePaused}}))
	// Then the failed read is retried after the grown spacing, not the 200 ms backoff.
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, readAt, 4)
	require.GreaterOrEqual(t, readAt[3].Sub(readAt[2]), 380*time.Millisecond)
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
