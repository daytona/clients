// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/stretchr/testify/require"
)

type waitingBody struct {
	started chan<- struct{}
	finish  <-chan struct{}
	once    sync.Once
}

func (b *waitingBody) Read([]byte) (int, error) {
	b.once.Do(func() { b.started <- struct{}{} })
	<-b.finish
	return 0, io.EOF
}

func (*waitingBody) Close() error { return nil }

// holdBodies starts count requests from each caller whose bodies wait until
// finish closes, and returns once all of them are being received.
func holdBodies(t *testing.T, handler *Handler, callers []string, count int, finish <-chan struct{}, done chan<- struct{}) {
	t.Helper()
	started := make(chan struct{}, len(callers)*count)
	for _, caller := range callers {
		for range count {
			go func() {
				defer func() { done <- struct{}{} }()
				request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(t.Context())
				request.Body, request.ContentLength = &waitingBody{started: started, finish: finish}, -1
				request.RemoteAddr = caller + ":12345"
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}()
		}
	}
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for range len(callers) * count {
		select {
		case <-started:
		case <-timeout.C:
			t.Fatal("requests did not start sending their bodies")
		}
	}
}

func TestSlowBodiesDoNotHoldSharedSlots(t *testing.T) {
	// Given: five callers each send sixteen bodies slowly, more than the 64
	// shared slots.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	done := make(chan struct{}, 80)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	var callers []string
	for i := range 5 {
		callers = append(callers, "192.0.2."+strconv.Itoa(20+i))
	}
	holdBodies(t, handler, callers, receiptsPerCaller, finish, done)
	recorder := httptest.NewRecorder()
	// When: another caller sends a complete request.
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	release()
	for range 80 {
		<-done
	}
	// Then: it is served.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
}

func TestSlowBodiesAreBoundedPerCaller(t *testing.T) {
	// Given: one caller sends sixteen bodies slowly.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	done := make(chan struct{}, receiptsPerCaller)
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	holdBodies(t, handler, []string{"198.51.100.7"}, receiptsPerCaller, finish, done)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	flooded := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(ctx)
	flooded.RemoteAddr = "198.51.100.7:23456"
	floodedRecorder, otherRecorder := httptest.NewRecorder(), httptest.NewRecorder()
	// When: the same caller sends one more, which waits for a receipt within
	// its context, and another caller its first.
	handler.ServeHTTP(floodedRecorder, flooded)
	handler.ServeHTTP(otherRecorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	release()
	for range receiptsPerCaller {
		<-done
	}
	// Then: only the slow caller waits.
	require.Equal(t, http.StatusTooManyRequests, floodedRecorder.Code)
	require.Equal(t, "1", floodedRecorder.Header().Get("Retry-After"))
	require.Equal(t, http.StatusOK, otherRecorder.Code)
}

func TestPendingKeyLookupsDoNotDelayARememberedKey(t *testing.T) {
	// Given: 64 requests with new keys wait for the API to check them, from
	// eight callers within each caller's lookup budget.
	lookups, unblock := make(chan struct{}, 64), make(chan struct{})
	defer close(unblock)
	handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer dtn_known" {
			lookups <- struct{}{}
			<-unblock
		}
		keyAPI(w, request)
	}))
	known := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	known.Header.Set("Authorization", "Bearer dtn_known")
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, known) // The key is checked once and remembered.
	require.Equal(t, http.StatusOK, first.Code)
	var wg sync.WaitGroup
	for caller := range 8 {
		for key := range 8 {
			wg.Go(func() {
				request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(t.Context())
				request.RemoteAddr = "203.0.113." + strconv.Itoa(caller+1) + ":12345"
				request.Header.Set("Authorization", "Bearer dtn_new"+strconv.Itoa(caller)+"x"+strconv.Itoa(key))
				handler.ServeHTTP(httptest.NewRecorder(), request)
			})
		}
	}
	for range 64 {
		<-lookups
	}
	// When: a remembered key needs no lookup.
	recorder := httptest.NewRecorder()
	again := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	again.Header.Set("Authorization", "Bearer dtn_known")
	handler.ServeHTTP(recorder, again)
	// Then: the pending lookups hold no slot it needs.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	go func() {
		for range 64 {
			unblock <- struct{}{}
		}
	}()
	wg.Wait()
}

