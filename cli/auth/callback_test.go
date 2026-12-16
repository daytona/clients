// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testState = "expected-state"

type loginOutcome struct {
	code string
	err  error
}

// freeCallbackPort returns a port that is free on both loopback addresses the receiver
// listens on, and makes it the callback port, as the build-time constant would be.
func freeCallbackPort(t *testing.T) string {
	t.Helper()

	for range 20 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("failed to find a free port: %v", err)
		}
		port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)

		freeOnIPv6 := true
		if ipv6LoopbackAvailable() {
			ipv6, err := net.Listen("tcp", net.JoinHostPort("::1", port))
			if err != nil {
				freeOnIPv6 = false
			} else {
				_ = ipv6.Close()
			}
		}
		_ = listener.Close()

		if freeOnIPv6 {
			t.Setenv("DAYTONA_AUTH0_CALLBACK_PORT", port)
			return port
		}
	}

	t.Fatal("found no port free on both loopback addresses")
	return ""
}

// startLogin runs StartCallbackServer as the login command does and returns once the
// receiver accepts connections on every loopback address it listens on.
func startLogin(t *testing.T) (string, <-chan loginOutcome) {
	t.Helper()

	port := freeCallbackPort(t)
	outcome := make(chan loginOutcome, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		code, err := StartCallbackServer(testState)
		outcome <- loginOutcome{code: code, err: err}
	}()

	t.Cleanup(func() {
		// End a login a failed test left waiting, so its port is released. This is registered
		// before the readiness check, which can fail the test too.
		select {
		case <-done:
		default:
			_, _ = callbackRequest(net.JoinHostPort("127.0.0.1", port), url.Values{"state": {testState}, "code": {"cleanup"}})
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		}
	})

	// The receiver binds 127.0.0.1 first and ::1 after it, so wait until both accept connections.
	hosts := []string{"127.0.0.1"}
	if ipv6LoopbackAvailable() {
		hosts = append(hosts, "::1")
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, host := range hosts {
		for {
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 100*time.Millisecond)
			if err == nil {
				_ = conn.Close()
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the callback receiver did not start on %s: %v", host, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	return port, outcome
}

func callbackRequest(hostPort string, query url.Values) (int, error) {
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	response, err := client.Get(fmt.Sprintf("http://%s/callback?%s", hostPort, query.Encode()))
	if err != nil {
		return 0, err
	}
	_ = response.Body.Close()
	return response.StatusCode, nil
}

func mustCallback(t *testing.T, port string, query url.Values) int {
	t.Helper()

	status, err := callbackRequest(net.JoinHostPort("127.0.0.1", port), query)
	if err != nil {
		t.Fatalf("callback request failed: %v", err)
	}
	return status
}

func awaitLogin(t *testing.T, outcome <-chan loginOutcome) loginOutcome {
	t.Helper()

	select {
	case result := <-outcome:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("the login did not end")
		return loginOutcome{}
	}
}

func assertStillWaiting(t *testing.T, outcome <-chan loginOutcome) {
	t.Helper()

	select {
	case result := <-outcome:
		t.Fatalf("the login ended with code %q, error %v; want it to keep waiting", result.code, result.err)
	case <-time.After(300 * time.Millisecond):
	}
}

func valid(code string) url.Values {
	return url.Values{"state": {testState}, "code": {code}}
}

func wrongState() url.Values {
	return url.Values{"state": {"wrong"}, "code": {"other"}}
}

func TestCallbackServerReturnsTheCodeOfAValidCallback(t *testing.T) {
	port, outcome := startLogin(t)

	if status := mustCallback(t, port, valid("the-code")); status != http.StatusOK {
		t.Errorf("status = %d, want %d", status, http.StatusOK)
	}

	result := awaitLogin(t, outcome)
	if result.err != nil || result.code != "the-code" {
		t.Fatalf("login = %q, %v; want the code", result.code, result.err)
	}
}

func TestCallbackServerIsReachableOnBothLoopbackAddresses(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			if host == "::1" && !ipv6LoopbackAvailable() {
				t.Skip("this host has no IPv6 loopback")
			}
			port, outcome := startLogin(t)

			status, err := callbackRequest(net.JoinHostPort(host, port), valid("the-code"))
			if err != nil || status != http.StatusOK {
				t.Fatalf("callback on %s = %d, %v; want %d", host, status, err, http.StatusOK)
			}
			if result := awaitLogin(t, outcome); result.err != nil || result.code != "the-code" {
				t.Fatalf("login = %q, %v; want the code", result.code, result.err)
			}
		})
	}
}

func TestCallbackServerIsNotReachableOnOtherAddresses(t *testing.T) {
	var external []net.IP
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("failed to list interface addresses: %v", err)
	}
	for _, address := range addresses {
		if network, ok := address.(*net.IPNet); ok && !network.IP.IsLoopback() && !network.IP.IsLinkLocalUnicast() {
			external = append(external, network.IP)
		}
	}
	if len(external) == 0 {
		t.Skip("this host has no non-loopback address")
	}

	port, outcome := startLogin(t)

	for _, ip := range external {
		status, err := callbackRequest(net.JoinHostPort(ip.String(), port), wrongState())
		if err == nil {
			t.Errorf("a request to %s reached the callback receiver (status %d)", ip, status)
		}
	}
	assertStillWaiting(t, outcome)
}

