# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Public DTOs for the V2 Python SDK."""

from __future__ import annotations

import warnings
from dataclasses import dataclass, field
from datetime import date, datetime
from enum import Enum
from types import TracebackType
from typing import (
    Awaitable,
    Callable,
    Dict,
    Final,
    Generic,
    Iterable,
    List,
    Literal,
    Mapping,
    Optional,
    Protocol,
    Sequence,
    Tuple,
    TypedDict,
    TypeGuard,
    TypeVar,
    Union,
)

from typing_extensions import NotRequired, Required, Self

from . import _gen
from .desktop import DesktopSettings, DesktopSettingsJSON
from .errors import create_error

MacReservationStatus = Literal[
    "pending_charge", "pending_mac", "active", "ending", "released", "failed", "unknown"
]
MacReservationEndReason = Literal[
    "expired", "released", "charge_failed", "not_accepted", "reissued", "operator", "unknown"
]
# ``explicit``: bought by ``reservations.create()`` or a macOS create with
# ``reservation="new"``; ``auto``: bought by the organization's auto-reserve.
MacReservationOrigin = Literal["explicit", "auto", "unknown"]
# A create option that needs support from the reservation's Mac.
MacReservationFeature = Literal[
    "network_policy",
    "outbound_proxy",
    "outbound_proxy_credentials",
    "outbound_proxy_identity",
    "passthrough_domains",
    "identity_tokens",
    "identity_fetch",
    "ca_certificates",
    "unknown",
]
# How a macOS sandbox resumed, as reported by the API.
MacBootMode = str
# Why the last start or resume a sandbox accepted ended without running it:
# ``QUEUE_TIMEOUT`` when no runner took it before its queue deadline.
SandboxLastError = Literal["QUEUE_TIMEOUT", "unknown"]

JsonScalar = Union[str, int, float, bool, None]
JsonValue = Union[JsonScalar, Sequence["JsonValue"], Mapping[str, "JsonValue"]]
JsonObject = Dict[str, JsonValue]
QueryParamScalar = Union[str, int, float, bool, None]
QueryParamValue = Union[QueryParamScalar, List[QueryParamScalar]]
T = TypeVar("T")
TransferProgressCallback = Callable[[int, Optional[int]], None]

# The GiB sizing warnings are FutureWarning, not DeprecationWarning: Python's
# default filters hide DeprecationWarning unless the warning points at
# ``__main__``, so callers sizing sandboxes from their own modules never saw it.
RESOURCES_GIB_DEPRECATION: Final[str] = (
    "Resources memory, memory_max, disk and disk_max are GiB and deprecated; "
    "use memory_mib, memory_max_mib, disk_mib and disk_max_mib (MiB). "
    "The GiB fields are removed in 3.0."
)
MACOS_RESOURCES_GIB_DEPRECATION: Final[str] = (
    "MacosResources memory and disk are GiB and deprecated; "
    "use memory_mib and disk_mib (MiB). The GiB fields are removed in 3.0."
)
IMAGE_REGION_DEPRECATION: Final[str] = (
    "The region option of images.build(), images.build_from_context() and images.pull() is deprecated; "
    'use builder_sandbox={"region": "<region>"}.'
)


class TransferCancelSignal(Protocol):
    """A cancellation signal for file transfers.

    ``asyncio.Event`` and ``threading.Event`` both satisfy this protocol.
    """

    def is_set(self) -> bool: ...


#: A sandbox CPU architecture.
CpuArch = Literal["amd64", "arm64"]

#: An image's build status; the API may add values, so any string can appear.
ImageStatus = Union[Literal["queued", "pending", "building", "ready", "failed"], str]

#: The status of one image build; a value this release does not know is
#: ``"unknown"`` (the wire value is on ``raw_status``).
ImageBuildStatus = Literal["running", "succeeded", "failed", "unknown"]
#: Who caused a failed image build: the Dockerfile's build command, the build's
#: time limit, the image size limit, or the platform; ``"unknown"`` for a value
#: this release does not know (the wire value is on ``raw_cause``).
ImageBuildCause = Literal["build_command", "build_deadline", "image_too_large", "platform", "unknown"]
#: Where an image build's charge stands; ``"unknown"`` for a value this release
#: does not know (the wire value is on ``raw_charge_status``).
ImageBuildChargeStatus = Literal[
    "pending", "sent", "dry_run", "off", "not_billable", "failed", "reversed", "unknown"
]

SandboxState = Literal[
    "queued",
    "creating",
    "starting",
    "started",
    "pausing",
    "paused",
    "stopping",
    "stopped",
    "destroying",
    "destroyed",
    "error",
    "unknown",
]
#: The sandbox states ``search(states=...)`` filters on: every
#: :data:`SandboxState` except ``"unknown"``, which names no API status.
SearchSandboxState = Literal[
    "queued",
    "creating",
    "starting",
    "started",
    "pausing",
    "paused",
    "stopping",
    "stopped",
    "destroying",
    "destroyed",
    "error",
]
SandboxWaitState = Literal[
    "queued",
    "starting",
    "started",
    "pausing",
    "paused",
    "stopping",
    "stopped",
    "destroying",
    "destroyed",
]
# States from which no wait target can ever be reached again. ``stopped`` /
# ``paused`` are deliberately NOT here: they are resumable, so a caller waiting
# for ``started`` may legitimately expect someone to start() the sandbox. Pass
# ``terminal_states=`` explicitly to fail fast on those.
DEFAULT_SANDBOX_TERMINAL_STATES: tuple[SandboxState, ...] = ("destroying", "destroyed", "error")


def _enum_values(enum_type: type[Enum]) -> tuple[str, ...]:
    return tuple(str(member.value) for member in enum_type if member.name != "UNKNOWN_DEFAULT_OPEN_API")


ProcessKind = Literal["exec", "pty", "code", "session"]
ProcessReportedKind = Literal["exec", "pty", "code", "session", "unknown"]
ProcessStateFilter = Literal["running", "terminal", "all"]
ProcessState = Literal["starting", "provisioning", "running", "terminal", "unknown"]
LogEncoding = Literal["text", "base64"]
KeepLogs = Literal["until_cleanup", "on_exit_ttl", "none"]
# Retention for run() / session.run() / sandbox.exec(): they read the output
# back from the retained log, so "none" is not accepted.
RunKeepLogs = Literal["until_cleanup", "on_exit_ttl"]
StdinMode = Literal["closed", "open"]
ProcessKeepLogs = Literal["until_cleanup", "on_exit_ttl", "none", "unknown"]
ProcessStdinMode = Literal["closed", "open", "unknown"]
ProcessReason = Literal["exited", "signaled", "timed_out", "lost", "failed", "unknown"]
ProcessSignal = Literal["TERM", "KILL", "INT", "HUP", "QUIT", "USR1", "USR2"]
SandboxClass = Literal["linux", "macos", "gpu"]


class GpuType(str, Enum):
    """GPU types the platform offers, for :meth:`AsyncDaytona.create_gpu` and
    to compare with a sandbox's ``gpu_type``.

    Open: a ``str`` enum, so ``GpuType.GB10 == "gb10"``, and ``create_gpu``
    also takes any other type name as a plain string, sent unchanged. A type
    the platform adds later works before this SDK lists it, and a sandbox
    reports it as the plain string.
    """

    GB10 = "gb10"
    """NVIDIA DGX Spark (GB10): a whole Spark, one GPU."""
    H100 = "h100"
    """NVIDIA H100."""
    RTX_PRO_6000 = "rtx-pro-6000"
    """NVIDIA RTX PRO 6000."""
    T4 = "t4"
    """NVIDIA T4."""

    def __str__(self) -> str:
        return self.value


SnapshotClass = Literal["linux", "unknown"]
ArtifactRetention = Literal["permanent", "idle", "unknown"]
SnapshotKind = Literal["full", "unknown"]
VolumeState = Literal["ready", "deleting", "deleted", "error", "unknown"]
VolumeType = Literal["disk", "bucket", "unknown"]
SearchTotalRelation = Literal["eq", "gte", "unknown"]
DockerState = Literal[
    "ready",
    "starting",
    "failed",
    "not_present",
    "disabled",
    "unmanaged",
    "deferred",
    "unsupported",
    "unknown",
]
DockerOwner = Literal["daemon", "entrypoint", "none", "unknown"]

_PROCESS_INFO_KIND_VALUES = _enum_values(_gen.toolbox.Kind)
_PROCESS_STATE_VALUES = _enum_values(_gen.toolbox.State)
_PROCESS_KEEP_LOGS_VALUES = _enum_values(_gen.toolbox.KeepLogs)
_PROCESS_STDIN_MODE_VALUES = _enum_values(_gen.toolbox.StdinMode)
_WAIT_REASON_VALUES = _enum_values(_gen.toolbox.Reason)
_DOCKER_STATE_VALUES = _enum_values(_gen.toolbox.DockerState)
_DOCKER_OWNER_VALUES = _enum_values(_gen.toolbox.DockerOwner)


def _is_process_info_kind_known(value: str) -> TypeGuard[ProcessKind]:
    return value in _PROCESS_INFO_KIND_VALUES


def _is_process_state_known(
    value: str,
) -> TypeGuard[Literal["starting", "provisioning", "running", "terminal"]]:
    return value in _PROCESS_STATE_VALUES


def _is_process_keep_logs_known(value: str) -> TypeGuard[KeepLogs]:
    return value in _PROCESS_KEEP_LOGS_VALUES


def _is_process_stdin_mode_known(value: str) -> TypeGuard[StdinMode]:
    return value in _PROCESS_STDIN_MODE_VALUES


