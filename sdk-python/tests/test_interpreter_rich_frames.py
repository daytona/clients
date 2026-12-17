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
from daytona.v2._rich_frames import MAX_RESYNC_CANDIDATES, RichFrameJoiner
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


async def _run(
    frames: list[tuple[str, str]], *, truncated_head: bool = False, page_size: int = 0
) -> InterpreterResult:
    """Run against a log of ``frames``, read in pages of ``page_size`` frames
    (one page by default); ``truncated_head``: retention removed the log's
    head, which every page reports."""
    size = page_size or max(len(frames), 1)
    chunks = [frames[start : start + size] for start in range(0, len(frames), size)] or [[]]
    responses: list[object] = [_process(), {"reason": "exited", "exitCode": 0}]
    for number, items in enumerate(chunks):
        first = number * size + 1
        responses.append(
            {
                "frames": [
                    {"cursor": str(first + index), "channel": channel, "data": data, "timestamp": 1}
                    for index, (channel, data) in enumerate(items)
                ],
                "nextCursor": str(first + len(items) - 1),
                "eof": number == len(chunks) - 1,
                "truncatedHead": truncated_head,
            }
        )
    transport = _Transport(responses)
    process = AsyncProcessService("sbx", transport)  # type: ignore[arg-type]
    interpreter = AsyncInterpreterService("sbx", transport, process)  # type: ignore[arg-type]
    return await interpreter.run("plot()")


def _dropped(size: int, channel: str = "display") -> str:
    return (
        f"interpreter output dropped: {size} bytes on channel {channel} from process proc-1 "
        "(cut short, larger than 32 MiB, or not an output object)"
    )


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
async def test_a_payload_whose_head_is_gone_is_dropped_with_one_warning_and_the_next_output_is_kept() -> None:
    lost = _split("display", _display(_png(200_000)))
    kept = _png(100_000)
    lost_bytes = sum(len(data.encode()) for _, data in lost[2:])

    with pytest.warns(RuntimeWarning) as caught:
        result = await _run([*lost[2:], *_split("display", _display(kept))], truncated_head=True)

    assert [output.png for output in result.results] == [kept]
    assert [str(warning.message) for warning in caught] == [_dropped(lost_bytes)]


@pytest.mark.anyio
async def test_a_tail_starting_with_a_brace_inside_a_string_keeps_the_outputs_after_it() -> None:
    # The surviving tail starts at a `{` inside a string and has an odd number
    # of quotes: read as a head, every later output would be inside a string.
    with pytest.warns(RuntimeWarning) as caught:
        result = await _run(
            [
                ("display", '{ unbalanced brace in text"}'),
                *[("display", f'{{"text/plain":"ok{index}"}}') for index in range(3)],
            ],
            truncated_head=True,
        )

    assert [output.text for output in result.results] == ["ok0", "ok1", "ok2"]
    assert [str(warning.message) for warning in caught] == [_dropped(28)]


@pytest.mark.anyio
async def test_after_a_gap_outputs_behind_a_brace_tail_and_with_braces_at_frame_starts_stay_whole() -> None:
    first = _display(_png(150_000))
    # Every frame of this one but the first starts with `{` inside its text.
    head = '{"text/html":"'
    html = "y" * (FRAME_BYTES - len(head)) + ("{" + "x" * (FRAME_BYTES - 1)) * 2 + "{tail}"
    styled = json.dumps({"text/html": html}, separators=(",", ":"))
    styled_frames = _split("display", styled)
    assert all(data.startswith("{") for _, data in styled_frames[1:])

    with pytest.warns(RuntimeWarning) as caught:
        result = await _run(
            [("display", '{"text/html":"a{"'), *_split("display", first), *styled_frames],
            truncated_head=True,
        )

    assert [output.png for output in result.results] == [json.loads(first)["image/png"], None]
    assert result.results[1].html == html
    assert len(caught) == 1


@pytest.mark.anyio
async def test_an_output_split_across_pages_of_a_log_whose_head_is_gone_stays_whole() -> None:
    lost = _split("display", _display(_png(200_000)))
    kept = _png(300_000)

    with pytest.warns(RuntimeWarning) as caught:
        result = await _run([*lost[1:], *_split("display", _display(kept))], truncated_head=True, page_size=2)

    assert [output.png for output in result.results] == [kept]
    assert len(caught) == 1


@pytest.mark.anyio
async def test_a_payload_cut_short_by_the_end_of_the_log_is_dropped_with_a_warning() -> None:
    frames = _split("display", _display(_png(100_000)))
    kept_bytes = sum(len(data.encode()) for _, data in frames[:-1])

    with pytest.warns(RuntimeWarning) as caught:
        result = await _run([("execute_result", '{"text/plain":"1"}'), *frames[:-1]])

    assert [output.text for output in result.results] == ["1"]
    assert [str(warning.message) for warning in caught] == [_dropped(kept_bytes)]


