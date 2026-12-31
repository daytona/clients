// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	stderrors "errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	analyticsclient "github.com/daytona/clients/analytics-api-client-go"
	apiclient "github.com/daytona/clients/api-client-go"
	"github.com/daytona/clients/sdk-go/pkg/common"
	"github.com/daytona/clients/sdk-go/pkg/errors"
	"github.com/daytona/clients/sdk-go/pkg/options"
	"github.com/daytona/clients/sdk-go/pkg/types"
	"github.com/daytona/clients/toolbox-api-client-go"
)

// Sandbox represents a Daytona sandbox environment.
//
// A Sandbox provides an isolated development environment with file system, git,
// process execution, code interpretation, and desktop automation capabilities.
// Sandboxes can be started, stopped, archived, and deleted.
//
// Access sandbox capabilities through the service fields:
//   - FileSystem: File and directory operations
//   - Git: Git repository operations
//   - Process: Command execution and PTY sessions
//   - CodeInterpreter: Python code execution
//   - ComputerUse: Desktop automation (mouse, keyboard, screenshots)
//
// Language Server Protocol (LSP) servers are created on demand via
// [Sandbox.CreateLspServer].
//
// Example:
//
//	// Create and use a sandbox
//	sandbox, err := client.Create(ctx)
//	if err != nil {
//	    return err
//	}
//	defer sandbox.Delete(ctx)
//
//	// Execute a command
//	result, err := sandbox.Process.ExecuteCommand(ctx, "echo 'Hello'")
//
//	// Work with files
//	err = sandbox.FileSystem.UploadFile(ctx, "local.txt", "/home/user/remote.txt")
type Sandbox struct {
	client              *Client
	otel                *otelState
	ToolboxClient       *toolbox.APIClient // Internal API client
	signingKeyMu        sync.Mutex
	signingKey          string
	signingKeyFetchedAt time.Time

	mu           sync.RWMutex
	nodeProbes   map[string]*nodeRdmaProbe
	stateWaiters []*stateWaiter
	// rejectionWaiters wake the running waits when the server rejects this
	// sandbox's subscription.
	rejectionWaiters    []chan struct{}
	subscriptionManager *common.EventSubscriptionManager
	// stateEvents counts state events received; handlers run on the dispatcher's goroutines.
	stateEvents atomic.Uint64

	ID             string                         // Unique sandbox identifier
	Name           string                         // Human-readable sandbox name
	OrganizationId string                         // Organization ID of the sandbox
	Snapshot       *string                        // Daytona snapshot used to create the sandbox
	User           string                         // OS user running in the sandbox
	Labels         map[string]string              // Custom labels attached to the sandbox
	Public         bool                           // Whether the sandbox is publicly accessible
	Target         string                         // Target region/environment where the sandbox runs
	Cpu            int32                          // Number of CPUs allocated to the sandbox
	Gpu            int32                          // Number of GPUs allocated to the sandbox
	Spot           bool                           // Whether this is a spot GPU sandbox, which may be instantly terminated to free capacity for on-demand GPU sandboxes
	SpotEvictedAt  *string                        // When the sandbox was evicted by spot preemption
	QueueTimeout   *int                           // Minutes the sandbox was allowed to wait for runner assignment before the API destroyed it; nil when unset or null
	Memory         int32                          // Amount of memory allocated to the sandbox in GiB
	Disk           int32                          // Amount of disk space allocated to the sandbox in GiB
	State          apiclient.SandboxState         // Current sandbox state
	ErrorReason    *string                        // Error message if the sandbox is in an error state
	Recoverable    *bool                          // Whether the sandbox error is recoverable
	BackupState    *string                        // Current state of the sandbox backup
	SandboxClass   *types.SandboxClass            // Sandbox class (e.g. linux-vm, container)
	WarmPoolId     *string                        // Warm pool ID the sandbox belongs to, if any
	GpuType        *types.GpuType                 // GPU model allocated to the sandbox, if any
	DesiredState   *apiclient.SandboxDesiredState // Desired state requested for the sandbox
	DaemonVersion  *string                        // Version of the daemon running in the sandbox

	// AutoStopInterval is the time in minutes of inactivity before auto-stopping.
	// 0 means disabled.
	AutoStopInterval int

	// AutoPauseInterval is the time in minutes of inactivity before auto-pausing.
	// 0 means disabled. Only supported for sandbox classes that support pausing.
	// Mutually exclusive with AutoStopInterval.
	AutoPauseInterval int

	// AutoArchiveInterval is the time in minutes after stopping before auto-archiving.
	// Set to 0 to disable auto-archiving.
	AutoArchiveInterval int

	// AutoDeleteInterval is the time in minutes after stopping before auto-deletion.
	// Set to -1 to disable auto-deletion.
	// Set to 0 to delete immediately upon stopping.
	AutoDeleteInterval int

	CreatedAt       *string // When the sandbox was created
	UpdatedAt       *string // When the sandbox was last updated
	LastActivityAt  *string // When the sandbox last had activity
	ToolboxProxyUrl string  // Toolbox proxy URL for the sandbox
	AutoDestroyAt   *string // When the sandbox will be automatically destroyed (based on TTL)
	QueueTimedOutAt *string // When the sandbox was destroyed after exceeding its queue timeout

	// Env contains environment variables set in the sandbox.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	Env map[string]string

	// BackupCreatedAt is the timestamp of the last backup.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	BackupCreatedAt *string

	// Volumes attached to the sandbox.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	Volumes []apiclient.SandboxVolume

	// BuildInfo contains build information for the sandbox if it was created from a dynamic build.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	BuildInfo *apiclient.BuildInfo

	// NetworkBlockAll blocks all network access when true. Nil when not populated.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	NetworkBlockAll *bool

	// Kvm reports whether the sandbox exposes KVM (/dev/kvm) to its guest.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	Kvm *bool

	// NetworkAllowList is a comma-separated list of allowed CIDR addresses.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	NetworkAllowList *string

	// DomainAllowList is a comma-separated list of allowed domains.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	DomainAllowList *string

	// OutboundProxyUrl is the outbound proxy URL the sandbox HTTP(S) traffic is
	// routed through. Applied via the HTTP(S)_PROXY environment variables;
	// combine with DomainAllowList for network-layer enforcement.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	OutboundProxyUrl *string

	// OtelEndpointOverride is the OpenTelemetry collector endpoint override for the sandbox.
	// Not populated by [Client.List]; call [Sandbox.RefreshData] on each item to populate.
	OtelEndpointOverride *string

	FileSystem      *FileSystemService      // File system operations
	Git             *GitService             // Git operations
	Process         *ProcessService         // Process and PTY operations
	CodeInterpreter *CodeInterpreterService // Python code execution
	ComputerUse     *ComputerUseService     // Desktop automation
}

const (
	waitForStatePollingInitialInterval = 100 * time.Millisecond
	waitForStatePollingBackoffDelay    = 5 * time.Second
	waitForStatePollingBackoffFactor   = 1.1
	waitForStatePollingBackoffMax      = 1 * time.Second

	// State events drive event-backed waits; polling is only a safety net.
	waitForStateEventBackedPollInterval = 5 * time.Second
	// A subscribed wait without events (connection down, or the subscription
	// rejected by the server, including past its per-socket limit) starts at
	// 1 s and backs off, so many such waits do not spend the request budget.
	waitForStateFallbackPollInterval    = 1 * time.Second
	waitForStateFallbackPollGrowth      = 1.5
	waitForStateFallbackPollMaxInterval = 10 * time.Second
	// A longer Retry-After is capped: the wait's own timeout still decides.
	waitForStateMaxRetryAfter = 60 * time.Second
	// Spreads safety-net polls of concurrent waits apart.
	waitForStatePollJitter = 0.2
)

// waitForStatePollRandom is the jitter source, uniform in [0, 1). Stubbed in tests.
var waitForStatePollRandom = rand.Float64

// subscribeStateEvents takes a state-event subscription. Tests stub it to
// deliver an event from inside the subscribe.
var subscribeStateEvents = func(manager *common.EventSubscriptionManager, sandboxID string, handler common.SandboxEventHandler) string {
	return manager.Subscribe(sandboxID, handler, []string{"sandbox.state.updated"})
}

// waitForStateNextPoll schedules a wait's polls after the first. Tests stub it
// to tell the immediate read apart from scheduled polls without timing.
var waitForStateNextPoll = func(schedule *waitPollSchedule, mode waitPollMode) time.Duration {
	return schedule.next(mode)
}

// sandboxDTO is the common subset of fields exposed by both [apiclient.Sandbox]
// (returned by single-sandbox endpoints) and [apiclient.SandboxListItem]
// (returned by the list endpoint). It lets [NewSandbox] and
// [Sandbox.populateFromDTO] accept either DTO without duplicating logic.
//
// Fields that exist only on the full [apiclient.Sandbox] DTO (Env,
// NetworkBlockAll, Kvm, NetworkAllowList, DomainAllowList, OutboundProxyUrl, Volumes,
// BuildInfo, BackupCreatedAt, OtelEndpointOverride) are populated via a type assertion inside populateFromDTO.
type sandboxDTO interface {
	GetId() string
	GetName() string
	GetOrganizationId() string
	GetSnapshot() string
	GetUser() string
	GetLabels() map[string]string
	GetPublic() bool
	GetTarget() string
	GetCpu() int32
	GetGpu() int32
	GetSpot() bool
	GetMemory() int32
	GetDisk() int32
	GetState() apiclient.SandboxState
	GetErrorReason() string
	GetRecoverable() bool
	GetBackupState() string
	GetAutoStopInterval() float32
	GetAutoPauseInterval() float32
	GetAutoArchiveInterval() float32
	GetAutoDeleteInterval() float32
	GetCreatedAt() string
	GetUpdatedAt() string
	GetLastActivityAt() string
	GetAutoDestroyAt() string
	GetToolboxProxyUrl() string

	// *Ok accessors used to distinguish unset optional fields from zero values.
	GetSnapshotOk() (*string, bool)
	GetErrorReasonOk() (*string, bool)
	GetRecoverableOk() (*bool, bool)
	GetBackupStateOk() (*string, bool)
	GetAutoStopIntervalOk() (*float32, bool)
	GetAutoPauseIntervalOk() (*float32, bool)
	GetAutoArchiveIntervalOk() (*float32, bool)
	GetAutoDeleteIntervalOk() (*float32, bool)
	GetCreatedAtOk() (*string, bool)
	GetUpdatedAtOk() (*string, bool)
	GetLastActivityAtOk() (*string, bool)
	GetAutoDestroyAtOk() (*string, bool)
	GetSpotEvictedAtOk() (*string, bool)
	GetQueueTimeoutOk() (*int32, bool)
	GetQueueTimedOutAtOk() (*string, bool)
	GetWarmPoolIdOk() (*string, bool)
	GetDaemonVersionOk() (*string, bool)
	GetGpuTypeOk() (*apiclient.GpuType, bool)
	GetDesiredStateOk() (*apiclient.SandboxDesiredState, bool)
}

// ListSandboxesQuery contains query parameters for filtering and sorting when listing sandboxes.
type ListSandboxesQuery struct {
	// Per-page fetch size. Does NOT limit the total number of Sandboxes returned.
	Limit *int
	// Filter by ID prefix (case-insensitive)
	ID *string
	// Filter by name prefix (case-insensitive)
	Name *string
	// Filter by labels
	Labels map[string]string
	// Filter by states
	States []apiclient.SandboxState
	// Filter by snapshot names
	Snapshots []string
	// Filter by targets
	Targets []string
	// Filter by minimum CPU
	MinCpu *int
	// Filter by maximum CPU
	MaxCpu *int
	// Filter by minimum memory in GiB
	MinMemoryGib *int
	// Filter by maximum memory in GiB
	MaxMemoryGib *int
	// Filter by minimum disk space in GiB
	MinDiskGib *int
	// Filter by maximum disk space in GiB
	MaxDiskGib *int
	// Filter by public status
	IsPublic *bool
	// Filter by recoverable status
	IsRecoverable *bool
	// Include sandboxes created after this timestamp
	CreatedAtAfter *time.Time
	// Include sandboxes created before this timestamp
	CreatedAtBefore *time.Time
	// Include sandboxes with last activity after this timestamp
	LastActivityAfter *time.Time
	// Include sandboxes with last activity before this timestamp
	LastActivityBefore *time.Time
	// Include sandboxes scheduled for auto destroy after this timestamp
	AutoDestroyAtAfter *time.Time
	// Include sandboxes scheduled for auto destroy before this timestamp
	AutoDestroyAtBefore *time.Time
	// Sort by field
	Sort *apiclient.SandboxListSortField
	// Sort direction
	Order *apiclient.SandboxListSortDirection
}