def _is_wait_reason_known(
    value: str,
) -> TypeGuard[Literal["exited", "signaled", "timed_out", "lost", "failed"]]:
    return value in _WAIT_REASON_VALUES


def _is_docker_state_known(
    value: str,
) -> TypeGuard[
    Literal["ready", "starting", "failed", "not_present", "disabled", "unmanaged", "deferred", "unsupported"]
]:
    return value in _DOCKER_STATE_VALUES


def _is_docker_owner_known(value: str) -> TypeGuard[Literal["daemon", "entrypoint", "none"]]:
    return value in _DOCKER_OWNER_VALUES


def _process_info_kind_or_unknown(value: str) -> ProcessReportedKind:
    if _is_process_info_kind_known(value):
        return value
    return "unknown"


def _process_state_or_unknown(value: str) -> ProcessState:
    if _is_process_state_known(value):
        return value
    return "unknown"


def _process_keep_logs_or_unknown(value: str) -> ProcessKeepLogs:
    if _is_process_keep_logs_known(value):
        return value
    return "unknown"


def _process_stdin_mode_or_unknown(value: str) -> ProcessStdinMode:
    if _is_process_stdin_mode_known(value):
        return value
    return "unknown"


def _wait_reason_or_unknown(value: str) -> ProcessReason:
    if _is_wait_reason_known(value):
        return value
    return "unknown"


def _docker_state_or_unknown(value: str) -> DockerState:
    if _is_docker_state_known(value):
        return value
    return "unknown"


def _docker_owner_or_unknown(value: str) -> DockerOwner:
    if _is_docker_owner_known(value):
        return value
    return "unknown"


FilesystemEventType = Union[Literal["create", "write", "remove", "rename", "chmod"], str]
"""What changed in a watched directory: ``"create"``, ``"write"``, ``"remove"``,
``"rename"`` or ``"chmod"`` today. An open vocabulary: a kind a later sandbox
reports is passed through as its string."""


GitConfigScope = Literal["global", "local"]
"""Which git configuration ``get_config`` / ``set_config`` read or write:
``"global"`` (the default) or ``"local"`` (a repository's, which needs
``path``)."""

LifecycleAction = Literal["stop", "pause", "delete"]
"""The action a lifecycle trigger fires: ``on_timeout`` / ``on_idle_timeout``.

Available actions depend on the sandbox's class and persistence; unsupported settings
are rejected before sending the request.
"""


DISABLED: int = -1
"""Clears :attr:`LifecyclePolicyOptions.idle_expiry_seconds` — and only that field.

``idle_expiry_seconds`` value space, identical at create and on
:meth:`daytona.v2.Sandbox.update_lifecycle_policy`: omitted = unchanged (update) /
disabled (create); ``DISABLED`` (-1) = clear the idle pair (``on_idle_timeout``
with it); ``n > 0`` = seconds, a value below 60 raised to 60 server-side and
read back raised; ``0`` and anything below -1 are rejected.

``timeout_seconds`` does NOT accept it: the timeout cannot be disabled, so
``timeout_seconds`` must be ``>= 1`` (``-1`` and ``0`` are rejected).
"""


class LifecyclePolicyOptions(TypedDict, total=False):
    """Per-sandbox lifecycle policy: a wall-clock timeout and an idle timeout,
    each paired with the action it fires.

    ``timeout_seconds`` (``>= 1``, never disabled) fires ``on_timeout`` that many
    seconds after create, after a :meth:`daytona.v2.Sandbox.update_lifecycle_policy` that
    supplies it, and again after every accepted transition to running (start,
    resume) — the full budget re-arms each time. Omitted ``on_timeout``
    resolves to the server's class default.

    ``idle_expiry_seconds`` is opt-in and fires ``on_idle_timeout`` after that many
    seconds without activity; :data:`DISABLED` clears it. ``on_idle_timeout`` has
    no default — arming ``idle_expiry_seconds`` from nothing requires it.

    At Linux create, each field you omit is inherited from the project's
    lifecycle defaults (set in the dashboard's project settings), then — for
    ``timeout_seconds`` only — from the platform default timeout when enabled.
    macOS creates use platform defaults, not project defaults.
    An action follows its own interval: a
    ``timeout_seconds`` you pass without ``on_timeout`` gets the class default, not
    the project's action. Pass :data:`DISABLED` as ``idle_expiry_seconds`` to opt
    out of an inherited idle timeout. Project defaults apply to new sandboxes
    only; :meth:`daytona.v2.Sandbox.update_lifecycle_policy` never consults them.

    Settings unavailable for the sandbox's class and persistence are rejected before
    sending the request. ``delete`` is available everywhere; ``stop`` requires
    persistence and is unavailable on GPU sandboxes. ``pause`` requires a
    persistent Linux sandbox. Pause macOS explicitly with :meth:`daytona.v2.Sandbox.pause`.
    ``wake_on_request=True`` requires persistent Linux; incoming authenticated toolbox, SSH and private-preview
    requests start a stopped or resume a paused sandbox. ``False`` disables it.

    A deadline is the earliest time its action runs, not an exact time: the
    platform acts on it shortly after it passes, so a sandbox can still be
    running for some seconds after ``timeout_at`` / ``idle_timeout_at``.
    """

    timeout_seconds: int
    on_timeout: LifecycleAction
    idle_expiry_seconds: int
    on_idle_timeout: LifecycleAction
    wake_on_request: bool


@dataclass(frozen=True, init=False)
class ListResult(Generic[T]):
    """One page of a cursor-paginated list: ``items`` and the ``next_cursor``
    to pass for the next page (``None`` on the last one). Immutable: ``items``
    is a tuple (any iterable passed in is copied into one). Keyword-only, and
    not iterable: ``.items`` is the one way to the entries, as in TypeScript.
    """

    items: Tuple[T, ...]
    next_cursor: Optional[str] = None

    def __init__(self, *, items: Iterable[T], next_cursor: Optional[str] = None) -> None:
        object.__setattr__(self, "items", tuple(items))
        object.__setattr__(self, "next_cursor", next_cursor)


@dataclass(frozen=True, init=False)
class FileSearchResult(ListResult[T]):
    """The result of ``sandbox.fs.glob()`` / ``sandbox.fs.grep()``: a
    :class:`ListResult` (one page, ``next_cursor`` always ``None``) plus
    ``skipped``, the absolute paths below the searched root that the sandbox
    user cannot read, so they were not searched (at most 1000; empty when
    nothing was skipped). Immutable: ``skipped`` is a tuple.
    """

    skipped: Tuple[str, ...] = ()

    def __init__(
        self, *, items: Iterable[T], next_cursor: Optional[str] = None, skipped: Iterable[str] = ()
    ) -> None:
        super().__init__(items=items, next_cursor=next_cursor)
        object.__setattr__(self, "skipped", tuple(skipped))


@dataclass(frozen=True, init=False)
class SearchResult(Generic[T]):
    """One page returned by a resource ``search()`` method.

    ``total`` is exact when ``total_relation == "eq"`` and a lower bound when it
    is ``"gte"`` (exact counting is capped at 10 000). Immutable, like
    :class:`ListResult`.
    """

    items: Tuple[T, ...]
    next_cursor: Optional[str] = None
    total: int = 0
    total_relation: SearchTotalRelation = "eq"
    raw_total_relation: str = "eq"

    def __init__(
        self,
        *,
        items: Iterable[T],
        next_cursor: Optional[str] = None,
        total: int = 0,
        total_relation: SearchTotalRelation = "eq",
        raw_total_relation: str = "eq",
    ) -> None:
        object.__setattr__(self, "items", tuple(items))
        object.__setattr__(self, "next_cursor", next_cursor)
        object.__setattr__(self, "total", total)
        object.__setattr__(self, "total_relation", total_relation)
        object.__setattr__(self, "raw_total_relation", raw_total_relation)


@dataclass(frozen=True, kw_only=True)
class SandboxEventsConfig:
    """Configuration for the sandbox-state events hub.

    ``enabled`` — set to ``False`` (or ``DAYTONA_SANDBOX_EVENTS=0``) to read
    every wait with batched reads instead.  ``reconcile_interval`` is in seconds
    (``0`` / ``None`` disables the timer).  ``idle_close`` (seconds) closes
    idle sockets; ``None`` keeps them open indefinitely.  Many processes that
    share one API key (or one user's platform tokens) can set ``idle_close``
    to stay under the server's socket limit, which is per API key, or per
    user across that user's platform tokens.
    """

    enabled: bool = True
    reconcile_interval: Optional[float] = 60.0
    idle_close: Optional[float] = None


