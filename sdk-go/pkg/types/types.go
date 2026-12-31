// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package types

import (
	"net/http"
	"time"

	apiclient "github.com/daytona/clients/api-client-go"
	toolbox "github.com/daytona/clients/toolbox-api-client-go"
)

const CodeToolboxLanguageLabel = "code-toolbox-language"

// CodeLanguage
type CodeLanguage string

const (
	CodeLanguagePython     CodeLanguage = "python"
	CodeLanguageJavaScript CodeLanguage = "javascript"
	CodeLanguageTypeScript CodeLanguage = "typescript"
)

// GpuType identifies a specific GPU model. Used in [Resources.GpuType]
// as an ordered preference list — the scheduler tries each in order and pins
// the sandbox/snapshot to the first that has capacity. It is an alias for the
// API client's GpuType type.
type GpuType = apiclient.GpuType

const (
	GpuTypeH100       GpuType = apiclient.GPUTYPE_H100
	GpuTypeB200       GpuType = apiclient.GPUTYPE_B200
	GpuTypeB300       GpuType = apiclient.GPUTYPE_B300
	GpuTypeL40S       GpuType = apiclient.GPUTYPE_L40S
	GpuTypeRtxPro6000 GpuType = apiclient.GPUTYPE_RTX_PRO_6000
	GpuTypeMI355X     GpuType = apiclient.GPUTYPE_MI355X
)

// SandboxClass determines which runners can host sandboxes created from a snapshot.
// It is an alias for the API client's SandboxClass type.
type SandboxClass = apiclient.SandboxClass

const (
	SandboxClassLinuxVM   SandboxClass = apiclient.SANDBOXCLASS_LINUX_VM
	SandboxClassContainer SandboxClass = apiclient.SANDBOXCLASS_CONTAINER
)

// ExperimentalConfig holds experimental feature flags for the Daytona client.
type ExperimentalConfig struct {
	// Deprecated: use DaytonaConfig.OtelEnabled. Kept for backwards compatibility.
	OtelEnabled bool
}

// DaytonaConfig represents the configuration for the Daytona client.
// When a field is nil, the client will fall back to environment variables or defaults.
type DaytonaConfig struct {
	APIKey         string
	JWTToken       string
	OrganizationID string
	APIUrl         string
	// Target is the default region for sandboxes and snapshots. When empty, the DAYTONA_TARGET
	// environment variable is used. A per-call [SandboxBaseParams.Target] or
	// [CreateSnapshotParams.RegionID] overrides it; when neither is set, the organization's
	// default region is used.
	Target      string
	OtelEnabled bool // Enable OpenTelemetry tracing for SDK operations.
	// UseDeprecatedPolling observes sandbox state by legacy polling instead of
	// WebSocket event streaming. Defaults to false (event streaming). Can also be
	// enabled via the DAYTONA_USE_DEPRECATED_POLLING environment variable.
	//
	// Deprecated: polling-only mode will be removed in a future release; event
	// streaming is the default and falls back to polling automatically when
	// WebSockets are unavailable.
	UseDeprecatedPolling *bool
	// Timeout overrides the default per-request HTTP timeout (60s). A
	// non-positive value disables the client-wide timeout entirely. Executions
	// with an explicit execution timeout are not capped by this value.
	Timeout *time.Duration
	// HTTPClient supplies a custom *http.Client for API requests. It is copied
	// before use (Transport shared); Timeout, when set, overrides the copy's.
	HTTPClient   *http.Client
	Experimental *ExperimentalConfig
}

// Resources represents resource allocation for a sandbox.
type Resources struct {
	CPU     int
	GPU     int
	GpuType []GpuType
	Memory  int
	Disk    int
}

// VolumeMount represents a volume mount configuration
type VolumeMount struct {
	VolumeID  string // ID or name of the volume to mount
	MountPath string
	Subpath   *string // Optional subpath within the volume; nil = mount entire volume
}

