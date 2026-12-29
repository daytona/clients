// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// SandboxInfo is a caller-owned snapshot of a handle's last observation.
// Nil optional fields mean not reported. Labels are nil before a detail read.
type SandboxInfo struct {
	// ID is the stable sandbox ID.
	ID string
	// Name is the last observed name.
	Name string
	// State is the normalized lifecycle state.
	State SandboxState
	// RawState is the server's lifecycle status verbatim.
	RawState string
	// Class is the normalized operating-system class.
	Class SandboxClass
	// RawClass is the server's class verbatim.
	RawClass string
	// Error is the server's failure explanation.
	Error string
	// Image identifies the boot image, if reported.
	Image *ImageRef
	// Snapshot identifies the resumed memory snapshot, if reported.
	Snapshot *SnapshotRef
	// Labels is an independent map; nil means not yet observed.
	Labels map[string]string
	// Resources contains reserved capacity and reported maxima.
	Resources Resources
	// User is the default operating-system user.
	User string
	// Region is the explicit region, or the tag inferred from ID.
	Region string
	// MacBootMode is an open server-defined macOS boot mode.
	MacBootMode MacBootMode
	// MacDevelopment is the last reported development attempt for a project
	// with included Macs. List and Search may omit it. Call Refresh for the
	// latest detail; a detail without it clears the previous attempt.
	MacDevelopment *MacDevelopment
	// Persistent reports disk persistence; nil means not reported.
	Persistent *bool
	// KVM reports whether the sandbox was created with nested
	// virtualization, so it has /dev/kvm; nil means not reported. A Create
	// or CreateFromBuild handle holds the requested value (nil when the
	// create left it to the server default) until a read reports it. A read
	// that omits it keeps the value the handle already knows.
	KVM *bool
	// Desktop is the desktop the sandbox was created with, or for a forked
	// or snapshot-restored sandbox the one captured from its source (see
	// DesktopSettings), read from every response that carries it: Get,
	// Refresh, and List and Search items. Nil for a sandbox without a desktop,
	// and on a Create or Fork handle until a read (Refresh), since those
	// responses have no such field. A wait's batched read, whose items omit
	// it, keeps the value the handle has. A List or Search item also keeps
	// its own value when the detail read for its toolbox omits the field,
	// while Refresh takes the detail as it is: one that omits the field
	// clears the value.
	Desktop *DesktopSettings
	// Spot reports interruptible capacity; nil means not reported.
	Spot *bool
	// SpotEvictedAt is zero until an eviction is reported.
	SpotEvictedAt     time.Time
	spotEvictedAtWire string
	// GPUCount is the number of GPUs the API reports for the sandbox. Nil when
	// no read has reported it (a create response does not carry it); 0 is a
	// reported count, as a Linux or macOS sandbox may report it.
	GPUCount *int
	// GPUType is the GPU type the API reports for the sandbox, such as
	// GPUTypeH100, or GPUTypeGB10 for a DGX Spark; a type this SDK does not
	// list is kept as reported. Empty when no read has reported it (a create
	// response does not carry it), for a sandbox without GPUs, and while the
	// platform does not know a GPU sandbox's type yet (before it is placed on
	// a machine).
	GPUType GPUType
	// LifecyclePolicy is the observed automatic expiry policy.
	LifecyclePolicy *LifecyclePolicy
	// ForkedFrom identifies the source sandbox of a fork.
	ForkedFrom string
	// ReservationID identifies the associated Mac reservation.
	ReservationID string
	// CACertificateFingerprints are the lowercase hex SHA-256 fingerprints of
	// a macOS sandbox's CA certificates (CreateMacOSOptions.CACertificates),
	// in request order without duplicates, as of the last read; empty when it
	// has none or no read has reported them. It is not part of ToJSON.
	CACertificateFingerprints []string
	// ImageBuildID identifies the associated image build.
	ImageBuildID string
	// SSHGatewayHost is the SSH gateway host for the sandbox's region as of
	// the last read, or empty when not reported. Get and Refresh report it;
	// list and search items may omit it. A handle from Create or Fork has no
	// gateway until a read fills it, so call Refresh first. Connect as the user
	// "<sandbox id>#<token>" with a token from CreateAccessToken granting
	// "ssh". It is not part of ToJSON.
	SSHGatewayHost string
	// SSHGatewayPort is the SSH gateway port as of the last read, or zero when
	// not reported (a reported 0 is no port either).
	SSHGatewayPort int
	// CreatedAt is the creation timestamp, or zero when absent (a create or
	// fork handle no read has filled).
	CreatedAt     time.Time
	createdAtWire string
	// UpdatedAt is the update timestamp as of the last read, or zero when absent.
	UpdatedAt     time.Time
	updatedAtWire string
	// StartedAt is the last start timestamp as of the last read, or zero when
	// absent. A wait an events frame decides does not refresh it.
	StartedAt     time.Time
	startedAtWire string
	// StoppedAt is the last stop timestamp as of the last read, or zero when
	// absent. A wait an events frame decides does not refresh it.
	StoppedAt     time.Time
	stoppedAtWire string
	// LastActivityAt is the last activity timestamp, or zero when absent.
	LastActivityAt time.Time
	// CreateTimeoutAt is the create deadline, or zero when absent.
	CreateTimeoutAt time.Time
	// StartPending reports whether a start, resume or restart the sandbox
	// accepted has not reached started yet (false when not reported). Stop
	// cancels it. A macOS cold start can wait while stopped with StartPending
	// true. An events frame that carries it updates it.
	StartPending bool
	// LastError is why the last start or resume the sandbox accepted ended
	// without running it: SandboxLastErrorQueueTimeout when no capacity took
	// it before StartTimeoutAt. Empty when none is recorded; cleared when the
	// next start or resume is accepted. An events frame that carries it
	// updates it.
	LastError SandboxLastError
	// RawLastError is the server's last_error verbatim, or empty when none.
	RawLastError string
	// StartTimeoutAt is the deadline of the pending start, resume or restart
	// as of the last read, or zero when none is pending.
	StartTimeoutAt time.Time
	// PortMap contains observed port assignments.
	PortMap   []PortAssignment
	jsonKnown sandboxJSONKnown
}