// unreadBody records whether anything read it.
type unreadBody struct{ read *atomic.Bool }

func (b unreadBody) Read([]byte) (int, error) {
	b.read.Store(true)
	return 0, io.EOF
}

func (unreadBody) Close() error { return nil }

func TestBodiesWithoutAValidCredentialAreNeverRead(t *testing.T) {
	// Given: an API that knows one key, and 128 requests with invented keys
	// and 4 MiB bodies from eight addresses.
	handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer dtn_fixture" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED","message":"invalid API key"}`)
			return
		}
		keyAPI(w, request)
	}))
	var read atomic.Bool
	var wg sync.WaitGroup
	statuses := make(chan int, 128)
	for caller := range 8 {
		for key := range 16 {
			wg.Go(func() {
				request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(t.Context())
				request.RemoteAddr = "198.51.100." + strconv.Itoa(caller+1) + ":12345"
				request.Header.Set("Authorization", "Bearer dtn_invented"+strconv.Itoa(caller)+"x"+strconv.Itoa(key))
				request.Body, request.ContentLength = unreadBody{&read}, 4<<20
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request)
				statuses <- recorder.Code
			})
		}
	}
	wg.Wait()
	close(statuses)
	// When: a caller with the known key sends a request.
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	// Then: every invented key was refused without its body being read, and
	// the known caller is served.
	for status := range statuses {
		require.Contains(t, []int{http.StatusUnauthorized, http.StatusTooManyRequests}, status)
	}
	require.False(t, read.Load(), "a body without a valid credential was read")
	require.Zero(t, handler.receipts.bytes)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
}

// stalledBody serves size bytes, then blocks until finish closes.
type stalledBody struct {
	remaining int
	sent      chan<- struct{}
	finish    <-chan struct{}
	once      sync.Once
}

func (b *stalledBody) Read(p []byte) (int, error) {
	if b.remaining > 0 {
		n := min(len(p), b.remaining)
		for i := range n {
			p[i] = ' '
		}
		b.remaining -= n
		return n, nil
	}
	b.once.Do(func() { b.sent <- struct{}{} })
	<-b.finish
	return 0, io.EOF
}

func (*stalledBody) Close() error { return nil }

// stallBodies sends count authenticated requests from each caller whose 4 MiB
// bodies stop one byte short until finish closes, and waits until all of them
// are held or refused.
func stallBodies(t *testing.T, handler *Handler, callers []string, count int, finish <-chan struct{}) (<-chan int, *sync.WaitGroup) {
	t.Helper()
	var repeated []string
	for _, caller := range callers {
		for range count {
			repeated = append(repeated, caller)
		}
	}
	return stallBodiesOf(t, handler, repeated, func(int) string { return "" }, finish)
}

// stallBodiesOf sends one stalled body from each caller, the ith with
// bearer(i) when that is not empty.
func stallBodiesOf(t *testing.T, handler *Handler, callers []string, bearer func(int) string, finish <-chan struct{}) (<-chan int, *sync.WaitGroup) {
	t.Helper()
	sent := make(chan struct{}, len(callers))
	statuses := make(chan int, len(callers))
	var wg sync.WaitGroup
	for i, caller := range callers {
		wg.Go(func() {
			request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28").WithContext(t.Context())
			if key := bearer(i); key != "" {
				request.Header.Set("Authorization", "Bearer "+key)
			}
			request.Body = &stalledBody{remaining: (4 << 20) - 1, sent: sent, finish: finish}
			request.ContentLength = -1
			request.RemoteAddr = caller + ":12345"
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			statuses <- recorder.Code
			sent <- struct{}{} // A refused request counts as settled too.
		})
	}
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	for range len(callers) {
		select {
		case <-sent:
		case <-timeout.C:
			t.Fatal("bodies were neither held nor refused")
		}
	}
	return statuses, &wg
}

func TestBodyMemoryIsBoundedPerProcess(t *testing.T) {
	// Given: more caller addresses of two organizations than the process
	// budget holds each send a nearly 4 MiB body and stall.
	handler := testHandler(t, http.HandlerFunc(twoOrganizationsKeyAPI))
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	held := bodyBytesPerProcess / (4 << 20)
	var callers []string
	for i := range held + 8 {
		callers = append(callers, "10.1."+strconv.Itoa(i/250)+"."+strconv.Itoa(i%250+1))
	}
	statuses, wg := stallBodiesOf(t, handler, callers, func(i int) string { return otherOrganizationKey[:len(otherOrganizationKey)*(i%2)] }, finish)
	// When
	handler.receipts.mu.Lock()
	charged := handler.receipts.bytes
	handler.receipts.mu.Unlock()
	release()
	wg.Wait()
	// Then: the bodies held at once stayed within the budget, the rest were
	// refused, and all of it was refunded.
	require.LessOrEqual(t, charged, int64(bodyBytesPerProcess))
	require.Greater(t, charged, int64(bodyBytesPerProcess-bodyBytesPerCaller))
	refused := 0
	for range callers {
		if <-statuses == http.StatusTooManyRequests {
			refused++
		}
	}
	require.GreaterOrEqual(t, refused, 8)
	require.Zero(t, handler.receipts.bytes)
	require.Empty(t, handler.receipts.callers)
	require.Empty(t, handler.receipts.tenants)
}

// otherOrganizationKey is a bearer that twoOrganizationsKeyAPI places in a
// second organization; any other bearer is keyAPI's.
var otherOrganizationKey = strings.Join([]string{"dtn", "other"}, "_")

func twoOrganizationsKeyAPI(w http.ResponseWriter, request *http.Request) {
	if request.Header.Get("Authorization") != "Bearer "+otherOrganizationKey {
		keyAPI(w, request)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"id":"55555555-5555-4555-8555-555555555555","project_id":"66666666-6666-4666-8666-666666666666","project_permissions":["*"],"context":{"org_id":"44444444-4444-4444-8444-444444444444","project_name":"other"}}`)
}