// SandboxIterator iterates over Sandboxes returned by [Client.List], following
// the standard Go iterator pattern used by [database/sql.Rows] and [bufio.Scanner].
//
// For Go 1.23+ range-over-func consumers, see [Client.ListSeq].
type SandboxIterator struct {
	client *Client
	ctx    context.Context
	query  *ListSandboxesQuery

	// Pagination state
	cursor           *string
	page             []*Sandbox
	pageIndex        int
	firstPageFetched bool // true once the first page has been fetched
	exhausted        bool // true once the API signaled no more pages

	// Current item / terminal error
	current *Sandbox
	err     error
}

// Next advances the iterator to the next sandbox. It returns true if a sandbox
// is available (accessible via [SandboxIterator.Value]), or false if iteration
// has finished or an error occurred. After Next returns false, callers should
// inspect [SandboxIterator.Err].
func (it *SandboxIterator) Next() bool {
	if it.err != nil {
		return false
	}

	for {
		// Yield from the current page if available.
		if it.pageIndex < len(it.page) {
			it.current = it.page[it.pageIndex]
			it.pageIndex++
			return true
		}

		// Page exhausted. Stop if the API said there's no more.
		if it.firstPageFetched && it.exhausted {
			return false
		}

		// Fetch the next page.
		items, nextCursor, err := it.client.fetchPage(it.ctx, it.query, it.cursor)
		it.firstPageFetched = true
		if err != nil {
			it.err = err
			return false
		}

		it.page = items
		it.pageIndex = 0
		it.cursor = nextCursor
		if nextCursor == nil {
			it.exhausted = true
		}

		if len(items) == 0 {
			// Empty page: either no results at all, or the API returned an
			// empty page with a cursor (rare). Loop to re-check exhausted.
			if it.exhausted {
				return false
			}
			continue
		}
	}
}

// Value returns the current sandbox. Only valid after [SandboxIterator.Next]
// has returned true.
func (it *SandboxIterator) Value() *Sandbox {
	return it.current
}

// Err returns the first error encountered during iteration, if any. Callers
// should check Err after [SandboxIterator.Next] returns false.
func (it *SandboxIterator) Err() error {
	return it.err
}

// NewSandbox creates a new Sandbox instance from an API DTO.
//
// dto may be either *[apiclient.Sandbox] (returned by single-sandbox endpoints
// such as Create, Get, Fork, RefreshData) or *[apiclient.SandboxListItem]
// (returned by the list endpoint). When dto is a *[apiclient.SandboxListItem],
// the fields documented as "Not populated by [Client.List]" remain at their
// zero values; call [Sandbox.RefreshData] to populate them.
//
// This is typically called internally by the SDK. Users should obtain sandboxes
// via [Client.Create], [Client.Get], or [Client.List] rather than calling this
// directly.
func NewSandbox(client *Client, toolboxClient *toolbox.APIClient, dto sandboxDTO, language types.CodeLanguage, subscriptionManager *common.EventSubscriptionManager) *Sandbox {
	var otelSt *otelState
	if client != nil {
		otelSt = client.Otel
	}
	s := &Sandbox{
		client:              client,
		otel:                otelSt,
		ToolboxClient:       toolboxClient,
		subscriptionManager: subscriptionManager,
		FileSystem:          NewFileSystemService(toolboxClient, otelSt),
		Git:                 NewGitService(toolboxClient, otelSt),
		Process:             NewProcessService(toolboxClient, otelSt, language),
		CodeInterpreter:     NewCodeInterpreterService(toolboxClient, otelSt),
		ComputerUse:         NewComputerUseService(toolboxClient, otelSt),
		signingKeyFetchedAt: time.Time{},
	}
	s.populateFromDTO(dto)
	s.State = dto.GetState()
	return s
}

// populateFromDTO copies fields from a sandbox API DTO onto the receiver.
//
// It does not set State — callers apply state via [Sandbox.applyStateLocked]
// (or, at construction, directly) so that state waiters are notified.
//
// Fields present only on the full *[apiclient.Sandbox] DTO (Env, NetworkBlockAll,
// Kvm, NetworkAllowList, DomainAllowList, OutboundProxyUrl, Volumes, BuildInfo,
// BackupCreatedAt, OtelEndpointOverride) are populated via a type assertion. When dto is a
// *[apiclient.SandboxListItem] they remain at their zero values.
func (s *Sandbox) populateFromDTO(dto sandboxDTO) {
	// Fields shared by both apiclient.Sandbox and apiclient.SandboxListItem.
	// ID is read without the lock (API paths, concurrent waits), so it is only
	// written when it actually changes.
	if id := dto.GetId(); id != s.ID {
		s.ID = id
	}
	s.Name = dto.GetName()
	s.OrganizationId = dto.GetOrganizationId()
	if v, ok := dto.GetSnapshotOk(); ok {
		s.Snapshot = v
	}
	s.User = dto.GetUser()
	s.Labels = dto.GetLabels()
	s.Public = dto.GetPublic()
	s.Target = dto.GetTarget()
	s.Cpu = dto.GetCpu()
	s.Gpu = dto.GetGpu()
	s.Spot = dto.GetSpot()
	if v, ok := dto.GetSpotEvictedAtOk(); ok {
		s.SpotEvictedAt = v
	}
	if v, ok := dto.GetQueueTimeoutOk(); ok && v != nil {
		queueTimeout := int(*v)
		s.QueueTimeout = &queueTimeout
	} else {
		s.QueueTimeout = nil
	}
	if v, ok := dto.GetQueueTimedOutAtOk(); ok {
		s.QueueTimedOutAt = v
	} else {
		s.QueueTimedOutAt = nil
	}
	s.Memory = dto.GetMemory()
	s.Disk = dto.GetDisk()
	s.ToolboxProxyUrl = dto.GetToolboxProxyUrl()
	if v, ok := dto.GetErrorReasonOk(); ok {
		s.ErrorReason = v
	}
	if v, ok := dto.GetRecoverableOk(); ok {
		s.Recoverable = v
	}
	if v, ok := dto.GetBackupStateOk(); ok {
		s.BackupState = v
	}
	if v, ok := dto.GetAutoStopIntervalOk(); ok && v != nil {
		s.AutoStopInterval = int(*v)
	}
	if v, ok := dto.GetAutoPauseIntervalOk(); ok && v != nil {
		s.AutoPauseInterval = int(*v)
	}
	if v, ok := dto.GetAutoArchiveIntervalOk(); ok && v != nil {
		s.AutoArchiveInterval = int(*v)
	}
	if v, ok := dto.GetAutoDeleteIntervalOk(); ok && v != nil {
		s.AutoDeleteInterval = int(*v)
	}
	if v, ok := dto.GetCreatedAtOk(); ok {
		s.CreatedAt = v
	}
	if v, ok := dto.GetUpdatedAtOk(); ok {
		s.UpdatedAt = v
	}
	if v, ok := dto.GetLastActivityAtOk(); ok {
		s.LastActivityAt = v
	}
	autoDestroyAt, _ := dto.GetAutoDestroyAtOk()
	s.AutoDestroyAt = autoDestroyAt
	// Assigned unconditionally so values are cleared when the field disappears
	// from the DTO on refresh (e.g. WarmPoolId once the sandbox is claimed).
	warmPoolId, _ := dto.GetWarmPoolIdOk()
	s.WarmPoolId = warmPoolId
	gpuType, _ := dto.GetGpuTypeOk()
	s.GpuType = gpuType
	desiredState, _ := dto.GetDesiredStateOk()
	s.DesiredState = desiredState
	daemonVersion, _ := dto.GetDaemonVersionOk()
	s.DaemonVersion = daemonVersion

	// Fields only present on the full apiclient.Sandbox DTO (not returned by
	// the list endpoint).  SandboxClass is set here because its wire type
	// differs between the two DTOs (*string vs *SandboxClass).
	if full, ok := dto.(*apiclient.Sandbox); ok {
		s.Env = full.Env
		s.NetworkBlockAll = &full.NetworkBlockAll
		kvm := full.Kvm
		s.Kvm = &kvm
		s.NetworkAllowList = full.NetworkAllowList
		s.DomainAllowList = full.DomainAllowList
		s.OutboundProxyUrl = full.OutboundProxyUrl
		s.Volumes = full.Volumes
		s.BuildInfo = full.BuildInfo
		s.BackupCreatedAt = full.BackupCreatedAt
		s.OtelEndpointOverride = full.OtelEndpointOverride
		if full.SandboxClass != nil {
			c := apiclient.SandboxClass(*full.SandboxClass)
			s.SandboxClass = &c
		} else {
			s.SandboxClass = nil
		}
	} else if listItem, ok := dto.(*apiclient.SandboxListItem); ok {
		s.SandboxClass = listItem.SandboxClass
	}
}

// waitSubscription is the event subscription held by a single waitForState
// call. Sandboxes only subscribe to state events while a wait is running.
type waitSubscription struct {
	sandbox *Sandbox
	subID   string

	// Set by subscribeForOperation: whether events could reach the wait when the
	// subscription was taken, and the state-event count at that point.
	liveBeforeRequest        bool
	stateEventsBeforeRequest uint64
	// A reconnect since loses the events emitted while the socket was down.
	connectionEpochBeforeRequest uint64
	// retaken is set when ensure had to subscribe again because the
	// subscription expired: events in the gap went nowhere.
	retaken bool
}

func (s *Sandbox) subscribeForWait() *waitSubscription {
	w := &waitSubscription{sandbox: s}
	w.ensure()
	return w
}

// subscribeForOperation takes the subscription of the wait that follows an
// operation: before its request, or right after it for a new sandbox (fork).
// Every later state change arrives as an event, so the wait can skip its first
// read. Hand it to waitForStateWith; close it if the wait never starts.
func (s *Sandbox) subscribeForOperation() *waitSubscription {
	// Snapshot before subscribing: an event delivered once the subscription
	// exists may apply its state after the operation's response, so it must
	// change the count. Likewise a reconnect from then on must change the epoch.
	stateEvents := s.stateEvents.Load()
	connectionEpoch := s.subscriptionManager.ConnectionEpoch()
	w := s.subscribeForWait()
	w.stateEventsBeforeRequest = stateEvents
	w.connectionEpochBeforeRequest = connectionEpoch
	w.liveBeforeRequest = w.subID != "" && s.subscriptionManager.IsEventBacked(s.ID)
	return w
}

// hasFreshState reports whether an operation's response carries the sandbox's
// state after the operation. Older servers return no body, or one without a
// state; neither may stand in for a read.
func hasFreshState(resp *apiclient.Sandbox) bool {
	return resp != nil && resp.GetState() != ""
}

// applyOperationResponse applies an operation's response that carries a state,
// and otherwise makes sub's wait read first, as for an empty body.
func (s *Sandbox) applyOperationResponse(resp *apiclient.Sandbox, sub *waitSubscription) {
	if !hasFreshState(resp) {
		sub.requireFirstRead()
		return
	}
	s.updateFromAPIResponse(resp)
}

// requireFirstRead is for operations that returned no sandbox: the cached state
// is not the one after the request.
func (w *waitSubscription) requireFirstRead() {
	w.liveBeforeRequest = false
}

// canSkipFirstRead: the cached state is the operation's response and every
// later change arrives as an event. An event that arrived meanwhile may be newer
// than the response that overwrote it, and a reconnect or an expired (re-taken)
// subscription meanwhile may have lost events, so each forces the read.
func (w *waitSubscription) canSkipFirstRead() bool {
	return w.liveBeforeRequest &&
		w.pollMode() == waitPollEventBacked &&
		!w.retaken &&
		w.sandbox.subscriptionManager.ConnectionEpoch() == w.connectionEpochBeforeRequest &&
		w.sandbox.stateEvents.Load() == w.stateEventsBeforeRequest
}

