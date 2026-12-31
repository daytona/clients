# Daytona Go SDK

The official Go SDK for Daytona, enabling programmatic interaction with Daytona Sandboxes

## Quick Start

```go
package main

import (
    "context"
    "log"
    "time"

    "github.com/daytona/clients/sdk-go/pkg/daytona"
    "github.com/daytona/clients/sdk-go/pkg/types"
)

func main() {
    // Create a new Daytona client (uses DAYTONA_API_KEY from environment)
    client, err := daytona.NewClient()
    if err != nil {
        log.Fatal(err)
    }

    ctx := context.Background()

    // Create a sandbox
    params := &types.ImageParams{
        SandboxBaseParams: types.SandboxBaseParams{
            Language: types.CodeLanguagePython,
            EnvVars: map[string]string{
                "NODE_ENV": "development",
            },
        },
    }

    buildLogs := make(chan string, 100)
    go func() {
  for logLine := range logChan {
   fmt.Printf("[BUILD] %s\n", logLine)
  }
 }()
  
    // Default WaitForStart is true, but can be overriden for more async behavior
    sandbox, buildLogs, err := client.Create(ctx, params,
  daytona.WithTimeout(90*time.Second),
 )
 if err != nil {
  log.Fatal(err)
 }

    log.Printf("✓ Created sandbox: %s (ID: %s)\n", sandbox.Name, sandbox.ID)

    // Execute a command
    result, err := sandbox.Process.ExecuteCommand(ctx, "echo 'Hello, World!'")
    if err != nil {
        log.Fatal(err)
    }

    log.Printf("Output: %s\n", result.Result)

    // Clean up. Delete returns once the deletion request is accepted;
    // DeleteAndWait returns once the sandbox is destroyed.
    if err := sandbox.DeleteAndWait(ctx, 60*time.Second); err != nil {
        log.Printf("Failed to delete: %v", err)
    }
}
```

## Configuration

The SDK can be configured using environment variables or a configuration object.

### Environment Variables

Set the following environment variables:

```bash
export DAYTONA_API_KEY=your-api-key
```

Then create the client:

```go
client, err := daytona.NewClient()
```

### Configuration Object

```go
config := &types.DaytonaConfig{
    APIKey: "your-api-key",
}

client, err := daytona.NewClientWithConfig(config)
```

### Create a sandbox or snapshot in a specific region