// Presence is retained separately from the public model's convenient zero
// values, so JSON snapshots distinguish unknown from reported empty/zero.
type sandboxJSONKnown struct {
	name, resources, error, imageBuildID, forkedFrom, reservationID, user bool
}

// ImageRef identifies the image a sandbox booted.
type ImageRef struct {
	// ID identifies the image.
	ID string
	// Name is the optional image name.
	Name      string
	nameKnown bool
}

// SnapshotRef identifies the memory snapshot a sandbox resumed.
type SnapshotRef struct {
	// ID identifies the snapshot.
	ID string
	// Name is the optional snapshot name.
	Name      string
	nameKnown bool
}

// Resources describes sandbox capacity. CPU and CPUMax are cores; use the MiB
// fields for memory and disk. Zero axes use create defaults; optional maxima
// are nil when unset or unreported.
type Resources struct {
	// CPU is reserved CPU in cores.
	CPU float64
	// CPUMax is the CPU limit in cores.
	CPUMax *float64
	// MemoryMiB is reserved memory in MiB, 1..2147483647 when set.
	MemoryMiB int64
	// MemoryMaxMiB is the memory limit in MiB, 1..2147483647 when set.
	MemoryMaxMiB *int64
	// DiskMiB is writable disk capacity in MiB, 1..2147483647 when set.
	DiskMiB int64
	// DiskMaxMiB is the disk limit in MiB, 1..2147483647 when set.
	DiskMaxMiB *int64
	// Deprecated: GiB; use MemoryMiB.
	MemoryGiB float64
	// Deprecated: GiB; use MemoryMaxMiB.
	MemoryMaxGiB *float64
	// Deprecated: GiB; use DiskMiB.
	DiskGiB float64
	// Deprecated: GiB; use DiskMaxMiB.
	DiskMaxGiB *float64
}

