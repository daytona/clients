// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"time"
)

type waitReadOptions struct {
	deadline time.Time
	longPoll bool
}

type waitReadResult struct {
	detail sandboxObservation
	err    error
	// elapsed is how long the request took, for the wait's poll spacing.
	elapsed time.Duration
}

func (w *sandboxWait) readRequest(ctx context.Context, options waitReadOptions) (apiRequest, error) {
	remaining := waitRemaining(options.deadline)
	if remaining == 0 {
		return apiRequest{}, w.expiredAt(ctx, options.deadline)
	}
	budget := w.sandbox.client.config.timeout
	spec := apiRequest{Path: w.path}
	targets := slices.Compact(slices.Sorted(slices.Values(w.states)))
	if options.longPoll && (budget <= 0 || budget > waitSlice) {
		budget = waitSlice
	}
	if options.longPoll && len(targets) == 1 && w.readsHeld() {
		target, err := waitWireState(targets[0])
		if err != nil {
			return apiRequest{}, err
		}
		hold := waitSlice
		if remaining > 0 {
			hold = min(hold, remaining)
		}
		spec.Query = url.Values{
			w.waitQueryKey(targets[0]): {target}, "timeout_ms": {strconv.FormatInt(wireMilliseconds(hold), 10)},
		}
		budget = hold + waitReadSlack
	}
	if remaining > 0 && (budget <= 0 || remaining < budget) {
		budget = remaining
	}
	spec.Timeout = budget
	if budget <= 0 {
		spec.Timeout = NoTimeout
	}
	return spec, nil
}

// waitQueryKey is the query parameter that holds a long poll for target.
// destroyed uses wait_exact: the loose wait=deleted is met by deleting already.
// stopped uses it once the sandbox was seen stopping: the loose wait=stopped is
// met by stopping too, so it would answer every poll of a stop at once. Before
// that read the loose form stays, so a deletion that started earlier is seen at
// once; one that starts during the stop is seen when the hold ends (deleting
// satisfies only the loose form).
func (w *sandboxWait) waitQueryKey(target SandboxState) string {
	switch {
	case target == SandboxStateDestroyed:
		return "wait_exact"
	case target == SandboxStateStopped && w.sandbox.rawState() == "stopping":
		return "wait_exact"
	default:
		return "wait"
	}
}

func (w *sandboxWait) fetch(ctx context.Context, options waitReadOptions) waitReadResult {
	spec, err := w.readRequest(ctx, options)
	if err != nil {
		return waitReadResult{err: err}
	}
	var raw JSONValue
	spec.Result = &raw
	started := time.Now()
	if err = w.sandbox.client.api().do(ctx, spec); err != nil {
		if ctx.Err() == nil && errors.Is(err, ErrClientTimeout) && waitRemaining(options.deadline) == 0 {
			return waitReadResult{err: w.expiredAt(ctx, options.deadline)}
		}
		return waitReadResult{err: err}
	}
	detail, err := parseSandbox(raw)
	return waitReadResult{detail: detail, err: err, elapsed: time.Since(started)}
}

func (w *sandboxWait) accept(result waitReadResult) (stateObservation, error) {
	if result.err != nil {
		if w.missingIsDestroyed && errors.Is(result.err, ErrNotFound) {
			return w.sandbox.observeGone(), nil
		}
		return stateObservation{}, result.err
	}
	endpoint, err := scopedToolboxURL(result.detail.toolboxURL, w.sandbox.id, "")
	if err != nil {
		return stateObservation{}, err
	}
	if outcome, stale := w.staleRead(result.detail); stale {
		return outcome, nil
	}
	s := w.sandbox
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.info
	s.replaceInfo(result.detail.info)
	if s.staleWakeFields(result.detail.wake) {
		keepWakeFields(&s.info, before)
	} else {
		s.noteObservedWake(result.detail.wake)
	}
	s.reasonFromRead = true
	s.info.ID = s.id
	if !s.explicitToolboxURL && endpoint != "" {
		s.toolboxURL = endpoint
	}
	outcome := s.observed(result.detail.wake)
	outcome.takenAt, outcome.fullRead = s.observations, true
	return outcome, nil
}

