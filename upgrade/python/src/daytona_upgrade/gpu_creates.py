# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Prove that a create call asks for GPUs, and render its GPU arguments for v2."""

from __future__ import annotations

import ast
import json
import re
import sys
from collections.abc import Callable, Iterable, Iterator
from dataclasses import dataclass

from .dockerfile_images import parameters_argument, v0_member
from .models import GpuResources, Mapping
from .optional_arguments import marker_positions

# The largest integer a JavaScript number holds exactly, so both tools
# normalise the same literals.
_MAX_SAFE_INTEGER = 2**53 - 1


@dataclass(frozen=True)
class GpuCreate:
    """A create's GPU arguments as v2 takes them, by their 0.x resources
    names, and the notes on what the rendering changed."""

    arguments: dict[str, str]
    notes: tuple[str, ...]


def gpu_create(
    node: ast.Call,
    parameters: str | None,
    form: str | None,
    mapping: Mapping,
    infer: Callable[[ast.AST], str],
    segment: Callable[[ast.expr], str | None],
) -> GpuCreate | None:
    """The GPU arguments of a create whose parameters are an inline
    construction of the 0.x ``parameters`` class with an inline 0.x resources
    construction that sets a GPU count or type, or ``None``. A numeric
    literal count of 0 (``0``, ``0.0``, ``-0``) asks for none, as in 0.x, and
    keeps the ordinary form; a count that is not a numeric literal may be 0
    at run time, so it is passed as written with a note. A ``**`` or ``*``
    argument could replace a field, so either defeats the proof."""
    gpu = mapping.gpu
    if gpu is None or parameters is None or form is None:
        return None
    params = parameters_argument(node)
    if (
        not isinstance(params, ast.Call)
        or not v0_member(infer(params.func), parameters, mapping)
        or any(keyword.arg is None for keyword in params.keywords)
    ):
        return None
    values = [
        keyword.value for keyword in params.keywords if keyword.arg == gpu.parameter
    ]
    if len(values) != 1:
        return None
    resources = values[0]
    if (
        not isinstance(resources, ast.Call)
        or not any(
            v0_member(infer(resources.func), name, mapping) for name in gpu.resources
        )
        or any(keyword.arg is None for keyword in resources.keywords)
        or any(isinstance(argument, ast.Starred) for argument in resources.args)
    ):
        return None
    positions = marker_positions(form)
    count = _argument(resources, gpu.count, positions)
    kind = _argument(resources, gpu.type, positions)
    if count is not None and _is_none(count):
        count = None
    if kind is not None and _is_none(kind):
        kind = None
    # A numeric literal count decides (0 asks for none, as in 0.x); any other
    # count may be 0 at run time, so the GPU form gets a note saying so.
    number = None if count is None else _number(count)
    if (count is None and kind is None) or number == 0:
        return None
    arguments: dict[str, str] = {}
    notes: list[str] = []
    if count is not None:
        # An integral literal is written as the integer v2 takes (1.0 and
        # 1e0 are 1), as TypeScript writes it.
        arguments[gpu.count] = (
            str(int(number))
            if number is not None
            and abs(number) <= _MAX_SAFE_INTEGER
            and float(number).is_integer()
            else segment(count) or gpu.count
        )
    if kind is not None:
        rendered = _GpuTypes(mapping, gpu, infer, segment)
        arguments[gpu.type] = rendered.expression(kind)
        notes.extend(
            _fill(gpu.unnamed, name=name, value=_quoted(value))
            for name, value in rendered.unnamed.items()
        )
        if rendered.as_written:
            notes.append(gpu.as_written)
        notes.extend(_fill(gpu.type_invalid, value=value) for value in rendered.invalid)
    # A literal other than a number (True, "2") is no count v2 takes, as is a
    # numeric literal v2 refuses; any other expression may be 0 at run time.
    if count is not None and (
        (number is None and isinstance(count, ast.Constant))
        or (number is not None and not _takes_count(number))
    ):
        notes.append(_fill(gpu.count_invalid, count=segment(count) or gpu.count))
    elif count is not None and number is None:
        notes.append(gpu.count_as_written)
    return GpuCreate(arguments, tuple(notes))


