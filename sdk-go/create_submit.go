// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (c *Client) submitCreate(ctx context.Context, prepared preparedCreate) (*Sandbox, error) {
	prepared.body.Key = createIdempotencyKey(prepared.body.Name, prepared.body.Key)
	headers := make(http.Header)
	if prepared.body.Region != "" {
		headers.Set("X-Daytona-Region", prepared.body.Region)
	}
	if prepared.body.Deprecated != "" {
		headers.Set("X-Daytona-Deprecated", prepared.body.Deprecated)
	}
	var raw JSONValue
	// A late retry may overrun the budget by one short server hold; keeping
	// the same body and key across retries preserves the create's identity.
	retryTime, err := c.retrySandboxCapacity(ctx, apiRequest{
		Method: http.MethodPost, Path: prepared.path, Body: prepared.body, Result: &raw,
		Headers: headers, IdempotencyKey: prepared.body.Key,
		Timeout: createHoldTimeout(c.config.timeout, prepared.wait),
	}, prepared.wait, func() {})
	if err != nil {
		return nil, uncertainCreateError(ctx, err, prepared.body.Key)
	}
	sandbox, capSeconds, err := c.parseCreated(raw, prepared)
	if err != nil {
		return nil, err
	}
	if err = acceptedWaitError(ctx, nil); err != nil {
		return sandbox, err
	}
	info := sandbox.Info()
	switch info.State {
	case SandboxStateError, SandboxStateDestroying, SandboxStateDestroyed:
		return sandbox, (&sandboxWait{sandbox: sandbox, operation: "create"}).terminalError(stateObservation{
			State: info.State, RawState: info.RawState, Reason: info.Error,
		})
	case SandboxStateUnknown, SandboxStateQueued, SandboxStateCreating, SandboxStateStarting,
		SandboxStateStarted, SandboxStatePausing, SandboxStatePaused, SandboxStateStopping, SandboxStateStopped:
		// Non-terminal observations retain the requested wait behavior.
	}
	if prepared.wait == NoWait || sandbox.State() == SandboxStateStarted {
		return sandbox, nil
	}
	budget := prepared.wait
	if budget != WaitForever {
		budget -= retryTime
		// Compare before conversion: a valid, very large cap must not overflow Duration.
		if budget <= 0 || capSeconds >= budget.Seconds() {
			return sandbox, nil
		}
		budget -= time.Duration(capSeconds * float64(time.Second))
	}
	wait, err := sandbox.newWait("create", []SandboxState{SandboxStateStarted})
	if err == nil {
		wait.readAfterMacOSTarget = true
		wait.deadline, wait.contextDeadline = waitDeadline(ctx, budget)
		err = wait.run(ctx)
	}
	return sandbox, sandbox.acceptedCreateWaitError(ctx, info.Error, err)
}

func (s *Sandbox) acceptedCreateWaitError(ctx context.Context, responseReason string, err error) error {
	if stopped := acceptedWaitError(ctx, nil); stopped != nil {
		return stopped
	}
	wait := sandboxWait{sandbox: s, operation: "create"}
	var terminal *SandboxTerminalStateError
	switch {
	case errors.As(err, &terminal):
		return err
	case errors.Is(err, ErrNotFound):
		reason := s.Info().Error
		if reason == "" {
			reason = responseReason
		}
		return wait.terminalError(stateObservation{State: SandboxStateDestroyed, Reason: reason})
	default:
		return acceptedWaitError(ctx, err)
	}
}

func createHoldTimeout(requestTimeout, wait time.Duration) time.Duration {
	if wait == NoWait || boundedTimeout(requestTimeout) == 0 {
		return 0
	}
	if wait == WaitForever {
		return NoTimeout
	}
	hold := time.Duration(wireSeconds(wait)) * time.Second
	return max(requestTimeout, hold+5*time.Second)
}

func uncertainCreateError(ctx context.Context, err error, key string) error {
	var detail *Error
	if errors.As(err, &detail) && detail.StatusCode != 0 && detail.Source != SourceSDK {
		// A server refusal that survived the submission's cancellation check
		// is definitive, not an uncertain transport outcome.
		return err
	}
	if ctx.Err() != nil {
		err = transportError(ctx, ctx.Err())
	}
	if !errors.As(err, &detail) {
		return err
	}
	switch {
	case errors.Is(err, ErrClientTimeout):
		return &SandboxCreateRequestTimeoutError{SDKError: detail, IdempotencyKey: key}
	case errors.Is(err, context.Canceled), errors.Is(err, ErrClientClosed):
		failure := *detail
		failure.category = ErrConnection
		return &SandboxCreateConnectionError{SDKError: &failure, IdempotencyKey: key}
	case errors.Is(err, ErrConnection):
		return &SandboxCreateConnectionError{SDKError: detail, IdempotencyKey: key}
	default:
		return err
	}
}

