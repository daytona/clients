# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import asyncio
import contextlib
import dataclasses
import enum
import math
import re
import time
import uuid
from collections.abc import Mapping as MappingABC
from collections.abc import Sequence as SequenceABC
from datetime import datetime, timezone
from enum import Enum
from typing import (
    Awaitable,
    Callable,
    ClassVar,
    Dict,
    Final,
    Literal,
    Mapping,
    Optional,
    Sequence,
    Tuple,
    Union,
    get_args,
)
from urllib.parse import SplitResult, quote, urlsplit

import anyio
from typing_extensions import Self, assert_never

from . import _clock
from ._api_core import (
    expect_create_image_resp,
    expect_create_snapshot_resp,
    expect_fork_resp,
    expect_image,
    expect_sandbox_lifecycle_policy,
    expect_snapshot,
    sandbox_detail_wire,
)
from ._body_limit import DEFAULT_MAX_RESPONSE_BYTES
from ._capacity_retry import send_with_capacity_retry
from ._core import (
    LIFECYCLE_ACTION_FIELDS,
    MAX_SAFE_INTEGER,
    WAIT_READ_SLACK_SECONDS,
    RequestSpec,
    TransportPayload,
    api_supplied_url_allowed,
    artifact_ref_from_wire,
    assert_lifecycle_class_support,
    check_env_key,
    check_env_value,
    check_labels,
    enum_str,
    expect_object,
    expect_system_metrics,
    finite_number,
    has_surrogate,
    header_text,
    idempotency_key_text,
    image_options_body,
    lifecycle_body,
    mib_to_gib,
    parse_lifecycle,
    parse_snapshot,
    parse_timestamp,
    path_segment,
    preview_port,
    rfc3339,
    sandbox_state,
    wait_budget_seconds,
)
from ._desktop_core import desktop_settings_from_wire
from ._events import (
    WaitHub,
    WaitOutcome,
    _evaluate,
    _TargetPredicate,
    _terminal_error,
    endpoint_from_headers,
    is_batch_request_failure,
    refuse_unreadable_id,
    region_of,
    wait_query_key,
)
from ._gen.api import (
    Sandbox as SandboxDto,
)
from ._gen.api import (
    SandboxListItem,
    SignSandboxFileUrlRequest,
)
from ._read_retry import ReadRetry, retry_after_seconds
from ._timestamps import rfc3339_timestamp
from ._transition_retry import send_with_transition_retry
from ._transport import AsyncTransport
from ._wait import WAIT_FOR_STATE_MAX_INTERVAL_S, WAIT_FOR_STATE_MIN_INTERVAL_S, PollSpacing
from .build_logs import (
    BuildLogEventCallback,
    BuildLogFollowResult,
    BuildLogsCallback,
    follow_build_logs,
    read_build_logs,
)
from .computer_use import AsyncComputerUseService
from .desktop import DesktopSettings
from .docker import AsyncDockerService
from .errors import (
    ClientClosedError,
    ClientTimeoutError,
    DaytonaError,
    NotFoundError,
    QueueTimeoutError,
    RequestTimeoutError,
    SandboxNotRunningError,
    SandboxStartFailedError,
    SandboxTerminalStateError,
    create_error,
)
from .filesystem import AsyncFileSystemService
from .git import AsyncGitService
from .interpreter import AsyncInterpreterService
from .mcp import AsyncSandboxMcpService
from .network_policy import parse_network_policy_response, serialize_network_policy_input
from .ports import AsyncPortsService
from .process import AsyncProcessService, AsyncPtyService
from .sandbox_secrets import (
    parse_sandbox_secrets_response,
    serialize_sandbox_secrets_input,
)
from .sandbox_volumes import AsyncSandboxVolumesService
from .types import (
    DEFAULT_SANDBOX_TERMINAL_STATES,
    ArtifactRefJSON,
    AsyncInterpreterContext,
    Image,
    ImageRef,
    InterpreterContextJSON,
    InterpreterResult,
    JsonObject,
    JsonValue,
    LifecycleAction,
    LifecyclePolicyOptions,
    MacBootMode,
    NetworkPolicyInfo,
    NetworkPolicyInput,
    ProcessResult,
    RunKeepLogs,
    SandboxAccessToken,
    SandboxClass,
    SandboxHandleJSON,
    SandboxLastError,
    SandboxLifecycle,
    SandboxLifecycleJSON,
    SandboxSecretAttachment,
    SandboxSecretsInfo,
    SandboxState,
    SandboxWaitState,
    Snapshot,
    SnapshotRef,
    StdinMode,
    SystemMetrics,
    _SandboxInfo,
)

CODE_TOOLBOX_LANGUAGE_LABEL = "code-toolbox-language"
_CUSTOM_TOOLBOX_PRESIGNED_FILE_URLS_MESSAGE = (
    "pre-signed URLs require the API-provided toolbox URL or a sandbox-scoped URL template"
)
WAIT_FOR_STATE_SLICE_MS = 30_000
# A failed pause returns to ``started`` and an unfinished resume ends ``stopped``;
# after those requests each state means failure, not something to keep waiting past.
_PAUSE_TERMINAL_STATES: tuple[SandboxState, ...] = (*DEFAULT_SANDBOX_TERMINAL_STATES, "started")
_RESUME_TERMINAL_STATES: tuple[SandboxState, ...] = (*DEFAULT_SANDBOX_TERMINAL_STATES, "stopped")
_RESTART_START_TERMINAL_STATES: tuple[SandboxState, ...] = (*_RESUME_TERMINAL_STATES, "paused")
# A restart ends in ``started``, the state it begins in, so a ``started`` seen
# before the sandbox left it is the state before the restart: the wait first
# sees the sandbox leave ``started``, then come back through its start.
# ``creating`` (the start's ``assigned``) is no wait state of the public
# surface; a wait of several targets reads without ``wait=``, so it may name it.
_RESTART_LEFT_STARTED_STATES: tuple[SandboxState, ...] = (
    "stopping",
    "stopped",
    "queued",
    "creating",
    "starting",
)
_RESTART_START_STATES: tuple[SandboxState, ...] = ("queued", "creating", "starting", "started")
# The status a restart is accepted with when the sandbox reboots in place (a
# GPU sandbox that runs in a virtual machine): it stays ``started`` through the
# reboot, and its toolbox answers again once the rebooted guest is up.
_RESTART_IN_PLACE_STATUS: Final = "running"
# The toolbox probes of an in-place restart: each bounded by this (and the
# wait's deadline), and started no sooner than the spacing after the one before.
_RESTART_PROBE_TIMEOUT_S: Final = 10.0
_RESTART_PROBE_INTERVAL_S: Final = 0.5
# The terminal states a read that lags behind an events report cannot show by
# lagging. The operation-specific ones (``started`` for a pause, ``stopped`` /
# ``paused`` for a start) are also the state before the operation, so only a
# long-poll read decides them.
_IRREVERSIBLE_STATES: frozenset[SandboxState] = frozenset(DEFAULT_SANDBOX_TERMINAL_STATES)
SANDBOX_TOKEN_REFRESH_LEAD_SECONDS = 60.0
#: After a failed proactive refresh of a still-valid sandbox token, how long
#: requests keep using that token before the refresh is tried again (longer
#: when the API's retry hint says so).
SANDBOX_TOKEN_REFRESH_RETRY_SECONDS = 5.0


class _SandboxTokenAuth:
    """The transport-facing half of the sandbox token refresh loop.

    Bound to the sandbox handle's scoped toolbox transport when the handle can
    mint (an API transport with a project key, and no caller-supplied
    ``access_token``). ``bearer()`` runs before every sandbox service request;
    ``on_unauthorized()`` runs at most once per request after a 401.
    """

    def __init__(self, sandbox: AsyncSandbox) -> None:
        self._sandbox = sandbox

    async def bearer(self) -> Optional[str]:
        return await self._sandbox._sandbox_token_bearer()

    async def on_unauthorized(self, failed_token: Optional[str]) -> Optional[str]:
        return await self._sandbox._sandbox_token_remint(failed_token)


class _Unset(enum.Enum):
    """``_update``'s "leave this field as it is" marker (``None`` is a value)."""

    UNSET = 0


_UNSET = _Unset.UNSET