@pytest.mark.anyio
async def test_a_payload_that_is_not_an_output_object_warns_and_an_empty_frame_is_skipped() -> None:
    with pytest.warns(RuntimeWarning) as caught:
        result = await _run(
            [
                ("display", "not-json"),
                ("display", "null"),
                ("display", ""),
                ("execute_result", "[1]"),
                ("error", "5"),
            ]
        )
    assert result.results == ()
    assert result.error is None
    assert [str(warning.message) for warning in caught] == [
        _dropped(8),
        _dropped(4),
        _dropped(3, "execute_result"),
        _dropped(1, "error"),
    ]


def test_the_joiner_completes_payloads_in_order_per_channel() -> None:
    joiner = RichFrameJoiner()
    assert joiner.push("display", '{"a":"x') == []
    assert joiner.push("error", '{"ename":') == []
    assert joiner.push("display", '\\""}') == [("display", '{"a":"x\\""}', False)]
    assert joiner.push("display", "  ") == [("display", "  ", False)]
    assert joiner.flush() == [("error", '{"ename":', True)]
    assert joiner.flush() == []


def test_a_payload_past_the_size_limit_is_dropped_and_the_channel_resynchronizes() -> None:
    joiner = RichFrameJoiner(max_payload_bytes=10)
    assert joiner.push("display", '{"a":"') == []
    assert joiner.push("display", "xxxxxx") == [("display", '{"a":"xxxxxx', True)]
    # Out of step: a tail starting with `{` is a candidate, not a payload,
    # until a frame completes as JSON.
    assert joiner.push("display", '{"}') == []
    assert joiner.push("display", '{"b":1}') == [("display", '{"}', True), ("display", '{"b":1}', False)]
    assert joiner.push("display", '{"c":"') == []
    assert joiner.flush() == [("display", '{"c":"', True)]


def test_a_payload_that_ends_past_the_size_limit_is_dropped_whichever_frame_crosses_it() -> None:
    joiner = RichFrameJoiner(max_payload_bytes=10)
    # Crossing the limit on its last frame: dropped, and the channel stays in step.
    assert joiner.push("display", '{"a":"') == []
    assert joiner.push("display", 'xxxx"}') == [("display", '{"a":"xxxx"}', True)]
    assert joiner.push("display", '{"b":1}') == [("display", '{"b":1}', False)]
    # The same after a gap, on the frame that puts the channel back in step.
    assert joiner.gap() == []
    assert joiner.push("display", '{"c":"') == []
    assert joiner.push("display", 'xxxx"}') == [("display", '{"c":"xxxx"}', True)]
    assert joiner.push("display", '{"d":1}') == [("display", '{"d":1}', False)]


def test_after_a_gap_a_new_candidate_past_the_limit_drops_the_oldest() -> None:
    joiner = RichFrameJoiner()
    joiner.gap()
    head = '{"k":'
    for _ in range(MAX_RESYNC_CANDIDATES):
        assert joiner.push("display", head) == []
    # One more candidate than the limit: the oldest frame cannot be a payload
    # any more and is dropped.
    assert joiner.push("display", head) == [("display", head, True)]
    assert joiner.push("display", '{"z":1}') == [
        ("display", head * MAX_RESYNC_CANDIDATES, True),
        ("display", '{"z":1}', False),
    ]


def test_a_payload_closed_before_its_frame_ends_puts_the_channel_out_of_step() -> None:
    joiner = RichFrameJoiner()
    assert joiner.push("error", '{"a":1} {"b"') == [("error", '{"a":1} {"b"', True)]
    assert joiner.push("error", "tail") == []
    assert joiner.push("error", '{"c":2}') == [("error", "tail", True), ("error", '{"c":2}', False)]
    assert joiner.push("error", "  ") == [("error", "  ", False)]


def test_a_gap_drops_the_open_payloads_and_every_channel_resynchronizes() -> None:
    joiner = RichFrameJoiner()
    assert joiner.push("display", '{"a":"x') == []
    assert joiner.gap() == [("display", '{"a":"x', True)]
    assert joiner.push("execute_result", "rest of it") == []
    assert joiner.push("execute_result", '{"b":2}') == [
        ("execute_result", "rest of it", True),
        ("execute_result", '{"b":2}', False),
    ]
    assert joiner.push("display", '{"c":3}') == [("display", '{"c":3}', False)]
