# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Offline tests for the Python examples.

Each example's ``main()`` runs against a fake v2 client built with
``create_autospec`` from the SDK's real synchronous classes, so a call the SDK
does not accept (an unknown keyword, a missing method) fails here the way it
would against a live deployment. Commands run in a fake sandbox answer from a
small responder; a test overrides individual commands to drive the failure
paths. Run from ``examples``::

    ../sdk-python/.venv/bin/python -m pytest -q python/test_examples.py
"""

from __future__ import annotations

import importlib
import inspect
import itertools
import re
import sys
import time
from collections.abc import Callable, Iterator, Mapping, Sequence
from datetime import datetime, timezone
from pathlib import Path
from types import ModuleType, SimpleNamespace
from typing import Literal, NamedTuple, Optional
from unittest.mock import MagicMock, create_autospec

import pytest

EXAMPLES = Path(__file__).resolve().parent.parent
sys.path[:0] = [str(EXAMPLES / "python"), str(EXAMPLES)]

from _common import IMAGE, IMAGE_NAME, IMAGE_WAIT_SECONDS, RUN, image_name

from daytona.v2 import (
    AddonUnavailableError,
    BadRequestError,
    ComputerUseLifecycleResponse,
    ComputerUseNotStartedStatus,
    ComputerUsePoint,
    ComputerUseReadyStatus,
    ComputerUseRecording,
    ComputerUseScreenshotResponse,
    ConflictError,
    FileSearchResult,
    GitCommitResponse,
    GitStatus,
    ImageBuilder,
    ImageBuildFailedError,
    InterpreterError,
    InterpreterLogs,
    InterpreterProcess,
    InterpreterResult,
    ListResult,
    LogFrame,
    NameConflictError,
    NotFoundError,
    ProcessResult,
    ProcessExitAction,
    PullVolumeResult,
    PullVolumeStatus,
    ReplaceResult,
    RequestTimeoutError,
    VolumeMount,
)
from daytona.v2._sync.computer_use import ComputerUseService
from daytona.v2._sync.computer_use_services import (
    KeyboardService,
    MouseService,
    RecordingService,
    ScreenService,
)
from daytona.v2._sync.daytona import Daytona as SyncDaytona
from daytona.v2._sync.filesystem import FileSystemService
from daytona.v2._sync.git import GitService
from daytona.v2._sync.interpreter import InterpreterService
from daytona.v2._sync.process import ProcessHandle, ProcessService
from daytona.v2._sync.sandbox import Sandbox
from daytona.v2._sync.sandbox_volumes import SandboxVolumesService
from daytona.v2._sync.services import ImagesService, SecretsService, VolumesService

# (pattern, exit_code, output): the first pattern that matches a command wins.
Override = tuple[str, int, str]

_CREATE_FROM_BUILD_PARAMS = inspect.signature(SyncDaytona.create_from_build).parameters


class Mount(NamedTuple):
    """A volume mount as the fake sandbox resolves paths through it."""

    volume_id: str
    mount_path: str
    subpath: Optional[str]
    read_only: bool


class VolumeView(dict[str, bytes]):
    """A sandbox's copy of a volume, taken when the sandbox is created. Its
    own writes are saved to the volume at once; other sandboxes' writes reach
    it only through ``pull()``."""

    def __init__(self, saved: dict[str, bytes]) -> None:
        super().__init__(saved)
        self.saved = saved

    def __setitem__(self, key: str, value: bytes) -> None:
        super().__setitem__(key, value)
        self.saved[key] = value

    def pull(self) -> bool:
        """Take the volume's saved files; return whether that changed the copy."""
        changed = dict(self) != self.saved
        self.clear()
        self.update(self.saved)
        return changed


class SandboxDisk(dict[str, bytes]):
    """A sandbox's own disk, plus its copy of each volume it mounts."""

    def __init__(self) -> None:
        super().__init__()
        self.views: dict[str, VolumeView] = {}


def _absolute(path: str) -> str:
    """The SDK refuses a relative sandbox path; the fake does too."""
    if not path.startswith("/"):
        raise BadRequestError(f"path must be an absolute path (starting with '/'): {path}")
    return path