class AsyncSandbox:
    """A sandbox handle with process/fs/git/interpreter/pty namespaces.

    Built by the client (``create*()``, ``get()``, ``list()``, ``fork()``); the
    constructor is internal. Observed metadata is read-only and changes only
    when the SDK reads the sandbox again (``refresh_data()``, a wait).
    """

    # Metadata getters the generated synchronous ``Sandbox`` reads directly: each
    # returns a field of an immutable snapshot the loop replaces whole.
    _SYNC_DIRECT_PROPERTIES: ClassVar[frozenset[str]] = frozenset(
        {
            "id",
            "name",
            "state",
            "raw_state",
            "image",
            "snapshot",
            "image_build_id",
            "region",
            "labels",
            "cpu",
            "cpu_max",
            "memory",
            "memory_max",
            "memory_mib",
            "memory_max_mib",
            "disk",
            "disk_max",
            "disk_mib",
            "disk_max_mib",
            "sandbox_class",
            "raw_sandbox_class",
            "mac_boot_mode",
            "persistent",
            "kvm",
            "desktop",
            "spot",
            "spot_evicted_at",
            "gpu_count",
            "gpu_type",
            "lifecycle_policy",
            "forked_from",
            "reservation_id",
            "ca_certificate_fingerprints",
            "user",
            "error",
            "start_pending",
            "last_error",
            "raw_last_error",
            "start_timeout_at",
            "ssh_gateway_host",
            "ssh_gateway_port",
            "created_at",
            "updated_at",
            "started_at",
            "stopped_at",
            "access_token",
            "access_token_expires_at",
        }
    )

    def __init__(
        self,
        _info: _SandboxInfo,
        _api: Optional[AsyncTransport],
        _toolbox: Optional[AsyncTransport],
        *,
        _toolbox_owner: Optional[AsyncTransport] = None,
        _toolbox_url: Optional[str] = None,
        _language: Optional[str] = None,
        _access_token: Optional[str] = None,
        _toolbox_base_url: Optional[str] = None,
        _toolbox_token: Optional[str] = None,
        _direct_toolbox_url: Optional[str] = None,
        _request_timeout: Optional[float] = None,
        _access_token_expires_at: Optional[datetime | str] = None,
        _access_token_caller_supplied: Optional[bool] = None,
        _hub: Optional[WaitHub] = None,
        _hub_provider: Optional[Callable[[], Optional[WaitHub]]] = None,
    ) -> None:
        api = _api
        access_token = _access_token
        info = _info
        if info.region is None:
            region = region_of(info.id)
            if region != "_":
                info = dataclasses.replace(info, region=region)
        self._info = info
        self._access_token = access_token
        self._access_token_expires_at = parse_timestamp(_access_token_expires_at)
        # Unstated (None) defaults to "an explicitly passed token is the
        # caller's": only the SDK's own construction paths, whose token came
        # from the create response, pass False — the TS twin's
        # accessTokenFromCreate shape. A wrong default here silently replaces
        # a caller's scoped credential with a freshly minted full-grant one.
        access_token_caller_supplied = _access_token_caller_supplied
        if access_token_caller_supplied is None:
            access_token_caller_supplied = access_token is not None
        self._access_token_caller_supplied = access_token_caller_supplied
        api_transport_has_credential = api is not None and (
            bool(getattr(api, "token", None))
            or getattr(api, "auth_provider", None) is not None
            or getattr(api, "_auth", None) is not None
        )
        # A caller-supplied token is NEVER silently replaced; everything else
        # with an API credential (a key, or a JWT client's project token)
        # mints and refreshes sandbox access tokens
        # transparently.
        self._sandbox_token_mintable = not access_token_caller_supplied and api_transport_has_credential
        self._sandbox_token_lock = asyncio.Lock()
        self._sandbox_token_mint: Optional[asyncio.Task[str]] = None
        self._sandbox_token_mint_unsupported = False
        # When a failed proactive refresh may be tried again (`_clock`).
        self._sandbox_token_refresh_after: Optional[float] = None
        self._toolbox_proxy_url = _toolbox_url
        self._direct_toolbox_url = _direct_toolbox_url
        self._toolbox_base_url = _toolbox_base_url
        self._toolbox_token = _toolbox_token or access_token
        self._request_timeout = _request_timeout
        self._api = api
        self._toolbox = _toolbox
        self._toolbox_owner = _toolbox_owner
        self._language = _language
        self._hub = _hub
        self._hub_provider = _hub_provider
        self._process: Optional[AsyncProcessService] = None
        self._fs: Optional[AsyncFileSystemService] = None
        self._git: Optional[AsyncGitService] = None
        self._interpreter: Optional[AsyncInterpreterService] = None
        self._pty: Optional[AsyncPtyService] = None
        self._computer_use: Optional[AsyncComputerUseService] = None
        self._docker: Optional[AsyncDockerService] = None
        self._ports: Optional[AsyncPortsService] = None
        self._volumes: Optional[AsyncSandboxVolumesService] = None
        # The wakes (start, resume, restart) accepted on this handle, and the
        # latest version one was accepted at: an observation older than it
        # never overwrites the handle's wake fields (``_keep_wake_fields``).
        # A stop accepted at a later version supersedes them; a wake accepted
        # before it (a delayed answer) is not adopted (``_adopt_wake``).
        self._wakes = 0
        self._wake_version: Optional[int] = None
        self._stop_version: Optional[int] = None
        # The latest version an observation showed a pending start at (a wake
        # another caller sent): a stop accepted before it does not cancel it.
        self._pending_version: Optional[int] = None
        # The highest version any observation showed: a lagging read lowers
        # ``_info.version`` but never this (``_adopt_wake``).
        self._seen_version: Optional[int] = self._info.version
        # The order this handle sent its lifecycle requests in, and where its
        # latest stop went out: an unversioned wake answer whose request went
        # out before that stop is one the stop cancelled (``_adopt_wake``).
        self._submissions = 0
        self._stop_submitted = 0
        self._bind_sandbox_token_auth()

    def _bind_sandbox_token_auth(self) -> None:
        if self._toolbox is None:
            return
        # A transport adopted from another handle (refresh_data) may carry that
        # handle's minting provider; a non-mintable handle clears it so a
        # caller-supplied scoped token is never silently replaced.
        if self._sandbox_token_mintable:
            self._toolbox.auth_provider = _SandboxTokenAuth(self)
        else:
            self._toolbox.auth_provider = None

    def _update(
        self,
        *,
        state: Union[SandboxState, _Unset] = _UNSET,
        raw_state: Union[Optional[str], _Unset] = _UNSET,
        error: Union[Optional[str], _Unset] = _UNSET,
        labels: Union[Optional[Mapping[str, str]], _Unset] = _UNSET,
        sandbox_class: Union[
            Optional[Literal["linux", "macos", "windows", "gpu", "unknown"]], _Unset
        ] = _UNSET,
        raw_sandbox_class: Union[Optional[str], _Unset] = _UNSET,
        persistent: Union[Optional[bool], _Unset] = _UNSET,
        lifecycle_policy: Union[Optional[SandboxLifecycle], _Unset] = _UNSET,
        wire_timestamps: Union[Mapping[str, str], _Unset] = _UNSET,
        start_pending: Union[Optional[bool], _Unset] = _UNSET,
        raw_last_error: Union[Optional[str], _Unset] = _UNSET,
        start_timeout_at: Union[Optional[datetime], _Unset] = _UNSET,
        version: Union[Optional[int], _Unset] = _UNSET,
    ) -> None:
        """Replace observed metadata fields (internal: the SDK's own reads)."""
        info = self._info
        if not isinstance(start_timeout_at, _Unset):
            info = dataclasses.replace(info, start_timeout_at=start_timeout_at)
        if not isinstance(start_pending, _Unset):
            info = dataclasses.replace(info, start_pending=start_pending)
        if not isinstance(raw_last_error, _Unset):
            info = dataclasses.replace(info, raw_last_error=raw_last_error)
        if not isinstance(version, _Unset):
            info = dataclasses.replace(info, version=version)
        if not isinstance(lifecycle_policy, _Unset):
            info = dataclasses.replace(info, lifecycle_policy=lifecycle_policy)
            if isinstance(wire_timestamps, _Unset):
                # A policy read without its wire strings must not keep the old ones.
                wire_timestamps = _without_lifecycle_timestamps(info.wire_timestamps)
        if not isinstance(wire_timestamps, _Unset):
            info = dataclasses.replace(info, wire_timestamps=wire_timestamps)
        if not isinstance(state, _Unset):
            info = dataclasses.replace(info, state=state)
        if not isinstance(raw_state, _Unset):
            info = dataclasses.replace(info, raw_state=raw_state)
        if not isinstance(error, _Unset):
            info = dataclasses.replace(info, error=error)
        if not isinstance(labels, _Unset):
            info = dataclasses.replace(info, labels=labels)
        if not isinstance(sandbox_class, _Unset):
            info = dataclasses.replace(info, sandbox_class=sandbox_class)
        if not isinstance(raw_sandbox_class, _Unset):
            info = dataclasses.replace(info, raw_sandbox_class=raw_sandbox_class)
        if isinstance(persistent, bool):
            info = dataclasses.replace(info, persistent=persistent)
        self._info = info

    def _keep_wake_fields(self, before: _SandboxInfo, version: Optional[int], *, says_pending: bool) -> None:
        """Undo what an observation at ``version`` did to the wake fields when
        it is older than the latest wake or stop the handle accepted (a frame
        or read from before it): the newer wake's fields, or the stop's clear,
        stand. An observation without a version cannot be ordered against
        them, so it is undone too while one is known (a server that sends no
        versions accepts none, and nothing is undone). One it keeps that itself
        says a start is pending (``says_pending``, not a pending start the
        handle kept because the observation omitted the field) records its
        version (``_pending_version``). Nor does an observation older than
        the highest version the handle already took (``_seen_version``, which
        every versioned observation raises) change them: a delayed read must
        not bring back a start a newer one showed ended."""
        seen = self._seen_version
        if version is not None:
            self._seen_version = max(version, seen or 0)
        accepted = [v for v in (self._wake_version, self._stop_version) if v is not None]
        older = version is not None and seen is not None and version < seen
        if older or (accepted and (version is None or version < max(accepted))):
            self._info = dataclasses.replace(
                self._info,
                start_pending=before.start_pending,
                start_timeout_at=before.start_timeout_at,
                raw_last_error=before.raw_last_error,
                version=before.version if version is None else max(before.version or 0, version),
            )
            return
        if version is not None and says_pending:
            self._pending_version = max(version, self._pending_version or 0)

    def _is_macos(self) -> bool:
        return self.sandbox_class == "macos"

    def _kept_error(self, state: SandboxState, raw_state: Optional[str]) -> Optional[str]:
        """The handle's error message when it came with ``state`` (and ``raw_state``,
        when both wire statuses are known), else ``None``: a message never
        labels another state. Only for an observation that carries no error
        information (a 404 during a delete); an events frame's is verbatim."""
        if self.state != state:
            return None
        if raw_state and self.raw_state and raw_state != self.raw_state:
            return None
        return self.error

    def _observe_destroyed(self) -> None:
        """A 404 in a delete: ``destroyed``, keeping only a message read with that state."""
        self._update(state="destroyed", raw_state="deleted", error=self._kept_error("destroyed", "deleted"))

    def _update_lifecycle(self, policy: SandboxLifecycle, data: Mapping[str, JsonValue]) -> None:
        """Replace the lifecycle policy with one read from ``data``, keeping its wire timestamps."""
        kept = _without_lifecycle_timestamps(self._info.wire_timestamps)
        self._update(lifecycle_policy=policy, wire_timestamps={**kept, **_lifecycle_wire_timestamps(data)})

    def __repr__(self) -> str:
        info = self._info
        return f"AsyncSandbox(id={info.id!r}, state={info.state!r})"

    @property
    def id(self) -> str:
        return self._info.id

    @property
    def name(self) -> Optional[str]:
        """The sandbox name; ``None`` until the API reports it."""
        return self._info.name

    @property
    def state(self) -> SandboxState:
        """The last observed state; ``"unknown"`` before any read and for a state this SDK does not know."""
        return self._info.state

    @property
    def raw_state(self) -> Optional[str]:
        """Wire status string exactly as the server sent it (``None`` before any read).

        Informational only — the SDK never branches on this value.  Use
        :attr:`state` for all flow-control logic; ``raw_state`` is useful for
        logging when ``state == "unknown"`` (the SDK does not recognize the value).
        """
        return self._info.raw_state

    @property
    def image(self) -> Optional[ImageRef]:
        """The image the sandbox booted, or ``None`` (a snapshot restore, or not yet known)."""
        return self._info.image

    @property
    def snapshot(self) -> Optional[SnapshotRef]:
        """The memory snapshot this sandbox resumed, or ``None`` when it booted an image."""
        return self._info.snapshot

    @property
    def image_build_id(self) -> Optional[str]:
        """The image build this sandbox booted from, or ``None`` for other image sources."""
        return self._info.image_build_id

    @property
    def region(self) -> Optional[str]:
        return self._info.region

    @property
    def labels(self) -> Optional[Mapping[str, str]]:
        """The sandbox labels: a fresh copy on every read (changing it changes
        nothing); replace them with :meth:`set_labels`. ``None`` until the API
        has reported them: a ``create*()`` handle whose wait read nothing, or a
        ``fork()`` handle whose detail read failed or was skipped, holds only
        what the create or fork response carries (call :meth:`refresh_data`
        to load them)."""
        return None if self._info.labels is None else dict(self._info.labels)

    @property
    def cpu(self) -> Optional[float]:
        """Reserved CPU (the guarantee), in cores (1 core = 2 vCPUs; a macOS core is one Mac CPU)."""
        return self._info.cpu

    @property
    def cpu_max(self) -> Optional[float]:
        """CPU limit (the boot shape), in cores; ``None`` when the API did not report it."""
        return self._info.cpu_max

    @property
    def memory(self) -> Optional[float]:
        """Deprecated: GiB; use memory_mib."""
        return self._info.memory

    @property
    def memory_max(self) -> Optional[float]:
        """Deprecated: GiB; use memory_max_mib."""
        return self._info.memory_max

    @property
    def disk(self) -> Optional[float]:
        """Deprecated: GiB; use disk_mib."""
        return self._info.disk

    @property
    def disk_max(self) -> Optional[float]:
        """Deprecated: GiB; use disk_max_mib."""
        return self._info.disk_max

    @property
    def memory_mib(self) -> Optional[int]:
        """Reserved memory in MiB; None until reported."""
        return self._info.memory_mib

    @property
    def memory_max_mib(self) -> Optional[int]:
        """Memory limit in MiB; None when absent."""
        return self._info.memory_max_mib

    @property
    def disk_mib(self) -> Optional[int]:
        """Reserved disk in MiB; None until reported."""
        return self._info.disk_mib

    @property
    def disk_max_mib(self) -> Optional[int]:
        """Disk limit in MiB; None when absent."""
        return self._info.disk_max_mib

    @property
    def sandbox_class(self) -> Optional[Literal["linux", "macos", "windows", "gpu", "unknown"]]:
        """``"linux"``, ``"macos"``, ``"windows"``, ``"gpu"``, or ``"unknown"`` for a class this SDK
        does not know (see :attr:`raw_sandbox_class`); ``None`` until the class is known."""
        return self._info.sandbox_class

    @property
    def raw_sandbox_class(self) -> Optional[str]:
        """The class exactly as the API reported it, or ``None`` until known."""
        return self._info.raw_sandbox_class

    @property
    def mac_boot_mode(self) -> Optional[MacBootMode]:
        """macOS only: how the sandbox resumed, as reported by the API, or None."""
        return self._info.mac_boot_mode

    @property
    def persistent(self) -> Optional[bool]:
        """Whether writable state survives stop/start and memory survives
        pause/resume; ``None`` until known.
        """
        return self._info.persistent

    @property
    def kvm(self) -> Optional[bool]:
        """Whether the sandbox was created with nested virtualization, so it
        has ``/dev/kvm`` (``create(kvm=True)``); ``None`` until known.

        A ``create()`` / ``create_from_build()`` handle holds the requested
        value (``None`` when the create left it to the server default) until a
        read reports it; ``get()``, ``refresh_data()`` and ``list()`` /
        ``search()`` items report it. A read that omits it keeps the value the
        handle already knows.
        """
        return self._info.kvm

    @property
    def desktop(self) -> DesktopSettings | None:
        """The desktop settings the sandbox was created with, or for a forked or
        snapshot-restored sandbox the ones captured from its source
        (:class:`DesktopSettings`).

        On macOS this is always ``None``, even if you set ``desktop.resolution``
        at creation. Use ``await sandbox.computer_use.display.info()`` for the
        live display size.

        Read from every response that carries it: ``get()``,
        ``refresh_data()`` and ``list()`` / ``search()`` items. ``None`` for a
        sandbox without a desktop, and on a ``create*()`` or ``fork()`` handle
        until a read, since those responses have no such field
        (``refresh_data()`` reads it). A wait's batched read, whose items omit
        it, keeps the value the handle has. A ``list()`` / ``search()`` item
        also keeps its own value when the detail read for its toolbox omits
        the field, while ``refresh_data()`` takes the detail as it is: one
        that omits the field clears the value.
        """
        return self._info.desktop

    @property
    def spot(self) -> Optional[bool]:
        return self._info.spot

    @property
    def spot_evicted_at(self) -> Optional[datetime]:
        return self._info.spot_evicted_at

    @property
    def gpu_count(self) -> Optional[int]:
        """The number of GPUs the API reports for the sandbox.

        ``None`` when no read has reported it (a create response does not
        carry it); ``0`` is a reported count, as a Linux or macOS sandbox may
        report it."""
        return self._info.gpu_count

    @property
    def gpu_type(self) -> Optional[str]:
        """The GPU type the API reports for the sandbox, such as ``"h100"``, or
        ``"gb10"`` for a DGX Spark; compare it with :class:`GpuType`
        (``sandbox.gpu_type == GpuType.GB10``). A type this SDK does not list is
        kept as reported.

        ``None`` when no read has reported it (a create response does not carry
        it), for a sandbox without GPUs, and while the platform does not know a
        GPU sandbox's type yet (before it is placed on a machine)."""
        return self._info.gpu_type

    @property
    def lifecycle_policy(self) -> Optional[SandboxLifecycle]:
        return self._info.lifecycle_policy

    @property
    def forked_from(self) -> Optional[str]:
        return self._info.forked_from

    @property
    def created_at(self) -> Optional[datetime]:
        """When the sandbox was created; ``None`` until a read reports it (a
        ``create*()`` or ``fork()`` handle whose wait read nothing)."""
        return parse_timestamp(self._info.wire_timestamps.get("createdAt"))

    @property
    def updated_at(self) -> Optional[datetime]:
        """When the sandbox was last updated, as of the handle's last read
        (:meth:`refresh_data`, :meth:`Daytona.get`, a list or search page)."""
        return parse_timestamp(self._info.wire_timestamps.get("updatedAt"))

    @property
    def started_at(self) -> Optional[datetime]:
        """When the sandbox most recently started, as of the handle's last read.

        A lifecycle wait decided by a sandbox-state event updates only the
        state and the error, so after ``start()`` this can still be the value
        read before it: call :meth:`refresh_data` for the new one.
        """
        return parse_timestamp(self._info.wire_timestamps.get("startedAt"))

    @property
    def stopped_at(self) -> Optional[datetime]:
        """When the sandbox most recently stopped, as of the handle's last read
        (like :attr:`started_at`, not refreshed by a wait an event decided)."""
        return parse_timestamp(self._info.wire_timestamps.get("stoppedAt"))

    @property
    def reservation_id(self) -> Optional[str]:
        """macOS only: the reservation selected by the current or latest successful claim.

        ``None`` before the first claim, and on search reads (``search()``),
        which omit it: ``refresh_data()`` reads it.
        """
        return self._info.reservation_id

    @property
    def ca_certificate_fingerprints(self) -> tuple[str, ...]:
        """macOS only: the lowercase hex SHA-256 fingerprints of the CA
        certificates the sandbox was created with (``create_macos(ca_certificates=...)``),
        in request order without duplicates, as of the handle's last read;
        empty when it has none or no read has reported them. Not part of
        :meth:`to_json` (as the SSH gateway is not): :meth:`Daytona.get` reads
        them again."""
        return self._info.ca_certificate_fingerprints

    @property
    def user(self) -> Optional[str]:
        return self._info.user

    @property
    def ssh_gateway_host(self) -> Optional[str]:
        """The host of the SSH gateway for the sandbox's region, as of the
        handle's last read; ``None`` until a read reports it. The detail read
        (:meth:`refresh_data`, :meth:`Daytona.get`) reports it; list and search
        items may omit it, and a ``create*()`` or ``fork()`` handle whose wait
        read nothing carries none: call :meth:`refresh_data`. Not part of
        :meth:`to_json`.

        Connect as the user ``<sandbox id>#<token>``, with a token from
        ``create_access_token(operations=["ssh"])``:
        ``ssh -p <ssh_gateway_port> '<sandbox id>#<token>@<ssh_gateway_host>'``.
        """
        return self._info.ssh_gateway_host

    @property
    def ssh_gateway_port(self) -> Optional[int]:
        """The port of the SSH gateway for the sandbox's region, as of the
        handle's last read; ``None`` until a read reports it (see
        :attr:`ssh_gateway_host`). A reported ``0`` is no port, ``None``."""
        return self._info.ssh_gateway_port

    @property
    def error(self) -> Optional[str]:
        """The failure the API recorded, or ``None``."""
        return self._info.error

    @property
    def start_pending(self) -> bool:
        """Whether a start, resume or restart the sandbox accepted has not
        reached ``started`` yet (it may be waiting for capacity, in any state
        before ``started``, ``stopped`` included). :meth:`stop` cancels it. As of
        the handle's last read or event."""
        return bool(self._info.start_pending)

    @property
    def last_error(self) -> Optional[SandboxLastError]:
        """Why the last start or resume the sandbox accepted ended without
        running it, or ``None``: ``"QUEUE_TIMEOUT"`` when no runner took it
        before its queue deadline (the sandbox is back at rest, data intact);
        ``"unknown"`` for a reason this SDK does not know (see
        :attr:`raw_last_error`). Cleared when the next start or resume is
        accepted."""
        raw = self._info.raw_last_error
        if raw is None:
            return None
        return "QUEUE_TIMEOUT" if raw == "QUEUE_TIMEOUT" else "unknown"

    @property
    def raw_last_error(self) -> Optional[str]:
        """:attr:`last_error` as the API sent it."""
        return self._info.raw_last_error

    @property
    def start_timeout_at(self) -> Optional[datetime]:
        """The deadline of the pending start or resume (when it stops waiting
        for capacity), or ``None`` when none is pending."""
        return self._info.start_timeout_at

    @property
    def access_token(self) -> Optional[str]:
        """The sandbox-scoped bearer this handle currently authenticates with.

        It comes from the create response (returned only by the first call of
        a named get-or-create), a caller override (``get(id, access_token=...)``)
        or a token the handle minted; ``None`` until one is known. Never
        serialized by :meth:`to_json`.
        """
        return self._access_token

    @property
    def access_token_expires_at(self) -> Optional[datetime]:
        """Expiry of :attr:`access_token`, or ``None`` when not reported."""
        return self._access_token_expires_at

    @classmethod
    def _from_api(
        cls,
        sandbox_data: SandboxDto | SandboxListItem | Mapping[str, JsonValue],
        api: Optional[AsyncTransport],
        toolbox: Optional[AsyncTransport],
        *,
        toolbox_owner: Optional[AsyncTransport] = None,
        toolbox_url: Optional[str] = None,
        language: Optional[str] = None,
        access_token: Optional[str] = None,
        toolbox_base_url: Optional[str] = None,
        toolbox_token: Optional[str] = None,
        direct_toolbox_url: Optional[str] = None,
        request_timeout: Optional[float] = None,
        access_token_expires_at: Optional[datetime | str] = None,
        access_token_caller_supplied: Optional[bool] = None,
        hub: Optional[WaitHub] = None,
        hub_provider: Optional[Callable[[], Optional[WaitHub]]] = None,
        toolbox_url_from_api: bool = False,
    ) -> AsyncSandbox:
        """Build a handle from an API response (internal).

        An explicitly passed ``access_token`` is treated as caller-supplied
        (never silently replaced by a minted one) unless
        ``access_token_caller_supplied=False`` marks it as the SDK-owned
        create-response credential. A ``toolbox_proxy_url`` inside
        ``sandbox_data`` is used only when ``toolbox_url_from_api`` marks the
        data as a fresh API response, so stored data never chooses where a
        credential goes.
        """
        data: Mapping[str, JsonValue] = (
            _model_wire(sandbox_data)
            if isinstance(sandbox_data, (SandboxDto, SandboxListItem))
            else sandbox_data
        )
        info = _sandbox_info_from_wire(data)
        toolbox_base = _sandbox_toolbox_base(data) if toolbox_url_from_api else None
        if toolbox is None:
            base = toolbox_base_url or toolbox_base or toolbox_url
            resolved = _scoped_toolbox_url(info.id, direct=toolbox_url, base=base)
            if resolved:
                if toolbox_owner is not None:
                    toolbox = toolbox_owner.scoped(resolved, toolbox_token or access_token)
                else:
                    # Inherit the api transport's X-Daytona-Source label so a
                    # handle built without the client is attributed like its root.
                    toolbox = AsyncTransport(
                        resolved,
                        toolbox_token or access_token,
                        source=api._source if api is not None else "sdk-python-async",
                        request_timeout=request_timeout,
                        max_response_bytes=api.max_response_bytes
                        if api is not None
                        else DEFAULT_MAX_RESPONSE_BYTES,
                    )
                if not toolbox_url:
                    # Test doubles of the API transport may carry no base URL.
                    _check_api_toolbox_url(toolbox, getattr(api, "base_url", None))
            toolbox_url = resolved
            toolbox_base_url = base
        return cls(
            info,
            api,
            toolbox,
            _toolbox_owner=toolbox_owner,
            _toolbox_url=toolbox_url,
            _language=language,
            _access_token=access_token,
            _toolbox_base_url=toolbox_base_url,
            _toolbox_token=toolbox_token,
            _direct_toolbox_url=direct_toolbox_url,
            _request_timeout=request_timeout,
            _access_token_expires_at=access_token_expires_at,
            _access_token_caller_supplied=access_token_caller_supplied,
            _hub=hub,
            _hub_provider=hub_provider,
        )

    @property
    def process(self) -> AsyncProcessService:
        if self._process is None:
            self._process = AsyncProcessService(self.id, self._require_toolbox(), self._language)
        return self._process

    @property
    def fs(self) -> AsyncFileSystemService:
        if self._fs is None:
            self._fs = AsyncFileSystemService(self._require_toolbox(), _file_url_signer=self._sign_file_url)
        return self._fs

    @property
    def git(self) -> AsyncGitService:
        if self._git is None:
            self._git = AsyncGitService(self._require_toolbox())
        return self._git

    @property
    def interpreter(self) -> AsyncInterpreterService:
        if self._interpreter is None:
            self._interpreter = AsyncInterpreterService(self.id, self._require_toolbox(), self.process)
        return self._interpreter

    @property
    def pty(self) -> AsyncPtyService:
        if self._pty is None:
            self._pty = AsyncPtyService(self.process)
        return self._pty

    @property
    def computer_use(self) -> AsyncComputerUseService:
        if self._computer_use is None:
            self._computer_use = AsyncComputerUseService(self._require_toolbox())
        return self._computer_use

    @property
    def docker(self) -> AsyncDockerService:
        """Docker Engine status inside the sandbox; see :class:`AsyncDockerService`."""
        if self._docker is None:
            self._docker = AsyncDockerService(self._require_toolbox())
        return self._docker

    @property
    def ports(self) -> AsyncPortsService:
        """Listening ports and preview URLs.

        A URL that opens without any credential: ``ports.expose(port, public=True)``.
        ``ports.preview_link(port)`` gives a private URL plus a token to send in
        the ``X-Daytona-Preview-Token`` header. ``ports.signed_preview_link(port)``
        gives a private, time-limited URL that carries a token.
        """
        if self._ports is None:
            self._ports = AsyncPortsService(
                self._toolbox,
                self._api,
                _sandbox_id=self.id,
                _mint_preview_token=self._mint_preview_token,
            )
        return self._ports

    @property
    def mcp(self) -> AsyncSandboxMcpService:
        """Sandbox MCP connections for agent frameworks."""
        return AsyncSandboxMcpService(self)

    @property
    def volumes(self) -> AsyncSandboxVolumesService:
        if self._volumes is None:
            self._volumes = AsyncSandboxVolumesService(self._require_toolbox())
        return self._volumes

    async def metrics(self) -> SystemMetrics:
        """A snapshot of the sandbox's CPU, memory and disk usage."""
        return expect_system_metrics(
            await self._require_toolbox().send(RequestSpec("GET", "/system/metrics"))
        )

    async def exec(
        self,
        command: Optional[str] = None,
        *,
        argv: Optional[Sequence[str]] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
        user: Optional[str] = None,
        shell: Optional[str] = None,
        login: Optional[bool] = None,
        stdin: StdinMode = "closed",
        timeout: Optional[float] = None,
        execution_timeout: Optional[float] = None,
        name: Optional[str] = None,
        keep_logs: Optional[RunKeepLogs] = None,
        tag: Optional[str] = None,
    ) -> ProcessResult:
        """Run a command, wait for its shell to exit, and collect its output.

        A convenience alias for :meth:`process.run` — identical behaviour, same
        parameters, same return value.

        **Shell selection.** Passing a string ``command`` runs it through the
        sandbox shell: ``bash`` when the image has it, else ``sh``. Pass
        ``shell=`` to pin another interpreter, and quote globs and
        brackets (``pip install -e '.[test]'``) so the command means the same
        under any shell. Use ``argv=`` to bypass the shell entirely, which is
        the safe form for untrusted arguments. For persistent shell state, use
        :meth:`process.create_session`.

        **Background processes.** The call returns when the shell exits. If the
        command launches a background child that holds output open (e.g.
        ``python3 -m http.server 8000 &``), the call waits at most ~2 seconds
        for output to drain and then returns; output the child writes later is not
        part of the result. For a long-running server use
        :meth:`process.start`, which returns a :class:`ProcessHandle` immediately
        (logs, wait, kill). Alternatively redirect: ``nohup cmd > server.log 2>&1 &``.

        :param command: Shell command string; mutually exclusive with ``argv``.
        :param argv: Argument vector for shell-free execution.
        :param cwd: Working directory inside the sandbox.
        :param env: Extra environment variables merged into the process environment.
            The process and everything it starts can read them; pass credentials
            for HTTPS APIs as project secrets attached to the sandbox instead.
        :param shell: Shell binary to use (e.g. ``"bash"``); overrides auto-detection.
        :param timeout: Caller wait budget in seconds. Omit to wait until the process
            ends. Does not kill the process; use ``execution_timeout`` for that.
        :param stdin: Only ``"closed"`` (default); ``"open"`` is refused, as by
            :meth:`process.run`.
        :param execution_timeout: Server-side deadline in seconds. The sandbox kills
            the process tree when this expires. Omitted or ``0`` means no deadline.
        :param keep_logs: How long the sandbox keeps the process log: ``"on_exit_ttl"``
            (default) or ``"until_cleanup"``.
        :returns: :class:`~daytona.v2.types.ProcessResult` with ``stdout``, ``stderr``,
            ``output``, ``logs``, ``exit_code``, and ``reason``.
        """
        return await self.process.run(
            command,
            argv=argv,
            cwd=cwd,
            env=env,
            user=user,
            shell=shell,
            login=login,
            stdin=stdin,
            timeout=timeout,
            execution_timeout=execution_timeout,
            name=name,
            keep_logs=keep_logs,
            tag=tag,
        )

    async def run_code(
        self,
        code: str,
        /,
        *,
        language: Optional[str] = None,
        context: str | AsyncInterpreterContext | InterpreterContextJSON | None = None,
        isolated: bool = False,
        timeout: Optional[float] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
    ) -> InterpreterResult:
        """Execute code and return its result: an alias for ``interpreter.run()``, same parameters and errors."""
        return await self.interpreter.run(
            code,
            language=language,
            context=context,
            isolated=isolated,
            timeout=timeout,
            cwd=cwd,
            env=env,
        )

    def to_json(self) -> SandboxHandleJSON:
        """The handle's metadata as :class:`SandboxHandleJSON` (camelCase, no URL, no credential).

        A snapshot, not a way back: reconnect to a stored sandbox with
        ``client.get(json["sandboxId"])``. A key is present only when the handle
        knows its value; timestamps are RFC 3339 strings.
        """
        info = self._info
        payload: SandboxHandleJSON = {"sandboxId": info.id}
        if info.name is not None:
            payload["name"] = info.name
        if info.state != "unknown" or info.raw_state:
            payload["state"] = info.state
        if info.raw_state:
            payload["rawState"] = info.raw_state
        if info.image is not None:
            payload["image"] = _artifact_json(info.image.id, info.image.name)
        if info.snapshot is not None:
            payload["snapshot"] = _artifact_json(info.snapshot.id, info.snapshot.name)
        if info.region is not None:
            payload["region"] = info.region
        if info.labels is not None:
            payload["labels"] = dict(info.labels)
        # An integral size is written as an integer, as JavaScript's JSON does.
        if info.cpu is not None:
            payload["cpu"] = _json_number(info.cpu)
        if info.cpu_max is not None:
            payload["cpuMax"] = _json_number(info.cpu_max)
        if info.memory is not None:
            payload["memory"] = _json_number(info.memory)
            payload["memoryMib"] = int(info.memory * 1024)
        if info.memory_max is not None:
            payload["memoryMax"] = _json_number(info.memory_max)
            payload["memoryMaxMib"] = int(info.memory_max * 1024)
        if info.disk is not None:
            payload["disk"] = _json_number(info.disk)
            payload["diskMib"] = int(info.disk * 1024)
        if info.disk_max is not None:
            payload["diskMax"] = _json_number(info.disk_max)
            payload["diskMaxMib"] = int(info.disk_max * 1024)
        if info.sandbox_class is not None:
            payload["sandboxClass"] = info.sandbox_class
        if info.raw_sandbox_class is not None:
            payload["rawSandboxClass"] = info.raw_sandbox_class
        if info.persistent is not None:
            payload["persistent"] = info.persistent
        if info.kvm is not None:
            payload["kvm"] = info.kvm
        if info.desktop is not None:
            payload["desktop"] = {
                "environment": info.desktop.environment,
                "rawEnvironment": info.desktop.raw_environment,
                "resolution": {
                    "width": info.desktop.resolution.width,
                    "height": info.desktop.resolution.height,
                },
            }
        if info.spot is not None:
            payload["spot"] = info.spot
        if info.spot_evicted_at is not None:
            payload["spotEvictedAt"] = info.wire_timestamps.get("spotEvictedAt") or rfc3339(
                info.spot_evicted_at
            )
        if info.gpu_count is not None:
            payload["gpuCount"] = info.gpu_count
        if info.gpu_type is not None:
            payload["gpuType"] = info.gpu_type
        if info.lifecycle_policy is not None:
            payload["lifecyclePolicy"] = _sandbox_lifecycle_handle_json(
                info.lifecycle_policy, info.wire_timestamps
            )
        if info.forked_from is not None:
            payload["forkedFrom"] = info.forked_from
        if info.reservation_id is not None:
            payload["reservationId"] = info.reservation_id
        if info.user is not None:
            payload["user"] = info.user
        if info.error is not None:
            payload["error"] = info.error
        if info.image_build_id is not None:
            payload["imageBuildId"] = info.image_build_id
        stamps = info.wire_timestamps
        if (created := stamps.get("createdAt")) is not None:
            payload["createdAt"] = created
        if (updated := stamps.get("updatedAt")) is not None:
            payload["updatedAt"] = updated
        if (started := stamps.get("startedAt")) is not None:
            payload["startedAt"] = started
        if (stopped := stamps.get("stoppedAt")) is not None:
            payload["stoppedAt"] = stopped
        return payload

    async def set_labels(self, labels: Mapping[str, str], /) -> Mapping[str, str]:
        """Replace the sandbox's labels; pass ``{}`` to clear all but ``name``.

        The reserved ``name`` label, which :meth:`Daytona.find_by_name` and a
        ``name`` label search match, is kept unless ``labels`` sets it: without
        a ``name`` key the sandbox is read first (one more request, which also
        refreshes this handle's metadata) and the ``name`` label it reports,
        if any, is sent along (a read without labels reports none); the read and the write are not atomic. The ``name``
        label cannot be removed. Returns the labels the API applied, as a fresh
        plain ``dict`` (typed ``Mapping``, as :attr:`labels` is): changing it
        changes nothing. An empty label key is refused with
        :class:`~daytona.v2.errors.BadRequestError` before any request. A
        sandbox that is deleted or being deleted raises
        :class:`ConflictError` (``CONFLICT``); one the API no longer finds raises
        :class:`NotFoundError`.
        """
        body = _validated_labels(labels)
        if "name" not in body:
            await self.refresh_data()
            # A detail read always sets labels (absent means none); the type also
            # allows the unknown labels of a handle no read has filled.
            labels_now = self.labels
            current = None if labels_now is None else labels_now.get("name")
            if current is not None:
                body["name"] = current
        response = expect_object(
            await self._require_api().send(
                RequestSpec(
                    "PUT",
                    f"/sandboxes/{quote(self.id, safe='')}/labels",
                    json_body={"labels": body},
                )
            )
        )
        # The labels route answers `SandboxLabels` ({labels, id}), never a Sandbox:
        # its required label map of strings, or a malformed response, as in TypeScript.
        applied = _response_labels(response.get("labels"))
        self._update(labels=applied)
        return dict(applied)

    async def entrypoint_logs(self) -> str:
        """Return the sandbox entrypoint-session log as text."""
        payload = await self._require_api().send(
            RequestSpec("GET", f"/sandboxes/{quote(self.id, safe='')}/logs")
        )
        if isinstance(payload, bytes):
            return payload.decode("utf-8", errors="replace")
        raise create_error("entrypoint logs response is not text", 400, "BAD_REQUEST", "SDK")

    async def update_env(self, env: Optional[Mapping[str, str]] = None, *, unset: Sequence[str] = ()) -> None:
        """Update SDK-managed environment entries for new processes, PTYs, and sessions.

        Processes, PTYs, and sessions started after this call inherit the updated
        environment. Running processes and already-running session kernels keep
        their current environment unchanged. ``unset`` removes only values
        previously set through ``update_env()``; image-level environment entries
        remain untouched. The processes, PTYs and sessions started afterwards can
        read these variables; pass credentials for HTTPS APIs as project secrets
        attached to the sandbox instead.
        """
        await self._require_toolbox().send(
            RequestSpec(
                "POST",
                "/env",
                json_body={"env": _validated_env_map(env), "unset": _validated_env_unset(unset)},
            )
        )

    async def refresh_data(self) -> None:
        """Read the sandbox's metadata from the API again."""
        await self._refresh_data_within()

    async def _refresh_data_within(
        self,
        *,
        timeout: Optional[float] = None,
        wait: SandboxWaitState | None = None,
        wait_timeout_ms: int | None = None,
        deadline: Optional[float] = None,
        exact: bool = False,
        fence: Optional[int] = None,
    ) -> bool:
        """Read the sandbox's metadata; with ``wait``, as one long-poll slice.

        Returns whether the handle took the read: a read older than ``fence``
        (the version a start, resume or restart was accepted at) is from
        before the wake, and the handle keeps what it has, toolbox included.

        ``deadline`` (a ``_clock.monotonic()`` instant) is the caller's wait
        deadline: the read never outlives it, and a read the deadline cut is the
        wait running out (:class:`RequestTimeoutError`, source ``SDK``), as in
        TypeScript's ``refreshDataWithin``. ``exact`` holds the long poll with
        ``wait_exact`` instead of ``wait`` (a wait for ``destroyed`` alone, or
        for ``stopped`` once the sandbox was seen ``stopping``:
        :func:`wait_query_key`).
        """
        api = self._require_api()
        params: Dict[str, JsonValue] = {}
        if wait is not None:
            params["wait_exact" if exact else "wait"] = _wait_query_state(wait)
        root = getattr(api, "request_timeout_seconds", 0) or 0
        request_timeout = timeout if timeout is None or root <= 0 else min(timeout, root)
        if wait_timeout_ms is not None:
            # A long poll is governed by the wait budget, not the request
            # timeout. Its read is bounded by the hold plus a little slack —
            # also when the CALLER set no deadline: "no overall deadline" means
            # the wait loop keeps issuing slices, never that one stalled
            # connection may hang it forever (parity with TypeScript's
            # `refreshDataWithin`).
            params["timeout_ms"] = wait_timeout_ms
            request_timeout = wait_timeout_ms / 1000 + WAIT_READ_SLACK_SECONDS
        deadline_owns_timeout = False
        if deadline is not None:
            cap = deadline - _clock.monotonic()
            if cap <= 0:
                raise _wait_timed_out()
            # Read slack belongs to the long-poll slice, never beyond the
            # caller's deadline; the wire timeout_ms is unchanged.
            if request_timeout is None or request_timeout == 0 or cap <= request_timeout:
                request_timeout = cap
                deadline_owns_timeout = True
        try:
            payload = await api.send(
                RequestSpec(
                    "GET",
                    f"/sandboxes/{quote(self.id, safe='')}",
                    timeout=request_timeout,
                    params=params,
                )
            )
        except ClientTimeoutError as error:
            # An earlier slice or transport timer, and a server 408, stay request
            # failures; only expiry of this wait's own cap is the wait timing out.
            if deadline_owns_timeout and deadline is not None and _clock.monotonic() >= deadline - 0.001:
                raise _wait_timed_out() from error
            raise
        detail = sandbox_detail_wire(payload)
        version = detail.get("version")
        if (
            fence is not None
            and isinstance(version, int)
            and not isinstance(version, bool)
            and version < fence
        ):
            return False
        await self._adopt_toolbox_endpoint(self._adopt_read(detail))
        return True

    async def _adopt_toolbox_endpoint(self, fresh: AsyncSandbox) -> None:
        """Rebind the handle to the toolbox URL a full read reported, when it
        changed (a relocation): the cached services follow it."""
        if (
            self._direct_toolbox_url is None
            and fresh._toolbox_proxy_url
            and fresh._toolbox_proxy_url != self._toolbox_proxy_url
        ):
            if self._toolbox is not None:
                await self._toolbox.close()
            self._toolbox_proxy_url = fresh._toolbox_proxy_url
            self._toolbox_base_url = fresh._toolbox_base_url
            self._toolbox = fresh._toolbox
            # The adopted transport carries `fresh`'s auth binding; rebind it to
            # THIS handle, whose token state the caller observes and refreshes.
            self._bind_sandbox_token_auth()
            self._process = None
            self._fs = None
            self._git = None
            self._interpreter = None
            self._pty = None
            self._computer_use = None
            self._docker = None
            self._ports = None
            self._volumes = None

    def _adopt_read(self, detail: JsonObject) -> AsyncSandbox:
        """Take a validated full read's fields (a refresh, or a batched read
        of a wait) and return the handle it builds, for its toolbox URL."""
        api = self._require_api()
        fresh = AsyncSandbox._from_api(
            detail,
            api,
            None,
            toolbox_owner=self._toolbox_owner,
            toolbox_url=self._direct_toolbox_url,
            toolbox_base_url=self._toolbox_base_url,
            toolbox_token=self._toolbox_token,
            direct_toolbox_url=self._direct_toolbox_url,
            request_timeout=self._request_timeout,
            hub=self._events_hub(),
            hub_provider=self._hub_provider,
            toolbox_url_from_api=True,
        )
        # A read that omits persistence, kvm or the fork origin keeps the value
        # the handle already knows; one that names a value replaces it.
        before = self._info
        self._info = dataclasses.replace(
            fresh._info,
            persistent=fresh.persistent if fresh.persistent is not None else self.persistent,
            kvm=fresh.kvm if fresh.kvm is not None else self.kvm,
            forked_from=fresh.forked_from or self.forked_from,
        )
        self._keep_wake_fields(before, fresh._info.version, says_pending=fresh._info.start_pending is True)
        return fresh

    def _adopt_batch_item(self, detail: JsonObject) -> Optional[AsyncSandbox]:
        """Take a batched read's item: its state and wire status, its error
        message, ``last_error`` and ``start_timeout_at`` when it carries the
        field (a null clears the handle's, an omitted one keeps it), and every
        other field it carries present and
        not null, which replaces the handle's. Any other field it omits, or
        sends as null, keeps the handle's: the API builds batch-wait items
        without the detail extras (labels, the lifecycle policy, spot, the run
        timestamps, the macOS boot mode and reservation, ...). An item that
        says ``start_pending: false``, or is ``started``, clears the deadline
        whatever ``start_timeout_at`` it carries."""
        fresh = _sandbox_info_from_wire(detail)
        info = self._info
        updates: Dict[str, object] = {"state": fresh.state, "raw_state": fresh.raw_state}
        if "error" in detail:
            # The API sends `error` on every item, null when no failure is
            # recorded, describing the current state: carried (a string or
            # null) it replaces the handle's, so a null clears a stale one, as
            # a frame without one does; omitted it keeps the handle's.
            updates["error"] = fresh.error
        for name, keys in _BATCH_ITEM_FIELDS.items():
            if any(detail.get(key) is not None for key in keys):
                updates[name] = getattr(fresh, name)
        # The start's outcome and deadline ride with the wake fields; an older
        # server's item omits them, which keeps the handle's.
        for name, key in _BATCH_ITEM_KEYED_FIELDS.items():
            if key in detail:
                updates[name] = getattr(fresh, name)
        if fresh.state == "started":
            # A running sandbox has no pending start, whether or not the item says so.
            updates["start_pending"] = False
        if fresh.state == "started" or fresh.start_pending is False:
            # No start waits: the deadline goes, whatever the item carries.
            updates["start_timeout_at"] = None
        # Timestamps the item carries replace the handle's; a null one keeps it.
        updates["wire_timestamps"] = {**info.wire_timestamps, **fresh.wire_timestamps}
        self._info = dataclasses.replace(info, **updates)  # type: ignore[arg-type]
        self._keep_wake_fields(info, fresh.version, says_pending=fresh.start_pending is True)
        # Batch items carry no toolbox proxy URL today; one that does is
        # validated and adopted as a full read's is (the caller rebinds the
        # handle to it, ``_adopt_toolbox_endpoint``).
        if not (detail.get("toolbox_proxy_url") or detail.get("toolboxProxyUrl")):
            return None
        return AsyncSandbox._from_api(
            detail,
            self._require_api(),
            None,
            toolbox_owner=self._toolbox_owner,
            toolbox_url=self._direct_toolbox_url,
            toolbox_base_url=self._toolbox_base_url,
            toolbox_token=self._toolbox_token,
            direct_toolbox_url=self._direct_toolbox_url,
            request_timeout=self._request_timeout,
            hub=self._events_hub(),
            hub_provider=self._hub_provider,
            toolbox_url_from_api=True,
        )

    async def _wait_for_state(
        self,
        states: Sequence[SandboxState],
        terminal_states: Sequence[SandboxState] = DEFAULT_SANDBOX_TERMINAL_STATES,
        *,
        timeout: Optional[float] = None,
        missing_is_destroyed: bool = False,
        read_after_target: Callable[[], bool] = lambda: False,
        confirm_held: bool = False,
        wake_version: Optional[int] = None,
        versioned_states: Sequence[SandboxState] = (),
    ) -> None:
        """Wait until the sandbox reaches one of ``states`` (the engine behind :meth:`wait`).

        ``timeout`` is the caller wait budget in seconds; ``None`` and ``0``
        wait unbounded. If the sandbox reaches a terminal state before any
        target state, a typed conflict error is raised with the observed public
        sandbox state attached as ``error.state``.

        The events hub decides (:meth:`WaitHub.wait`), as the README's "How
        waits work" section describes. A target state the socket reports ends
        the wait with no read (the handle takes the frame's state and error
        message; its other fields stay as of the last read). A terminal state
        that is not a target, ``destroyed`` included, live or held when the
        wait registered, is confirmed by the hub with one read of the sandbox
        (batched with others due together, a plain read when alone) while
        budget remains, shared by every wait on the id (a target
        returns, a terminal state no lag can show raises, any other state
        refutes the report and the wait stays on the socket); with no budget
        left, or when that read fails, the reported state raises. Refused
        credentials, a closed client, a missing sandbox, a response that
        breaks the API contract and an unexpected error that is not an SDK
        error end the wait with their own error instead. With
        ``confirm_held``, for start and restart, a held target (one the hub
        held when the wait registered, possibly from before the operation) is
        confirmed by the snapshot of a fresh subscribe, never ends the wait as
        it is. A spent budget raises
        :class:`RequestTimeoutError`, and the handle keeps the last state it
        was told. A bounded wait the event stream decides (a wait read in
        batches has none) re-subscribes once when min(15 s, budget / 4)
        (±10%) is left, and is read once, in a batch, if the id's own answer
        to that re-subscribe does not arrive in time (or the re-subscribe
        cannot go out in that time, or the id is refused with ``LIMIT``). When the socket cannot open, or events are off, the hub reads
        the sandbox with the batched reads; a read decides at once, and the
        handle takes its state and error message and every other field it
        carries, keeping the ones it omits. The socket's own credential
        refusals are the exception: three closes in a row refusing the
        credential (close code 4401) end the socket's waits with
        :class:`AuthenticationError` (401, ``UNAUTHORIZED``, source ``SDK``),
        and a stream ticket refused with 401 or 403 ends them with that API
        error; neither is read in batches.
        ``read_after_target`` (a macOS sandbox coming up: a start, a resume,
        the create and fork waits, whose boot mode
        and reservation change; asked when the report arrives, since a read
        during the wait may have learned the class) follows a report of
        ``started`` with one read while the budget lasts (none after
        ``paused``, ``stopped`` or ``destroyed``); that read
        decides the same way (a failed read keeps the reported target), so the
        handle never returns outside the target states.
        ``missing_is_destroyed`` (delete) reads a missing sandbox as ``destroyed``.
        ``wake_version`` (a start, resume or restart the server answered with
        its version) fences the wait: older observations are ignored, a
        resting sandbox with a pending start keeps it going, and one whose
        start is no longer pending ends it, with :class:`QueueTimeoutError`
        when no runner took it in time; a state in ``versioned_states`` counts
        only at a known version (at or above the fence). Its reads are never held for the
        target: a resume that timed out rests ``paused``, which a read held
        for ``running`` does not answer, and each held read would keep a
        pooled connection for up to a 30-second slice.
        """
        if not states:
            raise create_error("wait requires at least one target state", 400, "BAD_REQUEST", "SDK")

        deadline = _wait_deadline(timeout)
        target_states = frozenset(states)
        versioned = frozenset(versioned_states)
        terminal_state_set = frozenset(terminal_states)
        # One target is held with `wait=`; `creating` has no single wire status to hold.
        wait_target = (
            _WAIT_STATES.get(states[0]) if len(target_states) == 1 and wake_version is None else None
        )
        effective_terminal = terminal_state_set - ({"destroying"} if "destroyed" in target_states else set())
        # What a plain read that follows an events report may raise on its own.
        confirmed_terminal = effective_terminal & _IRREVERSIBLE_STATES

        hub = self._events_hub()
        if hub is None or getattr(hub, "_closed", False):
            # No hub to read through (the client closed): this handle reads
            # the sandbox itself. With the events stream off the hub still
            # reads a fenced wake, with paced unheld plain reads.
            await self._poll_for_state(
                target_states,
                effective_terminal,
                wait_target,
                deadline,
                wake_version=wake_version,
                versioned_states=versioned,
            )
            return

        predicate = _TargetPredicate(
            states=target_states,
            terminal_states=effective_terminal,
            wake_version=wake_version,
            versioned_states=versioned,
        )
        # The state, wire status and reason of the latest full read the hub
        # delivered, whose reason a terminal report without one may name.
        last_read: Optional[tuple[Optional[SandboxState], str, Optional[str]]] = None

        # The latest full read the hub made for this wait (the plain confirming
        # read), whose toolbox URL the handle adopts once the wait ends.
        full_read: Optional[AsyncSandbox] = None
        # The outcome the hub last handed over: the one it resolves with was
        # observed already, unless it resolved from a held state.
        observed: Optional[WaitOutcome] = None

        def _on_observed(outcome: WaitOutcome) -> None:
            nonlocal last_read, full_read, observed
            observed = outcome
            before = self._info
            if wake_version is not None and outcome.version is not None and outcome.version < wake_version:
                # From before the start was accepted: the handle keeps the newer state.
                return
            if outcome.detail is not None:
                if outcome.full_read:
                    full_read = self._adopt_read(outcome.detail)
                else:
                    full_read = self._adopt_batch_item(outcome.detail) or full_read
                # A confirming read that omits the start's fields keeps the
                # report's (the hub merged them into the outcome): a report
                # that sent a null last error clears the handle's, and one
                # that omitted it keeps the handle's.
                if outcome.wake_from_report:
                    if outcome.start_pending is not None and outcome.detail.get("start_pending") is None:
                        self._update(start_pending=outcome.start_pending)
                    if "last_error" not in outcome.detail:
                        self._update(
                            raw_last_error=outcome.last_error
                            if outcome.last_error_sent or outcome.last_error is not None
                            else before.raw_last_error
                        )
                last_read = (self.state, self.raw_state or "", self.error)
            else:
                # A frame without a status leaves the wire status unknown (None,
                # never ""). Its error message is taken verbatim: none means the
                # sandbox has none, so it clears the handle's.
                self._update(state=outcome.state, raw_state=outcome.raw_state or None, error=outcome.reason)
                if outcome.version is not None:
                    self._update(version=outcome.version)
                # A running sandbox has no pending start, whatever the frame says.
                started = outcome.state == "started"
                # Each wake field the frame sent replaces the handle's (an
                # explicit null last_error clears it); an omitted one keeps it.
                if outcome.start_pending is not None:
                    self._update(start_pending=outcome.start_pending and not started)
                elif started:
                    self._update(start_pending=False)
                if outcome.last_error_sent or outcome.last_error is not None:
                    self._update(raw_last_error=outcome.last_error)
            if self._info.start_pending is False:
                self._update(start_timeout_at=None)
            self._keep_wake_fields(before, outcome.version, says_pending=outcome.start_pending is True)

        def _read_query() -> Optional[tuple[str, str]]:
            if wait_target is None:
                return None
            wire = _wait_query_state(wait_target)
            return wait_query_key(wire, effective_terminal, self.raw_state), wire

        api = self._api
        remaining = None if deadline is None else deadline - _clock.monotonic()
        if remaining is not None and remaining <= 0:
            raise _wait_timed_out()
        try:
            resolved = await _until_client_closes(
                api,
                hub.wait(
                    self.id,
                    predicate,
                    timeout=remaining,
                    # `local` names no concrete region.
                    region_hint=None if (self.region or "").strip().lower() == "local" else self.region,
                    on_observed=_on_observed,
                    confirm_held=confirm_held,
                    read_query=_read_query,
                    reader=api,
                ),
            )
        except NotFoundError as error:
            if not missing_is_destroyed or is_batch_request_failure(error):
                raise
            # A sandbox the API no longer finds is gone.
            self._observe_destroyed()
            return
        except RequestTimeoutError as error:
            if error.source != "SDK":
                raise
            # The wait ran out; the last failed read, if any, is the cause.
            raise _wait_timed_out() from error.__cause__
        except SandboxTerminalStateError as error:
            # The report's error message, verbatim (none clears the handle's).
            self._update(state=error.state, error=error.reason)
            if error.raw_state is not None:
                self._update(raw_state=error.raw_state)
            raise _terminal_error_with_reason(self.id, error, last_read) from None
        finally:
            if full_read is not None:
                await self._adopt_toolbox_endpoint(full_read)

        if resolved is not observed:
            # A held state the hub resolved with, which no callback carried.
            # (A read the callback took is adopted once: adopting it again
            # would build a toolbox transport no one closes.)
            _on_observed(resolved)
        # An events frame (or a batched read's item) carries the state and the
        # error message, and no read follows it. A macOS sandbox that comes up
        # (a start or resume, a create or fork)
        # changes the boot mode and the reservation, which neither carries:
        # those waits fill them in with one read within the same budget, only
        # when they end ``started`` (a fork that ends ``paused`` or
        # ``stopped``, or a ``destroyed`` sandbox, has nothing new to fill in). A
        # plain read that resolved the wait (``full_read``) already carries them.
        # The target was observed, so neither a spent budget nor a failed read
        # turns that success into an error.
        if resolved.state != "started" or resolved.full_read or not read_after_target():
            return
        remaining = None if deadline is None else deadline - _clock.monotonic()
        if remaining is not None and remaining <= 0:
            return
        read_started = _clock.monotonic()
        try:
            adopted = await self._refresh_data_within(timeout=remaining, deadline=deadline, fence=wake_version)
        except ClientClosedError:
            # A closed client ends the wait, whatever it observed.
            raise
        except DaytonaError:
            if _client_closing(api):
                # A close that began while the read was on the wire wins.
                raise ClientClosedError() from None
            return
        if _client_closing(api):
            raise ClientClosedError()
        # The read the handle now carries decides: a lifecycle wait never
        # returns a handle outside its targets. A terminal state no lag can show
        # raises; any other state (a read behind the event, or a later
        # transition) polls on under the same deadline. A fenced wake judges
        # the read by its rule: one from before the wake is ignored.
        if wake_version is not None:
            # A read from before the wake (not adopted) decides nothing.
            if adopted and self._judge_poll(predicate):
                return
        elif self.state in target_states:
            return
        elif self.state in confirmed_terminal:
            raise _sandbox_terminal_state_error(
                self.id, self.state, raw_state=self.raw_state or None, reason=self.error
            )
        spacing = PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_S, WAIT_FOR_STATE_MAX_INTERVAL_S)
        spacing.observe(self.raw_state or self.state, _clock.monotonic() - read_started)
        try:
            await self._poll_for_state(
                target_states,
                effective_terminal,
                wait_target,
                deadline,
                last_read_start=read_started,
                spacing=spacing,
                wake_version=wake_version,
                versioned_states=versioned,
            )
        except ClientClosedError:
            raise
        except DaytonaError:
            if _client_closing(api):
                # A close that began while a poll was on the wire wins.
                raise ClientClosedError() from None
            raise
        if _client_closing(api):
            raise ClientClosedError()

    def _judge_poll(self, predicate: _TargetPredicate) -> bool:
        """Judge the handle's latest read for a polling wait: whether it
        reached a target; a terminal state raises."""
        outcome = WaitOutcome(
            self.state,
            self.raw_state or "",
            self.error,
            version=self._info.version,
            start_pending=self._info.start_pending,
            last_error=self._info.raw_last_error,
        )
        verdict = _evaluate(predicate, outcome, self.id)
        if verdict == "reject":
            raise _terminal_error(self.id, predicate, outcome)
        return verdict == "resolve"

    async def _poll_for_state(
        self,
        target_states: frozenset[SandboxState],
        effective_terminal: frozenset[SandboxState],
        wait_target: SandboxWaitState | None,
        deadline: Optional[float],
        *,
        last_read_start: Optional[float] = None,
        retry: Optional[ReadRetry] = None,
        spacing: Optional[PollSpacing] = None,
        wake_version: Optional[int] = None,
        versioned_states: frozenset[SandboxState] = frozenset(),
    ) -> None:
        """The polling half of :meth:`_wait_for_state`: long-poll reads until a target or terminal state.

        ``last_read_start`` (a ``_clock.monotonic()`` instant) is when the
        wait's previous read began; the first read keeps the wait's spacing
        after it. Each read starts no sooner than the wait's spacing after the
        one before it began (:class:`PollSpacing`: 0.2 s, doubling up to 2 s
        while the state stays the same), so a read the server held is followed
        at once. A read that fails transiently is retried with back-off under
        the same deadline (:mod:`._read_retry`), and no sooner than the
        spacing; a spent deadline raises the wait's timeout with the last
        failed read as its cause.
        """
        if retry is None:
            retry = ReadRetry(self._api)
        if spacing is None:
            spacing = PollSpacing(WAIT_FOR_STATE_MIN_INTERVAL_S, WAIT_FOR_STATE_MAX_INTERVAL_S)
        if last_read_start is not None:
            pause = spacing.interval - (_clock.monotonic() - last_read_start)
            # The spacing never spends what is left: with less than it, the
            # one read happens at once.
            if pause > 0 and (deadline is None or deadline - _clock.monotonic() > pause):
                await asyncio.sleep(pause)
        predicate = _TargetPredicate(
            states=target_states,
            terminal_states=effective_terminal,
            wake_version=wake_version,
            versioned_states=versioned_states,
        )
        fresh = False
        # A failed read is retried no sooner than the spacing after it began.
        not_before: Optional[float] = None
        while True:
            if fresh and self._judge_poll(predicate):
                return
            # After a failed read (this loop's or the one before it), the
            # back-off or the server's retry hint, within the deadline.
            await retry.pause(deadline, not_before=not_before)
            remaining_timeout = None if deadline is None else deadline - _clock.monotonic()
            if remaining_timeout is not None and remaining_timeout <= 0:
                raise _wait_timed_out() from retry.last_error
            wait_timeout_ms = (
                WAIT_FOR_STATE_SLICE_MS
                if remaining_timeout is None
                else min(
                    WAIT_FOR_STATE_SLICE_MS,
                    max(1, math.ceil(remaining_timeout * 1000)),
                )
            )
            poll_started = _clock.monotonic()
            try:
                adopted = await self._refresh_data_within(
                    timeout=None if remaining_timeout is None else wait_timeout_ms / 1000,
                    wait=wait_target,
                    wait_timeout_ms=wait_timeout_ms if wait_target is not None else None,
                    deadline=deadline,
                    exact=self._long_poll_exact(wait_target, effective_terminal),
                    fence=wake_version,
                )
            except DaytonaError as error:
                if retry.note(error):
                    not_before = poll_started + spacing.interval
                    continue
                if retry.last_error is not None and _is_wait_timeout(error):
                    raise _wait_timed_out() from retry.last_error
                raise
            retry.succeeded()
            # A read from before the start was accepted decides nothing, and the
            # handle keeps the newer state it has.
            fresh = adopted
            if adopted and self._judge_poll(predicate):
                return
            pause = spacing.observe(self.raw_state or self.state, _clock.monotonic() - poll_started)
            if deadline is not None:
                pause = min(pause, max(0.0, deadline - _clock.monotonic()))
            if pause > 0:
                await asyncio.sleep(pause)

    def _long_poll_exact(
        self, wait_target: SandboxWaitState | None, effective_terminal: frozenset[SandboxState]
    ) -> bool:
        """Whether this wait's next long poll is held with ``wait_exact``
        (:func:`wait_query_key`, given the wire status the handle last saw)."""
        if wait_target is None:
            return False
        key = wait_query_key(_wait_query_state(wait_target), effective_terminal, self.raw_state)
        return key == "wait_exact"

    def _events_hub(self) -> Optional[WaitHub]:
        """The hub, attached on first use if the handle was created off-loop."""
        if self._hub_provider is not None:
            # Consult the owner even when another client keeps the shared hub alive.
            provided = self._hub_provider()
            if self._hub is None or getattr(self._hub, "_closed", False):
                self._hub = provided
        return self._hub

    def _learn_endpoint(self, endpoint_header: Optional[str]) -> None:
        hub = self._events_hub()
        if endpoint_header and hub is not None:
            hub.learn(self.id, endpoint_header, region_hint=self.region)

    def _learn_endpoint_from_headers(self, headers: Mapping[str, str]) -> None:
        self._learn_endpoint(endpoint_from_headers(headers))

    async def _lifecycle_mutation(self, spec: RequestSpec) -> TransportPayload:
        return await self._require_api().send(
            dataclasses.replace(spec, on_headers=self._learn_endpoint_from_headers)
        )

    async def wait(
        self,
        *,
        until: SandboxWaitState | Sequence[SandboxWaitState] = "started",
        timeout: float = 60,
    ) -> Self:
        """Wait until the sandbox reaches ``until`` (one state or any of several) and return ``self``.

        ``timeout`` is the wait budget in seconds (default 60; ``0``, or a value
        above about 24.8 days, waits without a deadline). Running out raises :class:`RequestTimeoutError`;
        reaching ``destroyed`` or ``error`` first (or ``destroying``, unless
        ``until`` includes ``destroyed``) raises
        :class:`SandboxTerminalStateError`. How the wait observes the sandbox
        (the events stream, the confirming read of a terminal report, the
        final check, the batched reads without a stream, the macOS read after
        ``started``) is described in the README's "How waits work" section. A
        target state the stream reports ends the wait with no read. A
        terminal state the stream reports that is not the wait's target is
        confirmed by one read only while budget remains; with the budget
        spent, or when that read fails, the reported state is raised. Refused
        credentials (:class:`AuthenticationError`, :class:`ForbiddenError`), a
        closed client (:class:`ClientClosedError`), a missing sandbox
        (:class:`NotFoundError`: a read answering 404, a complete batched read
        that omits it, or the events stream's not-found, which ends the wait only
        when the stream knew the sandbox (``was_known=true``) or this client
        has already seen a snapshot or event of it (a not-found for an id the
        stream has not seen yet leaves the wait to the batched reads, and one
        from a stream chosen from an earlier API response, a learned endpoint,
        is no answer: the sandbox is subscribed again on its region's stream
        first)), a
        response that breaks the API contract (:class:`BadRequestError`) and
        an unexpected error that is not an SDK error end the wait with their
        own error instead (a missing sandbox after a reported ``destroyed``
        confirms it: that raises :class:`SandboxTerminalStateError`). An id no
        request can carry, or an id of another kind, raises
        :class:`BadRequestError` before any request. The events stream's
        own credential refusals end the wait without batched reads: its first
        two closes refusing the credential (code ``4401``) are retried after
        the reconnect back-off, and the third in a row raises
        :class:`AuthenticationError` (401, ``UNAUTHORIZED``, source ``SDK``);
        a stream ticket refused with 401 or 403 raises that API error. A
        read that fails transiently (no response, a stalled read, HTTP 429
        other than ``LIMIT_EXCEEDED``, or a 5xx other than 501) is retried
        with back-off within the budget, and the timeout then carries the last
        failure as its cause; without a deadline (``timeout=0``) it is retried
        until the server answers or the caller cancels. The confirming read
        and the final check's one read are not retried. Any other failed read
        is raised at once.
        """
        timeout = _validate_timeout(timeout)
        refuse_unreadable_id(self.id)
        try:
            await self._wait_for_state(_wait_states(until), timeout=timeout)
        except SandboxTerminalStateError as error:
            raise _with_operation(self.id, error, "wait") from error.__cause__
        return self

    async def start(self, *, timeout: float = 60, queue_timeout_seconds: Optional[int] = None) -> None:
        """Submit a cold start immediately and wait until the sandbox is ``started``.

        Disk is retained, but saved memory and processes are discarded, including
        when the sandbox is paused. Use :meth:`resume` to restore paused memory.

        ``timeout`` is the wait budget in seconds (default 60; ``0``, or a
        value above about 24.8 days, = no deadline); a terminal state raises :class:`SandboxTerminalStateError`;
        the wait's other errors are as :meth:`wait` describes. Whether the
        sandbox can be started is the API's decision: a refusal surfaces as its
        typed error unchanged. Every call sends a start request without an
        initial read, regardless of cached state: it neither skips a running
        sandbox, joins an existing start, nor waits for a stop or pause to
        settle (the API answers those with its conflict error). HTTP 503 (any
        code) and HTTP 429 other than ``LIMIT_EXCEEDED`` are retried within
        ``timeout``, using the server's retry hint or 1-second backoff doubling
        to 10 seconds; ``timeout=0`` or above about 24.8 days leaves retries
        and readiness unbounded. The last refusal raises unchanged when another
        retry cannot fit (:class:`ServiceUnavailableError` carries the server's
        hint in ``retry_after_seconds``). Connection failures and client
        timeouts are never retried. Retry time from refused attempts and pauses
        is deducted from readiness, excluding the accepted request's duration;
        with no refusal, the full wait budget starts at acceptance.

        **Waiting for capacity.** The platform accepts the start even when no
        runner has room now, and the start waits for one: the sandbox reports
        :attr:`start_pending` (and :attr:`start_timeout_at`) meanwhile, in
        whatever state it waits in (``stopped`` included). ``queue_timeout_seconds``
        bounds that wait on the server (``-1`` the maximum; omitted, the
        server's default of one day, capped by the deployment); it is sent
        only when passed, never derived from ``timeout``. When no runner takes
        the start in time, the sandbox returns to ``stopped`` with its disk
        intact (:attr:`last_error` ``"QUEUE_TIMEOUT"``) and this raises
        :class:`QueueTimeoutError`, a :class:`SandboxTerminalStateError`; call
        :meth:`start` again, later or with a longer ``queue_timeout_seconds``.
        When ``timeout`` runs out first this raises :class:`RequestTimeoutError`
        saying the sandbox is still waiting to start: the start goes on (it is
        not cancelled), and :meth:`stop` cancels it. A short
        ``queue_timeout_seconds`` is the fail-fast choice for callers that try
        another region instead of waiting. The platform exposes no queue
        position or estimate.

        The wait after it is the wait every call makes (the README's "How
        waits work"), with one difference: a ``started`` the events stream
        already held before the request may be from before it, so it ends the
        wait only once the snapshot of a fresh subscribe (or a live event)
        shows it; a fresh target event ends the wait with no read, except for
        the macOS read below. When the server answers with the start's version,
        any observation older than the start is ignored; against a server that
        does not, a sandbox that stays ``stopped`` or ``paused`` (a start the
        platform did not carry out) runs the budget out.

        A stopped or paused macOS sandbox starts with its disk and size on any Mac of the
        organization (the handle reads the sandbox once more after the events
        stream reports ``started``, while budget remains, for its boot mode and
        reservation; a failed read keeps the observed success). Other fields,
        ``started_at``, ``spot_evicted_at`` and the ``lifecycle_policy``
        deadlines included, are as of the last read. After a start on a different Mac, iCloud asks the user to sign in again. It raises :class:`ConflictError` with
        ``DISK_NOT_READY`` while its disk is not ready yet (retry later),
        ``NO_FREE_SLOT`` when no Mac of the organization has space for its
        size, ``MAC_DISK_FULL`` when the Mac with space is low on free disk
        space, and ``NO_ACTIVE_RESERVATION`` when the organization has no Mac
        reservation in the region and auto-reserve is off. When the
        organization has no Mac reservation in the region and auto-reserve is
        on, the start buys one, so it can fail as a create that buys one does: :class:`LimitExceededError` with
        ``limit == "max_mac_reservations"`` at the organization's Mac
        reservation limit, ``AUTO_RESERVE_LIMIT_REACHED``,
        ``NO_MAC_AVAILABLE``, ``INSUFFICIENT_BALANCE`` or ``CHARGE_FAILED``.
        """
        timeout = _validate_timeout(timeout)
        body = _wake_body(queue_timeout_seconds)
        refuse_unreadable_id(self.id)
        wake, timeout = await self._submit_wake("start", body, timeout)
        # A macOS start can change the boot mode and the reservation: one read
        # after the events report fills them in.
        await self._wait_for_wake(
            wake,
            "start",
            ["started"],
            DEFAULT_SANDBOX_TERMINAL_STATES,
            timeout=timeout,
            read_after_target=self._is_macos,
            confirm_held=True,
        )

    async def stop(self, *, timeout: float = 60) -> None:
        """Stop the sandbox and wait until it is ``stopped``.

        ``timeout`` is the wait budget in seconds (default 60; ``0``, or a
        value above about 24.8 days, = no deadline); running out raises :class:`RequestTimeoutError`, and a
        terminal state raises :class:`SandboxTerminalStateError`; the wait's
        other errors are as :meth:`wait` describes. Which
        sandboxes can stop (persistent non-GPU sandboxes, including macOS) is the API's
        decision; a refusal surfaces as its typed error. While it is stopped,
        toolbox calls (process, files, git, …) and its preview URLs answer
        :class:`SandboxNotRunningError` (409, ``SANDBOX_NOT_RUNNING``);
        :meth:`start` it first.

        A stop also cancels a start, resume or restart that is still waiting
        for capacity (:attr:`start_pending`): the sandbox returns to where it
        rested and keeps its data: ``stopped``, or, when the API answers the
        stop with ``paused`` (a resume no runner had taken yet), ``paused``
        with its memory, where the wait then ends. Abandoning a wait (a timeout, a cancelled task, a closed
        client) never cancels anything on the server; :meth:`delete` deletes
        the sandbox and its data instead.
        """
        timeout = _validate_timeout(timeout)
        refuse_unreadable_id(self.id)
        spec, submitted = self._submitted(RequestSpec("POST", f"/sandboxes/{quote(self.id, safe='')}/stop"))
        accepted = await self._lifecycle_mutation(spec)
        # Only an accepted stop cancels a wake sent before it.
        self._stop_submitted = max(self._stop_submitted, submitted())
        # A stop that cancelled a resume still waiting for capacity lands the
        # sandbox back where it rested: `paused`, its memory kept.
        landed: SandboxState = "paused" if _accepted_status(accepted) == "paused" else "stopped"
        stop_version = _accepted_version(accepted)
        if stop_version is not None:
            self._stop_version = max(stop_version, self._stop_version or 0)
        # An accepted stop cancels any start still waiting for capacity,
        # whether or not its wait then completes, but not a wake the server
        # accepted after it.
        if not self._woken_after(stop_version):
            self._update(start_pending=False, start_timeout_at=None)
        wakes = self._wakes
        try:
            await self._wait_for_state([landed], timeout=timeout)
        except SandboxTerminalStateError as error:
            raise _with_operation(self.id, error, "stop") from error.__cause__
        finally:
            # With the stop's version known, a wake accepted before it is not
            # adopted, so the count moves only for one accepted after it (or
            # one whose order against the stop is unknown).
            if self._wakes == wakes and not self._woken_after(stop_version):
                self._update(start_pending=False, start_timeout_at=None)

    def _woken_after(self, stop_version: Optional[int]) -> bool:
        """Whether the handle adopted a wake the server accepted after a stop
        it accepted at ``stop_version``, or saw a pending start at a later
        version (a wake another caller sent, read by a refresh)."""
        if stop_version is None:
            return False
        newest = max(self._wake_version or 0, self._pending_version or 0)
        return newest > stop_version

    async def pause(self, *, timeout: float = 60) -> None:
        """Pause the sandbox with its memory and wait until it is ``paused``.

        Persistence is required; sandboxes with volumes cannot pause. Memory
        and processes survive pause/resume, unlike stop/start, which keeps disk.
        ``timeout`` is the wait budget in seconds (default 60; ``0``, or a
        value above about 24.8 days, = no deadline). A pause that fails returns the sandbox to ``started``; this
        then raises :class:`SandboxTerminalStateError` once that state is
        confirmed (see the README's "How waits work"; without the events
        stream, up to one 30-second held read later). A paused macOS sandbox
        keeps its memory on its Mac. With auto-renew on, it keeps its
        reservation renewing; otherwise the sandbox is stopped, with its disk,
        before the reservation ends.
        """
        timeout = _validate_timeout(timeout)
        refuse_unreadable_id(self.id)
        await self._lifecycle_mutation(RequestSpec("POST", f"/sandboxes/{quote(self.id, safe='')}/pause"))
        try:
            await self._wait_for_state(["paused"], _PAUSE_TERMINAL_STATES, timeout=timeout)
        except SandboxTerminalStateError as error:
            raise _with_operation(self.id, error, "pause") from error.__cause__

    async def resume(self, *, timeout: float = 60, queue_timeout_seconds: Optional[int] = None) -> None:
        """Restore a paused sandbox's memory and processes and wait until it is ``started``.

        Unlike :meth:`start`, this preserves saved memory and requires a paused sandbox.

        ``timeout`` is the wait budget in seconds (default 60; ``0``, or a
        value above about 24.8 days, = no deadline). A resume that cannot finish ends ``stopped``; this then
        raises :class:`SandboxTerminalStateError`. A macOS sandbox is read once
        more after the events stream reports ``started``, while budget
        remains, for its boot mode and reservation; a failed read keeps the
        observed success. Other fields, ``started_at``, ``spot_evicted_at`` and
        the ``lifecycle_policy`` deadlines included, are as of the last read.

        A resume waits for capacity as :meth:`start` does
        (``queue_timeout_seconds``, :attr:`start_pending`): when no runner takes
        it in time, the sandbox returns to ``paused`` with its memory intact and
        this raises :class:`QueueTimeoutError`; when ``timeout`` runs out first
        this raises :class:`RequestTimeoutError` saying it is still waiting, and
        :meth:`stop` cancels it.

        Whether the sandbox can resume is the API's decision; a refusal
        surfaces as its typed error. Capacity refusals retry exactly as on
        :meth:`start`, sharing ``timeout`` with readiness; ``timeout=0``
        leaves both unbounded. A sandbox that is not paused, or whose
        saved state is unavailable, raises :class:`ConflictError` with
        ``CONFLICT``, and a sandbox class that cannot resume raises
        :class:`NotSupportedForClassError` (``NOT_SUPPORTED_FOR_CLASS``). A
        paused macOS sandbox whose Mac reservation is ending raises
        :class:`ConflictError` with
        ``NO_ACTIVE_RESERVATION``: its memory is on that Mac, so another
        reservation cannot take it over. The sandbox is stopped with its disk
        when the reservation ends, and :meth:`start` can then start it under
        another reservation. A suspended organization raises
        :class:`OrgSuspendedError`, a project at its monthly budget
        :class:`ProjectBudgetExceededError`, and a resume the platform cannot
        take now :class:`ServiceUnavailableError`.
        """
        timeout = _validate_timeout(timeout)
        body = _wake_body(queue_timeout_seconds)
        refuse_unreadable_id(self.id)
        wake, timeout = await self._submit_wake("resume", body, timeout)
        await self._wait_for_wake(
            wake,
            "resume",
            ["started"],
            _RESUME_TERMINAL_STATES,
            timeout=timeout,
            # Asked when the events report arrives: a handle built from an id
            # alone learns its class only from a read during the wait.
            read_after_target=self._is_macos,
        )

    async def restart(self, *, timeout: float = 60, queue_timeout_seconds: Optional[int] = None) -> None:
        """Restart a running sandbox and wait until it is up again.

        A persistent Linux or Windows sandbox stops, keeping its disk, then starts
        again, and the wait ends when it is ``started`` again. A GPU sandbox that runs
        in a virtual machine reboots in place instead, keeping its GPUs, address and
        disk: it stays ``started`` throughout, and the wait ends once its toolbox
        answers again (the sandbox's own setup, such as its user and environment, may
        still be finishing for a moment). Either way running processes and
        memory are not kept. ``timeout`` is the wait budget in seconds, counted from the
        restart's acceptance (default 60; ``0``, or a value above about 24.8 days, = no
        deadline); there is no option to return without waiting.

        The API's answer says which restart it is: ``running`` for a reboot in place,
        ``stopping`` (or any other status) for a stop and a start. For a reboot in place the wait asks
        the sandbox's toolbox for its version, at most every half second; an answer
        that fails transiently (no response, a client timeout, HTTP 429 other than
        ``LIMIT_EXCEEDED``, a 5xx other than 501: the rebooting guest) is asked again
        with back-off within the budget, and the timeout
        (:class:`RequestTimeoutError`) then carries the last failure as its cause. A
        toolbox that answers that the sandbox is not running
        (:class:`SandboxNotRunningError`) or that it failed to start
        (:class:`SandboxStartFailedError`, the answer after a reboot that failed)
        ends the wait with one read of the sandbox: a state other than ``started``
        (``error`` after a failed reboot) raises :class:`SandboxTerminalStateError`
        with the sandbox's reason, else the toolbox's error is raised. Any other failure is raised at once. A handle with
        no toolbox URL (one built from an id) reads the sandbox once first.

        For a stop and a start, the wait counts ``started`` only after it has seen the
        sandbox leave it (``stopping``, ``stopped`` or a start state), so the ``started`` before the
        restart never ends it. Each step waits as the README's "How waits work"
        describes: a terminal report is confirmed by one read only while budget
        remains, and with the budget spent, or when that read fails, the
        reported state is raised; a target state the events stream already held
        when a step began (possibly from before the restart) counts only once a
        fresh snapshot shows it. A confirming read can also refute the report
        (it shows a state the step goes on through): the step keeps waiting,
        and a report the stream keeps repeating is read again on the back-off
        the README describes. Refused credentials (:class:`AuthenticationError`,
        :class:`ForbiddenError`; the events stream's own refusals as
        :meth:`wait` describes), a closed client (:class:`ClientClosedError`),
        a missing sandbox (:class:`NotFoundError`, as :meth:`wait` describes),
        a response that breaks the API contract (:class:`BadRequestError`) and
        an unexpected error that is not an SDK error end the wait with their
        own error instead, with one exception:
        when the events stream reported ``destroyed`` and the
        confirming read no longer finds the sandbox, that confirms the report
        and :class:`SandboxTerminalStateError` is raised.

        The start after the stop waits for capacity as :meth:`start` does
        (``queue_timeout_seconds``, :attr:`start_pending`): when the server
        answers with the restart's version, observations older than the
        restart are ignored, a ``stopped`` sandbox whose start is pending keeps
        the wait going, and one whose start ended raises
        :class:`QueueTimeoutError` when no runner took it in time (the sandbox
        stays ``stopped``, its disk intact), or :class:`SandboxTerminalStateError`
        with its reason otherwise. When ``timeout`` runs out first this raises
        :class:`RequestTimeoutError` saying it is still waiting to start, and
        :meth:`stop` cancels it. The rest of this paragraph describes a server
        that does not answer with the version.

        Reaching ``error``, ``destroying`` or ``destroyed`` raises
        :class:`SandboxTerminalStateError`; so does a return to ``stopped`` or
        ``paused`` once the wait has seen the start begin. The wait runs out
        (:class:`RequestTimeoutError`) when the start after the stop is refused, or
        fails before the wait sees it begin, and the sandbox stays ``stopped`` (the
        reason is in :attr:`error`), and when the sandbox stops and starts again between
        two of the wait's observations (reads or events). Reads are not always in order:
        a read that shows a start state before the stop can let the ``started`` before
        the restart end the wait.

        Whether the sandbox can restart is the API's decision; a refusal surfaces as its
        typed error: a sandbox class that cannot restart (macOS, or a GPU sandbox that
        does not run in a virtual machine) raises :class:`NotSupportedForClassError`
        (``NOT_SUPPORTED_FOR_CLASS``), a sandbox that is not persistent, not running or
        already restarting :class:`ConflictError` (``CONFLICT``), a suspended
        organization :class:`OrgSuspendedError`, and a project at its monthly budget
        :class:`ProjectBudgetExceededError`. :class:`ServiceUnavailableError` (503)
        means the platform could not start the restart or, for a GPU sandbox, that a
        restart is still under way: check the sandbox (its toolbox answers again once
        the reboot is done) before retrying, since a retry reboots it again. An answer
        without a ``status`` string raises :class:`BadRequestError` (source ``SDK``)
        with nothing waited for.
        """
        timeout = _validate_timeout(timeout)
        body = _wake_body(queue_timeout_seconds)
        refuse_unreadable_id(self.id)
        spec, submitted = self._submitted(
            RequestSpec("POST", f"/sandboxes/{quote(self.id, safe='')}/restart", json_body=body)
        )
        accepted = await self._lifecycle_mutation(spec)
        status = _restart_status(accepted)
        # The budget counts from acceptance, as for the other lifecycle verbs.
        deadline = _wait_deadline(timeout)
        wake = dataclasses.replace(_wake_accepted(accepted), submitted=submitted())
        fence = wake.version
        if status == _RESTART_IN_PLACE_STATUS:
            # Running when accepted: no start waits for capacity.
            self._adopt_wake(dataclasses.replace(wake, start_pending=False))
            await self._await_rebooted_toolbox(deadline, fence)
            return
        self._adopt_wake(wake)

        def remaining() -> float:
            if deadline is None:
                return 0.0
            left = deadline - _clock.monotonic()
            if left <= 0:
                raise _wait_timed_out()
            return left

        # The events hub may hold a state from before the restart (its
        # `started` above all): a target it held when a step registered counts
        # once the snapshot answering a fresh subscribe shows it; a frame
        # received since needs no confirmation.
        # With the version fence the ``started`` before the restart is ignored,
        # so the first step may end on the restarted one: a ``started`` with no
        # version cannot be placed after the restart, and does not count.
        first: Sequence[SandboxState] = (
            _RESTART_LEFT_STARTED_STATES if fence is None else (*_RESTART_LEFT_STARTED_STATES, "started")
        )
        try:
            await self._wait_for_state(
                first,
                timeout=remaining(),
                confirm_held=True,
                wake_version=fence,
                versioned_states=("started",),
            )
            if self.state in ("stopping", "stopped"):
                await self._wait_for_state(
                    _RESTART_START_STATES, timeout=remaining(), confirm_held=True, wake_version=fence
                )
            if self.state != "started":
                # The start has begun: a return to stopped or paused is its failure.
                await self._wait_for_state(
                    ["started"],
                    _RESTART_START_TERMINAL_STATES,
                    timeout=remaining(),
                    confirm_held=True,
                    wake_version=fence,
                )
        except SandboxTerminalStateError as error:
            raise _rebuilt(
                error,
                self.id,
                raw_state=error.raw_state,
                reason=error.reason,
                operation=error.operation or "restart",
                timeout_at=wake.start_timeout_at,
            ) from error.__cause__
        except RequestTimeoutError as error:
            if fence is None or error.source != "SDK":
                raise
            raise _still_waiting(self.id) from error.__cause__

    async def _submit_wake(
        self, verb: str, body: Optional[Dict[str, JsonValue]], timeout: float
    ) -> tuple[_WakeAccepted, float]:
        """Submit a start or resume, retrying capacity refusals within the
        call's budget; the acceptance and the budget left for readiness."""
        sandbox = quote(self.id, safe="")
        path = f"/sandboxes/{sandbox}/start" if verb == "start" else f"/sandboxes/{sandbox}/resume"
        spec, submitted = self._submitted(
            RequestSpec("POST", path, json_body=body, on_headers=self._learn_endpoint_from_headers)
        )
        payload, retry_elapsed = await send_with_capacity_retry(
            self._require_api(), spec, timeout if timeout > 0 else float("inf")
        )
        if timeout > 0:
            timeout -= retry_elapsed
            if timeout <= 0:
                raise _wait_timed_out()
        return dataclasses.replace(_wake_accepted(payload), submitted=submitted()), timeout

    async def _wait_for_wake(
        self,
        wake: _WakeAccepted,
        operation: str,
        states: Sequence[SandboxState],
        terminal_states: Sequence[SandboxState],
        *,
        timeout: float,
        read_after_target: Callable[[], bool] = lambda: False,
        confirm_held: bool = False,
    ) -> None:
        """The wait after an accepted start or resume (fenced by the version the
        server answered with, when it did)."""
        self._adopt_wake(wake)
        try:
            await self._wait_for_state(
                states,
                terminal_states,
                timeout=timeout,
                read_after_target=read_after_target,
                confirm_held=confirm_held,
                wake_version=wake.version,
            )
        except SandboxTerminalStateError as error:
            raise _rebuilt(
                error,
                self.id,
                raw_state=error.raw_state,
                reason=error.reason,
                operation=error.operation or operation,
                timeout_at=wake.start_timeout_at,
            ) from error.__cause__
        except RequestTimeoutError as error:
            if wake.version is None or error.source != "SDK":
                raise
            raise _still_waiting(self.id) from error.__cause__

    def _submitted(self, spec: RequestSpec) -> tuple[RequestSpec, Callable[[], int]]:
        """``spec`` numbered in this handle's send order, and the number of
        its latest attempt (each attempt the transport sends takes the next)."""
        self._submissions += 1
        latest = self._submissions

        def on_send() -> None:
            nonlocal latest
            self._submissions += 1
            latest = self._submissions

        return dataclasses.replace(spec, on_send=on_send), lambda: latest

    def _adopt_wake(self, wake: _WakeAccepted) -> None:
        """The accepted start replaces the last one's outcome on the handle.

        An answer without a version (none, or 0) fences nothing and records no
        wake version, but its ``start_pending`` and deadline, when it carries
        them, are still the handle's; one that carries neither changes nothing,
        and so does one whose request went out before a stop this handle sent
        (the stop cancelled it, and nothing orders the two answers). Nor
        does one at a version below the highest the handle observed (``_seen_version``)."""
        if wake.version is None:
            if wake.start_pending is None or wake.submitted < self._stop_submitted:
                return
            self._wakes += 1
            self._update(
                start_pending=wake.start_pending,
                start_timeout_at=None if wake.start_pending is False else wake.start_timeout_at,
                raw_last_error=None,
            )
            return
        if self._stop_version is not None and wake.version < self._stop_version:
            # A delayed answer to a wake a stop the handle accepted cancelled.
            return
        if self._wake_version is not None and wake.version < self._wake_version:
            # A delayed answer to a wake older than one the handle adopted.
            return
        if self._seen_version is not None and wake.version < self._seen_version:
            # A delayed answer to a wake whose end the handle already observed.
            return
        self._wakes += 1
        self._wake_version = wake.version
        self._update(
            start_pending=True if wake.start_pending is None else wake.start_pending,
            start_timeout_at=None if wake.start_pending is False else wake.start_timeout_at,
            raw_last_error=None,
            version=max(wake.version, self._info.version or 0),
        )

    async def _await_rebooted_toolbox(self, deadline: Optional[float], fence: Optional[int] = None) -> None:
        """The wait of a restart in place: until the toolbox answers ``GET
        /version`` (the API answered the restart once the old guest went down,
        so the next answer is the rebooted guest's). A detail read older than
        ``fence`` (the restart's version) or than the highest version the
        handle took (``_seen_version``) answers nothing and is not taken: the
        toolbox is probed again at the usual pace within the deadline, and a
        timeout carries the latest probe's error as its cause."""
        # The latest probe failure, transient or answered by a stale read.
        last: Optional[DaytonaError] = None
        if self._toolbox is None:
            await self._refresh_data_within(deadline=deadline)
        toolbox = self._require_toolbox()
        retry = ReadRetry(toolbox)
        while True:
            probe_started = _clock.monotonic()
            if deadline is not None and probe_started >= deadline:
                raise _wait_timed_out() from last
            probe_timeout = (
                _RESTART_PROBE_TIMEOUT_S
                if deadline is None
                else min(_RESTART_PROBE_TIMEOUT_S, deadline - probe_started)
            )
            try:
                await toolbox.send(RequestSpec("GET", "/version", timeout=probe_timeout))
                return
            except (SandboxNotRunningError, SandboxStartFailedError) as error:
                floor = max(fence or 0, self._seen_version or 0)
                if not await self._refresh_data_within(deadline=deadline, fence=floor or None):
                    last = error
                    pause = probe_started + _RESTART_PROBE_INTERVAL_S - _clock.monotonic()
                    if deadline is not None:
                        pause = min(pause, deadline - _clock.monotonic())
                    if pause > 0:
                        await retry.sleep(pause)
                    continue
                if self.state != "started":
                    raise SandboxTerminalStateError(
                        self.id,
                        self.state,
                        raw_state=self.raw_state or None,
                        reason=self.error,
                        operation="restart",
                    ) from error
                raise
            except DaytonaError as error:
                if (
                    isinstance(error, ClientTimeoutError)
                    and deadline is not None
                    and _clock.monotonic() >= deadline
                ):
                    raise _wait_timed_out() from error
                if not retry.note(error):
                    raise
                last = error
            await retry.pause(deadline, not_before=probe_started + _RESTART_PROBE_INTERVAL_S)

    async def fork(
        self,
        *,
        name: Optional[str] = None,
        memory: Optional[bool] = None,
        wait_seconds: float = 60,
        idempotency_key: Optional[str] = None,
    ) -> AsyncSandbox:
        """Fork this sandbox and return the fork's handle.

        Fork requires a persistent sandbox (``persistent=True`` on create);
        on one that is not, the API raises :class:`ConflictError` (409).
        Sandboxes with attached volumes cannot fork.
        While the source is still starting, stopping or pausing, the API may report
        ``SANDBOX_TRANSITION_IN_PROGRESS``. This submission retries that code
        for up to 30 seconds; other conflicts are raised immediately.
        Pass ``idempotency_key`` to retry the same source and fork options
        across calls. Omitting it generates a fresh key per call, even for
        named forks. Reusing a key for a different fork raises
        :class:`ConflictError` (409); a fork that is no longer available
        raises :class:`GoneError` (410). Deleting the fork releases its key.
        By default the fork continues from the source's memory (running
        processes included). ``memory=False`` copies only the disk, and the
        fork boots fresh. A macOS fork copies the disk only: omit ``memory``
        or pass ``memory=False`` (``memory=True`` is refused with
        ``NOT_SUPPORTED_FOR_CLASS``); a fork of a running macOS sandbox boots
        with a fresh machine identity. A macOS fork answers ``DISK_NOT_READY``
        while the source's disk is not ready yet; retry later. A Windows fork
        always copies memory, so its source must be running or paused: a
        stopped one raises :class:`ConflictError` (409). ``memory=False``, or
        a fork the API does not support for the sandbox, raises
        :class:`NotSupportedForClassError` (409). An organization without
        Windows access gets :class:`FeatureNotEnabledError` (403).

        ``wait_seconds`` (default 60; ``0`` returns as soon as the API accepts
        the fork; a value above about 24.8 days, the timer maximum, waits with
        no deadline) bounds the wait for the state the fork settles in: a fork of
        a running source waits for ``started``, even if a macOS fork is
        temporarily ``stopped`` while its source releases the disk. A fork of
        a paused or stopped macOS source waits for ``stopped``. Forks of a
        persistent Linux or Windows source otherwise rest ``paused`` for a
        memory fork of a paused source, else ``stopped`` (call ``start()``). A fork that waits reads its source just
        before the request; a source read while it moves (``queued``,
        ``creating`` or ``starting`` toward ``started``, ``pausing`` toward
        ``paused``, ``stopping`` toward ``stopped``) counts as the state it
        moves to, since the API forks it from there, and a source read as
        ``unknown``, ``error``, ``destroying`` or ``destroyed`` waits for the
        first of ``started``, ``paused`` and ``stopped``. Like ``create()``, ``fork()`` never raises
        because of how the wait ended: the default 60-second budget may return
        a not-yet-started handle. When the budget runs out or the fork fails,
        it returns the handle — check ``fork.state``.
        """
        budget = _validate_wait_seconds(wait_seconds)
        source_persistence = self.persistent
        # None: no deadline (above the timer maximum); 0.0: one request.
        waits = budget is None or budget > 0
        if name is not None and (not isinstance(name, str) or not name.strip()):
            raise create_error("fork name must be a non-empty string when given", 400, "BAD_REQUEST", "SDK")
        if name is not None and has_surrogate(name):
            raise create_error("fork name must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK")
        if memory is not None and not isinstance(memory, bool):
            raise create_error("fork memory must be a boolean", 400, "BAD_REQUEST", "SDK")
        key = None if idempotency_key is None else idempotency_key_text(idempotency_key)
        # The preflight of every lifecycle call: an id no request can carry,
        # or a well-formed id of another kind, is refused before the source
        # is read.
        refuse_unreadable_id(self.id)
        class_known = self.sandbox_class is not None
        # wait_seconds=0 is one request, as for create: the route is the same
        # for every class, so an unknown class is not read first; the fork then
        # carries the source's class only when this handle knows it.
        sandbox_class: Optional[str] = (
            await self._require_sandbox_class() if waits else (self.raw_sandbox_class or self.sandbox_class)
        )
        targets: list[SandboxWaitState] = ["started"]
        if waits and class_known:
            # Refresh once before the POST; loading the class may already have
            # read the source. A running macOS fork's stopped state is interim.
            await self.refresh_data()
        body: JsonObject = {}
        if name is not None:
            body["name"] = name
        if memory is not None:
            body["memory"] = memory
        endpoints: list[str] = []

        def _capture_endpoint(headers: Mapping[str, str]) -> None:
            endpoint = endpoint_from_headers(headers)
            if endpoint:
                endpoints.append(endpoint)

        payload, retried = await send_with_transition_retry(
            self._require_api(),
            RequestSpec(
                "POST",
                f"/sandboxes/{quote(self.id, safe='')}/fork",
                json_body=body,
                headers={"Idempotency-Key": key if key is not None else str(uuid.uuid4())},
                on_headers=_capture_endpoint,
            ),
        )
        data = expect_fork_resp(payload)
        fork_id = data.id
        # The fork's detail read counts against the wait budget; with no
        # deadline it is an ordinary request, bounded by the request timeout.
        deadline = _clock.monotonic() + budget if budget is not None and budget > 0 else None
        detail: Optional[Mapping[str, JsonValue]] = None
        # wait_seconds=0 is one request, as for create: no detail read, and a
        # zero budget never becomes an unbounded read.
        if waits:
            try:
                with anyio.move_on_after(
                    math.inf if deadline is None else max(0.0, deadline - _clock.monotonic())
                ):
                    if retried:
                        # A refused POST invalidates the pre-submission state.
                        await self.refresh_data()
                    targets = _fork_wait_targets(self.state, sandbox_class, memory)
                    detail = sandbox_detail_wire(
                        await self._require_api().send(
                            RequestSpec("GET", f"/sandboxes/{quote(fork_id, safe='')}")
                        )
                    )
            except DaytonaError:
                # The fork exists; a failed read never costs the caller its handle.
                detail = None
        accepted = data.to_dict()
        if self.persistent is not None:
            source_persistence = self.persistent
        forked_from = accepted.get("forked_from") or self.id
        if detail is not None and not detail.get("forked_from"):
            # A detail without `forked_from` keeps the source's id the fork names.
            detail = {**detail, "forked_from": forked_from}
        if detail is not None and detail.get("persistent") is None and source_persistence is not None:
            detail = {**detail, "persistent": source_persistence}
        # The fork gets its own toolbox URL from the API; inheriting the
        # parent's override could send its file and process calls to the parent.
        fork = AsyncSandbox._from_api(
            detail
            if detail is not None
            else {
                "id": fork_id,
                "status": accepted.get("status"),
                "forked_from": forked_from,
                **({"persistent": source_persistence} if source_persistence is not None else {}),
                **({"class": sandbox_class} if sandbox_class is not None else {}),
            },
            self._api,
            None,
            toolbox_owner=self._toolbox_owner,
            toolbox_base_url=data.toolbox_proxy_url or None,
            request_timeout=self._request_timeout,
            # The events hub IS inherited: it is per process and identity, not
            # per sandbox (unlike the toolbox override above).
            hub=self._events_hub(),
            hub_provider=self._hub_provider,
            toolbox_url_from_api=True,
        )
        if detail is None:
            # The fork response carries no labels: unknown until a detail read.
            fork._update(labels=None)
        for endpoint in endpoints:
            # Source and fork share the regional API endpoint that accepted the fork.
            self._learn_endpoint(endpoint)
            fork._learn_endpoint(endpoint)
        if detail is None or not waits or fork.state in targets:
            return fork
        if deadline is None:
            # No deadline: the state wait's 0 is no deadline.
            await _wait_without_raising_for_its_end(fork, targets, 0)
            return fork
        remaining = deadline - _clock.monotonic()
        if remaining > 0:
            await _wait_without_raising_for_its_end(fork, targets, remaining)
        return fork

    async def delete(self, *, timeout: float = 60) -> None:
        """Delete the sandbox and wait until it is ``destroyed``.

        A delete also cancels a create that is still waiting for capacity or
        booting, and releases its idempotency key. It deletes the sandbox and
        its data even while a start or resume is waiting for capacity: to cancel
        only that start and keep the data, call :meth:`stop` instead.

        ``timeout`` is the wait budget in seconds (default 60; ``0``, or a
        value above about 24.8 days, = no deadline); running out raises :class:`RequestTimeoutError`, and an
        ``error`` state raises :class:`SandboxTerminalStateError` (one the
        events stream reports is confirmed by one read first while budget
        remains, and a confirming read, plain or batched, that refutes it
        leaves the wait going, the report read again on the back-off the
        README describes while the stream repeats it; with the budget spent,
        or when that read fails, the reported state is raised; an ``error``
        that a batched read made while no stream can decide shows ends the
        wait at once). Refused credentials (:class:`AuthenticationError`,
        :class:`ForbiddenError`; the events stream's own refusals as
        :meth:`wait` describes), a closed client (:class:`ClientClosedError`),
        a response that breaks the API contract (:class:`BadRequestError`) and
        an unexpected error that is not an SDK error end the wait with their
        own error instead. A sandbox the server no longer finds while waiting
        counts as destroyed: a plain read of it answering 404, a complete
        batched read whose successful answer omits it, or the events stream's not-found, which ends the wait only
        when the stream knew the sandbox (``was_known=true``) or this client
        has already seen a snapshot or event of it (a not-found for an id the
        stream has not seen yet leaves the wait to the batched reads, and one
        from a stream chosen from an earlier API response, a learned endpoint,
        is no answer: the sandbox is subscribed again on its region's stream
        first). A batched read request that fails
        is never a missing sandbox and never completes the delete: a transient
        failure is retried within the budget, and any other ends the wait with
        its error (the request's own 404 as :class:`NotSupportedError`, 501).
        Deleting the sandbox's image or snapshot
        right afterwards may still be refused with 409 for a while:
        ``images.delete()`` and ``snapshots.delete()`` retry it when the API
        answers ``SANDBOX_TRANSITION_IN_PROGRESS``, and raise a plain
        ``CONFLICT`` at once.
        """
        timeout = _validate_timeout(timeout)
        refuse_unreadable_id(self.id)
        await self._lifecycle_mutation(RequestSpec("DELETE", f"/sandboxes/{quote(self.id, safe='')}"))
        try:
            await self._wait_for_state(["destroyed"], timeout=timeout, missing_is_destroyed=True)
        except NotFoundError as error:
            # A failed batch request says nothing about this sandbox.
            if is_batch_request_failure(error):
                raise
            # A sandbox the API no longer finds is gone: the wire status of `destroyed`.
            self._observe_destroyed()
        except SandboxTerminalStateError as error:
            raise _with_operation(self.id, error, "delete") from error.__cause__

    async def update_lifecycle_policy(
        self,
        *,
        timeout_seconds: Optional[int] = None,
        on_timeout: Optional[LifecycleAction] = None,
        idle_expiry_seconds: Optional[int] = None,
        on_idle_timeout: Optional[LifecycleAction] = None,
        wake_on_request: Optional[bool] = None,
    ) -> SandboxLifecycle:
        """Update this sandbox's lifecycle policy; omitted knobs stay unchanged.

        ``timeout_seconds`` re-anchors the deadline from now (``>= 1``; the timeout
        cannot be disabled). ``idle_expiry_seconds=DISABLED`` clears the idle pair;
        arming it on a sandbox with no idle policy requires ``on_idle_timeout``.
        ``wake_on_request=True`` enables automatic start/resume on incoming
        authenticated toolbox, SSH and private-preview requests for persistent Linux only; ``False`` disables it.
        Setting either action to ``"delete"`` — or touching a pair whose current
        or resulting action is ``"delete"`` — requires the API key to hold
        ``delete:sandboxes`` in addition to ``write:sandboxes``. A sandbox that
        is deleted or being deleted raises :class:`ConflictError` (``CONFLICT``).
        """
        requested: LifecyclePolicyOptions = {}
        if timeout_seconds is not None:
            requested["timeout_seconds"] = timeout_seconds
        if on_timeout is not None:
            requested["on_timeout"] = on_timeout
        if idle_expiry_seconds is not None:
            requested["idle_expiry_seconds"] = idle_expiry_seconds
        if on_idle_timeout is not None:
            requested["on_idle_timeout"] = on_idle_timeout
        if wake_on_request is not None:
            requested["wake_on_request"] = wake_on_request
        body = lifecycle_body(requested)
        if body is None:
            raise create_error(
                "update_lifecycle_policy requires at least one lifecycle field", 400, "BAD_REQUEST", "SDK"
            )
        # Policies use the raw class: delete is valid even for a class this SDK
        # does not otherwise know. One read resolves missing metadata.
        needs_persistence = body.get("wake_on_request") is True or any(
            body.get(field) in ("stop", "pause") for field in LIFECYCLE_ACTION_FIELDS
        )
        if (self.raw_sandbox_class is None and self.sandbox_class is None) or (
            needs_persistence and self.persistent is None
        ):
            await self.refresh_data()
        sandbox_class = self.raw_sandbox_class or self.sandbox_class or "unknown"
        assert_lifecycle_class_support(
            body,
            sandbox_class=sandbox_class,
            persistent=self.persistent,
            action="update_lifecycle_policy",
        )
        data = expect_sandbox_lifecycle_policy(
            await self._require_api().send(
                RequestSpec(
                    "PATCH",
                    f"/sandboxes/{quote(self.id, safe='')}/lifecycle-policy",
                    json_body=body,
                    on_headers=self._learn_endpoint_from_headers,
                )
            )
        )
        policy = parse_lifecycle(data)
        self._update_lifecycle(policy, data)
        return policy

    async def reset_idle_timer(self) -> SandboxLifecycle:
        """Reset this sandbox's idle timer (an explicit out-of-band keepalive).

        For work the platform cannot see: bumps the sandbox's activity clock
        (``last_activity_at``, attributed
        server-side to the ``api`` source), which restarts the idle countdown —
        ``idle_timeout_at`` re-anchors to now + ``idle_expiry_seconds``. The
        wall-clock ``timeout_at`` is NOT affected. Succeeds whether or not an
        idle timeout is armed (an unarmed sandbox echoes
        ``idle_timeout_at=None``), and in any state but deleting or deleted —
        a never-started sandbox already carries its creation-time activity
        stamp, which the reset advances. A sandbox that is deleted or being
        deleted raises :class:`ConflictError` (``CONFLICT``).

        The echo is the full post-reset lifecycle, the same shape
        :meth:`update_lifecycle_policy` returns. Advance-only: a newer concurrent
        activity bump keeps the clock, and what comes back is the state that
        won.
        """
        data = expect_sandbox_lifecycle_policy(
            await self._require_api().send(
                RequestSpec("POST", f"/sandboxes/{quote(self.id, safe='')}/reset-idle-timer")
            )
        )
        fresh = parse_lifecycle(data)
        # Concurrent resets can return out of order, and a late-arriving older
        # echo must not roll the cached clock backwards. A real reset always
        # echoes a clock, so a degenerate echo whose clock is missing or
        # unparseable is evidence of something wrong and never replaces a valid
        # cached one; a cache that is empty or unparseable always takes the
        # fresh echo.
        cached_at = _parse_activity_clock(
            self.lifecycle_policy.last_activity_at if self.lifecycle_policy else None
        )
        echoed_at = _parse_activity_clock(fresh.last_activity_at)
        if cached_at is None or (echoed_at is not None and echoed_at >= cached_at):
            self._update_lifecycle(fresh, data)
        return fresh

    async def get_network_policy(self) -> NetworkPolicyInfo:
        response = await self._require_api().get(f"/sandboxes/{quote(self.id, safe='')}/network-policy")
        return parse_network_policy_response(response)

    async def update_network_policy(
        self,
        *,
        network_policy: NetworkPolicyInput,
        if_match: str,
    ) -> NetworkPolicyInfo:
        """Replace the sandbox's whole network policy.

        Fields left out are not kept. Omitting ``outbound_proxy`` removes
        the proxy. On macOS, enabling ``transparent_tcp`` ends open connections.
        Omitting it turns it off, even if you keep the proxy. Keep
        ``block_all=True`` in the replacement policy to keep direct connections
        blocked; omitting both opens direct access.
        ``if_match`` is the ``etag`` of the last read or update.

        Updates apply asynchronously. If the API returns
        ``NETWORK_POLICY_TRANSITION_IN_PROGRESS``, wait for the sandbox
        transition to finish. Call :meth:`get_network_policy` to reread the
        policy and its ETag, then send the complete replacement with that ETag.
        """
        _require_if_match(if_match)
        response = await self._require_api().put(
            f"/sandboxes/{quote(self.id, safe='')}/network-policy",
            json=serialize_network_policy_input(network_policy),
            headers={"If-Match": if_match},
        )
        return parse_network_policy_response(response)

    async def reset_network_policy(self, *, if_match: str) -> NetworkPolicyInfo:
        _require_if_match(if_match)
        response = await self._require_api().request(
            "PUT",
            f"/sandboxes/{quote(self.id, safe='')}/network-policy",
            content=b"null",
            headers={"If-Match": if_match, "Content-Type": "application/json"},
        )
        return parse_network_policy_response(response)

    async def get_secrets(self) -> SandboxSecretsInfo:
        """Read this sandbox's attached secret names and their apply state (``GET /sandboxes/{id}/secrets``).

        Returns names and revisions only, never values. ``etag`` is the ``If-Match`` value for
        :meth:`replace_secrets`; ``status`` is ``pending`` until the sandbox has applied
        ``desired_revision``.
        """
        response = await self._require_api().get(f"/sandboxes/{quote(self.id, safe='')}/secrets")
        return parse_sandbox_secrets_response(response)

    async def replace_secrets(
        self,
        *,
        secrets: Sequence[Union[str, SandboxSecretAttachment]],
        if_match: str,
    ) -> SandboxSecretsInfo:
        """Replace the full set of project secrets attached to this sandbox (``PUT /sandboxes/{id}/secrets``).

        ``secrets`` accepts project secret names or :class:`SandboxSecretAttachment`
        objects. An omitted, ``None`` or empty ``env`` preserves an existing attachment's alias.
        Send ``[]`` to detach all secrets. ``if_match`` is the ``etag`` of the last read;
        a stale one raises :class:`PreconditionFailedError`. The change
        applies asynchronously: poll :meth:`get_secrets` until ``status`` is ``applied``. Running
        processes keep their environment; processes started afterwards see the new names.
        """
        _require_if_match(if_match)
        response = await self._require_api().put(
            f"/sandboxes/{quote(self.id, safe='')}/secrets",
            json=serialize_sandbox_secrets_input(secrets),
            headers={"If-Match": if_match},
        )
        return parse_sandbox_secrets_response(response)

    async def capture_image(
        self, *, name: Optional[str] = None, idle_expiry_seconds: Optional[int] = None
    ) -> Image:
        """Capture this sandbox's filesystem as a new :class:`Image` (``POST /sandboxes/{id}/images``).

        The result boots new sandboxes (``daytona.create(image.id)``); a Linux
        sandbox keeps running. A macOS
        sandbox must be persistent and stopped; the capture answers
        ``DISK_NOT_READY`` while its disk is not ready yet (retry later).
        While a sandbox is still starting (Linux, Windows) or stopping (macOS), this submission
        retries ``SANDBOX_TRANSITION_IN_PROGRESS`` for up to 30 seconds;
        other conflicts are raised immediately.
        The credential needs ``write:sandboxes`` in addition to ``write:images``;
        without it the capture raises :class:`ForbiddenError` (403).

        ``name`` makes the image named and permanent (same name rules as
        ``images.build``; a name that already exists raises
        :class:`ImageNameTakenError`). ``idle_expiry_seconds`` is
        the idle-retention window of an ANONYMOUS capture: it is deleted once
        that long has passed without a sandbox being created from it (every
        create restarts the clock). Same rule as ``images.build``: omitted or
        ``-1`` ⇒ the server maximum (7 days by default); above it ⇒ 400.
        Promote the image to keep it. ``idle_expiry_seconds`` with ``name`` is
        a 400. Returns once the API accepts the capture; wait for readiness
        with ``images.get(image.id, wait="ready")``.
        """
        body: JsonObject = {}
        body.update(image_options_body(name=name, idle_expiry_seconds=idle_expiry_seconds))
        payload, _ = await send_with_transition_retry(
            self._require_api(),
            RequestSpec("POST", f"/sandboxes/{quote(self.id, safe='')}/images", json_body=body),
        )
        operation = expect_create_image_resp(payload)
        return expect_image(
            await self._require_api().send(
                RequestSpec("GET", f"/images/{path_segment(operation.id, 'image id')}")
            )
        )

    async def create_snapshot(self, name: str, /) -> Snapshot:
        """Capture this sandbox, memory and disk, as a new :class:`Snapshot`
        (``POST /sandboxes/{id}/snapshots``).

        Linux sandboxes only, and only while running: a macOS sandbox raises
        :class:`NotSupportedForClassError` (409). For a persistent macOS
        sandbox, pausing it keeps its memory instead, and :meth:`capture_image`
        captures its disk once it is stopped; a macOS sandbox that is not
        persistent has neither option. The API also
        refuses with :class:`ConflictError` (409) a sandbox that is not
        running, one whose saved state is unavailable, one with an attached
        volume, and a snapshot name that already exists.

        While the sandbox is still starting, this submission
        retries ``SANDBOX_TRANSITION_IN_PROGRESS`` for up to 30 seconds;
        other conflicts are raised immediately.

        The credential needs ``write:sandboxes`` in addition to
        ``write:snapshots``; without it the capture raises
        :class:`ForbiddenError` (403).
        """
        if not isinstance(name, str) or not name.strip():
            raise create_error("name must be a non-empty string", 400, "BAD_REQUEST", "SDK")
        payload, _ = await send_with_transition_retry(
            self._require_api(),
            RequestSpec("POST", f"/sandboxes/{quote(self.id, safe='')}/snapshots", json_body={"name": name}),
        )
        created = expect_create_snapshot_resp(payload)
        # The detail is checked against the contract before it is mapped, as images are.
        return parse_snapshot(
            expect_snapshot(
                await self._require_api().send(
                    RequestSpec("GET", f"/snapshots/{path_segment(created.id, 'snapshot id')}")
                )
            )
        )

    async def build_logs(self) -> str:
        """Return retained build output as one-shot text, not a live follower.

        The body includes a state line and the currently available build tail.
        A sandbox with no image build (for example a registry image) raises
        ``NotFoundError``. Retained-tail truncation is indicated in the text.
        Use :meth:`follow_build_logs` for live output and completeness metadata.
        """
        return await read_build_logs(
            self._require_api(), f"/sandboxes/{quote(self.id, safe='')}/build-logs-url"
        )

    async def follow_build_logs(
        self,
        *,
        on_logs: BuildLogsCallback,
        on_event: Optional[BuildLogEventCallback] = None,
        cursor: Optional[str] = None,
        timeout: Optional[float] = None,
    ) -> BuildLogFollowResult:
        """Observe this sandbox's build without changing its execution lifetime.

        ``on_logs`` receives decoded output; optional ``on_event`` receives each
        typed ``BuildLogEvent``. Either callback may return an awaitable, which
        is awaited before the next event. ``timeout`` (seconds) bounds this
        observation only; cancelling the awaiting task closes the stream, not
        the build. An HTTP error of the initial discovery request, including a
        404 for a sandbox with no image build, raises its typed error
        (``NotFoundError``, ...) unchanged; once the follower is running, a
        failure raises ``BuildLogInterruptedError`` with the last cursor. It
        does not fall back to another log source.
        """
        return await follow_build_logs(
            self._require_api(),
            f"/sandboxes/{quote(self.id, safe='')}/build-logs-url",
            on_logs=on_logs,
            on_event=on_event,
            cursor=cursor,
            timeout=timeout,
        )

    def _require_api(self) -> AsyncTransport:
        if self._api is None:
            raise create_error("sandbox handle has no API transport", 400, "BAD_REQUEST", "SDK")
        return self._api

    def _require_toolbox(self) -> AsyncTransport:
        if self._toolbox is None:
            raise create_error(
                "sandbox handle has no toolbox URL; fetch the sandbox with get(id) (or pass toolbox_url)",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        return self._toolbox

    async def _require_sandbox_class(self) -> SandboxClass:
        """The class every class-gated call checks.

        A class this SDK does not know is refused here rather than checked as
        ``linux``.
        """
        if self.sandbox_class is None:
            await self.refresh_data()
        sandbox_class = self.sandbox_class
        if sandbox_class == "linux" or sandbox_class == "macos" or sandbox_class == "windows":
            return sandbox_class
        raise create_error(
            f"unsupported sandbox class {self.raw_sandbox_class}", 400, "UNSUPPORTED_OPERATION", "SDK"
        )

    async def create_access_token(
        self,
        *,
        operations: Optional[Sequence[str]] = None,
        ports: Optional[Sequence[int]] = None,
        ttl_seconds: Optional[int] = None,
    ) -> SandboxAccessToken:
        """Mint a scoped, short-lived access token for THIS sandbox.

        The token authorizes sandbox services (toolbox, SSH, desktop,
        private previews) and the self-service sandbox routes, for exactly the
        granted ``operations`` and ``ports`` — hand it to a collaborator, a CI
        job, or a browser instead of a project API key.

        ``operations`` is the sandbox-operation vocabulary (``toolbox``,
        ``toolbox:exec``, ``toolbox:fs``, ``toolbox:git``, ``desktop``,
        ``ssh``, ``sandbox:stop``, ``sandbox:pause``, ``sandbox:delete``);
        omitted means the minter's full grantable set, and ``[]`` is a valid
        ports-only grant. ``toolbox:git`` without
        ``toolbox:exec`` covers the git operations except writing git config:
        ``git.set_config()`` with such a token raises :class:`ForbiddenError`
        (403); ``git.get_config()`` still works. ``ports`` names the private-preview
        ports the token may reach (omitted = all, ``[]`` = none); the sandbox
        daemon's ports 2280, 2281 and 22220 are never preview ports and are
        refused with :class:`~daytona.v2.errors.BadRequestError` before any
        request. ``ttl_seconds``
        overrides the deployment's default lifetime, capped server-side; an
        unknown operation or an over-cap TTL is a 400, never a silent
        narrowing. The token cannot be refreshed and cannot mint further
        credentials — mint a fresh one here instead.
        """
        body: JsonObject = {}
        if operations is not None:
            if (
                isinstance(operations, (str, bytes))
                or not isinstance(operations, Sequence)
                or not all(isinstance(operation, str) for operation in operations)
            ):
                raise create_error("operations must be a list of strings", 400, "BAD_REQUEST", "SDK")
            body["operations"] = list(operations)
        if ports is not None:
            if isinstance(ports, (str, bytes)) or not isinstance(ports, Sequence):
                raise create_error("ports must be a list of port numbers", 400, "BAD_REQUEST", "SDK")
            body["ports"] = [preview_port(port) for port in ports]
        if ttl_seconds is not None:
            if not isinstance(ttl_seconds, int) or isinstance(ttl_seconds, bool) or ttl_seconds <= 0:
                raise create_error("ttl_seconds must be a positive integer", 400, "BAD_REQUEST", "SDK")
            body["ttl_seconds"] = ttl_seconds
        return _sandbox_access_token_from_payload(await self._post_access_token(body))

    async def _post_access_token(self, body: JsonObject) -> TransportPayload:
        return await self._require_api().send(
            RequestSpec("POST", f"/sandboxes/{quote(self.id, safe='')}/access-token", json_body=body)
        )

    def _sandbox_token_fresh(self) -> bool:
        """Whether the held token can be sent as-is.

        A token with no known expiry is used as-is until a 401. A known expiry
        within the 60 s lead triggers a proactive re-mint.
        """
        if not self.access_token:
            return False
        expires = _rfc3339_epoch(self.access_token_expires_at)
        if expires is None:
            return True
        return expires - time.time() > SANDBOX_TOKEN_REFRESH_LEAD_SECONDS

    async def _sandbox_token_bearer(self) -> Optional[str]:
        if self._sandbox_token_fresh():
            return self.access_token
        if self._sandbox_token_refresh_held():
            return self.access_token
        try:
            return await self._refresh_sandbox_token(failed_token=None)
        except asyncio.CancelledError:
            # The shared mint outlives a cancelled caller and may fail with
            # nobody to see it: hold the next refresh back as after a failure
            # (a mint that succeeds clears the pause, and the pause only
            # applies while the held token is still valid).
            self._sandbox_token_refresh_after = _clock.monotonic() + SANDBOX_TOKEN_REFRESH_RETRY_SECONDS
            raise
        except Exception as exc:
            # A failed mint fails the request: the toolbox is only ever sent a
            # sandbox token, never the API credential.
            # A failed proactive refresh must not fail requests a still-valid
            # token would have served: inside the 60 s refresh lead but before
            # ``expires_at``, use the held token until expiry, and try the mint
            # again only after a pause (the API's retry hint when longer), so
            # every call in the meantime does not send a mint of its own.
            # Only a token that is actually gone surfaces the mint error.
            expires = _rfc3339_epoch(self.access_token_expires_at)
            if self.access_token and expires is not None and expires > time.time():
                hint = retry_after_seconds(exc) if isinstance(exc, DaytonaError) else 0.0
                self._sandbox_token_refresh_after = _clock.monotonic() + max(
                    SANDBOX_TOKEN_REFRESH_RETRY_SECONDS, hint
                )
                return self.access_token
            raise

    def _sandbox_token_refresh_held(self) -> bool:
        """Whether a failed proactive refresh is still pausing and the held
        token is still valid to use meanwhile."""
        after = self._sandbox_token_refresh_after
        if after is None or _clock.monotonic() >= after:
            return False
        expires = _rfc3339_epoch(self.access_token_expires_at)
        return bool(self.access_token) and expires is not None and expires > time.time()

    async def _sandbox_token_remint(self, failed_token: Optional[str]) -> Optional[str]:
        """One re-mint after a sandbox service 401; ``None`` surfaces the 401."""
        if not self._sandbox_token_mintable:
            return None
        try:
            return await self._refresh_sandbox_token(failed_token=failed_token)
        except Exception as exc:
            if getattr(exc, "status_code", None) == 403:
                # A FORBIDDEN mint is the actionable error — this credential
                # cannot mint for this sandbox — and surfacing the original
                # toolbox 401 instead would point at the wrong credential.
                raise
            # The sandbox service 401 is the actionable error; a failed re-mint
            # must not mask it.
            return None

    async def _refresh_sandbox_token(self, *, failed_token: Optional[str]) -> str:
        """Mint a full-grant token, single-flighted per handle.

        Concurrent callers coalesce on ONE shared mint task and share its
        result — or its exception: a failed mint must fail every joiner once,
        not serialize N sequential attempts behind a lock (the TS mirror's
        shared-promise semantics; a struggling API must not take
        N× mint load exactly when it is struggling). On the 401 path
        (``failed_token`` set) a stored token that already differs from the
        one that failed was minted by a concurrent caller and is returned
        as-is.
        """
        if failed_token is None:
            if self._sandbox_token_fresh():
                assert self.access_token is not None
                return self.access_token
        elif self.access_token and self.access_token != failed_token:
            return self.access_token
        # The lock only guards task creation; nobody holds it across the mint.
        async with self._sandbox_token_lock:
            if failed_token is None:
                if self._sandbox_token_fresh():
                    assert self.access_token is not None
                    return self.access_token
            elif self.access_token and self.access_token != failed_token:
                return self.access_token
            task = self._sandbox_token_mint
            # A finished task whose done-callback has not run yet is not
            # joinable — re-raising a settled attempt's stale exception is not
            # a fresh mint.
            if task is None or task.done():
                task = asyncio.create_task(self._mint_sandbox_token_now())
                task.add_done_callback(self._clear_sandbox_token_mint)
                self._sandbox_token_mint = task
        # A cancelled joiner must not cancel the shared mint under the other
        # joiners. `asyncio.wait` never propagates the waiter's cancellation
        # into `task` (unlike a bare await), and unlike `asyncio.shield` it
        # attaches no exception logger of its own — on 3.14+ shield's inner
        # handler would log the mint's traceback at ERROR when every joiner
        # was cancelled, even though _clear_sandbox_token_mint consumes the
        # exception.
        await asyncio.wait({task})
        return task.result()

    def _clear_sandbox_token_mint(self, done: asyncio.Task[str]) -> None:
        # Consume the exception first: with every joiner cancelled,
        # an abandoned failed mint would otherwise emit "Task exception was
        # never retrieved" at GC.
        if not done.cancelled():
            done.exception()
        if self._sandbox_token_mint is done:
            self._sandbox_token_mint = None

    async def _mint_sandbox_token_now(self) -> str:
        # A malformed expiry reads as absent here (see `_access_token_parts`).
        access_token, _, expires_at, _, _ = _access_token_parts(
            await self._post_access_token({}), expiry_required=False
        )
        self._access_token = access_token
        self._access_token_expires_at = expires_at
        self._sandbox_token_refresh_after = None
        return access_token

    async def _mint_preview_token(self, port: int) -> Optional[SandboxAccessToken]:
        """A ports-scoped token for one private preview port, or ``None``.

        ``None`` (caller-supplied token, no key, or a deployment without the
        mint routes) tells the ports namespace to fall back to the
        route-returned preview token.
        """
        if not self._sandbox_token_mintable or self._sandbox_token_mint_unsupported:
            return None
        try:
            minted = await self.create_access_token(operations=[], ports=[port])
        except Exception as exc:
            if _mint_route_unavailable(exc):
                self._sandbox_token_mint_unsupported = _mint_route_unsupported(exc)
                return None
            raise
        return minted

    async def _sign_file_url(self, method: str, path: str, expires: int) -> TransportPayload:
        # Pre-signed file URLs are minted by the API (``POST …/files/sign``).
        # ``method`` is ``GET`` for a download link and ``POST`` for
        # an upload link; ``expires`` is absolute unix seconds, bounded by the
        # caller (``SIGNED_FILE_MAX_TTL_SECONDS``) before this runs. The raw
        # decoded body travels to the filesystem payload parser unshaped: a
        # JSON ``null`` or non-object answer is its invalid-payload error
        # (parity with the TS SDK), not the transport's object guard.
        self._require_proxy_toolbox_for_presigned_urls()
        return await self._require_api().send(
            RequestSpec(
                "POST",
                f"/sandboxes/{quote(self.id, safe='')}/files/sign",
                json_body=SignSandboxFileUrlRequest(
                    method=method,
                    path=path,
                    expires_at=datetime.fromtimestamp(expires, tz=timezone.utc),
                ).model_dump(mode="json"),
            )
        )

    async def rotate_signing_key(self) -> None:
        """Rotate the sandbox's signing key, invalidating existing pre-signed URLs.

        Every pre-signed URL minted so far stops working within ~30 s; new URLs
        from ``presigned_download_url`` / ``presigned_upload_url`` use the new
        key. The key itself is never returned.

        Like minting, this requires the API-provided toolbox URL or a
        sandbox-scoped URL template, rather than an arbitrary custom endpoint.
        """
        self._require_proxy_toolbox_for_presigned_urls()
        await self._require_api().send(
            RequestSpec("POST", f"/sandboxes/{quote(self.id, safe='')}/signing-key/rotate")
        )

    def _require_proxy_toolbox_for_presigned_urls(self) -> None:
        if self._uses_direct_toolbox_for_presigned_urls():
            raise create_error(
                _CUSTOM_TOOLBOX_PRESIGNED_FILE_URLS_MESSAGE,
                400,
                "UNSUPPORTED_OPERATION",
                "SDK",
            )

    def _uses_direct_toolbox_for_presigned_urls(self) -> bool:
        # Trust the URL from the API or serialized handle. A per-sandbox
        # override must explicitly identify the sandbox; hostnames alone
        # cannot establish whether an arbitrary endpoint accepts signed URLs.
        if self._direct_toolbox_url is None:
            return False
        return not _looks_like_scoped_proxy_toolbox_url(self._direct_toolbox_url, self.id)


async def _wait_without_raising_for_its_end(
    sandbox: AsyncSandbox, states: Sequence[SandboxWaitState], timeout: float
) -> None:
    """Wait for ``states``; however the wait ends, the handle is kept.

    The fork contract: once the fork request succeeded,
    the sandbox exists, so a spent budget, a terminal state or a failed read
    during the wait (any :class:`DaytonaError`) is not an error. How the wait
    ended is the caller's to read from ``sandbox.state``. Cancellation still
    propagates.
    """
    with contextlib.suppress(DaytonaError):
        # A macOS sandbox that comes up started is read once more for the boot
        # mode and the reservation, as after a start.
        await sandbox._wait_for_state(states, timeout=timeout, read_after_target=sandbox._is_macos)


def _json_number(number: float) -> Union[int, float]:
    return int(number) if float(number).is_integer() else number


def _artifact_json(artifact_id: str, name: Optional[str]) -> ArtifactRefJSON:
    return {"id": artifact_id} if name is None else {"id": artifact_id, "name": name}


def sandbox_info_from_id(sandbox_id: str) -> _SandboxInfo:
    return _SandboxInfo(id=sandbox_id)


#: The handle fields a batched read's item replaces, by the wire keys that
#: carry them (state, wire status and error are always taken).
_BATCH_ITEM_FIELDS: Final[Mapping[str, Tuple[str, ...]]] = {
    "name": ("name",),
    "image": ("image",),
    "snapshot": ("snapshot",),
    "image_build_id": ("image_build_id",),
    "region": ("region_id",),
    "labels": ("labels",),
    "cpu": ("cpu",),
    "cpu_max": ("cores_max",),
    "memory": ("memory_mib",),
    "memory_max": ("memory_max_mib",),
    "disk": ("disk_mib",),
    "disk_max": ("disk_max_mib",),
    "sandbox_class": ("class", "var_class"),
    "raw_sandbox_class": ("class", "var_class"),
    "mac_boot_mode": ("mac_boot_mode",),
    "persistent": ("persistent",),
    "kvm": ("kvm",),
    # Batch-wait items omit it (the contract): a carried one replaces the
    # handle's, an omitted one keeps it.
    "desktop": ("desktop",),
    "spot": ("spot",),
    "spot_evicted_at": ("spot_evicted_at",),
    "gpu_count": ("gpu_count",),
    "gpu_type": ("gpu_type",),
    "lifecycle_policy": ("lifecycle_policy",),
    "forked_from": ("forked_from",),
    "reservation_id": ("reservation_id",),
    "ca_certificate_fingerprints": ("ca_certificate_fingerprints",),
    "user": ("user",),
    "ssh_gateway_host": ("ssh_gateway_host",),
    "ssh_gateway_port": ("ssh_gateway_port",),
    "start_pending": ("start_pending",),
    "version": ("version",),
}

#: The handle fields a batched read's item replaces whenever it carries their
#: key, a null included: a null says there is none, as a full read's does.
_BATCH_ITEM_KEYED_FIELDS: Final[Mapping[str, str]] = {
    "raw_last_error": "last_error",
    "start_timeout_at": "start_timeout_at",
}


def _fingerprints(value: JsonValue) -> tuple[str, ...]:
    # The detail is validated against the contract first; omitted means none.
    if not isinstance(value, list):
        return ()
    return tuple(item for item in value if isinstance(item, str))


def _sandbox_info_from_wire(data: Mapping[str, JsonValue]) -> _SandboxInfo:
    """Handle metadata from a sandbox API object (detail, list or search item)."""
    sandbox_id = str(data.get("id"))
    raw_status = _wire_text(data.get("status")) or _wire_text(data.get("state")) or None
    raw_class = _wire_text(data.get("class")) or _wire_text(data.get("var_class"))
    region = _wire_text(data.get("region_id")) or None
    lifecycle = data.get("lifecycle_policy")
    persistent = data.get("persistent")
    kvm = data.get("kvm")
    spot = data.get("spot")
    gpu_count = data.get("gpu_count")
    ssh_host = _wire_text(data.get("ssh_gateway_host"))
    ssh_port = data.get("ssh_gateway_port")
    start_pending = data.get("start_pending")
    version = data.get("version")
    state = sandbox_state(raw_status)
    if not isinstance(start_pending, bool):
        start_pending = None
    elif state == "started":
        # A running sandbox has no pending start, whatever the object says.
        start_pending = False
    # No start waits (it ended, or the sandbox runs): a deadline sent with it is none.
    start_timeout_at = (
        None if start_pending is False or state == "started" else parse_timestamp(data.get("start_timeout_at"))
    )
    return _SandboxInfo(
        id=sandbox_id,
        name=_wire_text(data.get("name")),
        state=state,
        raw_state=raw_status,
        image=_image_ref(data.get("image")),
        snapshot=_snapshot_ref(data.get("snapshot")),
        image_build_id=_wire_text(data.get("image_build_id")),
        region=region,
        labels=_sandbox_labels(data.get("labels")),
        cpu=_optional_number(data.get("cpu")),
        cpu_max=_optional_number(data.get("cores_max")),
        memory=mib_to_gib(data.get("memory_mib")),
        memory_max=mib_to_gib(data.get("memory_max_mib")),
        disk=mib_to_gib(data.get("disk_mib")),
        disk_max=mib_to_gib(data.get("disk_max_mib")),
        # Every API sandbox object carries `class` (validated at the boundary);
        # partial internal data leaves it unknown until it is read.
        sandbox_class=_reported_class(raw_class) if raw_class is not None else None,
        raw_sandbox_class=raw_class,
        mac_boot_mode=_wire_text(data.get("mac_boot_mode")),
        persistent=persistent if isinstance(persistent, bool) else None,
        kvm=kvm if isinstance(kvm, bool) else None,
        desktop=desktop_settings_from_wire(data.get("desktop")),
        spot=spot if isinstance(spot, bool) else None,
        spot_evicted_at=parse_timestamp(data.get("spot_evicted_at")),
        gpu_count=gpu_count if isinstance(gpu_count, int) and not isinstance(gpu_count, bool) else None,
        # An empty type names no type: absent, as an omitted one.
        gpu_type=_wire_text(data.get("gpu_type")) or None,
        lifecycle_policy=parse_lifecycle(lifecycle) if isinstance(lifecycle, dict) else None,
        forked_from=_wire_text(data.get("forked_from")),
        reservation_id=_wire_text(data.get("reservation_id")),
        ca_certificate_fingerprints=_fingerprints(data.get("ca_certificate_fingerprints")),
        user=_wire_text(data.get("user")),
        error=_wire_text(data.get("error")),
        start_pending=start_pending,
        raw_last_error=_wire_text(data.get("last_error")) or None,
        start_timeout_at=start_timeout_at,
        version=version if isinstance(version, int) and not isinstance(version, bool) else None,
        # A blank host is no host, as an absent one; port 0 is no port, as the
        # CLI reads it.
        ssh_gateway_host=ssh_host if ssh_host is not None and ssh_host.strip() else None,
        ssh_gateway_port=ssh_port
        if isinstance(ssh_port, int) and not isinstance(ssh_port, bool) and ssh_port > 0
        else None,
        wire_timestamps={
            **{key: value for key, wire in _HANDLE_TIMESTAMPS if isinstance(value := data.get(wire), str)},
            **(_lifecycle_wire_timestamps(lifecycle) if isinstance(lifecycle, dict) else {}),
        },
    )


def _model_wire(model: SandboxDto | SandboxListItem) -> Dict[str, JsonValue]:
    """A generated sandbox model as wire data: its ``to_dict()``, whose
    timestamps are ``datetime`` values, with the handle's own timestamps
    rendered back to RFC 3339 strings as a response body carries them."""
    data: Dict[str, object] = model.to_dict()
    for _, wire in _HANDLE_TIMESTAMPS:
        value = data.get(wire)
        if isinstance(value, datetime):
            data[wire] = rfc3339(value)
    return data


# The handle's own timestamps (outside the lifecycle policy), as
# (SandboxHandleJSON key, wire field).
_HANDLE_TIMESTAMPS = (
    ("createdAt", "created_at"),
    ("updatedAt", "updated_at"),
    ("startedAt", "started_at"),
    ("stoppedAt", "stopped_at"),
    ("spotEvictedAt", "spot_evicted_at"),
)

_LIFECYCLE_TIMESTAMPS = (
    ("timeoutAt", "timeout_at"),
    ("idleTimeoutAt", "idle_timeout_at"),
    ("lastActivityAt", "last_activity_at"),
)
_LIFECYCLE_TIMESTAMP_KEYS = frozenset(key for key, _ in _LIFECYCLE_TIMESTAMPS)


def _without_lifecycle_timestamps(wire_timestamps: Mapping[str, str]) -> Dict[str, str]:
    """The wire timestamps of the handle itself, without the lifecycle policy's."""
    return {key: value for key, value in wire_timestamps.items() if key not in _LIFECYCLE_TIMESTAMP_KEYS}


def _lifecycle_wire_timestamps(data: Mapping[str, JsonValue]) -> Dict[str, str]:
    """The lifecycle policy's timestamp strings as the server sent them."""
    nested = data.get("lifecycle_policy")
    policy = nested if isinstance(nested, dict) else data
    return {key: value for key, wire in _LIFECYCLE_TIMESTAMPS if isinstance(value := policy.get(wire), str)}


def _wire_text(value: object) -> Optional[str]:
    if isinstance(value, Enum):
        return enum_str(value)
    return value if isinstance(value, str) else None


def _image_ref(value: object) -> Optional[ImageRef]:
    ref = artifact_ref_from_wire(value)
    return ImageRef(id=ref.id, name=ref.name) if ref is not None else None


def _snapshot_ref(value: object) -> Optional[SnapshotRef]:
    ref = artifact_ref_from_wire(value)
    return SnapshotRef(id=ref.id, name=ref.name) if ref is not None else None


def _reported_class(raw: str) -> Literal["linux", "macos", "windows", "gpu", "unknown"]:
    if raw == "linux" or raw == "macos" or raw == "windows" or raw == "gpu":
        return raw
    return "unknown"


def _parse_activity_clock(value: Optional[datetime]) -> Optional[datetime]:
    # Aware UTC: comparing a naive and an aware datetime raises TypeError, which
    # would turn an already-applied reset into an SDK error.
    if value is None:
        return None
    return value if value.tzinfo is not None else value.replace(tzinfo=timezone.utc)


def _sandbox_toolbox_base(sandbox_data: Mapping[str, JsonValue]) -> Optional[str]:
    value = sandbox_data.get("toolbox_proxy_url") or sandbox_data.get("toolboxProxyUrl")
    return str(value).rstrip("/") if isinstance(value, str) and value else None


def _optional_number(value: object) -> Optional[float]:
    # The model check at the boundary refuses a non-finite number; this
    # conversion never raises OverflowError either way.
    return float(value) if finite_number(value) else None


def _sandbox_labels(value: object) -> Dict[str, str]:
    """A sandbox object's labels: absent or null is none; anything but a map of
    strings is a malformed response naming the label, as in TypeScript."""
    if value is None:
        return {}
    if not isinstance(value, dict):
        raise create_error("sandbox response has a labels that is not an object", 400, "BAD_REQUEST", "SDK")
    for key, label in value.items():
        if not isinstance(label, str):
            raise create_error(
                f"sandbox response has a labels.{key} that is not a string", 400, "BAD_REQUEST", "SDK"
            )
    return dict(value)


def _response_labels(value: object) -> Dict[str, str]:
    def malformed(detail: str) -> DaytonaError:
        return create_error(f"sandbox labels response {detail}", 400, "BAD_REQUEST", "SDK")

    if value is None:
        raise malformed("is missing its labels")
    if not isinstance(value, dict):
        raise malformed("has a labels that is not an object")
    for key, label in value.items():
        if not isinstance(label, str):
            raise malformed(f"has a labels.{key} that is not a string")
    return dict(value)


def _validated_labels(labels: object) -> Dict[str, str]:
    if not isinstance(labels, MappingABC):
        raise create_error(
            "labels must be a mapping of string keys to string values", 400, "BAD_REQUEST", "SDK"
        )
    validated: Dict[str, str] = {}
    for key, value in labels.items():
        if not isinstance(key, str) or not isinstance(value, str):
            raise create_error(
                "labels must be a mapping of string keys to string values", 400, "BAD_REQUEST", "SDK"
            )
        validated[key] = value
    check_labels(validated)
    return validated


def _validated_env_map(env: Optional[Mapping[str, str]]) -> Dict[str, str]:
    if env is None:
        return {}
    if not isinstance(env, MappingABC):
        raise create_error("env must be a mapping of string keys to string values", 400, "BAD_REQUEST", "SDK")
    return {check_env_key(key): check_env_value(value) for key, value in env.items()}


def _validated_env_unset(unset: Sequence[str]) -> list[str]:
    if isinstance(unset, (str, bytes)) or not isinstance(unset, SequenceABC):
        raise create_error("env unset must be a non-string sequence of strings", 400, "BAD_REQUEST", "SDK")
    return [check_env_key(key) for key in unset]


def _sandbox_lifecycle_handle_json(value: SandboxLifecycle, wire: Mapping[str, str]) -> SandboxLifecycleJSON:
    payload: SandboxLifecycleJSON = {"wakeOnRequest": value.wake_on_request}
    if value.timeout_seconds is not None:
        payload["timeoutSeconds"] = value.timeout_seconds
    if value.on_timeout is not None:
        payload["onTimeout"] = value.on_timeout
    if value.timeout_at is not None:
        payload["timeoutAt"] = wire.get("timeoutAt") or rfc3339(value.timeout_at)
    if value.idle_expiry_seconds is not None:
        payload["idleExpirySeconds"] = value.idle_expiry_seconds
    if value.on_idle_timeout is not None:
        payload["onIdleTimeout"] = value.on_idle_timeout
    if value.idle_timeout_at is not None:
        payload["idleTimeoutAt"] = wire.get("idleTimeoutAt") or rfc3339(value.idle_timeout_at)
    if value.last_activity_at is not None:
        payload["lastActivityAt"] = wire.get("lastActivityAt") or rfc3339(value.last_activity_at)
    if value.last_activity_source is not None:
        payload["lastActivitySource"] = value.last_activity_source
    return payload


# Both placeholder spellings are documented (README.md) and must work in
# either SDK: a template is often copied between a Python and a TypeScript
# integration verbatim.
_SANDBOX_ID_PLACEHOLDERS = ("{sandbox_id}", "{sandboxId}")


def _has_sandbox_id_placeholder(url: str) -> bool:
    return any(placeholder in url for placeholder in _SANDBOX_ID_PLACEHOLDERS)


def _assert_placeholder_in_path(url: str) -> None:
    # URL templates support sandbox IDs only in the path, not the hostname,
    # scheme, query or fragment.
    parsed = urlsplit(url)
    # Everything that is not the path: scheme, authority, query, fragment.
    if any(
        _has_sandbox_id_placeholder(part)
        for part in (parsed.scheme, parsed.netloc, parsed.query, parsed.fragment)
    ):
        raise create_error(
            "the {sandbox_id} placeholder in a toolbox URL is only supported in the path "
            "(e.g. https://toolbox.example/sandboxes/{sandbox_id}), not in the scheme, host, query or fragment",
            400,
            "BAD_REQUEST",
            "SDK",
        )


_HTTP_URL_AUTHORITY: Final = re.compile(r"https?://([^/?#]*)", re.IGNORECASE)
# The host (and optional port) of a toolbox URL override, one rule in every
# SDK: an IPv6 literal of hex digits, ':' and '.', or a name of ASCII letters,
# digits, '-._~!$&'()*+,;=' and characters from U+00A0 up.
_OVERRIDE_HOST: Final = re.compile(
    r"(?:\[[0-9A-Fa-f:.]+\]|(?:[A-Za-z0-9\-._~!$&'()*+,;=]|[^\x00-\x9f])+)(?::[0-9]*)?"
)


def _space_or_control(char: str) -> bool:
    """Whitespace (``str.isspace()``), a C0 or C1 control character, DEL,
    U+FEFF or a surrogate code point (Go refuses its UTF-8 form as invalid):
    the set every SDK refuses in a toolbox URL override."""
    code = ord(char)
    return (
        char.isspace() or code <= 0x1F or 0x7F <= code <= 0x9F or code == 0xFEFF or 0xD800 <= code <= 0xDFFF
    )


def _plain_authority(url: str) -> bool:
    """Whether the raw authority (between ``://`` and the first ``/``, ``?``
    or ``#``) of an http(s) URL is one every SDK reads the same way: no
    ``\\`` anywhere in it (one URL parser reads it as ``/``), and a host (see
    ``_OVERRIDE_HOST``) with no ``%`` (an encoded host or an IPv6 zone id) and
    no character such as ``|`` or ``<`` that another SDK's URL parser
    refuses."""
    match = _HTTP_URL_AUTHORITY.match(url)
    if match is None:
        return False
    authority = match.group(1)
    return (
        "\\" not in authority and _OVERRIDE_HOST.fullmatch(authority[authority.rfind("@") + 1 :]) is not None
    )


def _check_toolbox_override_url(url: str, name: str) -> None:
    """Refuse a caller's toolbox URL override that is not an absolute http(s)
    URL with a host and no query or fragment, before any request: the Go SDK's
    rule, plus a valid port, a host of the characters every SDK reads the
    same way, and no whitespace or control characters. A ``{sandbox_id}``
    placeholder is allowed in the path only."""
    masked = url
    for placeholder in _SANDBOX_ID_PLACEHOLDERS:
        masked = masked.replace(placeholder, "sandbox")
    parsed: Optional[SplitResult]
    try:
        if _has_sandbox_id_placeholder(url):
            _assert_placeholder_in_path(url)
        parsed = urlsplit(masked)
        _ = parsed.port  # a malformed port raises ValueError
    except ValueError:  # an unparsable authority, such as a malformed IPv6 host
        parsed = None
    valid = (
        parsed is not None
        and bool(parsed.hostname)
        and _plain_authority(masked)
        and not any(_space_or_control(char) for char in masked)
        and "?" not in masked
        and "#" not in masked
    )
    if not valid:
        raise create_error(
            f"{name} must be an http(s) URL with a host and no query or fragment", 400, "BAD_REQUEST", "SDK"
        )


def _expand_sandbox_id_placeholder(url: str, sandbox_id: str) -> str:
    _assert_placeholder_in_path(url)
    # Percent-encode like TypeScript's strictUriEncode (parity): the id is one
    # path segment, so '/' and ' ' in it must not split or corrupt the path.
    encoded = quote(sandbox_id, safe="")
    for placeholder in _SANDBOX_ID_PLACEHOLDERS:
        url = url.replace(placeholder, encoded)
    return url


_REFUSED_TOOLBOX_URL: Final = (
    "the toolbox URL the API returned for this sandbox is not a usable https URL; plain http is "
    "accepted only for a loopback host or when the client's API URL uses http"
)


def _check_api_toolbox_url(transport: AsyncTransport, api_url: Optional[str]) -> None:
    """A toolbox transport on a URL the API returned refuses every request
    (and the pre-signed file and MCP URLs built on it) unless the URL is
    ``https``, or plain ``http`` to a loopback host or under an ``http`` API
    URL. The handle itself is still built: its metadata stays readable. The
    error names neither the URL nor a credential."""
    if transport.base_url is not None and not api_supplied_url_allowed(transport.base_url, api_url):
        transport.refuse_base_url(_REFUSED_TOOLBOX_URL)


def _scoped_toolbox_url(sandbox_id: str, *, direct: Optional[str], base: Optional[str]) -> Optional[str]:
    if direct:
        trimmed = direct.rstrip("/")
        if _has_sandbox_id_placeholder(trimmed):
            return _expand_sandbox_id_placeholder(trimmed, sandbox_id)
        return trimmed
    if not base:
        return None
    trimmed = base.rstrip("/")
    if _has_sandbox_id_placeholder(trimmed):
        return _expand_sandbox_id_placeholder(trimmed, sandbox_id)
    # One percent-encoded path segment, as the placeholder form and every
    # sandbox route carry the id.
    return f"{trimmed}/{path_segment(sandbox_id, 'sandbox id')}"


def _looks_like_scoped_proxy_toolbox_url(toolbox_url: str, sandbox_id: str) -> bool:
    trimmed = toolbox_url.rstrip("/")
    if _has_sandbox_id_placeholder(trimmed):
        return True
    path = urlsplit(trimmed).path.rstrip("/")
    encoded_id = quote(sandbox_id, safe="")
    return path.endswith((f"/sandboxes/{sandbox_id}", f"/sandboxes/{encoded_id}"))


def _validate_timeout(timeout: float) -> float:
    """The checked wait budget: ``0.0`` (no deadline) for ``0`` or a value
    above the timer maximum, an integer too large for a float included."""
    return wait_budget_seconds(timeout)


_WAIT_STATES: Final[Mapping[str, SandboxWaitState]] = {state: state for state in get_args(SandboxWaitState)}


def _fork_wait_targets(
    source_state: SandboxState, sandbox_class: Optional[str], memory: Optional[bool]
) -> list[SandboxWaitState]:
    """The states a fork's wait ends on, from its source's last read state.

    The API forks a source that is ``started``, ``paused`` or ``stopped``, and
    one still moving toward them from the state it moves to, so a read taken
    during that move (or one that lags it) names the state the fork follows.
    A fork of a running source lands resting and is then started; a memory fork
    of a paused Linux or Windows source rests ``paused``; every other fork
    rests ``stopped``. A source state that names none of them waits for the first
    resting state the fork reaches.
    """
    paused_rest: list[SandboxWaitState] = (
        ["paused"] if sandbox_class in ("linux", "windows") and memory is not False else ["stopped"]
    )
    match source_state:
        case "started" | "queued" | "creating" | "starting":
            return ["started"]
        case "paused" | "pausing":
            return paused_rest
        case "stopped" | "stopping":
            return ["stopped"]
        case "destroying" | "destroyed" | "error" | "unknown":
            return ["started", "paused", "stopped"]
        case unreachable:
            assert_never(unreachable)


def _wait_states(until: object) -> list[SandboxWaitState]:
    """``until`` as a checked list: every member a wait state, at least one (as in TypeScript)."""
    if isinstance(until, str):
        members: list[object] = [until]
    elif isinstance(until, (list, tuple)):
        members = list(until)
    else:
        raise create_error("until must be a sandbox wait state or a list of them", 400, "BAD_REQUEST", "SDK")
    if not members:
        raise create_error("wait requires at least one target state", 400, "BAD_REQUEST", "SDK")
    states: list[SandboxWaitState] = []
    for member in members:
        if not isinstance(member, str) or member not in _WAIT_STATES:
            raise create_error(f"invalid sandbox wait state: {member}", 400, "BAD_REQUEST", "SDK")
        states.append(_WAIT_STATES[member])
    return states


def _validate_wait_seconds(wait_seconds: float) -> Optional[float]:
    """The checked fork budget: ``0.0`` returns once the fork is accepted, and
    ``None`` (a value above the timer maximum, about 24.8 days) waits with no
    deadline, as every wait budget in both SDKs does."""
    if wait_seconds == 0 and not isinstance(wait_seconds, bool):
        return 0.0
    budget = wait_budget_seconds(wait_seconds, name="wait_seconds")
    return None if budget == 0 else budget


def _wait_deadline(timeout: Optional[float]) -> Optional[float]:
    if timeout is None:
        return None
    budget = _validate_timeout(timeout)
    return None if budget == 0 else _clock.monotonic() + budget


def _client_closing(api: object) -> bool:
    """Whether the client ``api`` belongs to has started closing."""
    return getattr(api, "closing", False) is True


def _collect_outcome(task: asyncio.Future[object]) -> None:
    """Read a finished task's outcome, so asyncio never reports its error as
    never retrieved."""
    if not task.cancelled():
        task.exception()


async def _until_client_closes(api: object, wait: Awaitable[WaitOutcome]) -> WaitOutcome:
    """Run a hub wait until it ends or the owning client starts closing; a
    close ends it at once with :class:`ClientClosedError` (the transport's
    ``until_closed``)."""
    closing = getattr(api, "until_closed", None)
    if not callable(closing):
        return await wait
    waiting = asyncio.ensure_future(wait)
    watcher = asyncio.ensure_future(closing())
    try:
        await asyncio.wait({waiting, watcher}, return_when=asyncio.FIRST_COMPLETED)
    finally:
        # Each task's outcome is collected, also when the caller's
        # cancellation ends this wait, so asyncio never reports one as never
        # retrieved; a task still running is collected when it ends, with no
        # extra await here.
        for task in (waiting, watcher):
            if task.done():
                _collect_outcome(task)
            else:
                task.cancel()
                task.add_done_callback(_collect_outcome)
    # A close that began wins, even over a wait that ended at the same time:
    # the transport's closing state is set when the close begins, before the
    # watcher (``until_closed`` raises ClientClosedError) has run.
    closed = _client_closing(api) or (watcher.done() and not watcher.cancelled())
    if not closed and waiting.done() and not waiting.cancelled():
        return waiting.result()
    if watcher.done() and not watcher.cancelled():
        # Retrieved, so asyncio never reports it as unretrieved.
        watcher.exception()
    if waiting.done():
        if not waiting.cancelled():
            waiting.exception()
    else:
        with contextlib.suppress(asyncio.CancelledError, ClientClosedError):
            await waiting
    raise ClientClosedError()


def _wait_query_state(state: SandboxWaitState) -> str:
    match state:
        case "queued":
            return "queued"
        case "starting":
            return "booting"
        case "started":
            return "running"
        case "pausing" | "paused" | "stopping" | "stopped":
            return state
        case "destroying":
            return "deleting"
        case "destroyed":
            return "deleted"
        case unreachable:
            raise AssertionError(f"unexpected wait state: {unreachable}")


def _terminal_error_with_reason(
    sandbox_id: str,
    error: SandboxTerminalStateError,
    seen: Optional[tuple[Optional[SandboxState], str, Optional[str]]],
) -> SandboxTerminalStateError:
    """The terminal error a hub report raises when no read confirms it.

    ``seen`` is the state, wire status and reason of the full read the
    reported state came from (``None`` when it came from a socket frame).
    When that read shows the reported state and wire status, name the
    server's explanation for it (why a deletion did not finish, say).
    `failed` and `lost` share the public `error`; matching the wire status
    too keeps one's explanation from labelling the other.
    """
    if seen is None or error.reason is not None:
        return error
    state, raw_state, reason = seen
    if not reason or state != error.state or (error.raw_state is not None and raw_state != error.raw_state):
        return error
    return _rebuilt(error, sandbox_id, raw_state=error.raw_state or raw_state or None, reason=reason)


def _rebuilt(
    error: SandboxTerminalStateError,
    sandbox_id: str,
    *,
    raw_state: Optional[str],
    reason: Optional[str],
    operation: Optional[str] = None,
    timeout_at: Optional[datetime] = None,
) -> SandboxTerminalStateError:
    """``error`` built anew with these fields, keeping its class."""
    if isinstance(error, QueueTimeoutError):
        return QueueTimeoutError(
            sandbox_id,
            error.state,
            raw_state=raw_state,
            reason=reason,
            operation=operation or error.operation,
            timeout_at=timeout_at or error.timeout_at,
        )
    return SandboxTerminalStateError(
        sandbox_id, error.state, raw_state=raw_state, reason=reason, operation=operation or error.operation
    )


def _with_operation(
    sandbox_id: str, error: SandboxTerminalStateError, operation: str
) -> SandboxTerminalStateError:
    """``error`` naming the lifecycle call whose wait it ended (built anew:
    the events hub can hand one error to several waits)."""
    if error.operation is not None:
        return error
    return _rebuilt(error, sandbox_id, raw_state=error.raw_state, reason=error.reason, operation=operation)


def _sandbox_terminal_state_error(
    sandbox_id: str, state: SandboxState, *, raw_state: Optional[str] = None, reason: Optional[str] = None
) -> Exception:
    return SandboxTerminalStateError(sandbox_id, state, raw_state=raw_state, reason=reason)


def _sandbox_access_token_from_payload(raw: object) -> SandboxAccessToken:
    access_token, token_type, expires_at, operations, ports = _access_token_parts(raw, expiry_required=True)
    if expires_at is None:  # expiry_required refuses it first; kept for the type
        raise create_error(
            "sandbox access token response is missing its expires_at", 400, "BAD_REQUEST", "SDK"
        )
    return SandboxAccessToken(
        access_token=access_token,
        token_type=token_type,
        expires_at=expires_at,
        operations=operations,
        ports=ports,
    )


def _access_token_parts(
    raw: object, *, expiry_required: bool
) -> Tuple[str, str, Optional[datetime], Tuple[str, ...], Optional[Tuple[int, ...]]]:
    """The contract's access token, every field checked; a violation names the
    field (TypeScript's ``checkResponse`` messages for the same body).

    ``expires_at`` is an RFC 3339 timestamp (``rfc3339_timestamp``). The
    handle's own mint passes ``expiry_required=False``: there a malformed
    expiry reads as absent, as a create response's token expiry does, and the
    token is used until a 401 re-mints it, so a working call is not failed
    over metadata it only uses for a proactive refresh.
    """

    def malformed(detail: str) -> DaytonaError:
        return create_error(f"sandbox access token response {detail}", 400, "BAD_REQUEST", "SDK")

    if not isinstance(raw, dict):
        raise malformed("is not a JSON object")
    payload: JsonObject = raw

    def required_str(field: str) -> str:
        value = payload.get(field)
        if value is None:
            raise malformed(f"is missing its {field}")
        if not isinstance(value, str):
            raise malformed(f"has a {field} that is not a string")
        return value

    access_token = required_str("access_token")
    if not access_token:
        raise malformed("has an empty access_token")
    token_type = required_str("token_type")
    # An expiry that does not parse would read as never expiring and skip the proactive refresh.
    raw_expires_at = required_str("expires_at")
    expires_at: Optional[datetime] = None
    if rfc3339_timestamp(raw_expires_at):
        expires_at = parse_timestamp(raw_expires_at)
    elif expiry_required:
        raise malformed("has an expires_at that is not an RFC 3339 timestamp")
    raw_operations = payload.get("operations")
    if raw_operations is None:
        raise malformed("is missing its operations")
    if not isinstance(raw_operations, list):
        raise malformed("has a operations that is not an array")
    for index, operation in enumerate(raw_operations):
        if not isinstance(operation, str):
            raise malformed(f"has a operations[{index}] that is not a string")
    raw_ports = payload.get("ports")
    if raw_ports is not None and not isinstance(raw_ports, list):
        raise malformed("has a ports that is not an array")
    for index, port in enumerate(raw_ports or ()):
        if not isinstance(port, int) or not finite_number(port):
            raise malformed(f"has a ports[{index}] that is not an integer")
    return (
        access_token,
        token_type,
        expires_at,
        tuple(raw_operations),
        tuple(raw_ports) if raw_ports is not None else None,
    )


def _rfc3339_epoch(value: Optional[datetime]) -> Optional[float]:
    return value.timestamp() if value is not None else None


def _wait_timed_out() -> DaytonaError:
    return create_error(
        "sandbox failed to reach the requested state before timeout", 408, "REQUEST_TIMEOUT", "SDK"
    )


@dataclasses.dataclass(frozen=True)
class _WakeAccepted:
    """What a start, resume or restart's acceptance says about the wait after
    it: the sandbox's version at acceptance (``None`` from a server that does
    not report it) and the start's queue deadline."""

    version: Optional[int] = None
    start_timeout_at: Optional[datetime] = None
    start_pending: Optional[bool] = None
    # Where its request went out in the handle's send order (``_submitted``).
    submitted: int = 0


def _accepted_status(payload: TransportPayload) -> Optional[str]:
    """The ``status`` an accepted lifecycle request answered with, if any."""
    status = payload.get("status") if isinstance(payload, dict) else None
    return status if isinstance(status, str) else None


def _still_waiting(sandbox_id: str) -> DaytonaError:
    """The timeout of a wait whose start the server still holds."""
    return create_error(
        f"sandbox {sandbox_id} is still waiting to start; it will start when capacity frees up, "
        "or call stop() to cancel",
        408,
        "REQUEST_TIMEOUT",
        "SDK",
    )


def _accepted_version(payload: TransportPayload) -> Optional[int]:
    """The sandbox's version an accepted lifecycle request answered with
    (``None`` when absent or not a version). Version 0 is unversioned, as on
    a batch-wait item: it orders nothing, so the wake is not fenced."""
    version = payload.get("version") if isinstance(payload, dict) else None
    return version if isinstance(version, int) and not isinstance(version, bool) and version > 0 else None


def _wake_accepted(payload: TransportPayload) -> _WakeAccepted:
    """Read an accepted wake's answer; a field that is absent or not of its
    type is unknown, never an error (the request was accepted)."""
    if not isinstance(payload, dict):
        return _WakeAccepted()
    deadline = payload.get("start_timeout_at")
    pending = payload.get("start_pending")
    return _WakeAccepted(
        version=_accepted_version(payload),
        start_timeout_at=parse_timestamp(deadline) if rfc3339_timestamp(deadline) else None,
        start_pending=pending if isinstance(pending, bool) else None,
    )


def _wake_body(queue_timeout_seconds: Optional[int]) -> Optional[Dict[str, JsonValue]]:
    """The body of a start, resume or restart: ``queue_timeout_seconds`` only
    when the caller passed it (none otherwise, the request of a caller that
    does not)."""
    if queue_timeout_seconds is None:
        return None
    if (
        isinstance(queue_timeout_seconds, bool)
        or not isinstance(queue_timeout_seconds, int)
        or not -1 <= queue_timeout_seconds <= MAX_SAFE_INTEGER
    ):
        raise create_error(
            "queue_timeout_seconds must be an integer from -1 (the server maximum) to 9007199254740991",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return {"queue_timeout_seconds": queue_timeout_seconds}


def _restart_status(payload: TransportPayload) -> str:
    """The sandbox's status at the restart's acceptance (the one field of
    the answer the SDK reads)."""
    status = payload.get("status") if isinstance(payload, dict) else None
    if not isinstance(status, str):
        raise create_error("restart response is missing its status", 400, "BAD_REQUEST", "SDK")
    return status


def _is_wait_timeout(error: DaytonaError) -> bool:
    """The wait's own deadline running out (not a client read timer or a server's 408)."""
    return isinstance(error, RequestTimeoutError) and error.source == "SDK"


def _require_if_match(if_match: object) -> None:
    if not isinstance(if_match, str) or not if_match:
        raise create_error(
            "if_match must be a non-empty string (the etag of the last read)", 400, "BAD_REQUEST", "SDK"
        )
    header_text(if_match, "if_match")


def _mint_route_unsupported(exc: Exception) -> bool:
    """A mint failure proving the access-token route is absent (405/501):
    the handle stops asking for ports-scoped preview tokens."""
    return getattr(exc, "status_code", None) in (405, 501)


def _mint_route_unavailable(exc: Exception) -> bool:
    """A preview-token mint failure after which the ports namespace uses the
    route-returned preview token instead (a 404 may be a missing sandbox, so
    it does not stop later preview mints)."""
    return _mint_route_unsupported(exc) or getattr(exc, "status_code", None) == 404


def _isoformat_or_none(value: datetime | None) -> Optional[str]:
    if value is not None:
        return value.isoformat().replace("+00:00", "Z")
    return None