func TestFillingTheBodyBudgetTakesManyAddresses(t *testing.T) {
	// A caller's share holds one body of the largest size and value count, and
	// the process budget takes 16 callers' shares.
	require.GreaterOrEqual(t, bodyBytesPerCaller, 4<<20+requestValueLimit*bodyBytesPerValue)
	require.GreaterOrEqual(t, bodyBytesPerProcess/bodyBytesPerCaller, 16)
}

func TestReceiptsAreBoundedPerProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: callers of two organizations on many addresses hold every
		// receipt the process has.
		var receipts callerReceipts
		var charges []*bodyCharge
		for i := range receiptsPerProcess / receiptsPerCaller {
			caller := netip.AddrFrom4([4]byte{198, 18, byte(i / 250), byte(i%250 + 1)})
			for range receiptsPerCaller {
				charge, admitted := receipts.acquire(t.Context(), []string{"org-a", "org-b"}[i%2], caller)
				require.True(t, admitted)
				charges = append(charges, charge)
			}
		}
		// When: a caller on another address asks for one.
		start := time.Now()
		_, admitted := receipts.acquire(t.Context(), "org", netip.MustParseAddr("203.0.113.99"))
		// Then: it is refused at once and keeps nothing; once a receipt is
		// given back, it is admitted.
		require.False(t, admitted)
		require.Zero(t, time.Since(start))
		require.NotContains(t, receipts.callers, netip.MustParsePrefix("203.0.113.99/32"))
		charges[0].release()
		charge, admitted := receipts.acquire(t.Context(), "org", netip.MustParseAddr("203.0.113.99"))
		require.True(t, admitted)
		charge.release()
		for _, held := range charges[1:] {
			held.release()
		}
		require.Zero(t, receipts.waiting)
		require.Empty(t, receipts.callers)
		require.Empty(t, receipts.tenants)
	})
}

func TestOneOrganizationTakesAtMostHalfTheReceipts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: one organization's callers on many addresses hold its share.
		var receipts callerReceipts
		var charges []*bodyCharge
		for i := range receiptsPerTenant / receiptsPerCaller {
			caller := netip.AddrFrom4([4]byte{198, 19, byte(i / 250), byte(i%250 + 1)})
			for range receiptsPerCaller {
				charge, admitted := receipts.acquire(t.Context(), "org-a", caller)
				require.True(t, admitted)
				charges = append(charges, charge)
			}
		}
		// When: the organization asks from a new address, and another
		// organization asks.
		start := time.Now()
		_, sameAdmitted := receipts.acquire(t.Context(), "org-a", netip.MustParseAddr("203.0.113.98"))
		other, otherAdmitted := receipts.acquire(t.Context(), "org-b", netip.MustParseAddr("203.0.113.99"))
		// Then: the organization is refused at once, the other admitted, and
		// every entry is gone once the requests end.
		require.False(t, sameAdmitted)
		require.Zero(t, time.Since(start))
		require.True(t, otherAdmitted)
		other.release()
		for _, held := range charges {
			held.release()
		}
		require.Zero(t, receipts.waiting)
		require.Empty(t, receipts.callers)
		require.Empty(t, receipts.tenants)
	})
}