@dataclass(frozen=True, kw_only=True)
class DaytonaConfig:
    """Configuration for the v2 Daytona client.

    There is no API URL here: the client reads ``DAYTONA_V2_API_URL`` (a
    regional endpoint or a test environment), else uses ``DEFAULT_V2_API_URL``; ``DAYTONA_API_URL``
    belongs to the 0.x SDK and is never read. There is no region either: pass
    ``region=`` to a create.

    ``request_timeout`` is the total time one ordinary request may take, in
    seconds (default 60; ``0``, or a value above 2,147,483.647 (about 24.8
    days), means no limit). Waits and long polls use their own
    budget, streams are bounded only until their response headers arrive, and
    file transfers have no total bound but fail when no bytes move for that
    long (with ``0``, transfers are not bounded at all). ``max_response_bytes`` (an integer up to 2**53 - 1; ``None`` keeps the 1 GiB default, ``0`` means no limit, and any other value (negative, fractional, boolean, string, too large) is a ``BadRequestError``) caps every response body the SDK holds in memory whole: a
    body over it raises ``PayloadTooLargeError`` (an error response's status
    error for an error status). The in-memory file reads take
    ``max_response_bytes=`` per call too.  ``shared_hub`` controls whether this instance
    shares the shared :class:`~daytona.v2._events.WaitHub` for its event loop and
    hub identity (default) or gets its own private one.  ``events`` customises
    that identity and the hub's behaviour; ``None`` uses defaults.
    """

    api_key: Optional[str] = field(default=None, repr=False)
    jwt_token: Optional[str] = field(default=None, kw_only=True, repr=False)
    project_id: Optional[str] = field(default=None, kw_only=True)
    otel_enabled: Optional[bool] = field(default=None, kw_only=True)
    connection_pool_maxsize: Optional[int] = field(default=None, kw_only=True)
    request_timeout: Optional[float] = None
    shared_hub: bool = True
    events: Optional[SandboxEventsConfig] = None
    max_response_bytes: Optional[int] = field(default=None, kw_only=True)


@dataclass(frozen=True, kw_only=True)
class Resources:
    """Linux/GPU resources; CPU is cores (1 core = 2 vCPUs), sizes are integer MiB.

    ``cpu``/``memory_mib``/``disk_mib`` are the request: what is reserved and billed as a
    floor. ``cpu_max``/``memory_max_mib``/``disk_max_mib`` are the limits, the system
    cap when omitted: the sandbox boots with ``cpu_max * 2`` vCPUs. Linux memory can
    start smaller and grow on demand up to ``memory_max_mib`` (see
    :meth:`AsyncDaytona.create`, "Visible resources"). A GPU sandbox holds all its
    memory from boot; ``memory_max_mib``, when given, equals ``memory_mib``.
    Set each limit equal to its request for a fixed shape. Requests below the platform minimums are raised
    to them, so a fixed shape below a minimum is refused. ``cpu_max`` is a
    multiple of 0.5 cores: the sandbox boots ``cpu_max * 2`` vCPUs. A memory or
    disk MiB value must be an integer between 1 and 2147483647.
    """

    cpu: Optional[float] = None
    cpu_max: Optional[float] = None
    #: Deprecated: GiB; use memory_mib.
    memory: Optional[float] = None
    #: Deprecated: GiB; use memory_max_mib.
    memory_max: Optional[float] = None
    #: Deprecated: GiB; use disk_mib.
    disk: Optional[float] = None
    #: Deprecated: GiB; use disk_max_mib.
    disk_max: Optional[float] = None
    memory_mib: Optional[int] = None
    memory_max_mib: Optional[int] = None
    disk_mib: Optional[int] = None
    disk_max_mib: Optional[int] = None

    def __post_init__(self) -> None:
        if any(value is not None for value in (self.memory, self.memory_max, self.disk, self.disk_max)):
            warnings.warn(RESOURCES_GIB_DEPRECATION, FutureWarning, stacklevel=3)


@dataclass(frozen=True, kw_only=True)
class MacosResources:
    """macOS sandbox size; each omitted value uses the Mac model's default size.

    ``cpu`` is physical Mac CPU cores (Apple Silicon has no SMT), at least 4.
    ``memory_mib`` is integer MiB, at least 4096; ``disk_mib`` is integer MiB,
    at least 81920, macOS included. Both are at most 2147483647.
    Omitted values use the model's ``default_size`` (``mac_models.list()``); a
    create from a captured image that omits disk sizing gets the image's disk size. The size is fixed
    at creation.
    """

    cpu: Optional[int] = None
    #: Deprecated: GiB; use memory_mib.
    memory: Optional[float] = None
    #: Deprecated: GiB; use disk_mib.
    disk: Optional[float] = None
    memory_mib: Optional[int] = None
    disk_mib: Optional[int] = None

    def __post_init__(self) -> None:
        if self.memory is not None or self.disk is not None:
            warnings.warn(MACOS_RESOURCES_GIB_DEPRECATION, FutureWarning, stacklevel=3)


@dataclass(frozen=True, kw_only=True)
class PortMapping:
    port: int
    proto: str = "tcp"


@dataclass(frozen=True, kw_only=True)
class VolumeMount:
    """Attach a volume to a sandbox.

    ``volume_id`` is the volume's ``vol_`` id or its name. ``mount_path`` is an absolute path with no ``..`` component. The API
    normalizes it (repeated slashes, ``.`` components and a trailing slash are
    removed) and refuses ``/`` and any path on or beneath ``/bin``, ``/boot``,
    ``/dev``, ``/etc``, ``/lib``, ``/lib32``, ``/lib64``, ``/mnt/scratch``,
    ``/overlay``, ``/proc``, ``/sbin``, ``/sys`` or ``/usr``, or one with a
    control character: the create raises
    :class:`~daytona.v2.errors.BadRequestError` (400).
    """

    volume_id: str
    mount_path: str
    subpath: Optional[str] = None
    # Read-only mounts are supported for bucket volumes, not disk volumes.
    read_only: Optional[bool] = None


class OutboundProxyInput(TypedDict):
    """The HTTP or HTTPS forward proxy for web traffic or, on macOS, all TCP connections.

    ``url`` is ``http://`` or ``https://``, a host and an optional port.
    ``credentials_secret`` names a project secret whose value is
    ``username:password``, sent to the proxy as basic proxy authorization; it
    needs an ``https`` URL, and the secret's ``allowed_domains`` must include
    the proxy host (``["*"]`` for an IP address host). Omitting it, or passing
    ``None`` or ``""``, uses the proxy without credentials.

    ``transparent_tcp=True`` sends all outbound TCP through the proxy and
    blocks other traffic, including UDP. It requires a supported reserved Mac
    and no volumes. Omit the allow lists and ``passthrough_domains``; omit
    ``block_all`` or set it to ``True``. Enabling it ends open connections.
    """

    url: str
    credentials_secret: NotRequired[Optional[str]]
    transparent_tcp: NotRequired[bool]


class NetworkPolicyInput(TypedDict, total=False):
    block_all: bool | None
    allow_cidrs: Sequence[str]
    allow_domains: Optional[Sequence[str]]
    outbound_proxy: Optional[OutboundProxyInput]
    #: Entries of ``allow_domains`` whose TCP 443 connections are relayed by
    #: SNI without TLS termination: HTTP is not inspected there, and secrets
    #: are never substituted on them. Omitted or empty terminates every allowed
    #: domain. The API checks that each entry is in ``allow_domains`` and
    #: overlaps no attached secret's allowed domains.
    passthrough_domains: Sequence[str]


@dataclass(frozen=True, kw_only=True)
class OutboundProxy:
    """The forward proxy a policy sends egress through, as the API reports it.

    ``url`` is normalized (``<scheme>://<host>:<port>``); ``credentials_secret``
    is ``None`` when the proxy is used without credentials. ``transparent_tcp``
    is ``False`` when only web traffic goes through the proxy.
    """

    url: str
    credentials_secret: Optional[str] = None
    transparent_tcp: bool = False


@dataclass(frozen=True, kw_only=True)
class NetworkPolicy:
    version: int
    block_all: bool = False
    allow_cidrs: tuple[str, ...] = ()
    allow_domains: Optional[tuple[str, ...]] = None
    # None when egress is not proxied.
    outbound_proxy: Optional[OutboundProxy] = None
    #: Allowed domains relayed without TLS termination; empty when every
    #: allowed domain is terminated.
    passthrough_domains: tuple[str, ...] = ()


@dataclass(frozen=True, kw_only=True)
class NetworkPolicyInfo:
    desired: Optional[NetworkPolicy]
    desired_revision: int
    etag: str
    applied: Optional[NetworkPolicy] = None
    applied_revision: Optional[int] = None
    applied_start_id: Optional[str] = None
    status: Optional[str] = None
    error: Optional[str] = None


class SandboxSecretAttachment(TypedDict):
    """Attach a project secret by name, optionally under an environment variable alias.

    Omitting ``env``, or passing ``None`` or ``""``, sends no alias: create uses
    ``name``, and replacement keeps an already attached secret's current alias.
    An alias other than ``name`` needs server support for aliases.
    """

    name: str
    env: NotRequired[Optional[str]]


@dataclass(frozen=True, kw_only=True)
class SandboxSecretBinding:
    """An attached secret and the environment variable it is injected under."""

    name: str
    env: str


@dataclass(frozen=True, kw_only=True)
class SandboxSecretsInfo:
    secrets: tuple[str, ...]
    desired_revision: int
    etag: str
    applied_revision: Optional[int] = None
    status: Optional[str] = None
    error: Optional[str] = None
    capture_status: Optional[str] = None
    capture_unresolved_count: Optional[int] = None
    # Each attached secret and the variable it is injected under, in the order
    # of ``secrets``; empty when the response carries none.
    bindings: tuple[SandboxSecretBinding, ...] = ()


@dataclass(frozen=True, slots=True, kw_only=True)
class MacDevelopment:
    """The current macOS development attempt. Unreported build and boot details are ``None``."""

    #: How long a paused sandbox can keep its memory before it stops.
    pause_limit_seconds: int
    #: When the paused sandbox will stop and release memory, keeping its disk.
    pause_deadline_at: Optional[datetime] = None
    runner_build: Optional[str] = None
    base_digest: Optional[str] = None
    #: Last verified boot step and its progress or result, as reported by the API.
    boot_step: Optional[str] = None
    boot_outcome: Optional[str] = None