def _takes_count(number: int | float) -> bool:
    """Whether v2 takes a literal count: a whole number of at least 1 that
    a double holds exactly (TypeScript reads the literal as one)."""
    return 1 <= number <= _MAX_SAFE_INTEGER and float(number).is_integer()


def loads_sdk(
    found: bool,
    nodes: Iterable[ast.AST],
    mapping: Mapping,
    infer: Callable[[ast.expr], str],
) -> bool:
    """Whether a module uses the SDK: it imports it (``found``), or loads it at
    run time with ``importlib.import_module("daytona")`` or the builtin
    ``__import__("daytona")``, as the TypeScript tool counts ``require`` and
    ``import()``."""
    if found:
        return True
    walked = list(nodes)
    parents: dict[ast.AST, ast.AST] = {}
    for node in walked:
        for child in ast.iter_child_nodes(node):
            parents[child] = node
    scoped = (ast.FunctionDef, ast.AsyncFunctionDef, ast.Lambda, ast.ClassDef)

    def scope(node: ast.AST) -> ast.AST | None:
        """The function, lambda or class whose scope ``node`` is in (``None``
        for the module)."""
        parent = parents.get(node)
        while parent is not None and not isinstance(parent, scoped):
            parent = parents.get(parent)
        return parent

    def binds(node: ast.AST) -> bool:
        return (
            (
                isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef))
                and node.name == "__import__"
            )
            or (
                isinstance(node, ast.Name)
                and node.id == "__import__"
                and isinstance(node.ctx, ast.Store)
            )
            or (
                isinstance(node, ast.alias)
                and (node.asname or node.name) == "__import__"
            )
            or (isinstance(node, ast.arg) and node.arg == "__import__")
        )

    binding_scopes = {scope(node) for node in walked if binds(node)}

    def shadowed(call: ast.AST) -> bool:
        """Whether a binding of ``__import__`` is visible where ``call`` is:
        in its own scope, an enclosing function's or the module's (a class
        body's names are not visible inside its methods)."""
        current = scope(call)
        first = True
        while True:
            if current in binding_scopes and (
                first or not isinstance(current, ast.ClassDef)
            ):
                return True
            if current is None:
                return False
            current, first = scope(current), False

    for node in walked:
        if not isinstance(node, ast.Call) or not node.args:
            continue
        loader = infer(node.func) == "call:importlib.import_module" or (
            isinstance(node.func, ast.Name)
            and node.func.id == "__import__"
            and not shadowed(node)
        )
        module = node.args[0]
        if (
            loader
            and isinstance(module, ast.Constant)
            and isinstance(module.value, str)
            and module.value.split(".")[0] in mapping.modules
        ):
            return True
    return False


def gpu_type_comparisons(
    nodes: Iterable[ast.AST], mapping: Mapping, infer: Callable[[ast.expr], str]
) -> Iterator[tuple[ast.expr, str]]:
    """Each ``==`` / ``!=`` comparison among ``nodes`` (a module's, already
    walked) of an uppercase 0.x GPU type name with a read of a ``gpu_type``
    field (see ``_reads_type_field``), and each ``case`` of that name in a
    ``match`` on such a read, with the message for it."""
    gpu = mapping.gpu
    if gpu is None:
        return
    names = set(gpu.v0_types.values())

    def message(value: str) -> str:
        return _fill(
            gpu.comparison, literal=_quoted(value), lower=_quoted(value.lower())
        )

    found: list[tuple[ast.expr, str]] = []
    for node in nodes:
        if isinstance(node, ast.Compare):
            operands = [node.left, *node.comparators]
            for index, operator in enumerate(node.ops):
                if not isinstance(operator, (ast.Eq, ast.NotEq)):
                    continue
                pair = operands[index : index + 2]
                for literal, other in (pair, pair[::-1]):
                    if (
                        isinstance(literal, ast.Constant)
                        and isinstance(literal.value, str)
                        and literal.value in names
                        and _reads_type_field(other, gpu.type, infer)
                    ):
                        found.append((node, message(literal.value)))
        else:
            for value in _match_case_values(node, gpu.type, infer):
                if isinstance(value.value, str) and value.value in names:
                    found.append((value, message(value.value)))
    yield from sorted(found, key=lambda pair: (pair[0].lineno, pair[0].col_offset))


