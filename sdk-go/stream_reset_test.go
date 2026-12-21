// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// An HTTP/2 server can reset one stream of a shared connection (RST_STREAM)
// after it has sent the response headers. An ordinary read (a GET with no
// body and no call-specific timeout) is sent again, at most three times in
// all, with the page reads' pauses; anything else surfaces the reset.

// resetServer is an HTTP/2 TLS server. handler returns true when it has
// answered; false makes the server send the response headers and then reset
// the stream with INTERNAL_ERROR, as the platform's edge did.
func resetServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request) bool) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("request over %s, want HTTP/2", r.Proto)
		}
		if handler(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "64")
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush headers: %v", err)
		}
		// A handler that panics makes the HTTP/2 server reset its stream with
		// INTERNAL_ERROR; ErrAbortHandler keeps the panic out of the log.
		panic(http.ErrAbortHandler)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func resetTestClient(t *testing.T, server *httptest.Server, opts ...Option) *Client {
	t.Helper()
	return newTestClient(t, server, append([]Option{WithHTTPClient(server.Client())}, opts...)...)
}

// recordResetPauses replaces the pause between attempts and fixes the jitter
// at its top, so the recorded pauses are exactly the policy's.
func recordResetPauses(t *testing.T) *[]time.Duration {
	t.Helper()
	var mu sync.Mutex
	pauses := []time.Duration{}
	previousPause, previousJitter := streamResetPause, pageRetryJitter
	streamResetPause = func(ctx context.Context, _ *Client, delay time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		pauses = append(pauses, delay)
		return ctx.Err()
	}
	pageRetryJitter = func() float64 { return 1 }
	t.Cleanup(func() { streamResetPause, pageRetryJitter = previousPause, previousJitter })
	return &pauses
}

type requestLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *requestLog) add(r *http.Request) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, r.Method+" "+r.URL.Path)
	return len(l.lines)
}

func (l *requestLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func writeImage(t *testing.T, w http.ResponseWriter, id string) {
	t.Helper()
	writeJSON(t, w, imageFixture(id, "ready"))
}

func TestStreamResetGetIsSentAgain(t *testing.T) {
	// Given a server that resets the first read of an image after its headers.
	pauses := recordResetPauses(t)
	var log requestLog
	server := resetServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		if log.add(r) == 1 {
			return false
		}
		writeImage(t, w, "img_a")
		return true
	})
	client := resetTestClient(t, server)

	// When reading the image.
	image, err := client.Images().Get(t.Context(), "img_a", nil)

	// Then the second read answers it, after the first page-read pause.
	require.NoError(t, err)
	require.Equal(t, "img_a", image.ID)
	require.Equal(t, []string{"GET /images/img_a", "GET /images/img_a"}, log.all())
	require.Equal(t, []time.Duration{500 * time.Millisecond}, *pauses)
}

func TestStreamResetBeforeHeadersIsSentAgain(t *testing.T) {
	// Given a server that resets the first read before any response headers.
	recordResetPauses(t)
	var log requestLog
	server := resetServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		if log.add(r) == 1 {
			panic(http.ErrAbortHandler)
		}
		writeImage(t, w, "img_h")
		return true
	})
	client := resetTestClient(t, server)

	// When reading the image.
	image, err := client.Images().Get(t.Context(), "img_h", nil)

	// Then the second read answers it.
	require.NoError(t, err)
	require.Equal(t, "img_h", image.ID)
	require.Len(t, log.all(), 2)
}

func TestStreamResetAfterAcceptedBuild(t *testing.T) {
	// Given an accepted build whose follow-up read is reset once.
	recordResetPauses(t)
	var log requestLog
	reads := 0
	server := resetServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		log.add(r)
		if r.Method == http.MethodPost {
			writeJSON(t, w, map[string]any{"id": "img_b", "status": "pending"})
			return true
		}
		reads++
		if reads == 1 {
			return false
		}
		writeImage(t, w, "img_b")
		return true
	})
	client := resetTestClient(t, server)

	// When building.
	image, err := client.Images().Build(t.Context(), ImageFromDockerfile("FROM alpine"), nil)

	// Then the build is submitted once and its image is returned.
	require.NoError(t, err)
	require.Equal(t, "img_b", image.ID)
	require.Equal(t, []string{"POST /images", "GET /images/img_b", "GET /images/img_b"}, log.all())
}

func TestStreamResetEndsAfterThreeReads(t *testing.T) {
	// Given a server that resets every read.
	pauses := recordResetPauses(t)
	var log requestLog
	server := resetServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		log.add(r)
		return false
	})
	client := resetTestClient(t, server)

	// When reading the image.
	_, err := client.Images().Get(t.Context(), "img_c", nil)

	// Then the third reset is returned as a connection error.
	require.ErrorIs(t, err, ErrConnection)
	require.ErrorContains(t, err, "INTERNAL_ERROR")
	require.Len(t, log.all(), 3)
	require.Equal(t, []time.Duration{500 * time.Millisecond, time.Second}, *pauses)
}

func TestStreamResetOfSubmissionIsNotRepeated(t *testing.T) {
	// Given a server that resets a build submission after its headers.
	pauses := recordResetPauses(t)
	var log requestLog
	server := resetServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		log.add(r)
		return false
	})
	client := resetTestClient(t, server)

	// When building.
	_, err := client.Images().Build(t.Context(), ImageFromDockerfile("FROM alpine"), nil)

	// Then the submission is sent once and its reset is returned.
	require.ErrorIs(t, err, ErrConnection)
	require.Equal(t, []string{"POST /images"}, log.all())
	require.Empty(t, *pauses)
}