@dataclass(frozen=True, kw_only=True)
class _SandboxInfo:
    """The metadata a sandbox handle is built from (internal)."""

    id: str
    name: Optional[str] = None
    state: SandboxState = "unknown"
    raw_state: Optional[str] = None
    image: Optional[ImageRef] = None
    snapshot: Optional[SnapshotRef] = None
    image_build_id: Optional[str] = None
    region: Optional[str] = None
    # None until the API reports them (a create or fork handle).
    labels: Optional[Mapping[str, str]] = None
    cpu: Optional[float] = None
    cpu_max: Optional[float] = None
    #: Deprecated: GiB; use memory_mib.
    memory: Optional[float] = None
    #: Deprecated: GiB; use memory_max_mib.
    memory_max: Optional[float] = None
    #: Deprecated: GiB; use disk_mib.
    disk: Optional[float] = None
    #: Deprecated: GiB; use disk_max_mib.
    disk_max: Optional[float] = None
    sandbox_class: Optional[Literal["linux", "macos", "gpu", "unknown"]] = None
    raw_sandbox_class: Optional[str] = None
    mac_boot_mode: Optional[MacBootMode] = None
    mac_development: Optional[MacDevelopment] = None
    persistent: Optional[bool] = None
    kvm: Optional[bool] = None
    desktop: DesktopSettings | None = None
    spot: Optional[bool] = None
    spot_evicted_at: Optional[datetime] = None
    gpu_count: Optional[int] = None
    gpu_type: Optional[str] = None
    lifecycle_policy: Optional[SandboxLifecycle] = None
    forked_from: Optional[str] = None
    reservation_id: Optional[str] = None
    # macOS only; omitted by the API when empty.
    ca_certificate_fingerprints: tuple[str, ...] = ()
    user: Optional[str] = None
    error: Optional[str] = None
    start_pending: Optional[bool] = None
    raw_last_error: Optional[str] = None
    start_timeout_at: Optional[datetime] = None
    # The server's change counter for the sandbox (fences a start's wait).
    version: Optional[int] = None
    ssh_gateway_host: Optional[str] = None
    ssh_gateway_port: Optional[int] = None
    #: The server's timestamp strings, verbatim, keyed by their
    #: ``SandboxHandleJSON`` name (``createdAt``, ``updatedAt``, ``startedAt``,
    #: ``stoppedAt``, ``spotEvictedAt``, ``timeoutAt``, ``idleTimeoutAt``,
    #: ``lastActivityAt``): ``to_json()`` writes them back unchanged, so both
    #: SDKs serialize the same instant to the same string. The handle parses
    #: ``createdAt`` / ``updatedAt`` / ``startedAt`` / ``stoppedAt`` only when
    #: they are read.
    wire_timestamps: Mapping[str, str] = field(default_factory=dict)

    @property
    def memory_mib(self) -> Optional[int]:
        return None if self.memory is None else int(self.memory * 1024)

    @property
    def memory_max_mib(self) -> Optional[int]:
        return None if self.memory_max is None else int(self.memory_max * 1024)

    @property
    def disk_mib(self) -> Optional[int]:
        return None if self.disk is None else int(self.disk * 1024)

    @property
    def disk_max_mib(self) -> Optional[int]:
        return None if self.disk_max is None else int(self.disk_max * 1024)


class ArtifactRefJSON(TypedDict):
    """An image or snapshot reference inside :class:`SandboxHandleJSON`
    (``name`` is present only when known)."""

    id: str
    name: NotRequired[str]


class SandboxLifecycleJSON(TypedDict, total=False):
    """The lifecycle policy inside :class:`SandboxHandleJSON` (timestamps RFC 3339)."""

    timeoutSeconds: int
    onTimeout: str
    timeoutAt: str
    idleExpirySeconds: int
    onIdleTimeout: str
    idleTimeoutAt: str
    lastActivityAt: str
    lastActivitySource: str
    wakeOnRequest: bool


class SandboxHandleJSON(TypedDict, total=False):
    """A sandbox handle's metadata as plain JSON: ``Sandbox.to_json()``.

    The same camelCase shape as the TypeScript SDK's ``SandboxHandleJSON``, so a
    snapshot stored by one SDK reads the same in the other. A key is present only
    when the handle knows its value. It carries no URL and no credential, and it
    is a snapshot, not a way back: reconnect with ``client.get(json["sandboxId"])``.
    Timestamps are RFC 3339 strings.
    """

    sandboxId: Required[str]
    name: str
    state: SandboxState
    rawState: str
    image: ArtifactRefJSON
    snapshot: ArtifactRefJSON
    region: str
    labels: Dict[str, str]
    cpu: float
    cpuMax: float
    #: Deprecated: GiB; use memoryMib.
    memory: float
    #: Deprecated: GiB; use memoryMaxMib.
    memoryMax: float
    #: Deprecated: GiB; use diskMib.
    disk: float
    #: Deprecated: GiB; use diskMaxMib.
    diskMax: float
    memoryMib: int
    memoryMaxMib: int
    diskMib: int
    diskMaxMib: int
    sandboxClass: Literal["linux", "macos", "gpu", "unknown"]
    rawSandboxClass: str
    persistent: bool
    kvm: bool
    desktop: DesktopSettingsJSON
    spot: bool
    spotEvictedAt: str
    gpuCount: int
    gpuType: str
    lifecyclePolicy: SandboxLifecycleJSON
    forkedFrom: str
    reservationId: str
    user: str
    error: str
    imageBuildId: str
    createdAt: str
    updatedAt: str
    startedAt: str
    stoppedAt: str


@dataclass(frozen=True, slots=True, kw_only=True)
class ImageRef:
    id: str
    name: Optional[str] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class SnapshotRef:
    id: str
    name: Optional[str] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class Volume:
    id: str
    name: str
    type: VolumeType
    raw_type: str
    status: VolumeState
    raw_status: str
    created_at: datetime
    updated_at: datetime
    size_gib: Optional[int] = None
    error: Optional[str] = None
    last_used_at: Optional[datetime] = None
    #: Type-specific settings as read-only JSON (bucket settings and credential secret names).
    options: Optional[Mapping[str, JsonValue]] = None
    used_bytes: Optional[int] = None
    used_bytes_at: Optional[datetime] = None


@dataclass(frozen=True, kw_only=True)
class BucketOptions:
    """An existing S3-compatible bucket for ``volumes.create(bucket=...)``.

    The platform reaches the bucket either with two project secret names,
    ``access_key_secret`` and ``secret_key_secret`` (the secrets holding the
    access key and the secret key), or, for an AWS bucket, with ``role_arn``
    alone: an IAM role the platform assumes with your organization ID as its
    external ID. ``endpoint`` omitted means AWS; ``region`` is the bucket's S3
    region (not a Daytona region), the default bucket region when omitted;
    ``prefix`` scopes the volume to a key prefix; ``path_style`` selects
    path-style addressing (``False`` when omitted).
    """

    name: str
    endpoint: Optional[str] = None
    region: Optional[str] = None
    prefix: Optional[str] = None
    path_style: Optional[bool] = None
    access_key_secret: Optional[str] = None
    secret_key_secret: Optional[str] = None
    role_arn: Optional[str] = None


RegistryKind = Literal["basic", "ghcr", "gcr", "ecr", "ecr_role", "unknown"]
"""How a registry credential authenticates; ``unknown`` for a kind this
release does not know (the wire string is on ``raw_kind``)."""

SetRegistryKind = Literal["basic", "ghcr", "gcr", "ecr", "ecr_role"]
"""The kinds ``registries.set()`` takes; for ``ecr_role`` the username is the
IAM role ARN the platform assumes, and no password is needed."""


@dataclass(frozen=True, slots=True, kw_only=True)
class Registry:
    """A project registry credential's metadata; the password is write-only and never returned."""

    #: The normalized registry host (Docker Hub aliases read ``index.docker.io``).
    host: str
    kind: RegistryKind
    raw_kind: str
    username: str
    created_at: datetime
    updated_at: datetime
    description: Optional[str] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class Secret:
    """A project secret's metadata; the value is write-only and never returned."""

    name: str
    #: The hosts the value may be sent to; ``("*",)`` means any verified host
    #: and an empty tuple none. ``secrets.set()`` requires at least one entry.
    allowed_domains: tuple[str, ...]
    created_at: datetime
    updated_at: datetime
    description: Optional[str] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class MacResources:
    """A Mac sandbox size: CPU cores (one Mac CPU each), memory and disk in MiB."""

    cores: int
    memory_mib: int
    disk_mib: int


@dataclass(frozen=True, slots=True, kw_only=True)
class MacModel:
    """A registered Mac model (``GET /mac-models``).

    ``memory_mib`` and ``disk_mib`` are the Mac's physical memory and SSD;
    ``sandbox_disk_mib`` is the disk room for sandboxes on one Mac;
    ``max_sandboxes`` how many run at once; ``default_size`` the size a create
    gives each size it omits.
    """

    id: str
    name: str
    cores: int
    memory_mib: int
    disk_mib: int
    sandbox_disk_mib: int
    max_sandboxes: int
    default_size: Optional[MacResources] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class MacTermPrice:
    """What one reservation term of a Mac model costs, in its price's currency.

    ``days`` is the term length (1 or 30); ``term_cents`` the price of one term
    for one Mac, rounded up to a whole cent; ``cents_per_hour`` the term's
    hourly rate (a term bills 24 hours per day).
    """

    days: int
    cents_per_hour: float
    term_cents: int