func TestCallbackServerIgnoresAWrongStateAndKeepsWaiting(t *testing.T) {
	port, outcome := startLogin(t)

	for _, query := range []url.Values{
		wrongState(),
		{"code": {"other"}},
		{"state": {"wrong"}, "error": {"access_denied"}},
		{"state": {"wrong"}},
	} {
		if status := mustCallback(t, port, query); status != http.StatusBadRequest {
			t.Errorf("status for %v = %d, want %d", query, status, http.StatusBadRequest)
		}
	}
	assertStillWaiting(t, outcome)

	mustCallback(t, port, valid("the-code"))
	if result := awaitLogin(t, outcome); result.err != nil || result.code != "the-code" {
		t.Fatalf("login = %q, %v; want the code", result.code, result.err)
	}
}

func TestCallbackServerSurvivesConcurrentWrongStateRequests(t *testing.T) {
	port, outcome := startLogin(t)

	var wg sync.WaitGroup
	statuses := make([]int, 8)
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i], _ = callbackRequest(net.JoinHostPort("127.0.0.1", port), wrongState())
		}()
	}
	wg.Wait()
	for i, status := range statuses {
		if status != http.StatusBadRequest {
			t.Errorf("request %d: status = %d, want %d", i, status, http.StatusBadRequest)
		}
	}
	assertStillWaiting(t, outcome)

	mustCallback(t, port, valid("the-code"))
	if result := awaitLogin(t, outcome); result.err != nil || result.code != "the-code" {
		t.Fatalf("login = %q, %v; want the code", result.code, result.err)
	}
}

func TestCallbackServerKeepsTheCodeWhenAWrongStateRequestFollows(t *testing.T) {
	port, outcome := startLogin(t)

	mustCallback(t, port, valid("the-code"))
	// The receiver may already be shutting down; either way the request must not change the outcome.
	_, _ = callbackRequest(net.JoinHostPort("127.0.0.1", port), wrongState())

	if result := awaitLogin(t, outcome); result.err != nil || result.code != "the-code" {
		t.Fatalf("login = %q, %v; want the code", result.code, result.err)
	}
}

func TestCallbackServerKeepsTheFirstOfTwoValidCallbacks(t *testing.T) {
	port, outcome := startLogin(t)

	// The first callback is answered before the second is sent, as when the page is reloaded.
	if status := mustCallback(t, port, valid("first")); status != http.StatusOK {
		t.Errorf("first callback: status = %d, want %d", status, http.StatusOK)
	}
	// The receiver may already be shutting down; either way the request must not change the outcome.
	_, _ = callbackRequest(net.JoinHostPort("127.0.0.1", port), valid("second"))

	if result := awaitLogin(t, outcome); result.err != nil || result.code != "first" {
		t.Fatalf("login = %q, %v; want the first code", result.code, result.err)
	}
}

func TestCallbackServerEndsTheLoginOnAProviderErrorWithTheExpectedState(t *testing.T) {
	port, outcome := startLogin(t)

	status := mustCallback(t, port, url.Values{
		"state":             {testState},
		"error":             {"access_denied"},
		"error_description": {"not allowed"},
	})
	if status != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", status, http.StatusUnauthorized)
	}

	result := awaitLogin(t, outcome)
	if result.err == nil || result.err.Error() != "access_denied: not allowed" {
		t.Fatalf("login = %q, %v; want the provider error", result.code, result.err)
	}
}

func TestCallbackServerEndsTheLoginWhenAValidCallbackHasNoCode(t *testing.T) {
	port, outcome := startLogin(t)

	if status := mustCallback(t, port, url.Values{"state": {testState}}); status != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", status, http.StatusBadRequest)
	}

	result := awaitLogin(t, outcome)
	if result.err == nil || !strings.Contains(result.err.Error(), "no code") {
		t.Fatalf("login = %q, %v; want a missing code error", result.code, result.err)
	}
}

func TestCallbackServerFailsWhenThePortIsTaken(t *testing.T) {
	hosts := []string{"127.0.0.1"}
	if ipv6LoopbackAvailable() {
		hosts = append(hosts, "::1")
	}
	for _, host := range hosts {
		t.Run(host, func(t *testing.T) {
			port := freeCallbackPort(t)
			taken, err := net.Listen("tcp", net.JoinHostPort(host, port))
			if err != nil {
				t.Fatalf("failed to take the port: %v", err)
			}
			defer taken.Close()

			outcome := make(chan loginOutcome, 1)
			go func() {
				code, err := StartCallbackServer(testState)
				outcome <- loginOutcome{code: code, err: err}
			}()

			result := awaitLogin(t, outcome)
			if result.err == nil || !strings.Contains(result.err.Error(), port) {
				t.Fatalf("login = %q, %v; want an error naming port %s", result.code, result.err, port)
			}

			// The failed login keeps nothing bound: every loopback address the test did not
			// take is free again.
			for _, other := range hosts {
				if other == host {
					continue
				}
				listener, err := net.Listen("tcp", net.JoinHostPort(other, port))
				if err != nil {
					t.Fatalf("port %s is still bound on %s after the failed login: %v", port, other, err)
				}
				_ = listener.Close()
			}
		})
	}
}
