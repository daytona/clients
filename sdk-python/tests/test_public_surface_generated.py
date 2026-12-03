# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""No public export, and no type in a public signature, comes from generated code.

The generated wire models (``daytona.v2._gen``) type the HTTP boundary only.
The public surface is hand-written: every class reachable from ``daytona`` or
``daytona.v2`` (exported, or named in a public method, property or dataclass
field of a reachable class) is walked, and each generated class it reaches is
a violation. ``ALLOWED`` lists the violations that remain; an entry that no
longer occurs fails too, so the list only shrinks. The TypeScript SDK's
tests/public-surface-generated.test.ts holds its surface to the same rule.

A second walk checks that every SDK class a public signature names is exported
under the name the signature uses, so an annotation can be imported as written.
"""

from __future__ import annotations

import ast
import collections.abc
import dataclasses
import enum
import importlib
import inspect
import sys
import types
import typing
from typing import Callable, Iterable, Iterator, Mapping, Optional

import daytona
from daytona import v2

_GENERATED = "daytona.v2._gen"
# The bundled 0.x SDK (present only in a bundled build) is not this surface.
_V0 = "daytona.v0"
# The root's v0 client types, unresolvable without the bundle.
_V0_CLIENT_NAMES = frozenset({"_DaytonaV0", "_AsyncDaytonaV0", "DaytonaV0Client", "AsyncDaytonaV0Client"})


def _is_v2_sdk(module: str) -> bool:
    return module.startswith("daytona") and not module.startswith((_GENERATED, _V0))


# Today's violations, as "<owner>.<member>: <generated class>" or
# "export <name>". Remove an entry when its type becomes SDK-owned.
ALLOWED: frozenset[str] = frozenset()

# Names the generic typing machinery needs when an annotation string refers to
# them from another module (a callback alias defined elsewhere).
_TYPING_NAMES = {
    **{name: getattr(typing, name) for name in typing.__all__},
    **{name: getattr(collections.abc, name) for name in collections.abc.__all__},
}


def _namespace(module_name: str) -> dict[str, object]:
    """The module's globals plus the names it imports only for type checkers."""
    module = sys.modules.get(module_name) or importlib.import_module(module_name)
    namespace: dict[str, object] = {**_TYPING_NAMES, **vars(module)}
    try:
        tree = ast.parse(inspect.getsource(module))
    except (OSError, TypeError):
        return namespace
    for node in ast.walk(tree):
        if isinstance(node, ast.If) and "TYPE_CHECKING" in ast.unparse(node.test):
            for statement in node.body:
                try:
                    _bind_import(statement, module, namespace)
                except ImportError:
                    # The v0 bundle is absent from a source checkout.
                    continue
    return namespace


def _bind_import(statement: ast.stmt, module: types.ModuleType, namespace: dict[str, object]) -> None:
    if isinstance(statement, ast.Import):
        for alias in statement.names:
            imported = importlib.import_module(alias.name)
            namespace[alias.asname or alias.name.split(".")[0]] = (
                imported if alias.asname else importlib.import_module(alias.name.split(".")[0])
            )
    elif isinstance(statement, ast.ImportFrom):
        source = importlib.import_module("." * statement.level + (statement.module or ""), module.__package__)
        for alias in statement.names:
            value = getattr(source, alias.name, None)
            if value is None:
                value = importlib.import_module(f"{source.__name__}.{alias.name}")
            namespace[alias.asname or alias.name] = value


_NAMESPACES: dict[str, dict[str, object]] = {}


def _module_namespace(module_name: str) -> dict[str, object]:
    if module_name not in _NAMESPACES:
        _NAMESPACES[module_name] = _namespace(module_name)
    return _NAMESPACES[module_name]


def _hints(target: Callable[..., object] | type, module_name: str) -> dict[str, object]:
    namespace = _module_namespace(module_name)
    try:
        return typing.get_type_hints(target, globalns=namespace, localns=namespace)
    except NameError as error:
        # Only the bundled v0 client types may be unresolvable (no bundle in a
        # source checkout); anything else is a real failure.
        if error.name in _V0_CLIENT_NAMES:
            return {}
        raise


def _classes(annotation: object) -> Iterator[type]:
    origin = typing.get_origin(annotation)
    if origin is not None:
        if isinstance(origin, type):
            yield origin
        for argument in typing.get_args(annotation):
            yield from _classes(argument)
    elif isinstance(annotation, type):
        yield annotation
    elif isinstance(annotation, (list, tuple)):
        for item in annotation:
            yield from _classes(item)