func TestOneOrganizationTakesAtMostHalfTheBodyBudget(t *testing.T) {
	// Given: one organization's callers on many addresses fill its share.
	var receipts callerReceipts
	var charges []*bodyCharge
	for i := range bodyBytesPerTenant / bodyBytesPerCaller {
		charge, admitted := receipts.acquire(t.Context(), "org-a", netip.AddrFrom4([4]byte{198, 20, 0, byte(i + 1)}))
		require.True(t, admitted)
		require.NoError(t, charge.take(bodyBytesPerCaller))
		charges = append(charges, charge)
	}
	// When: another of its callers, and a caller of another organization,
	// each send a block.
	same, admitted := receipts.acquire(t.Context(), "org-a", netip.MustParseAddr("203.0.113.98"))
	require.True(t, admitted)
	other, admitted := receipts.acquire(t.Context(), "org-b", netip.MustParseAddr("203.0.113.99"))
	require.True(t, admitted)
	// Then: the organization is refused, the other is not, and every byte
	// returns.
	require.ErrorIs(t, same.take(bodyBlock), errBodyBudget)
	require.NoError(t, other.take(bodyBytesPerCaller))
	for _, charge := range append(charges, same, other) {
		charge.release()
	}
	require.Zero(t, receipts.bytes)
	require.Empty(t, receipts.callers)
	require.Empty(t, receipts.tenants)
}

func TestTenantIsTheResolvedOrganization(t *testing.T) {
	// The organization a credential's project resolves to is its tenant; a
	// credential whose project is not resolved is in the unresolved tenant.
	require.Equal(t, "org:o1", tenantOf(creds.LogIdentity{Kind: creds.KindOAuth, ID: "user", OrgID: "o1"}))
	require.Equal(t, unresolvedTenant, tenantOf(creds.LogIdentity{Kind: creds.KindOAuth, ID: "user-1"}))
	require.Equal(t, unresolvedTenant, tenantOf(creds.LogIdentity{Kind: creds.KindAPIKey, ID: "key-2"}))
}

func TestARefusedSignInAddsOnlyACallersShareToItsOrganizations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: one user's requests fill their organization's half and, from
		// a refused project, the unresolved tenant's share.
		var receipts callerReceipts
		var charges []*bodyCharge
		for i := range receiptsPerTenant / receiptsPerCaller {
			caller := netip.AddrFrom4([4]byte{198, 21, 0, byte(i + 1)})
			for range receiptsPerCaller {
				charge, admitted := receipts.acquire(t.Context(), "org:o1", caller)
				require.True(t, admitted)
				charges = append(charges, charge)
			}
		}
		for range receiptsPerCaller {
			charge, admitted := receipts.acquire(t.Context(), unresolvedTenant, netip.MustParseAddr("198.21.1.1"))
			require.True(t, admitted)
			charges = append(charges, charge)
		}
		// When: the unresolved tenant asks again from another address, and
		// another organization asks.
		_, unresolvedAdmitted := receipts.acquire(t.Context(), unresolvedTenant, netip.MustParseAddr("198.21.1.2"))
		other, otherAdmitted := receipts.acquire(t.Context(), "org:o2", netip.MustParseAddr("203.0.113.99"))
		// Then: the user holds at most half the receipts and a caller's share;
		// the other organization is admitted.
		require.False(t, unresolvedAdmitted)
		require.True(t, otherAdmitted)
		require.Equal(t, receiptsPerTenant+receiptsPerCaller+1, receipts.waiting)
		other.release()
		for _, held := range charges {
			held.release()
		}
		require.Empty(t, receipts.tenants)
	})
}