// ensure keeps the subscription alive (refreshing its TTL), re-subscribing if
// it lapsed, and reports whether one is held.
func (w *waitSubscription) ensure() bool {
	manager := w.sandbox.subscriptionManager
	if manager == nil {
		return false
	}
	if w.subID != "" {
		if manager.Refresh(w.subID) {
			return true
		}
		w.retaken = true
	}
	w.subID = subscribeStateEvents(manager, w.sandbox.ID, w.sandbox.handleEvent)
	return w.subID != ""
}

// waitPollMode is how a wait can currently learn about state changes; it
// selects the poll cadence.
type waitPollMode int

const (
	waitPollUnsubscribed waitPollMode = iota
	waitPollSubscribed
	waitPollEventBacked
)

// pollMode runs before every scheduled poll, so it also keeps the subscription
// from expiring during long waits.
func (w *waitSubscription) pollMode() waitPollMode {
	if !w.ensure() {
		return waitPollUnsubscribed
	}
	if w.sandbox.subscriptionManager.IsEventBacked(w.sandbox.ID) {
		return waitPollEventBacked
	}
	return waitPollSubscribed
}

func (w *waitSubscription) close() {
	if w == nil {
		return
	}
	if w.subID != "" && w.sandbox.subscriptionManager != nil {
		w.sandbox.subscriptionManager.Unsubscribe(w.subID)
	}
	w.subID = ""
}

// nextWaitForStatePollInterval returns the next poll interval for a wait that
// is not receiving state events: fast at first, then backing off.
func nextWaitForStatePollInterval(current time.Duration, elapsed time.Duration) time.Duration {
	if elapsed <= waitForStatePollingBackoffDelay {
		return current
	}

	next := time.Duration(float64(current) * waitForStatePollingBackoffFactor)
	if next > waitForStatePollingBackoffMax {
		return waitForStatePollingBackoffMax
	}

	return next
}

// waitPollSchedule is the poll cadence of one wait.
type waitPollSchedule struct {
	// fast is the cadence without a subscription, used as is.
	fast time.Duration
	// fallback is the next fallback interval, before jitter.
	fallback time.Duration
}

func newWaitPollSchedule() *waitPollSchedule {
	return &waitPollSchedule{fast: waitForStatePollingInitialInterval, fallback: waitForStateFallbackPollInterval}
}

// next returns the delay before the next poll in mode. A subscribed wait
// without events backs off from 1 s to 10 s; while event-backed it polls every
// 5 s, and its backoff starts over.
func (p *waitPollSchedule) next(mode waitPollMode) time.Duration {
	switch mode {
	case waitPollEventBacked:
		p.fallback = waitForStateFallbackPollInterval
		return jitterWaitForStatePollInterval(waitForStateEventBackedPollInterval)
	case waitPollSubscribed:
		delay := jitterWaitForStatePollInterval(p.fallback)
		p.fallback = min(time.Duration(float64(p.fallback)*waitForStateFallbackPollGrowth), waitForStateFallbackPollMaxInterval)
		return delay
	case waitPollUnsubscribed:
		return p.fast
	}
	return p.fast
}

// nextRateLimited returns the delay after a rate limit or gateway error:
// no sooner than the mode's interval, the current fallback interval or the
// server's Retry-After, and the fallback backoff advances one step, so repeated
// failures back off even without a subscription. When Retry-After decides, it gets
// up to 20 % more, so waits that got the same header do not retry together.
func (p *waitPollSchedule) nextRateLimited(mode waitPollMode, retryAfter time.Duration) time.Duration {
	fallback := p.fallback
	delay := p.next(mode)
	if mode != waitPollSubscribed {
		delay = max(delay, jitterWaitForStatePollInterval(fallback))
	}
	p.fallback = min(time.Duration(float64(fallback)*waitForStateFallbackPollGrowth), waitForStateFallbackPollMaxInterval)
	if retryAfter > delay {
		delay = time.Duration(math.Round(float64(retryAfter) * (1 + waitForStatePollJitter*waitForStatePollRandom())))
	}
	return delay
}

// pollRetryAfter reports whether a state read should be retried and the delay its
// Retry-After header asks for: whole seconds or an HTTP date, capped at
// waitForStateMaxRetryAfter; 0 when absent, negative or unparseable.
func pollRetryAfter(err error) (time.Duration, bool) {
	var de *errors.DaytonaError
	if !stderrors.As(err, &de) {
		return 0, false
	}
	switch de.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return parseRetryAfter(de.Headers.Get("Retry-After")), true
	default:
		return 0, false
	}
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	var delay time.Duration
	if seconds, convErr := strconv.ParseInt(value, 10, 64); convErr == nil {
		if seconds <= 0 {
			return 0
		}
		delay = time.Duration(min(seconds, int64(waitForStateMaxRetryAfter/time.Second))) * time.Second
	} else if stderrors.Is(convErr, strconv.ErrRange) && !strings.HasPrefix(value, "-") {
		delay = waitForStateMaxRetryAfter
	} else if at, parseErr := http.ParseTime(value); parseErr == nil {
		delay = time.Until(at)
	}
	return min(max(delay, 0), waitForStateMaxRetryAfter)
}

func jitterWaitForStatePollInterval(interval time.Duration) time.Duration {
	factor := 1 + waitForStatePollJitter*(2*waitForStatePollRandom()-1)
	return time.Duration(math.Round(float64(interval) * factor))
}

func (s *Sandbox) handleEvent(event common.SandboxEvent) {
	switch event.Type {
	case common.SandboxEventStateUpdated:
		if event.StateEvent != nil {
			s.stateEvents.Add(1)
			s.mu.Lock()
			// Set before the state: a wait that ends on an error state reports this reason.
			s.ErrorReason = event.StateEvent.Sandbox.ErrorReason
			s.applyStateLocked(event.StateEvent.NewState)
			s.mu.Unlock()
		}
	case common.SandboxEventSubscriptionRejected:
		s.mu.RLock()
		defer s.mu.RUnlock()
		for _, waiter := range s.rejectionWaiters {
			select {
			case waiter <- struct{}{}:
			default:
			}
		}
	}
}

// stateUpdate is a state change as seen by a waiting call, with the error reason that came with it.
type stateUpdate struct {
	state       apiclient.SandboxState
	errorReason *string
}

// stateWaiter delivers state updates to a waiting call. After an update that ends the wait is queued, later updates
// are not sent: a refresh still in flight may apply an older state after it and must not replace it.
type stateWaiter struct {
	ch    chan stateUpdate
	ends  func(apiclient.SandboxState) bool
	ended bool
}

// readErrorReason reads the sandbox once for the error reason of a wait that
// ended on an error-state event without one; nil if the read fails.
func (s *Sandbox) readErrorReason(ctx context.Context) *string {
	if err := s.refreshDataSafe(ctx); err != nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ErrorReason
}

// errorStateError reports a wait that ended in an error state.
func errorStateError(state apiclient.SandboxState, errorReason *string) error {
	reason := ""
	if errorReason != nil {
		reason = *errorReason
	}
	return fmt.Errorf("sandbox entered error state: %s, error reason: %s", state, reason)
}

// currentState returns the current sandbox state under a read lock.
// Use this instead of reading s.State directly when the read may race
// with the websocket dispatcher or RefreshData (which write under s.mu).
func (s *Sandbox) currentState() apiclient.SandboxState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.State
}

func (s *Sandbox) applyState(newState apiclient.SandboxState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applyStateLocked(newState)
}

func (s *Sandbox) applyStateLocked(newState apiclient.SandboxState) {

	if newState == s.State {
		return
	}

	s.State = newState
	update := stateUpdate{state: newState, errorReason: s.ErrorReason}

	for _, waiter := range s.stateWaiters {
		if waiter.ended {
			continue
		}
		waiter.ended = waiter.ends(newState)
		select {
		case waiter.ch <- update:
		default:
			select {
			case <-waiter.ch:
			default:
			}
			select {
			case waiter.ch <- update:
			default:
			}
		}
	}
}

// updateFromAPIResponse updates sandbox fields from an API sandbox response.
func (s *Sandbox) updateFromAPIResponse(resp *apiclient.Sandbox) {
	if resp == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	newProxyURL := resp.GetToolboxProxyUrl()
	if newProxyURL != "" && newProxyURL != s.ToolboxProxyUrl && s.ToolboxClient != nil {
		toolboxURL := fmt.Sprintf("%s/%s", strings.TrimRight(newProxyURL, "/"), s.ID)
		cfg := s.ToolboxClient.GetConfig()
		newServerURL := fmt.Sprintf("%s://%s%s", common.ExtractScheme(toolboxURL), common.ExtractHost(toolboxURL), common.ExtractPath(toolboxURL))
		if len(cfg.Servers) == 0 || cfg.Servers[0].URL != newServerURL {
			cfg.Host = common.ExtractHost(toolboxURL)
			cfg.Scheme = common.ExtractScheme(toolboxURL)
			cfg.Servers = toolbox.ServerConfigurations{{URL: newServerURL}}
		}
		if s.client != nil {
			cfg.HTTPClient = s.client.toolboxHTTPClient(newProxyURL)
		}
	}

	s.populateFromDTO(resp)
	s.applyStateLocked(resp.GetState())
}

func (s *Sandbox) waitForState(
	ctx context.Context,
	targetStates []apiclient.SandboxState,
	errorStates []apiclient.SandboxState,
	safeRefresh bool,
) error {
	return s.waitForStateWith(ctx, targetStates, errorStates, safeRefresh, nil)
}

