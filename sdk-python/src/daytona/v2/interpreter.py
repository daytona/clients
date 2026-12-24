# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import asyncio
import json
import re
import uuid
from typing import Awaitable, Callable, Mapping, Optional

from . import _clock
from . import _codes as codes
from ._core import (
    RequestSpec,
    bounded_request_timeout,
    expect_object,
    interpreter_code,
    interpreter_language,
    is_json_value,
    loads_json,
    path_segment,
    timeout_millis_from_seconds,
    wait_budget,
)
from ._rich_frames import RICH_CHANNELS, RichFrameJoiner, warn_dropped_payload
from ._transport import AsyncTransport
from .errors import (
    DaytonaError,
    KernelUnavailableError,
    SessionEndedError,
    UnsupportedOperationError,
    create_error,
)
from .process import (
    TIMED_OUT_LOG_PAGE_LIMIT,
    AsyncProcessHandle,
    AsyncProcessService,
    _all_log_pages,
    wait_or_interrupt,
)
from .types import (
    AsyncInterpreterContext,
    InterpreterContextJSON,
    InterpreterError,
    InterpreterLogs,
    InterpreterOutput,
    InterpreterProcess,
    InterpreterResult,
    JsonObject,
    JsonValue,
)

SHELL_SESSION_KERNEL = "shell"


def _implicit_context_id(language: str) -> str:
    return f"code-{language}"


def _isolated_context_id(language: str) -> str:
    return f"isolated-{language}-{uuid.uuid4().hex}"


def _json_identity(value: object) -> Optional[tuple[str, str, str]]:
    """``(sandbox_id, context_id, language)`` of a serialized context.

    Reads only the camelCase ``to_json()`` shape, shared with the TypeScript SDK.
    """
    if not isinstance(value, Mapping):
        return None
    sandbox_id = value.get("sandboxId")
    context_id = value.get("contextId")
    language = value.get("language")
    if isinstance(sandbox_id, str) and isinstance(context_id, str) and isinstance(language, str):
        return sandbox_id, context_id, language
    return None


def _session_identity(value: object, *, requested_id: Optional[str] = None) -> tuple[str, str]:
    """The ``id`` and ``kernel`` of a ``SessionDto``, the only fields the SDK
    reads (as the TypeScript SDK checks them). A missing or empty id is
    malformed; when the caller chose the context id, the message names it so
    the context can be cleaned up."""
    description = "session response"
    if not isinstance(value, dict):
        raise create_error(f"expected {description}", 400, codes.BAD_REQUEST, "SDK")
    context_id = value.get("id")
    if not isinstance(context_id, str) or not context_id:
        problem = "is required" if context_id in (None, "") else "must be a string"
        context = (
            "" if requested_id is None else f" (context {json.dumps(requested_id)} may have been created)"
        )
        raise create_error(f"expected {description}: id {problem}{context}", 400, codes.BAD_REQUEST, "SDK")
    kernel = value.get("kernel")
    if not isinstance(kernel, str):
        problem = "is required" if kernel is None else "must be a string"
        raise create_error(f"expected {description}: kernel {problem}", 400, codes.BAD_REQUEST, "SDK")
    return context_id, kernel


# The sandbox reports no error code for a code run it ends ``failed``, only
# the reason on its ``setup`` channel. These are the reasons that are not a
# kernel that could not be provisioned or started.
_CONTEXT_ENDED_LINE = re.compile(
    r"^code run failed: (?:interpreter context .+ has ended: |session .+ was deleted)"
)
_FIXED_BY_CONTEXT_LINE = re.compile(r"^code run failed: (?:cwd|env) on code executions is fixed when ")