// acceptBatchItem takes a batched read's item: its state, wire status and
// error message, and every other field it carries (mergeBatchItem). Batch-wait
// items carry no toolbox proxy URL; one that does is validated and adopted as
// a full read's is, and a malformed one fails the wait as it would there.
func (w *sandboxWait) acceptBatchItem(item sandboxObservation) (stateObservation, error) {
	var endpoint string
	if item.carried["toolbox_proxy_url"] {
		var err error
		if endpoint, err = scopedToolboxURL(item.toolboxURL, w.sandbox.id, ""); err != nil {
			return stateObservation{}, err
		}
	}
	if outcome, stale := w.staleRead(item); stale {
		return outcome, nil
	}
	s := w.sandbox
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.info
	s.info = mergeBatchItem(s.info, item)
	if s.staleWakeFields(item.wake) {
		keepWakeFields(&s.info, before)
	} else {
		s.noteObservedWake(item.wake)
	}
	s.observations++
	s.reasonFromRead = true
	if !s.explicitToolboxURL && endpoint != "" {
		s.toolboxURL = endpoint
	}
	outcome := s.observed(item.wake)
	outcome.takenAt = s.observations
	return outcome, nil
}

// mergeBatchItem is current with the item's state and wire status, its error
// message when it sent the field, and every other field the item carried
// (present and not null), which replaces current's. A field it omits, or
// sends as null, keeps current's: the API builds batch-wait items without the
// detail extras (labels, the lifecycle policy, spot, the run timestamps, the
// macOS boot mode and reservation, ...). The API sends "error" on every item,
// null when no failure is recorded, describing the current state: sent (a
// string or null) it replaces the handle's, so a null clears a stale one, as a
// frame without one does; omitted it keeps the handle's.
func mergeBatchItem(current SandboxInfo, item sandboxObservation) SandboxInfo {
	fresh, carried := item.info, item.carried
	out := current
	out.State, out.RawState = fresh.State, fresh.RawState
	if item.errorSent {
		out.Error, out.jsonKnown.error = fresh.Error, fresh.jsonKnown.error
	}
	take := func(key string, apply func()) {
		if carried[key] {
			apply()
		}
	}
	take("name", func() { out.Name, out.jsonKnown.name = fresh.Name, fresh.jsonKnown.name })
	take("class", func() { out.Class, out.RawClass = fresh.Class, fresh.RawClass })
	take("user", func() { out.User, out.jsonKnown.user = fresh.User, fresh.jsonKnown.user })
	take("region_id", func() { out.Region = fresh.Region })
	take("forked_from", func() { out.ForkedFrom, out.jsonKnown.forkedFrom = fresh.ForkedFrom, true })
	take("reservation_id", func() { out.ReservationID, out.jsonKnown.reservationID = fresh.ReservationID, true })
	take("ca_certificate_fingerprints", func() {
		out.CACertificateFingerprints = slices.Clone(fresh.CACertificateFingerprints)
	})
	take("image_build_id", func() { out.ImageBuildID, out.jsonKnown.imageBuildID = fresh.ImageBuildID, true })
	take("mac_boot_mode", func() { out.MacBootMode = fresh.MacBootMode })
	take("mac_development", func() { out.MacDevelopment = clonePointer(fresh.MacDevelopment) })
	take("ssh_gateway_host", func() { out.SSHGatewayHost = fresh.SSHGatewayHost })
	take("ssh_gateway_port", func() { out.SSHGatewayPort = fresh.SSHGatewayPort })
	take("image", func() { out.Image = clonePointer(fresh.Image) })
	take("snapshot", func() { out.Snapshot = clonePointer(fresh.Snapshot) })
	take("persistent", func() { out.Persistent = clonePointer(fresh.Persistent) })
	take("kvm", func() { out.KVM = clonePointer(fresh.KVM) })
	// Batch-wait items omit it (the contract): an omitted one keeps the handle's.
	take("desktop", func() { out.Desktop = clonePointer(fresh.Desktop) })
	take("spot", func() { out.Spot = clonePointer(fresh.Spot) })
	take("gpu_count", func() { out.GPUCount = clonePointer(fresh.GPUCount) })
	take("gpu_type", func() { out.GPUType = fresh.GPUType })
	take("lifecycle_policy", func() { out.LifecyclePolicy = clonePointer(fresh.LifecyclePolicy) })
	// A present labels object replaces the handle's, an empty one included.
	// Batch items carry no labels today, so this only matters if they do.
	take("labels", func() { out.Labels = maps.Clone(fresh.Labels) })
	take("port_map", func() { out.PortMap = slices.Clone(fresh.PortMap) })
	mergeBatchResources(&out, fresh, carried)
	take("created_at", func() { out.CreatedAt, out.createdAtWire = fresh.CreatedAt, fresh.createdAtWire })
	take("updated_at", func() { out.UpdatedAt, out.updatedAtWire = fresh.UpdatedAt, fresh.updatedAtWire })
	take("started_at", func() { out.StartedAt, out.startedAtWire = fresh.StartedAt, fresh.startedAtWire })
	take("stopped_at", func() { out.StoppedAt, out.stoppedAtWire = fresh.StoppedAt, fresh.stoppedAtWire })
	take("last_activity_at", func() { out.LastActivityAt = fresh.LastActivityAt })
	take("create_timeout_at", func() { out.CreateTimeoutAt = fresh.CreateTimeoutAt })
	mergeBatchWake(&out, item)
	take("spot_evicted_at", func() {
		out.SpotEvictedAt, out.spotEvictedAtWire = fresh.SpotEvictedAt, fresh.spotEvictedAtWire
	})
	return out
}