// waitForStateWith is waitForState for an operation that took its subscription
// with subscribeForOperation (sub; nil takes one here). It owns sub and
// releases it on every exit.
func (s *Sandbox) waitForStateWith(
	ctx context.Context,
	targetStates []apiclient.SandboxState,
	errorStates []apiclient.SandboxState,
	safeRefresh bool,
	sub *waitSubscription,
) error {
	defer func() { sub.close() }()

	waiter := &stateWaiter{
		ch: make(chan stateUpdate, 1),
		ends: func(st apiclient.SandboxState) bool {
			return containsSandboxState(targetStates, st) || containsSandboxState(errorStates, st)
		},
	}
	stateCh := waiter.ch
	rejectedCh := make(chan struct{}, 1)
	s.mu.Lock()
	s.stateWaiters = append(s.stateWaiters, waiter)
	s.rejectionWaiters = append(s.rejectionWaiters, rejectedCh)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		for i, w := range s.stateWaiters {
			if w == waiter {
				s.stateWaiters = append(s.stateWaiters[:i], s.stateWaiters[i+1:]...)
				break
			}
		}
		for i, waiter := range s.rejectionWaiters {
			if waiter == rejectedCh {
				s.rejectionWaiters = append(s.rejectionWaiters[:i], s.rejectionWaiters[i+1:]...)
				break
			}
		}
	}()

	// Fast-path only on cached *target* states (parity with main's pre-check).
	// Cached error states are deliberately NOT evaluated here — main always
	// refreshed before failing, so a stale ERROR must survive one refresh.
	s.mu.RLock()
	currentState := s.State
	s.mu.RUnlock()

	if containsSandboxState(targetStates, currentState) {
		return nil
	}
	if err := s.destroyedLifecycleError(targetStates); err != nil {
		return err
	}

	// State events are subscribed only for the duration of the wait, and before
	// the first refresh so no transition after it is missed.
	skipFirstRead := false
	if sub == nil {
		sub = s.subscribeForWait()
	} else {
		// An error or unexpected destroyed response is read again at once, so it
		// fails as fast as before instead of at the first poll.
		failing := containsSandboxState(errorStates, currentState) ||
			(currentState == apiclient.SANDBOXSTATE_DESTROYED && !containsSandboxState(targetStates, currentState))
		skipFirstRead = !failing && sub.canSkipFirstRead()
	}

	evaluate := func() (done bool, err error) {
		s.mu.RLock()
		st, reason := s.State, s.ErrorReason
		s.mu.RUnlock()
		if containsSandboxState(targetStates, st) {
			return true, nil
		}
		if err := s.destroyedLifecycleError(targetStates); err != nil {
			return true, err
		}
		if containsSandboxState(errorStates, st) {
			return true, errorStateError(st, reason)
		}
		return false, nil
	}
	refresh := func(rctx context.Context) (done bool, err error) {
		if safeRefresh {
			if rerr := s.refreshDataSafe(rctx); rerr != nil {
				return false, rerr
			}
		} else {
			if rerr := s.doRefreshData(rctx); rerr != nil {
				return false, rerr
			}
		}
		return evaluate()
	}

	// Rate limits and gateway errors confirm no state. Back off before polling again.
	schedule := newWaitPollSchedule()
	var retryAfter time.Duration
	retry := false
	poll := func() (done bool, err error) {
		done, err = refresh(ctx)
		// A rejection that arrived during this read needs no read of its own:
		// this one covers it, and the next interval, chosen now, is the fallback.
		select {
		case <-rejectedCh:
		default:
		}
		retryAfter, retry = pollRetryAfter(err)
		if retry {
			return false, nil
		}
		return done, err
	}
	nextPoll := func() time.Duration {
		if retry {
			return schedule.nextRateLimited(sub.pollMode(), retryAfter)
		}
		return waitForStateNextPoll(schedule, sub.pollMode())
	}

	// First poll runs immediately (main refreshed at t=0 before any wait),
	// unless the operation's response stands in for it.
	if skipFirstRead {
		if done, err := evaluate(); done || err != nil {
			return err
		}
	} else if done, err := poll(); done || err != nil {
		return err
	}

	pollTimer := time.NewTimer(nextPoll())
	defer pollTimer.Stop()
	startTime := time.Now()

	for {
		select {
		case <-ctx.Done():
			// Parity with main: complete one final refresh-then-evaluate before
			// returning a timeout error, so a clamped/short timeout still
			// observes the latest state.
			finalCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			done, err := refresh(finalCtx)
			cancel()
			if done {
				return err
			}
			return ctx.Err()
		case update := <-stateCh:
			newState := update.state
			if newState == apiclient.SANDBOXSTATE_DESTROYED {
				if err := s.destroyedLifecycleError(targetStates); err != nil {
					return err
				}
			}
			if containsSandboxState(errorStates, newState) {
				reason := update.errorReason
				if reason == nil {
					// The event carried no reason: read it once before failing.
					reason = s.readErrorReason(ctx)
				}
				return errorStateError(newState, reason)
			}
			if containsSandboxState(targetStates, newState) {
				return nil
			}
		case <-rejectedCh:
			// No events will come and no read is in flight: read now, then poll at
			// the fallback cadence.
			pollTimer.Stop()
			if done, err := poll(); done || err != nil {
				return err
			}
			pollTimer.Reset(nextPoll())
		case <-pollTimer.C:
			if done, err := poll(); done || err != nil {
				return err
			}

			schedule.fast = nextWaitForStatePollInterval(schedule.fast, time.Since(startTime))
			pollTimer.Reset(nextPoll())
		}
	}
}

func (s *Sandbox) destroyedLifecycleError(targetStates []apiclient.SandboxState) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.State != apiclient.SANDBOXSTATE_DESTROYED || containsSandboxState(targetStates, apiclient.SANDBOXSTATE_DESTROYED) {
		return nil
	}

	if s.QueueTimedOutAt != nil {
		if s.QueueTimeout != nil {
			return errors.NewQueueTimeoutError(fmt.Sprintf("Sandbox %s was destroyed after waiting %d %s for a runner (queue timed out at %s)", s.ID, *s.QueueTimeout, minutesLabel(*s.QueueTimeout), *s.QueueTimedOutAt))
		}
		return errors.NewQueueTimeoutError(fmt.Sprintf("Sandbox %s was destroyed after waiting for a runner (queue timed out at %s)", s.ID, *s.QueueTimedOutAt))
	}

	if s.SpotEvictedAt != nil {
		return errors.NewSpotEvictedError(fmt.Sprintf("Sandbox %s was evicted by spot preemption at %s", s.ID, *s.SpotEvictedAt))
	}

	return nil
}

func (s *Sandbox) refreshDataSafe(ctx context.Context) error {
	refreshErr := s.doRefreshData(ctx)
	if refreshErr == nil {
		return nil
	}

	if stderrors.Is(refreshErr, errors.ErrNotFound) {
		s.applyState(apiclient.SANDBOXSTATE_DESTROYED)
		return nil
	}

	return refreshErr
}

// waitFailureCause picks the error a "<operation> failed" wrapper should expose
// through Unwrap: only the transport cause of a refresh that got no HTTP
// response (a *DaytonaError with StatusCode 0). API errors and local wait
// errors (such as "sandbox entered error state") expose nothing, so errors.Is
// on the wrapper never newly matches the inner error's sentinels (ErrNotFound,
// ErrInternalServer, ...).
func waitFailureCause(err error) error {
	var de *errors.DaytonaError
	if !stderrors.As(err, &de) || de.StatusCode != 0 {
		return nil
	}
	return de.Err
}

func minutesLabel(minutes int) string {
	if minutes == 1 {
		return "minute"
	}
	return "minutes"
}

func containsSandboxState(states []apiclient.SandboxState, state apiclient.SandboxState) bool {
	for _, candidate := range states {
		if candidate == state {
			return true
		}
	}

	return false
}

// RefreshData refreshes the sandbox data from the API.
//
// This updates all sandbox fields from the server, including those not
// populated by [Client.List] (Env, NetworkBlockAll, NetworkAllowList, DomainAllowList,
// OutboundProxyUrl, Volumes, BuildInfo, BackupCreatedAt).
//
// Example:
//
//	err := sandbox.RefreshData(ctx)
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("Current state: %s\n", sandbox.State)
func (s *Sandbox) RefreshData(ctx context.Context) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "RefreshData", func(ctx context.Context) error {
		return s.doRefreshData(ctx)
	})
}

func (s *Sandbox) doRefreshData(ctx context.Context) error {
	authCtx := s.client.getAuthContext(ctx)
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.GetSandbox(authCtx, s.ID).Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	s.updateFromAPIResponse(sandboxResp)
	return nil
}

func (s *Sandbox) ensureSigningKey(ctx context.Context) (string, error) {
	s.signingKeyMu.Lock()
	if s.signingKey != "" && time.Since(s.signingKeyFetchedAt) <= signingKeyCacheTTL {
		key := s.signingKey
		s.signingKeyMu.Unlock()
		return key, nil
	}
	s.signingKeyMu.Unlock()

	authCtx := s.client.getAuthContext(ctx)
	key, httpResp, err := s.client.apiClient.SandboxAPI.GetSandboxSigningKey(authCtx, s.ID).Execute()
	if err != nil {
		return "", errors.ConvertAPIError(err, httpResp)
	}

	s.signingKeyMu.Lock()
	s.signingKey = key
	s.signingKeyFetchedAt = time.Now()
	s.signingKeyMu.Unlock()

	return key, nil
}

// GetUserHomeDir returns the user's home directory path in the sandbox.
//
// Example:
//
//	homeDir, err := sandbox.GetUserHomeDir(ctx)
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("Home directory: %s\n", homeDir) // e.g., "/home/daytona"
func (s *Sandbox) GetUserHomeDir(ctx context.Context) (string, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "GetUserHomeDir", func(ctx context.Context) (string, error) {
		resp, httpResp, err := s.ToolboxClient.InfoAPI.GetUserHomeDir(ctx).Execute()
		if err != nil {
			return "", errors.ConvertToolboxError(err, httpResp)
		}

		return resp.GetDir(), nil
	})
}

// GetMetricsLatest returns the most recent resource usage sample directly from the sandbox daemon.
//
// Unlike GetMetrics, which returns aggregated historical samples, this returns the single
// current reading without going through the telemetry backend, so it is the reliable call
// for the current CPU, memory and disk usage of a running sandbox.
//
// Example:
//
//	m, err := sandbox.GetMetricsLatest(ctx)
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("CPU: %.1f%%\n", m.CPUUsedPct)
func (s *Sandbox) GetMetricsLatest(ctx context.Context) (SandboxMetrics, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "GetMetricsLatest", func(ctx context.Context) (SandboxMetrics, error) {
		resp, httpResp, err := s.ToolboxClient.SystemAPI.GetSystemMetrics(ctx).Execute()
		if err != nil {
			return SandboxMetrics{}, errors.ConvertToolboxError(err, httpResp)
		}

		return sandboxMetricsFromSystemMetrics(resp), nil
	})
}

// GetMetrics returns historical time-series resource usage metrics for the sandbox.
//
// A nil start defaults to the sandbox creation time; a nil end defaults to the
// current time. Samples are returned ordered ascending by timestamp.
//
// When the deployment runs a dedicated Analytics API, metrics are fetched from
// it directly; otherwise they are fetched through the control-plane telemetry
// proxy. For the current usage of a running sandbox, use GetMetricsLatest,
// which reads the live sample from the sandbox daemon and does not go through
// the Analytics API.
//
// An error matching errors.ErrNotFound means the sandbox was not found, for
// example because it has been deleted; retrying does not help. An error
// matching errors.ErrRateLimit means the request was rate limited, for example
// its access check on a burst of first calls across many sandboxes; retry after
// the delay in the error's Retry-After header. An error matching
// errors.ErrAuthentication means the API key or token was not accepted.
//
// Example:
//
//	samples, err := sandbox.GetMetrics(ctx, nil, nil)
//	if err != nil {
//	    return err
//	}
//	for _, m := range samples {
//	    fmt.Printf("%s CPU: %.1f%%\n", m.Timestamp.Format(time.RFC3339), m.CPUUsedPct)
//	}
func (s *Sandbox) GetMetrics(ctx context.Context, start, end *time.Time) ([]SandboxMetrics, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "GetMetrics", func(ctx context.Context) ([]SandboxMetrics, error) {
		to := time.Now()
		if end != nil {
			to = *end
		}
		from := to
		if start != nil {
			from = *start
		} else if s.CreatedAt != nil {
			if parsed, perr := time.Parse(time.RFC3339, *s.CreatedAt); perr == nil {
				from = parsed
			}
		}

		analyticsURL, err := s.client.getAnalyticsAPIURL(ctx)
		if err != nil {
			return nil, err
		}

		if analyticsURL != "" {
			if !apiSuppliedURLAllowed(analyticsURL, s.client.apiURL) {
				return nil, errors.NewDaytonaError(refusedAnalyticsURL, 0, nil)
			}
			points, httpResp, err := s.getAnalyticsMetrics(ctx, analyticsURL, from, to)
			if err != nil {
				return nil, errors.ConvertAnalyticsError(err, httpResp)
			}
			return pivotSandboxMetricPoints(points), nil
		}

		resp, httpResp, err := s.client.apiClient.SandboxAPI.
			GetSandboxMetrics(s.client.getAuthContext(ctx), s.ID).
			From(from).To(to).MetricNames(sandboxMetricNames).
			Execute()
		if err != nil {
			return nil, errors.ConvertAPIError(err, httpResp)
		}

		return pivotSandboxMetrics(resp.GetSeries()), nil
	})
}

func (s *Sandbox) getAnalyticsMetrics(
	ctx context.Context, analyticsURL string, from, to time.Time,
) ([]analyticsclient.ModelsMetricPoint, *http.Response, error) {
	cfg := analyticsclient.NewConfiguration()
	cfg.Servers = analyticsclient.ServerConfigurations{{URL: analyticsURL}}
	cfg.HTTPClient = s.client.httpClient

	token := s.client.apiKey
	if token == "" {
		token = s.client.jwtToken
	}
	authCtx := context.WithValue(ctx, analyticsclient.ContextAPIKeys, map[string]analyticsclient.APIKey{
		"Bearer": {Key: token, Prefix: "Bearer"},
	})

	return analyticsclient.NewAPIClient(cfg).TelemetryAPI.
		OrganizationOrganizationIdSandboxSandboxIdTelemetryMetricsGet(authCtx, s.OrganizationId, s.ID).
		From(from.Format(time.RFC3339)).To(to.Format(time.RFC3339)).
		MetricNames(strings.Join(sandboxMetricNames, ",")).
		Execute()
}