def _setup_failure(
    process_id: str, setup: str
) -> KernelUnavailableError | SessionEndedError | UnsupportedOperationError:
    """A code run that ended ``failed``: the code did not run. Its ``setup``
    channel carries the reason (as TypeScript's ``setupFailure``): its context
    had ended (``SESSION_ENDED``); its ``cwd`` or ``env`` differed from the
    context's, found once a concurrent run had created the language's shared
    context (``UNSUPPORTED_OPERATION``); or the sandbox could not provision,
    start or reach the kernel (``KERNEL_UNAVAILABLE``)."""
    diagnostic = setup.strip() or "the sandbox reported no setup diagnostic"
    message = f"the interpreter did not run the code (process {process_id}): {diagnostic}"
    lines = [line.strip() for line in setup.splitlines()]
    if any(_CONTEXT_ENDED_LINE.match(line) for line in lines):
        return SessionEndedError(message, status_code=410, code=codes.SESSION_ENDED, source="SDK")
    if any(_FIXED_BY_CONTEXT_LINE.match(line) for line in lines):
        return UnsupportedOperationError(
            message, status_code=400, code=codes.UNSUPPORTED_OPERATION, source="SDK"
        )
    return KernelUnavailableError(message, status_code=503, code=codes.KERNEL_UNAVAILABLE, source="SDK")


def _check_context_language(language: Optional[str], context_language: str) -> None:
    if language is not None and language != context_language:
        raise create_error(
            f"language {language!r} does not match the context's language {context_language!r}",
            400,
            codes.BAD_REQUEST,
            "SDK",
        )


def _timed_out_result() -> InterpreterResult:
    return InterpreterResult(
        process=InterpreterProcess(reason="timed_out"),
        results=(),
        logs=InterpreterLogs(),
        error=None,
    )


def _remaining_budget(timeout: Optional[float], started: float) -> Optional[float]:
    """Caller budget left after ``started``.

    The caller's own unbounded spelling is preserved (``None`` stays ``None``,
    a literal ``0`` stays ``0``) so the next hop still sees the explicit
    "unbounded" marker rather than an ordinary omitted timeout.
    """
    if timeout is None or timeout == 0:
        return timeout
    return timeout - (_clock.monotonic() - started)


class _ContextExecutionGate:
    """Serialises runs against one interpreter context.

    Single-loop, so the dict of gates needs no lock; the condition variable
    is still needed because waiters interleave across ``await``.
    """

    def __init__(self) -> None:
        self._condition = asyncio.Condition()
        self._running = False
        self._waiting = 0
        self._closing = False
        self._on_idle: Callable[[], None] | None = None

    def request_eviction(self, on_idle: Callable[[], None]) -> bool:
        self._closing = True
        self._on_idle = on_idle
        return not self._running and self._waiting == 0

    async def run(
        self,
        timeout: Optional[float],
        task: Callable[[Optional[float]], Awaitable[InterpreterResult]],
    ) -> InterpreterResult:
        timeout_millis_from_seconds(timeout)
        if timeout is None or timeout == 0:
            deadline = None
        else:
            deadline = _clock.monotonic() + timeout
        async with self._condition:
            self._waiting += 1
            try:
                while self._running:
                    remaining_timeout = None if deadline is None else deadline - _clock.monotonic()
                    if remaining_timeout is not None and remaining_timeout <= 0:
                        return _timed_out_result()
                    try:
                        await asyncio.wait_for(self._condition.wait(), timeout=remaining_timeout)
                    except asyncio.TimeoutError:
                        return _timed_out_result()
                self._running = True
            finally:
                self._waiting -= 1
        try:
            if deadline is None:
                # Preserve the caller's own unbounded spelling (None or a
                # literal 0) so the next hop still sees the explicit marker.
                remaining_timeout = timeout
            else:
                remaining_timeout = deadline - _clock.monotonic()
                if remaining_timeout <= 0:
                    return _timed_out_result()
            return await task(remaining_timeout)
        finally:
            on_idle = None
            async with self._condition:
                self._running = False
                self._condition.notify_all()
                if self._closing and self._waiting == 0:
                    on_idle = self._on_idle
            if on_idle is not None:
                on_idle()