func TestRequestsInProgressAreBoundedPerProcessAndTenant(t *testing.T) {
	// Given: two organizations hold every request slot.
	var slots requestSlots
	for range requestsPerTenant {
		require.True(t, slots.take("org:o1"))
		require.True(t, slots.take("org:o2"))
	}
	// When / Then: a third organization is refused, and so is each of the
	// two; the unresolved tenant gets at most a caller's share.
	require.False(t, slots.take("org:o3"))
	require.False(t, slots.take("org:o1"))
	slots.release("org:o2")
	require.False(t, slots.take("org:o1"))
	require.True(t, slots.take("org:o3"))
	slots.release("org:o3")
	var unresolved requestSlots
	for range receiptsPerCaller {
		require.True(t, unresolved.take(unresolvedTenant))
	}
	require.False(t, unresolved.take(unresolvedTenant))
}

func TestRequestIsRefusedWhenEveryRequestSlotIsHeld(t *testing.T) {
	// Given: the process's request slots are all held.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	handler.requests.total = requestsPerProcess
	// When
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	// Then: refused with a retry, and served once a slot is free.
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.Equal(t, "1", recorder.Header().Get("Retry-After"))
	handler.requests.total = 0
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Zero(t, handler.requests.total)
	require.Empty(t, handler.requests.tenants)
}

func TestRequestsThatGiveUpWaitingLeaveTheProcessCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: one caller holds all its receipts.
		var receipts callerReceipts
		caller := netip.MustParseAddr("198.51.100.8")
		var held []*bodyCharge
		for range receiptsPerCaller {
			charge, admitted := receipts.acquire(t.Context(), "org", caller)
			require.True(t, admitted)
			held = append(held, charge)
		}
		// When: one more waits until the receipt wait ends, and another is
		// cancelled while it waits.
		_, timedOut := receipts.acquire(t.Context(), "org", caller)
		ctx, cancel := context.WithCancel(t.Context())
		cancelled := make(chan bool)
		go func() {
			_, admitted := receipts.acquire(ctx, "org", caller)
			cancelled <- admitted
		}()
		synctest.Wait()
		cancel()
		// Then: neither is admitted, and the process counts only the held
		// receipts, then none once they are given back.
		require.False(t, timedOut)
		require.False(t, <-cancelled)
		require.Equal(t, receiptsPerCaller, receipts.waiting)
		for _, charge := range held {
			charge.release()
		}
		require.Zero(t, receipts.waiting)
		require.Empty(t, receipts.callers)
	})
}

func TestBodyMemoryIsBoundedPerCaller(t *testing.T) {
	// Given: one address holds a nearly 4 MiB body, most of its share.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	statuses, wg := stallBodies(t, handler, []string{"198.51.100.20"}, 1, finish)
	sent := make(chan struct{}, 1)
	more := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	more.Body, more.ContentLength = &stalledBody{remaining: (4 << 20) - 1, sent: sent, finish: finish}, -1
	more.RemoteAddr = "198.51.100.20:23456"
	small := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	small.RemoteAddr = "198.51.100.20:34567"
	moreRecorder, smallRecorder, otherRecorder := httptest.NewRecorder(), httptest.NewRecorder(), httptest.NewRecorder()
	// When: the same address sends another large body and a small request,
	// and another address a request.
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		handler.ServeHTTP(moreRecorder, more)
	}()
	select {
	case <-answered:
	case <-time.After(10 * time.Second):
		release()
		t.Fatal("the address's body past its share was accepted")
	}
	handler.ServeHTTP(smallRecorder, small)
	handler.ServeHTTP(otherRecorder, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	release()
	wg.Wait()
	// Then: only the large body past the address's share is refused.
	require.Equal(t, http.StatusTooManyRequests, moreRecorder.Code)
	require.Equal(t, "1", moreRecorder.Header().Get("Retry-After"))
	require.Equal(t, http.StatusOK, smallRecorder.Code, smallRecorder.Body.String())
	require.Equal(t, http.StatusOK, otherRecorder.Code, otherRecorder.Body.String())
	require.NotEqual(t, http.StatusTooManyRequests, <-statuses, "the share holds one whole body")
}