def _members(cls: type) -> Iterator[tuple[str, Callable[..., object], str]]:
    """Public methods and properties of ``cls``, inherited ones included.

    Yields ``(name, function, module the function's class is defined in)``;
    the nearest definition along the MRO wins, as attribute lookup does.
    """
    seen: set[str] = set()
    for owner in cls.__mro__:
        if owner is object:
            continue
        for name, value in vars(owner).items():
            if (name.startswith("_") and name != "__init__") or name in seen:
                continue
            seen.add(name)
            function: Optional[Callable[..., object]] = None
            if isinstance(value, property):
                function = value.fget
            elif isinstance(value, (staticmethod, classmethod)):
                function = value.__func__
            elif inspect.isfunction(value):
                function = value
            if function is not None:
                yield name, function, owner.__module__


_ENTRY_POINTS = (v2, daytona)


def _entry_point_exports() -> list[dict[str, object]]:
    """The exports of each module in ``_ENTRY_POINTS``, one mapping per module."""
    return [{name: getattr(module, name) for name in module.__all__} for module in _ENTRY_POINTS]


def _public_exports() -> Iterator[tuple[str, object]]:
    for exports in _entry_point_exports():
        yield from exports.items()


def _generated_on_the_public_surface(exports: Optional[Iterable[tuple[str, object]]] = None) -> set[str]:
    found: set[str] = set()
    queue: list[type] = []
    seen: set[type] = set()

    def reach(position: str, annotation: object) -> None:
        for cls in _classes(annotation):
            module = getattr(cls, "__module__", "") or ""
            if module.startswith(_GENERATED):
                found.add(f"{position}: {cls.__name__}")
            elif _is_v2_sdk(module) and cls not in seen:
                queue.append(cls)

    def visit(owner: str, member: str, annotation: object) -> None:
        reach(f"{owner}.{member}", annotation)

    pending = list(_public_exports() if exports is None else exports)
    walked_modules: set[str] = set()
    while pending:
        name, value = pending.pop(0)
        if isinstance(value, types.ModuleType):
            # An exported module (`daytona.v2.codes`): walk its own public names.
            if value.__name__.startswith(_V0) or value.__name__ in walked_modules:
                continue
            walked_modules.add(value.__name__)
            members = getattr(value, "__all__", [m for m in vars(value) if not m.startswith("_")])
            pending.extend((f"{name}.{member}", getattr(value, member)) for member in members)
            continue
        value_module = getattr(value, "__module__", "") or ""
        if value_module.startswith(_GENERATED):
            found.add(f"export {name}")
        elif isinstance(value, type):
            if _is_v2_sdk(value_module):
                queue.append(value)
        elif inspect.isfunction(value):
            # An exported function: its parameters and return type.
            for parameter, annotation in _hints(value, value_module).items():
                reach(f"{name}()" if parameter == "return" else f"{name}({parameter})", annotation)
        else:
            # Any other exported value (a typing alias, ...) by what it names.
            reach(f"export {name}", value)

    while queue:
        cls = queue.pop()
        if cls in seen:
            continue
        seen.add(cls)
        if issubclass(cls, (BaseException, enum.Enum)):
            continue
        if dataclasses.is_dataclass(cls):
            field_hints = _hints(cls, cls.__module__)
            for field in dataclasses.fields(cls):
                if not field.name.startswith("_") and field.name in field_hints:
                    visit(cls.__name__, field.name, field_hints[field.name])
        for member, function, module in _members(cls):
            for parameter, annotation in _hints(function, module).items():
                visit(cls.__name__, member if parameter == "return" else f"{member}({parameter})", annotation)
    return found


def test_no_public_export_or_signature_type_comes_from_generated_code() -> None:
    found = _generated_on_the_public_surface()
    assert sorted(found - ALLOWED) == [], "generated types on the public surface (use an SDK-owned model)"
    assert sorted(ALLOWED - found) == [], "stale ALLOWED entries: remove them"


def test_the_guard_walks_exported_functions_and_aliases() -> None:
    from daytona.v2._gen.api.models.sandbox import Sandbox as WireSandbox

    def probe_public_function(sandbox: object) -> object:
        return sandbox

    # Evaluated annotations: this module's own are strings (postponed).
    probe_public_function.__annotations__ = {"sandbox": WireSandbox, "return": Optional[WireSandbox]}
    probe_public_function.__module__ = __name__
    found = _generated_on_the_public_surface(
        [
            ("probe_public_function", probe_public_function),
            ("ProbeAlias", Optional[WireSandbox]),
            ("PROBE_CONSTANT", "a string"),
        ]
    )
    assert found == {
        "probe_public_function(sandbox): Sandbox",
        "probe_public_function(): Sandbox",
        "export ProbeAlias: Sandbox",
    }