class FakeWorld:
    """A fake Daytona project: sandboxes, secrets and volumes."""

    def __init__(self, overrides: tuple[Override, ...] = ()) -> None:
        self.overrides = overrides
        self.secrets: dict[str, str] = {}
        self.deleted_secrets: list[str] = []
        self.sandboxes: list[MagicMock] = []
        self.deleted_sandboxes: list[str] = []
        self.deleted_volumes: list[str] = []
        self.created_volumes: list[str] = []
        # The state every create hands back (a create whose wait ended before
        # the sandbox started returns it in "creating").
        self.sandbox_state = "started"
        self.images: list[SimpleNamespace] = []
        self.image_ids = itertools.count()
        self.pull_conflict = False
        self.pull_fails: Optional[str] = None
        self.pulled_images: list[tuple[str, Optional[str]]] = []
        self.deleted_images: list[str] = []
        self.image_waits: list[tuple[object, object]] = []
        # Statuses the waits on an image built with images.build() return.
        self.build_waits: tuple[str, ...] = ("ready",)
        # images.build() registers the image, then raises as if its reply was lost.
        self.build_reply_lost = False
        # images.delete() answers 409 this many times before it succeeds.
        self.image_delete_conflicts = 0
        self.built_dockerfiles: list[str] = []
        # Each sandbox's mounts, and each volume's files.
        self.mounts: list[tuple[Mount, ...]] = []
        self.volume_files: dict[str, dict[str, bytes]] = {}
        self.volumes: dict[str, SimpleNamespace] = {}
        # sandbox.volumes.pull() calls (sandbox id, volume id, request id). The
        # first calls answer the statuses in ``pull_script`` in order, without
        # pulling; the ``pull_lag`` after those answer "unchanged" without
        # pulling, as while a write is still being saved.
        self.volume_pulls: list[tuple[str, str, str]] = []
        self.pull_script: tuple[PullVolumeStatus, ...] = ()
        self.pull_lag = 0
        self.fail_builds_containing: Optional[str] = None
        self.empty_build_logs = False
        self.build_logs_fail_after_output = False
        self.interpreter_exit_code = 0
        self.interpreter_error: Optional[InterpreterError] = None
        # The status recording.stop() reports; computer_use.start() raises
        # AddonUnavailableError when desktop automation is unavailable.
        self.recording_status = "completed"
        self.computer_use_unavailable = False
        # The desktop never becomes ready; a desktop action raises; stop() raises.
        self.desktop_never_ready = False
        self.desktop_action_fails = False
        self.recording_stop_fails = False
        self.recordings_stopped: list[str] = []
        self.recording_downloads: list[str] = []
        # Process exit actions armed (sandbox id, pid, action); the sandboxes an
        # armed delete deleted; an armed action that never fires.
        self.exit_actions: list[tuple[str, int, str]] = []
        self.action_deleted_sandboxes: list[str] = []
        self.exit_action_never_fires = False
        self.started_jobs: list[tuple[str, str]] = []
        self.client = self._client()

    # -- client -----------------------------------------------------------
    def _client(self) -> MagicMock:
        client: MagicMock = create_autospec(SyncDaytona, instance=True)
        client.create.side_effect = self._create
        client.create_from_build.side_effect = self._create_from_build
        client.delete.side_effect = lambda sandbox, **_: self._delete(sandbox)
        client.get.side_effect = lambda sandbox_id, **_: next(
            s for s in self.sandboxes if s.id == sandbox_id
        )
        client.iter.side_effect = lambda **_: iter(list(self.sandboxes))

        secret = create_autospec(SecretsService, instance=True)
        secret.set.side_effect = self._secret_set
        secret.delete.side_effect = self._secret_delete
        secret.list.side_effect = lambda **_: ListResult(
            items=[SimpleNamespace(name=n) for n in self.secrets]
        )
        secret.iter.side_effect = lambda **_: iter(
            [SimpleNamespace(name=n) for n in self.secrets]
        )
        client.secrets = secret

        volume = create_autospec(VolumesService, instance=True)
        volume.create.side_effect = self._volume_create
        volume.get.side_effect = self._volume_get
        volume.delete.side_effect = self._volume_delete
        client.volumes = volume

        images = create_autospec(ImagesService, instance=True)
        images.follow_build_logs.side_effect = self._follow_build_logs
        images.iter.side_effect = lambda *, name=None, **_: iter(
            [i for i in list(self.images) if name is None or i.name == name]
        )
        images.get.side_effect = self._image_ready
        images.pull.side_effect = self._image_pull
        images.build.side_effect = self._image_build
        images.delete.side_effect = self._image_delete
        client.images = images
        return client

    def add_image(
        self,
        name: str,
        status: str,
        waits: tuple[str, ...] = ("ready",),
        error: Optional[str] = None,
    ) -> SimpleNamespace:
        image = SimpleNamespace(
            id=f"img-{next(self.image_ids)}",
            name=name,
            status=status,
            waits=list(waits),
            error=error,
        )
        self.images.append(image)
        return image

    def _image_ready(self, image_id: str, *, wait: object = None, timeout: object = None, **_: object) -> SimpleNamespace:
        # Without wait="ready", the image as it is now. With it, as the SDK's
        # budgeted wait: it follows the image until it settles, or raises
        # RequestTimeoutError when it never does.
        self.image_waits.append((wait, timeout))
        # As the API: an image is read by its id or its name.
        image = next((i for i in self.images if image_id in (i.id, i.name)), None)
        if image is None:
            raise NotFoundError(f"image {image_id} not found", status_code=404, code="NOT_FOUND", source="API")
        if wait != "ready":
            return image
        while image.status not in ("ready", "failed", "error") and image.waits:
            image.status = image.waits.pop(0)
        if image.status not in ("ready", "failed", "error"):
            raise RequestTimeoutError("image did not settle", status_code=408, code="REQUEST_TIMEOUT", source="SDK")
        return image

    # -- volumes: what the project has, as the SDK sees it ----------------------
    def _volume_create(self, *, name: str, size_gib: Optional[int] = None) -> SimpleNamespace:
        volume = SimpleNamespace(id=f"vol-{name}", name=name, status="ready")
        self.volumes[volume.id] = volume
        self.created_volumes.append(volume.id)
        return volume

    def _volume_find(self, name_or_id: str, *, id_only: bool = False) -> Optional[SimpleNamespace]:
        found = self.volumes.get(name_or_id)
        if found is None and not id_only:
            found = next((v for v in self.volumes.values() if v.name == name_or_id), None)
        return found

    def _volume_get(
        self, name_or_id: str, *, create: bool = False, id_only: bool = False, **_: object
    ) -> SimpleNamespace:
        # As the SDK: an absent volume is NotFoundError unless create=True.
        found = self._volume_find(name_or_id, id_only=id_only)
        if found is not None:
            return found
        if create and not id_only:
            return self._volume_create(name=name_or_id)
        raise NotFoundError(f"volume {name_or_id} not found", status_code=404, code="NOT_FOUND", source="API")

    def _volume_delete(self, name_or_id: str, *, id_only: bool = False, **_: object) -> None:
        # Deleting a volume deletes its files too.
        found = self._volume_find(name_or_id, id_only=id_only)
        if found is None:
            raise NotFoundError(f"volume {name_or_id} not found", status_code=404, code="NOT_FOUND", source="API")
        # As the API: a volume a sandbox still mounts is a conflict.
        live = (mounts for box, mounts in zip(self.sandboxes, self.mounts) if box.id not in self.deleted_sandboxes)
        if any(mount.volume_id == found.id for mounts in live for mount in mounts):
            raise ConflictError(f"volume {found.id} is in use", status_code=409, code="CONFLICT", source="API")
        del self.volumes[found.id]
        self.volume_files.pop(found.id, None)
        self.deleted_volumes.append(found.id)

    def _image_pull(self, image: str, *, name: Optional[str] = None, **_: object) -> SimpleNamespace:
        self.pulled_images.append((image, name))
        if self.pull_conflict and len(self.pulled_images) == 1:
            self.add_image(name or image, "ready")  # Another run registered it first.
            raise NameConflictError(
                "image name already exists", status_code=409, code="NAME_CONFLICT"
            )
        if self.pull_fails:
            return self.add_image(
                name or image, "pending", ("failed",), self.pull_fails
            )
        return self.add_image(name or image, "ready")

    def _image_build(self, builder: ImageBuilder, /, *, name: Optional[str] = None, **_: object) -> SimpleNamespace:
        # As the SDK: the build is submitted and the image returned before it is ready.
        self.built_dockerfiles.append(builder.to_dockerfile())
        image = self.add_image(name or "anonymous", "pending", self.build_waits)
        if self.build_reply_lost:
            raise ConnectionError("connection reset reading the built image")
        return image

    def _image_delete(self, image_id: str) -> None:
        if self.image_delete_conflicts > 0:
            self.image_delete_conflicts -= 1
            raise ConflictError(f"image {image_id} is in use", status_code=409, code="CONFLICT", source="API")
        self.deleted_images.append(image_id)
        self.images = [i for i in self.images if i.id != image_id]

    def _create(self, image: Optional[str] = None, /, **kwargs: object) -> MagicMock:
        if image is not None and not isinstance(image, str):
            raise TypeError("create() accepts an image name or img_… id string")
        # The API creates only from a project image, never a registry reference.
        if not any(
            image in (i.name, i.id) and i.status == "ready" for i in self.images
        ):
            raise LookupError(f"image not found: {image}")
        return self._sandbox(
            str(kwargs.get("name")), self._sandbox_env(kwargs), dockerfile="", mounts=self._mounts(kwargs)
        )

    def _mounts(self, kwargs: Mapping[str, object]) -> tuple[Mount, ...]:
        """The mounts a create asks for (mount path without a trailing slash);
        the API rejects a mount of a volume the project lacks."""
        requested = kwargs.get("volumes") or ()
        # Any sequence of mounts, as the SDK's Sequence[VolumeMount] takes.
        assert isinstance(requested, Sequence) and not isinstance(requested, str)
        mounts: list[Mount] = []
        for mount in requested:
            assert isinstance(mount, VolumeMount)
            if mount.volume_id not in self.volumes:
                raise LookupError(f"volume {mount.volume_id} not found")
            mounts.append(
                Mount(mount.volume_id, mount.mount_path.rstrip("/"), mount.subpath, mount.read_only is True)
            )
        return tuple(mounts)

    def file_store(
        self, path: str, mounts: tuple[Mount, ...], disk: SandboxDisk
    ) -> tuple[dict[str, bytes], str, bool]:
        """Where a path lives: under a mount, in the sandbox's copy of that
        volume below its subpath (and read-only when the mount is); else on the
        sandbox's own disk."""
        mount = next((m for m in mounts if path == m.mount_path or path.startswith(m.mount_path + "/")), None)
        if mount is None:
            return disk, path, False
        below = "" if mount.subpath is None else "/" + mount.subpath.strip("/")
        return disk.views[mount.volume_id], below + path[len(mount.mount_path) :], mount.read_only

    def _sandbox_env(self, kwargs: Mapping[str, object]) -> dict[str, str]:
        env = kwargs.get("env") or {}
        assert isinstance(env, Mapping)
        secrets = kwargs.get("secrets") or []
        assert isinstance(secrets, list)
        attached: dict[str, str] = {}
        for item in secrets:
            # A name, or an attachment whose empty or missing env means no alias.
            name = item if isinstance(item, str) else item["name"]
            alias = name if isinstance(item, str) else item.get("env") or name
            # The API rejects a create that attaches a secret the project lacks.
            if name not in self.secrets:
                raise LookupError(f"secret {name} not found")
            attached[alias] = "DAYTONA_SECRET_PLACEHOLDER"
        return {**env, **attached}

    def _create_from_build(self, builder: ImageBuilder, /, **kwargs: object) -> MagicMock:
        # Hold the keywords to create_from_build()'s own signature, as Python does.
        for key in kwargs:
            if key not in _CREATE_FROM_BUILD_PARAMS or key == "builder":
                raise TypeError(f"create_from_build() got an unexpected keyword argument {key!r}")
        dockerfile = builder.to_dockerfile()
        if self.fail_builds_containing and self.fail_builds_containing in dockerfile:
            raise ImageBuildFailedError(
                "image build failed",
                status_code=409,
                code="IMAGE_BUILD_FAILED",
                image_id="img_failed",
            )
        # Like create(): the env reaches the sandbox, attached secrets as placeholders.
        return self._sandbox(
            str(kwargs.get("name")), self._sandbox_env(kwargs), dockerfile=dockerfile, mounts=self._mounts(kwargs)
        )

    def _delete(self, sandbox: MagicMock) -> None:
        self.deleted_sandboxes.append(sandbox.id)

    def _secret_set(self, name: str, value: str, **kwargs: object) -> SimpleNamespace:
        if kwargs.get("if_not_exists") and name in self.secrets:
            raise AssertionError("secret already exists")
        self.secrets[name] = value
        return SimpleNamespace(name=name)

    def _secret_delete(self, name: str) -> None:
        self.secrets.pop(name, None)
        self.deleted_secrets.append(name)

    def _follow_build_logs(
        self, image_id: str, *, on_logs: Callable[[str], object], **_: object
    ) -> None:
        if not self.empty_build_logs:
            on_logs(f"intentional-build-failure-{RUN}\n")
        if self.build_logs_fail_after_output:
            raise ConnectionError("stream interrupted")

    # -- sandbox ----------------------------------------------------------
    def _sandbox(
        self, name: str, env: Mapping[str, str], *, dockerfile: str, mounts: tuple[Mount, ...] = ()
    ) -> MagicMock:
        sandbox: MagicMock = create_autospec(Sandbox, instance=True)
        self.mounts.append(mounts)
        # One store for the commands and the fs alike: a mounted path lives in
        # this sandbox's copy of its volume, any other on its own disk.
        disk = SandboxDisk()
        for mount in mounts:
            if mount.volume_id not in disk.views:
                disk.views[mount.volume_id] = VolumeView(self.volume_files.setdefault(mount.volume_id, {}))
        sandbox.id = f"sbx-{len(self.sandboxes)}"
        sandbox.name = name
        sandbox.state = self.sandbox_state
        sandbox.cpu = 1
        sandbox.memory_mib = 1024

        def write(path: str, data: bytes) -> None:
            store, key, read_only = self.file_store(path, mounts, disk)
            if read_only:
                raise OSError(f"sh: can't create {path}: Read-only file system")
            store[key] = data

        def read(path: str) -> bytes:
            held, at, _ = self.file_store(path, mounts, disk)
            return held[at]

        def list_dir(path: str, **_: object) -> ListResult[SimpleNamespace]:
            # The SDK refuses a relative path, as the real one does.
            relative = _absolute(path).rstrip("/")
            if relative == "":
                prefix = "/"
                held, _at, _read_only = self.file_store(prefix, mounts, disk)
            else:
                held, at, _read_only = self.file_store(relative, mounts, disk)
                prefix = at + "/"
            names = {
                p[len(prefix) :].split("/")[0]
                for p in held
                if p.startswith(prefix) and (prefix or not p.startswith("/"))
            }
            return ListResult(items=[SimpleNamespace(name=name) for name in sorted(names)])

        process = create_autospec(ProcessService, instance=True)
        process.run.side_effect = lambda command=None, **_: self._run(str(command), env, dockerfile, mounts, disk)

        def start(command: Optional[str] = None, **_: object) -> MagicMock:
            # A started job: its handle reports the process's pid.
            self.started_jobs.append((sandbox.id, str(command)))
            handle: MagicMock = create_autospec(ProcessHandle, instance=True)
            handle.get.return_value = SimpleNamespace(pid=4000 + len(self.started_jobs))
            return handle

        process.start.side_effect = start
        sandbox.process = process

        def arm(
            *, pid: int, action: Literal["delete", "stop", "pause"], delay_seconds: int = 0
        ) -> ProcessExitAction:
            self.exit_actions.append((sandbox.id, pid, action))
            return ProcessExitAction(
                status="armed", id=f"{len(self.exit_actions):032d}", pid=pid, action=action, delay_seconds=delay_seconds
            )

        def wait(*, until: object = "started", **_: object) -> MagicMock:
            # The job ends at once: an armed delete action deletes the sandbox.
            armed = any(box == sandbox.id and act == "delete" for box, _pid, act in self.exit_actions)
            if until == "destroyed" and armed and not self.exit_action_never_fires:
                sandbox.state = "destroyed"
                self.action_deleted_sandboxes.append(sandbox.id)
                return sandbox
            raise RequestTimeoutError(f"sandbox did not reach {until}", status_code=408, code="REQUEST_TIMEOUT", source="SDK")

        sandbox.create_process_exit_action.side_effect = arm
        sandbox.wait.side_effect = wait

        interpreter = create_autospec(InterpreterService, instance=True)
        interpreter.run.side_effect = lambda code, **_: self._interpret(code)
        sandbox.interpreter = interpreter

        fs = create_autospec(FileSystemService, instance=True)
        fs.write_bytes.side_effect = lambda path, data, **_: write(_absolute(path), data)
        fs.read_bytes.side_effect = lambda path, **_: read(_absolute(path))

        def replace(
            paths: list[str], pattern: str, new_value: str, **_: object
        ) -> ListResult[ReplaceResult]:
            for path in paths:
                write(path, read(path).decode().replace(pattern, new_value).encode())
            return ListResult(
                items=[ReplaceResult(file=path, success=True) for path in paths]
            )

        fs.replace.side_effect = replace
        fs.list.side_effect = list_dir
        fs.glob.return_value = FileSearchResult(items=[])
        sandbox.fs = fs

        git = create_autospec(GitService, instance=True)
        git.commit.return_value = GitCommitResponse(hash="abc1234")
        git.status.return_value = GitStatus(
            current_branch="master",
            ahead=0,
            behind=0,
            branch_published=False,
            file_status=(),
        )
        git.list_branches.return_value = ListResult(items=["master"])
        sandbox.git = git

        def pull(volume_id: str, *, request_id: str, **_: object) -> PullVolumeResult:
            # As the sandbox: only a mounted volume can be pulled.
            if volume_id not in disk.views:
                raise ConflictError(f"volume {volume_id} is not attached", status_code=409, code="CONFLICT", source="DAEMON")
            self.volume_pulls.append((sandbox.id, volume_id, request_id))
            call = len(self.volume_pulls)
            status: PullVolumeStatus
            if call <= len(self.pull_script):
                status = self.pull_script[call - 1]
                if status == "pulled":
                    disk.views[volume_id].pull()
            elif call - len(self.pull_script) <= self.pull_lag or not disk.views[volume_id].pull():
                status = "unchanged"
            else:
                status = "pulled"
            return PullVolumeResult(request_id=request_id, status=status, raw_status=status, manifest_id="manifest")

        volumes = create_autospec(SandboxVolumesService, instance=True)
        volumes.pull.side_effect = pull
        sandbox.volumes = volumes

        sandbox.computer_use = self._computer_use()
        sandbox.build_logs.return_value = "STEP 2: the marker\n"
        sandbox.delete.side_effect = lambda **_: self._delete(sandbox)
        self.sandboxes.append(sandbox)
        return sandbox

    def _computer_use(self) -> MagicMock:
        """A desktop that is ready once started; stop() reports ``recording_status``."""
        started = False

        def start(**_: object) -> ComputerUseLifecycleResponse:
            nonlocal started
            if self.computer_use_unavailable:
                raise AddonUnavailableError(
                    "desktop automation is unavailable", status_code=503, code="ADDON_UNAVAILABLE", source="DAEMON"
                )
            started = True
            return ComputerUseLifecycleResponse(message="started", status={})

        # A live recording has no end_time; the one stop() returns is final and has it.
        def recording(rec_id: str, status: str, end_time: Optional[datetime] = None) -> ComputerUseRecording:
            return ComputerUseRecording(
                id=rec_id,
                file_name=f"{rec_id}.mp4",
                file_path=f"/home/daytona/recordings/{rec_id}.mp4",
                start_time=datetime(2026, 1, 1, tzinfo=timezone.utc),
                status=status,
                end_time=end_time,
            )

        def stop(*, id: str) -> ComputerUseRecording:
            self.recordings_stopped.append(id)
            if self.recording_stop_fails:
                raise ConnectionError("stop lost its connection")
            return recording(id, self.recording_status, datetime(2026, 1, 1, 0, 0, 5, tzinfo=timezone.utc))

        def move(*, x: int, y: int) -> ComputerUsePoint:
            if self.desktop_action_fails:
                raise RuntimeError("the mouse move failed")
            return ComputerUsePoint(x=x, y=y)

        def download(rec_id: str, /, **_: object) -> bytes:
            self.recording_downloads.append(rec_id)
            return b"\0" * 8

        computer_use: MagicMock = create_autospec(ComputerUseService, instance=True)
        computer_use.start.side_effect = start
        computer_use.status.side_effect = lambda: (
            ComputerUseReadyStatus() if started and not self.desktop_never_ready else ComputerUseNotStartedStatus()
        )
        mouse = create_autospec(MouseService, instance=True)
        mouse.move.side_effect = move
        computer_use.mouse = mouse
        computer_use.keyboard = create_autospec(KeyboardService, instance=True)
        screen = create_autospec(ScreenService, instance=True)
        screen.screenshot.return_value = ComputerUseScreenshotResponse(screenshot="", size_bytes=42)
        computer_use.screen = screen
        recordings = create_autospec(RecordingService, instance=True)
        recordings.start.side_effect = lambda **_: recording("rec-1", "recording")
        recordings.stop.side_effect = stop
        recordings.download.side_effect = download
        computer_use.recording = recordings
        return computer_use

    def _run(
        self,
        command: str,
        env: Mapping[str, str],
        dockerfile: str,
        mounts: tuple[Mount, ...] = (),
        disk: Optional[SandboxDisk] = None,
    ) -> ProcessResult:
        for pattern, exit_code, output in self.overrides:
            if re.search(pattern, command):
                return _result(exit_code, output)
        if match := re.fullmatch(r'printf %s "\$(\w+)"', command):
            return _result(0, env.get(match.group(1), ""))
        if command == "cat /marker":
            marker = re.search(r"RUN echo (\S+) > /marker", dockerfile)
            return _result(0 if marker else 1, marker.group(1) if marker else "")
        if re.search(r"git -C \S+ log", command):
            return _result(0, "abc1234 add daytona-note")
        return _result(0, "")

    def _interpret(self, code: str) -> InterpreterResult:
        return InterpreterResult(
            process=InterpreterProcess(
                process_id="p", exit_code=self.interpreter_exit_code, reason="exited"
            ),
            logs=InterpreterLogs(stdout="Hello World from code!\n"),
            error=self.interpreter_error,
        )


