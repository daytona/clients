// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type createInput struct {
	Image              *string            `json:"image,omitempty" jsonschema:"Project image name/ID; / or : imports registry. Default: platform image."`
	Snapshot           *string            `json:"snapshot,omitempty" jsonschema:"Restore; excludes image, sizing, env, secrets."`
	Name               *string            `json:"name,omitempty" jsonschema:"Name; default generated."`
	CPU                *float64           `json:"cpu,omitempty" jsonschema:"Reserved cores (2 vCPUs each)."`
	MemoryMiB          *int32             `json:"memory_mib,omitempty" jsonschema:"Reserved MiB."`
	DiskMiB            *int32             `json:"disk_mib,omitempty" jsonschema:"Disk MiB."`
	Env                *map[string]string `json:"env,omitempty" jsonschema:"Model-visible env; use secrets for credentials."`
	Secrets            *[]string          `json:"secrets,omitempty" jsonschema:"Secret names; any-host scope requires API writes."`
	Labels             map[string]string  `json:"labels,omitempty" jsonschema:"created_by defaults to daytona-mcp."`
	IdleTimeoutSeconds *int64             `json:"idle_timeout_seconds,omitempty" jsonschema:"Delete after idle seconds; default 1800, 0 uses project defaults."`
	LifetimeSeconds    *int64             `json:"lifetime_seconds,omitempty" jsonschema:"Delete after start; default min(14400, org cap), 0 uses project defaults."`
	Region             *string            `json:"region,omitempty" jsonschema:"Region ID; default project/snapshot region."`
}

func (r *Runtime) create(ctx context.Context, _ *mcp.CallToolRequest, in createInput) (*mcp.CallToolResult, SandboxSummary, error) {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	if in.Snapshot != nil && (in.Image != nil || in.CPU != nil || in.MemoryMiB != nil || in.DiskMiB != nil || in.Env != nil || in.Secrets != nil) {
		return failure[SandboxSummary](invalid("snapshot excludes image, cpu, memory_mib, disk_mib, env and secrets"))
	}
	if len(in.Labels) > 99 {
		return failure[SandboxSummary](invalid("labels may contain at most 99 entries"))
	}
	policy, err := r.createPolicy(ctx, in)
	if err != nil {
		return failure[SandboxSummary](err)
	}
	c, err := r.Credentials.API(ctx)
	if err != nil {
		return failure[SandboxSummary](err)
	}
	if !r.APIWrites && in.Secrets != nil {
		if err := checkSecrets(ctx, c, *in.Secrets); err != nil {
			return failure[SandboxSummary](err)
		}
	}
	labels := make(map[string]string, len(in.Labels)+1)
	for k, v := range in.Labels {
		labels[k] = v
	}
	if _, exists := labels["created_by"]; !exists {
		labels["created_by"] = "daytona-mcp"
	}
	registryImage := in.Image != nil && strings.ContainsAny(*in.Image, "/:")
	if registryImage {
		image, err := r.importImage(ctx, c, in)
		if err != nil {
			return failure[SandboxSummary](err)
		}
		in.Image = &image.Id
		if strings.TrimSpace(image.RegionId) != "" {
			in.Region = &image.RegionId
		}
	}
	wait := int64(30)
	if deadline, ok := ctx.Deadline(); ok {
		wait = max(0, min(wait, int64(time.Until(deadline.Add(-5*time.Second))/time.Second)))
	}
	var body gen.CreateSandboxRequest
	body.Image, body.Name, body.Cpu = in.Image, in.Name, in.CPU
	body.MemoryMib, body.DiskMib, body.Env, body.RegionId = in.MemoryMiB, in.DiskMiB, in.Env, in.Region
	body.Labels, body.LifecyclePolicy, body.WaitSeconds = &labels, policy, &wait
	if in.Secrets != nil {
		secrets := make([]gen.SandboxSecretAttachment, 0, len(*in.Secrets))
		for _, name := range *in.Secrets {
			var secret gen.SandboxSecretAttachment
			if err := secret.FromSandboxSecretAttachment0(name); err != nil {
				return failure[SandboxSummary](err)
			}
			secrets = append(secrets, secret)
		}
		body.Secrets = &secrets
	}
	var created gen.SandboxCreateOperation
	// A region group refuses creates without a key. Each tool call gets its
	// own key, and so does the lifetime-fallback resend below, since a key
	// binds to one request body. Unlike a named `daytona sandbox create`, the
	// key is never derived from the name, so a later call never hands back an
	// earlier sandbox.
	headers := http.Header{"Idempotency-Key": {uuid.NewString()}}
	// sent: the last request's headers reached the connection, so the API may
	// have acted on it.
	var sent atomic.Bool
	send := func(ctx context.Context) error {
		sent.Store(false)
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
		if in.Snapshot != nil {
			restore := gen.CreateSandboxFromSnapshotRequest{Snapshot: *in.Snapshot, Name: in.Name,
				Labels: &labels, LifecyclePolicy: policy, RegionId: in.Region, WaitSeconds: &wait}
			return c.DoWithHeaders(ctx, http.MethodPost, "/sandboxes/from-snapshot", nil, headers, restore, &created)
		}
		return c.DoWithHeaders(ctx, http.MethodPost, "/sandboxes", nil, headers, body, &created)
	}
	err = send(ctx)
	policyNote := ""
	var ae *api.APIError
	if in.LifetimeSeconds == nil && errors.As(err, &ae) && ae.Status == 400 && strings.Contains(ae.Message, "timeout_seconds") {
		policy.TimeoutSeconds, policy.OnTimeout = nil, nil
		// A key belongs to one request body; the refused one created nothing.
		headers.Set("Idempotency-Key", uuid.NewString())
		err = send(ctx)
		policyNote = "The organization refused the default lifetime; project lifetime defaults apply."
	}
	checkCtx := ctx
	if err != nil && in.Snapshot != nil && !r.APIWrites && sent.Load() && outcomeUnread(err) && !apiStatus(err, http.StatusServiceUnavailable) {
		// The restore may have taken effect, and its secrets still need the
		// check. Sending it again with the same key returns that sandbox.
		// Any failure of the repeat, a refusal included, may come before the
		// key is looked up, so it does not show that nothing was restored.
		if replayErr := r.replayRestore(ctx, send, wait); replayErr != nil {
			return failure[SandboxSummary](&ToolError{Code: "SECRET_CLEANUP_FAILED", Message: fmt.Sprintf(
				"a sandbox may have been restored from snapshot %s with secrets that could not be checked; call sandbox_list and delete it now. Restore: %v. Repeat: %v",
				*in.Snapshot, err, replayErr)})
		}
		err = nil
		// The repeat may have used up the call's time; the check of the
		// sandbox it returned gets a full budget of its own.
		var cancelCheck context.CancelFunc
		checkCtx, cancelCheck = atLeast(ctx, createTimeout)
		defer cancelCheck()
	}
	if err != nil {
		if in.Image != nil && !registryImage && errors.As(err, &ae) && ae.Code == "IMAGE_NOT_FOUND" {
			copy := *ae
			copy.Message += "; for a registry image, give its tag, such as python:3.12"
			return failure[SandboxSummary](&copy)
		}
		result, zero, _ := failure[SandboxSummary](err)
		if outcomeUnread(err) {
			note(result, "The sandbox may have been created; call sandbox_list before creating another.")
		}
		return result, zero, nil
	}
	if created.Id == "" {
		if in.Snapshot != nil && !r.APIWrites {
			// Without an id the restored secrets cannot be checked.
			return failure[SandboxSummary](&ToolError{Code: "SECRET_CLEANUP_FAILED", Message: fmt.Sprintf(
				"a sandbox may have been restored from snapshot %s with secrets that could not be checked: the response omitted its id; call sandbox_list and delete it now",
				*in.Snapshot)})
		}
		result, zero, _ := failure[SandboxSummary](invalid("create response omitted sandbox id"))
		note(result, "The sandbox may have been created; call sandbox_list before creating another.")
		return result, zero, nil
	}
	if in.Snapshot != nil && !r.APIWrites {
		if err := r.checkRestore(checkCtx, c, created.Id); err != nil {
			return failure[SandboxSummary](err)
		}
	}
	detail, waitErr := r.waitCreated(ctx, c, created)
	out := summary(detail)
	out.Note = policyNote
	if waitErr != nil {
		out.Note = strings.TrimSpace(out.Note + " Sandbox " + created.Id + " was created; " + waitErr.Error())
	}
	result, bounded, err := boundedJSON(out)
	if result != nil && result.IsError {
		message := "sandbox " + created.Id + " was created; its details exceed the response budget. Use daytona_api_read with narrower fields before creating another sandbox."
		if r.NoAPI {
			message = "sandbox " + created.Id + " was created; its details exceed the response budget. Use it by its ID instead of creating another sandbox."
		}
		return failure[SandboxSummary](&ToolError{Code: "RESULT_TOO_LARGE", Message: message})
	}
	return result, bounded, err
}

