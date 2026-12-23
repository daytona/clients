# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""``read_many`` returns exactly one result per requested path and refuses a
bulk download response that does not answer the request it was sent for."""

from __future__ import annotations

import contextlib
import http.server
import json
import re
import threading
import time
from pathlib import Path
from typing import Any, Iterator, List, Sequence

import httpx
import pytest
from _handles import lazy_sandbox

from daytona import Daytona, DaytonaConfig
from daytona.v2._core import bulk_download_spec, parse_bulk_read_result
from daytona.v2.errors import BadRequestError
from daytona.v2.filesystem import AsyncFileSystemService
from daytona.v2.types import BulkReadError

BOUNDARY = "B"
CONTENT_TYPE = f"multipart/form-data; boundary={BOUNDARY}"


def _file(path: str, body: bytes) -> bytes:
    return (
        (
            f'--{BOUNDARY}\r\nContent-Disposition: form-data; name="file"; filename="{path}"\r\n'
            "Content-Type: application/octet-stream\r\n\r\n"
        ).encode()
        + body
        + b"\r\n"
    )


def _error(path: str, code: str = "FILE_NOT_FOUND") -> bytes:
    payload = {"path": path, "code": code, "message": f"{path}: failed", "source": "DAYTONA_DAEMON"}
    return (
        f'--{BOUNDARY}\r\nContent-Disposition: form-data; name="error"; filename="{path}"\r\n'
        f"Content-Type: application/json\r\n\r\n{json.dumps(payload)}\r\n"
    ).encode()


def _response(*parts: bytes, tail: bytes = b"") -> bytes:
    return b"".join(parts) + f"--{BOUNDARY}--\r\n".encode() + tail


def _parse(body: bytes, paths: Sequence[str]):  # type: ignore[no-untyped-def]
    return parse_bulk_read_result(body, paths=paths, content_type=CONTENT_TYPE)


def test_one_part_per_requested_path_is_read() -> None:
    result = _parse(_response(_file("/a", b"one"), _error("/b")), ["/a", "/b"])

    assert result.files == {"/a": b"one"}
    assert [entry.path for entry in result.errors] == ["/b"]


@pytest.mark.parametrize(
    ("body", "message"),
    [
        (_response(_file("/a", b"one"), _file("/a", b"two")), "second part for /a"),
        # An error part right after the file part of the same path answers that path only.
        (_response(_file("/a", b"one"), _error("/a")), "no part for /b"),
        (_response(_error("/a"), _file("/a", b"one")), "second part for /a"),
        (_response(_error("/a"), _error("/a")), "second part for /a"),
        (_response(_file("/a", b"one"), _file("/c", b"x")), "part for /c, which was not requested"),
        (_response(_file("/a", b"one"), _error("/c")), "part for /c, which was not requested"),
        (_response(_file("/a", b"one")), "no part for /b"),
        (_response(), "no part for /a"),
        (
            _response(_file("/a", b"one"), _file("/b", b"two"), tail=_file("/c", b"x")),
            "data after the closing delimiter",
        ),
        (_response(_file("/a", b"one"), _file("/b", b"two"), tail=b"x"), "data after the closing delimiter"),
    ],
)
def test_a_response_that_does_not_answer_the_request_is_refused(body: bytes, message: str) -> None:
    with pytest.raises(BadRequestError, match=message) as info:
        _parse(body, ["/a", "/b"])
    assert (info.value.status_code, info.value.code, info.value.source) == (400, "BAD_REQUEST", "SDK")


@pytest.mark.parametrize("closing", [b"--B--", b"--B--\r\n", b"--B-- \t\r\n"])
def test_a_closing_delimiter_that_ends_the_body_is_complete(closing: bytes) -> None:
    assert _parse(_file("/a", b"one") + closing, ["/a"]).files == {"/a": b"one"}


def test_a_failure_while_a_file_is_sent_reports_only_the_error() -> None:
    result = _parse(
        _response(_file("/a", b"partial"), _error("/a", "FILE_READ_FAILED"), _file("/b", b"two")),
        ["/a", "/b"],
    )

    assert result.files == {"/b": b"two"}
    assert result.errors == (
        BulkReadError(path="/a", message="/a: failed", code="FILE_READ_FAILED", source="DAYTONA_DAEMON"),
    )


def test_a_part_without_a_name_is_refused() -> None:
    unnamed = f"--{BOUNDARY}\r\nX-Other: 1\r\n\r\nrest\r\n".encode()
    with pytest.raises(BadRequestError, match="part without a name"):
        _parse(_response(_file("/a", b"one"), unnamed, _file("/b", b"two")), ["/a", "/b"])


def test_a_named_part_of_another_kind_is_skipped() -> None:
    other = f'--{BOUNDARY}\r\nContent-Disposition: form-data; name="summary"\r\n\r\n{{}}\r\n'.encode()
    result = _parse(_response(_file("/a", b"one"), other, _file("/b", b"two")), ["/a", "/b"])
    assert result.files == {"/a": b"one", "/b": b"two"}


def test_a_windows_sandbox_answer_is_keyed_by_the_requested_path() -> None:
    result = _parse(_response(_file("\\w\\a", b"one"), _error("\\w\\b")), ["/w/a", "/w/b"])

    assert result.files == {"/w/a": b"one"}
    assert [entry.path for entry in result.errors] == ["/w/b"]


def test_a_windows_failure_while_a_file_is_sent_matches_either_spelling() -> None:
    body = _response(_file("\\w\\a", b"partial"), _error("/w/a", "FILE_READ_FAILED"), _file("\\w\\b", b"two"))
    result = _parse(body, ["/w/a", "/w/b"])

    assert result.files == {"/w/b": b"two"}
    assert [(entry.path, entry.code) for entry in result.errors] == [("/w/a", "FILE_READ_FAILED")]


def test_both_spellings_of_a_windows_path_keep_their_own_entries() -> None:
    result = _parse(_response(_file("\\a\\b", b"one"), _file("\\a\\b", b"two")), ["/a/b", "\\a\\b"])
    assert result.files == {"\\a\\b": b"one", "/a/b": b"two"}


_PART_HEADER_CASES = json.loads(
    (Path(__file__).parent / "fixtures/bulk-read-part-headers.json").read_text("utf-8")
)["cases"]
_REFUSED_MESSAGES = {
    "unnamed": "part without a name",
    "headers": "invalid multipart response headers",
    "disposition": "invalid multipart content disposition",
    "filename": "filename",
}


def test_a_long_header_name_is_read() -> None:
    headers = "X" * 500_000 + ': y\r\nContent-Disposition: form-data; name="file"; filename="/a"\r\n\r\n'
    body = f"--{BOUNDARY}\r\n{headers}one\r\n--{BOUNDARY}--\r\n".encode()
    assert _parse(body, ["/a"]).files == {"/a": b"one"}


@pytest.mark.parametrize("case", _PART_HEADER_CASES, ids=[case["name"] for case in _PART_HEADER_CASES])
def test_part_headers_are_read_as_in_every_sdk(case: dict[str, Any]) -> None:
    """Shared with the TypeScript and Go suites (fixtures/bulk-read-part-headers.json)."""
    headers = case["headers"].encode("latin-1" if case.get("latin1") else "utf-8")
    body = f"--{BOUNDARY}\r\n".encode() + headers + f"one\r\n--{BOUNDARY}--\r\n".encode()
    if "refused" not in case:
        assert _parse(body, [case["path"]]).files == {case["path"]: b"one"}
        return
    with pytest.raises(BadRequestError, match=re.escape(_REFUSED_MESSAGES[case["refused"]])) as info:
        _parse(body, [case["path"]])
    assert (info.value.status_code, info.value.code, info.value.source) == (400, "BAD_REQUEST", "SDK")


def test_a_backslash_path_on_another_sandbox_is_its_own_path() -> None:
    result = _parse(_response(_file("\\a", b"one"), _file("/a", b"two")), ["/a", "\\a"])
    assert result.files == {"\\a": b"one", "/a": b"two"}


# File content that looks like further parts, as a fixed-boundary sandbox frames it.
_LOOKS_LIKE_PARTS = (
    b"text\r\n--B\r\n"
    b'Content-Disposition: form-data; name="file"; filename="/b"\r\n\r\nother\r\n'
    b"--B\r\n"
    b'Content-Disposition: form-data; name="file"; filename="/c"\r\n\r\nextra'
)


@pytest.mark.parametrize(
    ("parts", "paths"),
    [
        # The look-alike parts come before the real part of /b.
        ((_file("/a", _LOOKS_LIKE_PARTS), _file("/b", b"real")), ["/a", "/b"]),
        # The real part of /b comes first.
        ((_file("/b", b"real"), _file("/a", _LOOKS_LIKE_PARTS)), ["/b", "/a"]),
        # An early closing delimiter inside the content.
        ((_file("/a", b"text\r\n--B--\r\n"), _file("/b", b"real")), ["/a", "/b"]),
        # A look-alike error part for a file that was read.
        (
            (
                _file("/a", b"text\r\n" + _error("/b")[:-2]),
                _file("/b", b"real"),
            ),
            ["/a", "/b"],
        ),
        # Ordinary text with a delimiter line followed by more text.
        ((_file("/a", b"line\r\n--B\r\nnext: line\r\n\r\nmore"), _file("/b", b"real")), ["/a", "/b"]),
        # A delimiter line with no blank line after it: in the middle, at the end,
        # followed by a header-like line, and before an error part.
        ((_file("/a", b"x\r\n--B\r\ny"), _file("/b", b"real")), ["/a", "/b"]),
        ((_file("/a", b"notes\r\n--B"), _file("/b", b"real")), ["/a", "/b"]),
        ((_file("/a", b"notes\r\n--B\r\nTo: x\r\nmore"), _file("/b", b"real")), ["/a", "/b"]),
        ((_file("/a", b"x\r\n--B\r\ny"), _error("/b")), ["/a", "/b"]),
        ((_file("/a", b"notes\r\n--B"), _error("/b")), ["/a", "/b"]),
    ],
)
def test_file_content_that_looks_like_parts_never_changes_another_result(
    parts: tuple[bytes, ...], paths: List[str]
) -> None:
    with pytest.raises(BadRequestError):
        _parse(_response(*parts), paths)


def test_each_path_is_requested_once() -> None:
    assert bulk_download_spec(["/a", "/b", "/a"], timeout=None).json_body == {"paths": ["/a", "/b"]}


@pytest.mark.anyio
async def test_read_many_checks_the_response_against_the_paths_it_sent() -> None:
    sent: list[object] = []

    def respond(request: httpx.Request) -> httpx.Response:
        sent.append(json.loads(request.content))
        return httpx.Response(
            200,
            headers={"content-type": CONTENT_TYPE},
            content=_response(_file("/a", b"1"), _file("/c", b"3")),
        )

    class Transport:
        async def request(self, method: str, path: str, **kwargs: object) -> httpx.Response:
            return respond(httpx.Request(method, "http://t" + path, json=kwargs.get("json")))

    fs = AsyncFileSystemService(Transport())  # type: ignore[arg-type]
    with pytest.raises(BadRequestError, match="part for /c, which was not requested"):
        await fs.read_many(["/a", "/b", "/a"])
    assert sent == [{"paths": ["/a", "/b"]}]


@contextlib.contextmanager
def _bulk_server(bodies: List[bytes]) -> Iterator[str]:
    class Handler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *_args: object) -> None:
            pass

        def do_POST(self) -> None:
            self.rfile.read(int(self.headers.get("Content-Length") or 0))
            body = bodies.pop(0)
            self.send_response(200)
            self.send_header("Content-Type", CONTENT_TYPE)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    server.daemon_threads = True
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield f"http://127.0.0.1:{server.server_address[1]}"
    finally:
        server.shutdown()
        server.server_close()


def test_the_sync_client_checks_the_response_too() -> None:
    good = _response(_file("/a", b"1"), _error("/b"))
    repeated = _response(_file("/a", b"1"), _file("/b", b"2"), _file("/b", b"3"))
    with _bulk_server([good, repeated]) as base, Daytona(DaytonaConfig(api_key="k")) as root:
        sandbox = lazy_sandbox(root.v2, "sbx", toolbox_url=base, access_token="t")
        assert sandbox.fs.read_many(["/a", "/b"]).files == {"/a": b"1"}
        with pytest.raises(BadRequestError, match="second part for /b"):
            sandbox.fs.read_many(["/a", "/b"])


@pytest.mark.timing
def test_a_header_folded_over_many_lines_is_read_in_linear_time() -> None:
    # Joining each continuation line onto the value so far copies it every time;
    # at this size that took about 15 seconds, collecting the pieces takes well under one.
    folded = (
        (
            f'--{BOUNDARY}\r\nContent-Disposition: form-data; name="file"; filename="/a"\r\nX-Folded: a\r\n'
        ).encode()
        + b" b\r\n" * 640_000
        + b"\r\none\r\n"
    )
    started = time.monotonic()

    result = _parse(_response(folded), ["/a"])

    assert result.files == {"/a": b"one"}
    assert time.monotonic() - started < 5


@pytest.mark.timing
def test_a_content_disposition_with_many_parameters_is_read_in_linear_time() -> None:
    # Slicing the rest of the header for every parameter took about 9 seconds at
    # this size; walking it by index takes well under one.
    disposition = 'form-data; name="file"; filename="/a"' + "; a=1" * 160_000
    part = (
        f"--{BOUNDARY}\r\nContent-Disposition: {disposition}\r\n"
        "Content-Type: application/octet-stream\r\n\r\none\r\n"
    ).encode()
    started = time.monotonic()

    result = _parse(_response(part), ["/a"])

    assert result.files == {"/a": b"one"}
    assert time.monotonic() - started < 3
