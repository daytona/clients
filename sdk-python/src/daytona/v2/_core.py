# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import base64
import collections.abc
import functools
import json
import math
import re
import types
import typing
from collections.abc import Callable
from dataclasses import dataclass, field, fields
from datetime import date, datetime, timezone
from enum import Enum
from typing import (
    AsyncIterable,
    AsyncIterator,
    Dict,
    Final,
    Iterable,
    Iterator,
    List,
    Mapping,
    Optional,
    Sequence,
    Tuple,
    TypeGuard,
    TypeVar,
    Union,
    get_args,
)
from urllib.parse import quote, unquote, urlsplit

import httpx
from pydantic import BaseModel, ValidationError

from ._gen.api import ImageBuild as ImageBuildWire
from ._gen.api import ImageBuildCause as ImageBuildCauseWire
from ._gen.api import ImageBuildChargeStatus as ImageBuildChargeStatusWire
from ._gen.api import ImageBuildStatus as ImageBuildStatusWire
from ._gen.api import LifecyclePolicy
from ._gen.toolbox import (
    BranchList,
    BulkUploadResponse,
    ExitResult,
    IsPortInUseResponse,
    KillProcessesResponse,
    LogFrameDto,
    PortList,
    ProcessDto,
    ProcessListResponse,
    ProcessLogsResponse,
    SearchResponse,
    SessionDto,
    SessionListResponse,
)
from ._gen.toolbox import (
    CommitResponse as CommitResponseModel,
)
from ._gen.toolbox import (
    DockerStatus as DockerStatusModel,
)
from ._gen.toolbox import (
    FileInfo as FileInfoModel,
)
from ._gen.toolbox import (
    Match as MatchModel,
)
from ._gen.toolbox import (
    Metrics as MetricsModel,
)
from ._gen.toolbox import (
    ReplaceResult as ReplaceResultModel,
)
from ._gen.toolbox import (
    StatusResponse as StatusResponseModel,
)
from ._gen.toolbox import (
    TerminalSize as ToolboxTerminalSize,
)
from ._read_retry import _HEADER_FILLED, _HEADER_HINTS, remember_retry_after
from ._timestamps import parse_optional_timestamp, rfc3339_timestamp
from ._timestamps import parse_timestamp as parse_wire_timestamp
from .errors import DaytonaError, UnsupportedOperationError, create_error, redirect_error
from .types import (
    DISABLED,
    ArtifactRetention,
    BulkReadError,
    BulkReadResult,
    BulkWriteFile,
    BulkWriteResult,
    DockerfileImageSource,
    DockerStatus,
    FileInfo,
    FileMatch,
    FileSearchResult,
    GitCommitResponse,
    GitFileStatus,
    GitStatus,
    Image,
    ImageBuild,
    ImageBuildCause,
    ImageBuildChargeStatus,
    ImageBuildStatus,
    ImageRef,
    ImageSource,
    JsonObject,
    JsonValue,
    KeepLogs,
    ListResult,
    LogFrame,
    LogPage,
    ManifestImageSource,
    NamedImageSource,
    ProcessInfo,
    ProcessKind,
    ProcessSignal,
    ProcessStateFilter,
    RegistryImageSource,
    ReplaceResult,
    SandboxLifecycle,
    SandboxState,
    SearchOrder,
    SearchSandboxesOptions,
    SearchSort,
    SearchTimestamp,
    SearchTotalRelation,
    Snapshot,
    SnapshotKind,
    SnapshotRef,
    StdinMode,
    SystemMetrics,
    TerminalSize,
    WaitResult,
    _docker_owner_or_unknown,
    _docker_state_or_unknown,
    _process_info_kind_or_unknown,
    _process_keep_logs_or_unknown,
    _process_state_or_unknown,
    _process_stdin_mode_or_unknown,
    _wait_reason_or_unknown,
)

TransportPayload = Union[JsonValue, bytes]
ProcessPagePayload = Union[TransportPayload, List[ProcessDto], ProcessListResponse]
ProcessLogPayload = Union[TransportPayload, ProcessLogsResponse]
WaitPayload = ExitResult | ProcessDto
MultipartPart = Tuple[Optional[str], Union[str, bytes]]
DAYTONA_FILE_BOUNDARY = "DAYTONA-FILE-BOUNDARY"
_MULTIPART_BOUNDARY_RE = re.compile(r'\bboundary\s*=\s*(?:"([^"]+)"|([^;]+))', re.IGNORECASE)
_MIME_TSPECIALS = '()<>@,;:\\"/[]?='
# Go's unicode.IsSpace: what its mime package trims around parameters.
_MIME_SPACE = "\t\n\v\f\r \x85\xa0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"
ModelT = TypeVar("ModelT")


@dataclass(frozen=True)
class RequestSpec:
    method: str
    path: str
    params: Dict[str, JsonValue] = field(default_factory=dict)
    json_body: Optional[JsonValue] = None
    data: Optional[Union[str, bytes, Dict[str, str]]] = None
    files: Optional[Dict[str, MultipartPart]] = None
    timeout: Optional[float] = None
    unbounded_read: bool = False
    # A file transfer (upload, download, the bulk byte calls): never bounded by
    # the client's request timeout. It runs until it finishes or the caller
    # cancels it.
    transfer: bool = False
    headers: Dict[str, str] = field(default_factory=dict)
    # The cap on this response's buffered body, replacing the client's
    # ``max_response_bytes`` for this request (``0``: no limit); ``None`` keeps
    # the client's. Streamed bodies are never capped.
    max_response_bytes: Optional[int] = None
    # Called with the response headers of a successful request (status < 400)
    # before the body is decoded. The events hub learns a sandbox's service
    # endpoint from X-Daytona-Cell on mutation responses this way; a
    # transport that cannot see headers simply never calls it.
    # Not part of the request's identity: two specs that send the same request
    # are equal whatever they do with the response headers.
    on_headers: Optional[Callable[[Mapping[str, str]], None]] = field(default=None, compare=False, repr=False)
    # Called once per attempt as the request goes on the wire (after its
    # credential is resolved): the batched reads time their rounds from it.
    on_send: Optional[Callable[[], None]] = field(default=None, compare=False, repr=False)


def parse_error_payload(status_code: int, payload: JsonObject) -> DaytonaError:
    # ``error`` is a message fallback for bodies without a standard envelope.
    # It never becomes a ``code``: dispatch stays on ``code``/``source``/status.
    message = _prose(payload.get("message")) or _prose(payload.get("error")) or f"HTTP {status_code}"
    retry_after_seconds = _optional_int(payload.get("retry_after_seconds"))
    retry_after_ms = payload.get("retryAfterMs")
    return create_error(
        message,
        status_code,
        _optional_str(payload.get("code")),
        _optional_str(payload.get("source")),
        trace_id=_optional_str(payload.get("trace_id")),
        retry_after_seconds=(
            retry_after_seconds if retry_after_seconds is not None and retry_after_seconds >= 0 else None
        ),
        feature=_optional_str(payload.get("feature")),
        entitlement=_optional_str(payload.get("entitlement")),
        replacement=_optional_str(payload.get("replacement")),
        first_available_cursor=_optional_str(payload.get("firstAvailableCursor")),
        limit=_optional_str(payload.get("limit")),
        current=_optional_int(payload.get("current")),
        max=_optional_int(payload.get("max")),
        max_bytes=_optional_int(payload.get("max_bytes")),
        bytes=_optional_int(payload.get("bytes")),
        stated=_optional_str(payload.get("stated")),
        actual=_optional_str(payload.get("actual")),
        region=_optional_str(payload.get("region")),
        request_id=_optional_str(payload.get("requestId")),
        retry_after_ms=(
            retry_after_ms
            if isinstance(retry_after_ms, int)
            and not isinstance(retry_after_ms, bool)
            and retry_after_ms >= 0
            else None
        ),
    )


def _too_deep(description: str) -> DaytonaError:
    return create_error(f"expected {description}: the JSON is nested too deeply", 400, "BAD_REQUEST", "SDK")


def _refuse_json_constant(name: str) -> JsonValue:
    """``NaN``, ``Infinity`` and ``-Infinity`` are not JSON; ``JSON.parse``
    refuses them too."""
    raise ValueError(f"invalid JSON constant {name}")


# The deepest nesting of arrays and objects a JSON response may have, the
# same in both SDKs: the stdlib decoder's own limit depends on the Python
# version and, from 3.12, on the thread's stack size, so the SDK sets one.
# Deep enough for every contract shape (a 256-level accessibility tree is
# 516 levels of JSON).
JSON_MAX_DEPTH: Final = 600


def _nested_deeper_than(value: JsonValue, limit: int) -> bool:
    """Whether arrays and objects in ``value`` nest more than ``limit`` deep
    (a top-level one is depth 1). Iterative, visiting containers only."""
    pending: List[Tuple[JsonValue, int]] = [(value, 1)]
    while pending:
        item, depth = pending.pop()
        children = item.values() if isinstance(item, dict) else item if isinstance(item, list) else None
        if children is None:
            continue
        if depth > limit:
            return True
        pending.extend((child, depth + 1) for child in children if isinstance(child, (list, dict)))
    return False


def loads_json(text: Union[str, bytes], description: str = "JSON response") -> JsonValue:
    """``json.loads`` for a response body: a body nested deeper than
    :data:`JSON_MAX_DEPTH`, or than the decoder's recursion limit, is the
    malformed-response error, never a raw ``RecursionError``. Invalid JSON,
    including the non-standard constants ``NaN``, ``Infinity`` and
    ``-Infinity``, raises ``ValueError``."""
    try:
        value: JsonValue = json.loads(text, parse_constant=_refuse_json_constant)
    except RecursionError:
        raise _too_deep(description) from None
    if _nested_deeper_than(value, JSON_MAX_DEPTH):
        raise _too_deep(description)
    return value


_CPU_ARCHITECTURES = ("amd64", "arm64")
_BUILDER_SANDBOX_USAGE = 'pass builder_sandbox={"region": "<region>"}'