// SandboxBaseParams contains common parameters for sandbox creation.
type SandboxBaseParams struct {
	Name                string
	User                string
	Language            CodeLanguage
	EnvVars             map[string]string
	Labels              map[string]string
	Public              bool
	AutoStopInterval    *int // nil = no auto-stop, 0 = immediate stop
	AutoPauseInterval   *int // nil = server default when AutoStopInterval is also nil (60 for non-ephemeral pause-supporting classes, with auto-stop disabled), 0 = disabled. Only supported for sandbox classes that support pausing. Not allowed for ephemeral sandboxes. At most one of AutoPauseInterval and AutoStopInterval may be non-zero.
	AutoArchiveInterval *int // nil = no auto-archive, 0 = immediate archive
	AutoDeleteInterval  *int // nil = no auto-delete, 0 = immediate delete
	TtlMinutes          *int // Wall-clock max lifetime in minutes; 0 disables TTL
	// QueueTimeout is the minutes to wait for runner assignment before sandbox creation is cancelled.
	// Nil uses the organization default. Must be >= 1.
	QueueTimeout *int
	Volumes      []VolumeMount
	// Secrets maps an environment variable name to the name of an existing
	// organization secret. The injected env var holds an opaque placeholder,
	// substituted only in HTTPS request headers to the secret's allowed hosts.
	// Every referenced secret name must already exist in the organization.
	// Provision secrets from a trusted host or the dashboard before mounting
	// their names. Secrets created with omitted or empty Hosts permit any HTTPS
	// destination. Set a narrow list of exact provider hostnames for every secret.
	// See [Secret] for supported transports and host restrictions.
	Secrets         map[string]string
	NetworkBlockAll bool
	// Kvm exposes KVM (/dev/kvm) inside the sandbox via nested virtualization.
	// linux-vm snapshots only. Requires the sandbox_kvm feature for the organization.
	Kvm              bool
	NetworkAllowList *string
	DomainAllowList  *string
	// OutboundProxyUrl is the outbound proxy URL the sandbox HTTP(S) traffic is
	// routed through. Applied via the HTTP(S)_PROXY environment variables;
	// combine with DomainAllowList for network-layer enforcement.
	OutboundProxyUrl *string
	// OtelEndpointOverride is the OTel collector endpoint override for the sandbox.
	// When set, sandbox OTel data is sent to this endpoint instead of the default
	// collector and will not be available in the Daytona analytics API or dashboard.
	OtelEndpointOverride *string
	Ephemeral            bool
	// Spot marks the sandbox as a spot GPU sandbox. A spot sandbox may be instantly
	// terminated without notice to free GPU capacity for an on-demand (non-spot) GPU
	// sandbox. Rejected when the sandbox requests no GPUs.
	Spot bool
	// LinkedSandbox is the ID or name of an existing sandbox to link the new sandbox to.
	// The new sandbox will be scheduled on the same runner as the linked sandbox so a local
	// network can be established between them.
	// Linked sandboxes must be ephemeral (AutoDeleteInterval=0) and cannot themselves be
	// linked to another sandbox.
	LinkedSandbox string
	// Target is the target (region) where the sandbox is created. It overrides the
	// client-level target for this call. When empty, the client-level target is used if
	// set; otherwise the organization's default region.
	Target string
}

// SnapshotParams represents parameters for creating a sandbox from a snapshot
type SnapshotParams struct {
	SandboxBaseParams
	Snapshot string
}

// ImageParams represents parameters for creating a sandbox from an image
type ImageParams struct {
	SandboxBaseParams
	Image     any // string or *Image
	Resources *Resources
}

// MultiNodeImageParams creates a multi-node GPU sandbox from an image.
// Set GPU on ImageParams.Resources to a multiple of 8 starting at 16, and
// specify at least one GpuType. For each of CPU, memory and disk, a scalar
// applies to every node. To set that resource by rank, leave its scalar at
// zero and supply exactly GPU/8 positive values. Rank zero is the head.
type MultiNodeImageParams struct {
	ImageParams
	CPUPerNode    []int32
	MemoryPerNode []int32
	DiskPerNode   []int32
}

