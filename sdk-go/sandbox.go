// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Sandbox is a concurrency-safe live handle. Obtain one from Client.Get, List,
// Search or FindByName. Metadata getters do not perform I/O.
type Sandbox struct {
	client *Client
	id     string
	mu     sync.RWMutex
	info   SandboxInfo
	// reasonFromRead permits borrowing info.Error only until an event replaces
	// the observation. It is protected with info by mu.
	reasonFromRead bool
	// wakes counts the wakes (start, resume, restart) accepted on the
	// handle, protected by mu: a stop's wait leaves a newer one's pending
	// start alone. unversionedWakes counts those whose 202 carried no
	// version.
	wakes            uint64
	unversionedWakes uint64
	// submissions numbers the wake and stop POSTs the handle sends (each
	// capacity retry anew), and stopSubmitted is the latest accepted stop's
	// number, protected by mu: the 202 of a wake sent before an accepted
	// stop and without a version was cancelled by it.
	submissions   uint64
	stopSubmitted uint64
	// wakeVersion is the version of the latest wake the handle accepted with
	// one (zero with wakeVersionKnown unset: none), and stopVersion the
	// latest stop's, protected by mu: an observation older than both does
	// not touch the wake fields, and a wake older than the stop was
	// cancelled by it.
	wakeVersion      int64
	wakeVersionKnown bool
	stopVersion      int64
	stopVersionKnown bool
	// pendingVersion is the newest version at which an observation the
	// handle took showed a start pending: a stop accepted before it does not
	// clear it (clearPendingStart).
	pendingVersion      int64
	pendingVersionKnown bool
	// observedVersion is the newest version of an observation whose wake
	// fields the handle took: a wake 202 older than it does not set them
	// again (fenceWake).
	observedVersion      int64
	observedVersionKnown bool
	// observations counts the updates of the handle's state and wake
	// fields, protected by mu: fields merged into a read later apply only
	// while the handle still holds that read (observeWake).
	observations       uint64
	toolboxURL         string
	explicitToolboxURL bool
	// toolboxScoped records whether the toolbox URL is scoped to this
	// sandbox (see toolboxOverrideScoped); signed file URLs and signing key
	// rotation require it.
	toolboxScoped bool
	auth          *sandboxCredential
	toolboxClient *toolboxClient
	interpreter   *Interpreter
}

type sandboxInit struct {
	Info SandboxInfo
	// ToolboxURL is a trusted API-provided proxy BASE, scoped once by newSandbox.
	ToolboxURL string
	Options    GetSandboxOptions
	// AccessToken and AccessTokenExpiresAt carry an API-issued sandbox token
	// (a create or fork response); they are kept out of SandboxInfo so that
	// printing metadata never prints a credential.
	AccessToken          string
	AccessTokenExpiresAt time.Time
	// FromCreate permits refreshing the initial, API-issued token.
	FromCreate bool
}

// newSandbox is also the construction seam for create/fork implementations.
func (c *Client) newSandbox(init sandboxInit) (*Sandbox, error) {
	endpoint, err := scopedToolboxURL(init.ToolboxURL, init.Info.ID, init.Options.ToolboxURL)
	if err != nil {
		return nil, err
	}
	sandbox := &Sandbox{
		client: c, id: init.Info.ID, info: cloneSandboxInfo(init.Info),
		// Initial reasons come from API metadata (Get/List), never events.
		reasonFromRead: init.Info.Error != "",
		toolboxURL:     endpoint, explicitToolboxURL: init.Options.ToolboxURL != "",
		toolboxScoped: toolboxOverrideScoped(init.Options.ToolboxURL, init.Info.ID),
	}
	token := init.Options.AccessToken
	if token == "" {
		token = init.AccessToken
	}
	sandbox.auth = &sandboxCredential{
		sandbox: sandbox, cache: tokenCache{owner: c, now: time.Now},
		mintable: init.Options.AccessToken == "" || init.FromCreate,
	}
	sandbox.auth.cache.value = cachedToken{token: token}
	if init.FromCreate && !init.AccessTokenExpiresAt.IsZero() {
		sandbox.auth.cache.value.expiresAt = init.AccessTokenExpiresAt
		sandbox.auth.cache.value.refreshAt = init.AccessTokenExpiresAt.Add(-time.Minute)
	}
	sandbox.toolboxClient = &toolboxClient{sandbox: sandbox}
	return sandbox, nil
}

// ID returns the sandbox's stable ID.
func (s *Sandbox) ID() string { return s.id }

// Name returns the last observed name, or empty before it was reported.
func (s *Sandbox) Name() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.info.Name
}

// State returns the last observed state, or SandboxStateUnknown before a read.
func (s *Sandbox) State() SandboxState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.info.State == "" {
		return SandboxStateUnknown
	}
	return s.info.State
}

// Info returns an independent copy, including maps, slices and optional values.
// It never contains a credential; see AccessToken.
func (s *Sandbox) Info() SandboxInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneSandboxInfo(s.info)
}

