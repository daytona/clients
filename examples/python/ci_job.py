#!/usr/bin/env python3
"""ci_job — a sandbox that deletes itself when its job's process exits.

Starts a job in a sandbox, arms a ``delete`` process exit action on the job's
process, and lets the job finish: the sandbox is deleted with no idle timeout
and no credential inside it. The orchestrator (this script) could exit right
after arming; it waits only to show the sandbox going away.

Opt-in (``run-examples.sh`` runs it with ``DAYTONA_RUN_PROCESS_EXIT=1``): the
sandbox's region must offer process exit actions.

Run (from examples):
    DAYTONA_API_KEY=dtn_... \\
      python python/ci_job.py
"""

from __future__ import annotations

import sys

from _common import RUN, client, failed, info, passed, require_started, sandbox_image, section

from daytona.v2 import NotFoundError

JOB = "echo 'running the tests'; sleep 15; echo 'tests passed'"
DELETE_WAIT_SECONDS = 180


def main() -> int:
    daytona = client()

    section("create")
    sandbox = daytona.create(sandbox_image(daytona), name=f"ci-job-{RUN}", wait_seconds=200)
    info(f"created id={sandbox.id} state={sandbox.state}")

    armed = False
    try:
        if not require_started(sandbox):
            return 1

        section("start the job and arm delete on its exit")
        job = sandbox.process.start(JOB)
        pid = job.get().pid
        if pid is None:
            failed("the job's process reported no pid")
            return 1
        action = sandbox.create_process_exit_action(pid=pid, action="delete")
        armed = True
        info(f"action {action.id} is {action.status}: delete when pid {pid} exits")

        section("the job ends; the sandbox is deleted")
        try:
            sandbox.wait(until="destroyed", timeout=DELETE_WAIT_SECONDS)
        except NotFoundError:
            pass  # Already purged: deleted.
        passed(f"sandbox {sandbox.id} was deleted when its job exited")
        return 0
    finally:
        if sandbox.state != "destroyed":
            # The action did not fire (or was never armed): clean up by hand.
            if armed:
                info("the sandbox was not deleted by its action; deleting it")
            try:
                daytona.delete(sandbox)
            except NotFoundError:
                pass


if __name__ == "__main__":
    sys.exit(main())