@dataclass(frozen=True, slots=True, kw_only=True)
class MacPrice:
    """What one reservation of a Mac model costs: ``period_cents`` per ``period_seconds``."""

    cents_per_hour: float
    period_cents: int
    period_seconds: int
    #: Lowercase ISO 4217 code.
    currency: str
    #: The price of each term on sale for the model (``term_days`` on a
    #: reservation create); ``None`` when no term is on sale.
    term_prices: Optional[tuple[MacTermPrice, ...]] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class MacCatalogModel:
    """One Mac model in a region: ``available`` free Macs (advisory) and its ``price`` (``None`` without pricing)."""

    model: MacModel
    available: int
    price: Optional[MacPrice] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class MacCatalogRegion:
    id: str
    #: The model a reservation that names none buys.
    default_model: str
    models: tuple[MacCatalogModel, ...]
    #: Most periods one request can buy or add. None if the API does not report it.
    max_reservation_periods: Optional[int] = None
    #: True for Macs included without a reservation. False if this project does not
    #: include Macs. None for rentals or when the API does not report it.
    included: Optional[bool] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class MacCatalog:
    """``GET /mac-catalog``: per region, the default model and each model's free Macs and price."""

    regions: tuple[MacCatalogRegion, ...]


@dataclass(frozen=True, slots=True, kw_only=True)
class MacReservationSoftware:
    """The software on a reservation's Mac, as the Mac last reported it.

    ``version`` is the Daytona release the software belongs to; builds between
    two releases report the same version, and ``build_sha`` tells them apart.
    Each is ``None`` when the Mac did not report it.
    """

    #: The create options this Mac supports. A create that names the reservation
    #: and uses one that is not listed is refused. A listed option does not mean
    #: that the Mac can take another sandbox now.
    features: tuple[MacReservationFeature, ...]
    #: The options as the API sent them, in the same order; an entry this
    #: release does not know reads ``unknown`` in ``features``.
    raw_features: tuple[str, ...]
    version: Optional[str] = None
    build_sha: Optional[str] = None
    built_at: Optional[datetime] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class MacReservation:
    id: str
    org_id: str
    project_id: str
    region: str
    status: MacReservationStatus
    raw_status: str
    period_n: int
    period_seconds: int
    created_at: datetime
    slots_used: int
    renewal_pending: bool
    auto_renew: bool
    origin: MacReservationOrigin
    raw_origin: str
    resources_used: MacResources
    activated_at: Optional[datetime] = None
    capacity: Optional[MacResources] = None
    model: Optional[str] = None
    end_reason: Optional[MacReservationEndReason] = None
    raw_end_reason: Optional[str] = None
    ended_at: Optional[datetime] = None
    # When the reservation last began waiting for a Mac: at its first charge,
    # or when it moved after its Mac was lost. Kept after a Mac claims it.
    pending_mac_started_at: Optional[datetime] = None
    period_end: Optional[datetime] = None
    period_started_at: Optional[datetime] = None
    reissued_at: Optional[datetime] = None
    renewal_error: Optional[str] = None
    #: Whether automatic renewal also applies when no sandbox uses the Mac.
    auto_renew_when_empty: Optional[bool] = None
    #: The term length in days (1 or 30) the reservation was bought with;
    #: automatic renewal adds one term of this length. ``None`` for a
    #: reservation bought with periods.
    term_days: Optional[int] = None
    #: The software on the reservation's Mac and the create options it
    #: supports, which can differ between the Macs of one organization.
    #: ``None`` when the reservation is not active, when its Mac is offline,
    #: and when the API does not report it. A Mac that has just stopped reporting can
    #: still show its last report.
    software: Optional[MacReservationSoftware] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class MacReservationBatch:
    """``POST /reservations/bulk``: ``requested`` (the request's count), ``reserved``, and one reservation per reserved Mac."""

    requested: int
    reserved: int
    reservations: tuple[MacReservation, ...]


@dataclass(frozen=True, slots=True, kw_only=True)
class ProjectBudget:
    """The monthly spend budget of a project, in US cents at list price.

    ``monthly_limit_cents`` is ``None`` when no budget is set. ``spent_cents``
    and ``evaluated_at`` are ``None`` until the first evaluation of the period;
    ``exceeded_at`` is set once the project reaches its budget and ``stop_at``
    is when its grace period ends.
    """

    #: The first day (UTC) of the current budget period.
    period_start_date: Optional[date] = None
    monthly_limit_cents: Optional[int] = None
    spent_cents: Optional[int] = None
    created_at: Optional[datetime] = None
    updated_at: Optional[datetime] = None
    evaluated_at: Optional[datetime] = None
    exceeded_at: Optional[datetime] = None
    stop_at: Optional[datetime] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class UsageLimit:
    """A limit and the usage counted against it; ``limit`` ``None`` means no limit, except on a count whose limit is not returned."""

    limit: Optional[int]
    usage: int


@dataclass(frozen=True, slots=True, kw_only=True)
class MemberLimits:
    limit: Optional[int]
    usage: int
    #: Invitations that hold a member slot until accepted or declined.
    pending_invitations: int


@dataclass(frozen=True, slots=True, kw_only=True)
class SandboxLimits:
    #: Sandboxes holding a concurrent slot: running ones and admitted ones still
    #: starting (queued or pending included).
    concurrent: UsageLimit
    #: Deprecated: the limit is not returned: ``limit`` is always ``None``. Daytona determines
    #: this limit for each organization; contact support to request a higher limit.
    total: UsageLimit
    #: Work waiting for admission without holding a concurrent slot (creates and
    #: wakes waiting for capacity). Never also counted in ``concurrent``, so the
    #: two are never summed. ``limit`` is ``None`` while queued work has no limit
    #: of its own. ``None`` when the server does not report it.
    queued: Optional[UsageLimit] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class ImageBuildLimits:
    concurrent: UsageLimit


@dataclass(frozen=True, slots=True, kw_only=True)
class StorageLimits:
    #: Deprecated: the limit is not returned: ``limit`` is always ``None``. Daytona determines
    #: this limit for each organization; contact support to request a higher limit.
    volumes: UsageLimit
    #: Deprecated: the limit is not returned: ``limit`` is always ``None``. Daytona determines
    #: this limit for each organization; contact support to request a higher limit.
    images: UsageLimit
    #: Deprecated: the limit is not returned: ``limit`` is always ``None``. Daytona determines
    #: this limit for each organization; contact support to request a higher limit.
    snapshots: UsageLimit


@dataclass(frozen=True, slots=True, kw_only=True)
class SandboxResourceLimits:
    """Per-sandbox maximums for Linux sandboxes: ``max_cores`` in cores and ``max_memory_mib`` in MiB."""

    max_cores: float
    max_memory_mib: int


@dataclass(frozen=True, slots=True, kw_only=True)
class OrganizationLimits:
    """An organization's limits and current usage (``get_limits()``)."""

    sandboxes: SandboxLimits
    image_builds: ImageBuildLimits
    storage: StorageLimits
    secrets_per_project: UsageLimit
    api_keys_per_project: UsageLimit
    api_keys_per_organization: UsageLimit
    sandbox_resources: Optional[SandboxResourceLimits] = None
    #: Mac reservations the organization holds: pending, active or ending. Renewals do not count again.
    mac_reservations: Optional[UsageLimit] = None
    #: Omitted for credentials scoped to a project.
    members: Optional[MemberLimits] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class ProjectApiKeyContext:
    """The project and organization an API key acts in."""

    org_id: str
    org_name: str
    project_name: str


@dataclass(frozen=True, slots=True, kw_only=True)
class ProjectApiKey:
    """An API key's metadata (``current_api_key()``); the token itself is never returned."""

    id: str
    name: str
    project_id: str
    project_permissions: tuple[str, ...]
    created_at: datetime
    context: ProjectApiKeyContext
    created_by: Optional[str] = None
    expires_at: Optional[datetime] = None
    last_used_at: Optional[datetime] = None
    revoked_at: Optional[datetime] = None
    #: The recognizable leading and trailing token characters, when available.
    key_prefix: Optional[str] = None
    key_suffix: Optional[str] = None
    service_account_id: Optional[str] = None
    service_account_name: Optional[str] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class AuditActionGroup:
    """The actions the audit log can record against one target type."""

    target_type: str
    actions: tuple[str, ...]


@dataclass(frozen=True, slots=True, kw_only=True)
class AuditActionList:
    targets: tuple[AuditActionGroup, ...]


@dataclass(frozen=True, kw_only=True, slots=True)
class RegistryImageSource:
    """An image imported from a registry reference."""

    ref: str
    type: Literal["registry"] = "registry"


@dataclass(frozen=True, kw_only=True, slots=True)
class DockerfileImageSource:
    """An image built from a Dockerfile and its uploaded build context."""

    dockerfile: str
    type: Literal["dockerfile"] = "dockerfile"


@dataclass(frozen=True, kw_only=True, slots=True)
class NamedImageSource:
    """An image that names another image."""

    name: str
    type: Literal["named"] = "named"


@dataclass(frozen=True, kw_only=True, slots=True)
class ManifestImageSource:
    """An image described by a named manifest."""

    name: str
    type: Literal["manifest"] = "manifest"


@dataclass(frozen=True, kw_only=True, slots=True)
class UnknownImageSource:
    """A source kind this SDK release does not know (a later API added it).

    ``raw_type`` is the wire ``source.type``; the source's other fields are not
    read. Handle it as "some other source" rather than treating it as an error.
    """

    raw_type: str
    type: Literal["unknown"] = "unknown"


ImageSource = Union[
    RegistryImageSource,
    DockerfileImageSource,
    NamedImageSource,
    ManifestImageSource,
    UnknownImageSource,
]


