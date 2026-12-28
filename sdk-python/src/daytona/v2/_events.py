# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Process-wide WaitHub for sandbox state events.

One hub per process per (loop, api_url, api_key) identity, shared across
``Daytona`` instances via ref-counting; one WebSocket per service endpoint or
region with live waiters.
"""

from __future__ import annotations

import asyncio
import contextlib
import dataclasses
import functools
import json
import math
import os
import random
import re
import sys
from collections import OrderedDict, deque
from dataclasses import dataclass, field
from typing import (
    AbstractSet,
    Awaitable,
    Callable,
    Deque,
    Dict,
    Final,
    FrozenSet,
    Iterable,
    List,
    Literal,
    Mapping,
    NamedTuple,
    Optional,
    Protocol,
    Set,
    Tuple,
    TypeVar,
    Union,
)
from urllib.parse import quote, urlsplit
from weakref import WeakValueDictionary

from . import _clock
from ._auth import ProjectTokenAuth
from ._body_limit import DEFAULT_MAX_RESPONSE_BYTES
from ._core import (
    JsonObject,
    RequestSpec,
    ambient_text,
    expect_object,
    loads_json,
    path_segment,
    sandbox_state,
)
from ._read_retry import (
    READ_RETRY_MAX_DELAY_S,
    READ_RETRY_MIN_DELAY_S,
    retry_after_seconds,
    retryable_read_error,
)
from ._transport import AsyncTransport, _request_deadline
from .errors import (
    AuthenticationError,
    BadRequestError,
    ClientClosedError,
    ClientTimeoutError,
    DaytonaError,
    ForbiddenError,
    NotFoundError,
    QueueTimeoutError,
    RequestTimeoutError,
    SandboxTerminalStateError,
    create_error,
)
from .types import JsonValue, SandboxEventsConfig, SandboxState

# ---------------------------------------------------------------------------
# Constants
# ---------------------------------------------------------------------------

# Bound at import: the hub's own pacing (backoff, the fallback window, the
# reconcile timer) is not the polling loop's, which tests patch through
# ``asyncio.sleep``.
_sleep = asyncio.sleep

_SUBPROTOCOL: Final = "daytona.events.v1"
_TICKET_MINT_SECONDS: Final = 30.0
_TICKET_PROTOCOL_PREFIX: Final = "daytona.ticket."
_BACKOFF_BASE_S: Final = 0.250
_BACKOFF_CAP_S: Final = 30.0
_MAX_IDS_PER_FRAME: Final = 1_000
#: The server closes a socket on a client frame longer than this
#: (``limits.max_frame_bytes``): subscribe and unsubscribe frames are packed by
#: their encoded size too.
_MAX_FRAME_BYTES: Final = 65_536
_FALLBACK_RETRY_S: Final = 60.0
_TRANSIENT_FAILURE_THRESHOLD: Final = 3
#: Consecutive ``4401`` closes before the waiters are told the credential
#: cannot open a socket (see the socket loop).
_MAX_CREDENTIAL_REFUSALS: Final = 3
#: The largest server frame the hub accepts (1 MiB; parity with TypeScript).
_MAX_SERVER_FRAME_BYTES: Final = 1 << 20
#: How long to wait before re-subscribing an id a budget refused.
_REFUSED_RETRY_S: Final = 2.0
_RECONCILE_JITTER: Final = 0.10  # ±10 %
_KNOWN_IDS_CAP: Final = 10_000
#: Liveness (contract ``client_rules.liveness``): while a socket has waiters,
#: one ping after this much silence (no frame of any kind) ...
_CLIENT_PING_AFTER_S: Final = 5.0
#: ... and no frame within this long of it: the socket is dead, so it is
#: closed and replaced, its waiters still registered. The final check waits
#: as long for this id's own answer after its re-subscribe.
_PONG_DEADLINE_S: Final = 10.0
#: The final check (``client_rules.final_check``): a bounded wait the event
#: stream decides (a wait read in batches has none), still pending with
#: min(this, budget / 4) of its budget left, re-subscribes its id, and is
#: read once (unheld, in a batch) if this id's own answer does not arrive
#: within min(the pong deadline, half the budget then left); another id's
#: frame or a pong does not count. See the README's "How waits work".
_FINAL_CHECK_RESERVE_S: Final = 15.0
#: Batched reads (``client_rules.fallback``): at most this many ids per
#: ``GET /sandboxes/batch-wait`` ...
_BATCH_MAX_IDS: Final = 200
#: ... held for at most this long when every id waits for one status ...
_BATCH_HOLD_MS: Final = 30_000
#: ... re-issued no sooner than this after the previous request of the batch
#: began, growing to the maximum while none of its sandboxes changed.
_BATCH_MIN_INTERVAL_S: Final = 1.0
_BATCH_MAX_INTERVAL_S: Final = 2.0
#: A new batch opened by a final check's one read waits until no waiter has
#: joined it for ``_BATCH_GATHER_QUIET_S``, and at most
#: ``_BATCH_GATHER_MAX_S``, so final checks that fall due a few ms apart share
#: it; never longer than half the budget its earliest waiter has left. (Other
#: new batches read at once.)
_BATCH_GATHER_QUIET_S: Final = 0.005
_BATCH_GATHER_MAX_S: Final = 0.05
#: The API refuses a query string longer than this many bytes ...
_BATCH_MAX_QUERY_BYTES: Final = 12_288
#: ... so the ids of one request stay under this many encoded bytes, leaving
#: room for the other parameters.
_BATCH_MAX_ID_BYTES: Final = 11_000
#: A batch-wait response with this header left out the sandboxes of some
#: endpoints it could not read: an id it omits is unknown, not missing.
_CELLS_FAILED_HEADER: Final = "x-daytona-cells-failed"
#: A batched read's own slack past its hold.
_BATCH_READ_SLACK_S: Final = 5.0
#: Confirming reads that fall due within this window for ids of one endpoint
#: (one socket) go out together (contract ``client_rules.confirm``).
_CONFIRM_WINDOW_S: Final = 0.02
#: The server's subscribe budget per socket (``limits``): ids per second and
#: the burst it allows. Subscribe frames wait for it.
_SUBSCRIBE_IDS_PER_S: Final = 8_000
_SUBSCRIBE_BURST: Final = 32_000
_SUBSCRIBE_FLUSH_S: Final = 0.05
#: An id a waiter holds that has heard no state frame (and sent no subscribe)
#: for its stale threshold is re-subscribed at the next sweep tick; the server
#: answers with a fresh snapshot. This bounds the delay a missed event adds to
#: a wait, which the reconcile timer alone does not. The threshold is half the
#: wait's age, at least ``_STALE_AFTER_MIN_S`` and at most ``_STALE_AFTER_S``:
#: a young wait (a create just past the server's hold, most of which start
#: within a few seconds) is re-subscribed about 1, 2, 4 and 8 s in, then every
#: ~3 s. The ceiling rises to ``_STALE_AFTER_SLOW_S`` once the wait is older
#: than ``_STALE_SLOW_AFTER_S``: a long wait on a resting sandbox then costs a
#: snapshot every ~15 s, not every ~3 s.
_STALE_AFTER_MIN_S: Final = 1.0
_STALE_AFTER_S: Final = 3.0
_STALE_AFTER_SLOW_S: Final = 15.0
_STALE_SLOW_AFTER_S: Final = 60.0
_STALE_SWEEP_TICK_S: Final = 1.0
#: Ids the sweep re-subscribes per 1 s tick at most, about 1,500 per second per
#: socket (one client and region): well under the server's per-socket
#: subscribe rate even with the tick's jitter, leaving room for fresh
#: subscribes, final checks and refused retries. Past it the oldest go first
#: and the rest wait a tick.
_STALE_SWEEP_IDS_PER_S: Final = 1_500

# ---------------------------------------------------------------------------
# Utilities
# ---------------------------------------------------------------------------


def region_of(sandbox_id: str) -> str:
    """Return the region tag from a sandbox id, ``"_"`` when it has none.

    A UUID, in any spelling the API accepts (see :func:`sandbox_identity`),
    carries no tag; otherwise the tag is everything after the FIRST ``-``
    (base58 never contains one), unless the dash leads or trails the id.
    """
    if not sandbox_id or _uuid_hex(sandbox_id) is not None:
        return "_"
    dash = sandbox_id.find("-")
    if dash <= 0 or dash == len(sandbox_id) - 1:
        return "_"
    return sandbox_id[dash + 1 :]


def _ws_url(api_url: str, region: str) -> str:
    """The socket URL for a region, derived from the API URL.

    The API's base PATH is kept: an api served at
    ``https://host/platform/api`` answers the upgrade at
    ``/platform/api/events/{region}``, and dropping the prefix would dial the
    host root — where nothing answers — while the ticket was minted through
    the full path.
    """
    segment = _events_region_segment(region)
    parsed = urlsplit(api_url)
    ws_scheme = "wss" if parsed.scheme == "https" else "ws"
    base = parsed.path.rstrip("/")
    return f"{ws_scheme}://{parsed.netloc}{base}/events/{segment}"


def _events_region_segment(region: str) -> str:
    """The region as the one path segment of the events routes (the ticket
    mint and the socket): blank, ``.`` and ``..`` are refused with
    :class:`BadRequestError`, and everything else is percent-encoded, as every
    path id (:func:`path_segment`)."""
    return path_segment(region, "events region")


def _normalize_hub_url_identity(raw_url: str) -> str:
    stripped = raw_url.rstrip("/")
    parsed = urlsplit(stripped)
    if parsed.scheme and parsed.netloc:
        return f"{parsed.scheme.lower()}://{parsed.netloc.lower()}{parsed.path.rstrip('/')}"
    return re.sub(
        r"^([a-z][a-z0-9+.-]*://)([^/?#]+)",
        lambda match: f"{match.group(1).lower()}{match.group(2).lower()}",
        stripped,
        flags=re.IGNORECASE,
    )


def _jittered(value: float, fraction: float = _RECONCILE_JITTER) -> float:
    """Apply ± fraction jitter to value."""
    return value * (1.0 + random.uniform(-fraction, fraction))


def _backoff(attempt: int) -> float:
    """Full-jitter exponential backoff (seconds)."""
    window = min(_BACKOFF_CAP_S, _BACKOFF_BASE_S * (2**attempt))
    return random.uniform(0.0, window)


def _mint_refused_pause(retry_after: float, refusals: int) -> float:
    """The wait after a refused mint or upgrade (contract ``mint_refused``):
    the larger of the retry hint lengthened by a random 0-20% and a
    full-jitter draw of the reconnect back-off, so a fleet refused together
    does not retry together."""
    hinted = retry_after * (1 + random.uniform(0.0, 2 * _RECONCILE_JITTER))
    if not math.isfinite(hinted):
        # A hint near the largest float: saturate, never an early retry.
        hinted = max(retry_after, sys.float_info.max)
    return max(hinted, _backoff(refusals))


def _fallback_retry_pause() -> float:
    """The wait before the socket is tried again after three failed connects
    (contract ``fallback.socket_retry_s``), lengthened by a random 0-20%,
    never shortened."""
    return _FALLBACK_RETRY_S * (1 + random.uniform(0.0, 2 * _RECONCILE_JITTER))


def _upgrade_refusal(exc: BaseException) -> Optional[float]:
    """The retry hint of an upgrade the server refused with 429 (its socket
    cap), ``None`` for any other failure."""
    response = getattr(exc, "response", None)
    if getattr(response, "status_code", None) != 429:
        return None
    headers = getattr(response, "headers", None)
    raw = headers.get("Retry-After") if headers is not None else None
    try:
        hint = float(str(raw).strip()) if raw is not None else 0.0
    except ValueError:
        hint = 0.0
    return hint if math.isfinite(hint) and hint > 0 else 0.0


def _frame_json(frame: object) -> str:
    """A client frame, compact: the server counts its bytes."""
    return json.dumps(frame, separators=(",", ":"))


def _frame_chunks(entries: List[object], kind: str) -> List[List[object]]:
    """``entries`` of one subscribe or unsubscribe frame, split into frames of
    at most ``_MAX_IDS_PER_FRAME`` entries and ``_MAX_FRAME_BYTES`` encoded."""
    frames: List[List[object]] = []
    current: List[object] = []
    size = len(_frame_json({"type": kind, "ids": []}))
    base = size
    for entry in entries:
        cost = len(_frame_json(entry).encode()) + (1 if current else 0)
        if current and (len(current) == _MAX_IDS_PER_FRAME or size + cost > _MAX_FRAME_BYTES):
            frames.append(current)
            current, size = [], base
            cost = len(_frame_json(entry).encode())
        current.append(entry)
        size += cost
    if current:
        frames.append(current)
    return frames


def _batch_spread() -> float:
    """A batch round's jitter: the interval is lengthened by up to 20% and
    never shortened, so the minimum interval stays a floor."""
    return 1.0 + random.uniform(0.0, 2 * _RECONCILE_JITTER)


_BASE58_ALPHABET: Final = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
_BASE58_DIGITS: Final = {char: index for index, char in enumerate(_BASE58_ALPHABET)}


def _base58_uuid(text: str) -> Optional[bytes]:
    """The 16 bytes a base58 sandbox id body encodes, or ``None``."""
    if not text or len(text) > 22:
        return None
    value = 0
    for char in text:
        digit = _BASE58_DIGITS.get(char)
        if digit is None:
            return None
        value = value * 58 + digit
    zeros = len(text) - len(text.lstrip("1"))
    body = value.to_bytes((value.bit_length() + 7) // 8, "big") if value else b""
    raw = b"\0" * zeros + body
    return raw if len(raw) == 16 else None


_HEX_DIGITS: Final = frozenset("0123456789abcdefABCDEF")


def _uuid_hex(text: str) -> Optional[str]:
    """The lower-case hex of a UUID in the spellings the API accepts: 32 hex
    digits, the hyphenated 36-character form, that form in braces, or that
    form after a lower-case ``urn:uuid:``; hex digits in either case."""
    if len(text) == 38 and text[0] == "{" and text[-1] == "}":
        text = text[1:-1]
    elif len(text) == 45 and text.startswith("urn:uuid:"):
        text = text[9:]
    if len(text) == 36:
        if any(text[index] != "-" for index in (8, 13, 18, 23)):
            return None
        text = text.replace("-", "")
    if len(text) != 32 or not all(char in _HEX_DIGITS for char in text):
        return None
    return text.lower()


def _decoded_identity(sandbox_id: str) -> Optional[str]:
    """The identity a sandbox id decodes to, or ``None`` when it decodes to
    none (see :func:`sandbox_identity`)."""
    hex_text = _uuid_hex(sandbox_id)
    if hex_text is not None:
        return hex_text
    body = sandbox_id.removeprefix("sbx_")
    head, separator, region = body.partition("-")
    if separator and region:
        raw = _base58_uuid(head)
        if raw is not None:
            return raw.hex()
    raw = _base58_uuid(body)
    return raw.hex() if raw is not None else None


@functools.lru_cache(maxsize=4096)
def sandbox_identity(sandbox_id: str) -> str:
    """The sandbox a sandbox id names, whatever its spelling: the API accepts a
    UUID (32 hex digits, hyphenated, braced or as a lower-case ``urn:uuid:``),
    and base58 of its 16 bytes with or without the ``sbx_`` prefix and the
    region tag, and answers with its canonical spelling. Two ids of one
    sandbox have one identity; an id that decodes to none is its own. Cached,
    since every frame and read of a sandbox looks it up."""
    decoded = _decoded_identity(sandbox_id)
    return decoded if decoded is not None else sandbox_id


#: Prefixes of the ids of other resource kinds the API knows (followed by base58
#: of a UUID's 16 bytes): it refuses a read of one as a sandbox with 400.
_OTHER_KIND_PREFIXES: Final[Tuple[Tuple[str, str], ...]] = (
    ("vol_", "volume"),
    ("img_", "image"),
    ("snap_", "snapshot"),
    ("fn_", "function"),
)


def other_kind(sandbox_id: str) -> Optional[str]:
    """The resource kind a well-formed id of another kind names (``volume``
    for ``vol_`` plus base58 of a UUID, with or without a region tag), or
    ``None`` for any other id."""
    for prefix, kind in _OTHER_KIND_PREFIXES:
        if sandbox_id.startswith(prefix):
            body, separator, region = sandbox_id[len(prefix) :].partition("-")
            # A separator needs a region tag after it.
            if separator and not region:
                return None
            if _base58_uuid(body) is not None:
                return kind
    return None


def refuse_unreadable_id(sandbox_id: str) -> None:
    """Raise the ``BadRequestError`` a read of ``sandbox_id`` would give when
    no request can carry it, or it is a well-formed id of another kind: every
    wait and lifecycle call refuses it before any request."""
    # The rule of every path id (``path_segment``): not blank, not ``.`` or
    # ``..`` (either would resolve to another path), and no surrogate (no
    # UTF-8 form: no request path or query can carry it).
    path_segment(sandbox_id, "sandbox id")
    if len(quote(sandbox_id, safe="")) + 3 > _BATCH_MAX_ID_BYTES:
        # No request can carry it (a subscribe frame or a batched read).
        raise _id_too_long(sandbox_id)
    kind = other_kind(sandbox_id)
    if kind is not None:
        # The API refuses a read of it with 400, and a batched read that
        # carries it with 400 for every id in the batch.
        raise _not_a_sandbox_id(sandbox_id, kind)


def _events_disabled_env() -> bool:
    val = ambient_text(os.environ.get("DAYTONA_SANDBOX_EVENTS")).lower()
    return val in ("0", "false", "off")


# ---------------------------------------------------------------------------
# Predicates
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class _TargetPredicate:
    """Resolve when state ∈ states; reject when state ∈ terminal and ∉ states.

    ``create()`` waits for ``started`` and raises when the sandbox fails.

    ``wake_version`` (a start, resume or restart the server answered with its
    ``version``) fences the wait: an observation older than it is ignored, a
    resting sandbox whose start is still pending keeps the wait going, and one
    whose start is no longer pending ends it (:func:`_evaluate`). Under the
    fence, a state in ``versioned_states`` counts only at a known version: a
    restart's first step, whose ``started`` may be the one before the restart.
    """

    states: FrozenSet[SandboxState]
    terminal_states: FrozenSet[SandboxState]
    kind: Literal["target"] = "target"
    wake_version: Optional[int] = None
    versioned_states: FrozenSet[SandboxState] = frozenset()


_Predicate = _TargetPredicate
_EvalResult = Literal["resolve", "reject", "keep"]


#: The wire statuses a start, resume or restart that did not run returns to.
_WAKE_RESTING: Final = frozenset({"stopped", "paused"})


def _evaluate(predicate: _Predicate, outcome: Union[WaitOutcome, SandboxState], sandbox_id: str) -> _EvalResult:
    """Evaluate a predicate against an observation of the sandbox (or a bare
    decoded state, which says nothing more).

    ``unknown`` — a status this SDK does not recognize — is neither a match nor
    terminal: every wait keeps waiting through it.

    A fenced wake (``predicate.wake_version``) first ignores an observation
    older than the wake (a read or frame from before the server accepted it).
    A resting sandbox (``stopped``/``paused``) that says its start is pending
    keeps the wait going (a macOS cold start waits ``stopped``); one that says
    it is not pending any more is the end of the wake: a terminal state. A
    state in ``predicate.versioned_states`` without a version is kept: it
    cannot be placed after the wake.
    """
    if isinstance(outcome, str):
        outcome = WaitOutcome(outcome, "")
    state = outcome.state
    wake = predicate.wake_version
    if wake is not None:
        if outcome.version is not None and outcome.version < wake:
            return "keep"
        if outcome.version is None and state in predicate.versioned_states:
            return "keep"
        if outcome.raw_state in _WAKE_RESTING and outcome.start_pending is not None:
            return "keep" if outcome.start_pending else "reject"
    if state == "unknown":
        return "keep"
    if state in predicate.states:
        return "resolve"
    if state in predicate.terminal_states:
        return "reject"
    return "keep"


def _queue_timed_out(predicate: _Predicate, outcome: WaitOutcome) -> bool:
    """Whether a fenced wake ended because no runner took it in time: only an
    observation that says its start is no longer pending (``start_pending``
    false) settles the wake that way."""
    return (
        predicate.wake_version is not None
        and outcome.raw_state in _WAKE_RESTING
        and outcome.start_pending is False
        and (outcome.last_error == "QUEUE_TIMEOUT" or outcome.cause == "start_timed_out")
    )


def _terminal_error(
    sandbox_id: str, predicate: _Predicate, outcome: WaitOutcome
) -> SandboxTerminalStateError:
    """The error a wait rejected by ``outcome`` raises."""
    if _queue_timed_out(predicate, outcome):
        return QueueTimeoutError(
            sandbox_id,
            outcome.state,
            raw_state=outcome.raw_state or None,
            reason=outcome.reason or outcome.last_error or "QUEUE_TIMEOUT",
        )
    return SandboxTerminalStateError(
        sandbox_id, outcome.state, raw_state=outcome.raw_state or None, reason=outcome.reason
    )


def _wake_fields(source: Dict[str, JsonValue]) -> Tuple[Optional[int], Optional[bool], Optional[str]]:
    """The ``version``, ``start_pending`` and ``last_error`` a frame or a read
    carries; each ``None`` when absent or not of its type."""
    version = source.get("version")
    start_pending = source.get("start_pending")
    last_error = source.get("last_error")
    return (
        version if isinstance(version, int) and not isinstance(version, bool) else None,
        start_pending if isinstance(start_pending, bool) else None,
        last_error if isinstance(last_error, str) and last_error else None,
    )


def _read_outcome(detail: Dict[str, JsonValue], *, full_read: bool = False) -> WaitOutcome:
    """The observation a read of the sandbox makes."""
    raw = str(detail.get("status") or "")
    error = detail.get("error")
    version, start_pending, last_error = _wake_fields(detail)
    return WaitOutcome(
        sandbox_state(raw),
        raw,
        error if isinstance(error, str) and error else None,
        detail=detail,
        full_read=full_read,
        version=version,
        start_pending=start_pending,
        last_error=last_error,
    )


def _with_report_wake(read: WaitOutcome, report: WaitOutcome) -> WaitOutcome:
    """A confirming read that shows the report's status at its version but
    omits the start's fields (an older server's batched item carries none) keeps the
    report's: it confirms the report, it does not refute it. A later version
    may be another start, so it keeps only what it carries."""
    if (
        read.raw_state == report.raw_state
        and read.version is not None
        and report.version is not None
        and read.version == report.version
    ):
        # Each field the read omits is the report's; one it carries is its own,
        # each on its own. A ``last_error`` the read sent, ``null`` included,
        # stands: it says the start has no error. One that neither sent stays
        # unsaid (``last_error_sent`` false): the handle keeps its own.
        read_sent = read.detail is not None and "last_error" in read.detail
        report_sent = report.last_error_sent or report.last_error is not None
        return dataclasses.replace(
            read,
            start_pending=report.start_pending if read.start_pending is None else read.start_pending,
            last_error=read.last_error if read_sent else report.last_error if report_sent else None,
            last_error_sent=read_sent or report_sent,
            cause=report.cause if read.cause is None else read.cause,
            wake_from_report=True,
        )
    return read


def _predicate_fallback_wait_state(predicate: _Predicate) -> Optional[str]:
    """The wire ``wait=`` value for the long-poll fallback, when one target
    maps to one wire status; ``None`` means plain polling."""
    if len(predicate.states) != 1:
        return None
    for s, wire in (
        ("started", "running"),
        ("stopped", "stopped"),
        ("paused", "paused"),
        ("destroyed", "deleted"),
    ):
        if s in predicate.states:
            return wire
    return None


# The terminal states the exact ``wait_exact=deleted`` long poll still answers
# on: ``deleted`` itself and ``failed``/``lost`` (public ``error``).
_EXACT_DELETED_ANSWERS: FrozenSet[str] = frozenset({"destroyed", "error"})


def wait_query_key(wire_state: str, terminal_states: Iterable[str], observed: Optional[str] = None) -> str:
    """The query parameter that long-polls for ``wire_state`` in a wait that
    rejects on ``terminal_states``, given the wire status last ``observed``.

    ``deleted`` uses the exact form: the loose ``wait=deleted`` is already met
    by ``deleting``, so a deletion that takes a while to finish would answer
    every poll at once instead of holding it. The exact form answers on
    ``failed`` and ``lost`` too, but on no other state, so a wait that also
    rejects on another state keeps the loose form and sees it at once.

    ``stopped`` switches to the exact form once the sandbox was seen
    ``stopping``: the loose ``wait=stopped`` is met by ``stopping`` too, so it
    would answer every poll of the stop at once. Before that read the loose
    form stays, so a deletion of a sandbox that has not started stopping is
    still seen at once; one that starts during the stop is seen when the
    held poll ends (a ``deleting`` sandbox satisfies only the loose form)."""
    if wire_state == "deleted" and set(terminal_states) <= _EXACT_DELETED_ANSWERS:
        return "wait_exact"
    if wire_state == "stopped" and observed == "stopping":
        return "wait_exact"
    return "wait"


# ---------------------------------------------------------------------------
# Waiter
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class WaitOutcome:
    """What a wait resolved with: the decoded state, the wire status and the
    sandbox's error message (``None`` when it has none)."""

    state: SandboxState
    raw_state: str
    reason: Optional[str] = None
    # The sandbox as a read returned it (unlike a frame, which carries only
    # the state and the error message): a batched read's item, or with
    # ``full_read`` a plain read (one that confirmed a terminal report, or a
    # fenced wake's read).
    detail: Optional[Dict[str, JsonValue]] = None
    full_read: bool = False
    # What a fenced wake judges besides the state (:func:`_evaluate`): the
    # observation's version, whether a start is pending, the sandbox's
    # ``last_error`` and an event's ``cause``; ``None`` when it does not say.
    version: Optional[int] = None
    start_pending: Optional[bool] = None
    last_error: Optional[str] = None
    cause: Optional[str] = None
    # A confirming read whose omitted start fields were filled in from the
    # report (:func:`_with_report_wake`): its ``last_error``, ``None``
    # included, is the report's.
    wake_from_report: bool = False
    # Whether a frame sent ``last_error`` (an explicit null included): each
    # wake field applies only when the frame sent it.
    last_error_sent: bool = False