func mergeBatchResources(out *SandboxInfo, fresh SandboxInfo, carried map[string]bool) {
	resources := &out.Resources
	if carried["cpu"] {
		resources.CPU = fresh.Resources.CPU
	}
	if carried["cores_max"] {
		resources.CPUMax = clonePointer(fresh.Resources.CPUMax)
	}
	if carried["memory_mib"] {
		resources.MemoryGiB = fresh.Resources.MemoryGiB
		resources.MemoryMiB = fresh.Resources.MemoryMiB
	}
	if carried["disk_mib"] {
		resources.DiskGiB = fresh.Resources.DiskGiB
		resources.DiskMiB = fresh.Resources.DiskMiB
	}
	if carried["memory_max_mib"] {
		resources.MemoryMaxGiB = clonePointer(fresh.Resources.MemoryMaxGiB)
		resources.MemoryMaxMiB = clonePointer(fresh.Resources.MemoryMaxMiB)
	}
	if carried["disk_max_mib"] {
		resources.DiskMaxGiB = clonePointer(fresh.Resources.DiskMaxGiB)
		resources.DiskMaxMiB = clonePointer(fresh.Resources.DiskMaxMiB)
	}
	if carried["cpu"] || carried["memory_mib"] || carried["disk_mib"] {
		out.jsonKnown.resources = true
	}
}

func (w *sandboxWait) read(ctx context.Context, options waitReadOptions) (stateObservation, error) {
	return w.accept(w.fetch(ctx, options))
}

func (w *sandboxWait) readOutcome(outcome stateObservation) (bool, error) {
	if decided, ruled, err := w.wakeRead(outcome); ruled {
		return decided, err
	}
	if w.target(outcome.State) {
		return true, nil
	}
	if slices.Contains(w.terminal, outcome.State) {
		return true, w.terminalError(outcome)
	}
	return false, nil
}

// observedState names a read's state for the poll spacing: its wire status
// when the server sent one.
func observedState(outcome stateObservation) string {
	if outcome.RawState != "" {
		return outcome.RawState
	}
	return string(outcome.State)
}

// rawState is the wire status the handle last observed.
func (s *Sandbox) rawState() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.info.RawState
}

// observeGone records a 404 during a delete as destroyed. A 404 carries no
// error information, so the handle keeps a message only when it already holds
// it with destroyed / deleted, from a read or an event (as Python and
// TypeScript do); a message never labels another state.
func (s *Sandbox) observeGone() stateObservation {
	s.mu.Lock()
	defer s.mu.Unlock()
	gone := stateObservation{State: SandboxStateDestroyed, RawState: "deleted"}
	if s.info.State == gone.State && s.info.RawState == gone.RawState {
		gone.Reason = s.info.Error
		return gone
	}
	s.info.State, s.info.RawState = gone.State, gone.RawState
	s.info.Error = ""
	s.observations++
	s.reasonFromRead = false
	return gone
}

// Read the reason and its provenance under one lock; never carry the lock into
// the confirming network read. Public Info still includes event-backed reasons.
func (s *Sandbox) readReasonFor(outcome stateObservation) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.reasonFromRead && s.info.State == outcome.State && s.info.RawState == outcome.RawState {
		return s.info.Error
	}
	return ""
}
