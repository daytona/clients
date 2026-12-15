# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Build queue deadlines preserve the image wait's error and retry policy."""

from __future__ import annotations

import httpx
import pytest
from test_build_create_budget import BuildAPI

from daytona.v2 import ImageBuilder, ImageBuildTimeoutError, RequestTimeoutError, ServiceUnavailableError
from daytona.v2._transport import AsyncTransport
from daytona.v2.daytona import AsyncDaytona
from daytona.v2.types import DaytonaConfig


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("status", "elapsed", "build_timeout", "message"),
    [
        (
            503,
            60,
            None,
            "image build did not start within create_timeout_seconds (60 s); no sandbox was created",
        ),
        (503, 20, 20, "image build did not finish before timeout"),
        (408, 10, None, "server wait ended"),
    ],
)
async def test_build_wait_preserves_failure_provenance_with_a_create_budget(
    monkeypatch: pytest.MonkeyPatch,
    status: int,
    elapsed: float,
    build_timeout: float | None,
    message: str,
) -> None:
    # Given a pending build whose held read fails on the wire.
    api = BuildAPI([])
    monkeypatch.setattr("daytona.v2._clock.monotonic", lambda: api.now)

    def handle(request: httpx.Request) -> httpx.Response:
        if "wait" in request.url.params:
            api.now = 900 + elapsed
            return httpx.Response(
                status,
                json={
                    "message": "server wait ended",
                    "code": "SERVICE_UNAVAILABLE" if status == 503 else "REQUEST_TIMEOUT",
                    "source": "API",
                },
            )
        return api.handle(request)

    async with (
        httpx.AsyncClient(transport=httpx.MockTransport(handle)) as http,
        AsyncDaytona(DaytonaConfig(api_key="offline")) as client,
    ):
        await client._api.close()
        transport = AsyncTransport("https://api.test", "offline", client=http)
        client._api = transport
        client.images._transport = transport
        # When build-then-create encounters that failure under both budgets.
        with pytest.raises(RequestTimeoutError) as raised:
            await client.create_from_build(
                ImageBuilder.from_dockerfile("FROM alpine"),
                wait_seconds=0,
                create_timeout_seconds=60,
                build_timeout=build_timeout,
            )
    # Then an SDK deadline keeps the failed read as its cause; a server 408 stays a server error.
    assert str(raised.value) == message
    assert api.creates == []
    if status == 503:
        assert isinstance(raised.value, ImageBuildTimeoutError)
        cause: BaseException = raised.value
        while cause.__cause__ is not None:
            cause = cause.__cause__
        assert isinstance(cause, ServiceUnavailableError)
        assert raised.value.image_id == "img"
    else:
        assert not isinstance(raised.value, ImageBuildTimeoutError)
        assert raised.value.source == "API"