def builder_region(region: object, builder_sandbox: object) -> Optional[str]:
    """The region an image is built or imported in, from ``builder_sandbox`` or
    the deprecated ``region``. Both follow create's region rule
    (:func:`region_selector`), and different regions are refused."""
    if builder_sandbox is None:
        return region_selector(region)
    if not isinstance(builder_sandbox, dict):
        raise create_error(
            f"builder_sandbox must be a dict; {_BUILDER_SANDBOX_USAGE}", 400, "BAD_REQUEST", "SDK"
        )
    unknown = [
        # The API's name for the field, and the CLI's in --file.
        f"{name} (did you mean region?)" if name == "region_id" else str(name)
        for name in builder_sandbox
        if name != "region"
    ]
    if unknown:
        raise create_error(
            f"builder_sandbox contains unknown fields: {', '.join(unknown)}; {_BUILDER_SANDBOX_USAGE}",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    given = builder_sandbox.get("region")
    selected = region_selector(given, "builder_sandbox.region")
    if region is None:
        return selected
    deprecated = region_selector(region)
    if given is not None and selected != deprecated:
        raise create_error(
            "region and builder_sandbox.region name different regions; pass only builder_sandbox",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return deprecated


def set_builder_region(body: JsonObject, region: Optional[str]) -> None:
    """Write the builder's region to an image request or its build context
    declaration; ``None`` is omitted."""
    if region is not None:
        body["builder_sandbox"] = {"region_id": region}


def image_request_headers(region: object) -> Dict[str, str]:
    """The headers of ``POST /images``: they say whether the caller used the
    deprecated ``region``, so the API can count its use."""
    return {"X-Daytona-Deprecated": "none" if region is None else "image-region"}


def image_options_body(
    *,
    name: object = None,
    idle_expiry_seconds: object = None,
    region: object = None,
    builder_sandbox: object = None,
    cpu_arch: object = None,
) -> JsonObject:
    """The image options of a build, pull or capture as wire fields, each
    checked before any request (as in TypeScript); ``None`` is omitted."""
    body: JsonObject = {}
    for key, value in (("name", name), ("region", region), ("cpu_arch", cpu_arch)):
        if key == "region":
            set_builder_region(body, builder_region(value, builder_sandbox))
            continue
        if value is None:
            continue
        if not isinstance(value, str):
            raise create_error(f"{key} must be a string", 400, "BAD_REQUEST", "SDK")
        # A blank name names nothing: refused, as promote() refuses it.
        if key == "name" and not value.strip():
            raise create_error("name must be a non-empty string", 400, "BAD_REQUEST", "SDK")
        # The contract's architectures only: SDK inputs are closed.
        if key == "cpu_arch" and value not in _CPU_ARCHITECTURES:
            raise create_error('cpu_arch must be "amd64" or "arm64"', 400, "BAD_REQUEST", "SDK")
        body[key] = value
    if idle_expiry_seconds is not None:
        # The contract: -1 (the maximum) or 1 and up, an int64 both SDKs carry
        # exactly; 0 and anything below -1 are refused, and the server holds
        # the maximum.
        if (
            isinstance(idle_expiry_seconds, bool)
            or not isinstance(idle_expiry_seconds, int)
            or not (idle_expiry_seconds == -1 or 1 <= idle_expiry_seconds <= MAX_SAFE_INTEGER)
        ):
            raise create_error(
                "idle_expiry_seconds must be -1 (the maximum) or a positive integer number of seconds",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        body["idle_expiry_seconds"] = idle_expiry_seconds
    return body


def parse_json_response(content: bytes, *, what: str) -> JsonValue:
    """A JSON response body; one that is not JSON (or not UTF-8) breaks the
    contract: the SDK's :class:`BadRequestError` naming the response."""
    if not content:
        return {}
    try:
        # A body nested too deeply names the response too.
        return loads_json(content.decode("utf-8"), what)
    except ValueError as error:
        raise create_error(f"{what} is not JSON", 400, "BAD_REQUEST", "SDK") from error


def is_json_media_type(content_type: Optional[str]) -> bool:
    """Whether a response's media type is exactly ``application/json`` (type
    and subtype compared case-insensitively, parameters ignored), as the
    TypeScript SDK's ``isJsonMediaType``: ``application/jsonl`` is not JSON."""
    if content_type is None:
        return False
    return content_type.split(";", 1)[0].strip().lower() == "application/json"


def refuse_dot_segment(value: str, name: str) -> None:
    """``.`` and ``..`` are no ids: as a request-path segment the HTTP client
    resolves them away, so the request would reach another route."""
    if value in (".", ".."):
        raise create_error(f"{name} must not be '.' or '..'", 400, "BAD_REQUEST", "SDK")


def parse_json_bytes(content: bytes) -> JsonValue:
    if not content:
        return {}
    return loads_json(content.decode("utf-8"))


def error_from_response(
    status_code: int, body: bytes, *, content_type: Optional[str], retry_after: Optional[str] = None
) -> DaytonaError:
    """The status's typed error, with the code and details of the body when
    it is a JSON object declared as ``application/json``; any other body is
    only the message. A JSON body nested deeper than :data:`JSON_MAX_DEPTH`
    is unreadable, as an oversized one is: the error carries no code or
    details from it. ``retry_after`` (the ``Retry-After`` header) is kept as
    the retry hint of the wait reads (:mod:`._read_retry`).

    The SDK never follows a redirect: a 3xx response is a
    :class:`DaytonaError` carrying its status (source ``SDK``), whatever its
    body says."""
    error = _error_from_response(status_code, body, content_type)
    remember_retry_after(error, retry_after)
    hint = _HEADER_HINTS.get(error)
    if hint is not None and error.retry_after_seconds is None and error.retry_after_ms is None:
        # A header-only hint (the API's no-capacity 503) is the caller's to
        # back off by too: whole seconds, rounded up. The waits keep reading
        # the exact header value.
        error.retry_after_seconds = math.ceil(hint)
        _HEADER_FILLED.add(error)
    return error


def _error_from_response(status_code: int, body: bytes, content_type: Optional[str]) -> DaytonaError:
    if 300 <= status_code < 400:
        return redirect_error(status_code)
    payload: Optional[JsonObject] = None
    if is_json_media_type(content_type):
        try:
            decoded: Optional[JsonValue] = parse_json_bytes(body)
        except DaytonaError:  # loads_json: nested deeper than JSON_MAX_DEPTH
            return create_error(
                f"HTTP {status_code}: the response body was nested too deeply to read "
                f"(over {JSON_MAX_DEPTH} levels of JSON)",
                status_code,
            )
        except ValueError:  # not JSON, or not UTF-8
            decoded = None
        payload = decoded if isinstance(decoded, dict) else None
    if payload is None:
        # Not an envelope (not JSON, or a JSON value that is not an object):
        # its text is the message, unless blank (TypeScript and Go agree).
        text = body.decode("utf-8", errors="replace")
        payload = {"message": text if text.strip() else f"HTTP {status_code}"}
    return parse_error_payload(status_code, payload)


def is_json_value(value: object) -> TypeGuard[JsonValue]:
    """Structural check for a JSON value. Iterative, so a deeply nested value
    cannot exhaust the stack; a list or dict that contains itself is not
    JSON, and one shared by several parents is checked once."""
    # id -> False while a container's children are being checked, True after.
    checked: Dict[int, bool] = {}
    pending: List[Tuple[object, bool]] = [(value, False)]
    while pending:
        item, leaving = pending.pop()
        if leaving:
            checked[id(item)] = True
            continue
        if isinstance(item, (str, int, float, bool)) or item is None:
            continue
        if not isinstance(item, (list, dict)):
            return False
        state = checked.get(id(item))
        if state is not None:
            if state:
                continue
            return False
        children: Iterable[object]
        if isinstance(item, dict):
            if not all(isinstance(key, str) for key in item):
                return False
            children = item.values()
        else:
            children = item
        checked[id(item)] = False
        pending.append((item, True))
        pending.extend((child, False) for child in children)
    return True


def json_object_from_mapping(payload: Mapping[str, object]) -> JsonObject:
    """Widen a contract TypedDict back into the SDK's public JsonObject shape."""
    return {key: value for key, value in payload.items() if is_json_value(value)}


def expect_object(value: TransportPayload) -> JsonObject:
    if isinstance(value, dict):
        return value
    raise create_error("expected JSON object", 400, "BAD_REQUEST", "SDK")


def enum_str(member: Enum) -> str:
    """The wire string of a generated enum member, including the pseudo-member
    an unknown (newer-server) value becomes — typed as str, not Any."""
    return str(member.value)


# The SDK's own wording for the pydantic error types a malformed response
# raises, the same as TypeScript's mappers ("x must be an integer", "logs is
# required"), so no validation-library text reaches an error message.
_VALIDATION_TYPE_TEXT: Final[Mapping[str, str]] = {
    "missing": "is required",
    "string_type": "must be a string",
    "int_type": "must be an integer",
    "int_parsing": "must be an integer",
    "int_from_float": "must be an integer",
    "bool_type": "must be a boolean",
    "bool_parsing": "must be a boolean",
    "float_type": "must be a number",
    "float_parsing": "must be a number",
    "finite_number": "must be a finite number",
    "list_type": "must be a list",
    "tuple_type": "must be a list",
    "set_type": "must be a list",
    "dict_type": "must be an object",
    "model_type": "must be an object",
    "model_attributes_type": "must be an object",
    "datetime_type": "must be an RFC 3339 timestamp",
    "datetime_parsing": "must be an RFC 3339 timestamp",
    "datetime_from_date_parsing": "must be an RFC 3339 timestamp",
}
_VALIDATION_BOUND_TEXT: Final[Mapping[str, tuple[str, str]]] = {
    "greater_than_equal": ("ge", "must be at least {}"),
    "greater_than": ("gt", "must be greater than {}"),
    "less_than_equal": ("le", "must be at most {}"),
    "less_than": ("lt", "must be less than {}"),
    "string_too_short": ("min_length", "must be at least {} characters long"),
    "string_too_long": ("max_length", "must be at most {} characters long"),
    "too_short": ("min_length", "must have at least {} items"),
    "too_long": ("max_length", "must have at most {} items"),
    "literal_error": ("expected", "must be {}"),
    "enum": ("expected", "must be {}"),
}


def _validation_error_text(error_type: str, ctx: Mapping[str, object]) -> str:
    text = _VALIDATION_TYPE_TEXT.get(error_type)
    if text is not None:
        return text
    bound = _VALIDATION_BOUND_TEXT.get(error_type)
    if bound is not None and bound[0] in ctx:
        return bound[1].format(ctx[bound[0]])
    if error_type == "value_error" and "error" in ctx:
        return str(ctx["error"])
    return "is invalid"


def _first_validation_error_line(error: ValidationError) -> str:
    details = error.errors(include_url=False)
    if not details:
        return "is invalid"
    first = details[0]
    path = ".".join(str(part) for part in first["loc"])
    # As TypeScript's mappers: an absent or null field "is required"; a null
    # list item is a wrong-typed value, not a missing one.
    field_is_null = (
        bool(first["loc"]) and isinstance(first["loc"][-1], str) and first.get("input", ...) is None
    )
    if first["type"] == "missing" or (first["type"] in _VALIDATION_TYPE_TEXT and field_is_null):
        text = "is required"
    else:
        text = _validation_error_text(first["type"], first.get("ctx") or {})
    return f"{path} {text}" if path else text


def _missing_required_key(value: JsonValue, model_type: object, path: str) -> Optional[str]:
    """The first contract-required key absent from ``value`` (nested models and
    list items included), or ``None``.

    The generated ``from_dict`` reads a required key with ``obj.get``, so an
    absent required-but-nullable field would pass as ``null``: the contract
    allows an explicit ``null``, not a missing key.
    """
    if isinstance(value, list):
        for index, item in enumerate(value):
            # `path` ends in the list's `.`: an item reads `items[0].key`.
            missing = _missing_required_key(item, model_type, f"{path.removesuffix('.')}[{index}].")
            if missing is not None:
                return missing
        return None
    model_fields = getattr(model_type, "model_fields", None)
    if not isinstance(value, dict) or not isinstance(model_fields, dict):
        return None
    for name, info in model_fields.items():
        key = info.alias or name
        if info.is_required() and key not in value:
            return f"{path}{key}"
        child = value.get(key)
        if child is None:
            continue
        for candidate in _model_types(info.annotation):
            missing = _missing_required_key(child, candidate, f"{path}{key}.")
            if missing is not None:
                return missing
    return None


def field_violation(value: object, model_type: object, path: str = "") -> Optional[str]:
    """What breaks the contract in the first date, date-time or number field
    of a generated model (nested models and list items included) whose value
    is present and not ``null``, as ``"has a <path> that is not ..."``, or
    ``None``.

    TypeScript refuses both: a timestamp is a string (the generated models
    would read a number as a Unix time), and an integer too large for a
    double is not a number (``JSON.parse`` reads it as ``Infinity``).
    """
    model_fields = getattr(model_type, "model_fields", None)
    if not isinstance(value, dict) or not isinstance(model_fields, dict):
        return None
    for name, info in model_fields.items():
        key = info.alias or name
        child = value.get(key)
        if isinstance(child, str) and _names(info.annotation, (datetime,)) and not rfc3339_timestamp(child):
            # Every date-time field is an RFC 3339 timestamp (the generated
            # model alone would also read a date, or one without an offset);
            # TypeScript declares the same fields `'timestamp'`.
            return f"has a {path}{key} that is not an RFC 3339 timestamp"
        if isinstance(child, str) and _names(info.annotation, (date,)) and not _calendar_date(child):
            # A `date` field is a real calendar date written YYYY-MM-DD (the
            # generated model would also read a date-time); as TypeScript.
            return f"has a {path}{key} that is not a YYYY-MM-DD date"
        if child is not None:
            found = _field_violation_in(child, info.annotation, f"{path}{key}")
            if found is not None:
                return found
    return None


def _calendar_date(value: str) -> bool:
    if re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", value) is None:
        return False
    try:
        date.fromisoformat(value)
    except ValueError:
        return False
    return True


def _field_violation_in(value: object, annotation: object, path: str) -> Optional[str]:
    if isinstance(value, list):
        for index, item in enumerate(value):
            found = None if item is None else _field_violation_in(item, annotation, f"{path}[{index}]")
            if found is not None:
                return found
        return None
    if _names(annotation, (date, datetime)) and not isinstance(value, str):
        return f"has a {path} that is not a string"
    if isinstance(value, int) and not isinstance(value, bool) and not finite_number(value):
        if _names(annotation, (int,)):
            return f"has a {path} that is not an integer"
        if _names(annotation, (float,)):
            return f"has a {path} that is not a number"
    for candidate in _model_types(annotation):
        found = field_violation(value, candidate, f"{path}.")
        if found is not None:
            return found
    return None


def _names(annotation: object, types: Tuple[type, ...]) -> bool:
    """Whether an annotation is one of ``types`` (through Optional / List /
    Annotated)."""
    return annotation in types or any(_names(argument, types) for argument in get_args(annotation))


def _model_types(annotation: object) -> List[object]:
    """The generated API models an annotation names (through Optional / List)."""
    module = getattr(annotation, "__module__", "")
    if isinstance(annotation, type) and module.startswith("daytona.v2._gen.api"):
        return [annotation]
    found: List[object] = []
    for argument in get_args(annotation):
        found.extend(_model_types(argument))
    return found


def _expect_model_from_dict(
    value: object,
    model_type: type[ModelT],
    description: str,
    from_dict: Callable[[JsonObject], ModelT | None],
) -> ModelT:
    if isinstance(value, model_type):
        return value
    if not isinstance(value, dict):
        raise create_error(f"expected {description}", 400, "BAD_REQUEST", "SDK")
    if model_type.__module__.startswith("daytona.v2._gen.api"):
        missing = _missing_required_key(value, model_type, "")
        if missing is not None:
            # A list item's path keeps its index; a nested key reads `a.b`.
            raise create_error(f"expected {description}: {missing} is required", 400, "BAD_REQUEST", "SDK")
        violation = field_violation(value, model_type)
        if violation is not None:
            raise create_error(f"{description} {violation}", 400, "BAD_REQUEST", "SDK")
    _check_container_fields(value, model_type, description)
    try:
        parsed = from_dict(value)
    except ValidationError as exc:
        raise create_error(
            f"expected {description}: {_first_validation_error_line(exc)}",
            400,
            "BAD_REQUEST",
            "SDK",
        ) from exc
    if parsed is None:
        raise create_error(f"expected {description}", 400, "BAD_REQUEST", "SDK")
    return parsed


# (wire key, "list" | "dict" | "model", the generated model inside it or None)
# (wire key, "list" | "dict" | "model" | "number", the generated model inside
# it or None, "integer" | "number" for a number field or a list / map of
# numbers, else None)
_ContainerField = Tuple[str, str, Optional[type], Optional[str]]


def _number_kind(annotation: object) -> Optional[str]:
    """``"integer"`` for an int-typed annotation, ``"number"`` for a float
    (or float-or-int) one, else ``None``; ``Optional`` and ``Annotated``
    wrappers are looked through."""
    if typing.get_origin(annotation) is typing.Annotated:
        annotation = typing.get_args(annotation)[0]
    if typing.get_origin(annotation) in (Union, types.UnionType):
        kinds = {_number_kind(arg) for arg in typing.get_args(annotation) if arg is not type(None)}
        if kinds == {"integer"}:
            return "integer"
        return "number" if kinds and kinds <= {"integer", "number"} else None
    if annotation is bool:
        return None
    if annotation is int:
        return "integer"
    return "number" if annotation is float else None


@functools.cache
def _container_fields(model_type: type) -> Tuple[_ContainerField, ...]:
    """The list, map, nested-model and number fields of a generated model,
    read from its field types. A oneOf wrapper (a model holding
    ``actual_instance``) is no nested object: its value may be a string or a
    list, which the model itself decides."""
    found: List[_ContainerField] = []
    model_fields = getattr(model_type, "model_fields", {})
    for name, info in model_fields.items():
        if name == "additional_properties":
            continue
        key = info.alias or name
        annotation = info.annotation
        number = _number_kind(annotation)
        if number is not None:
            found.append((key, "number", None, number))
            continue
        if typing.get_origin(annotation) in (Union, types.UnionType):
            present = [arg for arg in typing.get_args(annotation) if arg is not type(None)]
            if len(present) != 1:
                continue
            annotation = present[0]
        origin = typing.get_origin(annotation)
        args = typing.get_args(annotation)
        inner = args[-1] if args else None
        inner_model = inner if _plain_model(inner) else None
        if origin is list:
            found.append((key, "list", inner_model, _number_kind(inner)))
        elif origin is dict:
            found.append((key, "dict", inner_model, _number_kind(inner)))
        elif _plain_model(annotation):
            found.append((key, "model", annotation, None))
    return tuple(found)


def _refuse_non_finite(item: object, kind: Optional[str], path: _FieldPath, description: str) -> None:
    """A number a double cannot carry (an ``int`` beyond the float range, a
    float decoded to infinity) is malformed, as ``JSON.parse`` reads it as
    ``Infinity``; worded as the TypeScript SDK words it."""
    if kind is None or isinstance(item, bool) or not isinstance(item, (int, float)) or finite_number(item):
        return
    expected = "an integer" if kind == "integer" else "a number"
    raise create_error(
        f"expected {description}: {_render_path(path)} must be {expected}", 400, "BAD_REQUEST", "SDK"
    )


def _plain_model(annotation: object) -> TypeGuard[type]:
    return (
        isinstance(annotation, type)
        and issubclass(annotation, BaseModel)
        and "actual_instance" not in annotation.model_fields
    )


# A field's path as a parent-linked chain, rendered only for an error, so a
# deeply nested payload costs no per-level string copies.
_FieldPath = Optional[Tuple[str, "_FieldPath"]]


def _render_path(path: _FieldPath) -> str:
    """The path, its innermost 16 segments only (``…`` marks a cut)."""
    parts: List[str] = []
    while path is not None and len(parts) < 16:
        parts.append(path[0])
        path = path[1]
    return ("…" if path is not None else "") + "".join(reversed(parts))


def _check_container_fields(value: JsonObject, model_type: type, description: str) -> None:
    """Every list, map, nested-object and number field of a generated model,
    nested models included, has its JSON shape before the model decodes it,
    named in the error: the generated ``from_dict`` iterates whatever is
    there (``{}`` or ``""`` would become ``[]``, a number a raw
    ``TypeError``), a nested model's own error would not name the field, and
    a number a double cannot carry is refused (see :func:`finite_number`).
    Other values are left to the models. Walks the payload with an explicit
    stack, never recursing."""
    stack: List[Tuple[Mapping[str, JsonValue], type, _FieldPath]] = [(value, model_type, None)]
    while stack:
        raw, model, parent = stack.pop()
        for key, shape, inner, number in _container_fields(model):
            item = raw.get(key)
            if item is None:
                continue
            path: _FieldPath = (key if parent is None else f".{key}", parent)
            if shape == "number":
                _refuse_non_finite(item, number, path, description)
            elif shape == "list":
                if not isinstance(item, list):
                    raise create_error(
                        f"expected {description}: {_render_path(path)} must be a list",
                        400,
                        "BAD_REQUEST",
                        "SDK",
                    )
                for index, element in enumerate(item):
                    if inner is not None and isinstance(element, dict):
                        stack.append((element, inner, (f"[{index}]", path)))
                    else:
                        _refuse_non_finite(element, number, (f"[{index}]", path), description)
            elif shape == "dict":
                if not isinstance(item, dict):
                    raise create_error(
                        f"expected {description}: {_render_path(path)} must be an object",
                        400,
                        "BAD_REQUEST",
                        "SDK",
                    )
                for name, element in item.items():
                    if inner is not None and isinstance(element, dict):
                        stack.append((element, inner, (f".{name}", path)))
                    else:
                        _refuse_non_finite(element, number, (f".{name}", path), description)
            elif isinstance(item, dict):
                if inner is not None:
                    stack.append((item, inner, path))
            else:
                raise create_error(
                    f"expected {description}: {_render_path(path)} must be an object",
                    400,
                    "BAD_REQUEST",
                    "SDK",
                )


LIFECYCLE_DURATION_FIELDS: Tuple[str, ...] = ("timeout_seconds", "idle_expiry_seconds")
LIFECYCLE_ACTION_FIELDS: Tuple[str, ...] = ("on_timeout", "on_idle_timeout")
LIFECYCLE_FIELDS: Tuple[str, ...] = (
    "timeout_seconds",
    "on_timeout",
    "idle_expiry_seconds",
    "on_idle_timeout",
    "wake_on_request",
)
LIFECYCLE_ACTIONS: Tuple[str, ...] = ("stop", "pause", "delete")
# Lifecycle durations cannot exceed 2147483647 seconds. Validate here so the
# client rejects an invalid duration before submitting the request. The org/platform
# maximum on timeout_seconds is deliberately NOT mirrored: it is per-org state the
# client cannot see.
LIFECYCLE_MAX_SECS: int = 2147483647


def lifecycle_body(lifecycle: Optional[JsonValue], *, creating: bool = False) -> Optional[JsonObject]:
    """Validate a lifecycle policy and render its wire object, or None when empty.

    ``creating`` requires an idle timeout and its action together:
    ``idle_expiry_seconds`` and ``on_idle_timeout`` must arrive together. On a
    PATCH either may change one half of an already-armed pair, so that rule is
    left to the server, which sees the merged state.
    """
    if lifecycle is None:
        return None
    if not isinstance(lifecycle, dict):
        raise create_error("lifecycle_policy must be an object", 400, "BAD_REQUEST", "SDK")
    # The API rejects unrecognized lifecycle fields with a 400.
    # The wire object below is projected
    # field-by-field from the known set, which would instead DISCARD a typo
    # silently — and when the typo was the only key, `lifecycle` is dropped
    # whole and the sandbox is created with no policy at all. Reject first, so a
    # misspelled knob can never read as success.
    unknown = [str(name) for name in lifecycle if name not in LIFECYCLE_FIELDS]
    if unknown:
        raise create_error(
            f"lifecycle_policy contains unknown fields: {', '.join(unknown)}", 400, "BAD_REQUEST", "SDK"
        )
    body: JsonObject = {}
    wake = lifecycle.get("wake_on_request")
    if wake is not None:
        if not isinstance(wake, bool):
            raise create_error(
                "lifecycle_policy.wake_on_request must be a boolean", 400, "BAD_REQUEST", "SDK"
            )
        body["wake_on_request"] = wake
    for name in LIFECYCLE_DURATION_FIELDS:
        value = lifecycle.get(name)
        if value is None:
            continue
        if not isinstance(value, int) or isinstance(value, bool):
            raise create_error(
                f"lifecycle_policy.{name} must be an integer number of seconds", 400, "BAD_REQUEST", "SDK"
            )
        if name == "timeout_seconds" and value < 1:
            raise create_error(
                "lifecycle_policy.timeout_seconds must be at least 1; the timeout cannot be disabled",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        if name == "idle_expiry_seconds" and value == 0:
            raise create_error(
                f"lifecycle_policy.idle_expiry_seconds: 0 is not a valid budget; use {DISABLED} to disable",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        if value < DISABLED:
            raise create_error(
                f"lifecycle_policy.{name} must be >= {DISABLED}: use {DISABLED} to disable",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        if value > LIFECYCLE_MAX_SECS:
            raise create_error(
                f"lifecycle_policy.{name} must not exceed {LIFECYCLE_MAX_SECS} seconds",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        body[name] = value
    for name in LIFECYCLE_ACTION_FIELDS:
        action = lifecycle.get(name)
        if action is None:
            continue
        # `str`, not an exact-type check: the generated `LifecycleAction` enum
        # is a `str` subclass, and its `.value` is the wire string.
        wire = action.value if isinstance(action, Enum) else action
        if not isinstance(wire, str) or wire not in LIFECYCLE_ACTIONS:
            raise create_error(
                f"lifecycle_policy.{name} must be one of: {', '.join(LIFECYCLE_ACTIONS)}",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        body[name] = wire
    # Disabling the idle timeout and specifying its action are contradictory.
    if body.get("idle_expiry_seconds") == DISABLED and "on_idle_timeout" in body:
        raise create_error(
            "lifecycle_policy.on_idle_timeout requires an idle timeout: it cannot be set while "
            f"clearing idle_expiry_seconds with {DISABLED}",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    if creating:
        armed_idle = _lifecycle_enabled(body, "idle_expiry_seconds")
        if armed_idle and "on_idle_timeout" not in body:
            raise create_error(
                "lifecycle_policy.idle_expiry_seconds requires lifecycle_policy.on_idle_timeout "
                f"({' | '.join(LIFECYCLE_ACTIONS)}); the idle action has no default",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        if not armed_idle and "on_idle_timeout" in body:
            raise create_error(
                "lifecycle_policy.on_idle_timeout requires an idle timeout: supply lifecycle_policy.idle_expiry_seconds",
                400,
                "BAD_REQUEST",
                "SDK",
            )
    return body or None


def assert_lifecycle_class_support(
    lifecycle: Optional[JsonObject],
    *,
    sandbox_class: str,
    persistent: Optional[bool],
    action: str = "create",
) -> None:
    """Reject lifecycle settings unavailable for this sandbox's class and persistence."""
    if not lifecycle:
        return
    offending: list[str] = []
    if lifecycle.get("wake_on_request") is True and (sandbox_class != "linux" or persistent is False):
        offending.append("lifecycle_policy.wake_on_request=true (requires persistent Linux)")
    for name in LIFECYCLE_ACTION_FIELDS:
        value = lifecycle.get(name)
        if isinstance(value, str) and not _lifecycle_action_allowed(value, sandbox_class, persistent):
            offending.append(f"lifecycle_policy.{name}={value}")
    if not offending:
        return
    raise create_error(
        f"{sandbox_class} {action} does not accept: {', '.join(offending)}", 400, "BAD_REQUEST", "SDK"
    )


def _lifecycle_action_allowed(action: str, sandbox_class: str, persistent: Optional[bool]) -> bool:
    """Available lifecycle actions for Linux and macOS sandboxes."""
    match action:
        case "delete":
            return True
        case "stop":
            return persistent is not False and sandbox_class != "gpu"
        case "pause":
            return persistent is not False and sandbox_class == "linux"
        case _:
            # Unknown values never reach here — lifecycle_body rejects them.
            return True


def parse_lifecycle(payload: JsonObject | LifecyclePolicy) -> SandboxLifecycle:
    """Parse a lifecycle object, accepting both bare and sandbox-nested shapes."""
    if isinstance(payload, LifecyclePolicy):
        model = payload
        return SandboxLifecycle(
            wake_on_request=model.wake_on_request,
            timeout_seconds=model.timeout_seconds,
            on_timeout=model.on_timeout.value if model.on_timeout is not None else None,
            timeout_at=parse_timestamp(model.timeout_at),
            idle_expiry_seconds=model.idle_expiry_seconds,
            on_idle_timeout=model.on_idle_timeout.value if model.on_idle_timeout is not None else None,
            idle_timeout_at=parse_timestamp(model.idle_timeout_at),
            last_activity_at=parse_timestamp(model.last_activity_at),
            last_activity_source=model.last_activity_source,
        )
    raw_payload = payload
    nested = raw_payload.get("lifecycle_policy")
    data: JsonObject = nested if isinstance(nested, dict) else raw_payload
    wake = data.get("wake_on_request")
    if not isinstance(wake, bool):
        raise create_error("lifecycle_policy.wake_on_request must be a boolean", 400, "BAD_REQUEST", "SDK")

    def stamp(key: str) -> Optional[datetime]:
        # The responses that reach here were checked (RFC 3339 timestamps); a
        # present value that still does not parse is the malformed response,
        # never a silent None.
        value = data.get(key)
        parsed = parse_timestamp(value)
        if value is not None and parsed is None:
            raise create_error(
                f"sandbox lifecycle policy has a {key} that is not an RFC 3339 timestamp",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        return parsed

    return SandboxLifecycle(
        wake_on_request=wake,
        timeout_seconds=_optional_int(data.get("timeout_seconds")),
        on_timeout=_optional_str(data.get("on_timeout")),
        timeout_at=stamp("timeout_at"),
        idle_expiry_seconds=_optional_int(data.get("idle_expiry_seconds")),
        on_idle_timeout=_optional_str(data.get("on_idle_timeout")),
        idle_timeout_at=stamp("idle_timeout_at"),
        last_activity_at=stamp("last_activity_at"),
        last_activity_source=_optional_str(data.get("last_activity_source")),
    )


def parse_timestamp(value: object) -> Optional[datetime]:
    """A wire timestamp as a timezone-aware ``datetime``; ``None`` when absent
    or not an RFC 3339 timestamp (the one rule: ``rfc3339_timestamp``).

    Accepts the RFC 3339 strings of a raw body and the ``datetime`` values of a
    validated wire model (one without an offset is taken as UTC).
    """
    if isinstance(value, datetime):
        parsed = value
    elif isinstance(value, str) and rfc3339_timestamp(value):
        text = value.strip()
        if text.endswith(("Z", "z")):
            text = text[:-1] + "+00:00"
        # Python 3.10's fromisoformat takes at most six fraction digits.
        match = re.match(r"^(.*T\d{2}:\d{2}:\d{2})\.(\d+)(.*)$", text)
        if match is not None:
            text = f"{match.group(1)}.{match.group(2)[:6].ljust(6, '0')}{match.group(3)}"
        try:
            parsed = datetime.fromisoformat(text)
        except ValueError:
            return None
    else:
        return None
    return parsed if parsed.tzinfo is not None else parsed.replace(tzinfo=timezone.utc)


def rfc3339(value: datetime) -> str:
    """The RFC 3339 (UTC, ``Z``) rendering of a timestamp, as both SDKs serialise it."""
    aware = value if value.tzinfo is not None else value.replace(tzinfo=timezone.utc)
    return aware.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")


def _lifecycle_enabled(body: JsonObject, name: str) -> bool:
    return name in body and body[name] != DISABLED


def _optional_int(value: JsonValue) -> Optional[int]:
    return value if isinstance(value, int) and not isinstance(value, bool) else None


def _prose(value: JsonValue) -> Optional[str]:
    """An envelope's ``message`` / ``error`` text; blank text is no prose (the
    TypeScript and Go SDKs agree)."""
    text = _optional_str(value)
    return text if text is not None and text.strip() else None


def _optional_str(value: JsonValue) -> Optional[str]:
    # A generated str-enum member (from a model's to_dict()) is its plain value.
    if isinstance(value, Enum):
        value = value.value
    return value if isinstance(value, str) else None


def expect_branch_list(value: TransportPayload) -> BranchList:
    return _expect_model_from_dict(value, BranchList, "branch list response", BranchList.from_dict)


def expect_commit_response(value: TransportPayload) -> GitCommitResponse:
    model = _expect_model_from_dict(
        value, CommitResponseModel, "commit response", CommitResponseModel.from_dict
    )
    return GitCommitResponse(hash=model.hash)


def expect_exit_result(value: TransportPayload) -> ExitResult:
    return _expect_model_from_dict(value, ExitResult, "wait result", ExitResult.from_dict)


def expect_file_info(value: TransportPayload) -> FileInfo:
    model = _expect_model_from_dict(value, FileInfoModel, "file info response", FileInfoModel.from_dict)
    return FileInfo(
        name=model.name,
        path=model.path,
        size=model.size,
        is_dir=model.is_dir,
        mode=model.mode,
        permissions=model.permissions,
        owner=model.owner,
        group=model.group,
        modified_at=parse_wire_timestamp(model.modified_at, "file info response: modifiedAt"),
        mod_time=model.mod_time,
    )


def _cpu_utilization(value: float) -> float:
    """A fraction between 0 and 1 inclusive, as the contract states."""
    if not 0 <= value <= 1:
        raise create_error(
            "expected system metrics: cpuUtilization must be between 0 and 1", 400, "BAD_REQUEST", "SDK"
        )
    return value


def expect_system_metrics(value: TransportPayload) -> SystemMetrics:
    model = _expect_model_from_dict(value, MetricsModel, "system metrics", MetricsModel.from_dict)
    return SystemMetrics(
        timestamp=parse_wire_timestamp(model.timestamp, "system metrics: timestamp"),
        cpu_count=model.cpu_count,
        cpu_utilization=_cpu_utilization(model.cpu_utilization),
        memory_usage_bytes=model.memory_usage_bytes,
        memory_total_bytes=model.memory_total_bytes,
        disk_usage_bytes=model.disk_usage_bytes,
        disk_total_bytes=model.disk_total_bytes,
    )


def expect_is_port_in_use_response(value: TransportPayload) -> IsPortInUseResponse:
    return _expect_model_from_dict(
        value,
        IsPortInUseResponse,
        "port-in-use response",
        IsPortInUseResponse.from_dict,
    )


def expect_log_frame_dto(value: TransportPayload | LogFrameDto) -> LogFrameDto:
    return _expect_model_from_dict(value, LogFrameDto, "log frame", LogFrameDto.from_dict)


def expect_port_list(value: TransportPayload) -> PortList:
    return _expect_model_from_dict(value, PortList, "port list response", PortList.from_dict)


def expect_process_dto(value: TransportPayload | ProcessDto) -> ProcessDto:
    return _expect_model_from_dict(value, ProcessDto, "process response", ProcessDto.from_dict)


def expect_process_log_page(value: TransportPayload) -> ProcessLogsResponse:
    return _expect_model_from_dict(
        value,
        ProcessLogsResponse,
        "process log page",
        ProcessLogsResponse.from_dict,
    )


def expect_process_list_response(value: TransportPayload) -> ProcessListResponse:
    return _expect_model_from_dict(
        value,
        ProcessListResponse,
        "process list response",
        ProcessListResponse.from_dict,
    )


def expect_kill_processes_response(value: TransportPayload) -> KillProcessesResponse:
    return _expect_model_from_dict(
        value, KillProcessesResponse, "kill processes response", KillProcessesResponse.from_dict
    )


def expect_search_response(value: TransportPayload) -> SearchResponse:
    return _expect_model_from_dict(value, SearchResponse, "search response", SearchResponse.from_dict)


def expect_session_dto(value: TransportPayload) -> SessionDto:
    return _expect_model_from_dict(value, SessionDto, "session response", SessionDto.from_dict)


def expect_session_list_response(value: TransportPayload) -> SessionListResponse:
    return _expect_model_from_dict(
        value,
        SessionListResponse,
        "session list response",
        SessionListResponse.from_dict,
    )


def expect_docker_status(value: TransportPayload) -> DockerStatus:
    return parse_docker_status(
        _expect_model_from_dict(value, DockerStatusModel, "docker status", DockerStatusModel.from_dict)
    )


def expect_status_response(value: TransportPayload) -> GitStatus:
    # Checked before the generated model, which iterates the field first.
    _require_list_field(value, "fileStatus", "git status response")
    model = _expect_model_from_dict(
        value, StatusResponseModel, "git status response", StatusResponseModel.from_dict
    )
    return GitStatus(
        current_branch=model.current_branch,
        ahead=model.ahead,
        behind=model.behind,
        branch_published=model.branch_published,
        file_status=tuple(
            GitFileStatus(name=item.name, staging=item.staging, worktree=item.worktree, extra=item.extra)
            for item in model.file_status
        ),
    )


# Slack added to a bounded long-poll read (/processes?waitMs, /processes/{id}/wait) so the server's long-poll expiry
# (timeoutMs) normally answers first and a stalled request still cannot hold
# the caller past its budget by more than this.
WAIT_READ_SLACK_SECONDS = 5.0

# Longest server hold of one process wait request: the create hold of
# ``run()`` and every ``/wait`` round. A longer caller budget, or none, is
# waited out in rounds, so no request stays open (and quiet) for the whole
# wait. A ``/wait`` round (or the record read after it) that an intermediary
# drops costs one round, which the wait retries; the create request is never
# retried.
PROCESS_WAIT_ROUND_SECONDS = 30.0


def process_wait_hold(remaining: Optional[float]) -> float:
    """The server hold of one wait round in seconds: the remaining caller
    budget (``None``: no deadline) capped at :data:`PROCESS_WAIT_ROUND_SECONDS`."""
    if remaining is None:
        return PROCESS_WAIT_ROUND_SECONDS
    return min(remaining, PROCESS_WAIT_ROUND_SECONDS)


def process_record_read_timeout(remaining: Optional[float]) -> float:
    """The read bound of the record read that follows a ``timed_out`` wait
    round: one round's hold (never below zero, the budget may be spent) plus
    slack, so it cannot hold the wait longer than a round either."""
    return max(0.0, process_wait_hold(remaining)) + WAIT_READ_SLACK_SECONDS


def bounded_request_timeout(timeout: Optional[float]) -> Optional[float]:
    """Per-request HTTP timeout for a caller budget.

    ``None`` (omitted) keeps the transport default; ``0`` means unbounded and
    must be paired with ``unbounded_read=True`` (a literal ``0`` would otherwise
    be sent as a zero-second deadline); a positive budget is used as is.
    """
    return None if timeout is None or timeout == 0 else timeout


def process_create_spec(
    command: Optional[str],
    *,
    argv: Optional[Sequence[str]],
    code: Optional[str],
    language: Optional[str],
    kind: ProcessKind,
    name: Optional[str],
    session_id: Optional[str],
    cwd: Optional[str],
    env: Optional[Mapping[str, str]],
    user: Optional[str],
    shell: Optional[str],
    login: Optional[bool],
    stdin: StdinMode,
    execution_timeout: Optional[float],
    terminal: Optional[TerminalSize],
    keep_logs: Optional[KeepLogs],
    wait_ms: Optional[int] = None,
    inline_logs: bool = False,
    request_timeout: Optional[float] = None,
    tag: Optional[str] = None,
) -> RequestSpec:
    if command is not None:
        process_command(command)
    if code is not None:
        interpreter_code(code)
    if language is not None:
        interpreter_language(language)
    chosen = [command is not None, argv is not None, code is not None]
    if kind in ("pty", "session") and sum(1 for item in chosen if item) == 0:
        pass
    elif sum(1 for item in chosen if item) != 1:
        # Named after the public method's own parameters: without code this
        # is exec / start, which take command or argv.
        message = (
            "provide exactly one of command or argv"
            if code is None
            else "provide exactly one of command, argv, or code"
        )
        raise create_error(message, 400, "BAD_REQUEST", "SDK")
    if code is not None and user is not None:
        raise UnsupportedOperationError(
            "user is not supported for code processes; the kernel runs as the sandbox user",
            status_code=400,
            code="UNSUPPORTED_OPERATION",
            source="SDK",
        )
    if terminal is not None and kind != "pty":
        raise create_error(
            "terminal cols/rows are only supported for pty processes; use sandbox.pty.start()",
            400,
            "UNSUPPORTED_OPERATION",
            "SDK",
        )
    execution_timeout_ms = None
    if execution_timeout is not None:
        seconds = checked_seconds(execution_timeout, "execution_timeout")
        # 0 and a value above the timer maximum mean no deadline: timeoutMs is
        # omitted (a 0 on the wire is not relied on to mean "no limit").
        if seconds != 0 and not above_timer_maximum(seconds):
            execution_timeout_ms = timeout_millis_from_seconds(seconds, "execution_timeout")
    body: JsonObject = {"kind": kind}
    if command is not None:
        body["shellCommand"] = command
    if argv is not None:
        # A Sequence of strings, but not a str / bytes (a Sequence too), a
        # mapping or a one-shot iterable, refused before any request.
        if (
            not isinstance(argv, collections.abc.Sequence)
            or isinstance(argv, (str, bytes))
            or not argv
            or not all(isinstance(item, str) for item in argv)
        ):
            raise create_error("argv must be a non-empty sequence of strings", 400, "BAD_REQUEST", "SDK")
        body["argv"] = list(argv)
    if code is not None:
        body["code"] = code
    optional: Dict[str, JsonValue] = {
        "language": language,
        "name": name,
        "tag": None if tag is None else process_tag(tag),
        "sessionId": session_id,
        "cwd": cwd,
        "env": None if env is None else _process_env(env),
        "user": user,
        "shell": shell,
        "login": login,
        # Sessions do not accept this process-input parameter.
        "stdin": None if kind == "session" else stdin,
        "timeoutMs": None if kind == "code" else execution_timeout_ms,
        "keepLogs": keep_logs,
    }
    if terminal is not None:
        if not isinstance(terminal, TerminalSize):
            raise create_error("terminal must be a TerminalSize", 400, "BAD_REQUEST", "SDK")
        optional["terminal"] = {
            "cols": terminal_dimension(terminal.cols, "cols"),
            "rows": terminal_dimension(terminal.rows, "rows"),
        }
    body.update({key: value for key, value in optional.items() if value is not None})
    if wait_ms is None:
        return RequestSpec(
            "POST",
            "/processes",
            json_body=body,
            timeout=bounded_request_timeout(request_timeout),
            unbounded_read=request_timeout == 0,
        )
    # waitMs (positive, at most one wait round: ``run()`` caps it at
    # PROCESS_WAIT_ROUND_SECONDS) holds the request. The HTTP read must
    # outlive that hold (hold + slack) so the server's expiry answers first,
    # but the hold still bounds it, so a stalled request cannot hold the
    # caller indefinitely.
    params: Dict[str, JsonValue] = {"waitMs": wait_ms}
    if inline_logs:
        params["logs"] = "text"
    return RequestSpec(
        "POST",
        "/processes",
        params=params,
        json_body=body,
        timeout=wait_ms / 1000 + WAIT_READ_SLACK_SECONDS,
    )


def bare_signal(signal: Optional[str]) -> Optional[str]:
    """The SDK spells signals without the wire's ``SIG`` prefix."""
    if signal is not None and signal.startswith("SIG"):
        return signal[3:]
    return signal


def parse_process(payload: ProcessDto) -> ProcessInfo:
    # An id the SDK builds paths and identities from: empty is malformed.
    if not payload.id:
        raise create_error("expected process response: id is required", 400, "BAD_REQUEST", "SDK")
    raw_kind = enum_str(payload.kind)
    raw_state = enum_str(payload.state)
    raw_stdin = enum_str(payload.stdin)
    raw_keep_logs = enum_str(payload.keep_logs)
    raw_reason = enum_str(payload.reason) if payload.reason is not None else None
    return ProcessInfo(
        id=payload.id,
        kind=_process_info_kind_or_unknown(raw_kind),
        raw_kind=raw_kind,
        state=_process_state_or_unknown(raw_state),
        raw_state=raw_state,
        cwd=payload.cwd,
        stdin=_process_stdin_mode_or_unknown(raw_stdin),
        raw_stdin=raw_stdin,
        keep_logs=_process_keep_logs_or_unknown(raw_keep_logs),
        raw_keep_logs=raw_keep_logs,
        created_at=parse_wire_timestamp(payload.created_at, "process response: createdAt"),
        system=payload.system is True,
        name=payload.name,
        tag=payload.tag,
        pid=int32_field(payload.pid, "pid", "process response"),
        session_id=payload.session_id,
        shell_command=payload.shell_command,
        argv=tuple(payload.argv) if payload.argv is not None else None,
        code=payload.code,
        language=payload.language,
        shell=payload.shell,
        resolved_shell=payload.resolved_shell,
        login=payload.login,
        user=payload.user,
        execution_timeout=timeout_seconds_from_millis(_exact_timeout_ms(payload.timeout_ms)),
        terminal=_parse_terminal(payload.terminal),
        exit_code=int32_field(payload.exit_code, "exitCode", "process response"),
        signal=bare_signal(payload.signal),
        reason=_wait_reason_or_unknown(raw_reason) if raw_reason is not None else None,
        raw_reason=raw_reason,
        started_at=parse_optional_timestamp(payload.started_at, "process response: startedAt"),
        exited_at=parse_optional_timestamp(payload.exited_at, "process response: exitedAt"),
        truncated_head=payload.truncated_head is True,
        first_available_cursor=payload.first_available_cursor,
        last_cursor=payload.last_cursor,
    )


def process_list_spec(
    *,
    state: Optional[ProcessStateFilter],
    kind: Optional[ProcessKind],
    session_id: Optional[str],
    name: Optional[str],
    pid: Optional[int],
    tag: Optional[str] = None,
) -> RequestSpec:
    params: Dict[str, JsonValue] = {}
    for key, value in {
        "state": state,
        "kind": kind,
        "sessionId": session_id,
        "name": name,
        "pid": pid,
        "tag": None if tag is None else process_tag(tag),
    }.items():
        if value is not None:
            params[key] = value
    return RequestSpec("GET", "/processes", params=params)


INVALID_ENV_KEY_REASON: Final = "env key is not a valid variable name"


def check_env_key(key: object) -> str:
    """A sandbox environment variable name (``create(env=...)``,
    ``update_env``): a non-empty string without ``=``, NUL, CR, LF or a
    surrogate code point (no UTF-8 form). Which
    names the platform reserves is checked by the API, which answers with a
    400 naming the key."""
    if not isinstance(key, str):
        raise create_error("env keys must be strings", 400, "BAD_REQUEST", "SDK")
    if not key or any(invalid in key for invalid in ("=", "\0", "\n", "\r")):
        raise create_error(INVALID_ENV_KEY_REASON, 400, "BAD_REQUEST", "SDK")
    if has_surrogate(key):
        raise create_error("env keys must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK")
    return key


def check_env_value(value: object) -> str:
    """A sandbox environment variable value: a string without NUL or a
    surrogate code point (no UTF-8 form)."""
    if not isinstance(value, str):
        raise create_error("env values must be strings", 400, "BAD_REQUEST", "SDK")
    if "\0" in value:
        raise create_error("env values must not contain NUL", 400, "BAD_REQUEST", "SDK")
    if has_surrogate(value):
        raise create_error("env values must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK")
    return value


def _process_env(env: object) -> Dict[str, str]:
    """A process ``env``: a mapping of strings (anything else is refused, not mangled)."""
    if not isinstance(env, Mapping) or not all(
        isinstance(key, str) and isinstance(value, str) for key, value in env.items()
    ):
        raise create_error("env must be a mapping of strings to strings", 400, "BAD_REQUEST", "SDK")
    return dict(env)


_PROCESS_TAG: Final = re.compile(r"[A-Za-z0-9._-]{1,128}")

# ``kill_all()``'s default ``timeout`` and the longest the toolbox takes
# (``timeoutMs`` 1-60000), in seconds.
KILL_ALL_DEFAULT_TIMEOUT_SECONDS: Final = 10
KILL_ALL_MAX_TIMEOUT_SECONDS: Final = 60


def process_command(command: object) -> str:
    """A shell command string, refused before any request otherwise."""
    if not isinstance(command, str):
        raise create_error("command must be a string", 400, "BAD_REQUEST", "SDK")
    return command


def interpreter_code(code: object) -> str:
    """Interpreter source code: a string (empty is allowed)."""
    if not isinstance(code, str):
        raise create_error("code must be a string", 400, "BAD_REQUEST", "SDK")
    return code


def interpreter_language(language: object) -> str:
    """An interpreter language: any non-empty string (the sandbox decides
    which languages it supports)."""
    if not isinstance(language, str) or not language:
        raise create_error("language must be a non-empty string", 400, "BAD_REQUEST", "SDK")
    return language


def process_tag(value: object) -> str:
    """A process tag, as the toolbox takes it: a safe identifier
    (``[A-Za-z0-9._-]``, 1-128 characters, not ``.`` or ``..``). Anything else
    is the SDK's ``BadRequestError`` before any request (as TypeScript's
    ``processTag``)."""
    if not isinstance(value, str) or _PROCESS_TAG.fullmatch(value) is None or value in (".", ".."):
        raise create_error(
            "tag must be 1-128 of the characters A-Z, a-z, 0-9, '.', '_' and '-', and not '.' or '..'",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return value


def process_kill_spec(*, tag: str, timeout: Optional[float]) -> RequestSpec:
    """``POST /processes:kill``. ``timeout`` is more than 0 and at most 60
    seconds, sent as whole milliseconds rounded up; ``None`` keeps the
    toolbox default (10 s). The toolbox has no unbounded wait, so nothing
    above 60 seconds means no limit."""
    body: JsonObject = {"tag": process_tag(tag)}
    wait = float(KILL_ALL_DEFAULT_TIMEOUT_SECONDS)
    if timeout is not None:
        if (
            isinstance(timeout, bool)
            or not isinstance(timeout, (int, float))
            or not 0 < timeout <= KILL_ALL_MAX_TIMEOUT_SECONDS
        ):
            raise create_error(
                f"timeout must be greater than 0 and at most {KILL_ALL_MAX_TIMEOUT_SECONDS} seconds",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        # Rounded up as timeout_millis_from_seconds does: at least 1 ms.
        milliseconds = max(1, math.ceil(round(timeout * 1000, 6)))
        body["timeoutMs"] = milliseconds
        wait = milliseconds / 1000
    return RequestSpec("POST", "/processes:kill", json_body=body, timeout=wait + WAIT_READ_SLACK_SECONDS)


def parse_process_page(payload: ProcessPagePayload) -> ListResult[ProcessInfo]:
    """A ``ProcessListResponse``: ``items`` is required; anything else is the
    malformed-response error."""
    if not isinstance(payload, ProcessListResponse):
        _require_list_field(payload, "items", "process list response")
        payload = expect_process_list_response(payload)
    return ListResult(items=[parse_process(item) for item in payload.items], next_cursor=None)


# The longest duration that is still a bound, in seconds (about 24.8 days):
# the TypeScript SDK's timers cannot arm a longer one, so both SDKs read a
# longer caller budget as no limit, like the client's request timeout.
MAX_BOUNDED_TIMEOUT_SECONDS = 2_147_483.647

#: The same bound in whole seconds: the largest wait a request body carries
#: (both SDKs send this for a wait with no deadline).
MAX_WIRE_WAIT_SECONDS: int = 2_147_483
#: The contract's int32 ceiling (MiB sizes, ports).
INT32_MAX: int = 2_147_483_647
#: The contract's int64 ceiling (a sandbox's version).
INT64_MAX: int = 2**63 - 1
#: The largest integer both SDKs represent exactly (JavaScript's safe
#: integers): an int64 the API accepts, and the largest millisecond value the
#: SDKs put on the wire, so both SDKs refuse the same durations.
MAX_SAFE_INTEGER: int = 2**53 - 1


def checked_seconds(value: object, name: str = "timeout") -> float | int:
    """A finite, non-negative number of seconds, or the SDK's ``BadRequestError``.

    An integer is checked without converting it to float, so one too large
    for a float is still accepted (and then capped by the caller), never an
    ``OverflowError``.
    """
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise create_error(
            f"{name} must be a non-negative finite number of seconds", 400, "BAD_REQUEST", "SDK"
        )
    # Narrowed to int | float from here on.
    if (isinstance(value, float) and not math.isfinite(value)) or value < 0:
        raise create_error(
            f"{name} must be a non-negative finite number of seconds", 400, "BAD_REQUEST", "SDK"
        )
    return value


def timeout_millis_from_seconds(timeout: Optional[float], name: str = "timeout") -> Optional[int]:
    """Whole wire milliseconds for a duration in seconds, rounded up: a
    positive duration is at least 1 ms, so it never reads as ``0``. A duration
    too large to send in milliseconds is the SDK's ``BadRequestError``."""
    if timeout is None:
        return None
    seconds = checked_seconds(timeout, name)
    if seconds == 0:
        return 0
    # The largest wire value both SDKs send exactly (a JavaScript safe integer).
    if seconds * 1000 > MAX_SAFE_INTEGER:
        raise create_error(f"{name} is too large", 400, "BAD_REQUEST", "SDK")
    if isinstance(seconds, int):
        return seconds * 1000
    return max(1, math.ceil(round(seconds * 1000, 6)))


def above_timer_maximum(seconds: float) -> bool:
    """Whether a (checked) duration exceeds the longest bound both SDKs keep:
    such a caller budget or deadline means no limit."""
    return seconds > MAX_BOUNDED_TIMEOUT_SECONDS


def wait_budget(timeout: Optional[float]) -> Optional[float]:
    """A caller wait budget in seconds, validated: ``None`` and ``0`` keep their
    meaning, a budget above :data:`MAX_BOUNDED_TIMEOUT_SECONDS` is no limit (``0``)."""
    if timeout is None:
        return None
    seconds = checked_seconds(timeout)
    return 0 if above_timer_maximum(seconds) else timeout


def wait_budget_seconds(value: object, *, name: str = "timeout") -> float:
    """A wait budget in seconds: ``0.0`` for no deadline (``0``, or a value
    above the timer maximum, an integer too large for a float included), else
    the budget. Anything but a non-negative finite number is the SDK's
    :class:`BadRequestError`; integers are compared without converting them,
    so a huge one never overflows.
    """
    valid = (
        not isinstance(value, bool)
        and isinstance(value, (int, float))
        and value >= 0
        and (isinstance(value, int) or math.isfinite(value))
    )
    if not valid:
        raise create_error(
            f"{name} must be a non-negative finite number of seconds", 400, "BAD_REQUEST", "SDK"
        )
    assert isinstance(value, (int, float))
    return 0.0 if above_timer_maximum(value) else float(value)


def finite_number(value: object) -> TypeGuard[Union[int, float]]:
    """Whether ``value`` is a number a double can carry: an ``int`` or
    ``float`` (not a ``bool``) that is finite. An ``int`` too large for a
    float, which ``JSON.parse`` reads as ``Infinity``, is not; the check
    converts as ``float()`` does, so it never raises ``OverflowError``."""
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return False
    try:
        return math.isfinite(value)
    except OverflowError:
        return False


def _exact_timeout_ms(value: Optional[int]) -> Optional[int]:
    """A process record's ``timeoutMs``: converted to seconds, so it must be
    an integer a double carries exactly (up to 2^53 - 1), as TypeScript reads
    it; anything larger is the malformed-response error."""
    if value is not None and not 0 <= value <= MAX_SAFE_INTEGER:
        raise create_error(
            "expected process response: timeoutMs must be a non-negative safe integer",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return value


def timeout_seconds_from_millis(timeout_millis: JsonValue | None) -> Optional[float]:
    if isinstance(timeout_millis, (int, float)) and not isinstance(timeout_millis, bool):
        return timeout_millis / 1000
    return None


def wait_spec(process_id: str, *, timeout: Optional[float]) -> RequestSpec:
    """One ``/wait`` round. ``timeout`` is the caller's remaining budget in
    seconds (``None``: no deadline); the round holds at most
    :data:`PROCESS_WAIT_ROUND_SECONDS`, and its read is bounded by that hold
    plus slack, so a stalled request ends with the round."""
    hold = process_wait_hold(timeout)
    timeout_millis = timeout_millis_from_seconds(hold)
    return RequestSpec(
        "GET",
        f"/processes/{path_segment(process_id, 'process id')}/wait",
        params={"timeoutMs": timeout_millis},
        timeout=hold + WAIT_READ_SLACK_SECONDS,
    )


def int32_field(
    value: Optional[int], field: str, description: str, *, non_negative: bool = False
) -> Optional[int]:
    """An int32 field (``pid``, ``exitCode``, computer-use geometry), as the
    contract types it; a value outside it is the malformed-response error,
    with TypeScript's messages (``int32`` / ``nonNegativeInt32``)."""
    if value is None:
        return value
    if non_negative and not 0 <= value <= INT32_MAX:
        raise create_error(
            f"expected {description}: {field} must be a non-negative 32-bit integer",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    if not -INT32_MAX - 1 <= value <= INT32_MAX:
        raise create_error(
            f"expected {description}: {field} must be a signed 32-bit integer", 400, "BAD_REQUEST", "SDK"
        )
    return value


def parse_wait(payload: WaitPayload) -> WaitResult:
    raw_reason = enum_str(payload.reason) if payload.reason is not None else None
    return WaitResult(
        reason=_wait_reason_or_unknown(raw_reason) if raw_reason is not None else "unknown",
        exit_code=int32_field(payload.exit_code, "exitCode", "wait result"),
        signal=bare_signal(payload.signal),
        raw_reason=raw_reason,
    )


def logs_spec(
    process_id: str,
    *,
    cursor: Optional[str],
    limit: Optional[int],
    encoding: str,
    follow: bool,
) -> RequestSpec:
    params: Dict[str, JsonValue] = {"encoding": encoding}
    if cursor is not None:
        params["cursor"] = cursor
    if limit is not None:
        params["limit"] = limit
    headers: Dict[str, str] = {}
    if follow:
        params["follow"] = "true"
        # The same headers the TypeScript SDK sends on a followed log.
        headers["Accept"] = "text/event-stream"
        if cursor:
            headers["Last-Event-ID"] = cursor
    return RequestSpec(
        "GET",
        f"/processes/{path_segment(process_id, 'process id')}/logs",
        params=params,
        timeout=None,
        headers=headers,
    )


def _require_list_field(payload: object, field: str, description: str) -> None:
    """A present list field that is not a list, named before the generated
    model iterates it (its own error would not name the field)."""
    if isinstance(payload, dict) and field in payload and not isinstance(payload[field], list):
        raise create_error(f"expected {description}: {field} must be a list", 400, "BAD_REQUEST", "SDK")


def parse_log_page(payload: ProcessLogPayload) -> LogPage:
    """A ``ProcessLogsResponse`` page, checked strictly: ``frames``,
    ``nextCursor``, ``truncatedHead`` and ``eof`` are required, with their
    types; anything else is the malformed-response error."""
    _require_list_field(payload, "frames", "process log page")
    page = payload if isinstance(payload, ProcessLogsResponse) else expect_process_log_page(payload)
    return LogPage(
        items=tuple(_parse_log_frame(item) for item in page.frames),
        next_cursor=page.next_cursor,
        truncated_head=page.truncated_head,
        eof=page.eof,
        first_available_cursor=page.first_available_cursor,
    )


def parse_log_frame(payload: TransportPayload) -> LogFrame:
    """One ``LogFrameDto``, checked strictly."""
    return _parse_log_frame(expect_log_frame_dto(payload))


class SseParser:
    """Push-style SSE frame parser: feed lines, collect events.

    Sans-I/O so one parser serves both a sync and an async line source.
    """

    def __init__(self) -> None:
        self._event = "message"
        self._id: Optional[str] = None
        self._data_parts: List[str] = []
        # The event-stream format drops one U+FEFF at the very start of the
        # stream (TypeScript's TextDecoder does the same); elsewhere it is data.
        self._at_stream_start = True

    def feed(self, raw: str) -> Optional[Tuple[str, JsonObject]]:
        message = self.feed_message(raw)
        return None if message is None else (message[0], expect_object(loads_json(message[1], "SSE event")))

    def feed_message(self, raw: str) -> Optional[Tuple[str, str, Optional[str]]]:
        """A complete message as ``(event, data, id)``: the raw ``data:`` text,
        unparsed, so a consumer parses only the events it knows, and the
        message's ``id:`` line (``None`` without one)."""
        line = raw.rstrip("\r\n")
        if self._at_stream_start:
            self._at_stream_start = False
            line = line.removeprefix("\ufeff")
        if not line:
            if not self._data_parts:
                self._event = "message"
                self._id = None
                return None
            message = (self._event, "\n".join(self._data_parts), self._id)
            self._event = "message"
            self._id = None
            self._data_parts = []
            return message
        if line.startswith(":"):
            return None
        name, _, value = line.partition(":")
        value = value.removeprefix(" ")
        if name == "event":
            self._event = value
        elif name == "data":
            self._data_parts.append(value)
        elif name == "id":
            self._id = value
        return None


def parse_sse_lines(lines: Iterable[str]) -> Iterator[Tuple[str, JsonObject]]:
    parser = SseParser()
    for raw in lines:
        event = parser.feed(raw)
        if event is not None:
            yield event


def sse_json(event: str, data: str, description: str) -> JsonObject:
    """The JSON object a known SSE event carries (empty data reads as ``{}``);
    anything else is the malformed-response error naming the event."""
    if not data:
        return {}
    try:
        payload = loads_json(data, description)
    except ValueError:
        raise create_error(
            f"expected {description}: the data is not JSON", 400, "BAD_REQUEST", "SDK"
        ) from None
    if not isinstance(payload, dict):
        raise create_error(
            f"expected {description}: the data is not a JSON object", 400, "BAD_REQUEST", "SDK"
        )
    return payload


_SSE_LINE_END: Final = re.compile(rb"[\r\n]")


SseLimit = Callable[[int], Optional[int]]
"""An event's byte bound, given the bytes of every frame completed so far
(``None``: no bound); read for every check, so it may change between events."""
SseTooLarge = Callable[[int], Exception]
"""The error for an event past its bound, given the same completed bytes."""


class SseLineSplitter:
    """Sans-I/O splitter of an event-stream body's bytes into lines (CRLF, LF
    or CR), counting the bytes of the event being read as they arrive: once
    they pass ``limit(completed)`` it raises ``too_large(completed)``, so one
    huge or never-terminated event cannot hold more than that. ``completed``
    is every byte of the frames a blank line has ended so far, data-less and
    comment-only frames included, so a caller can bound the whole stream
    (``limit = budget - completed``) as well as each event. The check comes
    before a line is copied or a remainder buffered; a line ended by a CR at
    a chunk's end waits for the next chunk, so the LF of a split CRLF counts
    toward the event it ends. ``last_event_bytes`` is the size of the event a
    blank line just ended, terminators included."""

    def __init__(self) -> None:
        self._pending = bytearray()
        self._received = 0  # bytes consumed so far
        self._event_start = 0  # where the current event's bytes begin
        # A line ended by a CR at a chunk's end, and where it ends.
        self._held: Optional[Tuple[bytes, int]] = None
        self.last_event_bytes = 0

    @property
    def completed_bytes(self) -> int:
        """Every byte of the frames completed so far."""
        return self._event_start

    def feed(self, chunk: bytes, limit: SseLimit, too_large: SseTooLarge) -> Iterator[str]:
        if not chunk:
            return
        base = self._received
        self._received += len(chunk)
        start = 0
        if self._held is not None:
            line, end = self._held
            self._held = None
            if chunk[:1] == b"\n":
                # The LF of a CRLF split across chunks: part of that line.
                start, end = 1, base + 1
            yield from self._line(line, end, limit, too_large)
        while start < len(chunk):
            found = _SSE_LINE_END.search(chunk, start)
            if found is None:
                # Checked before the remainder is buffered.
                self._check(self._received, limit, too_large)
                self._pending += chunk[start:]
                return
            end = found.start()
            terminator = 1
            if chunk[end : end + 1] == b"\r" and chunk[end + 1 : end + 2] == b"\n":
                terminator = 2
            # Checked before the line is copied out of the chunk.
            self._check(base + end + terminator, limit, too_large)
            line = bytes(self._pending) + chunk[start:end]
            self._pending.clear()
            start = end + terminator
            if terminator == 1 and chunk[end : end + 1] == b"\r" and start == len(chunk):
                self._held = (line, base + start)
                return
            yield from self._line(line, base + start, limit, too_large)

    def finish(self, limit: SseLimit, too_large: SseTooLarge) -> Iterator[str]:
        """The line a CR ended at the body's very end, if any."""
        if self._held is not None:
            line, end = self._held
            self._held = None
            yield from self._line(line, end, limit, too_large)

    def _line(self, line: bytes, end: int, limit: SseLimit, too_large: SseTooLarge) -> Iterator[str]:
        self._check(end, limit, too_large)
        if not line:
            self.last_event_bytes = end - self._event_start
            self._event_start = end
        yield line.decode("utf-8", errors="replace")

    def _check(self, position: int, limit: SseLimit, too_large: SseTooLarge) -> None:
        bound = limit(self._event_start)
        if bound is not None and position - self._event_start > bound:
            raise too_large(self._event_start)


async def parse_sse_events_bounded(
    chunks: AsyncIterable[bytes], *, limit: SseLimit, too_large: SseTooLarge
) -> AsyncIterator[Tuple[str, str, Optional[str], int]]:
    """SSE messages as ``(event, data, id, size)`` from an event-stream
    body's bytes, each event bounded by ``limit(completed)`` bytes as they
    arrive (see :class:`SseLineSplitter`); ``size`` is the event's bytes,
    terminators included; the data unparsed (see :func:`sse_json`)."""
    splitter = SseLineSplitter()
    parser = SseParser()

    def messages(lines: Iterator[str]) -> Iterator[Tuple[str, str, Optional[str], int]]:
        for line in lines:
            message = parser.feed_message(line)
            if message is not None:
                yield (*message, splitter.last_event_bytes)

    async for chunk in chunks:
        for message in messages(splitter.feed(chunk, limit, too_large)):
            yield message
    for message in messages(splitter.finish(limit, too_large)):
        yield message


def stream_event_too_large(description: str, limit: int) -> DaytonaError:
    """One stream event over the client's ``max_response_bytes``, which bounds
    every event of a stream as it bounds every buffered response."""
    return create_error(
        f"expected {description}: an event is larger than the {limit}-byte max_response_bytes limit",
        413,
        "PAYLOAD_TOO_LARGE",
        "SDK",
    )


async def parse_sse_lines_async(lines: AsyncIterable[str]) -> AsyncIterator[Tuple[str, JsonObject]]:
    parser = SseParser()
    async for raw in lines:
        event = parser.feed(raw)
        if event is not None:
            yield event


def stdin_spec(process_id: str, data: Union[str, bytes], *, eof: bool) -> RequestSpec:
    body: JsonObject = {"eof": eof}
    if isinstance(data, bytes):
        body["data"] = base64.b64encode(data).decode("ascii")
        body["encoding"] = "base64"
    else:
        body["data"] = data
    return RequestSpec("POST", f"/processes/{path_segment(process_id, 'process id')}/stdin", json_body=body)


PROCESS_SIGNALS: Final[tuple[str, ...]] = get_args(ProcessSignal)

# The longest escalation delay the toolbox takes (``escalateAfterMs``).
ESCALATE_AFTER_MAX_MS: Final = 600_000


def process_signal_name(value: object, name: str) -> str:
    """A signal the SDK can send: a bare name (``TERM``, not ``SIGTERM``),
    matched case-insensitively and sent upper-case."""
    # ASCII only: Unicode case mapping would read "kıll" as KILL.
    signal = value.upper() if isinstance(value, str) and value.isascii() else None
    if signal not in PROCESS_SIGNALS:
        raise create_error(
            f"{name} must be one of {', '.join(PROCESS_SIGNALS)} (a bare name, without the SIG prefix), "
            f"got {value!r}",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return signal


def signal_spec(
    process_id: str,
    *,
    signal: object,
    escalate_after: Optional[float],
    escalate_to: object,
) -> RequestSpec:
    """``kill()``'s request. ``escalate_to`` is ``None`` when the caller
    omitted it (``KILL`` when escalating); naming it without
    ``escalate_after`` is refused, as it would never be sent."""
    # The wire takes SIGTERM-style names; the SDK surface uses bare names
    # (TERM/INT/...) in both languages, so the prefix is added here.
    body: JsonObject = {"signal": f"SIG{process_signal_name(signal, 'signal')}"}
    if escalate_after is None:
        if escalate_to is not None:
            raise create_error("escalate_to needs escalate_after", 400, "BAD_REQUEST", "SDK")
    else:
        seconds = checked_seconds(escalate_after, "escalate_after")
        # Rounded up to whole milliseconds, as sent, before the cap applies.
        escalate_after_ms = (
            ESCALATE_AFTER_MAX_MS + 1
            if seconds > ESCALATE_AFTER_MAX_MS
            else timeout_millis_from_seconds(seconds, "escalate_after")
        )
        if escalate_after_ms is None or escalate_after_ms > ESCALATE_AFTER_MAX_MS:
            raise create_error(
                f"escalate_after must be at most {ESCALATE_AFTER_MAX_MS // 1000} seconds",
                400,
                "BAD_REQUEST",
                "SDK",
            )
        body["escalateAfterMs"] = escalate_after_ms
        target = "KILL" if escalate_to is None else process_signal_name(escalate_to, "escalate_to")
        body["escalateTo"] = f"SIG{target}"
    return RequestSpec("POST", f"/processes/{path_segment(process_id, 'process id')}/signals", json_body=body)


# The sandbox daemon's own ports: the API never makes them preview ports.
RESERVED_PREVIEW_PORTS: Final = (2280, 2281, 22220)


def preview_port(port: object) -> int:
    """A port a preview endpoint, preview URL or access token may name:
    1-65535, except the sandbox daemon's reserved ports."""
    if not isinstance(port, int) or isinstance(port, bool) or not 1 <= port <= 65535:
        raise create_error(f"port must be an integer in 1..65535, got {port!r}", 400, "BAD_REQUEST", "SDK")
    if port in RESERVED_PREVIEW_PORTS:
        raise create_error(
            f"port {port} is reserved for the sandbox daemon and is never a preview port",
            400,
            "BAD_REQUEST",
            "SDK",
        )
    return port


def check_labels(labels: Mapping[str, str]) -> None:
    """Refuse labels the API cannot read, before any request, with the
    messages of TypeScript's ``assertLabelKeys``: an empty key, then a key or
    a value with a surrogate code point (no UTF-8 form), in label order."""
    if "" in labels:
        raise create_error("label keys must not be empty", 400, "BAD_REQUEST", "SDK")
    for key, value in labels.items():
        if has_surrogate(key):
            raise create_error("label keys must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK")
        if has_surrogate(value):
            raise create_error("label values must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK")


# The largest terminal dimension the sandbox takes (an unsigned 16-bit value).
TERMINAL_DIMENSION_MAX: Final = 65535


def terminal_dimension(value: object, name: str) -> int:
    """A terminal's ``cols`` / ``rows``: an integer from 1 to 65535."""
    if isinstance(value, bool) or not isinstance(value, int) or not 1 <= value <= TERMINAL_DIMENSION_MAX:
        raise create_error(
            f"{name} must be an integer between 1 and {TERMINAL_DIMENSION_MAX}", 400, "BAD_REQUEST", "SDK"
        )
    return value


def resize_spec(process_id: str, *, cols: int, rows: int) -> RequestSpec:
    cols = terminal_dimension(cols, "cols")
    rows = terminal_dimension(rows, "rows")
    return RequestSpec(
        "POST",
        f"/processes/{path_segment(process_id, 'process id')}/resize",
        json_body={"cols": cols, "rows": rows},
    )


def delete_process_spec(process_id: str) -> RequestSpec:
    return RequestSpec("DELETE", f"/processes/{path_segment(process_id, 'process id')}")


def file_download_spec(path: str, *, timeout: Optional[float]) -> RequestSpec:
    return RequestSpec("GET", "/files/download", params={"path": path}, timeout=timeout, transfer=True)


def file_upload_spec(
    path: str, content: bytes, *, timeout: Optional[float], atomic: bool = False
) -> RequestSpec:
    name = path.rsplit("/", 1)[-1] or "file"
    params: Dict[str, JsonValue] = {"path": path}
    if atomic:
        params["atomic"] = True
    return RequestSpec(
        "POST",
        "/files/upload",
        params=params,
        files={"file": (name, content)},
        timeout=timeout,
        transfer=True,
    )


def file_bulk_upload_spec(
    files: Mapping[str, bytes], *, timeout: Optional[float], atomic: bool = False
) -> RequestSpec:
    parts: Dict[str, MultipartPart] = {}
    for index, (path, content) in enumerate(files.items()):
        name = path.rsplit("/", 1)[-1] or "file"
        parts[f"files[{index}].path"] = (None, path)
        parts[f"files[{index}].file"] = (name, content)
    params: Dict[str, JsonValue] = {}
    if atomic:
        params["atomic"] = True
    return RequestSpec(
        "POST", "/files/bulk-upload", params=params, files=parts, timeout=timeout, transfer=True
    )


def bulk_download_spec(paths: Sequence[str], *, timeout: Optional[float]) -> RequestSpec:
    """Each path is asked for once: the sandbox answers one part per path."""
    return RequestSpec(
        "POST",
        "/files/bulk-download",
        json_body={"paths": list(dict.fromkeys(paths))},
        timeout=timeout,
        transfer=True,
    )


def parse_bulk_write_result(payload: JsonValue) -> BulkWriteResult:
    """A ``BulkUploadResponse``: ``files`` (each with ``path`` and ``bytes``)
    and ``errors`` are required; anything else is the malformed-response error."""
    _require_list_field(payload, "files", "bulk upload response")
    model = _expect_model_from_dict(
        payload, BulkUploadResponse, "bulk upload response", BulkUploadResponse.from_dict
    )
    return BulkWriteResult(
        files=tuple(BulkWriteFile(path=item.path, bytes=item.bytes) for item in model.files),
        errors=tuple(model.errors),
    )


def parse_file_match(payload: JsonValue) -> FileMatch:
    model = _expect_model_from_dict(payload, MatchModel, "grep match", MatchModel.from_dict)
    return FileMatch(file=model.file, line=model.line, content=model.content)


def _string_list(value: JsonValue, field: str, description: str) -> List[str]:
    if not isinstance(value, list):
        problem = "is required" if value is None else "must be a list"
        raise create_error(f"expected {description}: {field} {problem}", 400, "BAD_REQUEST", "SDK")
    strings: List[str] = []
    for index, item in enumerate(value):
        if not isinstance(item, str):
            raise create_error(
                f"expected {description}: {field}[{index}] must be a string", 400, "BAD_REQUEST", "SDK"
            )
        strings.append(item)
    return strings


def _search_skipped(payload: JsonObject, description: str) -> Tuple[str, ...]:
    # Absent from daemons that predate the field: nothing was reported skipped.
    raw = payload.get("skipped")
    return () if raw is None else tuple(_string_list(raw, "skipped", description))


def parse_grep_response(payload: TransportPayload) -> FileSearchResult[FileMatch]:
    """``GET /files/find``: ``{items, skipped}``, or the bare ``Match`` array
    daemons sent before ``skipped`` existed."""
    description = "grep response"
    skipped: Tuple[str, ...] = ()
    raw_items: List[JsonValue]
    if isinstance(payload, list):
        raw_items = payload
    elif isinstance(payload, dict):
        listed = payload.get("items")
        if not isinstance(listed, list):
            problem = "is required" if listed is None else "must be a list"
            raise create_error(f"expected {description}: items {problem}", 400, "BAD_REQUEST", "SDK")
        raw_items = listed
        skipped = _search_skipped(payload, description)
    else:
        raise create_error(f"expected {description}", 400, "BAD_REQUEST", "SDK")
    for index, item in enumerate(raw_items):
        if not isinstance(item, dict):
            raise create_error(
                f"expected {description}: items[{index}] must be an object", 400, "BAD_REQUEST", "SDK"
            )
    return FileSearchResult(items=[parse_file_match(item) for item in raw_items], skipped=skipped)


def parse_glob_response(payload: TransportPayload) -> FileSearchResult[str]:
    """``GET /files/search``: ``{files, skipped}``."""
    description = "glob response"
    if not isinstance(payload, dict):
        raise create_error(f"expected {description}", 400, "BAD_REQUEST", "SDK")
    files = _string_list(payload.get("files"), "files", description)
    return FileSearchResult(items=files, skipped=_search_skipped(payload, description))


def parse_replace_result(payload: JsonValue) -> ReplaceResult:
    model = _expect_model_from_dict(
        payload, ReplaceResultModel, "replace result", ReplaceResultModel.from_dict
    )
    return ReplaceResult(file=model.file, success=model.success, error=model.error)


def parse_bulk_read_result(
    content: bytes, *, paths: Sequence[str], content_type: Optional[str] = None
) -> BulkReadResult:
    """The answer to a bulk download of ``paths``: one ``file`` or ``error``
    part per requested path, keyed (``files``) and named (``errors[].path``)
    by the path as it was requested. A part for a path that was not
    requested, a second part for a path, a missing path, a part without a
    name and data after the closing delimiter are the malformed-response
    error; a named part of another kind is skipped. An ``error`` part right
    after the ``file`` part of the same path is a failure while that file was
    sent: the error is reported and the incomplete file is not."""
    matcher = _BulkReadMatcher(paths)
    files: Dict[str, bytes] = {}
    errors: List[BulkReadError] = []
    previous_file: Optional[str] = None
    for headers, body in _parse_multipart(content, _multipart_boundary(content_type)):
        raw_disposition = headers.get("content-disposition", b"")
        try:
            disposition = raw_disposition.decode("utf-8")
        except UnicodeDecodeError:
            raise _invalid_disposition() from None
        params = _content_disposition_params(disposition) if disposition else {}
        part_name = params.get("name", "")
        if not part_name:
            # No version of the response has one: file content cut the part short.
            raise create_error("bulk download response has a part without a name", 400, "BAD_REQUEST", "SDK")
        if part_name == "file":
            path = _content_disposition_filename(params)
            if path is None:
                raise create_error("multipart file part missing filename", 400, "BAD_REQUEST", "SDK")
            previous_file = matcher.take(path)
            files[previous_file] = body
            continue
        if part_name == "error":
            entry = _bulk_read_error(body)
            if previous_file is not None and _BulkReadMatcher.names(entry.path, previous_file):
                del files[previous_file]
                requested = previous_file
            else:
                requested = matcher.take(entry.path)
            errors.append(
                BulkReadError(path=requested, message=entry.message, code=entry.code, source=entry.source)
            )
        previous_file = None
    matcher.finish()
    return BulkReadResult(files=files, errors=tuple(errors))


class _BulkReadMatcher:
    """Pairs each part of a bulk download response with one requested path.

    A part names its path as requested, or, from a Windows sandbox, with
    every ``/`` written as a backslash."""

    def __init__(self, paths: Sequence[str]) -> None:
        self._unanswered = dict.fromkeys(paths)
        self._windows: Dict[str, List[str]] = {}
        for path in self._unanswered:
            spelling = path.replace("/", "\\")
            if spelling != path:
                self._windows.setdefault(spelling, []).append(path)
        self._known = {*self._unanswered, *self._windows}

    @staticmethod
    def names(spelling: str, requested: str) -> bool:
        return spelling in (requested, requested.replace("/", "\\"))

    def take(self, spelling: str) -> str:
        """The requested path ``spelling`` answers, marked answered."""
        candidates = [spelling, *self._windows.get(spelling, ())]
        for path in candidates:
            if path in self._unanswered:
                del self._unanswered[path]
                return path
        if spelling in self._known:
            raise create_error(
                f"bulk download response has a second part for {spelling}", 400, "BAD_REQUEST", "SDK"
            )
        raise create_error(
            f"bulk download response has a part for {spelling}, which was not requested",
            400,
            "BAD_REQUEST",
            "SDK",
        )

    def finish(self) -> None:
        for path in self._unanswered:
            raise create_error(f"bulk download response has no part for {path}", 400, "BAD_REQUEST", "SDK")


def _bulk_read_error(body: bytes) -> BulkReadError:
    """One bulk-download error part: a JSON object with string ``path`` and
    ``message`` (``code`` / ``source`` strings when present)."""
    description = "bulk download error part"
    try:
        payload = loads_json(body.decode("utf-8"), description)
    except (UnicodeDecodeError, ValueError):
        raise create_error(
            f"expected {description}: the data is not JSON", 400, "BAD_REQUEST", "SDK"
        ) from None
    if not isinstance(payload, dict):
        raise create_error(f"expected {description}", 400, "BAD_REQUEST", "SDK")
    for name in ("path", "message"):
        if not isinstance(payload.get(name), str):
            raise create_error(f"expected {description}: {name} must be a string", 400, "BAD_REQUEST", "SDK")
    for name in ("code", "source"):
        if payload.get(name) is not None and not isinstance(payload.get(name), str):
            raise create_error(f"expected {description}: {name} must be a string", 400, "BAD_REQUEST", "SDK")
    return BulkReadError(
        path=payload["path"],
        message=payload["message"],
        code=_optional_str(payload.get("code")),
        source=_optional_str(payload.get("source")),
    )


def list_shape(
    payload: TransportPayload, *, description: str = "list response"
) -> Tuple[List[JsonObject], Optional[str]]:
    """The items of a list response: a bare array or an envelope whose
    ``items`` is an array; anything else is malformed."""
    items: List[JsonValue]
    if isinstance(payload, list):
        items = payload
        cursor_holder: JsonObject = {}
    else:
        cursor_holder = expect_object(payload)
        raw_items = cursor_holder.get("items")
        if not isinstance(raw_items, list):
            problem = "is required" if raw_items is None else "must be a list"
            raise create_error(f"expected {description}: items {problem}", 400, "BAD_REQUEST", "SDK")
        items = raw_items
    obj = cursor_holder
    for index, item in enumerate(items):
        if not isinstance(item, dict):
            raise create_error(
                f"expected {description}: items[{index}] must be an object", 400, "BAD_REQUEST", "SDK"
            )
    # A present cursor of the wrong type would silently end pagination.
    cursor = obj.get("nextCursor")
    if cursor is not None and not isinstance(cursor, str):
        raise create_error(f"expected {description}: nextCursor must be a string", 400, "BAD_REQUEST", "SDK")
    return [expect_object(item) for item in items], cursor or None


_SEARCH_LIST_FIELDS = ("sandbox_class", "region")
_SEARCH_BOOLEAN_FIELDS = ("persistent", "spot")
_SEARCH_NUMBER_FIELDS = ("min_cores", "max_cores")
_SEARCH_INTEGER_FIELDS = ("min_memory_mib", "max_memory_mib", "min_disk_mib", "max_disk_mib")
_SEARCH_CHOICES: Dict[str, Tuple[str, ...]] = {
    "sort": get_args(SearchSort),
    "order": get_args(SearchOrder),
}
_SEARCH_TIMESTAMP_FIELDS = (
    "created_start_at",
    "created_end_at",
    "updated_start_at",
    "updated_end_at",
    "last_activity_start_at",
    "last_activity_end_at",
)
_SEARCH_WIRE_NAMES = {"states": "status", "sandbox_class": "class", "region": "region_ids"}


# SDK sandbox state -> the API status names it covers (the search ``status`` filter).
_STATE_WIRE_STATUSES: Dict[str, Tuple[str, ...]] = {
    "queued": ("queued",),
    "creating": ("pending", "assigned"),
    "starting": ("booting",),
    "started": ("running",),
    "pausing": ("pausing",),
    "paused": ("paused",),
    "stopping": ("stopping",),
    "stopped": ("stopped",),
    "destroying": ("deleting",),
    "destroyed": ("deleted",),
    "error": ("failed", "lost"),
}


def _wire_statuses(states: object) -> str:
    """The search ``status`` filter for SDK states: each state's API status names, comma-joined."""
    if isinstance(states, str):
        items: list[object] = [states]
    elif isinstance(states, Sequence) and not isinstance(states, (bytes, bytearray)):
        items = list(states)
    else:
        raise create_error(
            "states must be a sandbox state or a list of sandbox states", 400, "BAD_REQUEST", "SDK"
        )
    if not items:
        raise create_error("states must name at least one sandbox state", 400, "BAD_REQUEST", "SDK")
    wire: list[str] = []
    for state in items:
        statuses = _STATE_WIRE_STATUSES.get(state) if isinstance(state, str) else None
        if statuses is None:
            if not isinstance(state, str):
                raise create_error("states entries must be strings", 400, "BAD_REQUEST", "SDK")
            # As JSON.stringify: non-ASCII literal, a lone surrogate escaped
            # (it has no UTF-8 form, so printing the message would fail).
            shown = json.dumps(state, ensure_ascii=False).encode("utf-8", "backslashreplace").decode("utf-8")
            raise create_error(
                f"states entries must be known sandbox states, got {shown}", 400, "BAD_REQUEST", "SDK"
            )
        wire.extend(status for status in statuses if status not in wire)
    return ",".join(wire)


def search_timestamp(value: SearchTimestamp) -> str:
    """The wire form of a search bound, as TypeScript's ``searchTimestamp``.

    A string is checked (an RFC 3339 timestamp without a leap second) and sent
    exactly as written. A ``datetime`` is sent in UTC, so its UTC instant must
    fall in years 0001-9999; a naive one (``utcoffset()`` is ``None``, a
    ``tzinfo`` that returns ``None`` included) is taken as UTC. Anything else,
    and a ``datetime`` whose conversion fails (its ``tzinfo`` raising, an
    instant outside years 0001-9999 in UTC) or whose rendered form fails the
    string rule, is the same :class:`BadRequestError`, before any request: as
    TypeScript's ``Date`` branch, the rendered form is checked like a string.
    """
    invalid = create_error(
        "timestamp bounds must be a datetime or an RFC 3339 timestamp without a leap second"
        " (year 0001-9999, a real calendar date)",
        400,
        "BAD_REQUEST",
        "SDK",
    )
    if isinstance(value, datetime):
        rendered: object
        try:
            # Only the calls on the caller's object: a tzinfo may raise anything,
            # and a datetime subclass may render anything.
            aware = value if value.utcoffset() is not None else value.replace(tzinfo=timezone.utc)
            rendered = aware.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")
        except Exception as error:
            raise invalid from error
        if isinstance(rendered, str) and rfc3339_timestamp(rendered):
            return rendered
        raise invalid
    # An RFC 3339 timestamp without a leap second (the contract's date-time), the same rule TypeScript checks.
    if isinstance(value, str) and rfc3339_timestamp(value):
        return value
    raise invalid


def _comma_list(name: str, value: object) -> str:
    # A string or a sequence of strings (not a mapping, whose keys would be
    # sent), as TypeScript takes a string or an array.
    if isinstance(value, str):
        items: list[object] = [value]
    elif isinstance(value, Sequence) and not isinstance(value, (bytes, bytearray)):
        items = list(value)
    else:
        raise create_error(f"{name} must be a string or a list of strings", 400, "BAD_REQUEST", "SDK")
    # An empty list is not "no filter": the server reads an empty parameter as
    # absent, so `status=[]` would silently become an unfiltered search (and
    # change `list()` pagination). Refuse it here, like `[""]`.
    if not items:
        raise create_error(f"{name} must name at least one value", 400, "BAD_REQUEST", "SDK")
    texts: list[str] = []
    for item in items:
        if not isinstance(item, str) or not item or "," in item:
            raise create_error(
                f"{name} entries must be non-empty strings without commas", 400, "BAD_REQUEST", "SDK"
            )
        texts.append(item)
    return ",".join(texts)


def region_filter(region: str) -> str:
    """One selected region as the search ``region_ids`` filter (as TypeScript's
    ``regionFilter``): a comma would name several regions, so it is refused."""
    return _comma_list("region", region)


def has_surrogate(value: str) -> bool:
    """Whether ``value`` holds a surrogate code point, which has no UTF-8 form
    (the HTTP client would raise ``UnicodeEncodeError`` encoding it)."""
    return any("\ud800" <= char <= "\udfff" for char in value)


def query_text(value: str, name: str) -> str:
    """A caller string sent as a query value: one with a lone surrogate is
    :class:`BadRequestError` naming ``name``, before any request, as in TypeScript."""
    if has_surrogate(value):
        raise create_error(f"{name} must not contain a lone surrogate", 400, "BAD_REQUEST", "SDK")
    return value


# What is trimmed from both ends of a ``DAYTONA_*`` environment value, the
# same set in every SDK: Python's whitespace (``str.isspace``) and U+FEFF, the
# byte order mark an editor or a file read can leave in front of a value.
AMBIENT_TRIM: Final = (
    "\t\n\x0b\x0c\r\x1c\x1d\x1e\x1f \x85\xa0\u1680"
    "\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a"
    "\u2028\u2029\u202f\u205f\u3000\ufeff"
)


def ambient_text(value: Optional[str]) -> str:
    """An environment value with :data:`AMBIENT_TRIM` trimmed from both ends
    (``""`` for an unset one)."""
    return (value or "").strip(AMBIENT_TRIM)


def header_text(value: str, name: str) -> str:
    """A caller string sent as a header value: non-empty printable ASCII with
    no leading or trailing whitespace, else :class:`BadRequestError` naming
    ``name``, before any request. It is never stripped: an idempotency key or
    an ETag the SDK altered would not be the caller's value. TypeScript applies
    the same rule (``headerText``), so both SDKs refuse the same values:
    neither sends header bytes the other would not, and neither fails with a
    transport error (the HTTP client refuses padded header values) for one.
    ``region`` is checked through :func:`region_selector`, which first takes a
    blank value or ``local`` as the default region (not sent)."""
    if not value:
        raise create_error(f"{name} must be a non-empty string", 400, "BAD_REQUEST", "SDK")
    if not all(" " <= char <= "~" for char in value):
        raise create_error(f"{name} must be printable ASCII", 400, "BAD_REQUEST", "SDK")
    if value[0] == " " or value[-1] == " ":
        raise create_error(f"{name} must have no leading or trailing whitespace", 400, "BAD_REQUEST", "SDK")
    return value


#: The longest idempotency key the API accepts, in bytes (a key is printable
#: ASCII, so also in characters).
MAX_IDEMPOTENCY_KEY_BYTES: Final = 256


def idempotency_key_text(value: object, name: str = "idempotency_key") -> str:
    """An explicit idempotency key: a string
    that follows :func:`header_text`'s rule and is at most 256 bytes, else
    :class:`BadRequestError` naming ``name``, before any request. TypeScript
    and Go apply the same rule."""
    if not isinstance(value, str):
        raise create_error(f"{name} must be a string", 400, "BAD_REQUEST", "SDK")
    header_text(value, name)
    if len(value) > MAX_IDEMPOTENCY_KEY_BYTES:
        raise create_error(
            f"{name} must be at most {MAX_IDEMPOTENCY_KEY_BYTES} bytes", 400, "BAD_REQUEST", "SDK"
        )
    return value


def region_selector(region: object, name: str = "region") -> Optional[str]:
    """The region ``create*()``, ``create_from_build()``, ``find_by_name()``
    and ``images.build()`` / ``pull()`` select: ``None``, a blank or
    whitespace-only string, or ``local`` in any letter case and with any
    surrounding whitespace select the default region and are not sent (no
    ``x-daytona-region`` header, no ``region_id`` field); any other value is
    sent as given and must follow :func:`header_text`'s rule (printable ASCII,
    no leading or trailing whitespace). As TypeScript's ``selectRegion``. The
    reservation calls send ``region`` as given, since their contract reads a
    blank value or ``local`` as no region; the search and Mac-catalog filters
    list regions, where ``local`` has no meaning."""
    if region is None:
        return None
    if not isinstance(region, str):
        raise create_error(f"{name} must be a string", 400, "BAD_REQUEST", "SDK")
    if not region.strip() or region.strip().lower() == "local":
        return None
    return header_text(region, name)


def path_segment(value: object, name: str) -> str:
    """Every id or name a call puts into a request path (client, lifecycle,
    platform services and toolbox alike) as one percent-encoded segment: a
    string (else "must be a string") that is not blank by Python's whitespace
    (else "must be a non-empty string"), is not ``.`` or ``..`` (see
    :func:`refuse_dot_segment`) and has no surrogate code point (no UTF-8
    form; ``quote()`` would raise ``UnicodeEncodeError``). A Python string
    holds code points, so two surrogate code points are no astral character
    and are refused as well; astral characters are kept. Each is a
    :class:`BadRequestError` naming ``name``, before any request, with the
    messages of TypeScript's ``pathSegment``."""
    if not isinstance(value, str):
        raise create_error(f"{name} must be a string", 400, "BAD_REQUEST", "SDK")
    if not value.strip():
        raise create_error(f"{name} must be a non-empty string", 400, "BAD_REQUEST", "SDK")
    refuse_dot_segment(value, name)
    if has_surrogate(value):
        raise create_error(f"{name} must not contain a surrogate code point", 400, "BAD_REQUEST", "SDK")
    return quote(value, safe="")


# Hosts a plain ``http`` URL from the API may name whatever the API URL is
# (brackets removed, case aside); build-log URLs use the same list.
_LOOPBACK_HOSTS: Final = frozenset({"localhost", "127.0.0.1", "::1"})


def api_supplied_url_allowed(url: str, api_url: Optional[str]) -> bool:
    """Whether the client may send to ``url``, a URL the API returned (a
    toolbox proxy URL, a build-context part URL), checked exactly as given:
    no ASCII control character, no backslash, no leading or trailing space, a
    host, and ``https``, or plain ``http`` to a loopback host (``localhost``,
    ``127.0.0.1``, ``::1``, as written, case aside) or when the client's own
    API URL ``api_url`` is plain ``http``. The TypeScript and Go SDKs apply the
    same rule. For the loopback exception, the host httpx connects to must be
    that loopback host too."""
    if url != url.strip(" ") or re.search(r"[\x00-\x1f\x7f\\]", url):
        return False
    try:
        target = urlsplit(url)
        scheme = target.scheme.lower()
        host = target.hostname
    except ValueError:
        return False
    if not host:
        return False
    if scheme == "https":
        return True
    if scheme != "http":
        return False
    if host in _LOOPBACK_HOSTS and _httpx_host(url) == host:
        return True
    try:
        return api_url is not None and urlsplit(api_url).scheme.lower() == "http"
    except ValueError:
        return False


def _httpx_host(url: str) -> Optional[str]:
    """The host httpx sends ``url`` to (lowercased), or ``None`` when httpx
    refuses it. httpx only parses here (no I/O): the transport sends with it,
    so the loopback exception is held to the host it reads."""
    try:
        return httpx.URL(url).host.lower()
    except (httpx.InvalidURL, ValueError):
        return None


def page_params(cursor: object, limit: object) -> Dict[str, JsonValue]:
    """The ``cursor`` / ``limit`` query of a list: a string cursor and an
    integer limit from 1 to 200 (the contract's range), else
    :class:`BadRequestError` naming the parameter, before any request."""
    params: Dict[str, JsonValue] = {}
    if cursor is not None:
        if not isinstance(cursor, str):
            raise create_error("cursor must be a string", 400, "BAD_REQUEST", "SDK")
        params["cursor"] = query_text(cursor, "cursor")
    if limit is not None:
        if isinstance(limit, bool) or not isinstance(limit, int) or not 1 <= limit <= 200:
            raise create_error("limit must be an integer from 1 to 200", 400, "BAD_REQUEST", "SDK")
        params["limit"] = limit
    return params


def optional_query_text(value: object, name: str) -> Optional[str]:
    """A string query filter, or ``None``; anything else is :class:`BadRequestError`."""
    if value is None:
        return None
    if not isinstance(value, str):
        raise create_error(f"{name} must be a string", 400, "BAD_REQUEST", "SDK")
    return query_text(value, name)


def search_params(query: SearchSandboxesOptions) -> Dict[str, JsonValue]:
    """Wire query for ``GET /sandboxes/search``: lists comma-joined, labels JSON, timestamps RFC 3339."""
    params: Dict[str, JsonValue] = {}
    for f in fields(query):
        value = getattr(query, f.name)
        if value is None:
            continue
        wire = _SEARCH_WIRE_NAMES.get(f.name, f.name)
        if f.name == "states":
            params[wire] = _wire_statuses(value)
        elif f.name in _SEARCH_LIST_FIELDS:
            joined = _comma_list(f.name, value)
            # The contract's classes only: SDK inputs are closed.
            if f.name == "sandbox_class" and any(
                item not in ("linux", "macos", "gpu") for item in joined.split(",")
            ):
                raise create_error(
                    'sandbox_class entries must be "linux", "macos" or "gpu"', 400, "BAD_REQUEST", "SDK"
                )
            params[wire] = query_text(joined, f.name)
        elif f.name == "labels":
            if not isinstance(value, Mapping) or not all(
                isinstance(key, str) and isinstance(item, str) for key, item in value.items()
            ):
                raise create_error("labels must be a mapping of string to string", 400, "BAD_REQUEST", "SDK")
            if not value:
                raise create_error("labels must name at least one pair", 400, "BAD_REQUEST", "SDK")
            check_labels(value)
            params[wire] = json.dumps(dict(value), separators=(",", ":"))
        elif f.name in _SEARCH_TIMESTAMP_FIELDS:
            params[wire] = query_text(search_timestamp(value), f.name)
        elif f.name in _SEARCH_BOOLEAN_FIELDS:
            if not isinstance(value, bool):
                raise create_error(f"{f.name} must be a boolean", 400, "BAD_REQUEST", "SDK")
            params[wire] = "true" if value else "false"
        elif f.name in _SEARCH_NUMBER_FIELDS:
            if not finite_number(value):
                raise create_error(f"{f.name} must be a finite number", 400, "BAD_REQUEST", "SDK")
            params[wire] = value
        elif f.name in _SEARCH_INTEGER_FIELDS:
            # An int64 both SDKs carry exactly.
            if isinstance(value, bool) or not isinstance(value, int) or abs(value) > MAX_SAFE_INTEGER:
                raise create_error(f"{f.name} must be an integer", 400, "BAD_REQUEST", "SDK")
            params[wire] = value
        elif f.name in _SEARCH_CHOICES:
            # The contract's values only: SDK inputs are closed.
            if value not in _SEARCH_CHOICES[f.name]:
                choices = ", ".join(_SEARCH_CHOICES[f.name])
                raise create_error(f"{f.name} must be one of {choices}", 400, "BAD_REQUEST", "SDK")
            params[wire] = value
        elif f.name in ("cursor", "limit"):
            params.update(
                page_params(value if f.name == "cursor" else None, value if f.name == "limit" else None)
            )
        else:
            params[wire] = optional_query_text(value, f.name)
    return params


def parse_search_page(
    payload: JsonValue,
    check_item: Callable[[JsonValue], object],
    item_field: str = "sandboxes",
) -> Tuple[List[JsonObject], Optional[str], int, SearchTotalRelation, str]:
    """Split a search response into items, cursor, total, and relation.

    The search contract is an object with an ``item_field`` array (``sandboxes``
    by default, or ``secrets`` / ``volumes``) of objects, each checked by
    ``check_item`` as a detail is, a
    non-negative integer ``total``, a string ``total_relation`` and a string or null
    ``next_cursor``. Anything else is the SDK's own :class:`BadRequestError`
    naming the field, never an empty or truncated page — an ``items`` array is
    NOT accepted as a stand-in. Unknown extra fields are tolerated.
    """

    def malformed(detail: str) -> Exception:
        return create_error(f"search response {detail}", 400, "BAD_REQUEST", "SDK")

    if not isinstance(payload, dict):
        raise malformed("is not a JSON object")
    raw_items = payload.get(item_field)
    if not isinstance(raw_items, list):
        raise malformed(f"is missing the {item_field} array")
    for item in raw_items:
        check_item(item)
    items = [expect_object(item) for item in raw_items]
    total = payload.get("total")
    if total is None:
        raise malformed("is missing its total")
    if not isinstance(total, int) or not finite_number(total):
        raise malformed("has a total that is not an integer")
    if total < 0:
        # The contract's int64 with minimum 0.
        raise malformed("has a negative total")
    raw_total_relation = payload.get("total_relation")
    if raw_total_relation is None:
        raise malformed("is missing its total_relation")
    if not isinstance(raw_total_relation, str):
        raise malformed("has a total_relation that is not a string")
    # A cursor of the wrong type would silently end search() / find_by_name() early.
    cursor = payload.get("next_cursor")
    if cursor is not None and not isinstance(cursor, str):
        raise malformed("has a next_cursor that is not a string")
    total_relation: SearchTotalRelation = (
        raw_total_relation if raw_total_relation == "eq" or raw_total_relation == "gte" else "unknown"
    )
    return items, cursor, total, total_relation, raw_total_relation


def sandbox_state(status: Optional[str]) -> SandboxState:
    states: dict[str, SandboxState] = {
        "queued": "queued",
        "pending": "creating",
        "assigned": "creating",
        "booting": "starting",
        "running": "started",
        "pausing": "pausing",
        "paused": "paused",
        "stopping": "stopping",
        "stopped": "stopped",
        "deleting": "destroying",
        "deleted": "destroyed",
        "failed": "error",
        "lost": "error",
    }
    return "unknown" if status is None else states.get(status, "unknown")


def artifact_ref_from_wire(value: object) -> ImageRef | SnapshotRef | None:
    if value is None:
        return None
    if isinstance(value, dict):
        ref_id = value.get("id")
        ref_name = value.get("name")
    else:
        ref_id = getattr(value, "id", None)
        ref_name = getattr(value, "name", None)
    if not isinstance(ref_id, str):
        return None
    name = ref_name if isinstance(ref_name, str) else None
    return ImageRef(id=ref_id, name=name) if ref_id.startswith("img_") else SnapshotRef(id=ref_id, name=name)


def _wire_string(value: object) -> str:
    if isinstance(value, Enum):
        return enum_str(value)
    return value if isinstance(value, str) else ""


def _artifact_retention(value: str) -> ArtifactRetention:
    if value == "permanent" or value == "idle":
        return value
    return "unknown"


def _snapshot_kind(value: str) -> SnapshotKind:
    if value == "full":
        return "full"
    return "unknown"


def _image_source(value: object) -> ImageSource | None:
    match value:
        case {"type": "registry", "ref": str(ref)}:
            return RegistryImageSource(ref=ref)
        case {"type": "dockerfile", "dockerfile": str(dockerfile)}:
            return DockerfileImageSource(dockerfile=dockerfile)
        case {"type": "named", "name": str(name)}:
            return NamedImageSource(name=name)
        case {"type": "manifest", "name": str(name)}:
            return ManifestImageSource(name=name)
        case _:
            return None


def parse_image(value: object) -> Image:
    data = value.to_dict() if hasattr(value, "to_dict") and callable(value.to_dict) else expect_object(value)
    raw_retention = _wire_string(data.get("retention"))
    return Image(
        id=str(data["id"]),
        name=_optional_str(data.get("name")),
        status=str(data["status"]),
        region=_optional_str(data.get("region_id")) or "",
        anonymous=data.get("anonymous") is True,
        retention=_artifact_retention(raw_retention),
        raw_retention=raw_retention,
        sandbox_class=_wire_string(data.get("class") or data.get("var_class")),
        available_in=tuple(_optional_str_list(data.get("region_ids")) or ()),
        origin=str(data["origin"]),
        created_at=_required_timestamp(data.get("created_at"), "created_at"),
        updated_at=_required_timestamp(data.get("updated_at") or data.get("created_at"), "updated_at"),
        error=_optional_str(data.get("error")),
        expires_at=parse_timestamp(data.get("expires_at")),
        source=_image_source(data.get("source")),
        bytes=_optional_int(data.get("bytes")),
        layer_count=_optional_int(data.get("layer_count")),
        format_version=_optional_int(data.get("format_version")),
        format_outdated=data.get("format_outdated") is True,
        platform=data.get("platform") is True,
        default=data.get("default") is True,
        deprecated=data.get("deprecated") is True,
        disk_mib=_optional_int(data.get("disk_mib")),
        last_build=_last_build(value, data),
        build_started_at=parse_timestamp(data.get("build_started_at")),
        queue_wait_seconds=_optional_int(data.get("queue_wait_seconds")),
    )


def _last_build(value: object, data: Mapping[str, object]) -> Optional[ImageBuild]:
    # A validated wire model keeps its nested build as a model; a raw body has a dict.
    wire = getattr(value, "last_build", None) if isinstance(value, BaseModel) else data.get("last_build")
    return None if wire is None else parse_image_build(wire)


def _wire_values(enum_type: type[Enum]) -> frozenset[str]:
    return frozenset(str(member.value) for member in enum_type if member.name != "UNKNOWN_DEFAULT_OPEN_API")


_IMAGE_BUILD_STATUSES: Final[frozenset[str]] = _wire_values(ImageBuildStatusWire)
_IMAGE_BUILD_CAUSES: Final[frozenset[str]] = _wire_values(ImageBuildCauseWire)
_IMAGE_BUILD_CHARGE_STATUSES: Final[frozenset[str]] = _wire_values(ImageBuildChargeStatusWire)


def _is_image_build_status(value: str) -> TypeGuard[ImageBuildStatus]:
    return value in _IMAGE_BUILD_STATUSES


def _is_image_build_cause(value: str) -> TypeGuard[ImageBuildCause]:
    return value in _IMAGE_BUILD_CAUSES


def _is_image_build_charge_status(value: str) -> TypeGuard[ImageBuildChargeStatus]:
    return value in _IMAGE_BUILD_CHARGE_STATUSES


def parse_image_build(value: object) -> ImageBuild:
    """One image build, checked against the contract (a raw body or a
    validated wire model), with its open vocabularies normalized to the known
    values or ``"unknown"`` and the wire values kept on the ``raw_*`` fields."""
    wire = _expect_model_from_dict(value, ImageBuildWire, "image build response", ImageBuildWire.from_dict)
    raw_status = enum_str(wire.status)
    raw_charge_status = enum_str(wire.charge_status)
    raw_cause = None if wire.cause is None else enum_str(wire.cause)
    # The contract's int32 bound, which the generated model does not check.
    int32_field(wire.memory_mib, "memory_mib", "image build response")
    return ImageBuild(
        id=wire.id,
        image_id=wire.image_id,
        status=raw_status if _is_image_build_status(raw_status) else "unknown",
        raw_status=raw_status,
        cpu=float(wire.cpu),
        memory_mib=wire.memory_mib,
        region=wire.region_id,
        started_at=_required_timestamp(wire.started_at, "started_at"),
        duration_seconds=wire.duration_seconds,
        charge_status=raw_charge_status if _is_image_build_charge_status(raw_charge_status) else "unknown",
        raw_charge_status=raw_charge_status,
        created_at=_required_timestamp(wire.created_at, "created_at"),
        updated_at=_required_timestamp(wire.updated_at, "updated_at"),
        cause=None if raw_cause is None else raw_cause if _is_image_build_cause(raw_cause) else "unknown",
        raw_cause=raw_cause,
        error=wire.error,
        ended_at=parse_timestamp(wire.ended_at),
        billable=wire.billable,
    )


def parse_snapshot(value: object) -> Snapshot:
    data = value.to_dict() if hasattr(value, "to_dict") and callable(value.to_dict) else expect_object(value)
    raw_kind = _wire_string(data.get("kind"))
    raw_class = _wire_string(data.get("class") or data.get("var_class"))
    return Snapshot(
        id=str(data["id"]),
        name=str(data["name"]),
        status=str(data["status"]),
        region=_optional_str(data.get("region_id")) or "",
        kind=_snapshot_kind(raw_kind),
        raw_kind=raw_kind,
        sandbox_class="linux" if raw_class == "linux" else "unknown",
        raw_sandbox_class=raw_class,
        available_in=tuple(_optional_str_list(data.get("region_ids")) or ()),
        created_at=_required_timestamp(data.get("created_at"), "created_at"),
        updated_at=_required_timestamp(data.get("updated_at") or data.get("created_at"), "updated_at"),
        error=_optional_str(data.get("error")),
        bytes=_optional_int(data.get("bytes")),
        memory_bytes=_optional_int(data.get("memory_bytes")),
        disk_bytes=_optional_int(data.get("disk_bytes")),
        sandbox_id=_optional_str(data.get("sandbox_id")),
    )


def _required_timestamp(value: object, field_name: str) -> datetime:
    parsed = parse_timestamp(value)
    if parsed is None:
        raise create_error(f"API returned an invalid {field_name} timestamp", 400, "BAD_REQUEST", "SDK")
    return parsed


def parse_docker_status(payload: DockerStatusModel) -> DockerStatus:
    raw_owner = enum_str(payload.owner)
    raw_state = enum_str(payload.state)
    return DockerStatus(
        owner=_docker_owner_or_unknown(raw_owner),
        state=_docker_state_or_unknown(raw_state),
        process_id=payload.process_id,
        reason=payload.reason,
        raw_owner=raw_owner,
        raw_state=raw_state,
    )


def gib_to_mib(gib: object, *, label: str) -> int:
    """GiB as the wire's MiB: ``gib * 1024`` must be a whole number, never rounded."""
    mib = gib * 1024 if isinstance(gib, (int, float)) and not isinstance(gib, bool) else math.nan
    # An int needs no float check: math.isfinite() and int() raise OverflowError past the float range.
    if not (isinstance(mib, int) or (math.isfinite(mib) and mib == int(mib))):
        raise create_error(
            f"{label} must be a GiB value that converts to a whole number of MiB", 400, "BAD_REQUEST", "SDK"
        )
    # A size is positive, as the cpu values are.
    if mib <= 0:
        raise create_error(f"{label} must be a positive number of GiB", 400, "BAD_REQUEST", "SDK")
    return int(mib)


def mib_to_gib(mib: object) -> Optional[float]:
    """The wire's MiB as GiB, exactly (``mib / 1024``); ``None`` when absent."""
    if not isinstance(mib, int) or isinstance(mib, bool) or not finite_number(mib):
        return None
    return mib / 1024


def snapshot_state(image_status: str, dockerfile: bool = False) -> str:
    if image_status in ("queued", "pending"):
        return "pending"
    if image_status == "building":
        return "building"
    if image_status == "ready":
        return "active"
    if image_status == "failed":
        return "build_failed" if dockerfile else "error"
    return "error"


def _parse_log_frame(payload: LogFrameDto) -> LogFrame:
    return LogFrame(
        cursor=payload.cursor,
        channel=payload.channel,
        data=payload.data,
        timestamp_ms=payload.timestamp,
    )


def _parse_terminal(value: ToolboxTerminalSize | None) -> Optional[TerminalSize]:
    """A process record's terminal: dimensions of 1..65535, as the contract
    states; anything else is malformed."""
    if value is None:
        return None
    for name, dimension in (("cols", value.cols), ("rows", value.rows)):
        if not 1 <= dimension <= TERMINAL_DIMENSION_MAX:
            raise create_error(
                f"expected process response: terminal: {name} must be an integer between 1 and {TERMINAL_DIMENSION_MAX}",
                400,
                "BAD_REQUEST",
                "SDK",
            )
    return TerminalSize(cols=value.cols, rows=value.rows)


def _optional_str_list(value: JsonValue) -> Optional[List[str]]:
    if isinstance(value, list) and all(isinstance(item, str) for item in value):
        return list(value)
    return None


def _find_multipart_delimiter(body: bytes, marker: bytes, start: int) -> int:
    """Locate the next real delimiter, skipping look-alikes inside a part body.

    RFC 2046 only recognises ``CRLF--boundary`` when it is followed by CRLF (next
    part) or ``--`` (close). A file whose bytes happen to contain the boundary
    followed by anything else is payload, so keep scanning past it.
    """
    delimiter = b"\r\n" + marker
    candidate = body.find(delimiter, start)
    while candidate != -1:
        after = candidate + len(delimiter)
        if body[after : after + 2] in (b"\r\n", b"--"):
            return candidate
        candidate = body.find(delimiter, candidate + 1)
    return -1


def _parse_multipart(body: bytes, boundary: str) -> List[Tuple[Dict[str, bytes], bytes]]:
    marker = f"--{boundary}".encode("ascii")
    if not body.startswith(marker):
        raise create_error("invalid multipart response boundary", 400, "BAD_REQUEST", "SDK")
    parts: List[Tuple[Dict[str, bytes], bytes]] = []
    position = len(marker)
    while position < len(body):
        if body[position : position + 2] == b"--":
            if body[position + 2 :].lstrip(b" \t") not in (b"", b"\r\n"):
                raise create_error(
                    "bulk download response has data after the closing delimiter", 400, "BAD_REQUEST", "SDK"
                )
            return parts
        if body[position : position + 2] != b"\r\n":
            raise create_error("invalid multipart response delimiter", 400, "BAD_REQUEST", "SDK")
        headers, body_start = _read_part_headers(body, position + 2)
        next_boundary = _find_multipart_delimiter(body, marker, body_start)
        if next_boundary == -1:
            raise create_error("unterminated multipart response", 400, "BAD_REQUEST", "SDK")
        parts.append((headers, body[body_start:next_boundary]))
        position = next_boundary + 2 + len(marker)
    raise create_error("unterminated multipart response", 400, "BAD_REQUEST", "SDK")


def _multipart_boundary(content_type: Optional[str]) -> str:
    if content_type is None:
        return DAYTONA_FILE_BOUNDARY
    match = _MULTIPART_BOUNDARY_RE.search(content_type)
    if match is None:
        return DAYTONA_FILE_BOUNDARY
    boundary = match.group(1) or match.group(2) or DAYTONA_FILE_BOUNDARY
    return boundary.strip() or DAYTONA_FILE_BOUNDARY


def _invalid_headers() -> DaytonaError:
    return create_error("invalid multipart response headers", 400, "BAD_REQUEST", "SDK")


# Header name bytes Go's net/textproto accepts (RFC 7230 token characters).
_HEADER_NAME_BYTES = frozenset(
    b"!#$%&'*+-.^_`|~0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)


def _read_part_headers(body: bytes, start: int) -> Tuple[Dict[str, bytes], int]:
    """One part's header block from ``start``, read as Go's ``net/textproto``
    reads it, and the offset of the part's body. Lines end with LF or CRLF; a
    line that starts with a space or tab continues the one before it; any
    other line needs a colon (a delimiter line inside file content is followed
    by content, not headers). Names are case-insensitive, and the first of a
    repeated header wins."""
    lines: List[bytes] = []
    position = start
    while True:
        end = body.find(b"\n", position)
        if end == -1:
            raise _invalid_headers()
        line = body[position:end]
        position = end + 1
        if line.endswith(b"\r"):
            line = line[:-1]
        if not line:
            break
        lines.append(line)
    headers: Dict[str, bytes] = {}
    index = 0
    while index < len(lines):
        line = lines[index]
        index += 1
        if line[:1] in (b" ", b"\t") or b":" not in line:
            raise _invalid_headers()
        pieces = [line.strip(b" \t")]
        while index < len(lines) and lines[index][:1] in (b" ", b"\t"):
            pieces.append(lines[index].strip(b" \t"))
            index += 1
        joined = b" ".join(pieces)
        name, _, value = joined.partition(b":")
        if not name or any(byte not in _HEADER_NAME_BYTES and byte != 0x20 for byte in name):
            raise _invalid_headers()
        if any(byte < 0x20 and byte != 0x09 or byte == 0x7F for byte in value):
            raise _invalid_headers()
        # A name with a space is kept as it is, so it never matches a known header.
        key = name.decode("ascii")
        headers.setdefault(key if " " in key else key.lower(), value.lstrip(b" \t"))
    return headers, position


def _invalid_disposition() -> DaytonaError:
    return create_error("invalid multipart content disposition", 400, "BAD_REQUEST", "SDK")


def _mime_token(text: str, start: int) -> int:
    """The end of the RFC 2045 token at ``start``, as Go's ``mime`` package reads it."""
    end = start
    while end < len(text) and " " < text[end] < "\x7f" and text[end] not in _MIME_TSPECIALS:
        end += 1
    return end


def _mime_value(text: str, start: int) -> Optional[Tuple[str, int]]:
    """The token or quoted-string parameter value at ``start`` and where it ends; ``None`` when malformed."""
    if not text.startswith('"', start):
        end = _mime_token(text, start)
        return (text[start:end], end) if end > start else None
    value: List[str] = []
    index = start + 1
    while index < len(text):
        char = text[index]
        if char == '"':
            return "".join(value), index + 1
        # A backslash escapes only a tspecial; before anything else it is a literal backslash.
        if char == "\\" and index + 1 < len(text) and text[index + 1] in _MIME_TSPECIALS:
            value.append(text[index + 1])
            index += 2
            continue
        if char in "\r\n":
            return None
        value.append(char)
        index += 1
    return None


def _skip_mime_space(text: str, index: int) -> int:
    while index < len(text) and text[index] in _MIME_SPACE:
        index += 1
    return index


def _content_disposition_params(header: str) -> Dict[str, str]:
    """The parameters of a Content-Disposition header (lower-case names), read
    with the MIME grammar of Go's ``mime`` package, as the TypeScript and Go
    SDKs read them; ``filename*`` is kept raw. The header is walked by index,
    so a header with many parameters is read in linear time."""
    base, _, _ = header.partition(";")
    base = base.strip(_MIME_SPACE)
    end = _mime_token(base, 0)
    disposition, rest = base[:end], end
    if base.startswith("/", rest):
        subtype_end = _mime_token(base, rest + 1)
        rest = subtype_end if subtype_end > rest + 1 else -1
    if not disposition or rest != len(base):
        raise _invalid_disposition()
    params: Dict[str, str] = {}
    text = header
    index = _skip_mime_space(text, len(header.partition(";")[0]))
    while index < len(text):
        if text[index] != ";":
            raise _invalid_disposition()
        index = _skip_mime_space(text, index + 1)
        if index == len(text):
            break
        end = _mime_token(text, index)
        name = text[index:end]
        index = _skip_mime_space(text, end)
        if not name or not text.startswith("=", index):
            raise _invalid_disposition()
        parsed = _mime_value(text, _skip_mime_space(text, index + 1))
        if parsed is None:
            raise _invalid_disposition()
        value, index = parsed
        index = _skip_mime_space(text, index)
        name = name.lower()
        # RFC 2231 forms (name*, name*0, filename*0*) are not sent; only the
        # RFC 5987 filename* is read, so every SDK reads a header the same way.
        if "*" in name and name != "filename*":
            raise _invalid_disposition()
        if params.get(name, value) != value:
            raise _invalid_disposition()
        params[name] = value
    return params


def _content_disposition_filename(params: Mapping[str, str]) -> Optional[str]:
    encoded = params.get("filename*")
    if encoded is None:
        return params.get("filename")
    # RFC 5987: charset'language'value; any language tag is accepted.
    fields = encoded.split("'", 2)
    if len(fields) != 3 or fields[0].lower() != "utf-8":
        raise create_error(
            "expected bulk download file part: filename* must use UTF-8", 400, "BAD_REQUEST", "SDK"
        )
    encoded = fields[2]
    # Bad percent-encoding or invalid UTF-8 is malformed, as in the TypeScript and Go SDKs.
    try:
        if re.search(r"%(?![0-9A-Fa-f]{2})", encoded):
            raise ValueError(encoded)
        return unquote(encoded, encoding="utf-8", errors="strict")
    except ValueError:
        raise create_error(
            "expected bulk download file part: filename* is not valid percent-encoded UTF-8",
            400,
            "BAD_REQUEST",
            "SDK",
        ) from None