#: What a wait's batched read holds for: the query key (``wait`` or
#: ``wait_exact``) and the wire status, or ``None`` for an unheld read.
ReadQuery = Optional[Tuple[str, str]]


class _Reader(Protocol):
    async def send(self, spec: RequestSpec) -> object: ...


class _SocketKey(NamedTuple):
    """A socket's key: a learned ``X-Daytona-Cell`` value (``learned``) or a
    region tag. The two are kept apart, as Go's ``endpointKey`` keeps them:
    a learned value equal to a region tag is still its own socket, so a
    region tag's socket only ever serves that region."""

    value: str
    learned: bool


def _region_key(region: str) -> _SocketKey:
    return _SocketKey(region, False)


def _learned_key(endpoint: str) -> _SocketKey:
    return _SocketKey(endpoint, True)


#: Waiters share a batch when they read through one transport, ride one socket
#: endpoint (the learned ``X-Daytona-Cell`` value, else the region tag) and
#: hold for one query: a request never holds sandboxes of two endpoints. The
#: last member marks plain reads (:meth:`WaitHub._plain_read`): a fenced wake
#: whose batch-wait item lacked its wake fields (:func:`_carries_wake`) is
#: read that way from then on, never sharing a request.
_SlotKey = Tuple[int, _SocketKey, ReadQuery, bool]


@dataclass(eq=False)
class _Waiter:
    sandbox_id: str
    predicate: _Predicate
    future: asyncio.Future[WaitOutcome]
    observe: Optional[Callable[[WaitOutcome], None]] = None
    deadline_at: Optional[float] = None
    read_query: Callable[[], ReadQuery] = lambda: None
    # The transport the waiter's batched reads go through (its client's).
    reader: Optional[_Reader] = None
    # A held target needs confirming too (restart, whose steps end where the
    # sandbox began).
    confirm_held: bool = False
    # Since when the waiter waits for a snapshot to confirm a state.
    confirm_since: Optional[float] = None
    # A terminal report a read is confirming for this waiter: it raises if the
    # budget runs out first.
    pending_report: Optional[WaitOutcome] = None
    final_check_task: Optional[asyncio.Task[None]] = None
    # While the final check waits for its re-subscribe's answer: set when the
    # id is refused with LIMIT.
    final_limited: Optional[asyncio.Event] = None
    # The batch the waiter is read in, when it is.
    read_slot: Optional[_BatchSlot] = None
    read_once: bool = False
    # The last failed batched read: the cause of the wait's timeout.
    last_error: Optional[DaytonaError] = None
    # When the waiter's latest batched read began.
    last_read_at: Optional[float] = None
    last_raw: Optional[str] = None
    region_hint: Optional[str] = None
    # A fenced wake a batch-wait item could not decide (:func:`_carries_wake`):
    # read with plain reads of its sandbox from then on.
    plain_reads: bool = False


@dataclass(eq=False)
class _SlotId:
    """One sandbox a batch reads: the spelling its request carries and how
    many of the batch's waiters wait on it."""

    spelling: str
    waits: int = 1


@dataclass(eq=False)
class _BatchSlot:
    """One batch of waiters on at most ``_BATCH_MAX_IDS`` sandboxes read
    together, held for one status (``query``) or unheld (``None``)."""

    key: _SlotKey
    reader: _Reader
    waiters: List[_Waiter] = field(default_factory=list)
    # The sandboxes it reads, by identity: the spelling the request carries
    # and how many of its waiters wait on it. A sandbox costs its id bytes
    # once, however many waits it has.
    ids: Dict[str, _SlotId] = field(default_factory=dict)
    id_bytes: int = 0
    task: Optional[asyncio.Task[None]] = None
    # A read of the batch is on the wire: new waiters go to another batch,
    # which reads them at once.
    in_flight: bool = False
    interval: float = _BATCH_MIN_INTERVAL_S
    statuses: Dict[str, str] = field(default_factory=dict)
    # Set when a waiter joins the batch while its read is on the wire: the
    # read is re-issued with it, no sooner than the minimum interval after
    # the read began.
    joined: asyncio.Event = field(default_factory=asyncio.Event)
    # Set when a waiter joins the idle batch: ends the pause before its next
    # round early, which is then due at the minimum interval.
    wake: asyncio.Event = field(default_factory=asyncio.Event)
    # The sandboxes the request on the wire carries (by identity), and when its
    # hold ends once it went out (``None`` before): a newcomer on one of them
    # whose budget outlasts the hold rides that request, with no re-issue.
    asked: Set[str] = field(default_factory=set)
    # The newcomers that rode the request on the wire: only they, besides the
    # waiters it read, take its answer. A newcomer that signalled a re-issue
    # does not, even when the answer arrives before the re-issue cancels it.
    riders: List[_Waiter] = field(default_factory=list)
    hold_s: float = 0.0
    sent_at: Optional[float] = None
    # Whether a final check's one read opened the batch: its first read then
    # gathers the waiters that join meanwhile (``_gather_until``), counted
    # from when the batch was created and when a waiter last joined it.
    gather: bool = False
    created_at: float = field(default_factory=lambda: _clock.monotonic())
    joined_at: float = field(default_factory=lambda: _clock.monotonic())


def _gather_until(slot: _BatchSlot) -> float:
    """When a new batch's first read goes out: once no waiter has joined it
    for the quiet time, at most the gather maximum after it was created, and
    never later than half the budget its earliest waiter had left then."""
    due = min(slot.joined_at + _BATCH_GATHER_QUIET_S, slot.created_at + _BATCH_GATHER_MAX_S)
    deadlines = [w.deadline_at for w in slot.waiters if w.deadline_at is not None and not w.future.done()]
    if deadlines:
        due = min(due, slot.created_at + max(0.0, min(deadlines) - slot.created_at) / 2)
    return due


# ---------------------------------------------------------------------------
# Internal exceptions
# ---------------------------------------------------------------------------


class _AuthError(Exception):
    def __init__(self, error: Exception) -> None:
        self.error = error
        super().__init__(str(error))


class _PermanentFallbackError(Exception):
    pass


class _ReconnectError(Exception):
    def __init__(self, message: str, *, credential_refused: bool = False, retry_after: float = 0.0) -> None:
        super().__init__(message)
        self.credential_refused = credential_refused
        self.retry_after = retry_after


class _MintRefused(Exception):
    """The ticket mint answered 429 (its rate or the socket cap): not a failed
    connect; mint again after ``retry_after``."""

    def __init__(self, retry_after: float) -> None:
        super().__init__("ticket mint rate limited")
        self.retry_after = retry_after


class _WsConn(Protocol):
    """Minimal interface required from a WebSocket connection object."""

    async def recv(self) -> str: ...

    async def send(self, data: str) -> None: ...

    async def close(self) -> None: ...


# ---------------------------------------------------------------------------
# Socket connection state
# ---------------------------------------------------------------------------


@dataclass
class _SocketState:
    key: _SocketKey
    region: str
    subscriptions: Set[str] = field(default_factory=set)
    # How many of ``subscriptions`` have a live waiter: kept by the hub at
    # every change of either (``_subscribe_id``, ``_unsubscribe_id``,
    # ``_clear_subscriptions``, ``_add_waiter``, ``_waiters_left``), so
    # ``_has_any_waiter_for`` is O(1). A scan of a set that many waits just
    # left walks its dead slots, which made resolving tens of thousands of
    # waits at once quadratic.
    waiting: int = 0
    consecutive_failures: int = 0
    credential_refusals: int = 0
    reconnect_attempt: int = 0
    mint_refusals: int = 0
    permanent_fallback: bool = False
    # The socket's waiters are read with batched reads (fallback, or a mint
    # refused) until the socket opens.
    reading: bool = False
    task: Optional[asyncio.Task[None]] = None
    reconcile_task: Optional[asyncio.Task[None]] = None
    stale_task: Optional[asyncio.Task[None]] = None
    ws: Optional[_WsConn] = None
    versions: Dict[str, int] = field(default_factory=dict)
    snapshot_pending: Dict[str, int] = field(default_factory=dict)
    # When each subscribed id was last sent a subscribe or given a state frame.
    heard_at: Dict[str, float] = field(default_factory=dict)
    # When the current wait on each subscribed id began (its stale threshold
    # grows with the wait's age).
    waited_since: Dict[str, float] = field(default_factory=dict)
    # The last decoded state per subscribed id: a new waiter on an id the
    # socket already holds is judged against it at once (a sandbox resting in
    # its target state emits no further event to wait for).
    states: Dict[str, SandboxState] = field(default_factory=dict)
    raw_states: Dict[str, str] = field(default_factory=dict)
    # The error message the latest frame carried, per id; absent when it carried none.
    reasons: Dict[str, str] = field(default_factory=dict)
    # The latest frame's ``start_pending``, ``last_error``, ``cause`` and
    # whether it sent ``last_error`` (an explicit null included), per id;
    # absent when it carried none of them.
    wake_fields: Dict[str, Tuple[Optional[bool], Optional[str], Optional[str], bool]] = field(default_factory=dict)
    # Set when a waiter registers; the socket loop sleeps on it while it has
    # nothing to subscribe instead of polling.
    wake: asyncio.Event = field(default_factory=asyncio.Event)
    # When the socket last had a live waiter (for ``idle_close``).
    idle_since: Optional[float] = None
    refused_retry_ids: Set[str] = field(default_factory=set)
    refused_retry_task: Optional[asyncio.Task[None]] = None
    pending_subscribe_ids: Set[str] = field(default_factory=set)
    pending_unsubscribe_ids: Set[str] = field(default_factory=set)
    # Ids whose pending unsubscribe a re-subscribe cancelled in this window:
    # the server still holds them, so if the re-subscribe is dropped too, the
    # unsubscribe must be sent after all.
    unsubscribe_replaced_ids: Set[str] = field(default_factory=set)
    # Serialises the sends of overlapping flushes, so a later flush's
    # unsubscribe can never overtake an earlier flush's subscribe of the id.
    flush_send_lock: asyncio.Lock = field(default_factory=asyncio.Lock)
    subscribe_flush_task: Optional[asyncio.Task[None]] = None
    # When the flush task is due, and when a flush last ran: a flush brought
    # forward for a short final-check window never runs sooner than one flush
    # delay after the last one (_enqueue_subscribe_ids).
    subscribe_flush_due: float = 0.0
    last_flush_at: float = float("-inf")
    last_frame_at: float = field(default_factory=_clock.monotonic)
    # When the liveness ping went out, if one is unanswered.
    ping_sent_at: Optional[float] = None
    # When each id's unanswered subscribes went out, oldest first: the
    # server answers them in order, and one answer may stand for several
    # (``_answered_subscribe`` pairs it with the oldest). A snapshot
    # confirms a state only when it answers a subscribe sent since the wait
    # registered, or since its confirmation began.
    sent_at: Dict[str, Deque[float]] = field(default_factory=dict)
    # The subscribe budget (``_SUBSCRIBE_IDS_PER_S``, ``_SUBSCRIBE_BURST``).
    # Serializes this socket's subscribe and unsubscribe sends.
    send_lock: asyncio.Lock = field(default_factory=asyncio.Lock)
    # When each id's latest subscribe went out on this socket.
    last_sent: Dict[str, float] = field(default_factory=dict)
    # The send time of the latest subscribe of each id a snapshot or a per-id
    # NOT_FOUND answered (_answered_subscribe): the final check's answer.
    answered_at: Dict[str, float] = field(default_factory=dict)
    # When each id was last refused with LIMIT (per id, or the whole socket).
    limited_at: Dict[str, float] = field(default_factory=dict)
    # The ids of the subscribe frame being written, and those of them whose
    # last wait left meanwhile (a new wait may then have subscribed again).
    writing: Set[str] = field(default_factory=set)
    released_while_writing: Set[str] = field(default_factory=set)
    # Per-id LIMITs handled while that id's subscribe was being written: the
    # write is the newest send, so the first refusal takes its stamp, any
    # more the older ones' (_refused_subscribe).
    refused_while_writing: Dict[str, int] = field(default_factory=dict)
    # The terminal report of each id a confirming read refuted: (wire status,
    # version). A frame or held state repeating it decides nothing.
    refuted: Dict[str, Tuple[str, int]] = field(default_factory=dict)
    # The confirming reads under way (or done) for each id's latest report.
    confirms: Dict[str, _Confirm] = field(default_factory=dict)
    # When a frame repeating an id's refuted report last arrived, until a
    # frame that does not repeat it: the final check then still reads.
    repeated_at: Dict[str, float] = field(default_factory=dict)
    subscribe_tokens: float = float(_SUBSCRIBE_BURST)
    subscribe_tokens_at: float = field(default_factory=_clock.monotonic)


# ---------------------------------------------------------------------------
# Default connector
# ---------------------------------------------------------------------------


def final_check_schedule(
    budget: float, reserve: float, pong_deadline: float, spread: float = 1.0
) -> Tuple[float, float]:
    """When a wait of ``budget`` seconds re-subscribes its id (seconds after
    it began: when min(``reserve``, budget / 4) is left, times ``spread``, the
    mark's ±10% jitter), and how long the socket may then stay silent before
    the one read: min(``pong_deadline``, half the budget left), so the read
    runs inside the budget."""
    left = min(reserve, budget / 4) * spread
    return budget - left, min(pong_deadline, left / 2)


# The server answers a held read at once when the sandbox's state satisfies
# its predicate: a loose ``wait`` on these states as well as the target,
# ``wait_exact`` on the failure states only.
_LOOSE_WAIT_ANSWERS: Final = frozenset({"stopping", "stopped", "deleting", "deleted", "failed", "lost"})
_EXACT_WAIT_ANSWERS: Final = frozenset({"failed", "lost"})


def _answered_at_once(query: ReadQuery, raw: str) -> bool:
    """Whether the server answers a read held for ``query`` at once while the
    sandbox's wire status is ``raw`` (which its waiter does not take)."""
    if query is None:
        return False
    key, wire = query
    if raw == wire:
        return True
    return raw in (_EXACT_WAIT_ANSWERS if key == "wait_exact" else _LOOSE_WAIT_ANSWERS)


#: Terminal states no lag can show: a confirming read that shows one decides.
_IRREVERSIBLE: Final = frozenset({"destroying", "destroyed", "error"})
#: While a refuted report keeps repeating it is read again after these pauses
#: (each lengthened by 0-20%), then every ``_CONFIRM_REREAD_MAX_S``: the first read may have
#: been answered before the platform committed the report, and a commit of a
#: status the stream already shows sends no new frame.
_CONFIRM_REREAD_S: Final = (2.0, 4.0, 8.0, 16.0)
_CONFIRM_REREAD_MAX_S: Final = 30.0


def _carries_wake(read: WaitOutcome) -> bool:
    """Whether a read carries what a fenced wake decides on: a plain read
    does; a batch-wait item does when it carries ``start_pending`` as a
    boolean (an older server's items omit it; a null says nothing) at a
    version above 0 (version 0 marks an item the API could not match to the
    sandbox's record)."""
    if read.full_read:
        return True
    return (
        read.detail is not None
        and isinstance(read.detail.get("start_pending"), bool)
        and read.version is not None
        and read.version > 0
    )


def _needs_plain_read(waiter: _Waiter, read: WaitOutcome) -> bool:
    """Whether a read cannot decide ``waiter``: a fenced wake never takes a
    batch-wait item without its wake fields (:func:`_carries_wake`), in
    flight, stored, polled or confirming, and is read with its own plain read
    instead."""
    return waiter.predicate.wake_version is not None and not _carries_wake(read)


def _lag_free(read: WaitOutcome, report: WaitOutcome, predicate: _Predicate) -> bool:
    """Whether a confirming read's terminal state decides a wait: one no lag
    can show, or the reported state itself, shown again (an operation's own
    failure state). Another terminal state may be the read lagging behind,
    except for a fenced wake: a read at or above the report's version that
    settles the wake (a resting sandbox whose start is no longer pending)
    decides before the lag check, whichever resting state it shows."""
    if (
        predicate.wake_version is not None
        and read.raw_state in _WAKE_RESTING
        and read.start_pending is False
        and read.version is not None
        and report.version is not None
        and read.version >= report.version
    ):
        return True
    return read.state in _IRREVERSIBLE or read.state == report.state


def _confirm_reread_after(reads: int) -> float:
    """The pause before the next read of a report read ``reads`` times."""
    if reads <= len(_CONFIRM_REREAD_S):
        return _CONFIRM_REREAD_S[reads - 1]
    return _CONFIRM_REREAD_MAX_S


@dataclass
class _Confirm:
    """The confirming reads of one terminal report of one sandbox on one
    socket (contract ``client_rules.confirm``)."""

    key: Tuple[str, int]
    report: WaitOutcome
    # The spellings of the sandbox whose waits share these reads (confirms are
    # keyed by identity: a report under another spelling joins them).
    ids: List[str] = field(default_factory=list)
    reads: int = 0
    task: Optional[asyncio.Task[None]] = None
    # The latest read, which a wait registering later is judged by; or, when
    # the latest read failed, its error (``failed``), which such a wait is
    # handed the same way.
    read: Optional[WaitOutcome] = None
    failed: Optional[BaseException] = None
    # Whether the latest read (answer or failure) was a batch-wait request,
    # whose failure or omission a fenced wait does not take either.
    batched: bool = False
    # Whether a read of the report is on the wire now (not a back-off pause).
    reading: bool = False
    # The back-off's lengthening (1.0-1.2) for the next re-read: drawn once per
    # collection window (``_ConfirmWindow.factor``) and taken by every report
    # its requests answered, so ids read together fall due together and the
    # window gathers them again.
    factor: float = field(default_factory=lambda: _batch_spread())
    # When the latest read's answer (or failure) arrived, a monotonic time:
    # the next re-read is counted from it, the same instant for every sandbox
    # one request read, so they fall due together however long their waits
    # take to resume.
    answered_at: Optional[float] = None
    # The waits that judged the latest read for themselves: a read belongs
    # to the report, and each wait judges it once against its own targets.
    judged: Set[_Waiter] = field(default_factory=set)


class _CutShort(Exception):
    """A confirming request cut short by a bound a wait still waiting did not
    set (it joined after the request went out): no read for it."""


@dataclass(eq=False)
class _ConfirmEntry:
    """One id's confirming read in a collection window."""

    # The read's result: the detail and whether it is a plain read.
    future: asyncio.Future[Tuple[JsonObject, bool]]
    # The confirmation the read is for (its waits bound the request).
    confirm: Optional[_Confirm] = None
    # The monotonic deadline bounding the request that reads it (``inf``: no
    # bound of its own), set when the window flushes from the waits on the
    # id then: the latest of their budgets.
    bound_at: float = math.inf
    # When the request's answer (or failure) arrived, the same for every id it
    # read (a monotonic time).
    answered_at: Optional[float] = None
    # Whether the request that reads it is a batch-wait (set at the flush).
    batched: bool = False


def _answered(entries: Iterable[_ConfirmEntry]) -> None:
    """Stamp the reads one request answered with one arrival time."""
    now = _clock.monotonic()
    for entry in entries:
        entry.answered_at = now


@dataclass(eq=False)
class _ConfirmWindow:
    """The confirming reads that fell due within one collection window for
    the ids of one socket, read through one transport: one unheld batch-wait
    request (a lone id keeps its plain read)."""

    reader: _Reader
    # The back-off lengthening (1.0-1.2, never shorter) of every report this
    # window's requests read.
    factor: float = field(default_factory=lambda: _batch_spread())
    entries: Dict[str, _ConfirmEntry] = field(default_factory=dict)
    task: Optional[asyncio.Task[None]] = None


_BATCH_REQUEST_FAILURE = "_daytona_batch_request_failure"


def mark_batch_request_failure(error: BaseException) -> None:
    """Mark ``error`` as the failure of a batch-wait request: a failed read of
    every sandbox in the batch, which says nothing about any one of them (a
    404 there is not a missing sandbox)."""
    setattr(error, _BATCH_REQUEST_FAILURE, True)


def _batch_route_missing() -> DaytonaError:
    return create_error(
        "the API does not serve batched sandbox reads (GET /sandboxes/batch-wait answered 404)",
        501,
        "NOT_IMPLEMENTED",
        "SDK",
    )


def _breaks_contract(error: BaseException) -> bool:
    """Whether a read failed because its response broke the contract (the
    SDK's own 400), not because the request failed."""
    return isinstance(error, BadRequestError) and error.source == "SDK"


