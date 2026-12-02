# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import dataclasses
from typing import Dict, Final, Optional, Sequence

from ._core import (
    RequestSpec,
    TransportPayload,
    _expect_model_from_dict,
    above_timer_maximum,
    checked_seconds,
    expect_branch_list,
    expect_commit_response,
    expect_object,
    expect_status_response,
    list_shape,
)
from ._filesystem_inputs import path_sequence
from ._gen.toolbox import CommitInfo
from ._timestamps import parse_timestamp
from ._transport import AsyncTransport
from .errors import create_error
from .types import (
    GitCommit,
    GitCommitResponse,
    GitConfigScope,
    GitRemote,
    GitStatus,
    JsonObject,
    JsonValue,
    ListResult,
)

GIT_REMOTE_TIMEOUT_SECONDS: Final[float] = 30 * 60


async def _json_payload(transport: AsyncTransport, spec: RequestSpec) -> JsonValue:
    payload = await transport.send(spec)
    if isinstance(payload, bytes):
        raise create_error("expected JSON object", 400, "BAD_REQUEST", "SDK")
    return payload


class AsyncGitService:
    """Sandbox git namespace."""

    def __init__(self, _transport: AsyncTransport) -> None:
        self._transport = _transport

    async def clone(
        self,
        url: str,
        path: str,
        /,
        *,
        branch: Optional[str] = None,
        commit_id: Optional[str] = None,
        depth: Optional[int] = None,
        insecure_skip_tls: bool = False,
        username: Optional[str] = None,
        password: Optional[str] = None,
        timeout: Optional[float] = None,
    ) -> None:
        """Clone a repository, optionally shallow and with per-call TLS relaxation.

        ``timeout`` bounds the whole request in seconds (default 1800, ``0``
        for no limit). The SDK sends ``username`` and ``password`` as given,
        but the sandbox uses them only as a pair: with just one of them the
        clone runs without credentials. A
        timeout (or, on the async client, cancelling the awaiting task) ends
        the SDK's wait, not the clone: a clone that times out can keep running
        and leave ``path`` behind, and a retry into the same path then fails
        because it is not empty. Clone into a new path, or remove the old one
        first.
        """
        body: JsonObject = {"url": url, "path": path}
        for key, value in {
            "branch": branch,
            "commit_id": commit_id,
            "username": username,
            "password": password,
        }.items():
            if value is not None:
                body[key] = value
        if depth is not None:
            body["depth"] = _git_clone_depth(depth)
        if _git_bool(insecure_skip_tls, "insecure_skip_tls"):
            body["insecureSkipTls"] = True
        await _send_remote(self._transport, RequestSpec("POST", "/git/clone", json_body=body), timeout)

    async def init(
        self,
        path: str,
        /,
        *,
        bare: bool = False,
        initial_branch: Optional[str] = None,
    ) -> None:
        body: JsonObject = {"path": path, "bare": _git_bool(bare, "bare")}
        if initial_branch is not None:
            body["initial_branch"] = initial_branch
        await self._transport.send(RequestSpec("POST", "/git/init", json_body=body))

    async def status(self, path: str, /) -> GitStatus:
        """Return git status."""
        response = await _json_payload(
            self._transport, RequestSpec("GET", "/git/status", params={"path": path})
        )
        return expect_status_response(response)

    async def list_branches(self, path: str, /) -> ListResult[str]:
        """List branch names as {items, next_cursor}."""
        payload = expect_branch_list(
            await _json_payload(self._transport, RequestSpec("GET", "/git/branches", params={"path": path}))
        )
        return ListResult(items=list(payload.branches))

    async def list_remotes(self, path: str, /) -> ListResult[GitRemote]:
        """List the configured remotes; URLs come back with any credentials removed."""
        payload = expect_object(
            await _json_payload(self._transport, RequestSpec("GET", "/git/remotes", params={"path": path}))
        )
        raw = payload.get("remotes")
        if not isinstance(raw, list):
            problem = "is required" if raw is None else "must be a list"
            raise create_error(f"expected git remotes response: remotes {problem}", 400, "BAD_REQUEST", "SDK")
        for index, remote in enumerate(raw):
            if not isinstance(remote, dict):
                raise create_error(
                    f"expected git remotes response: remotes[{index}] must be an object",
                    400,
                    "BAD_REQUEST",
                    "SDK",
                )
        return ListResult(items=[_git_remote(remote) for remote in raw])

    async def history(self, path: str, /) -> ListResult[GitCommit]:
        """List commits, newest first: the whole log in one page, with no paging."""
        items, next_cursor = list_shape(
            await _json_payload(self._transport, RequestSpec("GET", "/git/history", params={"path": path})),
            description="git history response",
        )
        return ListResult(
            items=[_git_commit(_expect_commit_info(item)) for item in items], next_cursor=next_cursor
        )

    async def create_branch(self, path: str, name: str, /) -> None:
        """Create a branch."""
        await self._transport.send(
            RequestSpec("POST", "/git/branches", json_body={"path": path, "name": name})
        )

    async def add_remote(self, path: str, name: str, url: str, /) -> None:
        await self._transport.send(
            RequestSpec("POST", "/git/remotes", json_body={"path": path, "name": name, "url": url})
        )

    async def delete_branch(self, path: str, name: str, /, *, force: bool = False) -> None:
        """Delete a branch.

        The default is a safe deletion (``git branch -d``): a branch that is
        not merged raises :class:`~daytona.v2.errors.ConflictError`
        (``CONFLICT``). ``force=True`` deletes it anyway (``git branch -D``).
        The checked-out branch is never deleted, even with ``force=True``
        (``ConflictError``); a branch that does not exist raises
        :class:`~daytona.v2.errors.GitBranchNotFoundError`.
        """
        body: JsonObject = {"path": path, "name": name}
        if _git_bool(force, "force"):
            body["force"] = True
        await self._transport.send(RequestSpec("DELETE", "/git/branches", json_body=body))

    async def checkout_branch(self, path: str, branch: str, /) -> None:
        """Checkout a branch."""
        await self._transport.send(
            RequestSpec("POST", "/git/checkout", json_body={"path": path, "branch": branch})
        )

    async def add(self, path: str, files: Sequence[str], /) -> None:
        """Stage a sequence of string pathspecs (not a bare string)."""
        await self._transport.send(
            RequestSpec("POST", "/git/add", json_body={"path": path, "files": path_sequence(files, "files")})
        )

    async def reset(
        self,
        path: str,
        /,
        *,
        mode: Optional[str] = None,
        target: Optional[str] = None,
        files: Optional[Sequence[str]] = None,
    ) -> None:
        """Reset the repository or the given paths.

        ``mode`` is one of ``mixed`` (Git's default), ``soft``, ``hard``,
        ``merge`` or ``keep``.
        """
        body: JsonObject = {"path": path}
        if mode is not None:
            body["mode"] = mode
        if target is not None:
            body["target"] = target
        if files is not None:
            body["files"] = path_sequence(files, "files")
        await self._transport.send(RequestSpec("POST", "/git/reset", json_body=body))

    async def restore(
        self,
        path: str,
        files: Sequence[str],
        /,
        *,
        staged: Optional[bool] = None,
        worktree: Optional[bool] = None,
        source: Optional[str] = None,
    ) -> None:
        body: JsonObject = {"path": path, "files": path_sequence(files, "files")}
        if staged is not None:
            body["staged"] = _git_bool(staged, "staged")
        if worktree is not None:
            body["worktree"] = _git_bool(worktree, "worktree")
        if source is not None:
            body["source"] = source
        await self._transport.send(RequestSpec("POST", "/git/restore", json_body=body))

    async def commit(
        self,
        path: str,
        message: str,
        /,
        *,
        author: str,
        email: str,
        allow_empty: bool = False,
    ) -> GitCommitResponse:
        """Commit staged changes, optionally allowing an empty commit."""
        _git_bool(allow_empty, "allow_empty")
        author = author.strip()
        email = email.strip()
        if not author or not email:
            raise create_error("git.commit requires author and email", 400, "BAD_REQUEST", "SDK")
        body: JsonObject = {"path": path, "message": message, "author": author, "email": email}
        if allow_empty:
            body["allow_empty"] = True
        return expect_commit_response(
            await _json_payload(
                self._transport,
                RequestSpec(
                    "POST",
                    "/git/commit",
                    json_body=body,
                ),
            )
        )

    async def pull(
        self,
        path: str,
        /,
        *,
        username: Optional[str] = None,
        password: Optional[str] = None,
        branch: Optional[str] = None,
        remote: Optional[str] = None,
        timeout: Optional[float] = None,
    ) -> None:
        """Pull from the configured or named remote.

        Fast-forward only: when the histories have diverged it fails instead
        of merging. With neither ``branch`` nor ``remote`` it pulls the
        checked-out branch's configured upstream; otherwise it pulls the
        checked-out branch from ``remote`` (default ``origin``), and
        ``branch``, when given, must name the checked-out branch (else
        ``BadRequestError``). ``remote`` names a remote configured in the
        repository, not a URL. The SDK sends ``username`` and ``password`` as
        given, but the sandbox uses them only as a pair: with just one of them
        the pull runs without credentials. ``timeout`` bounds the whole request in seconds (default
        1800, ``0`` for no limit); a timeout ends the SDK's wait, not the pull
        in the sandbox.
        """
        await self._with_credentials(
            "/git/pull",
            path,
            username,
            password,
            branch=branch,
            remote=remote,
            set_upstream=False,
            timeout=timeout,
        )

    async def push(
        self,
        path: str,
        /,
        *,
        username: Optional[str] = None,
        password: Optional[str] = None,
        branch: Optional[str] = None,
        remote: Optional[str] = None,
        set_upstream: bool = False,
        timeout: Optional[float] = None,
    ) -> None:
        """Push to the configured or named remote.

        Pushes ``branch`` (default: the checked-out branch) to ``remote``
        (default ``origin``), a remote configured in the repository, not a
        URL. The SDK sends ``username`` and ``password`` as given, but the
        sandbox uses them only as a pair: with just one of them the push runs
        without credentials. ``timeout``
        bounds the whole request in seconds (default 1800, ``0`` for no
        limit); a timeout ends the SDK's wait, not the push in the sandbox.
        """
        _git_bool(set_upstream, "set_upstream")
        await self._with_credentials(
            "/git/push",
            path,
            username,
            password,
            branch=branch,
            remote=remote,
            set_upstream=set_upstream,
            timeout=timeout,
        )

    async def get_config(
        self,
        key: str,
        /,
        *,
        path: Optional[str] = None,
        scope: GitConfigScope = "global",
    ) -> Optional[str]:
        params: Dict[str, JsonValue] = {"key": key, "scope": _config_scope(scope)}
        if path is not None:
            params["path"] = path
        payload = expect_object(
            await _json_payload(self._transport, RequestSpec("GET", "/git/config", params=params))
        )
        value = payload.get("value")
        if value is not None and not isinstance(value, str):
            raise create_error(
                "expected git config response: value must be a string or null", 400, "BAD_REQUEST", "SDK"
            )
        return value

    async def set_config(
        self,
        key: str,
        value: str,
        /,
        *,
        path: Optional[str] = None,
        scope: GitConfigScope = "global",
    ) -> None:
        """Set a git config value.

        A sandbox access token needs ``toolbox:exec`` as well as
        ``toolbox:git`` for this (``toolbox`` covers both): without
        ``toolbox:exec`` it raises :class:`ForbiddenError` (403), while
        :meth:`get_config` still works.
        """
        body: Dict[str, JsonValue] = {"key": key, "value": value, "scope": _config_scope(scope)}
        if path is not None:
            body["path"] = path
        await self._transport.send(RequestSpec("POST", "/git/config", json_body=body))

    async def _with_credentials(
        self,
        route: str,
        path: str,
        username: Optional[str],
        password: Optional[str],
        *,
        branch: Optional[str],
        remote: Optional[str],
        set_upstream: bool,
        timeout: Optional[float],
    ) -> None:
        body: Dict[str, JsonValue] = {"path": path}
        if username is not None:
            body["username"] = username
        if password is not None:
            body["password"] = password
        if branch is not None:
            body["branch"] = branch
        if remote is not None:
            body["remote"] = remote
        if set_upstream:
            body["setUpstream"] = True
        await _send_remote(self._transport, RequestSpec("POST", route, json_body=body), timeout)


