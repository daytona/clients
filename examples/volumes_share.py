#!/usr/bin/env python3
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Share a volume across sandboxes, and keep its data after they are deleted.

Each sandbox works on its own copy of a volume, and its writes are saved to
the volume in the background. A running sandbox picks up other sandboxes'
changes only when it calls ``sandbox.volumes.pull()``, and a new sandbox may
not see the latest writes yet either. So every reader checks for the data it
needs and pulls until it is there:

1. Sandboxes A and B mount the volume. A writes a file; B pulls until it sees it.
2. B appends a line; A pulls until it sees it, so B's write is known to be
   saved. Then A and B are deleted.
3. Sandbox C mounts the volume and pulls until it sees both writers' data.

EXAMPLE_SYNC_TIMEOUT_SECONDS sets how long a reader keeps pulling (default 120), and
EXAMPLE_POLL_SECONDS sets the pause between pulls (default 3). Run from the
repository root:

    DAYTONA_API_KEY=dtn_... python examples/volumes_share.py

DAYTONA_V2_API_URL (a regional endpoint or test environment) defaults to https://api.daytona.com. DAYTONA_IMAGE defaults to
python:3.12-slim. Set DAYTONA_KEEP=1 to retain the resources for inspection.
"""

from __future__ import annotations

import itertools
import math
import os
import re
import sys
import time
import uuid

from daytona import Daytona, DaytonaConfig, DaytonaError
from daytona.v2 import ConflictError, ImageBuilder, Sandbox, VolumeMount

IMAGE = os.environ.get("DAYTONA_IMAGE", "python:3.12-slim")
KEEP = bool(os.environ.get("DAYTONA_KEEP"))
RUN = uuid.uuid4().hex[:8]
PULLS = itertools.count(1)
# A sandbox with a volume can take longer to delete when it wrote a lot.
DELETE_TIMEOUT_SECONDS = 600
READ = "if [ -e /data/message.txt ]; then cat /data/message.txt; fi"


# The longest wait a setting may ask for: one day, well inside the timer range.
MAX_WAIT_SECONDS = 86_400
DECIMAL = re.compile(r"(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?")


def seconds(name: str, default: float) -> float:
    """A duration from the environment; exits on a value that is not a number from 0 to MAX_WAIT_SECONDS."""
    raw = os.environ.get(name, "")
    if raw == "":
        return default
    # Plain decimal notation only, as the TypeScript examples accept: no blank,
    # sign, hex, underscores, "inf" or "nan".
    text = raw.strip()
    value = float(text) if DECIMAL.fullmatch(text) else math.nan
    if not math.isfinite(value) or value > MAX_WAIT_SECONDS:
        print(f"{name} must be a non-negative number of seconds, at most {MAX_WAIT_SECONDS}, got {raw!r}", file=sys.stderr)
        sys.exit(2)
    return value


def sh(sandbox: Sandbox, command: str) -> str:
    """Run a shell command and return trimmed stdout; raise if it exits non-zero."""
    result = sandbox.process.run(command)
    output = (result.output or "").strip()
    if result.exit_code != 0:
        raise RuntimeError(f"{command!r} failed (exit={result.exit_code}): {output}")
    return output


def pull_until(sandbox: Sandbox, volume_id: str, markers: list[str], *, timeout: float, poll: float) -> str:
    """Read /data/message.txt, pulling the volume until it shows every marker
    or ``timeout`` seconds pass, pausing ``poll`` seconds between pulls; return
    what the sandbox last read."""
    deadline = time.monotonic() + timeout
    request_id = f"pull-{RUN}-{next(PULLS)}"
    while True:
        contents = sh(sandbox, READ)
        if all(marker in contents for marker in markers) or time.monotonic() >= deadline:
            return contents
        # A pull waits at most this long (the sandbox holds it while the pull is pending).
        hold = min(30.0, max(deadline - time.monotonic(), 0.0))
        result = sandbox.volumes.pull(volume_id, request_id=request_id, timeout=hold)
        print(f"   pull into {sandbox.name or sandbox.id}: {result.raw_status}")
        # Keep the request_id while a pull is pending; a new one asks for the latest data.
        if result.status != "pending":
            request_id = f"pull-{RUN}-{next(PULLS)}"
        if result.status != "pulled":
            time.sleep(min(poll, max(deadline - time.monotonic(), 0.0)))


def main() -> int:
    sync_timeout = seconds("EXAMPLE_SYNC_TIMEOUT_SECONDS", 120)
    poll = seconds("EXAMPLE_POLL_SECONDS", 3)
    daytona = Daytona(DaytonaConfig(api_key=os.environ.get("DAYTONA_API_KEY"))).v2
    volume = daytona.volumes.create(name=f"shared-vol-{RUN}")
    print(f"volume id={volume.id} name={volume.name} status={volume.status}")
    boxes: list[Sandbox] = []
    ok = True

    def new_box(name: str) -> Sandbox:
        box = daytona.create_from_build(ImageBuilder.from_registry(IMAGE), name=f"{name}-{RUN}", volumes=[VolumeMount(volume_id=volume.id, mount_path="/data")], build_timeout=240, wait_seconds=240)
        boxes.append(box)
        # A create returns its handle however its wait ended: check before using it.
        if box.state != "started":
            raw = f" (raw state {box.raw_state!r})" if box.state == "unknown" else ""
            raise RuntimeError(f"sandbox {box.id} is {box.state}{raw}, not started")
        return box

    try:
        print("1. sandbox A writes /data/message.txt; running sandbox B pulls until it sees it")
        a = new_box("vol-a")
        b = new_box("vol-b")
        marker = f"hello-from-A-{RUN}"
        sh(a, f"echo {marker} > /data/message.txt")
        got = pull_until(b, volume.id, [marker], timeout=sync_timeout, poll=poll)
        if got == marker:
            print("PASS: B sees A's file")
        else:
            print(f"FAIL: B did not see A's data: {got!r}")
            ok = False

        print("2. B appends a line; A pulls until it sees it, then A and B are deleted")
        marker_b = f"hello-from-B-{RUN}"
        sh(b, f"echo {marker_b} >> /data/message.txt")
        # Another sandbox seeing B's line is what shows it was saved to the
        # volume; delete B only after that.
        got = pull_until(a, volume.id, [marker, marker_b], timeout=sync_timeout, poll=poll)
        if marker_b in got:
            print("PASS: A sees B's line")
        else:
            print(f"FAIL: A did not see B's data: {got!r}")
            ok = False
        for box in (a, b):
            box.delete(timeout=DELETE_TIMEOUT_SECONDS)
            boxes.remove(box)

        print("3. sandbox C mounts the volume and pulls until it sees both writers' data")
        c = new_box("vol-c")
        contents = pull_until(c, volume.id, [marker, marker_b], timeout=sync_timeout, poll=poll)
        if marker in contents and marker_b in contents:
            print("PASS: C sees changes from both A and B after they were deleted")
        else:
            print(f"FAIL: C is missing a writer's data: {contents!r}")
            ok = False
    finally:
        if not KEEP:
            for box in boxes:
                try:
                    box.delete(timeout=DELETE_TIMEOUT_SECONDS)
                except DaytonaError as error:
                    print(f"delete sandbox failed: {error}")
            # A volume stays attached for a few seconds after its last sandbox
            # is destroyed, and refuses deletion until then.
            for retry in range(12):
                try:
                    daytona.volumes.delete(volume.id, id_only=True)
                    break
                except ConflictError as error:
                    if retry == 11:
                        raise
                    print(f"volume still attached, retrying: {error}")
                    time.sleep(5)
    print("SUCCESS" if ok else "FAILURE")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