def is_batch_request_failure(error: BaseException) -> bool:
    return getattr(error, _BATCH_REQUEST_FAILURE, False) is True


def endpoint_from_headers(headers: Mapping[str, str]) -> Optional[str]:
    """The service endpoint identified by a sandbox mutation response, if set."""
    return headers.get("x-daytona-cell") or None


async def _default_connector(uri: str, subprotocols: List[str]) -> _WsConn:
    from websockets.asyncio.client import connect

    class _NoRedirects(connect):
        # The SDK follows no redirect (as TypeScript's WebSocket clients): a
        # 3xx handshake is a failed connection, and the ticket in the
        # subprotocol header never goes to the `Location` host.
        def process_redirect(self, exc: Exception) -> Exception | str:
            return exc

    # `max_size`: the largest server frame accepted (the websockets default,
    # made explicit so it is a decision, not an accident; the TypeScript hub
    # enforces the same 1 MiB). A larger frame closes the socket 1009.
    return await _NoRedirects(
        uri, subprotocols=subprotocols, open_timeout=30, max_size=_MAX_SERVER_FRAME_BYTES
    )


# ---------------------------------------------------------------------------
# WaitHub
# ---------------------------------------------------------------------------


class WaitHub:
    """Process-wide hub: one WebSocket per endpoint, subscribe-by-id, hub-evaluated waits.

    Created once per (loop, api_url, api_key, …) identity via the registry;
    ref-counted by attached ``Daytona`` instances. Never instantiate directly —
    use :func:`attach_hub` / :func:`detach_hub`.
    """

    def __init__(
        self,
        api_url: str,
        api_key: str,
        *,
        source: str = "sdk-python-async",
        config: Optional[SandboxEventsConfig] = None,
        connector: Optional[Callable[[str, List[str]], Awaitable[_WsConn]]] = None,
        loop: asyncio.AbstractEventLoop | None = None,
        auth: Optional[ProjectTokenAuth] = None,
        max_response_bytes: int = DEFAULT_MAX_RESPONSE_BYTES,
        request_timeout: Optional[float] = None,
    ) -> None:
        self._api_url = api_url.rstrip("/")
        self._api_key = api_key
        self._source = source
        self._config: SandboxEventsConfig = config if config is not None else SandboxEventsConfig()
        self._connector: Callable[[str, List[str]], Awaitable[_WsConn]] = connector or _default_connector

        # key → socket
        self._sockets: Dict[_SocketKey, _SocketState] = {}
        # Region → service endpoint learned from response headers.
        self._learned: Dict[str, str] = {}
        # sandbox_id → waiters
        self._waiters: Dict[str, List[_Waiter]] = {}
        # sandbox_ids for which ANY socket has received a real snapshot/event
        self._known: OrderedDict[str, None] = OrderedDict()

        self._ref_count: int = 0
        self._closed: bool = False
        self._loop: asyncio.AbstractEventLoop | None = loop
        self._client_ping_after_s: float = _CLIENT_PING_AFTER_S
        self._pong_deadline_s: float = _PONG_DEADLINE_S
        self._final_check_reserve_s: float = _FINAL_CHECK_RESERVE_S
        self._batch_min_interval_s: float = _BATCH_MIN_INTERVAL_S
        self._batch_max_interval_s: float = _BATCH_MAX_INTERVAL_S
        # The batches of waiters read together, per read query.
        self._slots: Dict[_SlotKey, List[_BatchSlot]] = {}
        # The plain-read batches (one sandbox each), by key and identity.
        self._plain_slots: Dict[Tuple[_SlotKey, str], _BatchSlot] = {}
        # Confirming reads collecting, by (transport, socket).
        self._confirm_windows: Dict[Tuple[int, _SocketKey], _ConfirmWindow] = {}
        # A 429 or 503 holds every batch back until then.
        self._batch_paused_until: float = 0.0
        # The retry hint behind that pause: each batch resumes up to 10% of
        # it later, so a client's batches do not resume in step.
        self._batch_pause_s: float = 0.0
        # Set (and replaced) whenever a subscribe frame goes out, a
        # socket's connection closes, or routing moves subscriptions
        # (_signal_subscribes).
        self._subscribes_sent = asyncio.Event()
        self._subscribe_flush_s: float = _SUBSCRIBE_FLUSH_S
        self._stale_after_min_s: float = _STALE_AFTER_MIN_S
        self._stale_after_s: float = _STALE_AFTER_S
        self._stale_after_slow_s: float = _STALE_AFTER_SLOW_S
        self._stale_slow_after_s: float = _STALE_SLOW_AFTER_S
        self._stale_sweep_tick_s: float = _STALE_SWEEP_TICK_S
        # Unset: derived from the tick (`_stale_sweep_cap`).
        self._stale_sweep_max_ids: Optional[int] = None

        # The hub's own API transport (the SDK's, not a bare HTTP
        # client): the ticket mint and the long-poll fallback carry the same
        # identity headers and typed errors as every other request. Its own
        # instance because the hub outlives any one ``Daytona``.
        # `auth`: a JWT-configured client's project-token exchange, so the
        # ticket mint is authenticated the same way (there is no API key then).
        # `max_response_bytes` / `request_timeout`: the attaching client's cap
        # on buffered bodies and its request timeout.
        self._api = AsyncTransport(
            self._api_url,
            api_key or None,
            source=source,
            request_timeout=request_timeout,
            auth=auth,
            max_response_bytes=max_response_bytes,
        )

    @property
    def enabled(self) -> bool:
        """Whether waits ride the socket at all (config, then the environment)."""
        return self._config.enabled and not _events_disabled_env()

    # ------------------------------------------------------------------
    # Ref counting
    # ------------------------------------------------------------------

    def _attach(self) -> None:
        self._ref_count += 1

    async def _detach(self) -> None:
        self._ref_count -= 1
        if self._ref_count <= 0:
            await self._close_hub()

    async def _close_hub(self) -> None:
        if self._closed:
            return
        self._closed = True
        # The confirming reads in flight (and their requests): cancelled, and
        # waited for before the close returns.
        confirming = [
            task
            for task in (
                *(c.task for sock in self._sockets.values() for c in sock.confirms.values()),
                *(window.task for window in self._confirm_windows.values()),
            )
            if task is not None and not task.done() and task is not asyncio.current_task()
        ]
        for sock in list(self._sockets.values()):
            if sock.task is not None and not sock.task.done():
                sock.task.cancel()
            if sock.reconcile_task is not None and not sock.reconcile_task.done():
                sock.reconcile_task.cancel()
            if sock.stale_task is not None and not sock.stale_task.done():
                sock.stale_task.cancel()
            if sock.refused_retry_task is not None and not sock.refused_retry_task.done():
                sock.refused_retry_task.cancel()
            if sock.subscribe_flush_task is not None and not sock.subscribe_flush_task.done():
                sock.subscribe_flush_task.cancel()
            sock.pending_subscribe_ids.clear()
            sock.pending_unsubscribe_ids.clear()
            sock.unsubscribe_replaced_ids.clear()
            sock.refused_retry_ids.clear()
            self._drop_confirms(sock)
        for window in self._confirm_windows.values():
            if window.task is not None and not window.task.done():
                window.task.cancel()
        self._confirm_windows.clear()
        # The hub closes when its last client does.
        err = ClientClosedError()
        for waiters in self._waiters.values():
            for w in waiters:
                self._cancel_waiter_timers(w)
                if not w.future.done():
                    w.future.set_exception(err)
        self._waiters.clear()
        for sock in self._sockets.values():
            sock.waiting = 0
        self._cancel_batches()
        if confirming:
            await asyncio.gather(*confirming, return_exceptions=True)
        await self._api.close()

    def _drop_confirm(self, sock: _SocketState, sandbox_id: str) -> None:
        identity = sandbox_identity(sandbox_id)
        confirm = sock.confirms.pop(identity, None)
        if confirm is not None and confirm.task is not None and not confirm.task.done():
            confirm.task.cancel()
        sock.refuted.pop(identity, None)
        for w in self._confirm_waiters(confirm) if confirm is not None else self._waiters.get(sandbox_id, []):
            w.pending_report = None

    def _drop_confirms(self, sock: _SocketState) -> None:
        """Drop every confirmation of a socket, as ``_drop_confirm`` does one:
        the reports they were confirming are pending for no wait any more."""
        for sandbox_id in list(sock.confirms):
            self._drop_confirm(sock, sandbox_id)
        sock.refuted.clear()
        sock.repeated_at.clear()

    def _cancel_batches(self) -> None:
        for slots in self._slots.values():
            for slot in slots:
                if slot.task is not None and not slot.task.done():
                    slot.task.cancel()
                for waiter in slot.waiters:
                    waiter.read_slot = None
        self._slots.clear()
        self._plain_slots.clear()

    def _discard_closed_loop_resources(self) -> None:
        self._closed = True
        for sock in self._sockets.values():
            for task in (sock.task, sock.reconcile_task, sock.stale_task, sock.refused_retry_task):
                if task is not None and not task.done():
                    task.cancel()
            sock.task = None
            sock.reconcile_task = None
            sock.stale_task = None
            sock.refused_retry_task = None
            if sock.subscribe_flush_task is not None and not sock.subscribe_flush_task.done():
                sock.subscribe_flush_task.cancel()
            sock.subscribe_flush_task = None
            sock.ws = None
            self._clear_subscriptions(sock)
            sock.heard_at.clear()
            sock.waited_since.clear()
            sock.states.clear()
            sock.raw_states.clear()
            sock.reasons.clear()
            sock.wake_fields.clear()
            sock.versions.clear()
            sock.snapshot_pending.clear()
            sock.pending_subscribe_ids.clear()
            sock.pending_unsubscribe_ids.clear()
            sock.unsubscribe_replaced_ids.clear()
            sock.refused_retry_ids.clear()
        self._sockets.clear()
        for waiters in self._waiters.values():
            for waiter in waiters:
                self._cancel_waiter_timers(waiter)
                if not waiter.future.done():
                    waiter.future.cancel()
        self._waiters.clear()
        self._cancel_batches()
        self._loop = None

    def _cancel_waiter_timers(self, waiter: _Waiter) -> None:
        """Stop the waiter's final check and its batched reads."""
        task = waiter.final_check_task
        if task is not None and not task.done() and task is not asyncio.current_task():
            task.cancel()
        waiter.final_check_task = None
        self._stop_reading(waiter)

    def _waiter_still_pending(self, waiter: _Waiter) -> bool:
        return waiter in self._waiters.get(waiter.sandbox_id, []) and not waiter.future.done()

    # ------------------------------------------------------------------
    # Endpoint discovery (called by Sandbox / Daytona on mutation responses)
    # ------------------------------------------------------------------

    def learn(self, sandbox_id: str, endpoint: str, region_hint: Optional[str] = None) -> None:
        """Record a region's service endpoint; no-op if the endpoint is empty.

        The region is keyed as :meth:`_socket_key_for` keys a wait (the id's
        tag, else ``region_hint``), so a sandbox whose id carries no tag
        learns its region's endpoint too; with neither, nothing is learned."""
        if not endpoint:
            return
        _, region = self._socket_key_for(sandbox_id, region_hint)
        if region == "_" or region.strip().lower() == "local":
            return
        previous_endpoint = self._learned.get(region)
        if previous_endpoint == endpoint:
            return
        self._learned[region] = endpoint
        self._rekey_socket(region, previous_endpoint, endpoint)
        self._regroup_moved()

    def _rekey_socket(self, region: str, previous_endpoint: Optional[str], endpoint: str) -> None:
        """Upgrade a region-keyed socket to an endpoint key after discovery."""
        region_key, endpoint_key = _region_key(region), _learned_key(endpoint)
        region_sock = self._sockets.get(region_key)
        previous_key = _learned_key(previous_endpoint) if previous_endpoint is not None else None
        previous_endpoint_sock = self._sockets.get(previous_key) if previous_key is not None else None
        endpoint_sock = self._sockets.get(endpoint_key)

        if previous_key is not None:
            if previous_endpoint_sock is None:
                return  # no wait rode the previous endpoint
            destination = endpoint_sock or self._ensure_socket(endpoint_key, region)
            if previous_endpoint in self._learned.values():
                # Another region still uses the previous endpoint: only this
                # region's ids move, and that socket stays for the others.
                moving = [
                    sandbox_id
                    for sandbox_id in previous_endpoint_sock.subscriptions
                    if self._waiters.get(sandbox_id) and self._routing_region(sandbox_id) == region
                ]
                self._move_ids(previous_endpoint_sock, destination, moving)
            else:
                self._move_socket_subscriptions(
                    previous_key, previous_endpoint_sock, destination, preserve_state=False
                )
            return

        if region_sock is None:
            return  # will be endpoint-keyed on first need

        if endpoint_sock is None:
            # Simple rename: region socket becomes endpoint socket
            del self._sockets[region_key]
            region_sock.key = endpoint_key
            self._sockets[endpoint_key] = region_sock
        else:
            self._move_socket_subscriptions(region_key, region_sock, endpoint_sock, preserve_state=True)

    def _move_socket_subscriptions(
        self,
        source_key: _SocketKey,
        source: _SocketState,
        destination: _SocketState,
        *,
        preserve_state: bool,
    ) -> None:
        moved_ids = list(source.subscriptions)
        for sandbox_id in moved_ids:
            self._subscribe_id(destination, sandbox_id)
            source_version = source.versions.get(sandbox_id)
            destination_version = destination.versions.get(sandbox_id)
            if source_version is not None and (
                destination_version is None or source_version > destination_version
            ):
                destination.versions[sandbox_id] = source_version
            pending_version = source.snapshot_pending.get(sandbox_id)
            if pending_version is not None:
                destination.snapshot_pending[sandbox_id] = pending_version
            waited_since = source.waited_since.get(sandbox_id)
            if waited_since is not None:
                # The newer start of the two, as a new waiter would set it.
                destination.waited_since[sandbox_id] = max(
                    waited_since, destination.waited_since.get(sandbox_id, waited_since)
                )
            if preserve_state and source.refuted.get(sandbox_identity(sandbox_id)) == (
                source.raw_states.get(sandbox_id, ""),
                source_version if source_version is not None else -1,
            ):
                # A held report a read refuted on the source: the move drops
                # that refutation (confirmations are per socket), so the state
                # is not carried either; the destination's own snapshot
                # decides, and is confirmed again if it repeats the report.
                # Nothing older than the recorded version stays held there.
                if destination.versions.get(sandbox_id) == source_version:
                    destination.states.pop(sandbox_id, None)
                    destination.raw_states.pop(sandbox_id, None)
                    destination.reasons.pop(sandbox_id, None)
                    destination.wake_fields.pop(sandbox_id, None)
            elif preserve_state:
                source_state = source.states.get(sandbox_id)
                if source_state is not None:
                    destination.states[sandbox_id] = source_state
                source_raw_state = source.raw_states.get(sandbox_id)
                if source_raw_state is not None:
                    destination.raw_states[sandbox_id] = source_raw_state
                # The reason belongs to the state it came with: a source state
                # without one clears the destination's.
                source_reason = source.reasons.get(sandbox_id)
                if source_reason is not None:
                    destination.reasons[sandbox_id] = source_reason
                elif source_state is not None:
                    destination.reasons.pop(sandbox_id, None)
                source_wake = source.wake_fields.get(sandbox_id)
                if source_wake is not None:
                    destination.wake_fields[sandbox_id] = source_wake
                elif source_state is not None:
                    destination.wake_fields.pop(sandbox_id, None)
            if sandbox_id in source.refused_retry_ids:
                destination.refused_retry_ids.add(sandbox_id)

        self._clear_subscriptions(source)
        source.heard_at.clear()
        source.waited_since.clear()
        source.states.clear()
        source.raw_states.clear()
        source.reasons.clear()
        source.wake_fields.clear()
        source.snapshot_pending.clear()
        source.sent_at.clear()
        source.last_sent.clear()
        self._drop_confirms(source)
        self._clear_pending_subscribe_ids(source)
        source.refused_retry_ids.clear()
        if source.refused_retry_task is not None and not source.refused_retry_task.done():
            source.refused_retry_task.cancel()
        if source.task is not None and not source.task.done():
            source.task.cancel()
        if source.reconcile_task is not None and not source.reconcile_task.done():
            source.reconcile_task.cancel()
        if source.stale_task is not None and not source.stale_task.done():
            source.stale_task.cancel()
        del self._sockets[source_key]
        # Batched reads follow the waiters to their new socket's mode.
        for sandbox_id in moved_ids:
            for waiter in self._waiters.get(sandbox_id, []):
                if destination.reading:
                    self._read_waiter(waiter)
                elif not waiter.read_once:
                    self._stop_reading(waiter)
        destination.wake.set()
        # A final check waiting for its re-subscribe looks at its new socket.
        self._signal_subscribes()
        if not destination.permanent_fallback:
            self._ensure_socket_task(destination)
        if destination.ws is not None and moved_ids:
            asyncio.get_running_loop().create_task(self._send_subscribe_ids(destination, moved_ids))
        if destination.ws is not None and self._has_any_waiter_for(destination):
            # A connected destination with no waiter until now runs no sweep.
            self._ensure_stale_sweep(destination)
        if destination.refused_retry_ids and (
            destination.refused_retry_task is None or destination.refused_retry_task.done()
        ):
            destination.refused_retry_task = asyncio.get_running_loop().create_task(
                self._resubscribe_refused_batch(destination)
            )

    # ------------------------------------------------------------------
    # Service endpoint selection
    # ------------------------------------------------------------------

    def _socket_key_for(self, sandbox_id: str, region_hint: Optional[str] = None) -> Tuple[_SocketKey, str]:
        """Return (key, region) for this sandbox id.

        key is the learned service endpoint's if the region learned one, else
        the region tag's (the two kinds never alias). region is always the
        tag used in the WebSocket URL path.
        """
        region = region_of(sandbox_id)
        if region == "_" and region_hint:
            region = region_hint
        endpoint = self._learned.get(region)
        key = _learned_key(endpoint) if endpoint else _region_key(region)
        return key, region

    def _routing_region(self, sandbox_id: str) -> str:
        """The region a sandbox's waits are routed by: its id's tag, else the
        region hint they were placed with (as :meth:`_socket_key_for` keys
        them), so an untagged id finds the endpoint its region learned."""
        hint = next((w.region_hint for w in self._waiters.get(sandbox_id, []) if w.region_hint), None)
        return self._socket_key_for(sandbox_id, hint)[1]

    def _ensure_socket(self, key: _SocketKey, region: str) -> _SocketState:
        if key not in self._sockets:
            self._sockets[key] = _SocketState(key=key, region=region)
        return self._sockets[key]

    def _ensure_socket_task(self, sock: _SocketState) -> None:
        if sock.task is None or sock.task.done():
            sock.task = asyncio.get_running_loop().create_task(self._socket_loop(sock))

    def _remember_known(self, sandbox_id: str) -> None:
        self._known[sandbox_id] = None
        self._known.move_to_end(sandbox_id)
        while len(self._known) > _KNOWN_IDS_CAP:
            self._known.popitem(last=False)

    # ------------------------------------------------------------------
    # Public wait entry point
    # ------------------------------------------------------------------

    async def wait(
        self,
        sandbox_id: str,
        predicate: _Predicate,
        *,
        timeout: Optional[float] = None,
        region_hint: Optional[str] = None,
        on_observed: Optional[Callable[[WaitOutcome], None]] = None,
        confirm_held: bool = False,
        read_query: Optional[Callable[[], ReadQuery]] = None,
        reader: Optional[_Reader] = None,
    ) -> WaitOutcome:
        """Wait for a predicate on sandbox_id.

        Returns the resolving :class:`WaitOutcome`. While the waiter's socket
        is open or reconnecting, only the socket decides. A terminal state that
        is not a target, ``destroyed`` included, whether a frame reports it or
        the hub already held it, is confirmed by a confirming read shared by
        every wait on the sandbox (by identity) on the socket, batched with
        the others that fall due together (a plain read when alone:
        :meth:`_report_terminal`, :meth:`_confirm_reads`), and that read
        decides; a report it refuted decides nothing when repeated, held or
        not. With ``confirm_held``, a held target is confirmed by
        re-subscribing the id, whose snapshot decides. A
        bounded wait the event stream decides (a wait read in batches has
        none), still pending when min(15 s, budget / 4) (±10%) is left,
        re-subscribes its id once (the final check), and is read once through
        the batched reads, unheld, if this id's own answer does not arrive
        within min(the pong deadline, half the budget then left), counted
        from when the re-subscribe went out. The README's "How waits work"
        states the full rules. When the socket cannot open
        (fallback, a refused mint) or events are off, the waiter is read with
        ``GET /sandboxes/batch-wait`` together with the other waiters, held for
        ``read_query()``; a read decides like a frame, with no confirmation,
        and an id the read omits is :class:`NotFoundError`, unless the
        response says some endpoints could not be read (then it is read again
        next round). A failed batch request is a failed read of every id in
        it, never a not-found. The reads go
        through ``reader``, the waiting client's transport (the hub's own when
        none is given).
        """
        if self._closed:
            raise ClientClosedError()
        # The wait fails up front, as a read of the id would.
        refuse_unreadable_id(sandbox_id)
        start = _clock.monotonic()
        deadline = None if (timeout is None or timeout == 0) else start + timeout
        if deadline is not None and timeout is not None and timeout <= 0:
            raise _timeout_error(sandbox_id)

        loop = asyncio.get_running_loop()
        future: asyncio.Future[WaitOutcome] = loop.create_future()
        waiter = _Waiter(
            sandbox_id=sandbox_id,
            predicate=predicate,
            future=future,
            observe=on_observed,
            deadline_at=deadline,
            reader=reader,
            confirm_held=confirm_held,
            region_hint=region_hint,
        )
        waiter.read_query = read_query if read_query is not None else lambda: _default_read_query(waiter)
        self._add_waiter(waiter)

        if not self.enabled:
            self._read_waiter(waiter)
        else:
            key, region = self._socket_key_for(sandbox_id, region_hint)
            sock = self._ensure_socket(key, region)
            sock.idle_since = None
            held = (
                sock.states.get(sandbox_id)
                if sandbox_id in sock.subscriptions and sandbox_id not in sock.snapshot_pending
                else None
            )
            if held is not None and self._judge_refuted_repeat(
                sock, sandbox_id, sock.raw_states.get(sandbox_id, ""), sock.versions.get(sandbox_id, -1)
            ):
                # A held repeat of a report a read refuted decides nothing,
                # not even for a wait whose target it is: the stored read
                # judges the new wait instead, as for a frame repeating it.
                held = None
            if held is not None:
                outcome = self._held_outcome(sock, sandbox_id)
                verdict = _evaluate(predicate, outcome, sandbox_id)
                if verdict == "resolve" and not confirm_held:
                    self._remove_waiter(waiter)
                    return outcome
                if verdict == "resolve":
                    # A held target may predate the operation (a start, or a
                    # restart, which ends where it began): the snapshot of a
                    # fresh subscribe decides.
                    waiter.confirm_since = start
                    self._enqueue_subscribe_ids(sock, [sandbox_id])
                elif verdict == "reject":
                    # A held terminal state, `destroyed` included, may be
                    # provisional even when a fresh snapshot repeats it: one
                    # read decides (none for a report a read already refuted).
                    # The handle takes the report first, as it takes a live
                    # frame: a read that then fails leaves the report its outcome.
                    if not self._observe(waiter, outcome):
                        return future.result()
                    self._report_terminal(sock, sandbox_id, outcome, sock.versions.get(sandbox_id, -1))
            elif confirm_held and sandbox_id in sock.subscriptions and sandbox_id in sock.snapshot_pending:
                # A snapshot of a subscribe sent before this step is on its
                # way (the held state is hidden meanwhile): it may predate
                # the operation, so only the snapshot of a fresh subscribe, or
                # a live event, decides.
                waiter.confirm_since = start
                self._enqueue_subscribe_ids(sock, [sandbox_id])
            # The newest waiter's start: a fresh wait (a start() next to an old
            # background wait, say) gets the young schedule, not the old wait's.
            sock.waited_since[sandbox_id] = start
            if sandbox_id not in sock.subscriptions:
                self._subscribe_id(sock, sandbox_id)
                self._enqueue_subscribe_ids(sock, [sandbox_id])
            if sock.reading:
                self._read_waiter(waiter)
            if not sock.permanent_fallback:
                self._ensure_socket_task(sock)
                sock.wake.set()
                if sock.ws is not None:
                    self._ensure_stale_sweep(sock)
            if deadline is not None:
                resubscribe_after, silence = final_check_schedule(
                    deadline - start, self._final_check_reserve_s, self._pong_deadline_s, _jittered(1.0)
                )
                if resubscribe_after < deadline - start:
                    waiter.final_check_task = loop.create_task(
                        self._final_check(waiter, start + resubscribe_after, silence)
                    )

        try:
            if deadline is not None:
                return await asyncio.wait_for(future, timeout=max(0.0, deadline - _clock.monotonic()))
            return await future
        except asyncio.TimeoutError:
            self._finish_waiter(waiter)
            report = waiter.pending_report
            if report is not None:
                # The budget ran out before the confirming read decided: the
                # report itself is the outcome.
                raise _terminal_error(sandbox_id, predicate, report) from None
            raise _timeout_error(sandbox_id) from waiter.last_error
        except asyncio.CancelledError:
            self._finish_waiter(waiter)
            raise

    @staticmethod
    def _held_outcome(sock: _SocketState, sandbox_id: str) -> WaitOutcome:
        """The observation the socket holds for ``sandbox_id``: its latest frame."""
        start_pending, last_error, cause, last_error_sent = sock.wake_fields.get(
            sandbox_id, (None, None, None, False)
        )
        return WaitOutcome(
            sock.states[sandbox_id],
            sock.raw_states.get(sandbox_id, ""),
            sock.reasons.get(sandbox_id),
            version=sock.versions.get(sandbox_id),
            start_pending=start_pending,
            last_error=last_error,
            cause=cause,
            last_error_sent=last_error_sent,
        )

    def _finish_waiter(self, waiter: _Waiter) -> None:
        """Take a decided (or abandoned) waiter out of the hub."""
        self._cancel_waiter_timers(waiter)
        self._remove_waiter(waiter)
        # The socket that holds the id now: a learned endpoint may have moved
        # it since this wait registered.
        self._maybe_unsubscribe_for_id(waiter.sandbox_id)

    def _settle(self, waiter: _Waiter, outcome: WaitOutcome, verdict: _EvalResult) -> None:
        if verdict == "keep" or waiter.future.done():
            return
        self._finish_waiter(waiter)
        if verdict == "resolve":
            waiter.future.set_result(outcome)
        else:
            waiter.future.set_exception(_terminal_error(waiter.sandbox_id, waiter.predicate, outcome))

    def _find_socket_for_sandbox(self, sandbox_id: str) -> Optional[_SocketState]:
        for sock in self._sockets.values():
            if sandbox_id in sock.subscriptions:
                return sock
        return None

    # ------------------------------------------------------------------
    # Final check (client_rules.final_check)
    # ------------------------------------------------------------------

    async def _final_check(self, waiter: _Waiter, at: float, silence: float) -> None:
        await _sleep(max(0.0, at - _clock.monotonic()))
        if not self._waiter_still_pending(waiter) or waiter.read_slot is not None:
            return
        while True:
            sock = self._find_socket_for_sandbox(waiter.sandbox_id)
            if sock is None or sock.reading:
                return
            if not await self._final_check_on(waiter, sock, silence):
                return
            # The id moved to another socket after the re-subscribe went out:
            # a send or an answer there (its own watches') answers none of
            # this wait's requests. The check starts over on that socket.

    async def _final_check_on(self, waiter: _Waiter, sock: _SocketState, silence: float) -> bool:
        """One final check on ``sock``; True when the id moved to another
        socket before it decided (the caller starts over there)."""
        # Batched into the next subscribe frame with every other waiter's
        # (sent at once when the window is shorter than the flush delay); the
        # silence window starts when that frame goes out. A frame that does
        # not go out within the same window, counted from now, on a socket
        # with no open connection (it dropped and its reconnect hangs), is no
        # answer either: the one read runs then, or when the connection
        # closes later with the frame still unsent. While a connection is
        # open the delay is the client's own pacing: the check waits for the
        # send.
        queued_at = _clock.monotonic()
        send_by = queued_at + (
            silence
            if waiter.deadline_at is None
            else min(silence, max(0.0, waiter.deadline_at - queued_at) / 2)
        )
        self._enqueue_subscribe_ids(sock, [waiter.sandbox_id], within=send_by - queued_at)
        resubscribed_at = await self._subscribe_sent(waiter, queued_at, send_by)
        if resubscribed_at == "unsent":
            current = self._find_socket_for_sandbox(waiter.sandbox_id)
            if current is not None and not current.reading:
                self._read_waiter(waiter, once=True)
            return False
        if resubscribed_at is None:
            return False
        if self._find_socket_for_sandbox(waiter.sandbox_id) is not sock:
            return self._waiter_still_pending(waiter)
        if waiter.deadline_at is not None:
            silence = min(silence, max(0.0, waiter.deadline_at - resubscribed_at) / 2)
        # Only this id's own answer counts: a snapshot or a per-id NOT_FOUND
        # answering the re-subscribe. Another id's frame, a pong or a LIMIT
        # does not; a LIMIT for the id (it gets no snapshot) reads at once.
        limited = asyncio.Event()
        waiter.final_limited = limited
        if sock.limited_at.get(waiter.sandbox_id, float("-inf")) >= resubscribed_at:
            limited.set()
        refused = asyncio.ensure_future(limited.wait())
        timer = asyncio.ensure_future(_sleep(max(0.0, resubscribed_at + silence - _clock.monotonic())))
        try:
            await asyncio.wait({refused, timer}, return_when=asyncio.FIRST_COMPLETED)
        finally:
            refused.cancel()
            timer.cancel()
            waiter.final_limited = None
        if not self._waiter_still_pending(waiter) or waiter.read_slot is not None:
            return False
        if waiter.deadline_at is not None and _clock.monotonic() >= waiter.deadline_at:
            # The budget ran out with the window (its timeout may not have
            # run yet): the read would fall outside it.
            return False
        # A reconnect keeps the socket (an answer on its new connection
        # counts); a move to another socket starts the check over there.
        current = self._find_socket_for_sandbox(waiter.sandbox_id)
        if current is None or current.reading:
            return False
        if current is not sock:
            return True
        # A snapshot repeating a refuted report answers nothing: the read
        # still runs.
        answered = current.answered_at.get(waiter.sandbox_id, float("-inf")) >= resubscribed_at
        if (
            limited.is_set()
            or not answered
            or current.repeated_at.get(sandbox_identity(waiter.sandbox_id), float("-inf")) >= resubscribed_at
        ):
            self._read_waiter(waiter, once=True)
        return False

    def _final_check_refused(self, sock: _SocketState, sandbox_ids: Iterable[str]) -> None:
        """A LIMIT for ids whose final check waits for its answer: no snapshot
        will come, so each such waiter is read once now."""
        now = _clock.monotonic()
        for sandbox_id in sandbox_ids:
            sock.limited_at[sandbox_id] = now
            for waiter in self._waiters.get(sandbox_id, []):
                if waiter.final_limited is not None:
                    waiter.final_limited.set()

    async def _subscribe_sent(
        self, waiter: _Waiter, since: float, send_by: float
    ) -> Union[float, None, Literal["unsent"]]:
        """When a subscribe of the waiter's id went out on its socket at or
        after ``since``; ``"unsent"`` when none has by ``send_by`` and the
        socket has no open connection then (or when its connection closes
        later, the subscribe still unsent); ``None`` once the waiter is
        decided, its id is read in batches, or its budget runs out first."""
        while self._waiter_still_pending(waiter) and waiter.read_slot is None:
            sock = self._find_socket_for_sandbox(waiter.sandbox_id)
            if sock is None or sock.reading:
                return None
            # The budget is spent (its timeout may not have run yet): no
            # window starts, and nothing reads.
            now = _clock.monotonic()
            if waiter.deadline_at is not None and now >= waiter.deadline_at:
                return None
            sent = sock.last_sent.get(waiter.sandbox_id)
            if sent is not None and sent >= since:
                return sent
            if now >= send_by and sock.ws is None:
                return "unsent"
            # Woken by a send, a connection's close or a move
            # (_signal_subscribes), by send_by, or by the budget's end.
            signal = self._subscribes_sent
            notified = asyncio.ensure_future(signal.wait())
            until = send_by if now < send_by else None
            if waiter.deadline_at is not None:
                until = waiter.deadline_at if until is None else min(until, waiter.deadline_at)
            watched: Set[asyncio.Future[object]] = {notified, waiter.future}  # type: ignore[arg-type]
            timer: Optional[asyncio.Future[None]] = None
            if until is not None:
                timer = asyncio.ensure_future(_sleep(until - now))
                watched.add(timer)  # type: ignore[arg-type]
            try:
                await asyncio.wait(watched, return_when=asyncio.FIRST_COMPLETED)
            finally:
                notified.cancel()
                if timer is not None:
                    timer.cancel()
        return None

    def _signal_subscribes(self) -> None:
        """Wake every final check waiting for its re-subscribe to go out: a
        frame went out, a connection closed, or routing moved ids."""
        self._subscribes_sent.set()
        self._subscribes_sent = asyncio.Event()

    # ------------------------------------------------------------------
    # Batched reads (client_rules.fallback)
    # ------------------------------------------------------------------

    def _read_waiter(self, waiter: _Waiter, *, once: bool = False) -> None:
        """Read ``waiter`` with the batched reads, until it is decided (or for
        one read with ``once``: the final check's, unheld, of the sandbox as
        it is now). A waiter already read keeps its batch: the final check's
        one read stays one, whatever the socket does before its answer, and
        ends with that answer (:meth:`_end_read_once`). A waiter whose last
        seen state the server answers a held read on at once starts in the
        unheld reads, as an answer moves it there (:meth:`_observe_read`)."""
        if waiter.read_slot is not None or waiter.future.done() or self._closed:
            return
        waiter.read_once = once
        query = None if once else waiter.read_query()
        if _answered_at_once(query, waiter.last_raw or ""):
            query = None
        self._place(waiter, query)

    @staticmethod
    def _slot_cost(slot: _BatchSlot, waiter: _Waiter) -> Optional[int]:
        """The id bytes ``waiter`` adds to ``slot`` (``0`` when it already
        reads the sandbox), or ``None`` when it does not fit."""
        if sandbox_identity(waiter.sandbox_id) in slot.ids:
            return 0
        cost = len(quote(waiter.sandbox_id, safe="")) + 3
        if len(slot.ids) >= _BATCH_MAX_IDS or slot.id_bytes + cost > _BATCH_MAX_ID_BYTES:
            return None
        return cost

    @staticmethod
    def _slot_add(slot: _BatchSlot, waiter: _Waiter) -> None:
        slot.waiters.append(waiter)
        identity = sandbox_identity(waiter.sandbox_id)
        entry = slot.ids.get(identity)
        if entry is None:
            slot.ids[identity] = _SlotId(waiter.sandbox_id)
            slot.id_bytes += len(quote(waiter.sandbox_id, safe="")) + 3
        else:
            entry.waits += 1
        waiter.read_slot = slot

    def _place(self, waiter: _Waiter, query: ReadQuery) -> None:
        cost = len(quote(waiter.sandbox_id, safe="")) + 3
        if cost > _BATCH_MAX_ID_BYTES:
            self._fail_waiter(waiter, _id_too_long(waiter.sandbox_id))
            return
        reader: _Reader = waiter.reader if waiter.reader is not None else self._api
        endpoint, _ = self._socket_key_for(waiter.sandbox_id, waiter.region_hint)
        if waiter.predicate.wake_version is not None:
            # A fenced wake (a start, resume or restart that the server
            # answered with its version) is read unheld: a read held for the
            # target does not answer every state a wake can end in (`paused`
            # after a resume). Its batch-wait items carry its wake fields; one
            # that does not moves it to plain reads (``plain_reads``).
            query = None
        plain = waiter.plain_reads
        key: _SlotKey = (id(reader), endpoint, query, plain)
        slots = self._slots.setdefault(key, [])
        # A batch on the wire takes newcomers too: they join its next round,
        # which re-issues the read with them (_run_batch), so waits that
        # register at different times still share one request per query.
        # A wait on a sandbox a batch already reads joins that batch at no cost.
        identity = sandbox_identity(waiter.sandbox_id)
        found: Optional[_BatchSlot]
        if plain:
            # One slot per sandbox: found by its key, not by a scan.
            found = self._plain_slots.get((key, identity))
        else:
            found = next((slot for slot in slots if identity in slot.ids), None)
            if found is None:
                found = next((slot for slot in slots if self._slot_cost(slot, waiter) is not None), None)
        if found is None:
            found = _BatchSlot(
                key=key, reader=reader, interval=self._batch_min_interval_s, gather=waiter.read_once
            )
            slots.append(found)
            if plain:
                self._plain_slots[(key, identity)] = found
        slot = found
        self._slot_add(slot, waiter)
        slot.joined_at = _clock.monotonic()
        if slot.in_flight and self._rides_request(slot, waiter):
            # The request on the wire already carries its sandbox and is
            # answered before its budget ends: its answer reaches this wait
            # too, so it is not re-issued.
            slot.riders.append(waiter)
        elif slot.in_flight:
            slot.joined.set()
        elif slot.task is not None and not slot.task.done():
            # An idle batch whose interval grew: the newcomer pulls the next
            # round in to the minimum interval after the last one began.
            slot.joined.set()
            slot.wake.set()
        if slot.task is None or slot.task.done():
            slot.task = asyncio.get_running_loop().create_task(self._run_batch(slot))

    @staticmethod
    def _rides_request(slot: _BatchSlot, waiter: _Waiter) -> bool:
        """Whether ``waiter`` can take the answer of the request ``slot`` has
        on the wire: it carries the waiter's sandbox, has gone out, and its
        hold ends no later than the waiter's budget. That answer may predate
        the waiter's own operation, so a waiter it could mislead never rides:
        one confirming held states (``restart()``, whose steps end where the
        sandbox began), and one with a terminal state a lagging read can show
        (an operation's own failure state, such as ``started`` for a pause,
        which is also the state before it). Nor does the final check's one
        read: it reads the sandbox as it is after its re-subscribe went
        unanswered, and an answer to an earlier request may predate that."""
        if waiter.read_once or waiter.confirm_held or not waiter.predicate.terminal_states <= _IRREVERSIBLE:
            return False
        if slot.sent_at is None or sandbox_identity(waiter.sandbox_id) not in slot.asked:
            return False
        return waiter.deadline_at is None or waiter.deadline_at >= slot.sent_at + slot.hold_s

    def _regroup_moved(self) -> None:
        """After a routing move, every batch's moved waiters are placed again
        at once (:meth:`_replace_moved`), so they share their new endpoint's
        next request."""
        for slots in list(self._slots.values()):
            for slot in list(slots):
                self._replace_moved(slot)

    def _replace_moved(self, slot: _BatchSlot) -> None:
        """Before a round, place again every waiter of ``slot`` whose socket
        endpoint changed since it joined (a routing move: a learned endpoint,
        a region retry), so one request never holds sandboxes of two
        endpoints and the waits of one endpoint share its batch (Go's
        ``prepare``). The final check's one read stays where it is: it is
        never re-sent."""
        endpoint = slot.key[1]
        for waiter in list(slot.waiters):
            if waiter.read_once or waiter.future.done():
                continue
            if self._socket_key_for(waiter.sandbox_id, waiter.region_hint)[0] == endpoint:
                continue
            # With the query it was read with (one its last read may have made
            # unheld): a move changes no state, so it sends no held request.
            query = slot.key[2]
            self._stop_reading(waiter)
            self._place(waiter, query)

    def _stop_reading(self, waiter: _Waiter) -> None:
        slot = waiter.read_slot
        waiter.read_slot = None
        waiter.read_once = False
        if slot is None:
            return
        with contextlib.suppress(ValueError):
            slot.waiters.remove(waiter)
            identity = sandbox_identity(waiter.sandbox_id)
            entry = slot.ids.get(identity)
            if entry is not None:
                entry.waits -= 1
                if entry.waits <= 0:
                    # The sandbox's last wait left: its bytes are free again.
                    del slot.ids[identity]
                    slot.id_bytes -= len(quote(entry.spelling, safe="")) + 3
        if not slot.waiters:
            slots = self._slots.get(slot.key)
            if slots is not None and slot in slots:
                slots.remove(slot)
                if not slots:
                    del self._slots[slot.key]
            plain_key = (slot.key, sandbox_identity(waiter.sandbox_id))
            if slot.key[3] and self._plain_slots.get(plain_key) is slot:
                del self._plain_slots[plain_key]
            if slot.task is not None and not slot.task.done() and slot.task is not asyncio.current_task():
                slot.task.cancel()

    async def _read_round(
        self, slot: _BatchSlot, waiters: List[_Waiter], sent: List[float], spread: float
    ) -> Optional[Tuple[Dict[str, JsonObject], bool, Dict[str, DaytonaError]]]:
        """One batch-wait request for ``waiters``; ``None`` when a waiter joined
        the batch meanwhile and the request was re-issued with it: cancelled
        once the minimum interval since it went out, lengthened by the
        round's ``spread``, has passed. ``sent`` holds
        when it went out: the round starts there (``on_send``), not when it
        was scheduled, so the next round is never sent less than the interval
        after it."""

        def on_send() -> None:
            sent[0] = _clock.monotonic()
            slot.sent_at = sent[0]

        request = asyncio.ensure_future(self._batch_read(slot, waiters, on_send))
        try:
            joined = asyncio.ensure_future(slot.joined.wait())
            try:
                await asyncio.wait({request, joined}, return_when=asyncio.FIRST_COMPLETED)
            finally:
                joined.cancel()
            if request.done():
                return request.result()
            # Re-checked after each sleep: the request may have gone out (a
            # slow credential) after the mark was set, which moves it.
            while (left := sent[0] + self._batch_min_interval_s * spread - _clock.monotonic()) > 0:
                mark = asyncio.ensure_future(_sleep(left))
                try:
                    await asyncio.wait({request, mark}, return_when=asyncio.FIRST_COMPLETED)
                finally:
                    mark.cancel()
                if request.done():
                    return request.result()
            return None
        finally:
            if not request.done():
                request.cancel()
                with contextlib.suppress(asyncio.CancelledError, Exception):
                    await request
            elif not request.cancelled():
                # Its outcome is collected, also when a close cancelled this
                # round as the request failed, so asyncio never reports it as
                # never retrieved.
                request.exception()

    async def _run_batch(self, slot: _BatchSlot) -> None:
        """One batch's rounds: a read of its ids, then the next no sooner than
        its interval after this one began (1 s, growing to 2 s while none of
        its sandboxes changed, each round lengthened by 0-20%), never before a shared 429/503
        pause ends. A waiter that joins while a read is on the wire is read
        in a re-issued request, no sooner than the minimum interval after the
        read on the wire began."""
        started: Optional[float] = None
        # The read back-off (doubling from READ_RETRY_MIN_DELAY_S) and the
        # pause it asks for: at least the server's retry hint.
        backoff = 0.0
        retry_pause = 0.0
        # A retry hint counted from when its answer arrived (a monotonic
        # time): a slow failure must not spend the hint before it arrives.
        retry_not_before = 0.0
        # After an answer that arrived once the next round was already due (a
        # read held past its interval), that round's lengthening is waited
        # from the answer: it would otherwise be re-sent at once, and clients
        # refused together would renew their held reads in step.
        quiet_until = 0.0
        reissue = False
        # Jitter on the interval, drawn once per round so many clients do not
        # re-issue their batches in step.
        spread = 1.0
        # How long the first read has paused to gather waiters.
        gathered = 0.0
        while slot.waiters and not self._closed:
            due = self._batch_paused_until
            if due > _clock.monotonic():
                # Each batch resumes after the shared pause with its own spread.
                due += random.uniform(0, _RECONCILE_JITTER) * self._batch_pause_s
            gathering = False
            if started is None:
                if slot.gather and gathered < _BATCH_GATHER_MAX_S:
                    # The first read gathers the waiters that join meanwhile
                    # (at most the gather maximum of pauses in all, whatever
                    # the clock reads).
                    gather = _gather_until(slot)
                    gathering = gather > max(due, _clock.monotonic())
                    due = max(due, gather)
            elif not reissue:
                # A waiter that joined the last round is read at the minimum
                # interval (lengthened like every interval).
                joined = slot.joined.is_set()
                interval = (self._batch_min_interval_s if joined else slot.interval) * spread
                due = max(due, started + interval, started + retry_pause * spread, retry_not_before)
                if not joined:
                    due = max(due, quiet_until)
            pause = due - _clock.monotonic()
            if pause > 0:
                slot.wake.clear()
                sleeping = asyncio.ensure_future(_sleep(pause))
                woken = asyncio.ensure_future(slot.wake.wait())
                try:
                    await asyncio.wait({sleeping, woken}, return_when=asyncio.FIRST_COMPLETED)
                finally:
                    sleeping.cancel()
                    woken.cancel()
                if gathering:
                    # The whole pause, or what passed of it before a newcomer
                    # woke the batch.
                    gathered += min(pause, max(0.0, pause - (due - _clock.monotonic())))
                continue
            reissue = False
            slot.joined.clear()
            now = _clock.monotonic()
            for waiter in [w for w in slot.waiters if not w.future.done()]:
                if waiter.deadline_at is not None and waiter.deadline_at <= now:
                    # Spent: no read is sent for it.
                    error = _timeout_error(waiter.sandbox_id)
                    error.__cause__ = waiter.last_error
                    self._fail_waiter(waiter, error)
            self._replace_moved(slot)
            self._absorb_siblings(slot)
            waiters = [w for w in slot.waiters if not w.future.done()]
            if not waiters:
                break
            # When the round's request goes out (on_send); scheduled now until
            # then.
            sent = [_clock.monotonic()]
            spread = _batch_spread()
            for waiter in waiters:
                waiter.last_read_at = sent[0]
            slot.asked = {sandbox_identity(w.sandbox_id) for w in waiters}
            slot.riders = []
            remaining = [w.deadline_at - sent[0] for w in waiters if w.deadline_at is not None]
            slot.hold_s = (
                0.0
                if slot.key[2] is None
                else min([_BATCH_HOLD_MS / 1000, *(max(0.001, r) for r in remaining)])
            )
            slot.sent_at = None
            slot.in_flight = True
            try:
                try:
                    answer = await self._read_round(slot, waiters, sent, spread)
                finally:
                    slot.in_flight = False
                    slot.sent_at = None
                    started = sent[0]
                    for waiter in waiters:
                        waiter.last_read_at = started
            except asyncio.CancelledError:
                raise
            except Exception as error:
                # Only the waiters still read by this batch take its outcome:
                # one the socket took back meanwhile waits on.
                members = self._answered(slot, waiters)
                if not isinstance(error, DaytonaError):
                    # Not an SDK error (a bug, or a test double): every waiter
                    # of the batch gets it rather than waiting out its budget.
                    for waiter in members:
                        self._fail_waiter(waiter, error)
                    continue
                if not slot.key[3]:
                    # A failed batch-wait decides no fenced wake, transient or
                    # not: it reads its sandbox plainly from now on, at once.
                    for waiter in [w for w in members if w.predicate.wake_version is not None]:
                        waiter.last_error = error
                        self._read_plainly(waiter)
                    members = [w for w in members if not w.plain_reads]
                status = error.status_code
                # Every 429 from batch-wait is transient (contract
                # fallback.rule; the route never answers LIMIT_EXCEEDED); a
                # plain read follows the ordinary read retry policy.
                if retryable_read_error(error) or (status == 429 and not slot.key[3]):
                    for waiter in members:
                        waiter.last_error = error
                        if waiter.read_once:
                            # The final check's one read is not retried.
                            self._end_read_once(waiter)
                    hint = retry_after_seconds(error)
                    if hint > 0:
                        retry_not_before = _clock.monotonic() + hint
                    if status in (429, 503) and hint > 0:
                        # One pause for every batch; each resumes with its own
                        # spread on top.
                        self._batch_paused_until = max(self._batch_paused_until, _clock.monotonic() + hint)
                        self._batch_pause_s = hint
                    backoff = min(max(READ_RETRY_MIN_DELAY_S, backoff * 2), READ_RETRY_MAX_DELAY_S)
                    retry_pause = max(hint, backoff)
                    continue
                # The batch request failed for good (any answer that is not 2xx
                # and not transient): every waiter of it fails with that error
                # at once, the final check's included, never as a not-found (a
                # delete must not report ``destroyed``).
                if not slot.key[3]:
                    mark_batch_request_failure(error)
                for waiter in members:
                    self._fail_waiter(waiter, error)
                continue
            if answer is None:
                # A waiter joined: re-issue at once with it (the minimum
                # interval since this round began has passed).
                reissue = True
                continue
            found, partial, refused = answer
            backoff = retry_pause = retry_not_before = quiet_until = 0.0
            changed = False
            answered_at = _clock.monotonic()
            for waiter in self._answered(slot, waiters):
                if waiter.deadline_at is not None and answered_at >= waiter.deadline_at:
                    # An answer that arrives once the budget is spent does not
                    # decide the wait: its own timeout ends it.
                    continue
                identity = sandbox_identity(waiter.sandbox_id)
                if identity in refused:
                    # Its own item broke the contract: only this wait fails.
                    self._fail_waiter(waiter, refused[identity])
                    continue
                detail = found.get(identity)
                if detail is None and not slot.key[3] and waiter.predicate.wake_version is not None:
                    # An omitted id decides no fenced wake, whether or not
                    # some endpoints went unread: its plain read does.
                    waiter.last_error = _unread_error(waiter.sandbox_id)
                    self._read_plainly(waiter)
                    changed = True
                    continue
                if detail is None and partial:
                    # Some endpoints went unread: the id is unknown, read
                    # again next round (the final check's one read ends here).
                    # A read that was not had: the wait's timeout carries it
                    # as its cause.
                    waiter.last_error = _unread_error(waiter.sandbox_id)
                    if waiter.read_once:
                        self._end_read_once(waiter)
                    continue
                if detail is None:
                    self._fail_waiter(
                        waiter,
                        NotFoundError(
                            f"sandbox {waiter.sandbox_id} was not found",
                            status_code=404,
                            code="NOT_FOUND",
                            source="SDK",
                        ),
                    )
                    changed = True
                    continue
                if not slot.key[3] and _needs_plain_read(waiter, _read_outcome(detail)):
                    # An item without the wake's fields (an older server, or
                    # version 0): the wake is read plainly from now on, at once.
                    self._read_plainly(waiter)
                    changed = True
                    continue
                raw = str(detail.get("status") or "")
                if slot.statuses.get(waiter.sandbox_id) != raw:
                    changed = True
                slot.statuses[waiter.sandbox_id] = raw
                # A plain read is the whole sandbox, as a handle takes it.
                self._observe_read(waiter, detail, full_read=slot.key[3])
            slot.interval = (
                self._batch_min_interval_s if changed else min(slot.interval * 2, self._batch_max_interval_s)
            )
            if answered_at >= started + slot.interval * spread:
                # The read was held past the next round's due time: that
                # round waits its lengthening from this answer, so reads held
                # together (a fleet refused together) are not renewed in step.
                quiet_until = answered_at + (spread - 1.0) * slot.interval
            live = {w.sandbox_id for w in slot.waiters}
            slot.statuses = {k: v for k, v in slot.statuses.items() if k in live}

    def _read_plainly(self, waiter: _Waiter) -> None:
        """Move a fenced wake to unheld plain reads of its sandbox
        (``plain_reads``), read at once. The final check's one read stays
        one."""
        waiter.plain_reads = True
        read_once = waiter.read_once
        self._stop_reading(waiter)
        waiter.read_once = read_once
        self._place(waiter, None)

    @staticmethod
    def _answered(slot: _BatchSlot, waiters: List[_Waiter]) -> List[_Waiter]:
        """The waiters a round's outcome reaches: those it read that the batch
        still reads, and the newcomers that rode it."""
        riders = [w for w in slot.riders if not any(w is read for read in waiters)]
        return [w for w in [*waiters, *riders] if w.read_slot is slot and not w.future.done()]

    def _absorb_siblings(self, slot: _BatchSlot) -> None:
        """Fold the waiters of idle batches of the same transport and query
        into ``slot`` before it reads, up to its size, so batches that formed
        while others were full merge again. A waiter read less than the
        minimum interval ago stays where it is."""
        if slot.key[3]:
            # A plain read carries one sandbox.
            return
        now = _clock.monotonic()
        for sibling in list(self._slots.get(slot.key, [])):
            if sibling is slot or sibling.in_flight:
                continue
            for waiter in list(sibling.waiters):
                if self._slot_cost(slot, waiter) is None:
                    continue
                if waiter.last_read_at is not None and now - waiter.last_read_at < self._batch_min_interval_s:
                    continue
                read_once = waiter.read_once
                self._stop_reading(waiter)
                self._slot_add(slot, waiter)
                waiter.read_once = read_once

    async def _batch_read(
        self, slot: _BatchSlot, waiters: List[_Waiter], on_send: Optional[Callable[[], None]] = None
    ) -> Tuple[Dict[str, JsonObject], bool, Dict[str, DaytonaError]]:
        """The sandboxes a batch-wait answers, by identity
        (:func:`sandbox_identity`: the API answers with the canonical spelling
        of an id), whether an id it omits may still exist (the response left
        some endpoints unread, ``X-Daytona-Cells-Failed``, or it carries an
        item no request named), and the items that broke the contract, by
        identity."""
        remaining = [w.deadline_at - _clock.monotonic() for w in waiters if w.deadline_at is not None]
        if slot.key[3]:
            return await self._plain_read(
                slot, waiters, hold_s=min(remaining) if remaining else None, on_send=on_send
            )
        # One spelling per sandbox, whatever the number of its waits.
        ids: Dict[str, str] = {}
        for w in waiters:
            identity = sandbox_identity(w.sandbox_id)
            entry = slot.ids.get(identity)
            ids.setdefault(identity, entry.spelling if entry is not None else w.sandbox_id)
        return await self._batch_request(
            slot.reader,
            list(ids.values()),
            slot.key[2],
            hold_s=min(remaining) if remaining else None,
            on_send=on_send,
        )

    async def _plain_read(
        self,
        slot: _BatchSlot,
        waiters: List[_Waiter],
        *,
        hold_s: Optional[float],
        on_send: Optional[Callable[[], None]],
    ) -> Tuple[Dict[str, JsonObject], bool, Dict[str, DaytonaError]]:
        """A plain read of a fenced wake's sandbox (``GET /sandboxes/{id}``,
        held like a batch for the slot's query), answered as a batch is: the
        sandbox by identity, none when the API no longer finds it, or the
        contract error of its body."""
        from ._api_core import sandbox_detail_wire  # a cycle at import time

        identity = sandbox_identity(waiters[0].sandbox_id)
        entry = slot.ids.get(identity)
        spelling = entry.spelling if entry is not None else waiters[0].sandbox_id
        params: Dict[str, JsonValue] = {}
        hold_ms: Optional[int] = None
        query = slot.key[2]
        if query is not None:
            key, wire = query
            params[key] = wire
            hold_ms = _BATCH_HOLD_MS if hold_s is None else min(_BATCH_HOLD_MS, max(1, math.ceil(hold_s * 1000)))
            params["timeout_ms"] = hold_ms
        try:
            payload = await slot.reader.send(
                RequestSpec(
                    "GET",
                    f"/sandboxes/{quote(spelling, safe='')}",
                    params=params,
                    timeout=None if hold_ms is None else hold_ms / 1000 + _BATCH_READ_SLACK_S,
                    on_send=on_send,
                )
            )
        except NotFoundError:
            return {}, False, {}
        try:
            return {identity: sandbox_detail_wire(payload)}, False, {}
        except DaytonaError as error:
            return {}, False, {identity: error}

    async def _batch_request(
        self,
        reader: _Reader,
        ids: List[str],
        query: ReadQuery,
        *,
        hold_s: Optional[float] = None,
        timeout: Optional[float] = None,
        on_send: Optional[Callable[[], None]] = None,
    ) -> Tuple[Dict[str, JsonObject], bool, Dict[str, DaytonaError]]:
        """One ``GET /sandboxes/batch-wait`` of ``ids``: held for ``query``
        (at most ``hold_s``), or unheld (``None``) with ``timeout``. Returns
        what :meth:`_batch_read` does."""
        params: Dict[str, Union[str, int]] = {"ids": ",".join(ids)}
        hold_ms: Optional[int] = None
        if query is not None:
            key, wire = query
            params[key] = wire
            hold_ms = _BATCH_HOLD_MS
            if hold_s is not None:
                hold_ms = min(hold_ms, max(1, math.ceil(hold_s * 1000)))
            params["timeout_ms"] = hold_ms
        partial = False

        def on_headers(headers: Mapping[str, str]) -> None:
            nonlocal partial
            partial = bool(headers.get(_CELLS_FAILED_HEADER))

        try:
            response = await reader.send(
                RequestSpec(
                    "GET",
                    "/sandboxes/batch-wait",
                    params=params,
                    timeout=timeout if hold_ms is None else hold_ms / 1000 + _BATCH_READ_SLACK_S,
                    on_headers=on_headers,
                    on_send=on_send,
                )
            )
        except NotFoundError as error:
            # The request itself answered 404: the API (or a proxy in front
            # of it) serves no batched reads. That is a failed read of every
            # sandbox in the batch, never a missing sandbox.
            raise _batch_route_missing() from error
        payload = expect_object(response)
        items = payload.get("sandboxes")
        if not isinstance(items, list):
            raise create_error("malformed response: sandboxes must be a list", 400, "BAD_REQUEST", "SDK")
        from ._api_core import sandbox_detail_wire  # a cycle at import time

        requested = {sandbox_identity(sandbox_id) for sandbox_id in ids}
        # A requested id the SDK cannot decode may be a spelling of a sandbox
        # the API can: then any item no request named may be its answer.
        undecoded = any(_decoded_identity(sandbox_id) is None for sandbox_id in ids)
        found: Dict[str, JsonObject] = {}
        refused: Dict[str, DaytonaError] = {}
        for item in items:
            item_id = item.get("id") if isinstance(item, dict) else None
            if not isinstance(item_id, str) or not item_id:
                # No wait can tell it answers it: it is skipped, and an id the
                # answer omits may be the one it was, so none is concluded
                # missing this round.
                partial = True
                continue
            identity = sandbox_identity(item_id)
            if identity not in requested and (undecoded or _decoded_identity(item_id) is None):
                # An item no request named, in a spelling that names no
                # sandbox identity, or beside a requested id the SDK cannot
                # decode: an id the answer omits may be its other spelling, so
                # none is concluded missing this round, whether or not the
                # item itself is well formed. (When every requested id and the
                # item decode, the item is another sandbox and answers none of
                # these waits.)
                partial = True
            try:
                found[identity] = sandbox_detail_wire(item)
            except DaytonaError as error:
                refused[identity] = error
                continue
        return found, partial, refused

    def _observe_read(self, waiter: _Waiter, detail: JsonObject, *, full_read: bool = False) -> None:
        outcome = _read_outcome(detail, full_read=full_read)
        raw = outcome.raw_state
        waiter.last_raw = raw
        if not self._observe(waiter, outcome):
            return
        verdict = _evaluate(waiter.predicate, outcome, waiter.sandbox_id)
        if verdict != "keep":
            self._settle(waiter, outcome, verdict)
            return
        waiter.confirm_since = None
        if waiter.read_once:
            self._end_read_once(waiter)
            return
        query = waiter.read_query()
        if _answered_at_once(query, raw) or waiter.predicate.wake_version is not None:
            # The server would answer a read held for this query at once while
            # the sandbox stays like this: the id moves to the unheld reads,
            # so one sandbox does not turn its held batch into polling. A
            # fenced wake's reads are always unheld (``_place``).
            query = None
        slot = waiter.read_slot
        if slot is not None and slot.key[2] != query:
            # A held read follows what the waiter last saw (``wait_exact``
            # once a stop was seen ``stopping``).
            self._stop_reading(waiter)
            self._place(waiter, query)

    def _end_read_once(self, waiter: _Waiter) -> None:
        """End the final check's one read once it is answered: the wait goes
        on with batched reads if no socket can decide now, else on the
        socket."""
        self._stop_reading(waiter)
        sock = self._find_socket_for_sandbox(waiter.sandbox_id)
        if sock is not None and sock.reading:
            self._read_waiter(waiter)

    def _observe(self, waiter: _Waiter, outcome: WaitOutcome) -> bool:
        """Hand a shared observation to one wait's handle. A handle that
        cannot take it (a field that breaks the contract, or an unexpected
        error) fails only that wait, with that error, so the shared delivery
        goes on for the others; whether the wait is still waiting."""
        if waiter.observe is None:
            return True
        try:
            waiter.observe(outcome)
        except Exception as error:  # handed to that wait's caller
            self._fail_waiter(waiter, error)
            return False
        return True

    def _fail_waiter(self, waiter: _Waiter, error: BaseException) -> None:
        if waiter.future.done():
            return
        self._finish_waiter(waiter)
        waiter.future.set_exception(error)

    def _start_socket_reads(self, sock: _SocketState) -> None:
        sock.reading = True
        for sandbox_id in list(sock.subscriptions):
            for waiter in list(self._waiters.get(sandbox_id, [])):
                self._read_waiter(waiter)

    def _stop_socket_reads(self, sock: _SocketState) -> None:
        if not sock.reading or sock.permanent_fallback:
            return
        sock.reading = False
        for sandbox_id in list(sock.subscriptions):
            for waiter in self._waiters.get(sandbox_id, []):
                if not waiter.read_once:
                    self._stop_reading(waiter)

    # ------------------------------------------------------------------
    # Socket loop (one asyncio Task per socket key)
    # ------------------------------------------------------------------

    async def _socket_loop(self, sock: _SocketState) -> None:
        """One socket's lifetime: connect when a waiter needs it, run until the
        socket drops (or idles out under ``idle_close``), reconnect with
        full-jitter backoff, fall back after repeated failures."""
        while not self._closed:
            if not self._has_any_waiter_for(sock):
                sock.wake.clear()
                await sock.wake.wait()
                sock.reconnect_attempt = 0
                continue
            try:
                await self._connect_and_run(sock)
                sock.reconnect_attempt = 0
                sock.credential_refusals = 0
            except asyncio.CancelledError:
                break
            except _AuthError as exc:
                sock.credential_refusals = 0
                self._fail_socket_waiters(sock, exc.error)
                break
            except _PermanentFallbackError:
                # This base URL serves no socket: its waiters are read in
                # batches for as long as they wait.
                sock.permanent_fallback = True
                self._start_socket_reads(sock)
                break
            except _MintRefused as exc:
                # A 429 from the mint or the upgrade: not a failed connect.
                # The wait is the larger of the retry hint lengthened by
                # 0-20% and a full-jitter back-off draw; the count resets
                # only when a socket opens. The waiters are read in batches
                # meanwhile when the next mint is more than the batch minimum
                # interval away (_pause_before_connect).
                pause = _mint_refused_pause(exc.retry_after, sock.mint_refusals)
                sock.mint_refusals += 1
                await self._pause_before_connect(sock, pause)
            except _ReconnectError as exc:
                if not exc.credential_refused:
                    # Any failure that is not a credential refusal breaks the
                    # run: the counter must mean "in a row".
                    sock.credential_refusals = 0
                if exc.credential_refused:
                    # 4401: the credential behind the ticket is gone or the
                    # lease failed. A fresh ticket is the right answer to the
                    # first one — after a backoff. If the mint keeps
                    # succeeding and the socket keeps being refused, minting
                    # again as fast as the loop allows is a hot loop against
                    # the API, so tell the callers instead.
                    sock.credential_refusals += 1
                    if sock.credential_refusals >= _MAX_CREDENTIAL_REFUSALS:
                        self._fail_socket_waiters(
                            sock,
                            AuthenticationError(
                                "the credential was refused by the events socket; mint a new one and retry",
                                status_code=401,
                                code="UNAUTHORIZED",
                                source="SDK",
                            ),
                        )
                        break
                    await self._pause_before_connect(sock, _backoff(sock.credential_refusals - 1))
                    continue
                await self._after_failure(sock, exc.retry_after)
            except Exception:
                sock.credential_refusals = 0
                await self._after_failure(sock)
        sock.ws = None

    async def _after_failure(self, sock: _SocketState, retry_after: float = 0.0) -> None:
        sock.consecutive_failures += 1
        if sock.consecutive_failures >= _TRANSIENT_FAILURE_THRESHOLD:
            # The waiters are read in batches until the socket opens again,
            # tried after the fallback window (jittered, never sooner), or
            # after the server's retry hint when that is longer.
            pause = max(_fallback_retry_pause(), retry_after)
            self._start_socket_reads(sock)
            await _sleep(pause)
            sock.consecutive_failures = 0
            return
        pause = _backoff(sock.reconnect_attempt)
        sock.reconnect_attempt += 1
        if retry_after > 0:
            # The server's retry hint is a floor: only the backoff itself is
            # capped.
            pause = max(pause, retry_after)
        await self._pause_before_connect(sock, pause)

    async def _pause_before_connect(self, sock: _SocketState, pause: float) -> None:
        """Wait ``pause`` before the next connect. When that is more than the
        batch minimum interval away (a retry hint, a refused mint, the
        reconnect back-off), the socket's waiters are read in batches
        meanwhile: no wait sits idle while the next connect is far away. The
        first frame on the next socket stops those reads (``_run_ws``)."""
        if pause > self._batch_min_interval_s:
            self._start_socket_reads(sock)
        await _sleep(pause)

    async def _connect_and_run(self, sock: _SocketState) -> None:
        """Mint a ticket, open WS, resubscribe, run frame loop."""
        ticket, _ = await self._mint_ticket(sock)
        uri = _ws_url(self._api_url, sock.region)
        subprotocols = [_SUBPROTOCOL, f"{_TICKET_PROTOCOL_PREFIX}{ticket}"]

        try:
            ws = await self._connector(uri, subprotocols)
        except Exception as exc:
            hint = _upgrade_refusal(exc)
            if hint is not None:
                # The upgrade's 429 (the socket cap, claimed at the upgrade)
                # is handled as a refused mint.
                raise _MintRefused(hint) from exc
            raise
        sock.ws = ws
        # The refused-mint back-off resets only when a socket opens.
        sock.mint_refusals = 0
        self._clear_pending_subscribe_ids(sock)
        sock.last_frame_at = _clock.monotonic()
        sock.ping_sent_at = None
        # The subscribe budget is per socket: a new one starts with the full
        # burst.
        sock.subscribe_tokens = float(_SUBSCRIBE_BURST)
        sock.subscribe_tokens_at = _clock.monotonic()
        # Waits read in batches keep reading until the socket proves itself
        # with its first frame (_run_ws).
        # The failure count resets on the first frame (`_run_ws`), not here:
        # a server that answers 101 and then says nothing must still reach
        # the fallback threshold.

        # Start reconcile timer if configured
        ri = self._config.reconcile_interval
        if ri and ri > 0 and (sock.reconcile_task is None or sock.reconcile_task.done()):
            loop = asyncio.get_event_loop()
            sock.reconcile_task = loop.create_task(self._reconcile_loop(sock))
        self._ensure_stale_sweep(sock)

        # Frames are read while the resubscribe waits for the subscribe
        # budget: the answers to its first frames are handled as they arrive,
        # not after the last frame went out.
        resubscribe = asyncio.get_running_loop().create_task(self._resubscribe_all(sock))
        try:
            await self._run_ws(sock, ws)
        finally:
            # Not awaited: a cancellation of this task must not skip the
            # cleanup below. A send it still makes finds its connection gone.
            resubscribe.cancel()
            self._invalidate_socket_cache(sock)
            sock.ws = None
            self._clear_pending_subscribe_ids(sock)
            # A final check whose re-subscribe is still unsent past its window
            # reads now: no answer can come on a closed connection.
            self._signal_subscribes()
            if sock.reconcile_task is not None and not sock.reconcile_task.done():
                sock.reconcile_task.cancel()
            if sock.stale_task is not None and not sock.stale_task.done():
                sock.stale_task.cancel()
            with contextlib.suppress(Exception):
                await ws.close()

    def _invalidate_socket_cache(self, sock: _SocketState) -> None:
        # A closed socket answers none of its subscribes.
        sock.sent_at.clear()
        sock.last_sent.clear()
        sock.answered_at.clear()
        # The LIMIT refusals stay (limited_at): a final check that has not
        # handled one yet still reads at once.
        for sandbox_id in list(sock.subscriptions):
            sock.states.pop(sandbox_id, None)
            sock.raw_states.pop(sandbox_id, None)
            sock.reasons.pop(sandbox_id, None)
            sock.wake_fields.pop(sandbox_id, None)

    async def _mint_ticket(self, sock: _SocketState) -> Tuple[str, str]:
        """``POST /events/{region}/ticket``. A 404 (the API predates
        ``/events``, or the socket's region tag is malformed: neither can ever
        mint), a 501 ``WORKLOAD_PLANE_ELSEWHERE``, or a region no path segment
        can carry (blank, ``.`` or ``..``, refused before any request), selects
        the batched reads for this socket's waits only, and the socket is never
        tried again; 401/403 are the caller's auth error; a 429 is a refused
        mint, retried after its hint; anything else is a reconnect."""
        try:
            segment = _events_region_segment(sock.region)
        except BadRequestError as exc:
            # No events route can carry this region: its waiters are read in
            # batches, as for a region the API serves no socket for.
            raise _PermanentFallbackError() from exc
        path = f"/events/{segment}/ticket"
        try:
            # One 30 s budget for the whole mint, a token exchange included.
            with _request_deadline(_TICKET_MINT_SECONDS):
                data = expect_object(
                    await self._api.send(RequestSpec("POST", path, timeout=_TICKET_MINT_SECONDS))
                )
        except NotFoundError as exc:
            raise _PermanentFallbackError() from exc
        except (AuthenticationError, ForbiddenError) as exc:
            raise _AuthError(exc) from exc
        except DaytonaError as exc:
            if exc.status_code == 501 and exc.code == "WORKLOAD_PLANE_ELSEWHERE":
                # This endpoint serves no socket for the region, for good.
                raise _PermanentFallbackError() from exc
            if exc.status_code == 429:
                raise _MintRefused(retry_after_seconds(exc)) from exc
            raise _ReconnectError(
                f"ticket request failed: {exc}", retry_after=retry_after_seconds(exc)
            ) from exc
        ticket = str(data.get("ticket") or "")
        if not ticket:
            raise _ReconnectError("ticket response missing ticket field")
        return ticket, str(data.get("subprotocol") or _SUBPROTOCOL)

    def _liveness_remaining(self, sock: _SocketState) -> Optional[float]:
        """Seconds until the liveness timer of a socket with waiters fires:
        the ping after the silence window, then the pong deadline after it."""
        now = _clock.monotonic()
        if sock.ping_sent_at is not None:
            return sock.ping_sent_at + self._pong_deadline_s - now
        if self._client_ping_after_s <= 0:
            return None
        return sock.last_frame_at + self._client_ping_after_s - now

    async def _run_ws(self, sock: _SocketState, ws: _WsConn) -> None:
        """Read and dispatch frames until the socket closes. The socket stays
        open with no waiters unless ``idle_close`` says otherwise."""
        # `websockets` is a hard dependency (pyproject), so the close code is
        # always available: a 4401 is never mistaken for a transient failure.
        import websockets.exceptions as _ws_exc  # type: ignore[import-untyped]

        idle_close = self._config.idle_close
        while not self._closed:
            wait_for: Optional[float] = None
            has_waiters = self._has_any_waiter_for(sock)
            if idle_close is not None and idle_close > 0 and not has_waiters:
                if sock.idle_since is None:
                    sock.idle_since = _clock.monotonic()
                wait_for = max(0.0, sock.idle_since + idle_close - _clock.monotonic())
                if wait_for == 0.0:
                    return
            if has_waiters:
                remaining = self._liveness_remaining(sock)
                if remaining is not None:
                    if remaining <= 0 and sock.ping_sent_at is not None:
                        raise _ReconnectError("WebSocket liveness timeout")
                    wait_for = remaining if wait_for is None else min(wait_for, remaining)
            try:
                msg = (
                    await ws.recv()
                    if wait_for is None
                    else await asyncio.wait_for(ws.recv(), timeout=max(0.0, wait_for))
                )
            except asyncio.TimeoutError:
                if not self._has_any_waiter_for(sock):
                    # A timer armed for a waiter that has since left: the loop
                    # head applies `idle_close`, if any, from here.
                    continue
                remaining = self._liveness_remaining(sock)
                if remaining is None or remaining > 0:
                    continue
                if sock.ping_sent_at is not None:
                    # No frame of any kind within the pong deadline: the
                    # socket is dead. Its waiters stay registered and the
                    # next socket resubscribes them.
                    raise _ReconnectError("WebSocket liveness timeout")
                try:
                    await ws.send(_frame_json({"type": "ping"}))
                except Exception as exc:
                    raise _ReconnectError(f"WS send error: {exc}") from exc
                sock.ping_sent_at = _clock.monotonic()
                continue
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                if isinstance(exc, _ws_exc.ConnectionClosed):
                    code = getattr(getattr(exc, "rcvd", None), "code", None)
                    raise _ReconnectError(f"WS closed: {exc}", credential_refused=code == 4401) from exc
                raise _ReconnectError(f"WS recv error: {exc}") from exc

            sock.consecutive_failures = 0
            sock.credential_refusals = 0
            sock.reconnect_attempt = 0
            sock.last_frame_at = _clock.monotonic()
            sock.ping_sent_at = None
            if sock.reading:
                # The socket's first frame: it decides for its waiters again.
                self._stop_socket_reads(sock)
            try:
                # A frame nested too deeply to decode is skipped like any
                # undecodable one, never a RecursionError out of the hub.
                frame = loads_json(msg, "sandbox events frame")
            except (ValueError, TypeError, DaytonaError):
                continue
            if not isinstance(frame, dict):
                continue
            ftype = frame.get("type")

            if ftype == "ping":
                with contextlib.suppress(Exception):
                    await ws.send(_frame_json({"type": "pong"}))
                continue
            if ftype == "pong":
                continue

            if ftype in ("snapshot", "event"):
                sid = frame.get("id")
                version = frame.get("version")
                # A boolean is no version (``True`` is not version 1).
                if not isinstance(sid, str) or not isinstance(version, int) or isinstance(version, bool):
                    continue
                self._remember_known(sid)
                answered = self._answered_subscribe(sock, sid) if ftype == "snapshot" else None
                pending_version = sock.snapshot_pending.get(sid)
                # While a snapshot is pending, an event older than the state
                # held is dropped, and so is one at its version that repeats
                # it or that follows a reconnect (no state held: the snapshot
                # decides). One at its version with another status corrects it
                # (version_rule).
                if (
                    ftype == "event"
                    and pending_version is not None
                    and (
                        version < pending_version
                        or (
                            version == pending_version
                            and sock.raw_states.get(sid) in (None, str(frame.get("status") or ""))
                        )
                    )
                ):
                    continue
                if ftype == "snapshot" or pending_version is not None:
                    sock.snapshot_pending.pop(sid, None)
                if version < sock.versions.get(sid, -1):
                    if answered is not None and sid in sock.subscriptions and sid in sock.states:
                        # An older snapshot still answers the subscribe: the
                        # newer state the socket holds is current.
                        self._dispatch_state(
                            sock,
                            sid,
                            self._held_outcome(sock, sid),
                            answered=answered,
                            version=sock.versions.get(sid, -1),
                            replay=True,
                        )
                    continue
                if sid not in sock.subscriptions:
                    continue
                sock.versions[sid] = version
                sock.heard_at[sid] = _clock.monotonic()
                raw = str(frame.get("status") or "")
                decoded = sandbox_state(raw)
                sock.states[sid] = decoded
                sock.raw_states[sid] = raw
                error = frame.get("error")
                reason = error if isinstance(error, str) and error else None
                if reason is None:
                    sock.reasons.pop(sid, None)
                else:
                    sock.reasons[sid] = reason
                _, start_pending, last_error = _wake_fields(frame)
                cause = frame.get("cause") if ftype == "event" else None
                wake = (
                    start_pending,
                    last_error,
                    cause if isinstance(cause, str) and cause else None,
                    "last_error" in frame,
                )
                if wake == (None, None, None, False):
                    sock.wake_fields.pop(sid, None)
                else:
                    sock.wake_fields[sid] = wake
                self._dispatch_state(
                    sock,
                    sid,
                    WaitOutcome(
                        decoded,
                        raw,
                        reason,
                        version=version,
                        start_pending=wake[0],
                        last_error=wake[1],
                        cause=wake[2],
                        last_error_sent=wake[3],
                    ),
                    answered=answered,
                    version=version,
                )
            elif ftype == "error":
                sid = frame.get("id")
                code = frame.get("code")
                if isinstance(sid, str) and code == "NOT_FOUND":
                    # Only NOT_FOUND is ordered with the snapshots it stands
                    # in for; a per-id LIMIT or MALFORMED travels apart from
                    # them (_answered_subscribe).
                    self._answered_subscribe(sock, sid)
                elif isinstance(sid, str) and code == "LIMIT":
                    # One subscribe of the id will get no answer: drop the
                    # newest send (_refused_subscribe).
                    self._refused_subscribe(sock, sid)
                if code == "LIMIT" and sid is None:
                    self._final_check_refused(sock, list(sock.subscriptions))
                    self._retry_socket_level_limit(sock)
                    continue
                if not isinstance(sid, str):
                    continue
                if sid not in sock.subscriptions:
                    continue
                if code == "NOT_FOUND":
                    self._dispatch_not_found(sock, sid, was_known=bool(frame.get("was_known", False)))
                elif code == "LIMIT":
                    # The server refused this id and will send no snapshot
                    # for it; waiting for one is waiting forever. Retry it
                    # after a pause, which is what the frame means; a final
                    # check waiting for its answer reads at once.
                    self._final_check_refused(sock, [sid])
                    self._retry_refused(sock, sid)
                elif code == "MALFORMED":
                    # The id itself does not parse: retrying cannot help.
                    self._fail_waiters(
                        sid,
                        create_error(
                            f"the server rejected sandbox id {sid!r} as malformed",
                            400,
                            "BAD_REQUEST",
                            "SDK",
                        ),
                    )
                    # Release the optimistic local subscription too, or the
                    # next wait on this id sees it as already subscribed,
                    # sends no subscribe, and waits until its timeout.
                    self._release_subscription(sock, sid)

    # ------------------------------------------------------------------
    # Frame dispatch helpers
    # ------------------------------------------------------------------

    def _answered_subscribe(self, sock: _SocketState, sandbox_id: str) -> Optional[float]:
        """When the subscribe a snapshot (or a per-id ``NOT_FOUND``) answers
        went out.

        Per the contract's ``subscribe`` semantics, one socket sends an id's
        snapshots in the order of its subscribes, and may drop a queued
        snapshot that a newer subscribe of the same id superseded. So each
        snapshot answers a subscribe at least as recent as the oldest one
        outstanding, and pairing it with the oldest is conservative: a
        snapshot is never taken as fresher than it is; at worst a
        confirmation waits for the next one. ("Arrival order is unspecified"
        in the contract is about snapshots versus live events, which versions
        order.) The queue is per socket and cleared when the socket closes.
        Only ``NOT_FOUND`` among the errors is ordered with the snapshots, so
        only it pops the oldest. A per-id ``LIMIT`` travels apart from the
        snapshot answers and carries no order (the server can write
        subscribe #2's ``LIMIT`` before subscribe #1's queued snapshot), so
        it is no answer to pop the oldest; it drops the newest send instead
        (:meth:`_refused_subscribe`). A retried subscribe appends its own
        send time."""
        sent = sock.sent_at.get(sandbox_id)
        if not sent:
            return None
        answered = sent.popleft()
        if not sent:
            del sock.sent_at[sandbox_id]
        sock.answered_at[sandbox_id] = max(answered, sock.answered_at.get(sandbox_id, answered))
        return answered

    @staticmethod
    def _refused_subscribe(sock: _SocketState, sandbox_id: str) -> None:
        """A per-id ``LIMIT``: one subscribe of ``sandbox_id`` will get no
        answer. Which one is unknown (the refusal carries no order), so the
        newest outstanding send is dropped: every entry left is at or before
        the send its answer really answers, so an answer can only be judged
        older than it is, never newer, and refused retries do not pile up.
        While the id's subscribe is being written, that write is the newest
        send: it is recorded, and the write gets no stamp when it ends."""
        if sandbox_id in sock.writing:
            sock.refused_while_writing[sandbox_id] = sock.refused_while_writing.get(sandbox_id, 0) + 1
            return
        sent = sock.sent_at.get(sandbox_id)
        if not sent:
            return
        sent.pop()
        if not sent:
            del sock.sent_at[sandbox_id]

    def _dispatch_state(
        self,
        sock: _SocketState,
        sandbox_id: str,
        outcome: WaitOutcome,
        *,
        answered: Optional[float],
        version: int,
        replay: bool = False,
    ) -> None:
        """Resolve or reject waiters on a frame.

        A target state decides. A terminal state that is not a waiter's
        target, ``destroyed`` included, is provisional until the platform
        commits it: one read of the sandbox (batched with others due within
        the collection window, a plain read when alone), shared by every wait
        on the id, decides (:meth:`_report_terminal`); a frame repeating a report a
        read refuted decides nothing. With ``confirm_held``, a held target is
        confirmed first: the id is re-subscribed and the snapshot that answers
        that subscribe decides. ``answered`` is when the subscribe a snapshot
        answers went out (``None`` for an event); ``replay`` re-evaluates the
        state the socket holds for an older snapshot that answered a
        subscribe."""
        waiters = self._waiters.get(sandbox_id)
        if not waiters:
            return
        identity = sandbox_identity(sandbox_id)
        if sock.refuted.get(identity) == (outcome.raw_state, version):
            # The report a read refuted, repeated (a stale sweep, a final
            # check, a reconnect, another spelling of the sandbox): it decides
            # nothing; its re-reads go on.
            sock.repeated_at[identity] = _clock.monotonic()
            if not replay:
                self._judge_refuted_repeat(sock, sandbox_id, outcome.raw_state, version)
            return
        sock.repeated_at.pop(identity, None)
        current = sock.confirms.get(identity)
        if current is not None and current.key != (outcome.raw_state, version) and version >= current.key[1]:
            # The report changed (another status, a higher version): its
            # confirming reads stop. A new terminal report starts its own.
            # Versions are kept per spelling, so an older frame under another
            # spelling of the sandbox changes nothing.
            self._drop_confirm(sock, sandbox_id)
        report = False
        for w in list(waiters):
            if not replay:
                w.last_raw = outcome.raw_state or w.last_raw
                if not self._observe(w, outcome):
                    continue
            verdict = _evaluate(w.predicate, outcome, sandbox_id)
            if w.confirm_since is not None and answered is not None and answered >= w.confirm_since:
                # The snapshot of a subscribe sent since the confirmation began.
                w.confirm_since = None
                if replay and verdict != "keep" and not self._observe(w, outcome):
                    continue
                if verdict == "reject":
                    report = True
                else:
                    self._settle(w, outcome, verdict)
            elif replay:
                continue
            elif (
                w.confirm_held
                and w.confirm_since is not None
                and answered is not None
                and answered < w.confirm_since
            ):
                # A snapshot as of before this wait: it confirms nothing.
                continue
            elif verdict == "resolve":
                # A target decides at once, also while a report is being
                # confirmed.
                self._settle(w, outcome, verdict)
            elif verdict == "reject":
                report = True
        if report:
            self._report_terminal(sock, sandbox_id, outcome, version)

    # ------------------------------------------------------------------
    # Confirming reads (client_rules.confirm)
    # ------------------------------------------------------------------

    def _judge_refuted_repeat(
        self, sock: _SocketState, sandbox_id: str, raw_state: str, version: int
    ) -> bool:
        """Whether ``(raw_state, version)`` repeats the sandbox's report a
        read refuted on ``sock``. If it does, a wait that has not judged the
        latest read yet judges it now (no new read)."""
        identity = sandbox_identity(sandbox_id)
        if sock.refuted.get(identity) != (raw_state, version):
            return False
        current = sock.confirms.get(identity)
        if current is not None and (current.read is not None or current.failed is not None):
            if sandbox_id not in current.ids:
                current.ids.append(sandbox_id)
            if current.read is not None:
                self._apply_read(current, self._unjudged(current))
            else:
                self._apply_failure(current, self._unjudged(current))
            if (
                not self._read_for_fenced(sock, sandbox_id, current)
                and self._concerns_a_wait(current)
                and (current.task is None or current.task.done())
            ):
                # A wait the refuted report would end or fail depends on its
                # re-reads (a commit sends no new frame): they go on (on the
                # back-off) if they had stopped.
                current.task = asyncio.get_running_loop().create_task(
                    self._confirm_reads(sock, sandbox_id, current)
                )
        return True

    def _awaits_report(self, confirm: _Confirm) -> bool:
        """Whether a wait still waiting on ``confirm`` has the report's state
        as its target: the report was refuted, and only a re-read can show
        the platform committed it (a commit of a status the stream already
        shows sends no frame), so the back-off goes on for it."""
        return any(
            _evaluate(w.predicate, confirm.report, w.sandbox_id) == "resolve"
            for w in self._confirm_waiters(confirm)
        )

    def _concerns_a_wait(self, confirm: _Confirm) -> bool:
        """Whether the report is a target or a terminal state of a wait still
        waiting on ``confirm``: only such a wait needs its re-reads."""
        return any(
            _evaluate(w.predicate, confirm.report, w.sandbox_id) != "keep"
            for w in self._confirm_waiters(confirm)
        )

    def _report_terminal(
        self, sock: _SocketState, sandbox_id: str, report: WaitOutcome, version: int
    ) -> None:
        """Confirm a terminal report (a frame's, or a state the hub held) with
        one read of the sandbox (batched with others due within the
        collection window, a plain read when alone), shared by every wait on
        the id. A report a read already refuted decides nothing; one being
        read now waits for that read."""
        key = (report.raw_state, version)
        identity = sandbox_identity(sandbox_id)
        current = sock.confirms.get(identity)
        if current is not None and current.key == key:
            # Another spelling of the sandbox shares the reads of its report.
            if sandbox_id not in current.ids:
                current.ids.append(sandbox_id)
            if current.failed is not None:
                # The latest read failed: that failed read is the outcome for
                # the waits since, too (a fenced wait, after a failed
                # batch-wait, is read on its own).
                self._apply_failure(current, self._unjudged(current))
                self._read_for_fenced(sock, sandbox_id, current)
                return
            if current.read is not None:
                # Already read: that read decides for the waits since, too,
                # each by its own targets (a report it refuted for one wait
                # may resolve another). One it refutes for a wait that came
                # later is refuted from now on, and that wait depends on its
                # re-reads (a commit sends no new frame): they start if none
                # are under way.
                refuted = self._apply_read(current, self._unjudged(current))
                if refuted:
                    sock.refuted[identity] = key
                if self._read_for_fenced(sock, sandbox_id, current):
                    return
                if refuted and (current.task is None or current.task.done()):
                    current.task = asyncio.get_running_loop().create_task(
                        self._confirm_reads(sock, sandbox_id, current)
                    )
                return
            if current.task is not None and not current.task.done():
                self._cover(current)
                return
            # No read under way and none had (its waits all left, or every
            # client it read through refused it): the report is read again.
        if sock.refuted.get(identity) == key:
            return
        if current is not None and version < current.key[1]:
            # An older report under another spelling than the one being
            # confirmed starts no read and stops none: the newer report stands.
            return
        if current is not None and current.task is not None and not current.task.done():
            current.task.cancel()
        confirm = _Confirm(key=key, report=report, ids=[sandbox_id])
        sock.confirms[identity] = confirm
        self._cover(confirm)
        confirm.task = asyncio.get_running_loop().create_task(self._confirm_reads(sock, sandbox_id, confirm))

    def _cover(self, confirm: _Confirm) -> None:
        """Mark the waits a report is pending for: they raise it if their
        budget runs out before the confirming read decides."""
        report = confirm.report
        for w in self._confirm_waiters(confirm):
            if _evaluate(w.predicate, report, w.sandbox_id) == "reject":
                w.pending_report = report

    def _confirm_waiters(self, confirm: _Confirm) -> List[_Waiter]:
        """The waits still waiting on a confirmation, every spelling's."""
        return [w for sid in confirm.ids for w in self._waiters.get(sid, []) if not w.future.done()]

    async def _confirm_reads(
        self, sock: _SocketState, sandbox_id: str, confirm: _Confirm, *, at_once: bool = False
    ) -> None:
        """The confirming reads of one report: one at once and, while each
        read refutes the report and the stream keeps repeating it, more on a
        back-off (2 s, 4 s, 8 s, 16 s, then every 30 s, each lengthened by a
        random 0-20% and never shortened, the lengthening drawn
        once per collection window, ``_Confirm.factor``): the platform may
        commit the report after a read refuted it, and that commit sends no
        new frame. They stop when the report changes (``_drop_confirm``), a
        read decides, or the last wait the report concerns leaves. With
        ``at_once`` the first read goes out at once (a fenced wait that a
        stored batch-wait read could not decide)."""
        retry_at_once = at_once
        began = _clock.monotonic()
        while True:
            if confirm.reads > 0 and not retry_at_once:
                # Counted from when the last read's answer arrived, not from
                # when this task resumed: ids one request read stay due at the
                # same instant, so the next window gathers them again. Reads
                # restarted after they stopped count from the restart.
                answered = confirm.answered_at
                if answered is None:
                    base = _clock.monotonic()
                else:
                    base = max(answered, began)
                await _sleep(
                    max(
                        0.0, base + _confirm_reread_after(confirm.reads) * confirm.factor - _clock.monotonic()
                    )
                )
                if sock.confirms.get(sandbox_identity(sandbox_id)) is not confirm:
                    return
                if not self._concerns_a_wait(confirm):
                    # Only waits the report is neither a target nor a
                    # terminal state of remain: the stream decides them.
                    return
            waiters = self._confirm_waiters(confirm)
            if not waiters:
                return
            if not retry_at_once:
                confirm.reads += 1
            confirm.reading = True
            try:
                verdict = await self._confirm_read(sock, sandbox_id, confirm, waiters)
            finally:
                confirm.reading = False
            if verdict == "done":
                return
            # "retry": the read's own client refused it (another wait's reads),
            # or it was no read for a wait that joined after it went out.
            retry_at_once = verdict == "retry"

    def _reader_of(self, waiter: _Waiter) -> _Reader:
        return waiter.reader if waiter.reader is not None else self._api

    async def _confirm_read(
        self, sock: _SocketState, sandbox_id: str, confirm: _Confirm, waiters: List[_Waiter]
    ) -> Literal["refuted", "done", "retry"]:
        """One confirming read: ``refuted`` when some wait goes on through the
        report, ``retry`` when the read's own client refused it and other
        waits remain (read again through one of theirs), else ``done``."""
        reader = self._reader_of(waiters[0])
        try:
            detail, full_read = await self._confirm_fetch(sock, sandbox_id, reader, confirm)
        except asyncio.CancelledError:
            raise
        except _CutShort:
            # No read for the waits that joined after the request went out:
            # read again, bounded by their budgets too.
            return "retry"
        except (AuthenticationError, ForbiddenError, ClientClosedError) as error:
            # The read's own client refused it (or is closed): only the waits
            # reading through it fail; the others read through their own.
            for w in self._confirm_waiters(confirm):
                if self._reader_of(w) is reader:
                    self._fail_waiter(w, error)
            return "retry" if self._confirm_waiters(confirm) else "done"
        except Exception as error:
            # The failed read is the outcome for every wait on the id now,
            # those that joined while it was on the wire included, and for a
            # wait that joins later (``_report_terminal``).
            confirm.read, confirm.failed, confirm.judged = None, error, set()
            self._apply_failure(confirm, self._unjudged(confirm))
            if self._needs_own_read(confirm):
                # A fenced wait a failed batch-wait could not decide: it gets
                # its own plain read now (the flush sees it and reads plainly).
                return "retry"
            # A failed read decides nothing for a wait whose target is the
            # (refuted) report: its re-reads go on.
            return "refuted" if self._awaits_report(confirm) else "done"
        outcome = _read_outcome(detail, full_read=full_read)
        confirm.read, confirm.failed, confirm.judged = outcome, None, set()
        refuted = self._apply_read(confirm, self._confirm_waiters(confirm))
        identity = sandbox_identity(sandbox_id)
        if refuted and sock.confirms.get(identity) is confirm:
            sock.refuted[identity] = confirm.key
        if self._needs_own_read(confirm):
            # A fenced wait that joined after a batch-wait went out: it gets
            # its own plain read now (the flush sees it and reads plainly).
            return "retry"
        return "refuted" if refuted else "done"

    def _needs_own_read(self, confirm: _Confirm) -> bool:
        """Whether a wait on the report is left that its latest read cannot
        decide (:meth:`_fenced_unread`)."""
        return any(self._fenced_unread(w, confirm) for w in self._unjudged(confirm))

    @staticmethod
    def _fenced_unread(waiter: _Waiter, confirm: _Confirm) -> bool:
        """Whether ``waiter`` is a fenced wait the report's latest read does
        not decide: a batch-wait item (:func:`_needs_plain_read`), or a
        failed batch-wait or one that omitted the sandbox. The request kind
        decides, not its success: a failed plain read decides as before."""
        if confirm.read is not None:
            return _needs_plain_read(waiter, confirm.read)
        return confirm.failed is not None and confirm.batched and waiter.predicate.wake_version is not None

    def _read_for_fenced(self, sock: _SocketState, sandbox_id: str, confirm: _Confirm) -> bool:
        """Read the report again at once for a fenced wait a stored
        batch-wait read could not decide; whether it is read (or a read on
        the wire will be followed by one)."""
        if not self._needs_own_read(confirm):
            return False
        for w in self._unjudged(confirm):
            if self._fenced_unread(w, confirm) and _evaluate(w.predicate, confirm.report, w.sandbox_id) == "reject":
                # Its budget running out before its read decides raises the report.
                w.pending_report = confirm.report
        if confirm.task is not None and not confirm.task.done():
            if confirm.reading:
                # The read on the wire is followed by the plain one (``_confirm_read``).
                return True
            confirm.task.cancel()
        confirm.task = asyncio.get_running_loop().create_task(
            self._confirm_reads(sock, sandbox_id, confirm, at_once=True)
        )
        return True

    async def _confirm_fetch(
        self, sock: _SocketState, sandbox_id: str, reader: _Reader, reading: Optional[_Confirm] = None
    ) -> Tuple[JsonObject, bool]:
        """One confirming read of ``sandbox_id``: the sandbox and whether it
        came from a plain read. Reads that fall due within one collection
        window for the ids of one socket, through one transport, go out
        together as one unheld batch-wait request (a lone id keeps its plain
        read), first reads and back-off re-reads alike."""
        key = (id(reader), sock.key)
        window = self._confirm_windows.get(key)
        if window is None:
            window = _ConfirmWindow(reader=reader)
            self._confirm_windows[key] = window
            window.task = asyncio.get_running_loop().create_task(self._flush_confirm_window(key, window))
        future: asyncio.Future[Tuple[JsonObject, bool]] = asyncio.get_running_loop().create_future()
        confirm = sock.confirms.get(sandbox_identity(sandbox_id))
        entry = _ConfirmEntry(future, confirm)
        window.entries[sandbox_id] = entry
        if confirm is not None:
            confirm.factor = window.factor
        try:
            try:
                return await future
            finally:
                if reading is not None and future.done():
                    reading.answered_at = entry.answered_at
                    reading.batched = entry.batched
        except asyncio.CancelledError:
            if not future.done():
                future.cancel()
            raise
        except ClientTimeoutError:
            # Cut short by its bound: no read for a wait whose budget did not
            # set it (one that joined after the request went out).
            if any(
                (math.inf if w.deadline_at is None else w.deadline_at) > entry.bound_at
                for w in (
                    self._confirm_waiters(confirm)
                    if confirm is not None
                    else self._live(list(self._waiters.get(sandbox_id, [])))
                )
            ):
                raise _CutShort() from None
            raise

    def _confirm_bound(self, sandbox_id: str, confirm: Optional[_Confirm]) -> float:
        """The latest budget among the waits on ``sandbox_id`` (every spelling
        sharing its confirmation) now, a monotonic deadline (``inf``: one of
        them has none)."""
        waits = (
            self._confirm_waiters(confirm)
            if confirm is not None
            else [w for w in self._waiters.get(sandbox_id, []) if not w.future.done()]
        )
        if any(w.deadline_at is None for w in waits):
            return math.inf
        return max((w.deadline_at for w in waits if w.deadline_at is not None), default=_clock.monotonic())

    @staticmethod
    def _bound_timeout(bound_at: float) -> Optional[float]:
        """A request's timeout for a bound (``None``: the request timeout)."""
        if bound_at == math.inf:
            return None
        return max(0.001, bound_at - _clock.monotonic())

    async def _flush_confirm_window(self, key: Tuple[int, _SocketKey], window: _ConfirmWindow) -> None:
        await _sleep(_CONFIRM_WINDOW_S)
        if self._confirm_windows.get(key) is window:
            del self._confirm_windows[key]
        entries = {sid: entry for sid, entry in window.entries.items() if not entry.future.done()}
        if not entries:
            return
        # Each request is bounded by the latest budget among the waits on its
        # ids when it goes out (those that joined during the window included).
        for sandbox_id, entry in entries.items():
            entry.bound_at = self._confirm_bound(sandbox_id, entry.confirm)
        # One read per sandbox, whatever the number of spellings its waits
        # use: the answer reaches every spelling (by identity).
        spellings: Dict[str, List[str]] = {}
        for sandbox_id in entries:
            spellings.setdefault(sandbox_identity(sandbox_id), []).append(sandbox_id)

        def fenced(group: List[str]) -> bool:
            # A fenced wake the report's latest batch-wait read could not
            # decide (no wake fields, a failed request, an omitted id), or one
            # already read plainly (``plain_reads``): its sandbox is read on
            # its own. Any other fenced wake shares the batch-wait.
            for sandbox_id in group:
                confirm = entries[sandbox_id].confirm
                if confirm is not None and self._needs_own_read(confirm):
                    return True
                waiters = (
                    self._confirm_waiters(confirm)
                    if confirm is not None
                    else self._live(list(self._waiters.get(sandbox_id, [])))
                )
                if any(w.plain_reads and w.predicate.wake_version is not None for w in waiters):
                    return True
            return False

        plain = [group for group in spellings.values() if fenced(group)]
        batched = [group for group in spellings.values() if not fenced(group)]
        if len(batched) == 1:
            plain.append(batched.pop())
        requests = []
        for group in plain:
            bound_at = max(entries[sandbox_id].bound_at for sandbox_id in group)
            for sandbox_id in group:
                entries[sandbox_id].bound_at = bound_at
            requests.append(
                self._confirm_single(
                    window.reader,
                    group[0],
                    [entries[sandbox_id] for sandbox_id in group],
                    self._bound_timeout(bound_at),
                )
            )
        chunks: List[List[List[str]]] = [[]] if batched else []
        id_bytes = 0
        for group in batched:
            cost = len(quote(group[0], safe="")) + 3
            if len(chunks[-1]) >= _BATCH_MAX_IDS or (chunks[-1] and id_bytes + cost > _BATCH_MAX_ID_BYTES):
                chunks.append([])
                id_bytes = 0
            chunks[-1].append(group)
            id_bytes += cost
        for chunk in chunks:
            members = [sandbox_id for group in chunk for sandbox_id in group]
            bound_at = max(entries[sandbox_id].bound_at for sandbox_id in members)
            for sandbox_id in members:
                entries[sandbox_id].bound_at = bound_at
                entries[sandbox_id].batched = True
            requests.append(
                self._confirm_batch(
                    window.reader,
                    [group[0] for group in chunk],
                    members,
                    entries,
                    self._bound_timeout(bound_at),
                )
            )
        await asyncio.gather(*requests)

    async def _confirm_single(
        self,
        reader: _Reader,
        sandbox_id: str,
        group: List[_ConfirmEntry],
        timeout: Optional[float],
    ) -> None:
        """One plain read of a sandbox, answering every spelling's future."""
        from ._api_core import sandbox_detail_wire  # a cycle at import time

        futures = [entry.future for entry in group]
        try:
            detail = sandbox_detail_wire(
                expect_object(
                    await _while_awaited(
                        reader.send(
                            RequestSpec("GET", f"/sandboxes/{quote(sandbox_id, safe='')}", timeout=timeout)
                        ),
                        futures,
                    )
                )
            )
        except _Abandoned:
            return
        except asyncio.CancelledError:
            for future in futures:
                if not future.done():
                    future.cancel()
            raise
        except BaseException as error:  # handed to the confirming read
            _answered(group)
            for future in futures:
                if not future.done():
                    future.set_exception(error)
            return
        _answered(group)
        for future in futures:
            if not future.done():
                future.set_result((detail, True))

    async def _confirm_batch(
        self,
        reader: _Reader,
        ids: List[str],
        members: List[str],
        entries: Dict[str, _ConfirmEntry],
        timeout: Optional[float],
    ) -> None:
        """One unheld batch-wait of confirming reads. Each id is decided as
        its plain read would be: its item, or, when the answer omits it, not
        found (unknown when the answer is partial, a read that could not be
        had). A failed request is a failed read of each id, never a missing
        sandbox. ``ids`` carries one spelling per sandbox; ``members`` are
        every spelling whose read it answers (by identity)."""
        try:
            # Bounded by the latest of the waits' budgets (``timeout``), and
            # cancelled once all of them left; the answer decides only the
            # waits still waiting.
            found, partial, refused = await _while_awaited(
                self._batch_request(reader, ids, None, timeout=timeout),
                [entries[sandbox_id].future for sandbox_id in members],
            )
        except _Abandoned:
            return
        except asyncio.CancelledError:
            for sandbox_id in members:
                if not entries[sandbox_id].future.done():
                    entries[sandbox_id].future.cancel()
            raise
        except BaseException as error:  # handed to each confirming read
            mark_batch_request_failure(error)
            _answered([entries[sandbox_id] for sandbox_id in members])
            for sandbox_id in members:
                if not entries[sandbox_id].future.done():
                    entries[sandbox_id].future.set_exception(error)
            return
        _answered([entries[sandbox_id] for sandbox_id in members])
        for sandbox_id in members:
            future = entries[sandbox_id].future
            if future.done():
                continue
            identity = sandbox_identity(sandbox_id)
            detail = found.get(identity)
            if identity in refused:
                future.set_exception(refused[identity])
            elif detail is not None:
                future.set_result((detail, False))
            elif partial:
                future.set_exception(_unread_error(sandbox_id))
            else:
                future.set_exception(
                    NotFoundError(
                        f"sandbox {sandbox_id} was not found", status_code=404, code="NOT_FOUND", source="SDK"
                    )
                )

    def _unjudged(self, confirm: _Confirm) -> List[_Waiter]:
        return [w for w in self._confirm_waiters(confirm) if w not in confirm.judged]

    def _apply_failure(self, confirm: _Confirm, waiters: List[_Waiter]) -> None:
        """Each wait takes the report's failed latest read."""
        error, report = confirm.failed, confirm.report
        assert error is not None
        for w in waiters:
            if self._fenced_unread(w, confirm):
                # Left unjudged: it is read on its own (``_needs_own_read``).
                continue
            confirm.judged.add(w)
            verdict = _evaluate(w.predicate, report, w.sandbox_id)
            if _breaks_contract(error):
                # A response that breaks the contract is that error for every
                # wait sharing the read, as for any other response.
                self._fail_waiter(w, error)
            elif isinstance(error, NotFoundError) and not is_batch_request_failure(error):
                # A sandbox the read no longer finds confirms a `destroyed`
                # report (each wait takes it by its own targets); after any
                # other, it is a not-found (a delete reads it as done).
                if report.state == "destroyed" and verdict != "keep":
                    self._settle(w, report, verdict)
                else:
                    self._fail_waiter(w, error)
            elif isinstance(error, DaytonaError):
                # A read that decides nothing (a failed batch request
                # included): the report itself is the outcome, for the waits
                # it is a terminal state of (the others wait on).
                if verdict == "reject":
                    self._settle(w, report, "reject")
            else:
                self._fail_waiter(w, error)

    def _apply_read(self, confirm: _Confirm, waiters: List[_Waiter]) -> bool:
        """Each wait judges the report's latest read against its own targets;
        whether the read refuted the report for some wait (its re-reads go
        on)."""
        outcome, report = confirm.read, confirm.report
        assert outcome is not None
        outcome = _with_report_wake(outcome, report)
        refuted = False
        for w in waiters:
            if _needs_plain_read(w, outcome):
                # Left unjudged: it is read on its own (``_needs_own_read``).
                continue
            confirm.judged.add(w)
            if not self._observe(w, outcome):
                continue
            reported = _evaluate(w.predicate, report, w.sandbox_id)
            if reported != "reject":
                # The report was no terminal state for this wait; the read
                # still decides it by the wait's own predicate, as any
                # confirming read does: a target, or one of its terminal
                # states that no lag can show (:meth:`_judge`'s guard). When
                # the report is its target (a repeat of a refuted report), any
                # other read refutes it for this wait too: the re-reads go on,
                # so a commit with no new frame is still seen.
                verdict = _evaluate(w.predicate, outcome, w.sandbox_id)
                if verdict == "resolve" or (verdict == "reject" and _lag_free(outcome, report, w.predicate)):
                    self._settle(w, outcome, verdict)
                elif reported == "resolve":
                    refuted = True
                continue
            refuted = self._judge(w, outcome, report) or refuted
        return refuted

    def _judge(self, w: _Waiter, outcome: WaitOutcome, report: WaitOutcome) -> bool:
        """Decide a wait by a confirming read; whether the read refuted the
        report for it (it waits on)."""
        verdict = _evaluate(w.predicate, outcome, w.sandbox_id)
        if verdict == "resolve":
            self._settle(w, outcome, verdict)
            return False
        if verdict == "reject" and _lag_free(outcome, report, w.predicate):
            # A terminal state no lag can show, or the reported one again (an
            # operation's own failure state): the read's state and reason
            # decide.
            self._settle(w, outcome, verdict)
            return False
        w.pending_report = None
        return True

    def _live(self, waiters: List[_Waiter]) -> List[_Waiter]:
        return [w for w in waiters if not w.future.done() and w in self._waiters.get(w.sandbox_id, [])]

    def _dispatch_not_found(self, sock: _SocketState, sandbox_id: str, *, was_known: bool) -> None:
        """Handle NOT_FOUND error frame."""
        if sock.key.learned:
            # A socket of a learned endpoint: its NOT_FOUND is no answer,
            # whatever ``was_known`` says. Decided by the socket's key, not
            # the region map, so every such id is handled alike, also after
            # the first NOT_FOUND changed the map; once placed again by its
            # region tag, on its region's socket, its next NOT_FOUND is
            # decided normally.
            self._retry_region(sock, self._routing_region(sandbox_id))
            return

        # No discovered endpoint: apply was_known semantics.
        if was_known or sandbox_id in self._known:
            # Terminal with unrecorded outcome — reject target waits
            self._fail_waiters(
                sandbox_id,
                NotFoundError(
                    f"sandbox {sandbox_id} is no longer present; its final state was not retained",
                    status_code=404,
                    code="NOT_FOUND",
                    source="SDK",
                ),
            )
            self._release_subscription(sock, sandbox_id)
            return

        # Not yet visible to the socket: the batched reads decide.
        for waiter in list(self._waiters.get(sandbox_id, [])):
            self._read_waiter(waiter)
        self._release_subscription(sock, sandbox_id)

    def _retry_refused(self, sock: _SocketState, sandbox_id: str) -> None:
        """Re-subscribe an id a budget refused, after a pause."""
        if not self._waiters.get(sandbox_id):
            return
        sock.refused_retry_ids.add(sandbox_id)
        if sock.refused_retry_task is None or sock.refused_retry_task.done():
            sock.refused_retry_task = asyncio.get_running_loop().create_task(
                self._resubscribe_refused_batch(sock)
            )

    def _retry_socket_level_limit(self, sock: _SocketState) -> None:
        for sandbox_id in sock.subscriptions:
            if not self._waiters.get(sandbox_id):
                continue
            sock.refused_retry_ids.add(sandbox_id)
        if sock.refused_retry_ids and (sock.refused_retry_task is None or sock.refused_retry_task.done()):
            sock.refused_retry_task = asyncio.get_running_loop().create_task(
                self._resubscribe_refused_batch(sock)
            )

    def _enqueue_subscribe_ids(
        self, sock: _SocketState, ids: List[str], *, within: Optional[float] = None
    ) -> None:
        """Queue subscribes for ``ids``, batched into the next flush, one
        flush delay away. One that must go out ``within`` less than the flush
        delay brings the next flush forward, to now, but never sooner than
        one flush delay after the last flush: flushes stay at most one per
        flush delay, as before, so a burst of short windows starts no more
        than 20 flushes a second. The pace bounds flush starts, not frames:
        a flush sends its unsubscribe frames, then its subscribe frames
        (each split at the id and byte limits), and one that waited for the subscribe
        budget sends right after the one before it."""
        if not ids:
            return
        for sandbox_id in ids:
            if sandbox_id in sock.pending_unsubscribe_ids:
                sock.pending_unsubscribe_ids.discard(sandbox_id)
                sock.unsubscribe_replaced_ids.add(sandbox_id)
            sock.pending_subscribe_ids.add(sandbox_id)
        now = _clock.monotonic()
        due = now + self._subscribe_flush_s
        if within is not None and 0 < within < self._subscribe_flush_s:
            due = max(now, sock.last_flush_at + self._subscribe_flush_s)
        waiting = sock.subscribe_flush_task is not None and not sock.subscribe_flush_task.done()
        if waiting and sock.subscribe_flush_due <= due:
            return
        if waiting:
            # Still in its delay (the task releases its handle before it
            # sends): it has read nothing yet.
            sock.subscribe_flush_task.cancel()  # type: ignore[union-attr]
        sock.subscribe_flush_due = due
        sock.subscribe_flush_task = asyncio.get_running_loop().create_task(
            self._flush_pending_subscription_ids(sock, delay=due - now)
        )

    def _enqueue_unsubscribe_ids(
        self, sock: _SocketState, ids: List[str], held: AbstractSet[str] = frozenset()
    ) -> None:
        """Queue unsubscribes for ``ids``. ``held`` names the ids an earlier
        subscribe already sent on this socket: a pending re-subscribe of one
        (a confirmation, the final check, the stale sweep) is dropped, and the
        unsubscribe still goes out."""
        if not ids:
            return
        for sandbox_id in ids:
            replaced = sandbox_id in sock.unsubscribe_replaced_ids
            sock.unsubscribe_replaced_ids.discard(sandbox_id)
            sock.pending_subscribe_ids.discard(sandbox_id)
            # Never sent (pending, or waiting for budget), so nothing to undo —
            # unless the server holds the id from an earlier subscribe, or it
            # had replaced a pending unsubscribe for an id the server still
            # holds.
            if not replaced and sandbox_id not in held:
                continue
            sock.pending_unsubscribe_ids.add(sandbox_id)
        if sock.subscribe_flush_task is None or sock.subscribe_flush_task.done():
            sock.subscribe_flush_due = _clock.monotonic() + self._subscribe_flush_s
            sock.subscribe_flush_task = asyncio.get_running_loop().create_task(
                self._flush_pending_subscription_ids(sock)
            )

    async def _flush_pending_subscription_ids(
        self, sock: _SocketState, *, delay: Optional[float] = None
    ) -> None:
        try:
            await _sleep(self._subscribe_flush_s if delay is None else delay)
            sock.last_flush_at = _clock.monotonic()
            if self._closed:
                sock.pending_subscribe_ids.clear()
                sock.pending_unsubscribe_ids.clear()
                sock.unsubscribe_replaced_ids.clear()
                return

            subscribe_ids = [
                sandbox_id
                for sandbox_id in sock.pending_subscribe_ids
                if self._waiters.get(sandbox_id) and sandbox_id in sock.subscriptions
            ]
            # Unsubscribe every pending id this socket no longer wants: no
            # waiter, or its waiter now listens on another socket. A dropped
            # re-subscribe that had replaced an unsubscribe counts too — the
            # server still holds the id.
            resent = set(subscribe_ids)
            unsubscribe_ids = [
                sandbox_id
                for sandbox_id in sock.pending_unsubscribe_ids | sock.unsubscribe_replaced_ids
                if sandbox_id not in resent
                and not (self._waiters.get(sandbox_id) and sandbox_id in sock.subscriptions)
            ]
            sock.pending_subscribe_ids.clear()
            sock.pending_unsubscribe_ids.clear()
            sock.unsubscribe_replaced_ids.clear()
            # Release the task handle BEFORE awaiting the sends: `send()` yields
            # while the write buffer is above its high-water mark, and ids
            # enqueued meanwhile must schedule a flush of their own instead of
            # waiting on this one (which has already read the sets).
            if sock.subscribe_flush_task is asyncio.current_task():
                sock.subscribe_flush_task = None
            # The sets were read for this connection: a send still waiting
            # once a replacement opened is dropped (the replacement
            # resubscribes what it needs).
            bound = sock.ws
            if bound is None:
                return
            # The unsubscribes go first: they free the server's per-socket
            # subscription capacity the new subscribes need. The two sets are
            # disjoint, and both go through the socket's one serialized
            # sender, so no unsubscribe overtakes an earlier subscribe of
            # its id.
            async with sock.flush_send_lock:
                if unsubscribe_ids:
                    await self._send_unsubscribe_ids(sock, unsubscribe_ids, bound=bound)
                if subscribe_ids:
                    await self._send_subscribe_ids(sock, subscribe_ids, bound=bound)
        finally:
            with contextlib.suppress(RuntimeError):
                if sock.subscribe_flush_task is asyncio.current_task():
                    sock.subscribe_flush_task = None

    def _clear_pending_subscribe_ids(self, sock: _SocketState) -> None:
        if sock.subscribe_flush_task is not None and not sock.subscribe_flush_task.done():
            sock.subscribe_flush_task.cancel()
        sock.subscribe_flush_task = None
        sock.pending_subscribe_ids.clear()
        sock.pending_unsubscribe_ids.clear()
        sock.unsubscribe_replaced_ids.clear()

    async def _resubscribe_refused_batch(self, sock: _SocketState) -> None:
        await _sleep(_REFUSED_RETRY_S)
        sock.refused_retry_task = None
        if self._closed:
            sock.refused_retry_ids.clear()
            return
        retry_ids: list[str] = []
        for sandbox_id in list(sock.refused_retry_ids):
            if not self._waiters.get(sandbox_id) or sandbox_id not in sock.subscriptions:
                sock.refused_retry_ids.discard(sandbox_id)
                continue
            if len(retry_ids) >= _MAX_IDS_PER_FRAME:
                continue
            sock.refused_retry_ids.discard(sandbox_id)
            retry_ids.append(sandbox_id)
        if retry_ids and sock.ws is not None:
            await self._send_subscribe_ids(sock, retry_ids)
        for sandbox_id in list(sock.refused_retry_ids):
            if not self._waiters.get(sandbox_id) or sandbox_id not in sock.subscriptions:
                sock.refused_retry_ids.discard(sandbox_id)
        if sock.refused_retry_ids:
            sock.refused_retry_task = asyncio.get_running_loop().create_task(
                self._resubscribe_refused_batch(sock)
            )

    def _fail_waiters(self, sandbox_id: str, error: Exception) -> None:
        for w in self._pop_waiters(sandbox_id):
            self._cancel_waiter_timers(w)
            if not w.future.done():
                w.future.set_exception(error)

    def _retry_region(self, sock: _SocketState, region: str) -> None:
        """A NOT_FOUND for an id of ``region`` on ``sock``, a learned
        endpoint's socket: forget the region's endpoint if it still is that
        endpoint, and place every id of that region waited on there again by
        its region tag, on the region's own socket (a region-kind key, so it
        only ever serves that region), which subscribes them in its next
        flush (one batch). A region's socket decides its NOT_FOUND by
        ``was_known``, so this happens once. Ids of other regions sharing
        ``sock`` stay. Nothing the old socket held about a moved id goes with
        it, and a frame it sends for one later decides nothing: the id is no
        longer its subscription."""
        endpoint = self._learned.get(region)
        if endpoint is not None and self._sockets.get(_learned_key(endpoint)) is sock:
            del self._learned[region]
        moving = [
            sandbox_id
            for sandbox_id in sock.subscriptions
            if self._waiters.get(sandbox_id) and self._routing_region(sandbox_id) == region
        ]
        self._move_ids(sock, self._ensure_socket(_region_key(region), region), moving)
        self._regroup_moved()

    def _move_ids(self, source: _SocketState, destination: _SocketState, moving: List[str]) -> None:
        """Move the subscriptions ``moving`` from ``source`` to
        ``destination``: released on ``source`` (unsubscribed there, with
        nothing it held about them kept) and subscribed on ``destination`` in
        its next flush, one batch; their waiters follow the destination's
        mode (batched reads or the stream)."""
        for sandbox_id in moving:
            self._release_subscription(source, sandbox_id)
            self._subscribe_id(destination, sandbox_id)
        destination.idle_since = None
        for sandbox_id in moving:
            for waiter in self._waiters.get(sandbox_id, []):
                if destination.reading:
                    self._read_waiter(waiter)
                elif not waiter.read_once:
                    self._stop_reading(waiter)
        if not destination.permanent_fallback:
            self._ensure_socket_task(destination)
        destination.wake.set()
        # A final check waiting for its re-subscribe looks at its new socket.
        self._signal_subscribes()
        if destination.ws is not None and self._has_any_waiter_for(destination):
            self._ensure_stale_sweep(destination)
        self._enqueue_subscribe_ids(destination, moving)

    # ------------------------------------------------------------------
    # Subscribe / unsubscribe helpers
    # ------------------------------------------------------------------

    async def _send_subscribe_ids(
        self, sock: _SocketState, ids: List[str], *, bound: Optional[_WsConn] = None
    ) -> None:
        """Send subscribe frames on the connection open now (or ``bound``).
        A send that waited past a reconnect is dropped, never sent on the
        replacement: the replacement resubscribes its ids itself."""
        bound = sock.ws if bound is None else bound
        if bound is None or sock.ws is not bound:
            return
        now = _clock.monotonic()
        for sandbox_id in ids:
            sock.snapshot_pending[sandbox_id] = sock.versions.get(sandbox_id, -1)
            sock.heard_at[sandbox_id] = now
        entries: List[object] = [{"id": sid, "known": sid in self._known} for sid in ids]
        # One send at a time per socket, in the order they were asked for: a
        # subscribe waiting for budget is not overtaken by a later unsubscribe
        # of the same id (which would leave the server subscribed), and
        # budget reservations go out in order.
        async with sock.send_lock:
            for chunk in _frame_chunks(entries, "subscribe"):
                await self._take_subscribe_budget(sock, len(chunk))
                ws = sock.ws
                if ws is None or ws is not bound:
                    return
                # An id whose waits all left while this send waited for budget
                # is no longer subscribed: it is not sent (that would leave the
                # server subscribed) nor stamped.
                chunk = [entry for entry in chunk if entry["id"] in sock.subscriptions]  # type: ignore[index]
                if not chunk:
                    continue
                written = False
                began = _clock.monotonic()
                sock.writing = {entry["id"] for entry in chunk}  # type: ignore[index]
                sock.released_while_writing = set()
                sock.refused_while_writing = {}
                try:
                    with contextlib.suppress(Exception):
                        await ws.send(_frame_json({"type": "subscribe", "ids": chunk}))
                        written = True
                    released = sock.released_while_writing
                    refused = sock.refused_while_writing
                finally:
                    sock.writing, sock.released_while_writing, sock.refused_while_writing = set(), set(), {}
                if not written:
                    # The connection failed; its replacement resubscribes.
                    continue
                # Recorded once the frame is written: a write that waited
                # (back-pressure) must not start a final check's silence
                # window before the re-subscribe went out. A snapshot read
                # meanwhile pairs with an older send, which only delays a
                # confirmation.
                sent = _clock.monotonic()
                for entry in chunk:
                    sandbox_id = entry["id"]  # type: ignore[index]
                    if sandbox_id in released:
                        # Its last wait left during the write. With no wait
                        # now, nothing pairs; a wait that subscribed again
                        # meanwhile is not answered by this frame's send
                        # time: the frame keeps its place in the pairing,
                        # stamped when its write began, before that wait,
                        # and is not that wait's subscribe (last_sent).
                        if sandbox_id in sock.subscriptions:
                            sock.sent_at.setdefault(sandbox_id, deque()).append(began)
                        continue
                    sock.last_sent[sandbox_id] = sent
                    times = refused.get(sandbox_id, 0)
                    if times:
                        # Refused (LIMIT) while it was being written: this
                        # send gets no answer and no stamp; any further
                        # refusal drops the next newest. The refusal counts
                        # as answering this send (a final check reads at once).
                        for _ in range(times - 1):
                            self._refused_subscribe(sock, sandbox_id)
                        sock.limited_at[sandbox_id] = max(sock.limited_at.get(sandbox_id, sent), sent)
                        continue
                    # Paired with its answer in _answered_subscribe.
                    sock.sent_at.setdefault(sandbox_id, deque()).append(sent)
                self._signal_subscribes()

    async def _take_subscribe_budget(self, sock: _SocketState, count: int) -> None:
        """Wait until the socket's subscribe budget (the server's ids per
        second, with its burst) covers ``count`` ids, then spend it."""
        now = _clock.monotonic()
        sock.subscribe_tokens = min(
            float(_SUBSCRIBE_BURST),
            sock.subscribe_tokens + (now - sock.subscribe_tokens_at) * _SUBSCRIBE_IDS_PER_S,
        )
        sock.subscribe_tokens_at = now
        sock.subscribe_tokens -= count
        if sock.subscribe_tokens < 0:
            await _sleep(-sock.subscribe_tokens / _SUBSCRIBE_IDS_PER_S)

    async def _send_unsubscribe_ids(
        self, sock: _SocketState, ids: List[str], *, bound: Optional[_WsConn] = None
    ) -> None:
        """Send unsubscribe frames on the connection open now (or ``bound``).
        One queued for a connection that closed meanwhile is dropped: sent on
        the replacement it would remove a subscription the replacement
        made."""
        bound = sock.ws if bound is None else bound
        if bound is None:
            return
        async with sock.send_lock:
            for chunk in _frame_chunks(list[object](ids), "unsubscribe"):
                ws = sock.ws
                if ws is None or ws is not bound:
                    return
                with contextlib.suppress(Exception):
                    await ws.send(_frame_json({"type": "unsubscribe", "ids": chunk}))

    async def _resubscribe_all(self, sock: _SocketState) -> None:
        """Send subscribe frames for every id that still has a live waiter."""
        ids = [sid for sid in sock.subscriptions if self._waiters.get(sid)]
        if ids:
            await self._send_subscribe_ids(sock, ids)

    def _maybe_unsubscribe_for_id(self, sandbox_id: str) -> None:
        for sock in self._sockets.values():
            if sandbox_id in sock.subscriptions:
                self._maybe_unsubscribe(sock, sandbox_id)
                break

    def _maybe_unsubscribe(self, sock: _SocketState, sandbox_id: str) -> None:
        """Unsubscribe sandbox_id if no more waiters for it."""
        if self._waiters.get(sandbox_id):
            return  # still has waiters
        self._release_subscription(sock, sandbox_id)

    def _release_subscription(self, sock: _SocketState, sandbox_id: str) -> None:
        # A subscribe of the id went out on this connection, or is being
        # written: the server holds it (a send still waiting for budget is
        # dropped instead, and sends nothing to undo).
        held = {sandbox_id} if sandbox_id in sock.last_sent or sandbox_id in sock.writing else set()
        if sandbox_id in sock.writing:
            sock.released_while_writing.add(sandbox_id)
        self._unsubscribe_id(sock, sandbox_id)
        sock.heard_at.pop(sandbox_id, None)
        sock.waited_since.pop(sandbox_id, None)
        sock.states.pop(sandbox_id, None)
        sock.raw_states.pop(sandbox_id, None)
        sock.reasons.pop(sandbox_id, None)
        sock.wake_fields.pop(sandbox_id, None)
        sock.versions.pop(sandbox_id, None)
        sock.snapshot_pending.pop(sandbox_id, None)
        sock.sent_at.pop(sandbox_id, None)
        sock.last_sent.pop(sandbox_id, None)
        sock.answered_at.pop(sandbox_id, None)
        sock.limited_at.pop(sandbox_id, None)
        identity = sandbox_identity(sandbox_id)
        confirm = sock.confirms.get(identity)
        if confirm is not None and sandbox_id in confirm.ids:
            # The spelling's waits leave this socket's confirmation (a move
            # takes them elsewhere): its report is pending for them no more,
            # as when _drop_confirm drops it; the socket they move to decides.
            for w in self._waiters.get(sandbox_id, []):
                w.pending_report = None
            confirm.ids.remove(sandbox_id)
        if confirm is None or not confirm.ids:
            # The sandbox's last spelling on this socket left: its report goes.
            sock.refuted.pop(identity, None)
            sock.repeated_at.pop(identity, None)
            sock.confirms.pop(identity, None)
            if confirm is not None and confirm.task is not None and not confirm.task.done():
                confirm.task.cancel()
        sock.refused_retry_ids.discard(sandbox_id)
        self._enqueue_unsubscribe_ids(sock, [sandbox_id], held)
        if not self._has_any_waiter_for(sock):
            sock.idle_since = _clock.monotonic()

    # ------------------------------------------------------------------
    # Reconcile timer
    # ------------------------------------------------------------------

    async def _reconcile_loop(self, sock: _SocketState) -> None:
        interval = self._config.reconcile_interval or 60.0
        while not self._closed:
            delay = _jittered(interval)
            await _sleep(delay)
            if sock.ws is not None:
                await self._resubscribe_all(sock)

    def _ensure_stale_sweep(self, sock: _SocketState) -> None:
        """Run the stale sweep on a connected socket; it stops by itself once
        the socket has no waiter, and a new waiter starts it again."""
        if self._stale_sweep_tick_s > 0 and (sock.stale_task is None or sock.stale_task.done()):
            sock.stale_task = asyncio.get_running_loop().create_task(self._stale_resubscribe_loop(sock))

    def _stale_sweep_cap(self) -> int:
        """Ids one tick re-subscribes at most: the rate cap over this tick."""
        if self._stale_sweep_max_ids is not None:
            return self._stale_sweep_max_ids
        return max(1, int(_STALE_SWEEP_IDS_PER_S * self._stale_sweep_tick_s))

    def _is_stale(self, sock: _SocketState, sandbox_id: str, now: float) -> bool:
        """Whether ``sandbox_id`` should be asked again: it has heard nothing
        for its stale threshold (half its wait's age, ``_stale_after_min_s``
        up to the ceiling; the ceiling when the wait's start is unknown), and
        no answer to a recent subscribe of it is still outstanding.

        The ceiling is ``_stale_after_s``, or ``_stale_after_slow_s`` once the
        wait is older than ``_stale_slow_after_s``. It is per id: one id's
        events say nothing about whether another id's event went missing."""
        heard = sock.heard_at.get(sandbox_id, 0.0)
        if sandbox_id in sock.snapshot_pending and heard > now - self._stale_after_s:
            # Its subscribe went out recently and the answer is still due:
            # asking again would only add load where the server is slowest.
            return False
        since = sock.waited_since.get(sandbox_id)
        high = (
            self._stale_after_slow_s
            if since is not None and now - since > self._stale_slow_after_s
            else self._stale_after_s
        )
        threshold = high if since is None else min(high, max(self._stale_after_min_s, (now - since) / 2))
        return heard <= now - threshold

    async def _stale_resubscribe_loop(self, sock: _SocketState) -> None:
        """Re-subscribe every waited-on id that has heard nothing for its
        stale threshold (:meth:`_is_stale`).

        A wait whose transition event never arrives would otherwise end only
        at the reconcile timer. The frame path pays one dict store; a tick
        scans the subscriptions and sends nothing while every id is fresh.
        """
        while not self._closed:
            await _sleep(_jittered(self._stale_sweep_tick_s))
            if not self._has_any_waiter_for(sock):
                return
            if sock.ws is None:
                continue
            heard_at = sock.heard_at
            now = _clock.monotonic()
            if not any(self._is_stale(sock, sid, now) for sid in sock.subscriptions):
                continue
            # Under the flush lock, so a flush's unsubscribe of an id that
            # leaves meanwhile cannot overtake this subscribe of it.
            async with sock.flush_send_lock:
                pending = sock.pending_subscribe_ids
                refused = sock.refused_retry_ids
                # Ids already queued for a subscribe, or for the refused
                # (LIMIT) retry, are asked again by those paths.
                stale = [
                    sid
                    for sid in sock.subscriptions
                    if sid not in pending
                    and sid not in refused
                    and self._is_stale(sock, sid, now)
                    and self._waiters.get(sid)
                ]
                max_ids = self._stale_sweep_cap()
                if len(stale) > max_ids:
                    stale.sort(key=lambda sid: heard_at.get(sid, 0.0))
                    del stale[max_ids:]
                if stale and sock.ws is not None:
                    await self._send_subscribe_ids(sock, stale)

    # ------------------------------------------------------------------
    # Auth-error helpers
    # ------------------------------------------------------------------

    def _fail_socket_waiters(self, sock: _SocketState, error: Exception) -> None:
        """Fail all waiters that belong to this socket."""
        for sid in list(sock.subscriptions):
            for w in self._pop_waiters(sid):
                self._cancel_waiter_timers(w)
                if not w.future.done():
                    w.future.set_exception(error)
        self._clear_subscriptions(sock)
        sock.heard_at.clear()
        sock.waited_since.clear()
        sock.states.clear()
        sock.raw_states.clear()
        sock.reasons.clear()
        sock.wake_fields.clear()
        sock.versions.clear()
        sock.snapshot_pending.clear()
        sock.sent_at.clear()
        sock.last_sent.clear()
        # The per-id answer state and the confirmations go too, as in
        # TypeScript: a wait after recovery is not judged by a stale
        # refutation.
        sock.answered_at.clear()
        sock.limited_at.clear()
        self._drop_confirms(sock)
        self._clear_pending_subscribe_ids(sock)
        sock.refused_retry_ids.clear()

    # ------------------------------------------------------------------
    # Utility
    # ------------------------------------------------------------------

    def _has_any_waiter_for(self, sock: _SocketState) -> bool:
        return sock.waiting > 0

    # The live-waiter count of each socket (``_SocketState.waiting``) follows
    # every change of its subscriptions and of the waiters of an id.

    def _subscribe_id(self, sock: _SocketState, sandbox_id: str) -> None:
        if sandbox_id not in sock.subscriptions:
            sock.subscriptions.add(sandbox_id)
            if self._waiters.get(sandbox_id):
                sock.waiting += 1

    def _unsubscribe_id(self, sock: _SocketState, sandbox_id: str) -> None:
        if sandbox_id in sock.subscriptions:
            sock.subscriptions.discard(sandbox_id)
            if self._waiters.get(sandbox_id):
                sock.waiting -= 1

    @staticmethod
    def _clear_subscriptions(sock: _SocketState) -> None:
        sock.subscriptions.clear()
        sock.waiting = 0

    def _add_waiter(self, waiter: _Waiter) -> None:
        waiters = self._waiters.setdefault(waiter.sandbox_id, [])
        waiters.append(waiter)
        if len(waiters) == 1:
            self._count_waiting(waiter.sandbox_id, 1)

    def _remove_waiter(self, waiter: _Waiter) -> None:
        if _remove_waiter(self._waiters, waiter) and waiter.sandbox_id not in self._waiters:
            self._count_waiting(waiter.sandbox_id, -1)

    def _pop_waiters(self, sandbox_id: str) -> List[_Waiter]:
        waiters = self._waiters.pop(sandbox_id, [])
        if waiters:
            self._count_waiting(sandbox_id, -1)
        return list(waiters)

    def _count_waiting(self, sandbox_id: str, delta: int) -> None:
        """The id gained its first waiter (``delta`` 1) or lost its last
        (-1): every socket that subscribes it counts that."""
        for sock in self._sockets.values():
            if sandbox_id in sock.subscriptions:
                sock.waiting += delta