// AccessToken returns the sandbox access token the handle currently holds and
// when it expires (zero when unknown). The token is a credential for this
// sandbox's toolbox: never log or print it. It is empty until the API issued
// one or GetSandboxOptions supplied one; the SDK mints and refreshes it as
// needed when the handle calls the toolbox.
func (s *Sandbox) AccessToken() (token string, expiresAt time.Time) {
	current := s.auth.cache.snapshot()
	return current.token, current.expiresAt
}

// Refresh reloads metadata. It returns ErrNotFound if the sandbox no longer
// exists, or ErrClientClosed after the owning client closes.
func (s *Sandbox) Refresh(ctx context.Context) error {
	observation, err := s.client.getSandbox(ctx, s.id)
	if err != nil {
		return err
	}
	_, err = s.takeRead(observation, nil)
	return err
}

// takeRead records a read of the sandbox on the handle: its toolbox URL,
// and everything else it shows unless stale (nil: never) reports it stale.
// stale runs under s.mu, so no read the handle takes meanwhile can slip
// between that decision and the update.
func (s *Sandbox) takeRead(observation sandboxObservation, stale func() bool) (bool, error) {
	endpoint, err := scopedToolboxURL(observation.toolboxURL, s.id, "")
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if stale != nil && stale() {
		if !s.explicitToolboxURL && endpoint != "" {
			s.toolboxURL = endpoint
		}
		return true, nil
	}
	before := s.info
	s.replaceInfo(observation.info)
	if s.staleWakeFields(observation.wake) {
		keepWakeFields(&s.info, before)
	} else {
		s.noteObservedWake(observation.wake)
	}
	s.reasonFromRead = true
	s.info.ID = s.id
	if !s.explicitToolboxURL && endpoint != "" {
		s.toolboxURL = endpoint
	}
	return false, nil
}

// replaceInfo requires s.mu. An observation that omits persistence, kvm or the
// fork origin retains the known value; an explicit value wins.
func (s *Sandbox) replaceInfo(info SandboxInfo) {
	if info.Persistent == nil {
		info.Persistent = clonePointer(s.info.Persistent)
	}
	if info.KVM == nil {
		info.KVM = clonePointer(s.info.KVM)
	}
	if info.ForkedFrom == "" {
		info.ForkedFrom = s.info.ForkedFrom
	}
	s.info = info
	s.observations++
}

func (s *Sandbox) toolbox() *toolboxClient { return s.toolboxClient }

func clonePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneSandboxInfo(info SandboxInfo) SandboxInfo {
	out := info
	out.Labels = maps.Clone(info.Labels)
	out.PortMap = slices.Clone(info.PortMap)
	out.CACertificateFingerprints = slices.Clone(info.CACertificateFingerprints)
	out.Image = clonePointer(info.Image)
	out.Snapshot = clonePointer(info.Snapshot)
	out.Persistent = clonePointer(info.Persistent)
	out.KVM = clonePointer(info.KVM)
	out.Spot = clonePointer(info.Spot)
	out.Desktop = clonePointer(info.Desktop)
	out.MacDevelopment = clonePointer(info.MacDevelopment)
	out.GPUCount = clonePointer(info.GPUCount)
	out.Resources.CPUMax = clonePointer(info.Resources.CPUMax)
	out.Resources.MemoryMaxGiB = clonePointer(info.Resources.MemoryMaxGiB)
	out.Resources.DiskMaxGiB = clonePointer(info.Resources.DiskMaxGiB)
	out.Resources.MemoryMaxMiB = clonePointer(info.Resources.MemoryMaxMiB)
	out.Resources.DiskMaxMiB = clonePointer(info.Resources.DiskMaxMiB)
	out.LifecyclePolicy = clonePointer(info.LifecyclePolicy)
	if out.LifecyclePolicy != nil {
		out.LifecyclePolicy.Timeout = clonePointer(info.LifecyclePolicy.Timeout)
		out.LifecyclePolicy.IdleExpiry = clonePointer(info.LifecyclePolicy.IdleExpiry)
	}
	return out
}

// String returns a credential-free description.
func (s *Sandbox) String() string { return "daytona.Sandbox(" + s.id + ")" }

// GoString returns a credential-free description.
func (s *Sandbox) GoString() string { return s.String() }

// toolboxOverrideScoped reports whether a caller's toolbox URL override is
// scoped to sandbox id: no override (the API-provided URL is always scoped), a
// {sandboxId} or {sandbox_id} template, or a URL whose path ends with the ID.
// It is decided from the original override, because once a template is
// expanded it cannot be told apart from a literal URL.
func toolboxOverrideScoped(override, id string) bool {
	if override == "" || strings.Contains(override, "{sandboxId}") || strings.Contains(override, "{sandbox_id}") {
		return true
	}
	parsed, err := url.Parse(override)
	if err != nil {
		return false
	}
	escaped := strings.TrimRight(parsed.EscapedPath(), "/")
	decoded := strings.TrimRight(parsed.Path, "/")
	return strings.HasSuffix(escaped, "/"+url.PathEscape(id)) || strings.HasSuffix(decoded, "/"+id)
}
