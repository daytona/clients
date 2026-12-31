# Copyright 2025 Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
# pylint: disable=missing-module-docstring,broad-exception-caught
from __future__ import annotations

import functools
import inspect
import json
from collections.abc import AsyncIterator, Awaitable, Callable, Iterator, Mapping
from typing import Any, NoReturn, TypeVar, cast

import aiohttp
import httpx
import urllib3.exceptions
from pydantic import ValidationError

from daytona_analytics_api_client.exceptions import OpenApiException as OpenApiExceptionAnalytics
from daytona_analytics_api_client_async.exceptions import OpenApiException as OpenApiExceptionAnalyticsAsync
from daytona_api_client.exceptions import OpenApiException
from daytona_api_client_async.exceptions import OpenApiException as OpenApiExceptionAsync
from daytona_toolbox_api_client.exceptions import OpenApiException as OpenApiExceptionToolbox
from daytona_toolbox_api_client_async.exceptions import OpenApiException as OpenApiExceptionToolboxAsync

from ..common.errors import (
    DaytonaConnectionError,
    DaytonaConnectionTimeoutError,
    DaytonaError,
    create_daytona_error,
    error_class_from_status_code,
)
from .types import has_body

__all__ = [
    "create_daytona_error",
    "error_class_from_status_code",
    "intercept_errors",
    "is_validation_error",
]

SESSION_IS_CLOSED_ERROR_MESSAGE = "Session is closed"

F = TypeVar("F", bound=Callable[..., object])
OpenApiDaytonaException = (
    OpenApiException
    | OpenApiExceptionAsync
    | OpenApiExceptionToolbox
    | OpenApiExceptionToolboxAsync
    | OpenApiExceptionAnalytics
    | OpenApiExceptionAnalyticsAsync
)

OPENAPI_EXCEPTIONS = (
    OpenApiException,
    OpenApiExceptionAsync,
    OpenApiExceptionToolbox,
    OpenApiExceptionToolboxAsync,
    OpenApiExceptionAnalytics,
    OpenApiExceptionAnalyticsAsync,
)

# Order matters: subclasses before their bases. NewConnectionError must precede
# ConnectTimeoutError because urllib3 declares it as a ConnectTimeoutError
# subclass even though it represents a connection failure, not a timeout.
# ConnectionError does NOT catch the broader OSError family.
TRANSPORT_ERROR_TO_DAYTONA_ERROR: tuple[tuple[type[BaseException], type[DaytonaError]], ...] = (
    (urllib3.exceptions.NewConnectionError, DaytonaConnectionError),
    (aiohttp.ServerTimeoutError, DaytonaConnectionTimeoutError),
    (urllib3.exceptions.ReadTimeoutError, DaytonaConnectionTimeoutError),
    (urllib3.exceptions.ConnectTimeoutError, DaytonaConnectionTimeoutError),
    (urllib3.exceptions.TimeoutError, DaytonaConnectionTimeoutError),
    (httpx.TimeoutException, DaytonaConnectionTimeoutError),
    (TimeoutError, DaytonaConnectionTimeoutError),
    (aiohttp.ClientConnectorError, DaytonaConnectionError),
    (aiohttp.ServerDisconnectedError, DaytonaConnectionError),
    (aiohttp.ClientPayloadError, DaytonaConnectionError),
    (aiohttp.ClientOSError, DaytonaConnectionError),
    (urllib3.exceptions.ProtocolError, DaytonaConnectionError),
    (aiohttp.ClientConnectionError, DaytonaConnectionError),
    (httpx.NetworkError, DaytonaConnectionError),
    (ConnectionError, DaytonaConnectionError),
)


def _prefix_message(message_prefix: str, message: str) -> str:
    if not message_prefix:
        return message

    return f"{message_prefix}{message}"


def build_context_error(error: Exception, message: str) -> DaytonaError:
    """Keep recovery classification, but no credential-bearing details, in SDK spans."""
    if isinstance(error, DaytonaError):
        return type(error)(message, status_code=error.status_code)
    if isinstance(error, OPENAPI_EXCEPTIONS):
        return create_daytona_error(message, status_code=getattr(error, "status", None))
    for source_error, error_class in TRANSPORT_ERROR_TO_DAYTONA_ERROR:
        if isinstance(error, source_error):
            return error_class(message)
    return DaytonaError(message)