def test_the_guard_walks_an_exported_module_through_its_all() -> None:
    from daytona.v2._gen.toolbox.models.process_dto import ProcessDto

    def leak_probe() -> object:
        raise NotImplementedError

    leak_probe.__annotations__ = {"return": ProcessDto}
    leak_probe.__module__ = __name__
    catalog = types.ModuleType("daytona.v2.probe_catalog")
    catalog.leak_probe = leak_probe  # type: ignore[attr-defined]
    catalog.hidden_probe = leak_probe  # type: ignore[attr-defined]
    catalog.__all__ = ["leak_probe"]  # type: ignore[attr-defined]
    assert _generated_on_the_public_surface([("probe_catalog", catalog)]) == {
        "probe_catalog.leak_probe(): ProcessDto"
    }


def test_the_public_codes_module_is_walked() -> None:
    from daytona.v2 import codes

    assert "codes" in v2.__all__
    assert _generated_on_the_public_surface([("codes", codes)]) == set()


def _unexported_names_on_the_public_surface(
    entry_points: Optional[Iterable[Mapping[str, object]]] = None,
) -> set[str]:
    """Names of public SDK classes, as a public signature writes them, that no entry point exports.

    Every SDK class reachable from the entry points is visited, and each SDK
    class named in its public method, property and dataclass field annotations
    must be importable from ``daytona`` or ``daytona.v2`` under the name the
    annotation uses: a name passes when either entry point exports exactly
    that class under it. The two exports are looked up separately, not merged,
    because both export a ``DaytonaError`` as different classes.
    The root exports its namespace-client types (``DaytonaV2Client``, ...) as
    annotation-only stand-ins, so an annotation naming the real client class
    matches the stand-in that loads it.
    Parameters with a leading underscore (internal constructor inputs) are
    skipped, as are the client classes reachable only through the root
    (``HIDDEN_CLIENTS``) and the root's v0 client stand-ins, which it serves
    lazily and keeps out of ``__all__`` (they need the v0 bundle).
    """
    from daytona import _client
    from daytona.v2._exports import HIDDEN_CLIENTS

    def exported_as(exported: object, value: type) -> bool:
        return exported is value or (
            isinstance(exported, _client._AnnotationOnly) and exported._load() is value
        )

    def served_lazily(name: str, value: type) -> bool:
        return name in _V0_CLIENT_NAMES and getattr(_client, name, None) is value

    exports = list(_entry_point_exports() if entry_points is None else entry_points)
    found: set[str] = set()
    queue: list[type] = [value for entry in exports for value in entry.values() if isinstance(value, type)]
    seen: set[type] = set()

    def check(position: str, raw: object, resolved: object, module_name: str) -> None:
        if isinstance(raw, str):
            namespace = _module_namespace(module_name)
            named = [
                (node.id, namespace.get(node.id))
                for node in ast.walk(ast.parse(raw, mode="eval"))
                if isinstance(node, ast.Name)
            ]
        else:
            named = [(cls.__name__, cls) for cls in _classes(resolved)]
        for name, value in named:
            if (
                isinstance(value, type)
                and _is_v2_sdk(value.__module__)
                and not name.startswith("_")
                and name not in HIDDEN_CLIENTS
                and not served_lazily(name, value)
                and not any(exported_as(entry.get(name), value) for entry in exports)
            ):
                found.add(f"{position}: {name}")
        for cls in _classes(resolved):
            if _is_v2_sdk(getattr(cls, "__module__", "") or ""):
                queue.append(cls)

    while queue:
        cls = queue.pop()
        if cls in seen or not _is_v2_sdk(cls.__module__):
            continue
        seen.add(cls)
        if dataclasses.is_dataclass(cls):
            field_hints = _hints(cls, cls.__module__)
            for owner in reversed(cls.__mro__):
                raw_fields = inspect.get_annotations(owner) if dataclasses.is_dataclass(owner) else {}
                for field in dataclasses.fields(cls):
                    if not field.name.startswith("_") and field.name in raw_fields:
                        check(
                            f"{cls.__name__}.{field.name}",
                            raw_fields[field.name],
                            field_hints.get(field.name),
                            owner.__module__,
                        )
        for member, function, module in _members(cls):
            raw_hints = inspect.get_annotations(function)
            for parameter, annotation in _hints(function, module).items():
                if parameter.startswith("_"):
                    continue
                position = (
                    f"{cls.__name__}.{member}"
                    if parameter == "return"
                    else f"{cls.__name__}.{member}({parameter})"
                )
                check(position, raw_hints.get(parameter), annotation, module)
    return found