func TestLongCallsWithLargeBodiesLeaveRoomForOtherCallers(t *testing.T) {
	// Given: four addresses each start four calls with 4 MiB bodies that the
	// API holds open.
	block := make(chan struct{})
	releaseCalls := sync.OnceFunc(func() { close(block) })
	defer releaseCalls()
	entered := make(chan struct{}, 16)
	handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api-keys/current" {
			keyAPI(w, request)
			return
		}
		entered <- struct{}{}
		<-block
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[],"total":0}`)
	}))
	pad := strings.Repeat(" ", (4<<20)-600)
	statuses := make(chan int, 16)
	var wg sync.WaitGroup
	for caller := range 4 {
		for range 4 {
			wg.Go(func() {
				body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
					`"io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"}},` +
					`"name":"sandbox_list","arguments":{` + pad + `}}}`
				request := protocolRequest("https://mcp.example/mcp", "tools/call", "2026-07-28").WithContext(t.Context())
				request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
				request.RemoteAddr = "203.0.113." + strconv.Itoa(caller+1) + ":12345"
				request.Header.Set("Mcp-Name", "sandbox_list")
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request)
				statuses <- recorder.Code
			})
		}
	}
	for range 4 {
		select {
		case <-entered:
		case <-time.After(20 * time.Second):
			t.Fatal("calls did not reach the API")
		}
	}
	// When: another caller connects while those calls run.
	initialize, list := httptest.NewRecorder(), httptest.NewRecorder()
	handler.ServeHTTP(initialize, protocolRequest("https://mcp.example/mcp", "initialize", "2025-06-18"))
	handler.ServeHTTP(list, protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28"))
	releaseCalls()
	wg.Wait()
	close(statuses)
	// Then: it is served; each address ran one large call at a time.
	require.Equal(t, http.StatusOK, initialize.Code, initialize.Body.String())
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	refused := 0
	for status := range statuses {
		if status == http.StatusTooManyRequests {
			refused++
		}
	}
	require.Equal(t, 12, refused)
}

func TestUnknownLengthBodyIsBoundedDuringProtocolDecode(t *testing.T) {
	// Given.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	request.Body = io.NopCloser(bytes.NewReader(bytes.Repeat([]byte(" "), (4<<20)+1)))
	request.ContentLength = -1
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, request)
	// Then.
	require.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
}

func TestHostedOAuthRequiresRelaySecret(t *testing.T) {
	// Given.
	config := testConfig("https://api.example")
	config.OAuth = OAuthConfig{Issuer: "https://auth.example", ClientID: "client", ClientSecret: "fixture", APIResource: "https://api.example"}
	// When.
	_, err := New(t.Context(), config)
	// Then.
	require.ErrorIs(t, err, ErrConfiguration)
	require.ErrorContains(t, err, "DAYTONA_MCP_RELAY_SECRET")
}

func TestOAuthUnauthorizedAdvertisesConfiguredResourceMetadata(t *testing.T) {
	// Given: an OAuth-enabled server.
	config := testConfig("https://api.example")
	config.OAuth = OAuthConfig{Issuer: "https://auth.example", ClientID: "client", ClientSecret: "fixture", APIResource: "https://api.example"}
	config.RelaySecret = strings.Repeat("ab", 32)
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	defer handler.Close()
	request := protocolRequest("https://mcp.example/mcp", "tools/list", "2026-07-28")
	request.Header.Del("Authorization")
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, request)
	// Then.
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.Equal(t, `Bearer resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp"`, recorder.Header().Get("WWW-Authenticate"))
}

func TestReceiptQueueIsBoundedPerCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: one caller holds every receipt and fills the queue.
		var receipts callerReceipts
		caller := netip.MustParseAddr("198.51.100.7")
		for range receiptsPerCaller {
			charge, admitted := receipts.acquire(t.Context(), "org", caller)
			require.True(t, admitted)
			defer charge.release()
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		for range receiptQueue {
			go receipts.acquire(ctx, "org", caller)
		}
		synctest.Wait()
		// When: one more request arrives.
		start := time.Now()
		_, admitted := receipts.acquire(t.Context(), "org", caller)
		// Then: it is refused at once, without waiting.
		require.False(t, admitted)
		require.Zero(t, time.Since(start))
		cancel()
		synctest.Wait()
	})
}

