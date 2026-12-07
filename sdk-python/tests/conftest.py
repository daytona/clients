# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Shared fixtures and mock setup for Daytona Python SDK tests."""

from __future__ import annotations

import contextlib
import sys
import threading
from collections.abc import Iterator
from dataclasses import dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any, cast
from unittest.mock import AsyncMock, MagicMock

import pytest
from pydantic import TypeAdapter, ValidationError

from daytona_api_client import Sandbox as SyncSandboxDto
from daytona_api_client import SandboxNode as SyncSandboxNodeDto
from daytona_api_client import SandboxState

SDK_SRC = Path(__file__).resolve().parents[1] / "src"
if str(SDK_SRC) not in sys.path:
    sys.path.insert(0, str(SDK_SRC))


def make_pydantic_validation_error() -> ValidationError:
    try:
        TypeAdapter(int).validate_python("not-an-int")
    except ValidationError as exc:
        return exc
    raise AssertionError("expected a pydantic ValidationError")


def make_sandbox_dto(
    sandbox_id: str = "test-sandbox-id",
    name: str = "test-sandbox",
    state: SandboxState = SandboxState.STARTED,
    organization_id: str = "test-org-id",
    user: str = "daytona",
    target: str = "us",
    cpu: int = 4,
    gpu: int = 0,
    memory: int = 8,
    disk: int = 30,
    **kwargs: Any,
) -> SyncSandboxDto:
    """Create a mock SandboxDto with sensible defaults."""
    node_count = cast(int, kwargs.get("node_count", 1))
    node_defaults = {
        "state": cast(SandboxState, kwargs.get("state", state)),
        "incarnation": 1,
        "cpu": cast(int, kwargs.get("cpu", cpu)) // node_count,
        "gpu": cast(int, kwargs.get("gpu", gpu)) // node_count,
        "memory": cast(int, kwargs.get("memory", memory)) // node_count,
        "disk": cast(int, kwargs.get("disk", disk)) // node_count,
    }
    return SyncSandboxDto(
        nodes=[
            SyncSandboxNodeDto.from_dict({**node_defaults, **node})
            for node in cast(
                list[dict[str, Any]],
                kwargs.get(
                    "nodes",
                    [
                        {
                            "rank": rank,
                            "id": (
                                cast(str, kwargs.get("id", sandbox_id)) if rank == 0 else f"{sandbox_id}-worker-{rank}"
                            ),
                        }
                        for rank in range(node_count)
                    ],
                ),
            )
        ],
        node_count=node_count,
        topology_generation=cast(int, kwargs.get("topology_generation", 1)),
        degraded=cast(bool | None, kwargs.get("degraded", None)),
        id=cast(str, kwargs.get("id", sandbox_id)),
        name=cast(str, kwargs.get("name", name)),
        organization_id=cast(str, kwargs.get("organization_id", organization_id)),
        snapshot=cast(str | None, kwargs.get("snapshot", "default-snapshot")),
        user=cast(str, kwargs.get("user", user)),
        env=cast(dict[str, str], kwargs.get("env", {"PATH": "/usr/bin"})),
        labels=cast(dict[str, str], kwargs.get("labels", {"code-toolbox-language": "python"})),
        public=cast(bool, kwargs.get("public", False)),
        target=cast(str, kwargs.get("target", target)),
        cpu=cast(int, kwargs.get("cpu", cpu)),
        gpu=cast(int, kwargs.get("gpu", gpu)),
        memory=cast(int, kwargs.get("memory", memory)),
        disk=cast(int, kwargs.get("disk", disk)),
        state=cast(SandboxState, kwargs.get("state", state)),
        error_reason=cast(str | None, kwargs.get("error_reason", None)),
        recoverable=cast(bool | None, kwargs.get("recoverable", None)),
        backup_state=cast(str | None, kwargs.get("backup_state", None)),
        backup_created_at=cast(str | None, kwargs.get("backup_created_at", None)),
        auto_stop_interval=cast(int | None, kwargs.get("auto_stop_interval", 15)),
        auto_pause_interval=cast(int | None, kwargs.get("auto_pause_interval", None)),
        auto_archive_interval=cast(int | None, kwargs.get("auto_archive_interval", 10080)),
        auto_delete_interval=cast(int | None, kwargs.get("auto_delete_interval", -1)),
        volumes=cast(list[Any] | None, kwargs.get("volumes", None)),
        build_info=cast(Any, kwargs.get("build_info", None)),
        created_at=cast(str | None, kwargs.get("created_at", "2025-01-01T00:00:00Z")),
        updated_at=cast(str | None, kwargs.get("updated_at", "2025-01-01T00:00:00Z")),
        network_block_all=cast(bool, kwargs.get("network_block_all", False)),
        kvm=cast(bool, kwargs.get("kvm", False)),
        network_allow_list=cast(str | None, kwargs.get("network_allow_list", None)),
        domain_allow_list=cast(str | None, kwargs.get("domain_allow_list", None)),
        outbound_proxy_url=cast(str | None, kwargs.get("outbound_proxy_url", None)),
        auto_destroy_at=cast(str | None, kwargs.get("auto_destroy_at", None)),
        queue_timeout=cast(int | None, kwargs.get("queue_timeout", None)),
        queue_timed_out_at=cast(str | None, kwargs.get("queue_timed_out_at", None)),
        spot_evicted_at=cast(str | None, kwargs.get("spot_evicted_at", None)),
        sandbox_class=cast(str | None, kwargs.get("sandbox_class", "container")),
        warm_pool_id=cast(str | None, kwargs.get("warm_pool_id", "wp-123")),
        daemon_version=cast(str | None, kwargs.get("daemon_version", "0.52.0")),
        gpu_type=cast(str | None, kwargs.get("gpu_type", None)),
        desired_state=cast(str | None, kwargs.get("desired_state", None)),
        otel_endpoint_override=cast(str | None, kwargs.get("otel_endpoint_override", "https://otel.example.com")),
        toolbox_proxy_url=cast(str, kwargs.get("toolbox_proxy_url", "http://localhost:2280")),
    )


