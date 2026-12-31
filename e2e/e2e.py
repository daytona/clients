#!/usr/bin/env python3
# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Live e2e for the Daytona Python SDK (daytona) against the Daytona API.

Drives SDK image pull/build, sandbox create, a toolbox process round-trip,
get/list/delete, and error contracts, through the root client (`Daytona().v2`).

Self-contained: every sandbox and image is uniquely named and torn down on exit.
Teardown deletes only what this run created: the sandboxes and images it
tracked, and sandboxes that carry the run's label.

Env:
    DAYTONA_V2_API_URL API root (default https://api.daytona.com; the SDK
                    reads it, and never reads DAYTONA_API_URL)
    DAYTONA_API_KEY bearer api key (required)
    SMOKE_IMAGE      registry image for image pull/build (default python:3.12-slim)
    DAYTONA_SKIP_TOOLBOX if set, skip the toolbox process round-trip
    DAYTONA_SKIP_DOCKERFILE if set, skip the Dockerfile build + boot (reported as
                    SKIP, never PASS; for deployments without image builds)
    SMOKE_WINDOWS_IMAGE Windows image name for the Windows lane (reported as SKIP
                    when unset, or when the account cannot create Windows
                    sandboxes)
    DAYTONA_KEEP if set, don't tear down created resources
