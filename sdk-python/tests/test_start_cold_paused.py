# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Start cold-boots paused sandboxes; only resume restores their memory."""

from collections.abc import Iterator
from typing import Literal

import httpx
import pytest
import respx
from test_core import _sandbox_detail_payload

from daytona import AsyncDaytona, Daytona, DaytonaConfig
from daytona.v2 import ConflictError


@pytest.fixture
def lifecycle_api(
    source_status: str, operation: Literal["start", "resume"], sandbox_class: str
) -> Iterator[respx.Router]:
    # Given cached metadata; only the API decides whether submission is valid.
    paused = _sandbox_detail_payload("sbx", source_status, sandbox_class=sandbox_class, persistent=True)
    running = {
        **paused,
        "status": "running",
        "mac_boot_mode": "cold" if operation == "start" else "restored",
    }
    reads = [
        httpx.Response(200, json=paused),  # get() builds the handle.
        # A macOS sandbox seen reaching started is read once more.
        httpx.Response(200, json=running),
    ]
    # With the events stream off (conftest), the wait reads in batches: a
    # cold start first passes through stopped, which is no failure for it.
    item = {key: value for key, value in running.items() if key != "mac_boot_mode"}
    batches = [
        *(
            [httpx.Response(200, json={"sandboxes": [{**item, "status": "stopped"}]})]
            if operation == "start"
            else []
        ),
        httpx.Response(200, json={"sandboxes": [item]}),
    ]
    # A refused request reads nothing: the wait's routes go unused then.
    with respx.mock(base_url="http://api.invalid", assert_all_called=False) as router:
        router.get("/sandboxes/batch-wait").mock(side_effect=batches)
        router.get("/sandboxes/sbx").mock(side_effect=reads)
        accepted = source_status == "paused" or (source_status == "stopped" and operation == "start")
        router.post(f"/sandboxes/sbx/{operation}").respond(
            202 if accepted else 409,
            json=(
                {"id": "sbx", "status": "booting"}
                if accepted
                else {"message": "refused", "code": "CONFLICT", "source": "DAYTONA_API"}
            ),
        )
        yield router


def _assert_one_request_then_the_wait(
    router: respx.Router, operation: Literal["start", "resume"], sandbox_class: str
) -> None:
    """The operation's one request comes first (nothing is read before it),
    then the wait's batched reads, held for ``running``, and for macOS the
    read after ``started``."""
    calls = [(call.request.method, call.request.url.path) for call in router.calls[1:]]
    batches = [call.request for call in router.calls[1:] if call.request.url.path == "/sandboxes/batch-wait"]
    assert calls == [
        ("POST", f"/sandboxes/sbx/{operation}"),
        *[("GET", "/sandboxes/batch-wait")] * len(batches),
        *([("GET", "/sandboxes/sbx")] if sandbox_class == "macos" else []),
    ]
    assert batches and batches[0].url.params["wait"] == "running"
    assert len(batches) == (2 if operation == "start" else 1)