def is_validation_error(exc: BaseException) -> bool:
    """Whether ``exc`` is, or was caused by, a pydantic ``ValidationError``.

    ``intercept_errors`` re-wraps exceptions in ``DaytonaError``, so a DTO
    validation failure surfaces wrapped — walk the ``__cause__``/``__context__``
    chain instead of matching on the top-level type or message text.
    """
    seen: set[int] = set()
    current: BaseException | None = exc
    while current is not None and id(current) not in seen:
        if isinstance(current, ValidationError):
            return True
        seen.add(id(current))
        current = current.__cause__ or current.__context__
    return False


def _parse_openapi_exception(
    exception: OpenApiDaytonaException,
) -> tuple[str, str | None, str | None]:
    """Extract (message, code, source) from a Daytona wire envelope in the exception body."""
    if not has_body(exception):
        return str(exception), None, None

    body_str: str = str(exception.body)
    message: str = body_str
    code: str | None = None
    source: str | None = None
    try:
        data = json.loads(body_str)
        if isinstance(data, dict):
            typed_data: dict[str, object] = cast(dict[str, object], data)
            msg: object | None = typed_data.get("message")
            if not isinstance(msg, str):
                msg = typed_data.get("error")
            if isinstance(msg, str):
                message = msg
            code_value: object | None = typed_data.get("code")
            if not isinstance(code_value, str):
                code_value = typed_data.get("error_code")
            if isinstance(code_value, str):
                code = code_value
            source_value: object | None = typed_data.get("source")
            if isinstance(source_value, str):
                source = source_value
    except json.JSONDecodeError:
        pass

    return message, code, source


def intercept_errors(
    message_prefix: str = "",
) -> Callable[[F], F]:
    """Decorator translating generated-client and transport errors into DaytonaError.

    All re-raises preserve ``__cause__`` via ``raise ... from e``.
    """

    def decorator(func: F) -> F:
        def process_n_raise_exception(e: Exception) -> NoReturn:
            if isinstance(e, DaytonaError):
                raise e.__class__(
                    _prefix_message(message_prefix, str(e)),
                    status_code=e.status_code,
                    headers=e.headers,
                    code=e.code,
                    source=e.source,
                ) from e

            if isinstance(e, OPENAPI_EXCEPTIONS):
                msg, code, source = _parse_openapi_exception(e)
                status_code = getattr(e, "status", None)
                headers = cast(Mapping[str, Any] | None, getattr(e, "headers", None))
                raise create_daytona_error(
                    _prefix_message(message_prefix, msg),
                    status_code=status_code,
                    headers=headers,
                    code=code,
                    source=source,
                ) from e

            for source_error, daytona_error_cls in TRANSPORT_ERROR_TO_DAYTONA_ERROR:
                if isinstance(e, source_error):
                    raise daytona_error_cls(_prefix_message(message_prefix, str(e))) from e

            if isinstance(e, RuntimeError) and SESSION_IS_CLOSED_ERROR_MESSAGE in str(e):
                raise DaytonaError(
                    (
                        f"{_prefix_message(message_prefix, str(e))}: Daytona client is closed"
                        " — sandbox is used outside its parent's context. "
                        "Ensure sandboxes are only used within the scope of their "
                        "parent Daytona object."
                    )
                ) from e

            raise DaytonaError(_prefix_message(message_prefix, str(e))) from e

        if inspect.isasyncgenfunction(func):
            async_gen_func = cast(Callable[..., AsyncIterator[Any]], func)

            @functools.wraps(func)
            async def async_gen_wrapper(*args: object, **kwargs: object) -> AsyncIterator[Any]:
                try:
                    async for item in async_gen_func(*args, **kwargs):
                        yield item
                except Exception as e:
                    process_n_raise_exception(e)

            return cast(F, async_gen_wrapper)

        if inspect.isgeneratorfunction(func):
            sync_gen_func = cast(Callable[..., Iterator[Any]], func)

            @functools.wraps(func)
            def sync_gen_wrapper(*args: object, **kwargs: object) -> Iterator[Any]:
                try:
                    yield from sync_gen_func(*args, **kwargs)
                except Exception as e:
                    process_n_raise_exception(e)

            return cast(F, sync_gen_wrapper)

        if inspect.iscoroutinefunction(func):
            async_func = cast(Callable[..., Awaitable[object]], func)

            @functools.wraps(func)
            async def async_wrapper(*args: object, **kwargs: object) -> object:
                try:
                    return await async_func(*args, **kwargs)
                except Exception as e:
                    process_n_raise_exception(e)

            return cast(F, async_wrapper)

        sync_func = cast(Callable[..., object], func)

        @functools.wraps(func)
        def sync_wrapper(*args: object, **kwargs: object) -> object:
            try:
                return sync_func(*args, **kwargs)
            except Exception as e:
                process_n_raise_exception(e)

        return cast(F, sync_wrapper)

    return decorator