// SandboxMetrics is a single point-in-time sample of historical sandbox resource usage.
type SandboxMetrics struct {
	CPUCount   int32
	CPUUsedPct float64
	DiskTotal  int64
	DiskUsed   int64
	MemTotal   int64
	MemUsed    int64
	MemCache   int64
	Timestamp  time.Time
}

var sandboxMetricFieldByName = map[string]func(*SandboxMetrics, float64){
	"daytona.sandbox.cpu.utilization":  func(m *SandboxMetrics, v float64) { m.CPUUsedPct = v },
	"daytona.sandbox.cpu.limit":        func(m *SandboxMetrics, v float64) { m.CPUCount = int32(v) },
	"daytona.sandbox.memory.usage":     func(m *SandboxMetrics, v float64) { m.MemUsed = int64(v) },
	"daytona.sandbox.memory.limit":     func(m *SandboxMetrics, v float64) { m.MemTotal = int64(v) },
	"daytona.sandbox.memory.cache":     func(m *SandboxMetrics, v float64) { m.MemCache = int64(v) },
	"daytona.sandbox.filesystem.usage": func(m *SandboxMetrics, v float64) { m.DiskUsed = int64(v) },
	"daytona.sandbox.filesystem.total": func(m *SandboxMetrics, v float64) { m.DiskTotal = int64(v) },
}

var sandboxMetricNames = func() []string {
	names := make([]string, 0, len(sandboxMetricFieldByName))
	for name := range sandboxMetricFieldByName {
		names = append(names, name)
	}
	return names
}()

func buildSandboxMetricsFromBuckets(buckets map[string]*SandboxMetrics) []SandboxMetrics {
	timestamps := make([]string, 0, len(buckets))
	for ts := range buckets {
		timestamps = append(timestamps, ts)
	}
	sort.Strings(timestamps)

	result := make([]SandboxMetrics, 0, len(timestamps))
	for _, ts := range timestamps {
		m := buckets[ts]
		if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
			m.Timestamp = parsed
		}
		result = append(result, *m)
	}
	return result
}

func addMetricPoint(buckets map[string]*SandboxMetrics, name, timestamp string, value float64) {
	setter, ok := sandboxMetricFieldByName[name]
	if !ok || timestamp == "" {
		return
	}
	m, exists := buckets[timestamp]
	if !exists {
		m = &SandboxMetrics{}
		buckets[timestamp] = m
	}
	setter(m, value)
}

func pivotSandboxMetrics(series []apiclient.MetricSeries) []SandboxMetrics {
	buckets := map[string]*SandboxMetrics{}
	for i := range series {
		for _, point := range series[i].GetDataPoints() {
			addMetricPoint(buckets, series[i].GetMetricName(), point.GetTimestamp(), float64(point.GetValue()))
		}
	}
	return buildSandboxMetricsFromBuckets(buckets)
}

func pivotSandboxMetricPoints(points []analyticsclient.ModelsMetricPoint) []SandboxMetrics {
	buckets := map[string]*SandboxMetrics{}
	for i := range points {
		addMetricPoint(buckets, points[i].GetMetricName(), points[i].GetTimestamp(), points[i].GetValue())
	}
	return buildSandboxMetricsFromBuckets(buckets)
}

func sandboxMetricsFromSystemMetrics(m *toolbox.SystemMetrics) SandboxMetrics {
	sm := SandboxMetrics{
		CPUCount:   m.GetCpuCount(),
		CPUUsedPct: m.GetCpuUsedPct(),
		DiskTotal:  m.GetDiskTotal(),
		DiskUsed:   m.GetDiskUsed(),
		MemTotal:   m.GetMemTotal(),
		MemUsed:    m.GetMemUsed(),
		MemCache:   m.GetMemCache(),
	}
	sm.Timestamp = time.Now().UTC()
	if parsed, err := time.Parse(time.RFC3339, m.GetTimestamp()); err == nil {
		sm.Timestamp = parsed
	}
	return sm
}

// GetWorkingDir returns the current working directory in the sandbox.
//
// Example:
//
//	workDir, err := sandbox.GetWorkingDir(ctx)
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("Working directory: %s\n", workDir)
func (s *Sandbox) GetWorkingDir(ctx context.Context) (string, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "GetWorkingDir", func(ctx context.Context) (string, error) {
		resp, httpResp, err := s.ToolboxClient.InfoAPI.GetWorkDir(ctx).Execute()
		if err != nil {
			return "", errors.ConvertToolboxError(err, httpResp)
		}

		return resp.GetDir(), nil
	})
}

// CreateLspServer creates a Language Server Protocol (LSP) server scoped to a
// language and project path within the sandbox.
//
// The returned [LspServerService] must be started with [LspServerService.Start]
// before use, and stopped with [LspServerService.Stop] when finished.
//
// Example:
//
//	lsp := sandbox.CreateLspServer(types.LspLanguagePython, "/home/user/project")
//	if err := lsp.Start(ctx); err != nil {
//	    return err
//	}
//	defer lsp.Stop(ctx)
func (s *Sandbox) CreateLspServer(languageID types.LspLanguageID, pathToProject string) *LspServerService {
	return NewLspServerService(s.ToolboxClient, languageID, pathToProject, s.otel)
}

// Start starts the sandbox with a default timeout of 60 seconds.
//
// If the sandbox is already running, this is a no-op.
// Resuming a Windows or Linux VM Sandbox can take minutes, longer than the
// 60-second default. Use [Sandbox.StartWithTimeout] with a longer timeout for VMs.
//
// Example:
//
//	err := sandbox.Start(ctx)
//	if err != nil {
//	    return err
//	}
//	// Sandbox is now running
func (s *Sandbox) Start(ctx context.Context) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "Start", func(ctx context.Context) error {
		return s.StartWithTimeout(ctx, 60*time.Second)
	})
}

// StartWithTimeout starts the sandbox with a custom timeout.
//
// The method blocks until the sandbox reaches the "started" state or the timeout
// is exceeded. 0 means no timeout. Resuming a Windows or Linux VM Sandbox can
// take minutes, so pass a longer timeout than the 60-second default of [Sandbox.Start].
//
// Example:
//
//	// VM Sandboxes can take minutes to resume.
//	err := sandbox.StartWithTimeout(ctx, 5*time.Minute)
//	if err != nil {
//	    return err
//	}
func (s *Sandbox) StartWithTimeout(ctx context.Context, timeout time.Duration) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "StartWithTimeout", func(ctx context.Context) error {
		return s.doStartWithTimeout(ctx, timeout)
	})
}

func (s *Sandbox) doStartWithTimeout(ctx context.Context, timeout time.Duration) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	authCtx := s.client.getAuthContext(ctx)
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.StartSandbox(authCtx, s.ID).Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}
	s.updateFromAPIResponse(sandboxResp)

	return s.WaitForStart(ctx, timeout)
}

// Stop stops the sandbox with a default timeout of 60 seconds.
//
// Stopping a sandbox preserves its state. Use [Sandbox.Start] to resume.
// For custom timeout or force stop, use [Sandbox.StopWithTimeout].
//
// Example:
//
//	err := sandbox.Stop(ctx)
func (s *Sandbox) Stop(ctx context.Context) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "Stop", func(ctx context.Context) error {
		return s.StopWithTimeout(ctx, 60*time.Second, false)
	})
}

// StopWithTimeout stops the sandbox with a custom timeout.
//
// The method blocks until the sandbox reaches the "stopped" state or the timeout
// is exceeded. 0 means no timeout.
// Set force to true to use SIGKILL instead of SIGTERM.
//
// Example:
//
//	err := sandbox.StopWithTimeout(ctx, 2*time.Minute, false)
func (s *Sandbox) StopWithTimeout(ctx context.Context, timeout time.Duration, force bool) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "StopWithTimeout", func(ctx context.Context) error {
		return s.doStopWithTimeout(ctx, timeout, force)
	})
}

func (s *Sandbox) doStopWithTimeout(ctx context.Context, timeout time.Duration, force bool) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	authCtx := s.client.getAuthContext(ctx)
	req := s.client.apiClient.SandboxAPI.StopSandbox(authCtx, s.ID)
	if force {
		req = req.Force(force)
	}
	sub := s.subscribeForOperation()
	defer sub.close()
	sandboxResp, httpResp, err := req.Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}
	s.applyOperationResponse(sandboxResp, sub)

	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "WaitForStop", func(ctx context.Context) error {
		return s.doWaitForStop(ctx, timeout, sub)
	})
}

// Delete requests deletion of the sandbox and returns without waiting for it to be destroyed.
// The API call has a default timeout of 60 seconds.
//
// The method returns as soon as the deletion request is accepted, so the
// sandbox can still be returned by [Client.Get] and [Client.List] for a short
// time. Use [Sandbox.DeleteAndWait] to block until the sandbox reaches the
// "destroyed" state.
//
// Example:
//
//	err := sandbox.Delete(ctx)
func (s *Sandbox) Delete(ctx context.Context) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "Delete", func(ctx context.Context) error {
		return s.DeleteWithTimeout(ctx, 60*time.Second)
	})
}

// DeleteWithTimeout requests deletion of the sandbox, with a custom timeout for
// the API call, and returns without waiting for it to be destroyed. 0 means no timeout.
//
// Like [Sandbox.Delete], this returns as soon as the API call completes
// without waiting for the "destroyed" state. Use [Sandbox.DeleteAndWait]
// to block until destruction.
//
// Example:
//
//	err := sandbox.DeleteWithTimeout(ctx, 2*time.Minute)
func (s *Sandbox) DeleteWithTimeout(ctx context.Context, timeout time.Duration) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "DeleteWithTimeout", func(ctx context.Context) error {
		return s.doDeleteWithTimeout(ctx, timeout)
	})
}

func (s *Sandbox) doDeleteWithTimeout(ctx context.Context, timeout time.Duration) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	authCtx := s.client.getAuthContext(ctx)
	_, httpResp, err := s.client.apiClient.SandboxAPI.DeleteSandbox(authCtx, s.ID).Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	return nil
}

// DeleteAndWait deletes the sandbox and blocks until it reaches the "destroyed"
// state or the timeout is exceeded. 0 means no timeout.
//
// Example:
//
//	err := sandbox.DeleteAndWait(ctx, 60*time.Second)
func (s *Sandbox) DeleteAndWait(ctx context.Context, timeout time.Duration) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "DeleteAndWait", func(ctx context.Context) error {
		return s.doDeleteAndWait(ctx, timeout)
	})
}

func (s *Sandbox) doDeleteAndWait(ctx context.Context, timeout time.Duration) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	authCtx := s.client.getAuthContext(ctx)
	sub := s.subscribeForOperation()
	defer sub.close()
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.DeleteSandbox(authCtx, s.ID).Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}
	s.applyOperationResponse(sandboxResp, sub)

	err = s.waitForStateWith(ctx,
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_DESTROYED},
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_ERROR, apiclient.SANDBOXSTATE_BUILD_FAILED},
		true,
		sub,
	)
	if err != nil {
		if stderrors.Is(err, context.DeadlineExceeded) {
			return errors.NewDaytonaTimeoutError(fmt.Sprintf("Sandbox was not destroyed within %s", timeout))
		}
		if stderrors.Is(err, context.Canceled) {
			return err
		}
		return err
	}

	return nil
}

// Archive archives the sandbox, preserving its state in cost-effective storage.
//
// When sandboxes are archived, the entire filesystem state is moved to object
// storage, making it possible to keep sandboxes available for extended periods
// at reduced cost. Use [Sandbox.Start] to unarchive and resume.
//
// Example:
//
//	err := sandbox.Archive(ctx)
//	if err != nil {
//	    return err
//	}
//	// Sandbox is now archived and can be restored later
func (s *Sandbox) Archive(ctx context.Context) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "Archive", func(ctx context.Context) error {
		return s.doArchive(ctx)
	})
}