@pytest.mark.anyio
@pytest.mark.parametrize(
    ("source_status", "operation"), [("paused", "start"), ("stopped", "start"), ("paused", "resume")]
)
@pytest.mark.parametrize("sandbox_class", ["linux", "macos"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
async def test_async_lifecycle_uses_the_requested_boot_when_paused(
    lifecycle_api: respx.Router,
    operation: Literal["start", "resume"],
    sandbox_class: str,
    entrypoint: Literal["handle", "client_handle", "id"],
) -> None:
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")

        # When the caller chooses cold start or memory-preserving resume.
        if entrypoint == "handle":
            await {"start": sandbox.start, "resume": sandbox.resume}[operation]()
        else:
            await {"start": root.v2.start, "resume": root.v2.resume}[operation](
                "sbx" if entrypoint == "id" else sandbox
            )

        # Then completion follows the chosen boot, without substituting the other.
        _assert_one_request_then_the_wait(lifecycle_api, operation, sandbox_class)
        if entrypoint != "id":
            assert sandbox.state == "started"
            if sandbox_class == "macos":
                assert sandbox.mac_boot_mode == ("cold" if operation == "start" else "restored")


@pytest.mark.parametrize(
    ("source_status", "operation"), [("paused", "start"), ("stopped", "start"), ("paused", "resume")]
)
@pytest.mark.parametrize("sandbox_class", ["linux", "macos"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
def test_sync_lifecycle_uses_the_requested_boot_when_paused(
    lifecycle_api: respx.Router,
    operation: Literal["start", "resume"],
    sandbox_class: str,
    entrypoint: Literal["handle", "client_handle", "id"],
) -> None:
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.get("sbx")

        # When the caller chooses cold start or memory-preserving resume.
        if entrypoint == "handle":
            {"start": sandbox.start, "resume": sandbox.resume}[operation]()
        else:
            {"start": root.v2.start, "resume": root.v2.resume}[operation](
                "sbx" if entrypoint == "id" else sandbox
            )

        # Then the synchronous bridge preserves the requested operation and wait.
        _assert_one_request_then_the_wait(lifecycle_api, operation, sandbox_class)
        if entrypoint != "id":
            assert sandbox.state == "started"
            if sandbox_class == "macos":
                assert sandbox.mac_boot_mode == ("cold" if operation == "start" else "restored")


_REFUSED = [
    (status, operation)
    for status in ("running", "booting", "pausing", "stopping")
    for operation in ("start", "resume")
] + [("stopped", "resume")]


@pytest.mark.anyio
@pytest.mark.parametrize(("source_status", "operation"), _REFUSED)
@pytest.mark.parametrize("sandbox_class", ["linux", "macos"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
async def test_async_lifecycle_refusal_does_not_wait(
    lifecycle_api: respx.Router,
    operation: Literal["start", "resume"],
    entrypoint: Literal["handle", "client_handle", "id"],
) -> None:
    # Given a handle obtained before the attempted operation.
    async with AsyncDaytona(DaytonaConfig(api_key="key")) as root:
        sandbox = await root.v2.get("sbx")

        # When the API refuses the requested operation.
        with pytest.raises(ConflictError) as caught:
            if entrypoint == "handle":
                await {"start": sandbox.start, "resume": sandbox.resume}[operation]()
            else:
                await {"start": root.v2.start, "resume": root.v2.resume}[operation](
                    "sbx" if entrypoint == "id" else sandbox
                )

        # Then the typed refusal propagates without a preflight or wait read.
        assert (caught.value.status_code, caught.value.code, caught.value.source) == (
            409,
            "CONFLICT",
            "DAYTONA_API",
        )
        assert [(call.request.method, call.request.url.path) for call in lifecycle_api.calls[1:]] == [
            ("POST", f"/sandboxes/sbx/{operation}")
        ]


@pytest.mark.parametrize(("source_status", "operation"), _REFUSED)
@pytest.mark.parametrize("sandbox_class", ["linux", "macos"])
@pytest.mark.parametrize("entrypoint", ["handle", "client_handle", "id"])
def test_sync_lifecycle_refusal_does_not_wait(
    lifecycle_api: respx.Router,
    operation: Literal["start", "resume"],
    entrypoint: Literal["handle", "client_handle", "id"],
) -> None:
    # Given a handle obtained before the attempted operation.
    with Daytona(DaytonaConfig(api_key="key")) as root:
        sandbox = root.v2.get("sbx")

        # When the API refuses the requested operation.
        with pytest.raises(ConflictError) as caught:
            if entrypoint == "handle":
                {"start": sandbox.start, "resume": sandbox.resume}[operation]()
            else:
                {"start": root.v2.start, "resume": root.v2.resume}[operation](
                    "sbx" if entrypoint == "id" else sandbox
                )

        # Then the sync bridge preserves the refusal and performs no wait read.
        assert (caught.value.status_code, caught.value.code, caught.value.source) == (
            409,
            "CONFLICT",
            "DAYTONA_API",
        )
        assert [(call.request.method, call.request.url.path) for call in lifecycle_api.calls[1:]] == [
            ("POST", f"/sandboxes/sbx/{operation}")
        ]