func TestReceiptIsNotTakenForACancelledRequest(t *testing.T) {
	// Given: a request cancelled while a receipt is free.
	var receipts callerReceipts
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// When.
	for range 100 {
		_, admitted := receipts.acquire(ctx, "org", netip.MustParseAddr("198.51.100.7"))
		// Then: it is refused, and keeps nothing.
		require.False(t, admitted)
	}
	require.Empty(t, receipts.callers)
}

func TestRefusedBodyReturnsItsBytesAtOnce(t *testing.T) {
	// Given: two bodies of one caller that together fill its share.
	var receipts callerReceipts
	caller := netip.MustParseAddr("203.0.113.9")
	first, admitted := receipts.acquire(t.Context(), "org", caller)
	require.True(t, admitted)
	defer first.release()
	second, admitted := receipts.acquire(t.Context(), "org", caller)
	require.True(t, admitted)
	defer second.release()
	require.NoError(t, first.take(bodyBytesPerCaller/2))
	require.NoError(t, second.take(bodyBytesPerCaller/2))
	// When: one of them is refused its next block.
	require.ErrorIs(t, first.take(bodyBlock), errBodyBudget)
	// Then: its bytes return at once, so the other body can complete.
	require.NoError(t, second.take(bodyBytesPerCaller/2-bodyBlock))
	require.Zero(t, first.bytes)
	require.Equal(t, int64(bodyBytesPerCaller-bodyBlock), receipts.bytes)
}

func TestReadBodyChargesWhatItKeeps(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     io.Reader
		declared int64
		want     int64
	}{
		{"declared 4 MiB", bytes.NewReader(make([]byte, 4<<20)), 4 << 20, 4 << 20},
		{"declared, short block", strings.NewReader("{}"), 2, 2},
		{"unknown length ending on a block", bytes.NewReader(make([]byte, bodyBlock)), -1, bodyBlock},
		{"unknown length, short block", strings.NewReader("{}"), -1, bodyBlock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			var receipts callerReceipts
			charge, admitted := receipts.acquire(t.Context(), "org", netip.MustParseAddr("192.0.2.40"))
			require.True(t, admitted)
			// When
			body, err := readBody(tc.body, tc.declared, charge)
			// Then: the charge is the memory kept, and a whole body is returned.
			require.NoError(t, err)
			require.Equal(t, tc.want, charge.bytes)
			data, err := io.ReadAll(body)
			require.NoError(t, err)
			require.Equal(t, body.size, int64(len(data)))
			charge.release()
			require.Zero(t, receipts.bytes)
			require.Empty(t, receipts.callers)
		})
	}
}

func TestReadBodyRefusesACutBody(t *testing.T) {
	for name, body := range map[string]io.Reader{
		"declared longer than sent": strings.NewReader("{}"),
		"transport cut":             io.MultiReader(strings.NewReader("{"), iotest.ErrReader(io.ErrUnexpectedEOF)),
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			var receipts callerReceipts
			charge, admitted := receipts.acquire(t.Context(), "org", netip.MustParseAddr("192.0.2.41"))
			require.True(t, admitted)
			declared := int64(-1)
			if name == "declared longer than sent" {
				declared = 10
			}
			// When
			_, err := readBody(body, declared, charge)
			// Then
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			charge.release()
			require.Zero(t, receipts.bytes)
		})
	}
}

func TestEndedRequestKeepsANewerRequestsCallerEntry(t *testing.T) {
	// Given: a request with an empty body has given its receipt back, which
	// dropped its caller's entry, and a newer request from the same caller
	// holds a receipt in a new entry.
	var receipts callerReceipts
	caller := netip.MustParseAddr("192.0.2.50")
	ended, admitted := receipts.acquire(t.Context(), "org", caller)
	require.True(t, admitted)
	ended.endReceipt()
	newer, admitted := receipts.acquire(t.Context(), "org", caller)
	require.True(t, admitted)
	defer newer.release()
	entry := receipts.callers[netip.MustParsePrefix("192.0.2.50/32")]
	// When: the first request ends.
	ended.release()
	// Then: the newer request's entry stays, so the caller's receipts and
	// bytes keep being counted in one place.
	require.Same(t, entry, receipts.callers[netip.MustParsePrefix("192.0.2.50/32")])
}

