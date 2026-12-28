// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"unicode/utf8"
)

// Create creates a Linux sandbox from an image of this project, by name or
// img_ ID. Empty image boots the platform default image (Python 3 included),
// where the deployment configures one; otherwise the create fails with
// DEFAULT_IMAGE_NOT_CONFIGURED, so register an image first.
// A registry reference such as "python:3.12" is not a create source: import it
// once with client.Images().Pull and create from the returned image's name or
// ID (an unknown image returns ErrImageNotFound). Whitespace-only images return
// ErrBadRequest, as do invalid UTF-8 image identifiers.
//
// HTTP 503 (any code) and 429 (except LIMIT_EXCEEDED) refusals are retried
// within Wait, whose default is 60 seconds. Refused attempts and retry pauses
// reduce readiness; the accepted request's duration does not.
// NoWait disables retries; WaitForever removes the SDK deadline. Retries reuse
// the same body and idempotency key. A server retry hint (including zero) sets
// the pause; without one, it is 1 second doubling to 10 seconds. A retry that
// cannot fit after the full pause returns the last refusal unchanged. Admitted
// requests keep the request timeout they would have without retries and the
// caller context, even if they outlast Wait;
// ambiguous transport failures are never retried automatically.
//
// Waiting for capacity is normal: the API may accept the create as queued
// (HTTP 202) and place it when capacity frees up, within CreateTimeout, whose
// server default is one day where the server keeps timed-out creates or converts
// the image on the Mac first, otherwise one hour (Info().CreateTimeoutAt is the deadline,
// when the API reports it). No queue position or estimate is reported. A short CreateTimeout
// (for example 10 to 30 seconds) is the fail-fast choice for callers that fail
// over to another region. A create never placed in time returns
// *QueueTimeoutError (errors.Is ErrTimeout and ErrConflict; errors.As also
// finds its *SandboxTerminalStateError, reason queue_timed_out); one that was
// placed but did not boot in time returns *SandboxTerminalStateError with
// reason boot_timed_out. A retry with the same idempotency key within one hour
// of that failure returns the same failed sandbox and the same error: retry
// elsewhere with a new key, or delete it first. Delete cancels a queued create.
// LIMIT_EXCEEDED (429) is never retried; today it reports the running quota
// (LimitName names it). Once above-quota work queues, it is returned only when
// the queued backlog is also full (LimitName "max_queued_vms"), so do not rely
// on it firing at the running quota.
//
// Once accepted, error, destroying or destroyed returns *SandboxTerminalStateError
// with Operation "create", SandboxID, the raw status and any server reason, as
// does a failed create other than the queue's timeout.
// A terminal create response fails immediately, even with NoWait or a spent hold.
// A sandbox not found during the wait reports destroyed with no raw status.
// A wait that times out or otherwise fails a read returns the last observed
// handle with a nil error; check State() or Info() before using it. If the server
// accepted the request, the returned *Sandbox is non-nil even when err is non-nil:
// delete it or keep it. Caller cancellation or deadline expiry remains reachable
// through errors.Is. A lost POST response
// returns SandboxCreateConnectionError or SandboxCreateRequestTimeoutError,
// carrying the idempotency key to reuse with identical options, including when
// the caller's context interrupted the POST.
// SandboxCreateConnectionError can also report a failure before the POST was
// sent, such as bearer exchange failure or client closure. Retrying with the
// carried key and identical options is safe in either case.
// A name derives a stable idempotency key: repeating it returns the same sandbox,
// even after failure, until that sandbox is deleted. Use the non-nil handle or
// SandboxTerminalStateError.SandboxID to recover it with Get or delete it.
//
// The handle holds what the create response reports (ID, name, state, image,
// reservation and, when reported, the lifecycle policy) plus what the request
// fixed (class, region, an img_ ID you passed) until something reads the
// sandbox. A create returns with no wait and no read when the response already
// reports the sandbox started, with NoWait, or when refused attempts, retry
// pauses and the server hold (wait_cap_seconds) used up a finite wait.
// Otherwise it waits as every wait
// does (the README's "How waits work"): a target state the events stream
// reports ends it with no further request, except that a macOS sandbox seen
// reaching started is read once more for its boot mode and reservation; a
// terminal report gets a first
// confirming read while budget remains (none with the budget spent, and a
// failed read keeps the reported state; a read that no longer finds the
// sandbox is not a failed read: it confirms a reported destroyed, and
// otherwise ends the wait as not found), and a report that read refutes is
// read again on a back-off while the stream repeats it; the final check of a
// bounded wait the stream decides may read once; and the batched reads poll
// while no socket can decide (a wait read in batches has no final check).
// A plain read it makes (a confirming read made alone) refreshes every detail
// field; a batched read (confirming reads made together included) updates
// only the fields its item carries, so detail fields it omits stay
// unknown. A spent budget or a failed read other than a missing sandbox returns
// the handle with a nil error; a terminal state returns the handle and its error.
// The fallback batch rounds retry a transient failure within the budget; the
// confirming reads and the final check's read do not. The caller's
// cancellation or context deadline is returned.
// Call Refresh before reading Info().Resources, Info().Labels or other detail
// fields. Inside the sandbox, nproc reports the CPU limit
// (Resources.CPUMax * 2 vCPUs), while memory can start near
// the guarantee and grow on demand up to the memory limit: /proc/meminfo shows
// the memory present now, and Metrics reports the limit as the total.
func (c *Client) Create(ctx context.Context, image string, opts *CreateOptions) (*Sandbox, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	options := CreateOptions{}
	if opts != nil {
		options = *opts
	}
	prepared, err := prepareLinuxCreate(image, options)
	if err != nil {
		return nil, err
	}
	return c.submitCreate(ctx, prepared)
}