# ---------------------------------------------------------------------------
# Waiter utilities
# ---------------------------------------------------------------------------


def _not_a_sandbox_id(sandbox_id: str, kind: str) -> DaytonaError:
    return create_error(f"{sandbox_id!r} is a {kind} id, not a sandbox id", 400, "BAD_REQUEST", "SDK")


class _Abandoned(Exception):
    """Every wait a request was made for left before it answered."""


_T = TypeVar("_T")


async def _while_awaited(
    request: Awaitable[_T], futures: List[asyncio.Future[Tuple[JsonObject, bool]]]
) -> _T:
    """Run ``request`` while some of ``futures`` (the waits it answers) is
    still pending; once all of them are done (their waits left), it is
    cancelled and :class:`_Abandoned` raised."""
    task = asyncio.ensure_future(request)
    abandoned = False

    def check(_future: object = None) -> None:
        nonlocal abandoned
        if all(future.done() for future in futures) and not task.done():
            abandoned = True
            task.cancel()

    for future in futures:
        future.add_done_callback(check)
    check()
    try:
        return await task
    except asyncio.CancelledError:
        if abandoned:
            raise _Abandoned() from None
        raise
    finally:
        for future in futures:
            future.remove_done_callback(check)
        if not task.done():
            task.cancel()


def _unread_error(sandbox_id: str) -> DaytonaError:
    """The failed read of a sandbox a partial batch answer omitted."""
    return create_error(
        f"sandbox {sandbox_id} was not read: some endpoints went unread", 503, "SERVICE_UNAVAILABLE", "SDK"
    )