func TestWithinValuesCountsJSONValuesOutsideStrings(t *testing.T) {
	split := func(text string, at int) *blockBody {
		return &blockBody{blocks: [][]byte{[]byte(text[:at]), []byte(text[at:])}, size: int64(len(text))}
	}
	for _, tc := range []struct {
		name   string
		body   *blockBody
		limit  int
		within bool
	}{
		{"scalar", split(`1`, 0), 1, true},
		{"array at the limit", split(`[1,2,3]`, 3), 4, true},
		{"array past the limit", split(`[1,2,3]`, 3), 3, false},
		{"commas and brackets inside strings", split(`{"a":"[,{,],}"}`, 7), 2, true},
		{"escape split across blocks", split(`["a\",[,]",1]`, 4), 3, true},
		{"escaped quote keeps the string open", split(`["a\",[,]",1]`, 5), 3, true},
		{"after an escaped backslash the string ends", split(`["\\",1,2]`, 4), 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// When / Then
			require.Equal(t, tc.within, tc.body.values(tc.limit) <= tc.limit)
		})
	}
	// Each value counts once: the array, 1, [2], 2, the object and 3.
	require.Equal(t, 6, (&blockBody{blocks: [][]byte{[]byte(`[1,[2],{"a":3}]`)}}).values(100))
}

func TestBodyWithMoreValuesThanToolCallsUseIsRefusedBeforeDecoding(t *testing.T) {
	// Given: a valid key and a tool call whose arguments hold more values than
	// the limit, well within 4 MiB.
	handler := testHandler(t, http.HandlerFunc(keyAPI))
	values := strings.TrimSuffix(strings.Repeat("0,", requestValueLimit), ",")
	request := protocolRequest("https://mcp.example/mcp", "tools/call", "2026-07-28")
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sandbox_list","arguments":{"status":[` + values + `]}}}`
	request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	recorder := httptest.NewRecorder()
	// When.
	handler.ServeHTTP(recorder, request)
	// Then: refused as too large, and the body's bytes are returned.
	require.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
	require.Contains(t, recorder.Body.String(), "JSON values")
	require.Zero(t, handler.receipts.bytes)
	require.Empty(t, handler.receipts.callers)
}

func TestValueDenseCallsAreChargedByTheirValues(t *testing.T) {
	// Given: one address starts eight calls whose bodies are 24 KiB of empty
	// arrays in _meta, about 16,000 values, which the SDK keeps decoded while
	// the API holds the calls.
	block := make(chan struct{})
	releaseCalls := sync.OnceFunc(func() { close(block) })
	defer releaseCalls()
	entered := make(chan struct{}, 8)
	handler := testHandler(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api-keys/current" {
			keyAPI(w, request)
			return
		}
		entered <- struct{}{}
		<-block
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[],"total":0}`)
	}))
	arrays := "[" + strings.TrimSuffix(strings.Repeat("[],", 8000), ",") + "]"
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
		`"io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"junk":` + arrays + `},` +
		`"name":"sandbox_list","arguments":{}}}`
	charge := int64(len(body)) + int64((&blockBody{blocks: [][]byte{[]byte(body)}}).values(requestValueLimit))*bodyBytesPerValue
	answers := make(chan *httptest.ResponseRecorder, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			request := protocolRequest("https://mcp.example/mcp", "tools/call", "2026-07-28").WithContext(t.Context())
			request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
			request.RemoteAddr = "203.0.113.70:12345"
			request.Header.Set("Mcp-Name", "sandbox_list")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			answers <- recorder
		})
	}
	admitted := int(bodyBytesPerCaller / charge)
	refused := 0
	for range admitted {
		select {
		case <-entered:
		case <-time.After(20 * time.Second):
			t.Fatal("calls within the share did not reach the API")
		}
	}
	for range 8 - admitted {
		select {
		case answer := <-answers:
			require.Equal(t, http.StatusTooManyRequests, answer.Code)
			require.Equal(t, "1", answer.Header().Get("Retry-After"))
			refused++
		case <-time.After(20 * time.Second):
			t.Fatal("calls past the share were not refused")
		}
	}
	// When
	releaseCalls()
	wg.Wait()
	// Then: the address ran what its share holds, and everything was returned.
	require.Equal(t, 8-admitted, refused)
	require.Less(t, admitted, 8)
	require.Zero(t, handler.receipts.bytes)
	require.Empty(t, handler.receipts.callers)
}
