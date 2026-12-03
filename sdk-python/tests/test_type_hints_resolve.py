# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""``typing.get_type_hints()`` resolves every public annotation at runtime.

``get_type_hints()`` evaluates a function's annotations in the globals of
its module, so a name imported only under ``TYPE_CHECKING`` raises
``NameError`` there.
"""

from __future__ import annotations

import importlib
import inspect
import pkgutil
import types
import typing
from collections.abc import Callable, Iterator
from types import TracebackType
from typing import Optional

import daytona
import daytona.v2
from daytona.v2 import _sync
from daytona.v2._sync import Sandbox, Session
from daytona.v2.errors import DockerNotReadyError, SandboxTerminalStateError
from daytona.v2.process import AsyncProcessHandle
from daytona.v2.session import AsyncSession
from daytona.v2.types import DockerStatus, SandboxState


def _is_ours(obj: object) -> bool:
    """A class or function of the SDK itself: not the generated wire models
    and not the v0 bundle (absent from a source checkout)."""
    module = getattr(obj, "__module__", None) or ""
    if not (inspect.isclass(obj) or inspect.isfunction(obj)):
        return False
    return module.split(".")[0] == "daytona" and ".v0" not in module and "._gen" not in module


# The protocol methods a caller reaches without naming them: ``with``,
# ``async with``, ``for`` and ``async for``.
_PROTOCOL_METHODS = frozenset(
    {
        "__init__",
        "__enter__",
        "__exit__",
        "__aenter__",
        "__aexit__",
        "__iter__",
        "__aiter__",
        "__next__",
        "__anext__",
    }
)


def _public_modules() -> list[types.ModuleType]:
    """The public ``daytona.v2`` modules and the generated ``daytona.v2._sync`` modules."""
    return [
        importlib.import_module(f"{package.__name__}.{info.name}")
        for package in (daytona.v2, _sync)
        for info in pkgutil.iter_modules(package.__path__)
        if not info.name.startswith("_")
    ]


def _public_objects() -> list[type | Callable[..., object]]:
    """The exports of ``daytona`` and ``daytona.v2`` plus every public class
    and function defined in a public ``daytona.v2`` module or in a generated
    ``daytona.v2._sync`` module (the service classes a handle returns are
    public without being exported)."""
    found: dict[int, type | Callable[..., object]] = {}
    for package in (daytona, daytona.v2):
        for name in package.__all__:
            obj = getattr(package, name)
            if _is_ours(obj):
                found[id(obj)] = obj
    for module in _public_modules():
        for name, obj in vars(module).items():
            if not name.startswith("_") and _is_ours(obj) and obj.__module__ == module.__name__:
                found[id(obj)] = obj
    return list(found.values())


def _annotated(obj: type | Callable[..., object]) -> Iterator[tuple[str, object]]:
    """``obj`` itself, and for a class its constructor, context-manager and
    iterator methods, public methods and public property getters."""
    label = f"{obj.__module__}.{obj.__qualname__}"
    yield label, obj
    if not inspect.isclass(obj):
        return
    for name, member in vars(obj).items():
        if name.startswith("_") and name not in _PROTOCOL_METHODS:
            continue
        if isinstance(member, property):
            if member.fget is not None:
                yield f"{label}.{name}", member.fget
        elif isinstance(member, (staticmethod, classmethod)):
            yield f"{label}.{name}", member.__func__
        elif inspect.isfunction(member):
            yield f"{label}.{name}", member


def test_every_public_annotation_resolves() -> None:
    objects = _public_objects()
    # The sweep reaches both surfaces, the non-exported services included.
    assert {Sandbox, Session, AsyncSession, SandboxTerminalStateError} <= set(objects)

    failures = []
    for obj in objects:
        for label, target in _annotated(obj):
            try:
                typing.get_type_hints(target)
            except Exception as error:
                failures.append(f"{label}: {error!r}")
    assert failures == []


def _forward_refs(alias: object) -> Iterator[typing.ForwardRef]:
    if isinstance(alias, typing.ForwardRef):
        yield alias
    for arg in typing.get_args(alias):
        # Callable[[A, B], R] keeps its parameters in a list.
        for part in arg if isinstance(arg, list) else [arg]:
            yield from _forward_refs(part)


def test_forward_references_in_aliases_resolve_in_every_module_that_holds_them() -> None:
    """A recursive alias (``JsonValue``) keeps a forward reference to itself,
    which ``get_type_hints()`` resolves in the module of the function it is
    called on, not in the module that defines the alias. Python 3.13 and
    older cache the first resolution on the reference, so the sweep above
    sees an unresolvable one only when it reaches that module first."""
    failures = []
    for module in (daytona, daytona.v2, *_public_modules()):
        namespace = vars(module)
        for name, value in namespace.items():
            if inspect.isclass(value) or inspect.isroutine(value) or inspect.ismodule(value):
                continue
            for ref in _forward_refs(value):
                try:
                    eval(ref.__forward_arg__, dict(namespace))
                except Exception as error:
                    failures.append(f"{module.__name__}.{name}: {error!r}")
    assert failures == []


def test_cross_module_names_resolve_to_the_classes() -> None:
    sync_services = typing.get_type_hints(Sandbox.computer_use.fget)
    assert sync_services["return"] is _sync.ComputerUseService
    assert typing.get_type_hints(Session.start)["return"] is _sync.ProcessHandle
    assert typing.get_type_hints(AsyncSession.start)["return"] is AsyncProcessHandle
    assert typing.get_type_hints(SandboxTerminalStateError.__init__)["state"] == SandboxState
    assert typing.get_type_hints(DockerNotReadyError.__init__)["status"] is DockerStatus
    assert typing.get_type_hints(daytona.Daytona.__exit__)["tb"] == Optional[TracebackType]
    assert typing.get_type_hints(daytona.AsyncDaytona.__aexit__)["tb"] == Optional[TracebackType]