class AsyncInterpreterService:
    """Sandbox interpreter namespace: run code in language kernels."""

    def __init__(self, _sandbox_id: str, _transport: AsyncTransport, _process: AsyncProcessService) -> None:
        self._sandbox_id = _sandbox_id
        self._transport = _transport
        self._process = _process
        self._context_gates: dict[str, _ContextExecutionGate] = {}

    def _gate_for(self, context_id: str) -> _ContextExecutionGate:
        gate = self._context_gates.get(context_id)
        if gate is None:
            gate = _ContextExecutionGate()
            self._context_gates[context_id] = gate
        return gate

    def _discard_gate_if_same(self, context_id: str, gate: _ContextExecutionGate) -> None:
        if self._context_gates.get(context_id) is gate:
            self._context_gates.pop(context_id, None)

    def _evict_gate_when_drained(self, context_id: str) -> None:
        gate = self._context_gates.get(context_id)
        if gate is None:
            return
        should_discard = gate.request_eviction(lambda: self._discard_gate_if_same(context_id, gate))
        if should_discard:
            self._context_gates.pop(context_id, None)

    async def create_context(
        self,
        *,
        language: str,
        context_id: Optional[str] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
    ) -> AsyncInterpreterContext:
        """Create an interpreter context: kernel state of its own.

        ``language`` is ``"python"``, ``"typescript"`` or ``"javascript"``
        (case-sensitive); any other value raises
        :class:`~daytona.v2.errors.UnsupportedOperationError` (400) before a
        kernel is provisioned, while
        :class:`~daytona.v2.errors.KernelUnavailableError` (503) means a
        supported language's kernel failed to install or start (see
        :meth:`run` for what the first use of a language installs). ``cwd``
        and ``env`` apply to every run in the context and are fixed for its
        life: a run cannot change them. Code run in the context can read
        ``env``; pass credentials for HTTPS APIs as project secrets attached to
        the sandbox instead.
        """
        return await self._create_context(
            language=interpreter_language(language), context_id=context_id, cwd=cwd, env=env
        )

    async def _create_context(
        self,
        *,
        language: str,
        context_id: Optional[str] = None,
        cwd: Optional[str] = None,
        env: Optional[Mapping[str, str]] = None,
        request_timeout: Optional[float] = None,
    ) -> AsyncInterpreterContext:
        body: JsonObject = {"kernel": language}
        if context_id is not None:
            body["id"] = context_id
        if cwd is not None:
            body["cwd"] = cwd
        if env is not None:
            body["env"] = dict(env)
        timeout_millis_from_seconds(request_timeout)
        payload = expect_object(
            await self._transport.send(
                RequestSpec(
                    "POST",
                    "/sessions",
                    json_body=body,
                    timeout=bounded_request_timeout(request_timeout),
                    unbounded_read=request_timeout == 0,
                )
            )
        )
        created_id, _kernel = _session_identity(payload, requested_id=context_id)
        return self._bind_context(created_id, language)

    def connect_context(
        self,
        context: str | AsyncInterpreterContext | InterpreterContextJSON,
        /,
        *,
        language: str | None = None,
    ) -> AsyncInterpreterContext:
        """Reconnect a context by id (with ``language``), handle or ``to_json()``, without a request.

        With a handle or ``to_json()`` identity, ``language`` is optional; one
        that differs from the context's language raises
        :class:`~daytona.v2.errors.BadRequestError`.
        """
        if language is not None and (not isinstance(language, str) or not language):
            raise create_error(
                "interpreter context language must be a non-empty string", 400, codes.BAD_REQUEST, "SDK"
            )
        if isinstance(context, (AsyncInterpreterContext, Mapping)):
            context_id, context_language = self._context_identity(context)
            _check_context_language(language, context_language)
            return self._bind_context(context_id, context_language)
        if not isinstance(context, str) or not context:
            raise create_error(
                "interpreter context id must be a non-empty string",
                400,
                codes.BAD_REQUEST,
                "SDK",
            )
        if language is None:
            raise create_error(
                "language is required when reconnecting an interpreter context by id",
                400,
                codes.BAD_REQUEST,
                "SDK",
            )
        return self._bind_context(context, language)

    async def list_contexts(self) -> list[AsyncInterpreterContext]:
        payload = expect_object(await self._transport.send(RequestSpec("GET", "/sessions")))
        items = payload.get("items")
        if not isinstance(items, list):
            problem = "is required" if items is None else "must be a list"
            raise create_error(
                f"expected session list response: items {problem}", 400, codes.BAD_REQUEST, "SDK"
            )
        contexts: list[AsyncInterpreterContext] = []
        for item in items:
            context_id, kernel = _session_identity(item)
            if kernel == SHELL_SESSION_KERNEL:
                continue
            contexts.append(self._bind_context(context_id, kernel))
        return contexts

    async def delete_context(
        self, context: AsyncInterpreterContext | InterpreterContextJSON | str, /
    ) -> None:
        if isinstance(context, (AsyncInterpreterContext, Mapping)):
            context_id, _ = self._context_identity(context)
        else:
            context_id = context
        if not isinstance(context_id, str) or not context_id:
            raise create_error(
                "interpreter context id must be a non-empty string", 400, codes.BAD_REQUEST, "SDK"
            )
        try:
            await self._transport.send(
                RequestSpec("DELETE", f"/sessions/{path_segment(context_id, 'interpreter context id')}")
            )
        except DaytonaError as error:
            if error.code == codes.SESSION_NOT_FOUND:
                self._evict_gate_when_drained(context_id)
            raise
        self._evict_gate_when_drained(context_id)

    async def run(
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
        """Execute code and return the parsed interpreter result.

        Without ``context`` (or ``isolated``) runs share kernel state per
        ``language`` (default ``"python"``). ``context`` selects an interpreter
        context by handle, ``to_json()`` identity or id; an id needs
        ``language``. ``isolated=True`` runs in a throwaway context. ``env``
        applies to context-free and isolated runs; a context takes its
        environment when it is created. The language's shared context keeps
        the environment of the run that started it: a later context-free run
        with a different non-empty ``env`` raises
        :class:`~daytona.v2.errors.UnsupportedOperationError` (400) and the
        code does not run. The code can read ``env``; pass credentials for
        HTTPS APIs as project secrets attached to the sandbox instead.

        A context's working directory is fixed when it is created, like its
        environment: ``cwd`` sets it for an isolated run's throwaway context,
        and for a context-free run only when that run starts the language's
        shared context (the language's first context-free run). Against a context that
        already exists, ``cwd`` must be omitted or name that context's
        directory: a different one raises
        :class:`~daytona.v2.errors.UnsupportedOperationError` (400) and the
        code does not run. For another directory, create a context with
        ``create_context(cwd=...)``.

        For a context-free or isolated run, an
        unsupported ``language`` raises
        :class:`~daytona.v2.errors.UnsupportedOperationError`, as in
        :meth:`create_context`. With a context handle or ``to_json()``
        identity, a ``language`` that differs from the context's language
        raises :class:`~daytona.v2.errors.BadRequestError` before any request;
        a bare context id takes ``language`` as the context's language. A
        ``code`` that is not a string, or an empty ``language``, raises
        :class:`~daytona.v2.errors.BadRequestError` before any request.

        A rehydrated ``kind='code'`` process handle can still replay logs and
        wait/kill, but it does not reconstruct this decomposed result on
        another worker. A vanished explicit context surfaces the API's typed
        ``SESSION_NOT_FOUND`` error
        (:class:`~daytona.v2.errors.SessionNotFoundError`, 404), and one whose
        kernel exited raises ``SESSION_ENDED``
        (:class:`~daytona.v2.errors.SessionEndedError`, 410) until it is
        deleted and created again; callers decide whether to recreate the
        context and what to rerun. Once the run has ended, a log that does
        not end after 4,096 pages or 256 MiB of frame data raises
        :class:`~daytona.v2.errors.PayloadTooLargeError` rather than return
        part of it; a result that timed out reads at most eight log pages
        instead.

        **Timeout.** ``timeout`` is the caller wait budget in seconds; ``0``
        waits unbounded. It is enforced client-side and covers the whole run:

        - Time queued in the SDK behind another run of this client in the same
          context counts. A run whose budget runs out while queued in the SDK
          returns a result with ``process.reason == "timed_out"`` without
          being submitted, and nothing is interrupted.
        - The setup requests (creating an ``isolated=True`` run's throwaway
          context, then submitting the code) are bounded by the budget left.
          One that outlives it raises
          :class:`~daytona.v2.errors.ClientTimeoutError` (408,
          ``REQUEST_TIMEOUT``), and an isolated run whose context creation
          used up the budget raises
          :class:`~daytona.v2.errors.RequestTimeoutError` (408,
          ``REQUEST_TIMEOUT``) without running the code. The throwaway context
          is deleted (best effort) either way.
        - When the budget runs out during the run, the SDK interrupts the
          kernel (like ^C) and waits up to about 15 more seconds for the run
          to stop before returning the interrupted result, so a run can take
          up to about 15 seconds longer than ``timeout`` (up to about 25 when
          an older sandbox cannot take the interrupt at once and the SDK keeps
          retrying it). A run already submitted to the sandbox that has not
          reached its kernel yet (the kernel is still starting, or the run
          waits in the sandbox behind a run from another client) ends at once
          with ``process.reason == "signaled"`` and does not run. A TypeScript or
          JavaScript kernel that has not stopped the run 10 seconds after the
          interrupt is killed by the sandbox: the run normally ends
          ``signaled`` (it can still return ``timed_out`` when the sandbox is
          slow to clean up the killed kernel), the kernel's state is lost, and
          its context follows the rule for a kernel that stopped (below).

        **First run of a language.** The sandbox starts the language's kernel
        on its first run. In a Linux sandbox, GPU sandboxes included, that
        takes about two seconds and needs no network access: the platform
        provides ``ipykernel`` and Deno. Python code needs Python in the
        image. The platform's Deno needs glibc, so TypeScript and JavaScript
        on a musl-based image (such as Alpine) need a ``deno`` built for it on
        the image's ``PATH``. A Python the platform's ``ipykernel`` does not
        cover installs ``ipykernel`` from PyPI (``pypi.org``,
        ``files.pythonhosted.org``) on its first run, which a network policy
        must allow: any Python other than CPython 3.9 to 3.14 on glibc or
        3.11 to 3.13 on musl, a free-threaded build, and a Python on an image
        with glibc older than 2.26. A macOS sandbox still installs the kernel, which takes a
        few seconds longer: Python installs ``ipykernel`` from PyPI unless the
        image's Python already has it and its ``venv`` module, and TypeScript
        and JavaScript download Deno from ``dl.deno.land`` unless ``deno`` is
        on the image's ``PATH``; under a network policy that blocks those
        hosts, allow those domains, or use an image whose Python has
        ``ipykernel`` and ``venv`` and that has ``deno`` on its ``PATH``. When
        the sandbox ends the run before the code reaches a kernel (most often a
        kernel that could not be installed or started), this raises
        :class:`~daytona.v2.errors.KernelUnavailableError` (503, source
        ``SDK``) carrying the sandbox's setup diagnostic. A run that waited
        behind another run in an explicit context that ended meanwhile (its
        kernel exited, or the context was deleted) raises
        :class:`~daytona.v2.errors.SessionEndedError` (410, source ``SDK``)
        carrying the sandbox's diagnostic instead. A kernel that stops
        during the run returns the output produced so far with
        ``process.reason == "lost"``; its state is gone. Context-free runs
        start a new kernel on the next run; an explicit context has ended, and
        every later run in it raises ``SESSION_ENDED`` until it is deleted and
        created again.
        """
        interpreter_code(code)
        if language is not None:
            interpreter_language(language)
        timeout = wait_budget(timeout)
        if isolated and context is not None:
            raise create_error(
                "isolated runs cannot also target an explicit interpreter context",
                400,
                codes.BAD_REQUEST,
                "SDK",
            )
        if context is not None:
            rebound_context = self.connect_context(context, language=language)
            _check_context_language(language, rebound_context.language)
            if env is not None:
                raise create_error(
                    "env is only supported when creating a context or running without an explicit context",
                    400,
                    codes.BAD_REQUEST,
                    "SDK",
                )
            return await rebound_context.run(code, cwd=cwd, timeout=timeout)
        resolved_language = language if language is not None else "python"
        if isolated:
            # Reject an invalid budget before any request is issued, like the
            # other run paths do.
            timeout_millis_from_seconds(timeout)
            # The throwaway session's POST /sessions is part of this run and
            # spends the same caller budget as the execution itself.
            started = _clock.monotonic()
            context_id = _isolated_context_id(resolved_language)
            cleanup_id = context_id
            try:
                isolated_context = await self._create_context(
                    language=resolved_language,
                    context_id=context_id,
                    cwd=cwd,
                    env=env,
                    request_timeout=timeout,
                )
                # The response is the truth: run in and clean up the id the
                # sandbox returned, even if it differs from the requested one.
                cleanup_id = isolated_context.context_id
                remaining = _remaining_budget(timeout, started)
                # A positive budget that setup consumed expires here; the
                # caller's own unbounded 0 passes through untouched.
                if timeout and remaining is not None and remaining <= 0:
                    raise create_error(
                        "interpreter run timed out while creating its isolated context",
                        408,
                        "REQUEST_TIMEOUT",
                        "SDK",
                    )
                # The context was created in ``cwd``; the run takes it from there.
                return await isolated_context.run(code, timeout=remaining)
            finally:
                await self._delete_context_best_effort(cleanup_id)
        gate = self._gate_for(_implicit_context_id(resolved_language))
        return await gate.run(
            timeout,
            lambda remaining_timeout: self._run_implicit_context(
                code=code,
                language=resolved_language,
                cwd=cwd,
                env=env,
                timeout=remaining_timeout,
            ),
        )

    def _bind_context(self, context_id: str, language: str) -> AsyncInterpreterContext:
        # Every context identity round-trips through to_json(): a non-string id
        # or language would be written in a shape neither SDK reads back.
        if not isinstance(context_id, str) or not context_id:
            raise create_error(
                "interpreter context id must be a non-empty string", 400, codes.BAD_REQUEST, "SDK"
            )
        # Closing deletes the context through its path id, so one that could
        # not be closed (blank, `.`/`..`, a surrogate) is not bound either.
        path_segment(context_id, "interpreter context id")
        if not isinstance(language, str) or not language:
            raise create_error(
                "interpreter context language must be a non-empty string", 400, codes.BAD_REQUEST, "SDK"
            )
        gate = self._gate_for(context_id)

        async def run_bound(
            code: str,
            cwd: Optional[str],
            timeout: Optional[float],
        ) -> InterpreterResult:
            interpreter_code(code)
            return await gate.run(
                wait_budget(timeout),
                lambda remaining_timeout: self._run_bound_context(
                    context_id=context_id,
                    language=language,
                    code=code,
                    cwd=cwd,
                    timeout=remaining_timeout,
                ),
            )

        async def close_bound() -> None:
            await self.delete_context(context_id)

        return AsyncInterpreterContext(self._sandbox_id, context_id, language)._bind(run_bound, close_bound)

    def _context_identity(
        self, context: AsyncInterpreterContext | InterpreterContextJSON | Mapping[str, object]
    ) -> tuple[str, str]:
        if isinstance(context, AsyncInterpreterContext):
            sandbox_id = context.sandbox_id
            context_id = context.context_id
            language = context.language
        else:
            identity = _json_identity(context)
            if identity is None:
                raise create_error(
                    "interpreter context identity needs string sandboxId, contextId and language",
                    400,
                    codes.BAD_REQUEST,
                    "SDK",
                )
            sandbox_id, context_id, language = identity
        if sandbox_id != self._sandbox_id:
            raise create_error(
                "interpreter context belongs to a different sandbox",
                400,
                codes.BAD_REQUEST,
                "SDK",
            )
        return context_id, language

    async def _collect_result(
        self, handle: AsyncProcessHandle, *, timeout: Optional[float], expired: bool = False
    ) -> InterpreterResult:
        wait = await wait_or_interrupt(handle, timeout=timeout, expired=expired)
        pages = await _all_log_pages(
            handle,
            max_pages=TIMED_OUT_LOG_PAGE_LIMIT if wait.reason == "timed_out" else None,
        )
        logs = [frame for page in pages for frame in page.items]
        if wait.reason == "failed":
            raise _setup_failure(handle.id, "".join(frame.data for frame in logs if frame.channel == "setup"))
        stdout = "".join(frame.data for frame in logs if frame.channel == "stdout")
        stderr = "".join(frame.data for frame in logs if frame.channel == "stderr")
        results: list[InterpreterOutput] = []
        error: Optional[InterpreterError] = None
        joiner = RichFrameJoiner()
        if pages and pages[0].truncated_head:
            # Retention removed the log's head: its first frames may be the
            # tail of a payload. (A later page cannot follow a gap: reading
            # past an evicted cursor fails instead.)
            joiner.gap()
        payloads = [
            payload
            for frame in logs
            if frame.channel in RICH_CHANNELS
            for payload in joiner.push(frame.channel, frame.data)
        ]
        for channel, payload, dropped in [*payloads, *joiner.flush()]:
            if dropped:
                warn_dropped_payload(channel, payload, handle.id)
                continue
            description = "interpreter error" if channel == "error" else "interpreter output"
            decoded = _decode_payload(payload, description)
            if channel == "error":
                parsed_error = _error_from_json(decoded)
                if parsed_error is not None:
                    error = parsed_error
                    continue
            else:
                output = _output_from_json(decoded, is_main_result=channel == "execute_result")
                if output is not None:
                    results.append(output)
                    continue
            warn_dropped_payload(channel, payload, handle.id)
        return InterpreterResult(
            process=InterpreterProcess(
                process_id=handle.id,
                reason=wait.reason,
                exit_code=wait.exit_code,
                signal=wait.signal,
                raw_reason=wait.raw_reason,
            ),
            results=tuple(results),
            logs=InterpreterLogs(stdout=stdout, stderr=stderr),
            error=error,
        )

    async def _run_implicit_context(
        self,
        *,
        code: str,
        language: str,
        cwd: Optional[str],
        env: Optional[Mapping[str, str]],
        timeout: Optional[float],
    ) -> InterpreterResult:
        deadline = None if timeout is None or timeout == 0 else _clock.monotonic() + timeout
        handle = await self._process._start_process(
            code=code,
            language=language,
            cwd=cwd,
            env=env,
            keep_logs="on_exit_ttl",
            request_timeout=timeout,
        )
        remaining_timeout = None if deadline is None else max(0.0, deadline - _clock.monotonic())
        return await self._collect_result(
            handle,
            timeout=remaining_timeout,
            expired=remaining_timeout is not None and remaining_timeout <= 0,
        )

    async def _run_bound_context(
        self,
        *,
        context_id: str,
        language: str,
        code: str,
        cwd: Optional[str],
        timeout: Optional[float],
    ) -> InterpreterResult:
        deadline = None if timeout is None or timeout == 0 else _clock.monotonic() + timeout
        handle = await self._process._start_process(
            code=code,
            language=language,
            session_id=context_id,
            cwd=cwd,
            keep_logs="on_exit_ttl",
            request_timeout=timeout,
        )
        remaining_timeout = None if deadline is None else max(0.0, deadline - _clock.monotonic())
        return await self._collect_result(
            handle,
            timeout=remaining_timeout,
            expired=remaining_timeout is not None and remaining_timeout <= 0,
        )

    async def _delete_context_best_effort(self, context_id: str) -> None:
        try:
            await self.delete_context(context_id)
        except DaytonaError:
            return


_UNREADABLE = object()


def _decode_payload(payload: str, description: str) -> object:
    """A rich payload's JSON value, ``_UNREADABLE`` for one that is not JSON."""
    try:
        return loads_json(payload, description)
    except ValueError:
        return _UNREADABLE


def _output_from_json(decoded: object, *, is_main_result: bool) -> Optional[InterpreterOutput]:
    if not isinstance(decoded, dict):
        return None
    data = _mime_bundle(decoded)
    if data is None:
        return None
    return InterpreterOutput(
        data=data,
        is_main_result=is_main_result,
        text=_bundle_string(data, "text/plain"),
        html=_bundle_string(data, "text/html"),
        png=_bundle_string(data, "image/png"),
        svg=_bundle_string(data, "image/svg+xml"),
        json=data.get("application/json"),
    )


def _error_from_json(decoded: object) -> Optional[InterpreterError]:
    if not isinstance(decoded, dict):
        return None
    traceback = decoded.get("traceback")
    return InterpreterError(
        name=str(decoded.get("ename") or ""),
        value=str(decoded.get("evalue") or ""),
        traceback=tuple(str(item) for item in traceback) if isinstance(traceback, list) else (),
    )


def _mime_bundle(decoded: dict[str, object]) -> Optional[JsonObject]:
    if "data" in decoded:
        raw_data = decoded.get("data")
        if isinstance(raw_data, dict):
            return {str(mime): value for mime, value in raw_data.items() if is_json_value(value)}
        mime = decoded.get("mime")
        if isinstance(mime, str) and is_json_value(raw_data):
            return {mime: raw_data}
        return None
    data: JsonObject = {}
    for mime, value in decoded.items():
        if is_json_value(value):
            data[str(mime)] = value
    return data


def _bundle_string(data: Mapping[str, JsonValue], mime: str) -> Optional[str]:
    value = data.get(mime)
    return value if isinstance(value, str) else None