class BuilderSandboxOptions(TypedDict, total=False):
    """The builder that makes an image: ``builder_sandbox`` on
    ``images.build()``, ``images.build_from_context()`` and ``images.pull()``::

        images.pull("python:3.12", name="py312", builder_sandbox={"region": "<region>"})

    ``region`` is the region the build or import runs in: an ID that
    ``daytona region list`` shows, but not a group of regions such as
    ``earth``. It follows :meth:`AsyncDaytona.create`'s rule, so omitted,
    ``None``, blank or ``local`` uses the project's default region. To choose
    where a sandbox runs, set the region when you create it.
    """

    region: Optional[str]


@dataclass(frozen=True, slots=True, kw_only=True)
class ImageBuild:
    """One build of an image: one run of its Dockerfile on a dedicated builder.

    ``status``, ``cause`` and ``charge_status`` hold the values this release
    knows, or ``"unknown"``; the wire value is kept on the ``raw_*`` sibling.
    ``cause`` and ``error`` are set only for a failed build; ``ended_at`` and
    ``billable`` are ``None`` while the build runs. ``duration_seconds`` is how
    long the build ran, or, while it runs, the time elapsed so far. A build
    that failed because of the platform is not charged.
    """

    id: str
    image_id: str
    status: ImageBuildStatus
    raw_status: str
    #: The builder's reserved CPU, in cores.
    cpu: float
    #: The builder's reserved memory, in MiB.
    memory_mib: int
    #: The region the build ran in.
    region: str
    started_at: datetime
    duration_seconds: int
    charge_status: ImageBuildChargeStatus
    raw_charge_status: str
    created_at: datetime
    updated_at: datetime
    cause: Optional[ImageBuildCause] = None
    raw_cause: Optional[str] = None
    error: Optional[str] = None
    ended_at: Optional[datetime] = None
    billable: Optional[bool] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class Image:
    id: str
    name: Optional[str]
    # queued | pending | building | ready | failed (open): the pipeline state
    # of the artifact at its current `format_version`. `queued` waits for a
    # builder slot, `pending` was handed to a builder queue.
    status: ImageStatus
    #: Deprecated: the Daytona API will stop returning image and snapshot
    #: regions. To choose where a sandbox runs, set the region when you create
    #: it. If you chose a region when you made the image or snapshot, keep that
    #: value and use it. Empty when the API does not return it.
    region: str = ""
    anonymous: bool
    retention: ArtifactRetention
    raw_retention: str
    #: The sandbox class the image boots (open vocabulary).
    sandbox_class: str
    #: Deprecated: the Daytona API will stop returning image and snapshot
    #: regions. To choose where a sandbox runs, set the region when you create
    #: it. If you chose a region when you made the image or snapshot, keep that
    #: value and use it. Empty when the API does not return it.
    available_in: tuple[str, ...] = ()
    #: How the image was created (open vocabulary: registry, dockerfile, capture, ...).
    origin: str
    created_at: datetime
    updated_at: datetime
    error: Optional[str] = None
    expires_at: Optional[datetime] = None
    source: Optional[ImageSource] = None
    bytes: Optional[int] = None
    layer_count: Optional[int] = None
    # The image format: 1 for images imported from Daytona v0, 2 for the
    # current format. None when omitted by the API.
    format_version: Optional[int] = None
    # `format_version` is below the current one: the image converts on its
    # first Linux sandbox create, or ahead of time with `POST /images/{id}/convert`;
    # other operations refuse it with `IMAGE_FORMAT_OUTDATED` until then.
    format_outdated: bool = False
    # A platform image: published by Daytona and visible to every project.
    platform: bool = False
    # The platform default for its class: the image an imageless create boots.
    default: bool = False
    # A deprecated platform image: still boots and resolves by id, but no
    # longer listed by `list(platform="true")` or chosen as the default.
    deprecated: bool = False
    # The disk size in MiB that a sandbox created from this image gets when
    # the create omits `disk_mib`. Set for macOS snapshots; None for every
    # other image or when unavailable.
    disk_mib: Optional[int] = None
    # The image's newest build; None for an image that was not built from a
    # Dockerfile (every platform image included). In `list()` results it is
    # read from the search index, so it can briefly lag a build that just
    # started or ended; `get()` reads it at once.
    last_build: Optional[ImageBuild] = None
    #: When a builder started the build; ``None`` before it starts.
    build_started_at: Optional[datetime] = None
    #: Seconds the build waited for a builder (a measurement of the past,
    #: never an estimate); ``None`` before it starts.
    queue_wait_seconds: Optional[int] = None


@dataclass(frozen=True, slots=True, kw_only=True)
class Snapshot:
    id: str
    name: str
    status: str
    #: Deprecated: the Daytona API will stop returning image and snapshot
    #: regions. To choose where a sandbox runs, set the region when you create
    #: it. If you chose a region when you made the image or snapshot, keep that
    #: value and use it. Empty when the API does not return it.
    region: str = ""
    kind: SnapshotKind
    raw_kind: str
    sandbox_class: SnapshotClass
    raw_sandbox_class: str
    #: Deprecated: the Daytona API will stop returning image and snapshot
    #: regions. To choose where a sandbox runs, set the region when you create
    #: it. If you chose a region when you made the image or snapshot, keep that
    #: value and use it. Empty when the API does not return it.
    available_in: tuple[str, ...] = ()
    created_at: datetime
    updated_at: datetime
    error: Optional[str] = None
    bytes: Optional[int] = None
    memory_bytes: Optional[int] = None
    sandbox_id: Optional[str] = None
    #: Measured disk data of the snapshot, in bytes, when reported.
    disk_bytes: Optional[int] = None


@dataclass(frozen=True, kw_only=True)
class SandboxLifecycle:
    """Lifecycle policy as the API reports it.

    ``timeout_seconds`` is the timeout duration; ``timeout_at`` is the current absolute deadline it
    derives. On a handle a ``create*()`` method returned, these are the values
    as the create set them. The server restarts that countdown and the idle
    clock when the sandbox first starts, which can happen after the create
    returned even when the handle's ``state`` already reads ``started``; then
    ``timeout_at``, ``idle_timeout_at`` and ``last_activity_at`` move, and
    ``refresh_data()`` reads the new values. ``idle_timeout_at`` is when ``on_idle_timeout`` becomes eligible
    to fire — ``last_activity_at + idle_expiry_seconds`` — and any activity
    (traffic, SSH, a non-PTY process or code execution started through the
    process API that is still running — ``exec``, ``process.start``,
    ``run_code`` and interpreter executions included — or
    :meth:`AsyncSandbox.reset_idle_timer`) pushes it; ``None``
    when the idle pair is not armed or the sandbox has never been active.
    ``timeout_at``, ``idle_timeout_at``, ``last_activity_at`` and
    ``last_activity_source`` are server-derived and read-only. An action the
    SDK does not know yet (a newer server) is passed through as its wire
    string. ``wake_on_request`` reports whether incoming authenticated toolbox, SSH and private-preview
    requests start or resume the sandbox; set it with
    ``update_lifecycle_policy(wake_on_request=...)``.
    """

    wake_on_request: bool
    timeout_seconds: Optional[int] = None
    on_timeout: Optional[str] = None
    timeout_at: Optional[datetime] = None
    idle_expiry_seconds: Optional[int] = None
    on_idle_timeout: Optional[str] = None
    idle_timeout_at: Optional[datetime] = None
    last_activity_at: Optional[datetime] = None
    last_activity_source: Optional[str] = None


@dataclass(frozen=True, kw_only=True)
class TerminalSize:
    """PTY terminal dimensions, in character cells. A size you pass has
    ``cols`` and ``rows`` each an integer from 1 to 65535 (checked before the
    request); a Windows sandbox takes at most 32767 and refuses a larger one
    with :class:`~daytona.v2.errors.BadRequestError`. A size the sandbox
    reports (a process's ``terminal``) may be any positive 32-bit integer.
    """

    cols: int
    rows: int


@dataclass(frozen=True, kw_only=True)
class ProcessInfo:
    """Process metadata, as ``process.get()`` / ``process.list()`` report it.

    Enum-backed fields are normalized to the values this release knows plus
    ``"unknown"``; the wire value is kept on the ``raw_*`` sibling.
    ``signal`` is a bare name (``"TERM"``), like ``WaitResult.signal``.
    """

    id: str
    kind: ProcessReportedKind
    raw_kind: str
    state: ProcessState
    raw_state: str
    cwd: str
    stdin: ProcessStdinMode
    raw_stdin: str
    keep_logs: ProcessKeepLogs
    raw_keep_logs: str
    created_at: datetime
    system: bool = False
    name: Optional[str] = None
    tag: Optional[str] = None
    """The tag the process was created with; a session command carries its session's tag. Never changes."""
    pid: Optional[int] = None
    session_id: Optional[str] = None
    shell_command: Optional[str] = None
    argv: Optional[tuple[str, ...]] = None
    code: Optional[str] = None
    language: Optional[str] = None
    shell: Optional[str] = None
    resolved_shell: Optional[str] = None
    login: Optional[bool] = None
    user: Optional[str] = None
    execution_timeout: Optional[float] = None
    """Server-side deadline in seconds."""
    terminal: Optional[TerminalSize] = None
    exit_code: Optional[int] = None
    signal: Optional[str] = None
    reason: Optional[ProcessReason] = None
    raw_reason: Optional[str] = None
    started_at: Optional[datetime] = None
    exited_at: Optional[datetime] = None
    truncated_head: bool = False
    first_available_cursor: Optional[str] = None
    last_cursor: Optional[str] = None