@pytest.fixture
def sandbox_dto():
    """Return a started SandboxDto."""
    return make_sandbox_dto()


@pytest.fixture
def stopped_sandbox_dto():
    """Return a stopped SandboxDto."""
    return make_sandbox_dto(state=SandboxState.STOPPED)


@pytest.fixture
def mock_toolbox_api_client():
    """Return a MagicMock for the sync ToolboxApiClient."""
    client = MagicMock()
    client.default_headers = {"Authorization": "Bearer test-key"}
    return client


@pytest.fixture
def mock_async_toolbox_api_client():
    """Return a MagicMock for the async ToolboxApiClient."""
    client = MagicMock()
    client.default_headers = {"Authorization": "Bearer test-key"}
    return client


@pytest.fixture
def mock_sandbox_api():
    """Return a MagicMock for the sync SandboxApi."""
    api = MagicMock()
    return api


@pytest.fixture
def mock_async_sandbox_api():
    """Return an AsyncMock for the async SandboxApi."""
    api = AsyncMock()
    return api


@dataclass
class RecordedRequest:
    method: str
    path: str
    headers: dict[str, str]
    body: bytes


class RecordingHttpServer:
    """A loopback HTTP server that records requests and answers each one with a canned JSON response."""

    def __init__(self) -> None:
        self.requests: list[RecordedRequest] = []
        self.status: int = 200
        self.response_body: bytes = b"{}"
        self.response_headers: dict[str, str] = {}
        recorder = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self) -> None:  # noqa: N802
                self.do_POST()

            def do_POST(self) -> None:  # noqa: N802
                length = int(self.headers.get("Content-Length") or 0)
                recorder.requests.append(
                    RecordedRequest(
                        method=self.command,
                        path=self.path,
                        headers={key.lower(): value for key, value in self.headers.items()},
                        body=self.rfile.read(length),
                    )
                )
                self.send_response(recorder.status)
                self.send_header("Content-Type", "application/json")
                for key, value in recorder.response_headers.items():
                    self.send_header(key, value)
                self.send_header("Content-Length", str(len(recorder.response_body)))
                self.end_headers()
                _ = self.wfile.write(recorder.response_body)

            def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
                pass

        self._server: ThreadingHTTPServer = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self._thread: threading.Thread = threading.Thread(target=self._server.serve_forever, daemon=True)

    @property
    def url(self) -> str:
        host, port = cast(tuple[str, int], self._server.server_address)
        return f"http://{host}:{port}"

    def start(self) -> None:
        self._thread.start()

    def stop(self) -> None:
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=5)