// CreateSnapshotParams represents parameters for creating a snapshot
type CreateSnapshotParams struct {
	Name           string
	Image          any // string or *Image
	Resources      *Resources
	Entrypoint     []string
	SkipValidation *bool
	SandboxClass   *SandboxClass
	// RegionID is the region where the snapshot is created. When nil or empty, the
	// client-level target is used if set; otherwise the organization's default region.
	RegionID *string
}

// PaginatedSnapshots represents a paginated list of snapshots
type PaginatedSnapshots struct {
	Items      []*Snapshot
	Total      int
	Page       int
	TotalPages int
}

// Volume represents a Daytona volume
type Volume struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	OrganizationID string    `json:"organizationId"`
	State          string    `json:"state"`
	ErrorReason    *string   `json:"errorReason,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	LastUsedAt     time.Time `json:"lastUsedAt,omitempty"`
}

// Secret represents an organization-scoped secret.
//
// A Secret stores a write-only plaintext value that is never returned by the
// API. A sandbox's env var holds the opaque [Secret.Placeholder] token instead.
// Substitution applies only to HTTPS request headers sent to allowed
// [Secret.Hosts]. Send the literal placeholder. For HTTP Basic authentication,
// Base64-encode "username:password" with the literal placeholder in either field,
// then send "Authorization: Basic <encoded credentials>". The proxy substitutes
// placeholders in the decoded credentials before forwarding the HTTPS request.
//
// Secrets created with omitted or empty Hosts permit any HTTPS destination.
// Set a narrow list of exact provider hostnames for every secret.
// Allowed hosts do not limit API actions or charges.
//
// On connections the egress proxy terminates, it returns HTTP 502 for placeholders
// remaining in URL/query strings. This also applies to headers containing
// placeholders for Secrets disallowed at the destination. Plain HTTP requests
// with header or URL placeholders are refused: HTTP 502 with an explicit proxy,
// dropped connections with the transparent proxy.
//
// Request bodies and WebSocket frames pass through with literal placeholders
// unchanged. Substitution does not support SSH, native database or raw TCP traffic,
// local signing, or inbound verification.
type Secret struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
	// Placeholder is the opaque token injected as the env var value in sandboxes.
	Placeholder string `json:"placeholder"`
	// Hosts are the allowed hosts this secret may be sent to. Entries are exact
	// hostnames or "*." wildcards (without ports); "*" permits any host.
	// An empty list is unrestricted.
	Hosts     []string  `json:"hosts"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// CreateSecretParams contains parameters for creating a secret.
//
// Provision secrets from a trusted host or the dashboard. Keep Daytona client
// credentials on the trusted host, not in the sandbox. See [Secret] for
// supported transports; prefer exact provider hostnames.
type CreateSecretParams struct {
	// Name is the secret name. It must match ^[a-zA-Z_][a-zA-Z0-9_-]*$ and be
	// unique within the organization (a duplicate name returns a 409 conflict).
	Name string
	// Value is the plaintext secret value. It is write-only and never returned.
	Value string
	// Description is an optional human-readable description.
	Description *string
	// Hosts are the allowed hosts this secret may be sent to. Entries are exact
	// hostnames or "*." wildcards (without ports); "*" permits any host.
	// Omitted or empty hosts permit any HTTPS destination. Set a narrow list
	// of exact provider hostnames.
	Hosts []string
}

// UpdateSecretParams contains parameters for updating a secret. Only the
// non-nil fields are applied.
type UpdateSecretParams struct {
	// Value is the new plaintext secret value. It is write-only and never returned.
	Value *string
	// Description is an optional human-readable description.
	Description *string
	// Hosts are the allowed hosts this secret may be sent to. Entries are exact
	// hostnames or "*." wildcards (without ports); "*" permits any host.
	// Nil leaves the hosts unchanged; an empty non-nil slice removes host
	// restrictions. Set a narrow list of exact provider hostnames.
	Hosts []string
}