class ProcessHandleJSON(TypedDict):
    """A process handle's serialized identity (``handle.to_json()``).

    Reconnect with ``sandbox.process.connect(value)``; the same camelCase
    shape the TypeScript SDK produces and reads.
    """

    sandboxId: str
    processId: str
    kind: NotRequired[ProcessKind]


class SessionJSON(TypedDict):
    """A shell session's serialized identity (``session.to_json()``).

    Reconnect with ``sandbox.process.connect_session(value)``.
    """

    sandboxId: str
    sessionId: str


@dataclass(frozen=True, kw_only=True)
class WaitResult:
    """How a process ended, or ``reason="timed_out"`` when the wait expired first.

    ``exit_code`` and ``signal`` are set only when the sandbox reported them;
    the SDK never fills them in. ``reason`` is normalized (``"unknown"`` for a
    value this release does not know, kept on ``raw_reason``).
    """

    reason: ProcessReason
    exit_code: Optional[int] = None
    signal: Optional[str] = None
    raw_reason: Optional[str] = None


@dataclass(frozen=True, kw_only=True)
class DockerStatus:
    owner: DockerOwner
    raw_owner: str
    state: DockerState
    raw_state: str
    process_id: Optional[str] = None
    reason: Optional[str] = None


class InterpreterContextJSON(TypedDict):
    """An interpreter context's serialized identity (``context.to_json()``).

    The same camelCase shape the TypeScript SDK produces and reads.
    """

    sandboxId: str
    contextId: str
    language: str


@dataclass(frozen=True, kw_only=True)
class LogFrame:
    """One replayable process log frame."""

    cursor: str
    channel: str
    data: str
    timestamp_ms: int
    """When the frame was written, in Unix milliseconds."""


@dataclass(frozen=True, kw_only=True)
class StreamLogFrameEvent:
    """``stream_logs()``: one log frame."""

    frame: LogFrame
    cursor: str
    type: Literal["log"] = "log"


@dataclass(frozen=True, kw_only=True)
class StreamLogStateEvent:
    """``stream_logs()``: the process became terminal."""

    result: WaitResult
    cursor: str
    type: Literal["state"] = "state"


@dataclass(frozen=True, kw_only=True)
class StreamLogWarningEvent:
    """``stream_logs()``: frames before ``first_available_cursor`` were evicted."""

    message: str
    cursor: str
    first_available_cursor: str
    type: Literal["warning"] = "warning"


@dataclass(frozen=True, kw_only=True)
class StreamLogEofEvent:
    """``stream_logs()``: the log is complete; the stream ends after this event."""

    cursor: str
    type: Literal["eof"] = "eof"


StreamLogEvent = Union[StreamLogFrameEvent, StreamLogStateEvent, StreamLogWarningEvent, StreamLogEofEvent]


@dataclass(frozen=True, slots=True, kw_only=True)
class FilesystemEvent:
    type: FilesystemEventType
    name: str
    is_dir: bool
    timestamp_ms: int
    """When the change happened, in Unix milliseconds."""


@dataclass(frozen=True, kw_only=True)
class LogPage:
    """A cursor-addressed process log page."""

    items: tuple[LogFrame, ...]
    next_cursor: str
    """The cursor to pass to the next ``logs()`` call to continue after this page."""
    truncated_head: bool
    """Whether retention removed frames older than this page."""
    eof: bool
    """Whether the process has ended and no frame follows this page."""
    first_available_cursor: Optional[str] = None
    """The cursor of the oldest frame still kept, when older ones were removed."""


@dataclass(frozen=True, kw_only=True)
class BulkWriteFile:
    path: str
    bytes: int


@dataclass(frozen=True, kw_only=True)
class BulkWriteResult:
    files: tuple[BulkWriteFile, ...]
    """The files written."""
    errors: tuple[str, ...]
    """One message per file that was not written."""


@dataclass(frozen=True, kw_only=True)
class BulkReadError:
    path: str
    message: str
    code: Optional[str] = None
    source: Optional[str] = None


@dataclass(frozen=True, kw_only=True)
class BulkReadResult:
    files: Dict[str, bytes]
    errors: tuple[BulkReadError, ...] = ()


@dataclass(frozen=True, kw_only=True)
class FileInfo:
    """One filesystem entry (``fs.list()`` / ``fs.stat()``)."""

    name: str
    path: str
    size: int
    is_dir: bool
    mode: str
    """Symbolic file mode, e.g. ``-rw-r--r--``."""
    permissions: str
    """Octal permission bits, e.g. ``0644``."""
    owner: str
    group: str
    modified_at: datetime
    mod_time: str
    """The modification time as the sandbox formats it; prefer ``modified_at``."""


@dataclass(frozen=True, kw_only=True)
class FileMatch:
    """One matching line from ``fs.grep()``."""

    file: str
    line: int
    """One-based line number."""
    content: str


@dataclass(frozen=True, kw_only=True)
class ReplaceResult:
    """One file's outcome from ``fs.replace()``."""

    file: str
    success: bool
    error: Optional[str] = None


@dataclass(frozen=True, kw_only=True)
class GitFileStatus:
    """One entry of ``GitStatus.file_status``."""

    name: str
    staging: str
    worktree: str
    extra: str
    """For a rename, the original path; otherwise empty."""


@dataclass(frozen=True, kw_only=True)
class GitStatus:
    current_branch: str
    ahead: int
    behind: int
    branch_published: bool
    file_status: tuple[GitFileStatus, ...]


@dataclass(frozen=True, kw_only=True)
class GitCommitResponse:
    hash: str


@dataclass(frozen=True, kw_only=True)
class GitCommit:
    """One commit from ``git.history()``."""

    hash: str
    message: str
    author: str
    email: str
    timestamp: datetime


@dataclass(frozen=True, kw_only=True)
class GitRemote:
    name: str
    url: str


@dataclass(frozen=True, kw_only=True)
class SystemMetrics:
    """One snapshot of the sandbox's resource usage (``sandbox.metrics()``)."""

    timestamp: datetime
    cpu_count: int
    cpu_utilization: float
    """Fraction of total CPU capacity in use, between 0 and 1."""
    memory_usage_bytes: int
    memory_total_bytes: int
    disk_usage_bytes: int
    disk_total_bytes: int


@dataclass(frozen=True, kw_only=True)
class ProcessResult(WaitResult):
    """``process.run()`` result: how the process ended plus its collected output."""

    process_id: str
    stdout: str = ""
    stderr: str = ""
    output: str = ""
    logs: tuple[LogFrame, ...] = ()
    """The log frames the output was collected from."""


@dataclass(frozen=True, kw_only=True)
class InterpreterProcess(WaitResult):
    process_id: Optional[str] = None
    """The code execution's process; ``None`` when the run timed out while
    queued behind earlier runs of its context and was never submitted."""


@dataclass(frozen=True, kw_only=True)
class InterpreterLogs:
    stdout: str = ""
    stderr: str = ""


@dataclass(frozen=True, kw_only=True)
class InterpreterError:
    name: str
    value: str
    traceback: tuple[str, ...] = ()


@dataclass(frozen=True, kw_only=True)
class InterpreterOutput:
    data: JsonObject
    is_main_result: bool
    text: Optional[str] = None
    html: Optional[str] = None
    png: Optional[str] = None
    svg: Optional[str] = None
    json: Optional[JsonValue] = None


@dataclass(frozen=True, kw_only=True)
class InterpreterResult:
    """Interpreter run result."""

    process: InterpreterProcess
    results: tuple[InterpreterOutput, ...] = ()
    logs: InterpreterLogs = field(default_factory=InterpreterLogs)
    error: Optional[InterpreterError] = None


@dataclass(frozen=True, slots=True)
class _InterpreterContextBinding:
    runner: Callable[[str, Optional[str], Optional[float]], Awaitable[InterpreterResult]]
    closer: Callable[[], Awaitable[None]]