def _result(exit_code: int, output: str) -> ProcessResult:
    # Non-empty output is one stdout log frame, as the sandbox reports it.
    logs = (
        (LogFrame(cursor="1", channel="stdout", data=output, timestamp_ms=0),)
        if output
        else ()
    )
    return ProcessResult(
        process_id="p",
        exit_code=exit_code,
        reason="exited",
        stdout=output,
        output=output,
        logs=logs,
    )


@pytest.fixture
def run_example(
    monkeypatch: pytest.MonkeyPatch,
) -> Iterator[Callable[..., tuple[int, FakeWorld]]]:
    def run(
        name: str, *overrides: Override, world: Optional[FakeWorld] = None
    ) -> tuple[int, FakeWorld]:
        world = world or FakeWorld(overrides)
        module: ModuleType = importlib.import_module(name)
        monkeypatch.setattr(module, "client", lambda: world.client)
        return module.main(), world

    yield run


# -- every example runs against the SDK surface -----------------------------

DOCKERFILE_SANDBOX_OK: tuple[Override, ...] = (
    (r"^/app/greet\.sh$", 0, f"hello-from-the-image\nbuilt-for: {RUN}"),
    (r"^printenv GREETING$", 0, "hello-from-the-image"),
    (r"^pwd && cat build\.json$", 0, f'/app\n{{"build":"{RUN}","ok":true}}'),
)