func prepareLinuxCreate(image string, options CreateOptions) (preparedCreate, error) {
	if image != "" && createTrim(image) == "" {
		return preparedCreate{}, badRequest("image must be a non-empty string")
	}
	if !utf8.ValidString(image) {
		return preparedCreate{}, badRequest("image must be valid UTF-8")
	}
	prepared, err := prepareCreateCommon(CreateFromSnapshotOptions{
		Name: options.Name, Labels: options.Labels, Ports: options.Ports,
		LifecyclePolicy: options.LifecyclePolicy, Region: options.Region,
		Wait: options.Wait, CreateTimeout: options.CreateTimeout, IdempotencyKey: options.IdempotencyKey,
	})
	if err != nil {
		return prepared, err
	}
	persistent := options.Persistent != nil && *options.Persistent
	if err = lifecyclePolicyClassSupport(options.LifecyclePolicy, SandboxInfo{
		Class: SandboxClassLinux, Persistent: &persistent,
	}); err != nil {
		return prepared, err
	}
	switch options.CPUArch {
	case "", CPUArchAMD64, CPUArchARM64:
	default:
		return prepared, badRequest("CPUArch must be amd64 or arm64")
	}
	if err = prepareCreateAttachments(&prepared.body, &options); err != nil {
		return prepared, err
	}
	if err = prepareLinuxResources(&prepared.body, options.Resources); err != nil {
		return prepared, err
	}
	prepared.path, prepared.class = "/sandboxes", SandboxClassLinux
	prepared.body.Image = createTrim(image)
	prepared.body.CPUArch, prepared.body.CPUType = options.CPUArch, options.CPUType
	prepared.body.User, prepared.body.Spot = options.User, clonePointer(options.Spot)
	prepared.body.Persistent = clonePointer(options.Persistent)
	prepared.body.KVM = clonePointer(options.KVM)
	if prepared.body.Desktop, err = desktopBody(options.Desktop); err != nil {
		return prepared, err
	}
	return prepared, nil
}

// CreateFromSnapshot restores a Linux sandbox from a snapshot name or ID.
// Snapshot cannot be blank or invalid UTF-8. Wait and uncertain-request errors behave as on Create;
// resource sizing is carried by the snapshot. Queueing, CreateTimeout and
// *QueueTimeoutError behave as on Create.
// Terminal states and a missing sandbox return *SandboxTerminalStateError and
// the accepted handle, as on Create. Other read failures and a spent wait budget
// return the handle with a nil error. Caller cancellation and deadline expiry remain errors.
// Capacity refusals retry as on Create, with the same body and key;
// refused attempts and retry pauses reduce readiness. NoWait disables retries.
func (c *Client) CreateFromSnapshot(
	ctx context.Context, snapshot string, opts *CreateFromSnapshotOptions,
) (*Sandbox, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if createTrim(snapshot) == "" {
		return nil, badRequest("snapshot must be a non-empty string")
	}
	if !utf8.ValidString(snapshot) {
		return nil, badRequest("snapshot must be valid UTF-8")
	}
	options := CreateFromSnapshotOptions{}
	if opts != nil {
		options = *opts
	}
	prepared, err := prepareCreateCommon(options)
	if err != nil {
		return nil, err
	}
	if err = lifecyclePolicyClassSupport(options.LifecyclePolicy, SandboxInfo{Class: SandboxClassLinux}); err != nil {
		return nil, err
	}
	prepared.path, prepared.class = "/sandboxes/from-snapshot", SandboxClassLinux
	prepared.body.Snapshot = createTrim(snapshot)
	return c.submitCreate(ctx, prepared)
}