// ListSecretsQuery contains query parameters for filtering, sorting, and
// paginating when listing secrets. All fields are optional.
type ListSecretsQuery struct {
	// Pagination cursor from a previous response's NextCursor
	Cursor *string
	// Number of results per page (1-200, default 100)
	Limit *int
	// Filter by partial name match
	Name *string
	// Sort by field: "name", "createdAt", or "updatedAt" (default "createdAt")
	Sort *string
	// Sort direction: "asc" or "desc" (default "desc")
	Order *string
}

// ListSecretsResponse represents a paginated list of secrets
type ListSecretsResponse struct {
	Items []*Secret
	// Total number of secrets matching the filters
	Total int
	// Cursor for the next page of results; nil when there are no further pages
	NextCursor *string
}

// WarmPool represents a warm pool of ready-to-use sandboxes for a snapshot.
//
// CurrentSize versus Pool is the pool's status: CurrentSize is the number of
// ready warm sandboxes, Pool is the desired number. ErrorReason is set when
// the pool cannot be filled.
type WarmPool struct {
	ID             string `json:"id"`
	OrganizationID string `json:"organizationId"`
	// Snapshot is the snapshot the pool keeps warm sandboxes for.
	Snapshot string `json:"snapshot"`
	// Target is the target region of the pool.
	Target string `json:"target"`
	// Pool is the desired number of warm sandboxes.
	Pool int `json:"pool"`
	// CurrentSize is the current number of ready warm sandboxes in the pool.
	CurrentSize int               `json:"currentSize"`
	CPU         int               `json:"cpu"`
	Mem         int               `json:"mem"`
	Disk        int               `json:"disk"`
	OsUser      string            `json:"osUser"`
	Env         map[string]string `json:"env"`
	// ErrorReason is set when the pool cannot be filled.
	ErrorReason *string   `json:"errorReason,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// CreateWarmPoolParams contains parameters for creating a warm pool.
type CreateWarmPoolParams struct {
	// Snapshot is the snapshot (ID or name) to keep warm sandboxes for.
	Snapshot string
	// Pool is the number of warm sandboxes to keep ready.
	Pool int
	// Target is the target region for the warm pool. Defaults to the
	// organization default region when nil.
	Target *string
}

// Snapshot represents a Daytona snapshot
type Snapshot struct {
	ID             string     `json:"id"`
	OrganizationID string     `json:"organizationId,omitempty"`
	General        bool       `json:"general"`
	Name           string     `json:"name"`
	ImageName      string     `json:"imageName,omitempty"`
	State          string     `json:"state"`
	Size           *float64   `json:"size,omitempty"`
	Entrypoint     []string   `json:"entrypoint,omitempty"`
	CPU            int        `json:"cpu"`
	GPU            int        `json:"gpu"`
	Memory         int        `json:"mem"` // API uses "mem" not "memory"
	Disk           int        `json:"disk"`
	ErrorReason    *string    `json:"errorReason,omitempty"` // nil = success, non-nil = error reason if snapshot failed
	SkipValidation bool       `json:"skipValidation"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	LastUsedAt     *time.Time `json:"lastUsedAt,omitempty"`
	// ID of the sandbox the snapshot was created from; nil for snapshots not
	// created from a sandbox (e.g. registry-pulled or declaratively built)
	SourceSandboxID *string `json:"sourceSandboxId,omitempty"`
}

// FileInfo represents file metadata
type FileInfo struct {
	Name         string
	Path         string
	Size         int64
	Mode         string
	ModifiedTime time.Time
	IsDirectory  bool
}

// FileUpload represents a file to upload
type FileUpload struct {
	Source      any // []byte or string (path)
	Destination string
}

// FileDownloadRequest
type FileDownloadRequest struct {
	Source      string
	Destination *string // nil = download to memory (return []byte), non-nil = save to file path
}