def _match_case_values(
    node: ast.AST, field: str, infer: Callable[[ast.expr], str]
) -> Iterator[ast.Constant]:
    """The literal values the ``case`` patterns of ``node`` compare with,
    when it is a ``match`` on a read of ``field``. ``match`` exists from
    Python 3.10; the tool also runs on 3.9, which has no such node."""
    if sys.version_info < (3, 10):
        return
    if isinstance(node, ast.Match) and _reads_type_field(node.subject, field, infer):
        for case in node.cases:
            yield from _case_values(case.pattern)


def _case_values(pattern: ast.AST) -> Iterator[ast.Constant]:
    """The literal values a ``case`` pattern compares with, through ``|``."""
    if sys.version_info < (3, 10):
        return
    if isinstance(pattern, ast.MatchValue) and isinstance(pattern.value, ast.Constant):
        yield pattern.value
    elif isinstance(pattern, ast.MatchOr):
        for option in pattern.patterns:
            yield from _case_values(option)
    elif isinstance(pattern, ast.MatchAs) and pattern.pattern is not None:
        yield from _case_values(pattern.pattern)


def _reads_type_field(
    node: ast.expr, field: str, infer: Callable[[ast.expr], str]
) -> bool:
    """Whether ``node`` reads the ``field`` attribute (or its ``.value``), by
    name or through the builtin ``getattr`` with a literal name (and an
    optional default), as TypeScript reads a property or an element by a
    literal key. A subscript is a mapping's item, not a 0.x sandbox's field,
    so it is not counted."""
    if isinstance(node, ast.Attribute) and node.attr == "value":
        node = node.value
    if isinstance(node, ast.Attribute):
        return node.attr == field
    return (
        isinstance(node, ast.Call)
        and infer(node.func) == "call:builtins.getattr"
        and len(node.args) in (2, 3)
        and not node.keywords
        and isinstance(node.args[1], ast.Constant)
        and node.args[1].value == field
    )


def gpu_type_reads(
    nodes: Iterable[ast.AST],
    mapping: Mapping,
    infer: Callable[[ast.expr], str],
    converted: Callable[[ast.expr], bool],
) -> Iterator[tuple[ast.Attribute | ast.Subscript, str]]:
    """Each read of a 0.x ``GpuType`` member among ``nodes`` that is not part
    of a create the tool converted, and the message for it: its value is the
    uppercase 0.x name, which v2 does not take."""
    gpu = mapping.gpu
    if gpu is None:
        return
    reads = (
        (node, name)
        for node in nodes
        if isinstance(node, (ast.Attribute, ast.Subscript))
        and (name := v0_gpu_member(node, gpu, mapping, infer)) is not None
    )
    for node, name in sorted(
        reads, key=lambda read: (read[0].lineno, read[0].col_offset)
    ):
        if converted(node):
            continue
        v0 = gpu.v0_types[name]
        template = gpu.member_read if name in gpu.v2_types else gpu.unnamed_read
        yield (
            node,
            _fill(
                template,
                name=name,
                v0=_quoted(v0),
                value=_quoted(gpu.v2_types.get(name, v0.lower())),
            ),
        )


def v0_gpu_member(
    node: ast.expr,
    gpu: GpuResources,
    mapping: Mapping,
    infer: Callable[[ast.expr], str],
) -> str | None:
    """The 0.x ``GpuType`` member ``node`` reads, by attribute
    (``GpuType.H100``) or by name (``GpuType["H100"]``), or ``None``."""
    if isinstance(node, ast.Attribute) and isinstance(node.ctx, ast.Load):
        name, kind = node.attr, infer(node)
    elif (
        isinstance(node, ast.Subscript)
        and isinstance(node.ctx, ast.Load)
        and isinstance(node.slice, ast.Constant)
        and isinstance(node.slice.value, str)
    ):
        name = node.slice.value
        kind = infer(node.value) + "." + name
    else:
        return None
    if name in gpu.v0_types and v0_member(kind, gpu.gpu_type + "." + name, mapping):
        return name
    return None