"""

from __future__ import annotations

import os
import sys
import time
import traceback
import uuid
from typing import Callable

from daytona import Daytona as RootDaytona
from daytona import DaytonaConfig, DaytonaV2Client
from daytona.v2 import (
    DaytonaError,
    FeatureNotEnabledError,
    ImageBuilder,
    NotFoundError,
    RequestTimeoutError,
    Sandbox,
    UnsupportedOperationError,
)

IMAGE = os.environ.get("SMOKE_IMAGE", "python:3.12-slim")
WINDOWS_IMAGE = os.environ.get("SMOKE_WINDOWS_IMAGE")
RUN = uuid.uuid4().hex[:8]
SNAP = f"daytona-py-{RUN}"
DFSNAP = f"daytona-py-df-{RUN}"
# Labels every sandbox of this run carries, so teardown can find one whose
# create raised after the server accepted it.
RUN_LABELS = {"purpose": "pysdk-e2e", "e2e-run": RUN}
# How long teardown polls search for such a sandbox after an aborted run.
UNTRACKED_SEARCH_S = 10
# Dockerfile that layers a marker file on top of the base image so a sandbox
# booted from the built snapshot can prove the RUN layer took effect.
DOCKERFILE = f"FROM {IMAGE}\nRUN echo daytona-built-{RUN} > /etc/daytona-marker\n"
SKIP_TOOLBOX = bool(os.environ.get("DAYTONA_SKIP_TOOLBOX"))
SKIP_DOCKERFILE = bool(os.environ.get("DAYTONA_SKIP_DOCKERFILE"))
KEEP = bool(os.environ.get("DAYTONA_KEEP"))

PASS = 0
FAIL = 0
SKIPPED = 0
_images: list = []
_boxes: list = []

C_BOLD, C_GREEN, C_RED, C_RESET = "\033[1m", "\033[32m", "\033[31m", "\033[0m"


def log(m: str) -> None:
    print(f"\n{C_BOLD}== {m}{C_RESET}")


def check(label: str, cond: bool, detail: str = "") -> bool:
    global PASS, FAIL
    if cond:
        PASS += 1
        print(f"  {C_GREEN}PASS{C_RESET} {label}" + (f"  ({detail})" if detail else ""))
    else:
        FAIL += 1
        print(f"  {C_RED}FAIL{C_RESET} {label}" + (f"  ({detail})" if detail else ""))
    return cond


def list_includes(daytona: DaytonaV2Client, box: Sandbox, timeout_s: float = 30) -> bool:
    deadline = time.time() + timeout_s
    while True:
        items = daytona.list().items
        if any(s.id == box.id or (box.name is not None and s.name == box.name) for s in items):
            return True
        if time.time() >= deadline:
            return False
        time.sleep(1)


def wait_ready(daytona: DaytonaV2Client, image_id: str, timeout_s: float = 900) -> str:
    """One `images.get(wait="ready")` with the whole budget: it repeats the
    server's long poll and returns the image once it settles (`ready`,
    `failed` or `error`), or raises `RequestTimeoutError` when the budget runs
    out, reported here as a failed check."""
    try:
        return daytona.images.get(image_id, wait="ready", timeout=timeout_s).status
    except RequestTimeoutError:
        return f"not settled within {timeout_s:g} s"


def skip(label: str, reason: str) -> None:
    global SKIPPED
    SKIPPED += 1
    print(f"  SKIP {label}  ({reason})")


def probe_search(label: str, run: Callable[[], bool]) -> None:
    """Check a search route; skip it when the API key lacks the permission."""
    try:
        check(label, run())
    except DaytonaError as error:
        if error.status_code == 403 and (error.code == "FORBIDDEN" or "permission" in str(error)):
            skip(label, f"not available to this API key: {error}")
        else:
            raise


def expect_error(label: str, fn, exc_type, status=None) -> None:
    try:
        fn()
        check(label, False, "expected error, got success")
    except exc_type as e:
        got = getattr(e, "status_code", None)
        check(label, status is None or got == status, f"status={got}")
    except Exception as e:
        check(label, False, f"wrong error type {type(e).__name__}: {str(e)[:80]}")


def windows_lane(daytona: DaytonaV2Client) -> None:
    """Create, use and delete a Windows sandbox, where the account can."""
    log("sandboxes: Windows create -> use -> delete")
    if not WINDOWS_IMAGE:
        skip("windows sandbox", "SMOKE_WINDOWS_IMAGE is not set")
        return
    t0 = time.time()
    try:
        box = daytona.create_windows(
            WINDOWS_IMAGE, name=f"daytona-py-win-{RUN}", labels=RUN_LABELS, wait_seconds=900
        )
    except FeatureNotEnabledError as error:
        skip("windows sandbox", f"not enabled for this organization: {error}")
        return
    _boxes.append(box)
    check("windows sandbox started", box.state == "started", f"{time.time() - t0:.1f}s id={box.id}")
    check("windows sandbox class", daytona.get(box.id).sandbox_class == "windows")
    if not SKIP_TOOLBOX and box.state == "started":
        r = box.process.run("echo daytona-windows")
        check("windows process.run", r.exit_code == 0 and "daytona-windows" in r.output, r.output.strip())


def main() -> int:
    # The v2 client reads DAYTONA_V2_API_URL itself (default: https://api.daytona.com).
    daytona = RootDaytona(
        DaytonaConfig(
            api_key=os.environ.get("DAYTONA_API_KEY"),
        )
    ).v2

    aborted = True
    try:
        log("images: pull")
        t0 = time.time()
        image = daytona.images.pull(IMAGE, name=SNAP)
        _images.append(image)
        check(
            "image pull accepted",
            bool(image.id),
            f"{time.time() - t0:.1f}s status={image.status}",
        )
        check("image name echoed", image.name == SNAP)

        df_image = None
        if SKIP_DOCKERFILE:
            skip("dockerfile image build + boot", "DAYTONA_SKIP_DOCKERFILE")
        else:
            log("images: build from Dockerfile")
            t0 = time.time()
            df_image = daytona.images.build(
                ImageBuilder.from_dockerfile(DOCKERFILE), name=DFSNAP
            )
            _images.append(df_image)
            check(
                "dockerfile image accepted",
                bool(df_image.id),
                f"{time.time() - t0:.1f}s status={df_image.status}",
            )
            check("dockerfile image name echoed", df_image.name == DFSNAP)

        log("images: list + wait ready")
        check("list returns images", isinstance(daytona.images.list().items, tuple))
        for built in [image] + ([df_image] if df_image else []):
            status = wait_ready(daytona, built.id)
            check(f"image {built.name} ready", status == "ready", status)

        log("sandboxes: create from image -> started")
        t0 = time.time()
        box = daytona.create(SNAP, name=f"daytona-py-box-{RUN}", labels=RUN_LABELS)
        _boxes.append(box)
        check(
            "sandbox started",
            box.state == "started",
            f"{time.time() - t0:.1f}s id={box.id}",
        )
        check("sandbox has id", bool(box.id))

        log("sandboxes: get + list")
        check("get(id)", daytona.get(box.id).id == box.id)
        # list() reads search where the deployment serves it: eventually
        # consistent, so poll briefly. Match the name too, as a search item can
        # carry the id in another (region-tagged) form.
        check("list includes ours", list_includes(daytona, box))
        probe_search("secret search", lambda: daytona.secrets.search(limit=1).total >= 0)
        probe_search("volume search", lambda: daytona.volumes.search(limit=1).total >= 0)

        if not SKIP_TOOLBOX and box.state == "started":
            log("toolbox: exec round-trip")
            r = box.process.run("echo daytona-$((6*7))")
            check(
                "process.run",
                r.exit_code == 0 and "daytona-42" in r.output,
                (r.output or "").strip(),
            )

            # Given two blocked roots sharing a tag and one independent root.
            tag = f"sdk-py-{RUN}"
            other_tag = f"sdk-py-other-{RUN}"
            first = box.process.start("read line", stdin="open", tag=tag)
            second = box.process.start("read line", stdin="open", tag=tag)
            unrelated = box.process.start("read line", stdin="open", tag=other_tag)
            tagged = box.process.list(tag=tag).items
            check(
                "process.list filters shared tag",
                {entry.id for entry in tagged} == {first.id, second.id}
                and all(entry.tag == tag for entry in tagged),
            )
            check(
                "process.list filters unrelated tag",
                {entry.id for entry in box.process.list(tag=other_tag).items}
                == {unrelated.id},
            )

            # A tagged command that leaves a detached child behind and exits.
            box.process.run(
                f"setsid sh -c 'echo $$ > /tmp/dtn-tag-{RUN}; exec sleep 300' >/dev/null 2>&1 & sleep 0.5",
                tag=tag,
            )
            detached = box.process.run(f"cat /tmp/dtn-tag-{RUN}").output.strip()
            check("detached child started", detached.isdigit(), repr(detached))

            # When the shared tag is killed, both roots exit but the other can finish.
            # A sandbox without process containment refuses the tag-wide kill.
            try:
                killed: list[str] | None = box.process.kill_all(tag=tag, timeout=10)
            except UnsupportedOperationError:
                killed = None
                skip("process.kill_all tag-kill checks", "no process containment on this sandbox")
                for root in (first, second, unrelated):
                    root.kill()
                # Without containment kill() does not reach the detached child either.
                if detached:
                    box.process.run(f"kill -9 {detached} 2>/dev/null; true")
            if killed is not None:
                check("process.kill_all returns root ids", {first.id, second.id} <= set(killed))
                alive = box.process.run(f"kill -0 {detached} 2>/dev/null && echo alive || echo gone")
                check("detached descendant killed", alive.output.strip() == "gone", detached)
                for root in (first, second):
                    stopped = root.wait(timeout=5)
                    check(
                        "tagged root killed",
                        stopped.reason == "signaled" and stopped.signal == "KILL",
                        root.id,
                    )
                unrelated.write_stdin("finish\n")  # read returns; the root exits 0
                survivor = unrelated.wait(timeout=5)
                check(
                    "unrelated root completes normally",
                    survivor.reason == "exited" and survivor.exit_code == 0,
                )

                # A fresh command with the killed tag is new work, not fenced out.
                reused = box.process.run("echo tag-reused", tag=tag, timeout=5)
                check("process tag reusable", reused.exit_code == 0 and "tag-reused" in reused.output)

        if df_image is not None:
            log("sandboxes: boot the Dockerfile-built image -> RUN layer applied")
            t0 = time.time()
            df_box = daytona.create(DFSNAP, name=f"daytona-py-df-box-{RUN}", labels=RUN_LABELS)
            _boxes.append(df_box)
            check(
                "dockerfile sandbox started",
                df_box.state == "started",
                f"{time.time() - t0:.1f}s id={df_box.id}",
            )
            if not SKIP_TOOLBOX and df_box.state == "started":
                rm = df_box.process.run("cat /etc/daytona-marker")
                check(
                    "dockerfile RUN layer present",
                    rm.exit_code == 0 and f"daytona-built-{RUN}" in (rm.output or ""),
                    (rm.output or "").strip(),
                )

        windows_lane(daytona)

        log("bad input: unknown image -> 404")
        expect_error(
            "create(unknown image) 404",
            lambda: daytona.create(f"no-such-{RUN}"),
            DaytonaError,
            404,
        )
        aborted = False
    except Exception:
        check("unexpected exception", False)
        traceback.print_exc()
    finally:
        teardown(daytona, aborted)

    log("results")
    print(
        f"  {C_GREEN}{PASS} passed{C_RESET}, {C_RED}{FAIL} failed{C_RESET}, {SKIPPED} skipped"
    )
    return 0 if FAIL == 0 else 1


def teardown(daytona: DaytonaV2Client, aborted: bool) -> None:
    global FAIL
    if KEEP:
        log("teardown: skipped (DAYTONA_KEEP)")
        return
    log("teardown")
    undeleted = 0
    for b in _boxes:
        try:
            daytona.delete(b)
        except Exception as e:
            FAIL += 1
            undeleted += 1
            print(f"    sandbox {b.id} delete failed: {e}")
    for b in untracked_boxes(daytona, aborted):
        try:
            daytona.delete(b)
        except NotFoundError:
            pass  # a create that raised may also have failed on the server
        except Exception as e:
            FAIL += 1
            undeleted += 1
            print(f"    untracked sandbox {b.id} of this run delete failed: {e}")
    # Image references can still be releasing after sandbox deletion has
    # completed; retry conflicts for a bounded time.
    for image in _images:
        for attempt in range(60):
            try:
                daytona.images.delete(image.id)
                break
            except DaytonaError as e:
                if getattr(e, "status_code", None) != 409 or attempt == 59:
                    FAIL += 1
                    held = " (a sandbox of this run did not finish deleting, see above)" if undeleted else ""
                    print(f"    image {image.name} delete failed{held}: {e}")
                    break
                time.sleep(2)


def untracked_boxes(daytona: DaytonaV2Client, aborted: bool) -> list[Sandbox]:
    """Best effort: sandboxes of this run that `_boxes` misses, i.e. a create
    that raised after the server accepted it. Found by the run's label, so
    never another run's. Search trails writes by a few seconds, so after an
    aborted run it polls briefly; a failed search is reported and skipped."""
    # Match names too: a search item can carry the id in another (region-tagged) form.
    tracked = {b.id for b in _boxes} | {b.name for b in _boxes if b.name is not None}
    deadline = time.time() + (UNTRACKED_SEARCH_S if aborted else 0)
    while True:
        try:
            found = daytona.search(labels=RUN_LABELS, limit=50).items
        except Exception as e:
            print(f"    search for this run's sandboxes failed, skipped: {e}")
            return []
        untracked = [
            s
            for s in found
            if s.id not in tracked and s.name not in tracked and s.state not in ("destroying", "destroyed")
        ]
        if untracked or time.time() >= deadline:
            return untracked
        time.sleep(1)


if __name__ == "__main__":
    if not os.environ.get("DAYTONA_API_KEY"):
        print(
            "DAYTONA_API_KEY is required (create a project API key in the Daytona dashboard)",
            file=sys.stderr,
        )
        sys.exit(2)
    sys.exit(main())