def _id_too_long(sandbox_id: str) -> DaytonaError:
    cost = len(quote(sandbox_id, safe=""))
    return create_error(
        f"sandbox id is too long to read: {cost} encoded bytes, at most {_BATCH_MAX_ID_BYTES - 3}",
        400,
        "BAD_REQUEST",
        "SDK",
    )


def _timeout_error(sandbox_id: str) -> RequestTimeoutError:
    return RequestTimeoutError(
        f"sandbox {sandbox_id} did not reach the requested state before timeout",
        status_code=408,
        code="REQUEST_TIMEOUT",
        source="SDK",
    )


def _default_read_query(waiter: _Waiter) -> ReadQuery:
    """What a batched read holds for when the caller names nothing: the
    predicate's one target, given the wire status the waiter last saw."""
    wire = _predicate_fallback_wait_state(waiter.predicate)
    if wire is None:
        return None
    return wait_query_key(wire, waiter.predicate.terminal_states, waiter.last_raw), wire


def _remove_waiter(waiters: Dict[str, List[_Waiter]], w: _Waiter) -> bool:
    """Take ``w`` out of ``waiters``; True when it was there."""
    lst = waiters.get(w.sandbox_id)
    if lst is None:
        return False
    try:
        lst.remove(w)
    except ValueError:
        return False
    if not lst:
        del waiters[w.sandbox_id]
    return True