func (s *Sandbox) doArchive(ctx context.Context) error {
	authCtx := s.client.getAuthContext(ctx)
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.ArchiveSandbox(authCtx, s.ID).Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}
	// Older servers return no body, or one without a state: read the sandbox
	// instead, as the other SDKs do.
	if hasFreshState(sandboxResp) {
		s.updateFromAPIResponse(sandboxResp)
		return nil
	}
	return s.RefreshData(ctx)
}

// WaitForStart waits for the sandbox to reach the "started" state.
//
// This method polls the sandbox state until it's started, encounters an error
// state, or the timeout is exceeded. 0 means no timeout.
//
// Example:
//
//	err := sandbox.WaitForStart(ctx, 2*time.Minute)
//	if err != nil {
//	    return err
//	}
//	// Sandbox is now running
func (s *Sandbox) WaitForStart(ctx context.Context, timeout time.Duration) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "WaitForStart", func(ctx context.Context) error {
		return s.doWaitForStart(ctx, timeout)
	})
}

func (s *Sandbox) doWaitForStart(ctx context.Context, timeout time.Duration) error {
	return s.doWaitForStartWith(ctx, timeout, nil)
}

// doWaitForStartWith waits with sub, a subscription from subscribeForOperation,
// or nil to take one (and read at once: a stand-alone wait's cached state can
// be arbitrarily stale).
func (s *Sandbox) doWaitForStartWith(ctx context.Context, timeout time.Duration, sub *waitSubscription) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	err := s.waitForStateWith(ctx,
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_STARTED},
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_ERROR, apiclient.SANDBOXSTATE_BUILD_FAILED},
		false,
		sub,
	)
	if err != nil {
		if stderrors.Is(err, context.DeadlineExceeded) {
			return errors.NewDaytonaTimeoutError(fmt.Sprintf("Sandbox did not start within %s", timeout))
		}
		if stderrors.Is(err, context.Canceled) {
			return err
		}
		return err
	}
	return nil
}

// WaitForStop waits for the sandbox to reach the "stopped" state.
//
// This method polls the sandbox state until it's stopped or the timeout is exceeded.
// 0 means no timeout.
//
// Example:
//
//	err := sandbox.WaitForStop(ctx, 2*time.Minute)
func (s *Sandbox) WaitForStop(ctx context.Context, timeout time.Duration) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "WaitForStop", func(ctx context.Context) error {
		return s.doWaitForStop(ctx, timeout, nil)
	})
}

// doWaitForStop waits with sub, a subscription from subscribeForOperation, or
// nil to take one.
func (s *Sandbox) doWaitForStop(ctx context.Context, timeout time.Duration, sub *waitSubscription) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	err := s.waitForStateWith(ctx,
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_STOPPED, apiclient.SANDBOXSTATE_DESTROYED},
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_ERROR, apiclient.SANDBOXSTATE_BUILD_FAILED},
		true,
		sub,
	)
	if err != nil {
		if stderrors.Is(err, context.DeadlineExceeded) {
			return errors.NewDaytonaTimeoutError(fmt.Sprintf("Sandbox did not stop within %s", timeout))
		}
		if stderrors.Is(err, context.Canceled) {
			return err
		}
		return err
	}
	return nil
}

// SetLabels sets custom labels on the sandbox.
//
// Labels are key-value pairs that can be used for organization and filtering.
// This replaces all existing labels.
//
// Example:
//
//	err := sandbox.SetLabels(ctx, map[string]string{
//	    "environment": "development",
//	    "team": "backend",
//	    "project": "api-server",
//	})
func (s *Sandbox) SetLabels(ctx context.Context, labels map[string]string) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "SetLabels", func(ctx context.Context) error {
		return s.doSetLabels(ctx, labels)
	})
}

func (s *Sandbox) doSetLabels(ctx context.Context, labels map[string]string) error {
	sandboxLabels := apiclient.SandboxLabels{
		Labels: labels,
	}

	labelsResp, httpResp, err := s.client.apiClient.SandboxAPI.ReplaceLabels(
		s.client.getAuthContext(ctx),
		s.ID,
	).SandboxLabels(sandboxLabels).Execute()

	if err != nil {
		return s.client.handleAPIError(err, httpResp)
	}

	// Older servers return no body; only then is a GET needed.
	if labelsResp == nil {
		return s.RefreshData(ctx)
	}
	s.mu.Lock()
	s.Labels = labelsResp.GetLabels()
	s.mu.Unlock()
	return nil
}

// DownloadURL creates a pre-signed URL for downloading a file from the sandbox.
// The URL works with any HTTP client without auth headers and stays valid across
// sandbox restarts (downloads succeed only while the sandbox is running). The signing
// key is cached locally for up to 15 seconds; if the key was rotated from another
// client, URLs may be rejected until the cache refreshes.
//
//	url, err := sandbox.DownloadURL(ctx, "/home/user/report.pdf", nil)
//	// curl "$url" -o report.pdf
func (s *Sandbox) DownloadURL(ctx context.Context, path string, ttlSeconds *int) (string, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "DownloadURL", func(ctx context.Context) (string, error) {
		// Refused before the signing key is requested.
		if s.ToolboxProxyUrl != "" && s.client != nil && !apiSuppliedURLAllowed(s.ToolboxProxyUrl, s.client.apiURL) {
			return "", errors.NewDaytonaError(refusedToolboxURL, 0, nil)
		}
		signingKey, err := s.ensureSigningKey(ctx)
		if err != nil {
			return "", err
		}

		return buildSignedFileUrl(s.ToolboxProxyUrl, s.ID, "/files/download", "GET", path, signingKey, ttlSeconds)
	})
}

// UploadURL creates a pre-signed URL for uploading a file to the sandbox.
// Send a POST request with the file as multipart/form-data. The URL works with any
// HTTP client without auth headers. The signing key is cached locally for up to
// 15 seconds; if the key was rotated from another client, URLs may be rejected
// until the cache refreshes.
//
//	url, err := sandbox.UploadURL(ctx, "/home/user/data.bin", nil)
//	// curl -X POST -F "file=@local.bin" "$url"
func (s *Sandbox) UploadURL(ctx context.Context, path string, ttlSeconds *int) (string, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "UploadURL", func(ctx context.Context) (string, error) {
		// Refused before the signing key is requested.
		if s.ToolboxProxyUrl != "" && s.client != nil && !apiSuppliedURLAllowed(s.ToolboxProxyUrl, s.client.apiURL) {
			return "", errors.NewDaytonaError(refusedToolboxURL, 0, nil)
		}
		signingKey, err := s.ensureSigningKey(ctx)
		if err != nil {
			return "", err
		}

		return buildSignedFileUrl(s.ToolboxProxyUrl, s.ID, "/files/upload-v2", "POST", path, signingKey, ttlSeconds)
	})
}

// RotateSigningKey rotates the sandbox signing key and invalidates previously signed URLs.
func (s *Sandbox) RotateSigningKey(ctx context.Context) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "RotateSigningKey", func(ctx context.Context) error {
		authCtx := s.client.getAuthContext(ctx)
		key, httpResp, err := s.client.apiClient.SandboxAPI.RotateSigningKey(authCtx, s.ID).Execute()
		if err != nil {
			return errors.ConvertAPIError(err, httpResp)
		}

		s.signingKeyMu.Lock()
		s.signingKey = key
		s.signingKeyFetchedAt = time.Now()
		s.signingKeyMu.Unlock()

		return nil
	})
}

// GetPreviewLink returns a preview link for accessing a port on the sandbox.
//
// The returned PreviewLink contains both the URL and an authentication token.
// For a private sandbox, requests to the URL must authenticate, otherwise they
// are answered with 401 Unauthorized: send the token in the
// "X-Daytona-Preview-Token" request header, or send your Daytona API key as
// "Authorization: Bearer <api key>". To get a URL that works without extra
// headers (for example to open it in a browser or share it), use
// [Sandbox.GetSignedPreviewLink] instead. Public sandboxes need no credentials.
//
// Example:
//
//	preview, err := sandbox.GetPreviewLink(ctx, 3000)
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("URL: %s\nToken: %s\n", preview.URL, preview.Token)
//
//	// Fetch the private preview from outside the sandbox
//	req, err := http.NewRequestWithContext(ctx, http.MethodGet, preview.URL, nil)
//	if err != nil {
//	    return err
//	}
//	req.Header.Set("X-Daytona-Preview-Token", preview.Token)
//	resp, err := http.DefaultClient.Do(req)
//	if err != nil {
//	    return err
//	}
//	defer resp.Body.Close()
func (s *Sandbox) GetPreviewLink(ctx context.Context, port int) (*types.PreviewLink, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "GetPreviewLink", func(ctx context.Context) (*types.PreviewLink, error) {
		result, httpResp, err := s.client.apiClient.SandboxAPI.GetPortPreviewUrl(
			s.client.getAuthContext(ctx),
			s.ID,
			float32(port),
		).Execute()

		if err != nil {
			return nil, s.client.handleAPIError(err, httpResp)
		}

		return &types.PreviewLink{
			URL:   result.GetUrl(),
			Token: result.GetToken(),
		}, nil
	})
}

// GetSignedPreviewLink retrieves a signed preview URL for the sandbox at the
// specified port, valid for up to expiresInSeconds seconds.
//
// The access token is embedded in the returned URL, so it can be used without
// any headers, for example in a browser or by another service. The URL stops
// working when it expires or when it is expired with
// [Sandbox.ExpireSignedPreviewLink].
//
// Example:
//
//	preview, err := sandbox.GetSignedPreviewLink(ctx, 3000, 3600)
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("Sandbox ID: %s\nPort: %d\nURL: %s\nToken: %s\n", preview.SandboxID, preview.Port, preview.URL, preview.Token)
func (s *Sandbox) GetSignedPreviewLink(ctx context.Context, port int, expiresInSeconds int) (*types.SignedPreviewLink, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "GetSignedPreviewLink", func(ctx context.Context) (*types.SignedPreviewLink, error) {
		result, httpResp, err := s.client.apiClient.SandboxAPI.GetSignedPortPreviewUrl(
			s.client.getAuthContext(ctx),
			s.ID,
			int32(port),
		).ExpiresInSeconds(int32(expiresInSeconds)).Execute()

		if err != nil {
			return nil, s.client.handleAPIError(err, httpResp)
		}

		return &types.SignedPreviewLink{
			SandboxID: result.GetSandboxId(),
			Port:      int(result.GetPort()),
			Token:     result.GetToken(),
			URL:       result.GetUrl(),
		}, nil
	})
}

// ExpireSignedPreviewLink expires a previously generated signed preview link.
//
// This invalidates the signed preview link token, preventing any further access.
//
// Example:
//
//	err := sandbox.ExpireSignedPreviewLink(ctx, 3000, "preview-token-to-expire")
//	if err != nil {
//	    return err
//	}
func (s *Sandbox) ExpireSignedPreviewLink(ctx context.Context, port int, token string) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "ExpireSignedPreviewLink", func(ctx context.Context) error {
		httpResp, err := s.client.apiClient.SandboxAPI.ExpireSignedPortPreviewUrl(
			s.client.getAuthContext(ctx),
			s.ID,
			int32(port),
			token,
		).Execute()

		if err != nil {
			return s.client.handleAPIError(err, httpResp)
		}

		return nil
	})
}

// SetPublic sets whether the sandbox's preview URLs are publicly accessible.
//
// When public, preview URLs (see [Sandbox.GetPreviewLink]) can be opened
// without a preview token or API key. When private, every preview request
// must authenticate.
//
// Example:
//
//	if err := sandbox.SetPublic(ctx, true); err != nil {
//	    return err
//	}
func (s *Sandbox) SetPublic(ctx context.Context, isPublic bool) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "SetPublic", func(ctx context.Context) error {
		return s.doSetPublic(ctx, isPublic)
	})
}

func (s *Sandbox) doSetPublic(ctx context.Context, isPublic bool) error {
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.UpdatePublicStatus(
		s.client.getAuthContext(ctx),
		s.ID,
		isPublic,
	).Execute()

	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	s.updateFromAPIResponse(sandboxResp)
	return nil
}