func TestStreamResetHoldIsLeftToItsWait(t *testing.T) {
	// Given a server that resets a single readiness hold (its own timeout).
	pauses := recordResetPauses(t)
	var log requestLog
	server := resetServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		log.add(r)
		return false
	})
	client := resetTestClient(t, server)

	// When holding once for readiness.
	_, err := client.Images().Get(t.Context(), "img_d", &GetArtifactOptions{Wait: true})

	// Then the hold is sent once: its caller owns any retry.
	require.ErrorIs(t, err, ErrConnection)
	require.Len(t, log.all(), 1)
	require.Empty(t, *pauses)
}

func TestStreamResetPauseStaysInsideTheRequestTimeout(t *testing.T) {
	// Given a request timeout shorter than the first pause.
	pauses := recordResetPauses(t)
	var log requestLog
	server := resetServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		log.add(r)
		return false
	})
	client := resetTestClient(t, server, WithRequestTimeout(400*time.Millisecond))

	// When reading the image.
	_, err := client.Images().Get(t.Context(), "img_e", nil)

	// Then the reset is returned at once: the attempts share one deadline.
	require.ErrorIs(t, err, ErrConnection)
	require.ErrorContains(t, err, "INTERNAL_ERROR")
	require.Len(t, log.all(), 1)
	require.Empty(t, *pauses)
}

func TestStreamResetLaterAttemptGetsWhatIsLeft(t *testing.T) {
	// Given a one-second request timeout, a reset first read and a second
	// read that never answers.
	pauses := recordResetPauses(t)
	var log requestLog
	server := resetServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		if log.add(r) == 1 {
			return false
		}
		<-r.Context().Done()
		return true
	})
	client := resetTestClient(t, server, WithRequestTimeout(time.Second))

	// When reading the image (the recorded pause returns at once).
	started := time.Now()
	_, err := client.Images().Get(t.Context(), "img_g", nil)
	elapsed := time.Since(started)

	// Then the second read times out when the shared deadline, less the
	// 500 ms pause, runs out: well before a fresh one-second timeout.
	require.ErrorIs(t, err, ErrClientTimeout)
	require.Equal(t, []time.Duration{500 * time.Millisecond}, *pauses)
	require.Len(t, log.all(), 2)
	require.Greater(t, elapsed, 350*time.Millisecond)
	require.Less(t, elapsed, 850*time.Millisecond)
}

func TestStreamResetPauseStaysInsideTheCallerDeadline(t *testing.T) {
	// Given a caller deadline shorter than the first pause.
	pauses := recordResetPauses(t)
	var log requestLog
	server := resetServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		log.add(r)
		return false
	})
	client := resetTestClient(t, server)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	// When reading the image.
	_, err := client.Images().Get(ctx, "img_k", nil)

	// Then the reset itself is returned, not a timeout.
	require.ErrorIs(t, err, ErrConnection)
	require.ErrorContains(t, err, "INTERNAL_ERROR")
	require.Len(t, log.all(), 1)
	require.Empty(t, *pauses)
}

func TestStreamResetPageKeepsThreeReads(t *testing.T) {
	// Given a server that resets every page read.
	streamPauses := recordResetPauses(t)
	pagePauses := recordPageRetryPauses(t)
	var log requestLog
	server := resetServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		log.add(r)
		return false
	})
	client := resetTestClient(t, server)

	// When walking the images.
	var walkErr error
	for _, err := range client.Images().ListAll(t.Context(), nil) {
		walkErr = err
	}

	// Then the page gets three reads in all, paced by the walk alone.
	require.ErrorIs(t, walkErr, ErrConnection)
	require.Len(t, log.all(), 3)
	require.Len(t, *pagePauses, 2)
	require.Empty(t, *streamPauses)
}

func TestStreamResetPauseEndsOnCancellation(t *testing.T) {
	// Given a pause that the caller's cancellation interrupts.
	var log requestLog
	server := resetServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		log.add(r)
		return false
	})
	client := resetTestClient(t, server)
	ctx, cancel := context.WithCancel(t.Context())
	previous := streamResetPause
	streamResetPause = func(ctx context.Context, client *Client, delay time.Duration) error {
		cancel()
		return previous(ctx, client, delay)
	}
	t.Cleanup(func() { streamResetPause = previous })

	// When reading the image.
	_, err := client.Images().Get(ctx, "img_f", nil)

	// Then the read ends with the cancellation and is not sent again.
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, log.all(), 1)
}

// fakeStreamError converts to the SDK's view of a stream reset the way the
// standard library's HTTP/2 stream error does (its As method).
type fakeStreamError struct{ code uint32 }

func (e fakeStreamError) Error() string {
	return "stream error " + strconv.FormatUint(uint64(e.code), 10)
}

func (e fakeStreamError) As(target any) bool {
	reset, ok := target.(*http2StreamReset)
	if ok {
		*reset = http2StreamReset{StreamID: 1, Code: e.code}
	}
	return ok
}

func TestStreamResetCodes(t *testing.T) {
	for code, want := range map[uint32]bool{
		0x1: false, // PROTOCOL_ERROR: the client's own fault
		0x2: true,  // INTERNAL_ERROR
		0x7: true,  // REFUSED_STREAM: not processed
		0x8: false, // CANCEL
		0xb: false, // ENHANCE_YOUR_CALM
	} {
		err := &Error{Source: SourceSDK, Err: fakeStreamError{code}, category: ErrConnection}
		require.Equal(t, want, streamReset(err), "code %#x", code)
	}
	require.False(t, streamReset(errors.New("plain")))
}