# ---------------------------------------------------------------------------
# Process-wide hub registry
# ---------------------------------------------------------------------------

_HUB_REGISTRY: WeakValueDictionary[Tuple[int, Tuple[object, ...]], WaitHub] = WeakValueDictionary()


def _hub_identity(
    api_url: str,
    api_key: str,
    target: Optional[str],
    config: Optional[SandboxEventsConfig],
    max_response_bytes: int = DEFAULT_MAX_RESPONSE_BYTES,
    request_timeout: Optional[float] = None,
) -> Tuple[object, ...]:
    """What a shared hub is keyed on: clients that differ in any of it (their
    body cap, or the request timeout the hub's transport and token exchange
    copy) get their own hub, so each client's limits apply to its hub's
    requests."""
    effective = config if config is not None else SandboxEventsConfig()
    return (
        _normalize_hub_url_identity(api_url),
        api_key,
        (target or "").lower(),
        effective.enabled,
        effective.reconcile_interval,
        effective.idle_close,
        max_response_bytes,
        request_timeout,
    )


def attach_hub(
    api_url: str,
    api_key: str,
    target: Optional[str],
    *,
    shared: bool,
    source: str,
    config: Optional[SandboxEventsConfig],
    connector: Optional[Callable[[str, List[str]], Awaitable[_WsConn]]] = None,
    auth: Optional[ProjectTokenAuth] = None,
    identity: Optional[str] = None,
    max_response_bytes: int = DEFAULT_MAX_RESPONSE_BYTES,
    request_timeout: Optional[float] = None,
) -> WaitHub:
    if request_timeout is None and auth is not None:
        request_timeout = auth._request_timeout
    key: Optional[Tuple[int, Tuple[object, ...]]] = None
    running_loop: asyncio.AbstractEventLoop | None = None
    if shared:
        try:
            running_loop = asyncio.get_running_loop()
            key = (
                id(running_loop),
                _hub_identity(
                    api_url,
                    identity or api_key,
                    target,
                    config,
                    max_response_bytes,
                    request_timeout,
                ),
            )
        except RuntimeError:
            key = None
    else:
        try:
            running_loop = asyncio.get_running_loop()
        except RuntimeError:
            running_loop = None
    if key is not None:
        existing = _HUB_REGISTRY.get(key)
        if existing is not None and not existing._closed:
            existing._attach()
            return existing
    hub_auth = (
        ProjectTokenAuth(
            api_url=auth._api_url,
            jwt_token=auth._jwt_token,
            project_id=auth._project_id,
            source=source,
            otel=auth._otel,
            request_timeout=auth._request_timeout,
            max_response_bytes=max_response_bytes,
        )
        if auth is not None
        else None
    )
    hub = WaitHub(
        api_url,
        api_key,
        source=source,
        config=config,
        connector=connector,
        loop=running_loop,
        auth=hub_auth,
        max_response_bytes=max_response_bytes,
        request_timeout=request_timeout,
    )
    hub._attach()
    if key is not None:
        _HUB_REGISTRY[key] = hub
    return hub


async def detach_hub(
    hub: WaitHub,
    api_url: str,
    api_key: str,
    target: Optional[str],
    *,
    shared: bool,
) -> None:
    await hub._detach()
    if hub._closed and shared:
        loop_id = id(asyncio.get_running_loop())
        for key, registered in list(_HUB_REGISTRY.items()):
            if key[0] == loop_id and registered is hub:
                del _HUB_REGISTRY[key]
                break