// SetAutoArchiveInterval sets the auto-archive interval in minutes.
//
// The sandbox will be automatically archived after being stopped for this
// many minutes. Set to 0 to disable auto-archiving (sandbox will never
// auto-archive).
//
// Example:
//
//	// Archive after 30 minutes of being stopped
//	interval := 30
//	err := sandbox.SetAutoArchiveInterval(ctx, &interval)
//
//	// Disable auto-archiving
//	interval := 0
//	err := sandbox.SetAutoArchiveInterval(ctx, &interval)
func (s *Sandbox) SetAutoArchiveInterval(ctx context.Context, intervalMinutes *int) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "SetAutoArchiveInterval", func(ctx context.Context) error {
		return s.doSetAutoArchiveInterval(ctx, intervalMinutes)
	})
}

func (s *Sandbox) doSetAutoArchiveInterval(ctx context.Context, intervalMinutes *int) error {
	if intervalMinutes == nil {
		return errors.NewDaytonaError("intervalMinutes cannot be nil", 0, nil)
	}

	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.SetAutoArchiveInterval(
		s.client.getAuthContext(ctx),
		s.ID,
		float32(*intervalMinutes),
	).Execute()

	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	s.updateFromAPIResponse(sandboxResp)
	return nil
}

// SetAutoDeleteInterval sets the auto-delete interval in minutes.
//
// The sandbox will be automatically deleted after being stopped for this
// many minutes.
//
// Special values:
//   - -1: Disable auto-deletion (sandbox will never auto-delete)
//   - 0: Delete immediately upon stopping
//
// Example:
//
//	// Delete after 60 minutes of being stopped
//	interval := 60
//	err := sandbox.SetAutoDeleteInterval(ctx, &interval)
//
//	// Delete immediately when stopped
//	interval := 0
//	err := sandbox.SetAutoDeleteInterval(ctx, &interval)
//
//	// Never auto-delete
//	interval := -1
//	err := sandbox.SetAutoDeleteInterval(ctx, &interval)
func (s *Sandbox) SetAutoDeleteInterval(ctx context.Context, intervalMinutes *int) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "SetAutoDeleteInterval", func(ctx context.Context) error {
		return s.doSetAutoDeleteInterval(ctx, intervalMinutes)
	})
}

func (s *Sandbox) doSetAutoDeleteInterval(ctx context.Context, intervalMinutes *int) error {
	if intervalMinutes == nil {
		return errors.NewDaytonaError("intervalMinutes cannot be nil", 0, nil)
	}

	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.SetAutoDeleteInterval(
		s.client.getAuthContext(ctx),
		s.ID,
		float32(*intervalMinutes),
	).Execute()

	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	s.updateFromAPIResponse(sandboxResp)
	return nil
}

// UpdateNetworkSettings updates outbound network policy for this sandbox on the runner (for example
// block all traffic, restore general internet access, or apply a CIDR allow list) without stopping
// the sandbox.
//
// Set OutboundProxyUrl to replace the outbound proxy of a sandbox created with one, for example to
// rotate its credentials, or to an empty string to remove it (the sandbox then egresses directly).
// Removal is permanent for the sandbox, so to switch proxies send the new URL instead. A proxy cannot
// be added to a sandbox created without one. On supported runners a running sandbox switches without
// a restart; otherwise, and for a stopped or archived sandbox, the new URL is used from the next start.
// It can be combined with the other fields; such a call is not atomic: if it fails, the other fields
// may or may not have been applied. Retrying the same call is safe. A blank (whitespace-only) value is refused. While the
// runner applies the new URL, other changes to the sandbox may be refused with a conflict; retry them.
//
// Example:
//
//	// Rotate the proxy credentials
//	err := sandbox.UpdateNetworkSettings(ctx, apiclient.UpdateSandboxNetworkSettings{
//		OutboundProxyUrl: apiclient.PtrString("http://user:new-pass@proxy.example.com:3128"),
//	})
func (s *Sandbox) UpdateNetworkSettings(ctx context.Context, settings apiclient.UpdateSandboxNetworkSettings) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "UpdateNetworkSettings", func(ctx context.Context) error {
		return s.doUpdateNetworkSettings(ctx, settings)
	})
}

func (s *Sandbox) doUpdateNetworkSettings(ctx context.Context, settings apiclient.UpdateSandboxNetworkSettings) error {
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.UpdateNetworkSettings(s.client.getAuthContext(ctx), s.ID).
		UpdateSandboxNetworkSettings(settings).
		Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	s.updateFromAPIResponse(sandboxResp)
	return nil
}

// UpdateSecrets replaces the set of vault secrets mounted in this sandbox.
//
// Each key is an environment variable name and each value is the name of an
// existing organization secret (see the Secrets field on
// [types.SandboxBaseParams]). Pass an empty map to detach all secrets; a nil
// map is rejected so an uninitialized map can't detach them by accident.
//
// The sandbox receives placeholders, substituted only in HTTPS request headers
// to allowed hosts. Secrets created with omitted or empty Hosts permit any HTTPS
// destination. Set a narrow list of exact provider hostnames for every secret.
// See [types.Secret] for supported transports and restrictions. Provision secrets
// from a trusted host or the dashboard before mounting them. Every referenced
// secret name must already exist in the organization.
//
// Live environment updates are best-effort. If the runner cannot apply an update,
// restart the sandbox to apply the persisted changes. New environment variables
// only become visible to processes spawned after the update, and a sandbox created
// without any secrets must be restarted before newly attached secrets work.
func (s *Sandbox) UpdateSecrets(ctx context.Context, secrets map[string]string) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "UpdateSecrets", func(ctx context.Context) error {
		return s.doUpdateSecrets(ctx, secrets)
	})
}

func (s *Sandbox) doUpdateSecrets(ctx context.Context, secrets map[string]string) error {
	if secrets == nil {
		return errors.NewDaytonaError("secrets cannot be nil; pass an empty map to detach all secrets", 0, nil)
	}

	// Convert the SDK secrets map (env var name -> secret name) to the API
	// shape: an array of single-key maps. The wire field is required and an
	// empty array detaches all secrets, so always send a non-nil slice.
	apiSecrets := make([]map[string]string, 0, len(secrets))
	for envVar, secretName := range secrets {
		apiSecrets = append(apiSecrets, map[string]string{envVar: secretName})
	}

	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.UpdateSandboxSecrets(s.client.getAuthContext(ctx), s.ID).
		UpdateSandboxSecrets(apiclient.UpdateSandboxSecrets{Secrets: apiSecrets}).
		Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	s.updateFromAPIResponse(sandboxResp)
	return nil
}

// UpdateEnv updates the sandbox daemon's process environment, setting the
// variables in env and removing the names in unset.
//
// Newly spawned processes, sessions, and PTYs inherit the change;
// already-running processes keep their existing environment.
func (s *Sandbox) UpdateEnv(ctx context.Context, env map[string]string, unset []string) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "UpdateEnv", func(ctx context.Context) error {
		req := toolbox.NewUpdateEnvRequest()
		if env != nil {
			req.SetSet(env)
		}
		if len(unset) > 0 {
			req.SetUnset(unset)
		}

		// The daemon responds with a status message, not the resulting environment.
		_, httpResp, err := s.ToolboxClient.ServerAPI.UpdateEnv(ctx).Request(*req).Execute()
		if err != nil {
			return errors.ConvertToolboxError(err, httpResp)
		}

		return nil
	})
}

// Fork forks the sandbox with a default timeout of 60 seconds,
// creating a new sandbox with an identical filesystem.
//
// The forked sandbox is a copy-on-write clone of the original. It starts
// with the same disk contents but operates independently from that point on.
// Fork waits for the new sandbox to reach the "started" state before returning.
//
// Example:
//
//	forked, err := sandbox.Fork(ctx, nil)
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("Forked sandbox: %s\n", forked.ID)
func (s *Sandbox) Fork(ctx context.Context, name *string) (*Sandbox, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "Fork", func(ctx context.Context) (*Sandbox, error) {
		return s.ForkWithTimeout(ctx, name, 60*time.Second)
	})
}

// ForkWithTimeout forks the sandbox with a custom timeout,
// creating a new sandbox with an identical filesystem.
//
// The forked sandbox is a copy-on-write clone of the original. It starts
// with the same disk contents but operates independently from that point on.
// ForkWithTimeout waits for the new sandbox to reach the "started" state before returning.
// 0 means no timeout.
//
// Example:
//
//	forked, err := sandbox.ForkWithTimeout(ctx, nil, 2*time.Minute)
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("Forked sandbox: %s\n", forked.ID)
func (s *Sandbox) ForkWithTimeout(ctx context.Context, name *string, timeout time.Duration) (*Sandbox, error) {
	return withInstrumentation(ctx, s.otel, "Sandbox", "ForkWithTimeout", func(ctx context.Context) (*Sandbox, error) {
		return s.doForkWithTimeout(ctx, name, timeout)
	})
}

func (s *Sandbox) doForkWithTimeout(ctx context.Context, name *string, timeout time.Duration) (*Sandbox, error) {
	if timeout < 0 {
		return nil, errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	forkReq := apiclient.NewForkSandbox()
	if name != nil {
		forkReq.SetName(*name)
	}

	authCtx := s.client.getAuthContext(ctx)
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.ForkSandbox(authCtx, s.ID).ForkSandbox(*forkReq).Execute()
	if err != nil {
		return nil, errors.ConvertAPIError(err, httpResp)
	}

	toolboxClient, err := s.client.createToolboxClient(sandboxResp.GetToolboxProxyUrl(), sandboxResp.GetId())
	if err != nil {
		return nil, err
	}

	language := types.CodeLanguage(sandboxResp.GetLabels()[types.CodeToolboxLanguageLabel])
	forked := NewSandbox(s.client, toolboxClient, sandboxResp, language, s.subscriptionManager)
	// The fork endpoint returns before the fork starts, so a subscription taken
	// now sees the transition and the wait can skip its first read. A fork that
	// already started needs none, but still records the wait.
	var sub *waitSubscription
	if forked.currentState() != apiclient.SANDBOXSTATE_STARTED {
		sub = forked.subscribeForOperation()
		defer sub.close()
		if !hasFreshState(sandboxResp) {
			sub.requireFirstRead()
		}
	}
	err = withInstrumentationVoid(ctx, forked.otel, "Sandbox", "WaitForStart", func(ctx context.Context) error {
		return forked.doWaitForStartWith(ctx, timeout, sub)
	})
	if err != nil {
		return nil, err
	}

	return forked, nil
}

// ExperimentalFork forks the sandbox with a default timeout of 60 seconds.
//
// Deprecated: Use Fork instead. This method will be removed in a future release.
func (s *Sandbox) ExperimentalFork(ctx context.Context, name *string) (*Sandbox, error) {
	return s.Fork(ctx, name)
}

// ExperimentalForkWithTimeout forks the sandbox with a custom timeout.
//
// Deprecated: Use ForkWithTimeout instead. This method will be removed in a future release.
func (s *Sandbox) ExperimentalForkWithTimeout(ctx context.Context, name *string, timeout time.Duration) (*Sandbox, error) {
	return s.ForkWithTimeout(ctx, name, timeout)
}

// CreateSnapshot creates a snapshot from the current state of the sandbox
// with a default timeout of 60 seconds.
//
// The snapshot captures the Sandbox's filesystem and can be used to create new
// Sandboxes. The Sandbox temporarily enters the "snapshotting" state and returns
// to its previous state when complete.
//
// By default, the snapshot captures only the filesystem, and a VM Sandbox
// generally needs to be stopped first. Set [options.WithIncludeMemory] to true
// to also capture memory. This requires a running Windows or Linux VM Sandbox
// without a GPU. Container Sandboxes do not support memory snapshots.
//
// Example:
//
//	err := sandbox.CreateSnapshot(ctx, "my-snapshot")
//	if err != nil {
//	    return err
//	}
func (s *Sandbox) CreateSnapshot(ctx context.Context, name string, opts ...func(*options.CreateSnapshot)) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "CreateSnapshot", func(ctx context.Context) error {
		return s.CreateSnapshotWithTimeout(ctx, name, 60*time.Second, opts...)
	})
}