def _config_scope(scope: object) -> str:
    """The wire scope: a ``str`` subclass (a ``str`` enum) is sent as its plain
    value, never its ``str()``."""
    for known in ("global", "local"):
        if isinstance(scope, str) and scope == known:
            return known
    raise create_error("scope must be 'global' or 'local'", 400, "BAD_REQUEST", "SDK")


def _git_remote_timeout(timeout: Optional[float]) -> float:
    """The total deadline of a remote git operation in seconds. The toolbox
    takes no timeout on these routes, so the deadline is the SDK's own:
    ``0``, or a value above the timer maximum, is no limit, as for every 2.x
    timeout."""
    if timeout is None:
        return GIT_REMOTE_TIMEOUT_SECONDS
    seconds = checked_seconds(timeout)
    return 0 if seconds == 0 or above_timer_maximum(seconds) else float(seconds)


async def _send_remote(transport: AsyncTransport, spec: RequestSpec, timeout: Optional[float]) -> None:
    """Send a clone / pull / push bounded by one total deadline for the whole
    request (a per-call timeout replaces the client's request timeout), as the
    TypeScript SDK does."""
    await transport.send(dataclasses.replace(spec, timeout=_git_remote_timeout(timeout)))


def _git_clone_depth(depth: int) -> int:
    if not isinstance(depth, int) or isinstance(depth, bool) or depth <= 0:
        raise create_error("depth must be a positive integer", 400, "BAD_REQUEST", "SDK")
    return depth


def _git_bool(value: object, name: str) -> bool:
    """A boolean option, never truth-tested: ``"false"`` is refused, not read as true."""
    if not isinstance(value, bool):
        raise create_error(f"{name} must be a boolean", 400, "BAD_REQUEST", "SDK")
    return value


def _expect_commit_info(value: TransportPayload) -> CommitInfo:
    return _expect_model_from_dict(value, CommitInfo, "commit history entry", CommitInfo.from_dict)


def _git_commit(payload: CommitInfo) -> GitCommit:
    return GitCommit(
        hash=payload.hash,
        message=payload.message,
        author=payload.author,
        email=payload.email,
        timestamp=parse_timestamp(payload.timestamp, "commit history entry: timestamp"),
    )


def _git_remote(payload: JsonObject) -> GitRemote:
    values: Dict[str, str] = {}
    for field in ("name", "url"):
        value = payload.get(field)
        if not isinstance(value, str):
            problem = "is required" if value is None else "must be a string"
            raise create_error(f"expected git remote: {field} {problem}", 400, "BAD_REQUEST", "SDK")
        values[field] = value
    return GitRemote(name=values["name"], url=values["url"])
