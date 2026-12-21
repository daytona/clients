// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SandboxSummary is intentionally credential-free, unlike the API's create response.
type SandboxSummary struct {
	ID                 string              `json:"id"`
	Name               string              `json:"name"`
	Class              string              `json:"class,omitempty"`
	Status             string              `json:"status"`
	Region             string              `json:"region"`
	Image              *gen.ImageReference `json:"image,omitempty"`
	CPU                float64             `json:"cpu,omitempty"`
	MemoryMiB          int32               `json:"memory_mib,omitempty"`
	DiskMiB            int32               `json:"disk_mib,omitempty"`
	GPUCount           *int32              `json:"gpu_count,omitempty"`
	GPUType            string              `json:"gpu_type,omitempty"`
	IdleTimeoutSeconds *int32              `json:"idle_timeout_seconds,omitempty"`
	LifetimeSeconds    *int32              `json:"lifetime_seconds,omitempty"`
	Labels             map[string]string   `json:"labels,omitempty"`
	CreatedAt          *time.Time          `json:"created_at,omitempty"`
	LastActivityAt     *time.Time          `json:"last_activity_at,omitempty"`
	Note               string              `json:"note,omitempty"`
}

func summary(detail gen.Sandbox) SandboxSummary {
	out := SandboxSummary{ID: detail.Id, Name: detail.Name, Class: string(detail.Class),
		Status: detail.Status, Region: detail.RegionId, Image: detail.Image,
		CPU: detail.Cpu, MemoryMiB: detail.MemoryMib, DiskMiB: detail.DiskMib, GPUCount: detail.GpuCount,
		CreatedAt: detail.CreatedAt, LastActivityAt: detail.LastActivityAt}
	if detail.GpuType != nil {
		// Any string the API reports, a type not listed in the contract included.
		out.GPUType, _ = detail.GpuType.AsSandboxGpuType1()
	}
	if detail.Labels != nil {
		out.Labels = *detail.Labels
	}
	if detail.LifecyclePolicy != nil {
		out.IdleTimeoutSeconds = detail.LifecyclePolicy.IdleExpirySeconds
		out.LifetimeSeconds = detail.LifecyclePolicy.TimeoutSeconds
	}
	return out
}

type sandboxInput struct {
	Sandbox string `json:"sandbox,omitempty" jsonschema:"Sandbox ID."`
}
type deleteOutput struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

func registerSandboxes(s *mcp.Server, r *Runtime) error {
	create := definition("sandbox_create", "Create Linux sandbox. Registry imports are stored/billed until 7 idle days. Timeouts delete the sandbox.")
	// Destructive because timeouts delete the sandbox with its contents;
	// open-world because an image reference can import from any registry.
	create.Annotations = annotations(false, true, false, true)
	if err := add(s, create, r.create, false); err != nil {
		return err
	}
	list := definition("sandbox_list", "Find sandboxes. May lag changes by seconds; without search, filtered pages can be short with next_cursor.")
	list.Annotations = annotations(true, false, true, false)
	if err := add(s, list, r.list, false); err != nil {
		return err
	}
	del := definition("sandbox_delete", "Delete sandbox and contents asynchronously; not_found may mean deleted or wrong ID.")
	del.Annotations = annotations(false, true, true, false)
	return add(s, del, r.delete, false)
}

func (r *Runtime) delete(ctx context.Context, _ *mcp.CallToolRequest, in sandboxInput) (*mcp.CallToolResult, deleteOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if in.Sandbox == "" {
		return failure[deleteOutput](invalid("sandbox is required"))
	}
	resolved, err := r.Resolve(ctx, in.Sandbox)
	if err == nil {
		err = resolved.Client.Do(ctx, http.MethodDelete, sandboxPath(in.Sandbox), nil, nil, nil)
	}
	out := deleteOutput{ID: in.Sandbox, Status: "deleting"}
	switch {
	case apiStatus(err, 404):
		// Not this caller's to delete: the shared caches stay, for callers
		// who can see it.
		out.Status = "not_found"
		out.Note = "sandbox " + in.Sandbox + " was not found in this project; it may already be deleted, or the ID may be wrong"
	case err != nil:
		return failure[deleteOutput](err)
	default:
		r.forgetSandbox(in.Sandbox, resolved.Detail.Id)
	}
	return boundedJSON(out)
}

// decodeItem uses only the generated API fields that SandboxSummary exposes.
func decodeItem(item gen.SandboxListItem) (SandboxSummary, error) {
	data, err := json.Marshal(item)
	if err != nil {
		return SandboxSummary{}, err
	}
	var detail gen.Sandbox
	if err := json.Unmarshal(data, &detail); err != nil {
		return SandboxSummary{}, err
	}
	return summary(detail), nil
}
