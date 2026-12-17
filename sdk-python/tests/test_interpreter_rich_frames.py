# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A rich output the sandbox splits across log frames comes back whole.

Shared with the TypeScript SDK's ``interpreter-rich-frames.test.ts`` and the
Go SDK's ``run_code_rich_frames_test.go``.
"""

from __future__ import annotations

import base64
import codecs
import json
import warnings

import pytest

from daytona.v2._core import RequestSpec
from daytona.v2._rich_frames import RichFrameJoiner
from daytona.v2.interpreter import AsyncInterpreterService
from daytona.v2.process import AsyncProcessService
from daytona.v2.types import InterpreterResult

# The sandbox's log frame size: a larger payload is split into frames of this
# many bytes, and a character cut at a boundary moves to the next frame.
FRAME_BYTES = 65536


class _Transport:
    request_timeout_seconds = 30.0
    max_response_bytes = 0

    def __init__(self, responses: list[object]) -> None:
        self.responses = responses

    async def send(self, spec: RequestSpec) -> object:
        del spec
        return self.responses.pop(0)


def _process() -> dict[str, object]:
    return {
        "id": "proc-1",
        "kind": "code",
        "state": "running",
        "createdAt": "2026-01-01T00:00:00Z",
        "cwd": "/workspace",
        "stdin": "closed",
        "keepLogs": "on_exit_ttl",
        "truncatedHead": False,
        "language": "python",
    }


def _split(channel: str, payload: str) -> list[tuple[str, str]]:
    """Frames as the sandbox writes them: byte chunks, read as text."""
    raw = payload.encode()
    decoder = codecs.getincrementaldecoder("utf-8")()
    return [
        (channel, decoder.decode(raw[start : start + FRAME_BYTES]))
        for start in range(0, len(raw), FRAME_BYTES)
    ]


async def _run(frames: list[tuple[str, str]]) -> InterpreterResult:
    page = {
        "frames": [
            {"cursor": str(index), "channel": channel, "data": data, "timestamp": 1}
            for index, (channel, data) in enumerate(frames, start=1)
        ],
        "nextCursor": str(len(frames)),
        "eof": True,
        "truncatedHead": False,
    }
    transport = _Transport([_process(), {"reason": "exited", "exitCode": 0}, page])
    process = AsyncProcessService("sbx", transport)  # type: ignore[arg-type]
    interpreter = AsyncInterpreterService("sbx", transport, process)  # type: ignore[arg-type]
    return await interpreter.run("plot()")


def _png(size: int) -> str:
    return base64.b64encode(bytes(index % 251 for index in range(size))).decode()


def _display(png: str, text: str = "<Figure>") -> str:
    return json.dumps({"image/png": png, "text/plain": text}, separators=(",", ":"))


@pytest.mark.anyio
@pytest.mark.parametrize("size", [64 * 1024, 128 * 1024, 1024 * 1024])
async def test_a_display_output_split_across_frames_is_one_result(size: int) -> None:
    png = _png(size)
    frames = _split("display", _display(png))
    assert len(frames) > 1

    with warnings.catch_warnings():
        warnings.simplefilter("error")
        result = await _run([*frames, ("execute_result", '{"text/plain":"42"}')])

    assert [output.png for output in result.results] == [png, None]
    assert [output.text for output in result.results] == ["<Figure>", "42"]
    assert [output.is_main_result for output in result.results] == [False, True]


@pytest.mark.anyio
async def test_brackets_quotes_escapes_and_wide_characters_inside_strings_do_not_end_the_payload() -> None:
    text = ('{"a": [1, "}"]} \\" \\\\ ' + "\u00e9\u4e2d\U0001f600") * 9000
    payload = json.dumps({"text/plain": text, "application/json": {"k": [text[:100]]}}, ensure_ascii=False)
    frames = _split("execute_result", payload)
    assert len(frames) > 2

    result = await _run(frames)

    assert len(result.results) == 1
    assert result.results[0].text == text
    assert result.results[0].json == {"k": [text[:100]]}


@pytest.mark.anyio
async def test_consecutive_split_outputs_on_one_channel_stay_separate() -> None:
    first, second = _png(70_000), _png(200_000)
    # An output that fills its frames exactly is followed by another one.
    exact = _display(_png(10), "x" * (FRAME_BYTES * 2 - len(_display(_png(10), ""))))
    assert len(exact.encode()) == FRAME_BYTES * 2

    result = await _run(
        [
            *_split("display", _display(first)),
            *_split("display", exact),
            *_split("display", _display(second)),
        ]
    )

    assert [output.png for output in result.results] == [first, _png(10), second]


@pytest.mark.anyio
async def test_frames_of_other_channels_between_the_pieces_do_not_break_the_payload() -> None:
    png = _png(150_000)
    pieces = _split("display", _display(png))

    result = await _run([pieces[0], ("stdout", "a\n"), pieces[1], ("stderr", "b\n"), *pieces[2:]])

    assert [output.png for output in result.results] == [png]
    assert (result.logs.stdout, result.logs.stderr) == ("a\n", "b\n")


@pytest.mark.anyio
async def test_an_error_split_across_frames_is_the_run_error() -> None:
    traceback = ["line " + "x" * 1000] * 200
    payload = json.dumps({"ename": "ValueError", "evalue": "big", "traceback": traceback})

    result = await _run(_split("error", payload))

    assert result.error is not None
    assert (result.error.name, result.error.value, list(result.error.traceback)) == (
        "ValueError",
        "big",
        traceback,
    )


@pytest.mark.anyio
async def test_a_payload_whose_head_is_gone_is_dropped_with_a_warning_and_the_next_output_is_kept() -> None:
    lost = _split("display", _display(_png(200_000)))
    kept = _png(100_000)

    with pytest.warns(RuntimeWarning) as caught:
        result = await _run([*lost[2:], *_split("display", _display(kept))])

    assert [output.png for output in result.results] == [kept]
    messages = [str(warning.message) for warning in caught]
    assert len(messages) == len(lost) - 2
    assert all(m.startswith("interpreter output dropped: a display payload of ") for m in messages)
    assert all(
        m.endswith(" bytes from process proc-1 is not valid JSON (cut short or unreadable)") for m in messages
    )


@pytest.mark.anyio
async def test_a_payload_cut_short_by_the_end_of_the_log_is_dropped_with_a_warning() -> None:
    frames = _split("display", _display(_png(100_000)))
    kept_bytes = sum(len(data.encode()) for _, data in frames[:-1])

    with pytest.warns(RuntimeWarning, match=f"a display payload of {kept_bytes} bytes from process proc-1"):
        result = await _run([("execute_result", '{"text/plain":"1"}'), *frames[:-1]])

    assert [output.text for output in result.results] == ["1"]


@pytest.mark.anyio
async def test_a_payload_that_is_not_json_warns_and_a_non_object_value_stays_silent() -> None:
    with pytest.warns(RuntimeWarning, match="an? display payload of 8 bytes"):
        result = await _run([("display", "not-json"), ("display", "null"), ("display", "[1]")])
    assert result.results == ()

    with warnings.catch_warnings():
        warnings.simplefilter("error")
        result = await _run([("display", "null"), ("display", ""), ("execute_result", "5")])
    assert result.results == ()


def test_the_joiner_completes_payloads_in_order_per_channel() -> None:
    joiner = RichFrameJoiner()
    assert joiner.push("display", '{"a":"x') == []
    assert joiner.push("error", '{"ename":') == []
    assert joiner.push("display", '\\""}') == [("display", '{"a":"x\\""}')]
    assert joiner.push("display", "  ") == [("display", "  ")]
    assert joiner.flush() == [("error", '{"ename":')]
    assert joiner.flush() == []