// FileDownloadResponse represents a file download response
type FileDownloadResponse struct {
	Source string
	Result any     // []byte or string (path)
	Error  *string // nil = success, non-nil = error message
}

// GitStatus represents git repository status
type GitStatus struct {
	CurrentBranch   string
	Ahead           int
	Behind          int
	BranchPublished bool
	FileStatus      []FileStatus
	// Detached is true when HEAD is not on a branch (detached HEAD state).
	Detached bool
	// Upstream is the upstream tracking branch (e.g. "origin/main"), empty when unset.
	Upstream string
}

// FileStatus represents the status of a file in git
type FileStatus struct {
	Path   string
	Status string
}

// GitRemote describes a configured Git remote.
type GitRemote struct {
	Name string
	URL  string
}

// GitCommitResponse
type GitCommitResponse struct {
	SHA string
}

// CodeRunParams represents parameters for code execution
type CodeRunParams struct {
	Argv []string
	Env  map[string]string
}

// ExecuteResponse represents a command execution response
type ExecuteResponse struct {
	ExitCode  int
	Result    string
	Artifacts *ExecutionArtifacts // nil when no artifacts available
}

// ExecutionArtifacts represents execution output artifacts
type ExecutionArtifacts struct {
	Stdout string
	Charts []Chart
}

// ExecutionResult represents code interpreter execution result
type ExecutionResult struct {
	Stdout string
	Stderr string
	Charts []Chart         // Optional charts from matplotlib
	Error  *ExecutionError // nil = success, non-nil = execution failed
}

// ExecutionError represents a code execution error
type ExecutionError struct {
	Name      string
	Value     string
	Traceback *string // Optional stack trace; nil when not available
	Err       error   `json:"-"` // Underlying client-side cause; nil for server-reported execution errors and execution timeouts.
}

// OutputMessage represents an output message
type OutputMessage struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	Name      string `json:"name"`
	Value     string `json:"value"`
	Traceback string `json:"traceback"`
}

// PtySize represents terminal dimensions
type PtySize struct {
	Rows int
	Cols int
}

// PtyResult represents PTY session exit information
type PtyResult struct {
	ExitCode *int    // nil = process still running, non-nil = exit code
	Error    *string // nil = success, non-nil = error message
}

// PtySessionInfo represents PTY session information
type PtySessionInfo struct {
	ID        string
	Active    bool
	CWD       string // Current working directory; may be empty unavailable
	Cols      int
	Rows      int
	ProcessID *int // Process ID; may be nil if unavailable
	CreatedAt time.Time
}

// ScreenshotRegion represents a screenshot region
type ScreenshotRegion struct {
	X      int
	Y      int
	Width  int
	Height int
}

type ScreenshotOptions struct {
	ShowCursor *bool    // nil = default, true = show, false = hide
	Format     *string  // nil = default format (PNG), or "jpeg", "webp", etc.
	Quality    *int     // nil = default quality, 0-100 for JPEG/WebP
	Scale      *float64 // nil = 1.0, scaling factor for the screenshot
}

type ScreenshotResponse struct {
	Image     string // base64-encoded image data
	Width     int
	Height    int
	SizeBytes *int // Size in bytes
}

type LspLanguageID string

const (
	LspLanguagePython     LspLanguageID = "python"
	LspLanguageJavaScript LspLanguageID = "javascript"
	LspLanguageTypeScript LspLanguageID = "typescript"
)

// Position represents a position in a document
type Position struct {
	Line      int // zero-based
	Character int // zero-based
}

type Chart = toolbox.Chart

// PreviewLink contains the URL and authentication token for a sandbox preview.
type PreviewLink struct {
	URL   string
	Token string
}

// SignedPreviewLink contains the signed URL, authentication token, port, and sandbox ID for a sandbox preview.
type SignedPreviewLink struct {
	SandboxID string
	Port      int
	Token     string
	URL       string
}