Set `Target` on the sandbox create params, or `RegionID` on `types.CreateSnapshotParams`, to choose the
[region](https://www.daytona.io/docs/en/regions/) for that call. The region is resolved per call: the per-call
value, then `DaytonaConfig.Target` (or `DAYTONA_TARGET`), then the organization's default region.

```go
sandbox, err := client.Create(ctx, types.SnapshotParams{
    SandboxBaseParams: types.SandboxBaseParams{Target: "eu"},
})
if err != nil {
    return err
}
fmt.Println("sandbox target:", sandbox.Target)

region := "eu"
snapshot, logs, err := client.Snapshot.Create(ctx, &types.CreateSnapshotParams{
    Name:     "my-snapshot",
    Image:    "python:3.12",
    RegionID: &region,
})
if err != nil {
    return err
}
for line := range logs {
    fmt.Println(line)
}
fmt.Println("snapshot:", snapshot.Name)
```

## Usage Examples

All of the usage examples are maintained in the `/examples` folder. Please check it out for latest patterns of SDK usage.

## Examples

The `examples/` directory contains comprehensive examples demonstrating various SDK features:

- **sandbox** - Basic sandbox creation and lifecycle management
- **filesystem** - File system operations (upload, download, list)
- **git_operations** - Git operations (clone, status, branches)
- **fromimage** - Creating sandboxes from custom images
- **code_interpreter** - Python code execution with WebSocket streaming
- **lsp_usage** - Language Server Protocol integration
- **pty_interactive** - Interactive PTY sessions
- **snapshots/simple** - Basic snapshot operations
- **snapshots/withlogstreaming** - Snapshot creation with real-time build log streaming
- **volumes** - Volume management

To run an example:

```bash
export DAYTONA_API_KEY=your-api-key
go run examples/sandbox/main.go
go run examples/code_interpreter/main.go
go run examples/fromimage/main.go
go run examples/snapshots/withlogstreaming/snapshot_with_logs.go
```

## Best Practices

### Resource Cleanup

Always clean up sandboxes when done:

```go
sandbox, err := client.Create(ctx, params)
if err != nil {
    log.Fatal(err)
}
defer func() {
    if err := sandbox.Delete(ctx); err != nil {
        log.Printf("Failed to delete sandbox: %v", err)
    }
}()

// Use the sandbox...
```

### Error Handling

Always check errors and handle them appropriately:

```go
result, err := sandbox.Process.ExecuteCommand(ctx, "some-command")
if err != nil {
    log.Printf("Command failed: %v", err)
    return
}

if result.ExitCode != 0 {
    log.Printf("Command exited with code %d: %s", result.ExitCode, result.Result)
    return
}

log.Printf("Success: %s\n", result.Result)
```

### Context Usage

Use contexts appropriately for timeouts and cancellation:

```go
// Create a context with timeout for long-running operations
ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
defer cancel()

// Use the context for all operations
sandbox, err := client.Create(ctx, params)
if err != nil {
    log.Fatal(err)
}

result, err := sandbox.Process.ExecuteCommand(ctx, "long-running-command")
```

## API Reference

### Client Methods and Properties

**Properties:**

- `Volume *VolumeService` - Access volume management operations
- `Snapshot *SnapshotService` - Access snapshot management operations

**Methods:**

- `NewClient() (*Client, error)` - Create a new Daytona client with default configuration
- `NewClientWithConfig(config *types.DaytonaConfig) (*Client, error)` - Create a new Daytona client with custom configuration
- `Create(ctx, params, options...) (*Sandbox, <-chan string, error)` - Create a sandbox and returns a channel for streaming build logs
  - Options: `WithTimeout(time.Duration)`
- `Get(ctx, sandboxIDOrName) (*Sandbox, error)` - Get a sandbox by ID or name
- `List(ctx, query) *SandboxIterator` - Returns an iterator over Sandboxes matching the given query. Pages are fetched on demand. Defer `iter.Close()` to release resources.

### Sandbox Properties and Methods

**Properties:**

- `FileSystem *FileSystemService` - Access file system operations
- `Git *GitService` - Access Git operations
- `Process *ProcessService` - Access process execution
- `CodeInterpreter *CodeInterpreterService` - Access code interpreter
- `ComputerUse *ComputerUseService` - Access desktop automation
- `Name string` - Sandbox name
- `State apiclient.SandboxState` - Current state
- `ID string` - Sandbox ID
- `ToolboxClient *toolbox.APIClient` - Toolbox API client

**Methods:**

- `RefreshData(ctx) error` - Refresh sandbox data from API
- `GetUserHomeDir(ctx) (string, error)` - Get user home directory path
- `GetWorkingDir(ctx) (string, error)` - Get working directory path
- `SetLabels(ctx, labels) error` - Set custom labels
- `GetPreviewLink(ctx, port) (string, error)` - Get port preview URL
- `Start(ctx) error` - Start this sandbox (60s default timeout)
- `StartWithTimeout(ctx, timeout time.Duration) error` - Start with custom timeout
- `Stop(ctx) error` - Stop this sandbox (60s default timeout)
- `StopWithTimeout(ctx, timeout time.Duration) error` - Stop with custom timeout
- `Delete(ctx) error` - Request deletion of this sandbox and return without waiting for it to be destroyed (60s default timeout for the request)
- `DeleteAndWait(ctx, timeout time.Duration) error` - Delete this sandbox and wait until it is destroyed (0 means no timeout)
- `DeleteWithTimeout(ctx, timeout time.Duration) error` - Request deletion with a custom timeout for the request, without waiting for the sandbox to be destroyed
- `Archive(ctx) error` - Archive the sandbox to object storage
- `WaitForStart(ctx, timeoutSec int) error` - Wait for sandbox to start
- `WaitForStop(ctx, timeoutSec int) error` - Wait for sandbox to stop

### Snapshot Service Methods

- `List(ctx, page, limit) (*PaginatedSnapshots, error)` - List snapshots with pagination
- `Get(ctx, nameOrID) (*Snapshot, error)` - Get a snapshot by name or ID
- `Create(ctx, params, timeout) (*Snapshot, <-chan string, error)` - Create a snapshot from an image with real-time build log streaming
  - Returns the snapshot object, a channel for streaming build logs, and an error
  - The log channel will be closed when the build is complete
- `Delete(ctx, snapshot) error` - Delete a snapshot

### Volume Service Methods

- `List(ctx) ([]*Volume, error)` - List all volumes
- `Get(ctx, name) (*Volume, error)` - Get a volume by name
- `Create(ctx, name) (*Volume, error)` - Create a new volume
- `Delete(ctx, volume) error` - Delete a volume

## List method return shapes

Each `List` method returns a different shape depending on the resource. The table below shows the exact return type and how to access the elements.

| Method | Return type | Shape | Access elements |
| --- | --- | --- | --- |
| `client.Snapshot.List(ctx, page, limit)` | `(*types.PaginatedSnapshots, error)` | Paginated wrapper | `result.Items` |
| `client.Secret.List(ctx, query)` | `(*types.ListSecretsResponse, error)` | Cursor-paginated wrapper | `page.Items` |
| `client.Volume.List(ctx)` | `([]*types.Volume, error)` | Bare slice | iterate directly |
| `client.List(ctx, query)` | `*SandboxIterator` | Lazy pull iterator | `iter.Next()` / `iter.Value()` |
| `client.ListSeq(ctx, query)` | `iter.Seq2[*Sandbox, error]` | Go 1.23 range-over-func | `for s, err := range client.ListSeq(...)` |

`types.PaginatedSnapshots` and `types.ListSecretsResponse` are **wrapper structs**, not slices. Ranging over them directly does not compile. Always use the `.Items` field:

```go
// snapshots — page-number pagination
page, limit := 1, 20
result, err := client.Snapshot.List(ctx, &page, &limit)
if err != nil {
    log.Fatal(err)
}
// result.Items      → []*types.Snapshot
// result.Total      → int (total across all pages)
// result.Page       → int (current page, 1-indexed)
// result.TotalPages → int
for _, snap := range result.Items {
    fmt.Println(snap.Name)
}

// secrets — cursor pagination
query := &types.ListSecretsQuery{}
for {
    page, err := client.Secret.List(ctx, query)
    if err != nil {
        log.Fatal(err)
    }
    // page.Items      → []*types.Secret
    // page.Total      → int
    // page.NextCursor → *string (nil = no more pages)
    for _, secret := range page.Items {
        fmt.Println(secret.Name)
    }
    if page.NextCursor == nil {
        break
    }
    query.Cursor = page.NextCursor
}

// volumes — bare slice, iterate directly
volumes, err := client.Volume.List(ctx)
if err != nil {
    log.Fatal(err)
}
for _, vol := range volumes {
    fmt.Println(vol.Name)
}

// sandboxes — pull iterator (all Go versions)
iter := client.List(ctx, nil)
defer iter.Close()
for iter.Next() {
    fmt.Println(iter.Value().ID)
}
if err := iter.Err(); err != nil {
    log.Fatal(err)
}

// sandboxes — range-over-func (Go 1.23+)
for sandbox, err := range client.ListSeq(ctx, nil) {
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(sandbox.ID)
}
```

## Multi-node GPU sandboxes

For an enabled organization and region, a request for 16 GPUs spans two 8-GPU
nodes. Scalar CPU, memory and disk values apply to every node. Use
`types.MultiNodeImageParams` to set a different value per rank.

```go
sandbox, err := client.Create(ctx, types.MultiNodeImageParams{
    ImageParams: types.ImageParams{
        Image: "ubuntu:24.04",
        Resources: &types.Resources{
            GPU: 16, GpuType: []types.GpuType{types.GpuTypeH100}, Memory: 192,
        },
    },
    CPUPerNode: []int32{16, 32},
})
if err != nil {
    return err
}
nodes, err := sandbox.Nodes(ctx)
if err != nil {
    return err
}
results, err := nodes.ExecuteCommand(ctx, "hostname")
// If some ranks fail, results still contains successful ranks and err is a *daytona.NodeErrors.
for rank, result := range results {
    fmt.Println(rank, result.Result)
}
return err
```

`sandbox.Nodes(ctx)` fetches the current membership in one request. Use
`nodes.Get(rank)` for a member's process, files, preview URL or SSH access.
`nodes.UploadFile` streams a file to all ranks. All-node command output is
buffered. Per-node sessions support live logs.

`nodes.Add`, `nodes.Release`, and `nodes.Replace` use the topology generation
in this snapshot. Fetch nodes again after a change or a generation conflict.
Membership calls wait up to ten minutes by default. An optional duration of zero
uses the caller's context. If polling fails after the server accepts a change,
use the returned operation ID with `nodes.Operation(ctx, id)` to check its status.

## License

Apache-2.0

For issues and questions:

- **GitHub Issues**: https://github.com/daytona/clients/issues
- **Documentation**: https://www.daytona.io/docs