LOCAL_FILES_OK: tuple[Override, ...] = (
    (r"^\./main\.sh && cat /etc/example/settings\.conf$", 0, f"local-files-{RUN}\nrun={RUN}"),
    (r"^ls -a /app$", 0, ". .. main.sh"),
)


@pytest.mark.parametrize(
    ("name", "overrides"),
    [
        ("exec_command", ()),
        ("file_operations", ()),
        ("lifecycle", ()),
        ("git_ops", ()),
        ("secrets_env", ()),
        ("dynamic_build", ()),
        ("dockerfile_sandbox", DOCKERFILE_SANDBOX_OK),
        ("local_files", LOCAL_FILES_OK),
    ],
)
def test_example_succeeds_against_the_sdk_surface(
    run_example: Callable[..., tuple[int, FakeWorld]],
    name: str,
    overrides: tuple[Override, ...],
) -> None:
    code, world = run_example(name, *overrides)
    assert code == 0
    assert sorted(world.deleted_sandboxes) == sorted(s.id for s in world.sandboxes)


def test_images_builds_an_image_boots_a_sandbox_and_deletes_both(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    code, world = run_example("images")
    assert code == 0
    assert len(world.built_dockerfiles) == 1
    assert world.image_waits == [("ready", IMAGE_WAIT_SECONDS)]
    assert world.deleted_images == ["img-0"]
    assert sorted(world.deleted_sandboxes) == sorted(s.id for s in world.sandboxes)


@pytest.mark.parametrize(
    ("build_waits", "sandbox_state"),
    [
        (("failed",), "started"),  # a failed build
        (("ready",), "creating"),  # a sandbox that does not start
    ],
)
def test_images_deletes_the_image_it_built_when_a_step_fails(
    run_example: Callable[..., tuple[int, FakeWorld]],
    build_waits: tuple[str, ...],
    sandbox_state: str,
) -> None:
    # The TypeScript twin is the images failure loop in typescript/examples.test.ts.
    world = FakeWorld()
    world.build_waits = build_waits
    world.sandbox_state = sandbox_state
    code, _ = run_example("images", world=world)
    assert code == 1
    assert world.deleted_images == ["img-0"]
    assert all(sandbox.process.run.call_count == 0 for sandbox in world.sandboxes)
    assert sorted(world.deleted_sandboxes) == sorted(s.id for s in world.sandboxes)


def test_images_deletes_the_image_whose_build_never_settles(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    world = FakeWorld()
    world.build_waits = ()
    with pytest.raises(RuntimeError, match=r"^image example-img-\w+ did not settle within 1200 s$"):
        run_example("images", world=world)
    assert world.deleted_images == ["img-0"]
    assert world.sandboxes == []


def test_images_finds_and_deletes_an_image_whose_build_reply_was_lost(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    # Given a build the API accepted but whose reply never arrived.
    world = FakeWorld()
    world.build_reply_lost = True
    with pytest.raises(ConnectionError, match="connection reset reading the built image"):
        run_example("images", world=world)
    # Then the image is found by its unique name and deleted.
    assert world.deleted_images == ["img-0"]
    assert world.sandboxes == []


def test_images_retries_the_image_delete_while_the_api_still_holds_it(
    run_example: Callable[..., tuple[int, FakeWorld]], monkeypatch: pytest.MonkeyPatch
) -> None:
    world = FakeWorld()
    world.image_delete_conflicts = 2
    monkeypatch.setattr(importlib.import_module("images"), "DELETE_RETRY_SECONDS", 0)
    code, _ = run_example("images", world=world)
    assert code == 0
    assert world.deleted_images == ["img-0"]
    assert sorted(world.deleted_sandboxes) == sorted(s.id for s in world.sandboxes)


def test_registers_the_image_once_when_the_project_lacks_it(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    code, world = run_example("exec_command")
    assert code == 0
    assert world.pulled_images == [(IMAGE, IMAGE_NAME)]


def test_the_fake_images_get_waits_only_when_asked() -> None:
    # As the SDK: get() without wait="ready" returns the image as it is now;
    # with it, the image once it settles (twin in examples.test.ts).
    world = FakeWorld()
    image = world.add_image("img", "pending", ("ready",))
    assert world.client.images.get(image.id).status == "pending"
    assert world.client.images.get(image.id, wait="ready", timeout=5).status == "ready"


def test_names_distinct_image_references_apart() -> None:
    assert re.fullmatch(r"examples-[a-z0-9-]+-[0-9a-f]{8}", IMAGE_NAME)
    names = [image_name(ref) for ref in ("foo:bar", "foo/bar", "foo.bar")]
    assert len(set(names)) == 3, names


def test_fails_rather_than_hangs_on_a_registration_that_never_finishes(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    world = FakeWorld()
    world.add_image(IMAGE_NAME, "pending", ())
    with pytest.raises(RuntimeError, match=f"image {IMAGE_NAME} did not settle within {IMAGE_WAIT_SECONDS} s"):
        run_example("exec_command", world=world)
    assert world.sandboxes == []


@pytest.mark.parametrize(
    ("status", "waits"),
    [("ready", ()), ("pending", ("ready",)), ("pending", ("building", "ready"))],
)
def test_reuses_a_registered_image(
    run_example: Callable[..., tuple[int, FakeWorld]],
    status: str,
    waits: tuple[str, ...],
) -> None:
    world = FakeWorld()
    world.add_image(IMAGE_NAME, status, waits)
    code, world = run_example("exec_command", world=world)
    assert code == 0
    assert world.pulled_images == []
    # One budgeted wait for an image still registering, none for a ready one.
    assert world.image_waits == ([] if status == "ready" else [("ready", IMAGE_WAIT_SECONDS)])


@pytest.mark.parametrize(
    ("status", "waits"), [("failed", ()), ("pending", ("failed",))]
)
def test_registers_again_over_a_failed_registration(
    run_example: Callable[..., tuple[int, FakeWorld]],
    status: str,
    waits: tuple[str, ...],
) -> None:
    world = FakeWorld()
    world.add_image(IMAGE_NAME, status, waits)
    code, world = run_example("exec_command", world=world)
    assert code == 0
    assert world.deleted_images == ["img-0"]
    assert len(world.pulled_images) == 1


def test_reports_why_the_registration_failed_after_its_retries(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    world = FakeWorld()
    world.pull_fails = "manifest unknown"
    with pytest.raises(RuntimeError, match=f"as image {IMAGE_NAME}: manifest unknown$"):
        run_example("exec_command", world=world)
    assert len(world.pulled_images) == 3
    assert world.sandboxes == []


def test_uses_the_image_another_run_registered_first(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    world = FakeWorld()
    world.pull_conflict = True
    code, world = run_example("exec_command", world=world)
    assert code == 0
    assert len(world.pulled_images) == 1


def test_build_logs_reads_the_failed_build_through_the_error_image_id(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    world = FakeWorld()
    world.fail_builds_containing = "intentional-build-failure-"
    code, world = run_example("build_logs", world=world)
    assert code == 0
    world.client.images.follow_build_logs.assert_called_once()
    assert world.client.images.follow_build_logs.call_args.args == ("img_failed",)


def test_build_logs_fails_when_a_deliberately_broken_build_unexpectedly_succeeds(
    run_example: Callable[..., tuple[int, FakeWorld]],
    capsys: pytest.CaptureFixture[str],
) -> None:
    # The fake accepts every Dockerfile, the broken one included.
    code, world = run_example("build_logs")
    assert code == 1
    assert re.search(r"FAIL.* the deliberately broken build unexpectedly created", capsys.readouterr().out)
    assert sorted(world.deleted_sandboxes) == sorted(s.id for s in world.sandboxes)


def test_the_fake_lists_its_own_disk_and_refuses_relative_paths() -> None:
    # Twin in volume-lifecycle.ts (examples.test.ts).
    world = FakeWorld()
    box = world._create_from_build(ImageBuilder.from_registry("python:3.12"), name="b")
    with pytest.raises(BadRequestError, match="absolute"):
        box.fs.write_bytes("notes.txt", b"n")
    with pytest.raises(BadRequestError, match="absolute"):
        box.fs.list(".")
    box.fs.write_bytes("/root.txt", b"r")
    assert [entry.name for entry in box.fs.list("/").items] == ["root.txt"]


def test_the_fake_create_from_build_carries_env_and_secrets_like_create() -> None:
    world = FakeWorld()
    world.secrets["TOKEN"] = "real"
    box = world._create_from_build(ImageBuilder.from_registry("python:3.12"), name="b", env={"A": "1"}, secrets=["TOKEN"])
    assert box.process.run('printf %s "$A"').output == "1"
    assert box.process.run('printf %s "$TOKEN"').output == "DAYTONA_SECRET_PLACEHOLDER"
    with pytest.raises(LookupError):
        world._create_from_build(ImageBuilder.from_registry("python:3.12"), name="c", secrets=["MISSING"])


# -- a failed check exits non-zero ------------------------------------------


# Each case names the FAIL line the injected failure must produce, so an
# unrelated error cannot pass the test.
@pytest.mark.parametrize(
    ("name", "override", "reported"),
    [
        (
            "exec_command",
            (r"Hello World from CMD", 1, ""),
            r"FAIL.* command failed \(exit=1\)",
        ),
        (
            "lifecycle",
            (r"Hello World from run", 2, ""),
            r"FAIL.* run failed \(exit=2\)",
        ),
        (
            "file_operations",
            (r"script\.sh$", 127, "not found"),
            r"FAIL.* the uploaded script failed \(exit=127\)",
        ),
        (
            "git_ops",
            (r"command -v git", 100, "apt failed"),
            r"FAIL.* could not ensure git: apt failed",
        ),
    ],
)
def test_failed_command_fails_the_example(
    run_example: Callable[..., tuple[int, FakeWorld]],
    capsys: pytest.CaptureFixture[str],
    name: str,
    override: Override,
    reported: str,
) -> None:
    code, world = run_example(name, override)
    assert code == 1
    assert re.search(reported, capsys.readouterr().out)
    assert world.deleted_sandboxes == [s.id for s in world.sandboxes]


@pytest.mark.parametrize(
    ("exit_code", "error", "reported"),
    [
        (1, None, r"FAIL.* code failed \(exit=1, error=None\)"),
        (
            0,
            InterpreterError(name="NameError", value="x"),
            r"FAIL.* code failed \(exit=0, error=.*NameError",
        ),
    ],
)
def test_failed_interpreter_run_fails_exec_command(
    run_example: Callable[..., tuple[int, FakeWorld]],
    capsys: pytest.CaptureFixture[str],
    exit_code: int,
    error: Optional[InterpreterError],
    reported: str,
) -> None:
    world = FakeWorld()
    world.interpreter_exit_code = exit_code
    world.interpreter_error = error
    code, _ = run_example("exec_command", world=world)
    assert code == 1
    assert re.search(reported, capsys.readouterr().out)


def test_build_logs_does_not_pass_partial_output_after_a_read_error(
    run_example: Callable[..., tuple[int, FakeWorld]],
    capsys: pytest.CaptureFixture[str],
) -> None:
    world = FakeWorld()
    world.fail_builds_containing = "intentional-build-failure-"
    world.build_logs_fail_after_output = True
    code, _ = run_example("build_logs", world=world)
    out = capsys.readouterr().out
    assert code == 1
    assert "the failed build's log could not be read: stream interrupted" in out
    assert "PASS\x1b[0m the failed build's log contains" not in out


def test_build_logs_fails_when_the_failed_build_log_is_empty(
    run_example: Callable[..., tuple[int, FakeWorld]],
    capsys: pytest.CaptureFixture[str],
) -> None:
    world = FakeWorld()
    world.fail_builds_containing = "intentional-build-failure-"
    world.empty_build_logs = True
    code, _ = run_example("build_logs", world=world)
    assert code == 1
    assert "the failed build's log was empty" in capsys.readouterr().out


# -- secrets_env ------------------------------------------------------------


def test_secrets_env_uses_a_run_scoped_secret_it_never_overwrites(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    code, world = run_example("secrets_env")
    assert code == 0
    world.client.secrets.set.assert_called_once()
    name = world.client.secrets.set.call_args.args[0]
    assert name == f"EXAMPLE_API_KEY_{RUN.upper()}"
    assert world.client.secrets.set.call_args.kwargs["if_not_exists"] is True
    assert world.deleted_secrets == [name]


@pytest.mark.parametrize(
    ("override", "reported"),
    [
        pytest.param(
            (r'"\$LOG_LEVEL"', 0, "info"),
            r'FAIL.* \$LOG_LEVEL = "info" \(expected "debug", exit=0\)',
            id="env-mismatch",
        ),
        pytest.param(
            (r'"\$LOG_LEVEL"', 1, "debug"),
            r'FAIL.* \$LOG_LEVEL = "debug" \(expected "debug", exit=1\)',
            id="env-read-failed",
        ),
        pytest.param(
            (r'"\$EXAMPLE_API_KEY_', 0, f"sk-secret-{RUN}"),
            r"FAIL.* leaked the real secret value",
            id="secret-leak",
        ),
        pytest.param(
            (r'"\$EXAMPLE_API_KEY_', 0, ""),
            r"FAIL.* is not set inside the sandbox",
            id="placeholder-missing",
        ),
        pytest.param(
            (r'"\$EXAMPLE_API_KEY_', 1, "x"),
            r"FAIL.* reading \$EXAMPLE_API_KEY_\w+ failed \(exit=1\)",
            id="secret-read-failed",
        ),
    ],
)
def test_secrets_env_failed_check_exits_non_zero(
    run_example: Callable[..., tuple[int, FakeWorld]],
    capsys: pytest.CaptureFixture[str],
    override: Override,
    reported: str,
) -> None:
    code, world = run_example("secrets_env", override)
    assert code == 1
    assert re.search(reported, capsys.readouterr().out)
    assert world.deleted_secrets == [f"EXAMPLE_API_KEY_{RUN.upper()}"]


def test_secrets_env_fails_when_it_cannot_delete_its_secret(
    run_example: Callable[..., tuple[int, FakeWorld]],
    capsys: pytest.CaptureFixture[str],
) -> None:
    world = FakeWorld()
    world.client.secrets.delete.side_effect = RuntimeError("delete failed")
    code, _ = run_example("secrets_env", world=world)
    assert code == 1
    assert re.search(
        r"FAIL.* delete secret EXAMPLE_API_KEY_\w+ failed: delete failed",
        capsys.readouterr().out,
    )


def test_secrets_env_deletes_its_secret_when_listing_fails(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    world = FakeWorld()
    world.client.secrets.iter.side_effect = RuntimeError("list failed")
    with pytest.raises(RuntimeError, match="list failed"):
        run_example("secrets_env", world=world)
    assert world.deleted_secrets == [f"EXAMPLE_API_KEY_{RUN.upper()}"]


def test_secrets_env_fails_when_it_cannot_delete_its_sandbox(
    run_example: Callable[..., tuple[int, FakeWorld]],
    capsys: pytest.CaptureFixture[str],
) -> None:
    world = FakeWorld()
    world.client.delete.side_effect = RuntimeError("delete failed")
    code, _ = run_example("secrets_env", world=world)
    assert code == 1
    assert re.search(
        r"FAIL.* delete sandbox sbx-0 failed: delete failed", capsys.readouterr().out
    )
    assert world.deleted_secrets == [f"EXAMPLE_API_KEY_{RUN.upper()}"]


def test_secrets_env_leaves_secrets_it_did_not_create(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    world = FakeWorld()
    world.client.secrets.set.side_effect = RuntimeError("already exists")
    with pytest.raises(RuntimeError, match="already exists"):
        run_example("secrets_env", world=world)
    world.client.secrets.delete.assert_not_called()


# -- volumes_share ----------------------------------------------------------


def _patch_volumes_share(
    monkeypatch: pytest.MonkeyPatch, world: FakeWorld
) -> ModuleType:
    import volumes_share

    monkeypatch.setattr(
        volumes_share, "Daytona", lambda config: SimpleNamespace(v2=world.client)
    )
    monkeypatch.setattr(
        volumes_share, "time", SimpleNamespace(sleep=lambda seconds: None, monotonic=time.monotonic)
    )
    # DAYTONA_KEEP in the caller's shell would skip the cleanup under test.
    monkeypatch.setattr(volumes_share, "KEEP", False)
    # A pull that never brings the data ends the wait quickly (sleep is a no-op).
    monkeypatch.setenv("EXAMPLE_SYNC_TIMEOUT_SECONDS", "2")
    monkeypatch.delenv("EXAMPLE_POLL_SECONDS", raising=False)
    return volumes_share


def _volume_world(read_fails: bool = False) -> FakeWorld:
    """A world whose sandboxes read and write /data/message.txt through the
    volume mounted over /data, else on their own disk."""
    world = FakeWorld()
    original = world._run

    def run(
        command: str,
        env: Mapping[str, str],
        dockerfile: str,
        mounts: tuple[Mount, ...] = (),
        disk: Optional[SandboxDisk] = None,
    ) -> ProcessResult:
        path = "/data/message.txt"
        if path not in command:
            return original(command, env, dockerfile, mounts, disk)
        assert disk is not None
        store, key, read_only = world.file_store(path, mounts, disk)
        match = re.search(r"echo (\S+) (>>?) /data/message\.txt", command)
        if match and read_only:
            return _result(1, "sh: can't create /data/message.txt: Read-only file system")
        if match:
            kept = store.get(key, b"") if match.group(2) == ">>" else b""
            store[key] = kept + f"{match.group(1)}\n".encode()
            return _result(0, "")
        if read_fails and command.endswith("then cat /data/message.txt; fi"):
            return _result(1, "Input/output error")
        if key not in store:
            return _result(0, "<missing>" if "echo '<missing>'" in command else "")
        return _result(0, store[key].decode().removesuffix("\n"))

    world._run = run  # type: ignore[method-assign]
    return world


def test_volumes_share_round_trip_succeeds(monkeypatch: pytest.MonkeyPatch) -> None:
    # The fake keeps /data on a sandbox's own disk unless a volume is mounted
    # there, so the round trip passes only through the mounted volume; and a
    # running sandbox sees another's write only once it pulls the volume.
    world = _volume_world()
    assert _patch_volumes_share(monkeypatch, world).main() == 0
    assert len(world.deleted_volumes) == 1
    assert world.mounts == [(Mount(world.created_volumes[0], "/data", None, False),)] * len(world.sandboxes)
    # B pulls once, for A's write, and A once, for B's; C, created after both
    # writes were saved, needs none.
    assert [(box, volume) for box, volume, _ in world.volume_pulls] == [
        ("sbx-1", world.created_volumes[0]),
        ("sbx-0", world.created_volumes[0]),
    ]


def test_volumes_share_pulls_again_until_the_write_arrives(monkeypatch: pytest.MonkeyPatch) -> None:
    # While a write is still being saved, a pull answers "unchanged": the
    # reader pulls again, each time with a new request_id.
    world = _volume_world()
    world.pull_lag = 2
    assert _patch_volumes_share(monkeypatch, world).main() == 0
    request_ids = [request_id for _, _, request_id in world.volume_pulls]
    assert len(request_ids) == 4 and len(set(request_ids)) == 4


def test_volumes_share_keeps_the_request_id_only_while_a_pull_is_pending(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A pending pull is asked again with the same request_id; any other
    # result is followed by a new one (twin in examples.test.ts).
    world = _volume_world()
    world.pull_script = ("pending", "pending", "unchanged", "pending")
    assert _patch_volumes_share(monkeypatch, world).main() == 0
    ids = [request_id for _, _, request_id in world.volume_pulls]
    # B: pending, pending, unchanged on one id; pending, then pulled on the next.
    # A: pulled on a third.
    assert len(ids) == 6
    assert ids[0] == ids[1] == ids[2]
    assert ids[3] == ids[4]
    assert len({ids[0], ids[3], ids[5]}) == 3


def test_volumes_share_fails_when_the_write_never_arrives(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    # Every pull answers "unchanged": each reader pulls, pausing between pulls,
    # until its short wait ends, and the run still cleans up.
    world = _volume_world()
    world.pull_lag = 10**6
    volumes_share = _patch_volumes_share(monkeypatch, world)
    monkeypatch.setattr(volumes_share, "time", time)
    monkeypatch.setenv("EXAMPLE_SYNC_TIMEOUT_SECONDS", "0.3")
    monkeypatch.setenv("EXAMPLE_POLL_SECONDS", "0.1")
    assert volumes_share.main() == 1
    assert "FAIL: B did not see A's data: ''" in capsys.readouterr().out
    assert len(world.volume_pulls) >= 2
    assert world.deleted_sandboxes == [s.id for s in world.sandboxes]
    assert len(world.deleted_volumes) == 1


@pytest.mark.parametrize("name", ["EXAMPLE_SYNC_TIMEOUT_SECONDS", "EXAMPLE_POLL_SECONDS"])
@pytest.mark.parametrize("value", ["soon", "nan", "inf", "-1", "86401", "1e300", " ", "0x10", "1_0"])
def test_volumes_share_refuses_a_wait_that_is_not_a_finite_duration_before_creating(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str], name: str, value: str
) -> None:
    world = _volume_world()
    volumes_share = _patch_volumes_share(monkeypatch, world)
    monkeypatch.setenv(name, value)
    with pytest.raises(SystemExit) as exited:
        volumes_share.main()
    assert exited.value.code == 2
    assert f"{name} must be a non-negative number of seconds" in capsys.readouterr().err
    assert world.created_volumes == [] and world.sandboxes == []


def test_the_fake_volumes_follow_the_sdk() -> None:
    # As the SDK: get() of an absent volume without create=True is
    # NotFoundError, and a deleted volume's files go with it, so a volume
    # created again under the same name starts empty (twin in examples.test.ts).
    world = _volume_world()
    with pytest.raises(NotFoundError):
        world.client.volumes.get("absent")
    assert world.client.volumes.get("absent", create=True).id == "vol-absent"

    def write_then_read(volume_id: str) -> str:
        mount = VolumeMount(volume_id=volume_id, mount_path="/data")
        box = world._create_from_build(ImageBuilder.from_registry("python:3.12"), name="b", volumes=[mount])
        before = box.process.run("if [ -e /data/message.txt ]; then cat /data/message.txt; else echo '<missing>'; fi")
        # The write must land, through the command and the fs alike.
        assert box.process.run("echo written > /data/message.txt").exit_code == 0
        assert box.fs.read_bytes("/data/message.txt") == b"written\n"
        box.fs.write_bytes("/data/note.txt", b"note")
        assert [entry.name for entry in box.fs.list("/data").items] == ["message.txt", "note.txt"]
        output: str = before.output
        return output

    # A sandbox that was running before the write sees it only after a pull.
    earlier = world._create_from_build(
        ImageBuilder.from_registry("python:3.12"), name="a", volumes=[VolumeMount(volume_id="vol-absent", mount_path="/data")]
    )
    assert write_then_read("vol-absent") == "<missing>"
    read = "if [ -e /data/message.txt ]; then cat /data/message.txt; fi"
    assert earlier.process.run(read).output == ""
    assert earlier.volumes.pull("vol-absent", request_id="r1").status == "pulled"
    assert earlier.process.run(read).output == "written"
    assert earlier.volumes.pull("vol-absent", request_id="r2").status == "unchanged"
    with pytest.raises(ConflictError):
        earlier.volumes.pull("vol-other", request_id="r3")
    earlier.delete()
    # A mounted volume cannot be deleted; deleting its sandbox first frees it.
    with pytest.raises(ConflictError):
        world.client.volumes.delete("vol-absent", id_only=True)
    world.sandboxes[-1].delete()
    world.client.volumes.delete("vol-absent", id_only=True)
    with pytest.raises(NotFoundError):
        world.client.volumes.get("absent")
    assert write_then_read(world.client.volumes.create(name="absent").id) == "<missing>"


def test_the_fake_applies_a_mount_subpath_and_read_only() -> None:
    # The fake resolves a path below the mount's subpath, and refuses a write
    # through a read-only mount, as the sandbox does (twin in examples.test.ts).
    world = _volume_world()
    volume = world.client.volumes.create(name="mounts")

    def box(subpath: str, read_only: Optional[bool] = None) -> MagicMock:
        mount = VolumeMount(volume_id=volume.id, mount_path="/data", subpath=subpath, read_only=read_only)
        return world._create_from_build(ImageBuilder.from_registry("python:3.12"), name=subpath, volumes=(mount,))

    def run(sandbox: MagicMock, command: str) -> tuple[int, str]:
        result = sandbox.process.run(command)
        return result.exit_code, result.output

    assert run(box("a"), "echo from-a > /data/message.txt") == (0, "")
    missing = "if [ -e /data/message.txt ]; then cat /data/message.txt; else echo '<missing>'; fi"
    assert run(box("b"), missing) == (0, "<missing>")
    reader = box("a", read_only=True)
    assert run(reader, "cat /data/message.txt") == (0, "from-a")
    code, output = run(reader, "echo again > /data/message.txt")
    assert code == 1 and output.endswith("Read-only file system")


def test_volumes_share_reports_a_failed_write_at_its_source(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    world = FakeWorld(((r"> /data/message\.txt", 1, "read-only file system"),))
    volumes_share = _patch_volumes_share(monkeypatch, world)
    with pytest.raises(
        RuntimeError, match=r"/data/message\.txt.*exit=1.*read-only file system"
    ):
        volumes_share.main()
    assert world.deleted_sandboxes == [s.id for s in world.sandboxes]
    assert len(world.deleted_volumes) == 1


def test_volumes_share_reports_a_failed_read_instead_of_a_partial_result(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    world = _volume_world(read_fails=True)
    volumes_share = _patch_volumes_share(monkeypatch, world)
    with pytest.raises(RuntimeError, match=r"failed \(exit=1\): Input/output error"):
        volumes_share.main()
    assert len(world.deleted_volumes) == 1


@pytest.mark.parametrize(
    "name",
    [
        "exec_command",
        "file_operations",
        "git_ops",
        "secrets_env",
        "dynamic_build",
        "dockerfile_sandbox",
        "local_files",
        "volumes",
        "lifecycle",
        "ci_job",
    ],
)
def test_an_example_skips_work_and_cleans_up_when_create_returns_a_non_started_sandbox(
    run_example: Callable[..., tuple[int, FakeWorld]], name: str
) -> None:
    # The TypeScript twin is the non-started loop in typescript/examples.test.ts.
    world = FakeWorld()
    world.sandbox_state = "creating"
    code, _ = run_example(name, world=world)
    assert code == 1
    assert len(world.sandboxes) == 1
    assert all(sandbox.process.run.call_count == 0 for sandbox in world.sandboxes)
    assert sorted(world.deleted_sandboxes) == sorted(sandbox.id for sandbox in world.sandboxes)
    # The other resources the example acquired are cleaned up too.
    if name == "secrets_env":
        assert world.deleted_secrets == [f"EXAMPLE_API_KEY_{RUN.upper()}"]
    if name == "volumes":
        assert len(world.created_volumes) == 1
        assert world.deleted_volumes == world.created_volumes


def test_the_test_double_reports_a_commands_output_as_a_stdout_log_frame() -> None:
    assert [(frame.channel, frame.data) for frame in _result(0, "out").logs] == [
        ("stdout", "out")
    ]
    assert _result(0, "").logs == ()


# -- computer use ---------------------------------------------------------


@pytest.fixture
def desktop_world(monkeypatch: pytest.MonkeyPatch) -> FakeWorld:
    monkeypatch.setenv("DAYTONA_DESKTOP_IMAGE", "desktop-image")
    monkeypatch.setenv("EXAMPLE_POLL_SECONDS", "0")
    monkeypatch.delenv("EXAMPLE_DESKTOP_WAIT_SECONDS", raising=False)
    world = FakeWorld()
    world.add_image("desktop-image", "ready")
    return world


def test_computer_use_downloads_a_usable_recording_and_deletes_the_sandbox(
    run_example: Callable[..., tuple[int, FakeWorld]], desktop_world: FakeWorld
) -> None:
    code, world = run_example("computer_use", world=desktop_world)
    assert code == 0
    assert world.recordings_stopped == ["rec-1"]
    assert world.recording_downloads == ["rec-1"]
    assert world.deleted_sandboxes == [s.id for s in world.sandboxes]


@pytest.mark.parametrize("status", ["failed", "interrupted", "a-status-from-a-later-release"])
def test_computer_use_never_downloads_a_recording_with_no_usable_file(
    run_example: Callable[..., tuple[int, FakeWorld]],
    desktop_world: FakeWorld,
    capsys: pytest.CaptureFixture[str],
    status: str,
) -> None:
    desktop_world.recording_status = status
    code, world = run_example("computer_use", world=desktop_world)
    assert code == 1
    assert f"ended {status}" in capsys.readouterr().out
    assert world.recording_downloads == []
    assert world.deleted_sandboxes == [s.id for s in world.sandboxes]


def test_computer_use_reports_unavailable_desktop_automation_and_deletes_the_sandbox(
    run_example: Callable[..., tuple[int, FakeWorld]],
    desktop_world: FakeWorld,
    capsys: pytest.CaptureFixture[str],
) -> None:
    desktop_world.computer_use_unavailable = True
    code, world = run_example("computer_use", world=desktop_world)
    assert code == 1
    assert "desktop automation is not available" in capsys.readouterr().out
    assert world.recordings_stopped == []
    assert world.deleted_sandboxes == [s.id for s in world.sandboxes]


def test_computer_use_skips_a_non_started_sandbox_and_deletes_it(
    run_example: Callable[..., tuple[int, FakeWorld]], desktop_world: FakeWorld
) -> None:
    desktop_world.sandbox_state = "creating"
    code, world = run_example("computer_use", world=desktop_world)
    assert code == 1
    assert len(world.sandboxes) == 1
    world.sandboxes[0].computer_use.start.assert_not_called()
    assert world.deleted_sandboxes == [s.id for s in world.sandboxes]


def test_computer_use_needs_a_desktop_image(
    run_example: Callable[..., tuple[int, FakeWorld]], monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.delenv("DAYTONA_DESKTOP_IMAGE", raising=False)
    code, world = run_example("computer_use")
    assert code == 2
    assert world.sandboxes == []


def test_computer_use_stops_the_recording_and_keeps_the_error_when_an_action_fails(
    run_example: Callable[..., tuple[int, FakeWorld]], desktop_world: FakeWorld
) -> None:
    desktop_world.desktop_action_fails = True
    with pytest.raises(RuntimeError, match="the mouse move failed"):
        run_example("computer_use", world=desktop_world)
    assert desktop_world.recordings_stopped == ["rec-1"]
    assert desktop_world.recording_downloads == []
    assert desktop_world.deleted_sandboxes == [s.id for s in desktop_world.sandboxes]


def test_computer_use_keeps_the_action_error_when_stopping_also_fails(
    run_example: Callable[..., tuple[int, FakeWorld]],
    desktop_world: FakeWorld,
    capsys: pytest.CaptureFixture[str],
) -> None:
    desktop_world.desktop_action_fails = True
    desktop_world.recording_stop_fails = True
    with pytest.raises(RuntimeError, match="the mouse move failed"):
        run_example("computer_use", world=desktop_world)
    assert "could not stop recording rec-1: stop lost its connection" in capsys.readouterr().out
    assert desktop_world.deleted_sandboxes == [s.id for s in desktop_world.sandboxes]


def test_computer_use_gives_up_on_a_desktop_that_never_gets_ready(
    run_example: Callable[..., tuple[int, FakeWorld]],
    desktop_world: FakeWorld,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setenv("EXAMPLE_DESKTOP_WAIT_SECONDS", "0")
    desktop_world.desktop_never_ready = True
    code, world = run_example("computer_use", world=desktop_world)
    assert code == 1
    assert world.recordings_stopped == []
    assert len(world.sandboxes) == 1
    assert world.deleted_sandboxes == [s.id for s in world.sandboxes]


@pytest.mark.parametrize("value", ["soon", "nan", "inf", "-1", "86401", " ", "0x10", "1_0"])
def test_computer_use_refuses_a_wait_that_is_not_a_finite_duration_before_creating(
    run_example: Callable[..., tuple[int, FakeWorld]],
    desktop_world: FakeWorld,
    monkeypatch: pytest.MonkeyPatch,
    value: str,
) -> None:
    monkeypatch.setenv("EXAMPLE_DESKTOP_WAIT_SECONDS", value)
    with pytest.raises(SystemExit) as exited:
        run_example("computer_use", world=desktop_world)
    assert exited.value.code == 2
    assert desktop_world.sandboxes == []


def test_ci_job_arms_delete_on_its_job_and_the_action_deletes_the_sandbox(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    # Twin in typescript/examples.test.ts.
    code, world = run_example("ci_job")
    assert code == 0
    assert len(world.started_jobs) == 1
    assert world.exit_actions == [("sbx-0", 4001, "delete")]
    # The action deleted the sandbox; the example did not have to.
    assert world.action_deleted_sandboxes == ["sbx-0"]
    assert world.deleted_sandboxes == []


def test_ci_job_deletes_the_sandbox_itself_when_its_action_does_not_fire(
    run_example: Callable[..., tuple[int, FakeWorld]],
) -> None:
    world = FakeWorld()
    world.exit_action_never_fires = True
    with pytest.raises(RequestTimeoutError):
        run_example("ci_job", world=world)
    assert len(world.exit_actions) == 1
    assert world.action_deleted_sandboxes == []
    assert world.deleted_sandboxes == ["sbx-0"]