class _GpuTypes:
    """Renders a 0.x GPU type expression as v2 takes it: the lowercase type
    name, whatever ``GpuType`` the file imports (a 0.x member's value is
    uppercase)."""

    def __init__(
        self,
        mapping: Mapping,
        gpu: GpuResources,
        infer: Callable[[ast.AST], str],
        segment: Callable[[ast.expr], str | None],
    ) -> None:
        self.mapping = mapping
        self.gpu = gpu
        self.infer = infer
        self.segment = segment
        self.unnamed: dict[str, str] = {}
        self.invalid: list[str] = []
        self.as_written = False

    def expression(self, node: ast.expr) -> str:
        if isinstance(node, (ast.List, ast.Tuple)) and not any(
            isinstance(element, ast.Starred) for element in node.elts
        ):
            return "[" + ", ".join(self.one(element) for element in node.elts) + "]"
        return self.one(node)

    def one(self, node: ast.expr) -> str:
        member = self.member(node)
        if member is not None:
            if member in self.gpu.v2_types:
                return _quoted(self.gpu.v2_types[member])
            value = self.gpu.v0_types[member].lower()
            self.unnamed.setdefault(member, value)
            return _quoted(value)
        if isinstance(node, ast.Constant) and isinstance(node.value, str):
            # A name either major knows is written as v2 spells it (lowercase);
            # any other name is sent unchanged by create_gpu, as by 0.x, so it
            # is kept as written.
            lower = node.value.lower()
            if lower in self.gpu.v2_types.values():
                return _quoted(lower)
            member = next(
                (
                    member
                    for member, wire in self.gpu.v0_types.items()
                    if wire.lower() == lower
                ),
                None,
            )
            value = node.value if member is None else lower
            self.unnamed.setdefault(member or node.value, value)
            return _quoted(value)
        text = self.segment(node) or self.gpu.type
        if (isinstance(node, ast.Constant) and not isinstance(node.value, str)) or (
            _number(node) is not None
        ):
            # A literal that is not a string (a number, a boolean, None) is
            # no type name: v2 refuses it before sending.
            if text not in self.invalid:
                self.invalid.append(text)
            return text
        self.as_written = True
        return text

    def member(self, node: ast.expr) -> str | None:
        """The 0.x GpuType member ``node`` provably is."""
        return v0_gpu_member(node, self.gpu, self.mapping, self.infer)


def _argument(call: ast.Call, name: str, positions: dict[str, int]) -> ast.expr | None:
    for keyword in call.keywords:
        if keyword.arg == name:
            return keyword.value
    position = positions.get(name)
    if position is not None and position < len(call.args):
        return call.args[position]
    return None


def _is_none(node: ast.expr) -> bool:
    return isinstance(node, ast.Constant) and node.value is None


def _number(node: ast.expr) -> int | float | None:
    """The value of a numeric literal, signed or not, as TypeScript reads
    one: ``0``, ``0.0``, ``-0`` and ``+0`` are all 0."""
    if isinstance(node, ast.UnaryOp) and isinstance(node.op, (ast.UAdd, ast.USub)):
        value = _number(node.operand)
        return (
            None
            if value is None
            else -value
            if isinstance(node.op, ast.USub)
            else value
        )
    if isinstance(node, ast.Constant):
        value = node.value
        if type(value) is int or type(value) is float:
            return value
    return None


def _fill(template: str, **values: str) -> str:
    """``template`` with each ``{name}`` of ``values`` replaced in one pass,
    so a value that holds another placeholder stays as written."""
    return re.sub(
        r"\{(\w+)\}",
        lambda match: values.get(match.group(1), match.group(0)),
        template,
    )


def _quoted(value: str) -> str:
    return json.dumps(value)