class AsyncInterpreterContext:
    """An interpreter context: kernel state of its own in one sandbox.

    Built by the interpreter service (``create_context()``,
    ``connect_context()``, ``list_contexts()``), never directly. Serialize it
    with :meth:`to_json` and reconnect with ``interpreter.connect_context()``.
    """

    def __init__(self, _sandbox_id: str, _context_id: str, _language: str) -> None:
        self.sandbox_id: str = _sandbox_id
        self.context_id: str = _context_id
        self.language: str = _language
        self._binding: Optional[_InterpreterContextBinding] = None

    def __repr__(self) -> str:
        return (
            f"AsyncInterpreterContext(sandbox_id={self.sandbox_id!r}, "
            f"context_id={self.context_id!r}, language={self.language!r})"
        )

    def __eq__(self, other: object) -> bool:
        return isinstance(other, AsyncInterpreterContext) and (
            other.sandbox_id,
            other.context_id,
            other.language,
        ) == (self.sandbox_id, self.context_id, self.language)

    def __hash__(self) -> int:
        return hash((self.sandbox_id, self.context_id, self.language))

    def _bind(
        self,
        runner: Callable[[str, Optional[str], Optional[float]], Awaitable[InterpreterResult]],
        closer: Callable[[], Awaitable[None]],
    ) -> Self:
        self._binding = _InterpreterContextBinding(runner=runner, closer=closer)
        return self

    def _require_binding(self) -> _InterpreterContextBinding:
        if self._binding is None:
            raise create_error(
                "interpreter context is not bound to a sandbox transport", 400, "BAD_REQUEST", "SDK"
            )
        return self._binding

    def to_json(self) -> InterpreterContextJSON:
        """Return the context's JSON-safe identity for ``interpreter.connect_context()``."""
        return {"sandboxId": self.sandbox_id, "contextId": self.context_id, "language": self.language}

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        await self.close()

    async def run(
        self,
        code: str,
        /,
        *,
        cwd: Optional[str] = None,
        timeout: Optional[float] = None,
    ) -> InterpreterResult:
        """Execute code inside this interpreter context.

        The working directory and environment variables are set when the
        context is created. ``cwd`` cannot change the directory: omit it, or
        pass the context's own directory; a different one raises
        :class:`~daytona.v2.errors.UnsupportedOperationError` (400) and the
        code does not run. If the context vanished, the API's typed
        ``SESSION_NOT_FOUND`` error surfaces unchanged, and once its kernel
        exited (the run that was executing ends with
        ``process.reason == "lost"``) every later run raises
        :class:`~daytona.v2.errors.SessionEndedError` (``SESSION_ENDED``,
        410) until the context is deleted and created again, so the caller can
        recreate the context and decide what code, if any, is safe to rerun. A
        run the sandbox ended before the code reached a kernel raises
        :class:`~daytona.v2.errors.KernelUnavailableError`, or
        :class:`~daytona.v2.errors.SessionEndedError` when the context ended
        while the run waited, as :meth:`AsyncInterpreterService.run`
        describes. ``timeout`` is the caller wait budget in seconds; ``0``
        waits unbounded. A run whose budget runs out while queued behind
        another run in this context returns a result with
        ``process.reason == "timed_out"`` without starting; a code submission
        that outlives the budget left raises
        :class:`~daytona.v2.errors.ClientTimeoutError` (408,
        ``REQUEST_TIMEOUT``); a run whose budget runs out while it runs is
        interrupted, and the SDK waits up to about 15 more seconds (up to
        about 25 when the interrupt has to be retried) for it to stop, as
        :meth:`AsyncInterpreterService.run` describes.
        """
        return await self._require_binding().runner(code, cwd, timeout)

    async def close(self) -> None:
        """Delete this context and its kernel state."""
        await self._require_binding().closer()


@dataclass(frozen=True, kw_only=True)
class PreviewEndpoint:
    """A sandbox HTTP preview endpoint.

    When ``public`` is ``True``, ``url`` opens without any credential (see
    :meth:`~daytona.v2.ports.AsyncPortsService.expose`); otherwise it needs a
    preview token.
    """

    port: int
    public: bool
    url: str
    created_at: Optional[datetime] = None


@dataclass(frozen=True, kw_only=True)
class PreviewLink:
    """Preview URL plus an access token for one sandbox port.

    Send ``token`` in the ``X-Daytona-Preview-Token`` header to reach a private
    endpoint; without a credential it answers 401. Public endpoints set
    ``token`` to ``""`` and need no credential.
    ``expires_at`` is set when the token's expiry is known, else ``None``.

    Example — curl a private endpoint::

        link = await sandbox.ports.preview_link(8080)
        # curl -H "X-Daytona-Preview-Token: <link.token>" <link.url>

    For a private URL that carries its own token (no headers, time-limited),
    use :meth:`~daytona.v2.ports.AsyncPortsService.signed_preview_link`. For a
    URL that opens without any credential, expose the port with
    ``public=True`` (:meth:`~daytona.v2.ports.AsyncPortsService.expose`).
    """

    url: str = field(repr=False)
    token: str = field(repr=False)
    expires_at: Optional[datetime] = None


@dataclass(frozen=True, kw_only=True)
class SignedPreviewLink:
    """Private, time-limited URL for one sandbox port that carries its own token.

    The token is embedded in the hostname, so no request headers are needed,
    but the URL is not credential-free: anyone who holds it can open the port
    until it expires. For a URL that needs no credential, expose the port with
    ``public=True`` (:meth:`~daytona.v2.ports.AsyncPortsService.expose`). The
    link expires at ``expires_at``, which the contract requires
    (a response without it is a ``BadRequestError``). Expire it early with
    :meth:`~daytona.v2.ports.AsyncPortsService.expire_signed_preview_links`,
    which expires every signed preview link of the sandbox.
    """

    url: str = field(repr=False)
    token: str = field(repr=False)
    expires_at: datetime


@dataclass(frozen=True, kw_only=True)
class SandboxAccessToken:
    """A short-lived per-sandbox access token (``POST …/access-token``).

    ``access_token`` is a bearer for sandbox services (toolbox, SSH,
    desktop, private previews) and for the self-service sandbox routes named
    by ``operations`` (``sandbox:stop`` / ``sandbox:pause`` /
    ``sandbox:delete``). It expires at ``expires_at`` and cannot
    be refreshed — mint a fresh one with
    :meth:`~daytona.v2.sandbox.AsyncSandbox.create_access_token` instead. ``ports``
    is the granted private-preview port set; ``None`` means every port.
    """

    access_token: str = field(repr=False)
    token_type: str
    expires_at: datetime
    operations: tuple[str, ...]
    ports: Optional[tuple[int, ...]] = None


SearchSort = Literal[
    "created_at", "updated_at", "last_activity_at", "name", "cores", "memory_mib", "disk_mib"
]
SearchOrder = Literal["asc", "desc"]
SecretSearchSort = Literal["name", "created_at", "updated_at"]
VolumeSearchSort = Literal["created_at", "updated_at", "name", "used_bytes", "last_used_at", "size_gib"]
VolumeSearchStatus = Literal["ready", "deleting", "error"]
SearchTimestamp = Union[str, datetime]
"""A search bound: an RFC 3339 timestamp without a leap second (year 0001-9999,
a real calendar date), checked and sent exactly as written; or a ``datetime``,
sent in UTC, so its UTC instant must fall in years 0001-9999 (a naive one,
whose ``utcoffset()`` is ``None``, is taken as UTC)."""


@dataclass(frozen=True, kw_only=True)
class SandboxSearchFilters:
    """The ``GET /sandboxes/search`` filters (``Daytona.search()``).

    ``states``, ``sandbox_class`` and ``region`` take a single value or a list
    (any-of); ``states`` are the SDK's sandbox states (``started``,
    ``stopped``, ...), sent as the API's status names. ``labels`` is a
    containment match; timestamp starts are inclusive and ends are exclusive.
    """

    q: Optional[str] = None
    states: Optional[Union[SearchSandboxState, Sequence[SearchSandboxState]]] = None
    sandbox_class: Optional[Union[SandboxClass, Sequence[SandboxClass]]] = None
    region: Optional[Union[str, Sequence[str]]] = None
    image_ref: Optional[str] = None
    image_ref_prefix: Optional[str] = None
    labels: Optional[Mapping[str, str]] = None
    #: Filter by persistence; ``None`` leaves both kinds.
    persistent: Optional[bool] = None
    spot: Optional[bool] = None
    forked_from: Optional[str] = None
    #: Bounds on ``cores_max`` (the CPU limit), in cores (1 core = 2 vCPUs; a
    #: macOS core is one Mac CPU).
    min_cores: Optional[float] = None
    max_cores: Optional[float] = None
    min_memory_mib: Optional[int] = None
    max_memory_mib: Optional[int] = None
    min_disk_mib: Optional[int] = None
    max_disk_mib: Optional[int] = None
    created_start_at: Optional[SearchTimestamp] = None
    created_end_at: Optional[SearchTimestamp] = None
    updated_start_at: Optional[SearchTimestamp] = None
    updated_end_at: Optional[SearchTimestamp] = None
    last_activity_start_at: Optional[SearchTimestamp] = None
    last_activity_end_at: Optional[SearchTimestamp] = None
    sort: Optional[SearchSort] = None
    order: Optional[SearchOrder] = None


@dataclass(frozen=True, kw_only=True)
class SearchSandboxesOptions(SandboxSearchFilters):
    """Every ``Daytona.search()`` parameter (``GET /sandboxes/search``)."""

    name_prefix: Optional[str] = None
    id_prefix: Optional[str] = None
    cursor: Optional[str] = None
    limit: Optional[int] = None


@dataclass(frozen=True, kw_only=True)
class ListSandboxesOptions:
    """Every ``Daytona.list()`` / ``iter()`` parameter: one page of sandboxes."""

    cursor: Optional[str] = None
    limit: Optional[int] = None


class CreateReservationRequest(TypedDict):
    """Wire body of ``POST /reservations`` (API schema ``CreateReservationRequest``).

    ``region_id`` is required.
    """

    region_id: str
    model: NotRequired[Optional[str]]
    auto_renew: NotRequired[Optional[bool]]
    auto_renew_when_empty: NotRequired[bool]
    periods: NotRequired[Optional[int]]
    term_days: NotRequired[Literal[1, 30]]


class CreateReservationsBulkRequest(TypedDict):
    """Wire body of ``POST /reservations/bulk`` (API schema ``CreateReservationsBulkRequest``)."""

    region_id: str
    count: int
    min_count: NotRequired[Optional[int]]
    model: NotRequired[Optional[str]]
    auto_renew: NotRequired[Optional[bool]]
    auto_renew_when_empty: NotRequired[bool]
    periods: NotRequired[Optional[int]]
    term_days: NotRequired[Literal[1, 30]]


class CreateReservationRenewalRequest(TypedDict):
    """Wire body of ``POST /reservations/{id}/renew``."""

    periods: NotRequired[Optional[int]]


class UpdateReservationRequest(TypedDict):
    """Wire body of ``PATCH /reservations/{id}`` (API schema ``UpdateReservationRequest``)."""

    auto_renew: NotRequired[Optional[bool]]
    auto_renew_when_empty: NotRequired[Optional[bool]]