// createTimeout bounds one sandbox_create call.
const createTimeout = 45 * time.Second

// replayRestore sends a restore again after its first answer was lost,
// ignoring the call's cancellation. The server may hold the repeat as long as
// the first request, so it may run past the call's deadline: until the later
// of that deadline and the hold plus restoreCleanupTimeout from now. An
// answer lost again gets one more repeat within the same bound.
func (*Runtime) replayRestore(ctx context.Context, send func(context.Context) error, wait int64) error {
	replayCtx, cancel := atLeast(ctx, time.Duration(wait)*time.Second+restoreCleanupTimeout)
	defer cancel()
	err := send(replayCtx)
	if err != nil && outcomeUnread(err) && replayCtx.Err() == nil {
		err = send(replayCtx)
	}
	return err
}

// outcomeUnread reports whether a create's error leaves its outcome unknown:
// only a refusal is known not to have created anything, and a 408 may come
// after the request was accepted.
func outcomeUnread(err error) bool {
	var ae *api.APIError
	return !errors.As(err, &ae) || ae.Status < 400 || ae.Status >= 500 || ae.Status == http.StatusRequestTimeout
}

func (r *Runtime) createPolicy(ctx context.Context, in createInput) (*gen.UpdateSandboxLifecyclePolicyRequest, error) {
	idle, lifetime := int64(1800), int64(14400)
	if maximum, err := r.LifetimeMaximum(ctx); err == nil && maximum > 0 {
		lifetime = min(lifetime, maximum)
	}
	if in.IdleTimeoutSeconds != nil {
		idle = *in.IdleTimeoutSeconds
	}
	if in.LifetimeSeconds != nil {
		lifetime = *in.LifetimeSeconds
	}
	if idle < 0 || lifetime < 0 {
		return nil, invalid("idle_timeout_seconds and lifetime_seconds must be nonnegative")
	}
	policy := &gen.UpdateSandboxLifecyclePolicyRequest{}
	action := gen.LifecycleAction("delete")
	if idle > 0 {
		policy.IdleExpirySeconds, policy.OnIdleTimeout = &idle, &action
	}
	if lifetime > 0 {
		policy.TimeoutSeconds, policy.OnTimeout = &lifetime, &action
	}
	return policy, nil
}