@pytest.fixture
def recording_http_server() -> Iterator[RecordingHttpServer]:
    """Serve a local HTTP endpoint for tests that exercise the generated clients' real transport."""
    server = RecordingHttpServer()
    server.start()
    try:
        yield server
    finally:
        server.stop()


@pytest.fixture
def env_with_api_key(monkeypatch):
    """Set standard env vars for Daytona client initialization."""
    monkeypatch.setenv("DAYTONA_API_KEY", "test-api-key-123")
    monkeypatch.setenv("DAYTONA_API_URL", "https://test.daytona.io/api")
    monkeypatch.setenv("DAYTONA_TARGET", "us")


@pytest.fixture
def env_with_jwt(monkeypatch):
    """Set JWT-based env vars for Daytona client initialization."""
    monkeypatch.setenv("DAYTONA_JWT_TOKEN", "test-jwt-token-123")
    monkeypatch.setenv("DAYTONA_ORGANIZATION_ID", "test-org-id")
    monkeypatch.setenv("DAYTONA_API_URL", "https://test.daytona.io/api")
    monkeypatch.setenv("DAYTONA_TARGET", "us")


class FakeEventDispatcher:
    """Event dispatcher stand-in that tracks listeners and the subscribe messages it would send."""

    def __init__(self, connected: bool = True) -> None:
        self.is_connected: bool = connected
        self.connection_epoch: int = 1
        self.listeners: dict[str, list[Any]] = {}
        self.sent: list[tuple[str, str]] = []

    def subscribe(self, resource_id: str, handler: Any, events: list[str]) -> Any:
        del events
        if resource_id not in self.listeners:
            self.listeners[resource_id] = []
            self.sent.append(("subscribe", resource_id))
        self.listeners[resource_id].append(handler)

        def unsubscribe() -> None:
            handlers = self.listeners.get(resource_id, [])
            if handler in handlers:
                handlers.remove(handler)
                if not handlers:
                    del self.listeners[resource_id]
                    self.sent.append(("unsubscribe", resource_id))

        return unsubscribe

    def is_served(self, resource_id: str) -> bool:
        return resource_id in self.listeners

    def is_event_backed(self, resource_id: str) -> bool:
        return self.is_connected and self.is_served(resource_id)


class OtelRecorder:
    """Records the spans and duration metrics that the instrumentation decorators emit."""

    def __init__(self) -> None:
        self.spans: list[tuple[str, dict[str, Any]]] = []
        self.metrics: list[tuple[str, dict[str, Any]]] = []

    @contextlib.contextmanager
    def start_as_current_span(self, name: str, attributes: dict[str, Any] | None = None) -> Iterator[MagicMock]:
        self.spans.append((name, dict(attributes or {})))
        yield MagicMock()

    def create_histogram(self, name: str, **_kwargs: object) -> MagicMock:
        histogram = MagicMock()
        histogram.record.side_effect = lambda _value, labels: self.metrics.append((name, dict(labels)))
        return histogram


@pytest.fixture
def otel_recorder(monkeypatch: pytest.MonkeyPatch) -> OtelRecorder:
    from daytona._utils import otel_decorator

    recorder = OtelRecorder()
    monkeypatch.setattr(otel_decorator, "get_tracer", lambda: recorder)
    monkeypatch.setattr(otel_decorator, "get_meter", lambda: recorder)
    monkeypatch.setattr(otel_decorator, "_execution_histograms", {})
    return recorder