// CreateSnapshotWithTimeout creates a snapshot from the current state of the sandbox
// with a custom timeout. 0 means no timeout.
//
// As with [Sandbox.CreateSnapshot], memory is excluded by default. Use
// [options.WithIncludeMemory] only for a running Windows or Linux VM Sandbox
// without a GPU.
//
// Example:
//
//	err := sandbox.CreateSnapshotWithTimeout(ctx, "my-snapshot", 2*time.Minute)
//	if err != nil {
//	    return err
//	}
//
//	// Running VM Sandbox, with memory
//	err = sandbox.CreateSnapshotWithTimeout(ctx, "with-memory", 5*time.Minute, options.WithIncludeMemory(true))
//	if err != nil {
//	    return err
//	}
func (s *Sandbox) CreateSnapshotWithTimeout(ctx context.Context, name string, timeout time.Duration, opts ...func(*options.CreateSnapshot)) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "CreateSnapshotWithTimeout", func(ctx context.Context) error {
		return s.doCreateSnapshotWithTimeout(ctx, name, timeout, opts...)
	})
}

// ExperimentalCreateSnapshot creates a snapshot from the current state of the sandbox.
//
// Deprecated: Use CreateSnapshot instead. This method will be removed in a future release.
func (s *Sandbox) ExperimentalCreateSnapshot(ctx context.Context, name string) error {
	return s.CreateSnapshot(ctx, name)
}

// ExperimentalCreateSnapshotWithTimeout creates a snapshot with a custom timeout.
//
// Deprecated: Use CreateSnapshotWithTimeout instead. This method will be removed in a future release.
func (s *Sandbox) ExperimentalCreateSnapshotWithTimeout(ctx context.Context, name string, timeout time.Duration) error {
	return s.CreateSnapshotWithTimeout(ctx, name, timeout)
}

func (s *Sandbox) doCreateSnapshotWithTimeout(ctx context.Context, name string, timeout time.Duration, opts ...func(*options.CreateSnapshot)) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	req := apiclient.NewCreateSandboxSnapshot(name)
	req.SetIncludeMemory(options.Apply(opts...).IncludeMemory)

	authCtx := s.client.getAuthContext(ctx)
	resp, httpResp, err := s.client.apiClient.SandboxAPI.CreateSandboxSnapshot(authCtx, s.ID).CreateSandboxSnapshot(*req).Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	s.updateFromAPIResponse(resp)

	err = s.waitForSnapshotComplete(ctx)
	if err != nil {
		if stderrors.Is(err, context.DeadlineExceeded) {
			return errors.NewDaytonaTimeoutError(fmt.Sprintf("Sandbox snapshot did not complete within %s", timeout))
		}
		if stderrors.Is(err, context.Canceled) {
			return err
		}
		return errors.WrapDaytonaError(waitFailureCause(err), fmt.Sprintf("Sandbox snapshot failed: %v", err), 0, nil)
	}
	return nil
}

func (s *Sandbox) waitForSnapshotComplete(ctx context.Context) error {
	errorStates := []apiclient.SandboxState{apiclient.SANDBOXSTATE_ERROR, apiclient.SANDBOXSTATE_BUILD_FAILED}
	excludeSet := map[apiclient.SandboxState]bool{apiclient.SANDBOXSTATE_SNAPSHOTTING: true}
	for _, st := range errorStates {
		excludeSet[st] = true
	}
	var targetStates []apiclient.SandboxState
	for _, st := range apiclient.AllowedSandboxStateEnumValues {
		if !excludeSet[st] {
			targetStates = append(targetStates, st)
		}
	}

	return s.waitForState(ctx, targetStates, errorStates, false)
}

// Pause pauses the Sandbox, freezing all running processes.
// Uses a default timeout of 60 seconds.
//
// The Sandbox will enter a 'pausing' state and transition to 'paused' when complete.
//
// Example:
//
//	err := sandbox.Pause(ctx)
//	if err != nil {
//	    return err
//	}
func (s *Sandbox) Pause(ctx context.Context) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "Pause", func(ctx context.Context) error {
		return s.PauseWithTimeout(ctx, 60*time.Second)
	})
}

// PauseWithTimeout pauses the Sandbox with a custom timeout.
// 0 means no timeout.
//
// Example:
//
//	err := sandbox.PauseWithTimeout(ctx, 2*time.Minute)
func (s *Sandbox) PauseWithTimeout(ctx context.Context, timeout time.Duration) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "PauseWithTimeout", func(ctx context.Context) error {
		return s.doPauseWithTimeout(ctx, timeout)
	})
}

func (s *Sandbox) doPauseWithTimeout(ctx context.Context, timeout time.Duration) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	authCtx := s.client.getAuthContext(ctx)
	sub := s.subscribeForOperation()
	defer sub.close()
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.PauseSandbox(authCtx, s.ID).Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}

	// Older servers return no body, or one without a state; only then is a GET
	// needed. Taken after the subscription, it stands in for the wait's first
	// read just as the body would.
	if hasFreshState(sandboxResp) {
		s.updateFromAPIResponse(sandboxResp)
	} else if err := s.RefreshData(ctx); err != nil {
		return err
	}

	// Main's contract: pause completes when the sandbox has *left* PAUSING
	// (paused, stopped, archived, …), not only on exactly PAUSED.
	errorStates := []apiclient.SandboxState{apiclient.SANDBOXSTATE_ERROR, apiclient.SANDBOXSTATE_BUILD_FAILED}
	excludeSet := map[apiclient.SandboxState]bool{apiclient.SANDBOXSTATE_PAUSING: true}
	for _, st := range errorStates {
		excludeSet[st] = true
	}
	var targetStates []apiclient.SandboxState
	for _, st := range apiclient.AllowedSandboxStateEnumValues {
		if !excludeSet[st] {
			targetStates = append(targetStates, st)
		}
	}

	err = s.waitForStateWith(ctx, targetStates, errorStates, false, sub)
	if err != nil {
		// Classify on err itself: ctx.Err() would misreport explicit cancellation —
		// and real failures racing the deadline — as timeouts.
		if stderrors.Is(err, context.DeadlineExceeded) {
			return errors.NewDaytonaTimeoutError(fmt.Sprintf("Sandbox pause did not complete within %s", timeout))
		}
		if stderrors.Is(err, context.Canceled) {
			return err
		}
		return errors.WrapDaytonaError(waitFailureCause(err), fmt.Sprintf("Sandbox pause failed: %v", err), 0, nil)
	}
	return nil
}

// Resize resizes the sandbox resources with a default timeout of 60 seconds.
//
// Changes the CPU, memory, or disk allocation. Resizing a started sandbox accepts
// only CPU and memory increases. Disk resize requires a stopped sandbox; disk can
// only grow. GPU is not resizable — to change GPU, create a new sandbox.
//
// Returns an error if resources.GPU or resources.GpuType is set.
//
// Example:
//
//	err := sandbox.Resize(ctx, &types.Resources{CPU: 4, Memory: 8})
//
//	sandbox.Stop(ctx)
//	err := sandbox.Resize(ctx, &types.Resources{CPU: 2, Memory: 4, Disk: 30})
func (s *Sandbox) Resize(ctx context.Context, resources *types.Resources) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "Resize", func(ctx context.Context) error {
		return s.ResizeWithTimeout(ctx, resources, 60*time.Second)
	})
}

// ResizeWithTimeout resizes the sandbox resources with a custom timeout.
//
// Changes the CPU, memory, or disk allocation. Resizing a started sandbox accepts
// only CPU and memory increases. Disk resize requires a stopped sandbox; disk can
// only grow. GPU is not resizable — to change GPU, create a new sandbox. A timeout
// of 0 means no timeout.
//
// Returns an error if resources.GPU or resources.GpuType is set.
//
// Example:
//
//	err := sandbox.ResizeWithTimeout(ctx, &types.Resources{CPU: 4, Memory: 8}, 2*time.Minute)
func (s *Sandbox) ResizeWithTimeout(ctx context.Context, resources *types.Resources, timeout time.Duration) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "ResizeWithTimeout", func(ctx context.Context) error {
		return s.doResizeWithTimeout(ctx, resources, timeout)
	})
}

func (s *Sandbox) doResizeWithTimeout(ctx context.Context, resources *types.Resources, timeout time.Duration) error {
	if resources == nil {
		return errors.NewDaytonaError("Resources must not be nil", 0, nil)
	}

	if resources.GPU > 0 || len(resources.GpuType) > 0 {
		return errors.NewDaytonaError(
			"Resize does not support changes to gpu or gpuType — to change GPU, create a new sandbox", 0, nil)
	}

	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	startTime := time.Now()

	resizeRequest := apiclient.NewResizeSandbox()
	if resources.CPU > 0 {
		resizeRequest.SetCpu(int32(resources.CPU))
	}
	if resources.Memory > 0 {
		resizeRequest.SetMemory(int32(resources.Memory))
	}
	if resources.Disk > 0 {
		resizeRequest.SetDisk(int32(resources.Disk))
	}

	authCtx := s.client.getAuthContext(ctx)
	sub := s.subscribeForOperation()
	defer sub.close()
	sandboxResp, httpResp, err := s.client.apiClient.SandboxAPI.ResizeSandbox(authCtx, s.ID).ResizeSandbox(*resizeRequest).Execute()
	if err != nil {
		return errors.ConvertAPIError(err, httpResp)
	}
	// Older servers return no body, or one without a state: read the sandbox, as
	// pause does. The cached state from before the request is a resize target, so
	// keeping it would end the wait before the resize does. Taken after the
	// subscription, the read stands in for the wait's first read.
	if hasFreshState(sandboxResp) {
		s.updateFromAPIResponse(sandboxResp)
	} else if err := s.RefreshData(ctx); err != nil {
		return err
	}

	var remainingTimeout time.Duration
	if timeout == 0 {
		remainingTimeout = 0
	} else {
		timeElapsed := time.Since(startTime)
		remainingTimeout = timeout - timeElapsed
		if remainingTimeout <= 0 {
			remainingTimeout = time.Millisecond
		}
	}

	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "WaitForResize", func(ctx context.Context) error {
		return s.doWaitForResize(ctx, remainingTimeout, sub)
	})
}

// WaitForResize waits for the sandbox resize operation to complete.
//
// This method polls the sandbox state until it's no longer resizing, encounters an
// error state, or the timeout is exceeded. 0 means no timeout.
//
// Example:
//
//	err := sandbox.WaitForResize(ctx, 2*time.Minute)
func (s *Sandbox) WaitForResize(ctx context.Context, timeout time.Duration) error {
	return withInstrumentationVoid(ctx, s.otel, "Sandbox", "WaitForResize", func(ctx context.Context) error {
		return s.doWaitForResize(ctx, timeout, nil)
	})
}

// doWaitForResize waits with sub, a subscription from subscribeForOperation, or
// nil to take one.
func (s *Sandbox) doWaitForResize(ctx context.Context, timeout time.Duration, sub *waitSubscription) error {
	if timeout < 0 {
		return errors.NewDaytonaError("Timeout must be a non-negative number", 0, nil)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	errorStates := []apiclient.SandboxState{apiclient.SANDBOXSTATE_ERROR, apiclient.SANDBOXSTATE_BUILD_FAILED}
	excludeSet := map[apiclient.SandboxState]bool{apiclient.SANDBOXSTATE_RESIZING: true}
	for _, st := range errorStates {
		excludeSet[st] = true
	}
	var targetStates []apiclient.SandboxState
	for _, st := range apiclient.AllowedSandboxStateEnumValues {
		if !excludeSet[st] {
			targetStates = append(targetStates, st)
		}
	}

	err := s.waitForStateWith(ctx, targetStates, errorStates, false, sub)
	if err != nil {
		if stderrors.Is(err, context.DeadlineExceeded) {
			return errors.NewDaytonaTimeoutError(fmt.Sprintf("Sandbox resize did not complete within %s", timeout))
		}
		if stderrors.Is(err, context.Canceled) {
			return err
		}
		return err
	}
	return nil
}