def test_public_signatures_name_classes_by_their_exported_names() -> None:
    assert sorted(_unexported_names_on_the_public_surface()) == []


def _withholding(name: str, *modules: types.ModuleType) -> list[dict[str, object]]:
    """The entry points' exports, without ``name`` in the given modules."""
    entry_points = _entry_point_exports()
    for module, exports in zip(_ENTRY_POINTS, entry_points):
        if module in modules:
            assert exports.pop(name, None) is not None, f"{module.__name__} does not export {name}"
    return entry_points


def _probe_class(name: str, module_name: str, returns: Mapping[str, str]) -> type:
    def method(self: object) -> object:
        raise NotImplementedError

    members: dict[str, object] = {}
    for member, annotation in returns.items():
        probe = types.FunctionType(method.__code__, method.__globals__, member)
        probe.__annotations__ = {"return": annotation}
        members[member] = probe
    cls = type(name, (), members)
    cls.__module__ = module_name
    return cls


def test_the_exported_names_guard_walks_method_returns() -> None:
    # With one export withheld, the walk reports the methods annotated with it.
    withheld = "ComputerUseScreenshotResponse"
    assert _unexported_names_on_the_public_surface(_withholding(withheld, v2)) == {
        f"AsyncScreenService.screenshot: {withheld}",
        f"ScreenService.screenshot: {withheld}",
    }


def test_the_exported_names_guard_accepts_the_root_client_types() -> None:
    # The root exports `DaytonaV2Client` / `AsyncDaytonaV2Client` as stand-ins
    # for the real classes an annotation resolves to, and serves the v0 ones
    # lazily outside `__all__`: none is reported unless its export is withheld.
    probe = _probe_class(
        "Probe",
        "daytona._client",
        {
            "v0": "DaytonaV0Client",
            "async_v0": "AsyncDaytonaV0Client",
            "v2": "DaytonaV2Client",
            "async_v2": "AsyncDaytonaV2Client",
        },
    )
    assert _unexported_names_on_the_public_surface([*_entry_point_exports(), {"Probe": probe}]) == set()
    entry_points = [*_withholding("DaytonaV2Client", daytona), {"Probe": probe}]
    assert _unexported_names_on_the_public_surface(entry_points) == {"Probe.v2: DaytonaV2Client"}


def test_the_v0_client_exemption_covers_only_the_root_stand_ins() -> None:
    impostor = type("DaytonaV0Client", (), {"__module__": "daytona.v2.probe"})
    probe = _probe_class("Probe", "daytona.v2.types", {"client": "object"})
    probe.client.__annotations__ = {"return": impostor}  # type: ignore[attr-defined]
    entry_points = [*_entry_point_exports(), {"Probe": probe}]
    assert _unexported_names_on_the_public_surface(entry_points) == {"Probe.client: DaytonaV0Client"}


def test_the_exported_names_guard_checks_each_entry_point_on_its_own() -> None:
    # `daytona.v2` and `daytona` both export a `DaytonaError`, as different
    # classes: an annotation is accepted when its own module's class is exported.
    from daytona import _errors
    from daytona.v2 import errors

    assert v2.DaytonaError is errors.DaytonaError
    assert daytona.DaytonaError is _errors.DaytonaError
    assert v2.DaytonaError is not daytona.DaytonaError
    probes = {
        "V2Probe": _probe_class("V2Probe", "daytona.v2.errors", {"last_error": "DaytonaError"}),
        "RootProbe": _probe_class("RootProbe", "daytona._errors", {"last_error": "DaytonaError"}),
    }

    def walk(*withheld_from: types.ModuleType) -> set[str]:
        return _unexported_names_on_the_public_surface(
            [*_withholding("DaytonaError", *withheld_from), probes]
        )

    assert walk() == set()
    assert walk(v2) == {"V2Probe.last_error: DaytonaError"}
    assert walk(daytona) == {"RootProbe.last_error: DaytonaError"}