func acceptedWaitError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return transportError(ctx, ctx.Err())
	}
	// A wait's own timer can observe the caller's deadline before the
	// context timer fires. Do not swallow that deadline as an SDK wait error.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return transportError(ctx, context.DeadlineExceeded)
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrRequestCancelled) {
		return err
	}
	var detail *Error
	if errors.As(err, &detail) {
		return nil
	}
	return err
}

func (c *Client) parseCreated(raw JSONValue, prepared preparedCreate) (*Sandbox, float64, error) {
	object, err := parseObject(raw, "sandbox create")
	if err != nil {
		return nil, 0, err
	}
	id, err := field[string](object, "id", true)
	if err != nil {
		return nil, 0, err
	}
	if pathErr := checkResponseID(id); pathErr != nil {
		return nil, 0, badRequest("sandbox create response is missing the sandbox id")
	}
	status := createResponseText(object, "status")
	init := sandboxInit{
		Info: SandboxInfo{
			ID: id, Name: createResponseText(object, "name"),
			State: sandboxState(status), RawState: status,
			Error: createResponseText(object, "error"),
			Class: prepared.class, RawClass: string(prepared.class), Region: prepared.body.Region,
			ReservationID: createResponseText(object, "reservation_id"),
			Persistent:    clonePointer(prepared.body.Persistent),
			// The create response has no kvm: the handle holds the requested value.
			KVM: clonePointer(prepared.body.KVM),
			// The lifecycle policy as the create set it. A malformed one is
			// absent, never an error: the sandbox exists.
			LifecyclePolicy: createResponseLifecycle(object),
		},
		ToolboxURL: createResponseToolboxURL(object, id), FromCreate: true,
	}
	if persistent, parseErr := field[bool](object, "persistent", true); parseErr == nil {
		init.Info.Persistent = &persistent
	} else if prepared.ephemeral {
		ephemeral := false
		init.Info.Persistent = &ephemeral
	}
	// The region the sandbox reports, as a read returns it; a response without
	// one keeps the requested region, else the id's tag. Requests still follow
	// the id, and event sockets the id's region tag; only an id without a tag
	// keys its event socket on this value.
	if reported := createResponseText(object, "region_id"); reported != "" {
		init.Info.Region = reported
	}
	if init.Info.Region == "" {
		init.Info.Region = regionOf(id)
	}
	if strings.HasPrefix(prepared.body.Image, "img_") {
		init.Info.Image = &ImageRef{ID: prepared.body.Image}
	}
	if strings.HasPrefix(prepared.body.Snapshot, "snap_") {
		init.Info.Snapshot = &SnapshotRef{ID: prepared.body.Snapshot}
	}
	if image, parseErr := parseObject(object["image"], "image"); parseErr == nil {
		if imageID := createResponseText(image, "id"); imageID != "" {
			init.Info.Image = &ImageRef{ID: imageID, Name: createResponseText(image, "name")}
		}
	}
	if deadline, parseErr := parseTimestamp(createResponseText(object, "create_timeout_at")); parseErr == nil {
		init.Info.CreateTimeoutAt = deadline
	}
	setCreateCredential(&init, object)
	waitCap, capErr := field[float64](object, "wait_cap_seconds", false)
	if capErr != nil || waitCap < 0 {
		waitCap = 0
	}
	sandbox, err := c.newSandbox(init)
	return sandbox, waitCap, err
}

func setCreateCredential(init *sandboxInit, object jsonObject) {
	token := createResponseText(object, "access_token")
	if headerText(token, "access_token") == nil {
		init.AccessToken = token
	}
	expiry := createResponseText(object, "access_token_expires_at")
	if parsed, err := parseTimestamp(expiry); err == nil {
		init.AccessTokenExpiresAt = parsed
	}
}

func createResponseLifecycle(object jsonObject) *LifecyclePolicy {
	policy, err := parseLifecycle(object["lifecycle_policy"])
	if err != nil {
		return nil
	}
	return policy
}

func createResponseText(object jsonObject, name string) string {
	// Once accepted, absent or mistyped optional response fields remain unknown.
	value, err := field[string](object, name, false)
	if err != nil {
		return ""
	}
	return value
}

func createResponseToolboxURL(object jsonObject, id string) string {
	value := createResponseText(object, "toolbox_proxy_url")
	if _, err := scopedToolboxURL(value, id, ""); err != nil {
		// The sandbox already exists. An unusable optional destination must
		// not lose its handle; a later detail read can supply a usable URL.
		return ""
	}
	return value
}