// PortAssignment is an observed sandbox port assignment.
type PortAssignment struct {
	// HostPort is the host-side port.
	HostPort int
	// VMPort is the sandbox-side port.
	VMPort int
	// Protocol is the open server protocol name.
	Protocol string
}

// LifecyclePolicy is the observed timeout/idle policy. Nil durations mean not
// reported; a reported zero disables that expiry. Actions are open strings.
type LifecyclePolicy struct {
	// WakeOnRequest reports whether authenticated toolbox, SSH and private-preview
	// requests start or resume the sandbox.
	WakeOnRequest bool
	// Timeout is the lifetime budget; nil is absent and zero disables expiry.
	Timeout *time.Duration
	// OnTimeout is the action taken at the lifetime deadline.
	OnTimeout LifecycleAction
	// TimeoutAt is the effective lifetime deadline: the earliest time
	// OnTimeout runs, not an exact time (the platform acts shortly after it).
	TimeoutAt     time.Time
	timeoutAtWire string
	// IdleExpiry is the idle budget; nil is absent and zero disables expiry.
	IdleExpiry *time.Duration
	// OnIdleTimeout is the action taken at the idle deadline.
	OnIdleTimeout LifecycleAction
	// IdleTimeoutAt is the effective idle deadline: the earliest time
	// OnIdleTimeout runs, not an exact time.
	IdleTimeoutAt     time.Time
	idleTimeoutAtWire string
	// LastActivityAt is the activity observation timestamp.
	LastActivityAt     time.Time
	lastActivityAtWire string
	// LastActivitySource is the open server activity source.
	LastActivitySource                                          string
	onTimeoutKnown, onIdleTimeoutKnown, lastActivitySourceKnown bool
}

// LifecycleAction is an open server-defined lifecycle action.
type LifecycleAction string

const (
	// LifecycleActionStop stops the sandbox.
	LifecycleActionStop LifecycleAction = "stop"
	// LifecycleActionPause pauses the sandbox.
	LifecycleActionPause LifecycleAction = "pause"
	// LifecycleActionDelete deletes the sandbox.
	LifecycleActionDelete LifecycleAction = "delete"
)

// MacDevelopment describes one macOS development attempt. Empty build and
// boot fields mean the server has not reported them.
type MacDevelopment struct {
	// PauseLimit is how long a paused sandbox can retain its memory.
	PauseLimit time.Duration
	// PauseDeadlineAt is when the paused sandbox stops and releases memory,
	// keeping its disk. Zero means no deadline was reported.
	PauseDeadlineAt time.Time
	// RunnerBuild identifies the runner build that claimed this attempt.
	RunnerBuild string
	// BaseDigest identifies the base image selected for this attempt.
	BaseDigest string
	// BootStep is the last verified boot step, such as "guest_ip".
	BootStep string
	// BootOutcome is the progress or result of that step, such as "timeout".
	BootOutcome string
}

// MacBootMode is an open server-defined macOS boot mode.
type MacBootMode string

// SandboxClass identifies the sandbox operating-system class.
type SandboxClass string

const (
	// SandboxClassUnknown is an unrecognized server class; see RawClass.
	SandboxClassUnknown SandboxClass = "unknown"
	// SandboxClassLinux identifies Linux sandboxes.
	SandboxClassLinux SandboxClass = "linux"
	// SandboxClassMacOS identifies macOS sandboxes.
	SandboxClassMacOS SandboxClass = "macos"
	// SandboxClassGPU identifies GPU sandboxes.
	SandboxClassGPU SandboxClass = "gpu"
)
