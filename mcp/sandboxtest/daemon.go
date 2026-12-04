// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Package sandboxtest provides an HTTP-backed daemon for sandbox tool tests.
package sandboxtest

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

// Info configures the guest's handshake. Empty optional fields are omitted.
type Info struct {
	WorkDir     string
	UserHomeDir string
	BuildTime   string
}

// Request records a Do attempt, including attempts intercepted by SetOutcome.
type Request struct {
	Method  string
	Path    string
	Query   url.Values
	Options sandboxtools.DoOptions
}

// Daemon implements sandboxtools.Daemon using a real HTTP server. Its fixture
// methods are safe to call concurrently with Do. Construct it with New.
type Daemon struct {
	t                testing.TB
	server           *httptest.Server
	client           *http.Client
	extensions       *http.ServeMux
	routes           *http.ServeMux
	contract         *contract
	mu               sync.RWMutex
	info             Info
	quiet            bool
	outcome          func(*http.Request) *sandboxtools.OutcomeError
	requests         []Request
	files            map[string]*file
	directories      map[string]bool
	pathNames        map[string]string
	atomicFailure    *failure
	listingFailure   map[int]int
	clock            func() time.Time
	processes        map[string]*processEntry
	nextProcess      uint64
	nextPID          int32
	urlSafeLogBase64 bool
	close            sync.Once
	shutdown         chan struct{}
	escalations      sync.WaitGroup
	closing          bool
}

var _ sandboxtools.Daemon = (*Daemon)(nil)

// New starts a daemon with /workspace and /root directories and quiet reads
// enabled. The test's cleanup closes it automatically.
func New(t testing.TB) *Daemon {
	t.Helper()
	d := &Daemon{
		t: t, extensions: http.NewServeMux(), contract: defaultContract(t),
		info:  Info{WorkDir: "/workspace", UserHomeDir: "/root", BuildTime: "2026-10-10T00:00:00Z"},
		quiet: true, files: make(map[string]*file),
		directories:    map[string]bool{"/": true, "/workspace": true, "/root": true},
		pathNames:      make(map[string]string),
		listingFailure: make(map[int]int),
		clock:          time.Now, processes: make(map[string]*processEntry), routes: http.NewServeMux(),
	}
	d.registerRoutes()
	d.server = httptest.NewUnstartedServer(http.HandlerFunc(d.serveHTTP))
	d.server.Config.ReadHeaderTimeout = 5 * time.Second
	d.server.Start()
	transport := &http.Transport{
		DialContext:  (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxIdleConns: 32, MaxIdleConnsPerHost: 32, IdleConnTimeout: 30 * time.Second,
	}
	// A tool's context owns the response deadline, including long-poll handlers.
	d.client = &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	t.Cleanup(d.Close)
	return d
}

// Close stops the server and releases idle connections. It is idempotent.
func (d *Daemon) Close() {
	d.close.Do(func() {
		d.mu.Lock()
		d.closing = true
		if d.shutdown != nil {
			close(d.shutdown)
		}
		d.mu.Unlock()
		d.escalations.Wait()
		d.client.CloseIdleConnections()
		d.server.Close()
	})
}

// Handle adds an HTTP ServeMux pattern. Extensions take precedence over built-in
// routes and bypass contract validation, permitting intentionally hostile replies.
// Duplicate or conflicting extension patterns follow ServeMux's panic rules.
func (d *Daemon) Handle(pattern string, handler http.HandlerFunc) {
	d.extensions.HandleFunc(pattern, handler)
}

// QuietReads reports whether quiet metadata reads are supported.
func (d *Daemon) QuietReads() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.quiet
}

// SetQuietReads changes the advertised quiet-read capability.
func (d *Daemon) SetQuietReads(enabled bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.quiet = enabled
}

// SetOutcome installs a callback before HTTP delivery; nil clears it. Callbacks
// run without the daemon's lock and must synchronize their own mutable state.
func (d *Daemon) SetOutcome(outcome func(*http.Request) *sandboxtools.OutcomeError) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.outcome = outcome
}

// SetInfo replaces the handshake without creating the directories it names.
func (d *Daemon) SetInfo(info Info) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.info = info
}

// SetAtomicFailure refuses the next atomic upload once. A zero status clears it.
func (d *Daemon) SetAtomicFailure(status int, code string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.atomicFailure = nil
	if status != 0 {
		d.atomicFailure = &failure{Status: status, Code: code, Message: http.StatusText(status)}
	}
}

// SetListingFailure refuses listings at exactly depth. A zero status clears it.
func (d *Daemon) SetListingFailure(depth, status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if status == 0 {
		delete(d.listingFailure, depth)
		return
	}
	d.listingFailure[depth] = status
}

// Requests returns an independent snapshot, ordered by the start of Do.
func (d *Daemon) Requests() []Request {
	d.mu.RLock()
	defer d.mu.RUnlock()
	requests := slices.Clone(d.requests)
	for i := range requests {
		requests[i].Query = cloneQuery(requests[i].Query)
	}
	return requests
}

func cloneQuery(query url.Values) url.Values {
	snapshot := make(url.Values, len(query))
	for key, values := range query {
		snapshot[key] = slices.Clone(values)
	}
	return snapshot
}
