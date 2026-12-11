# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Prove that a create call asks for GPUs, and render its GPU arguments for v2."""

from __future__ import annotations

import ast
import json
import re
from collections.abc import Callable, Iterable, Iterator
from dataclasses import dataclass

from .dockerfile_images import parameters_argument, v0_member
from .models import GpuResources, Mapping
from .optional_arguments import marker_positions

_GPU = re.compile("gpu", re.IGNORECASE)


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
    construction that asks for GPUs, or ``None``: a count other than 0, or
    a type with no count (an explicit count of 0 asks for none, as in 0.x).
    A ``**`` or ``*`` argument could replace a field, so either defeats the
    proof."""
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
    asks = (
        not _is_zero(count)
        if count is not None and not _is_none(count)
        else kind is not None and not _is_none(kind)
    )
    if not asks:
        return None
    arguments: dict[str, str] = {}
    notes: list[str] = []
    if count is not None and not _is_none(count):
        arguments[gpu.count] = segment(count) or gpu.count
    if kind is not None and not _is_none(kind):
        rendered = _GpuTypes(mapping, gpu, infer, segment)
        arguments[gpu.type] = rendered.expression(kind)
        notes.extend(
            gpu.unnamed.replace("{name}", name).replace("{value}", _quoted(value))
            for name, value in rendered.unnamed.items()
        )
        if rendered.as_written:
            notes.append(gpu.as_written)
    return GpuCreate(arguments, tuple(notes))


def gpu_type_comparisons(
    nodes: Iterable[ast.AST],
    mapping: Mapping,
    segment: Callable[[ast.expr], str | None],
) -> Iterator[tuple[ast.Compare, str]]:
    """Each ``==`` / ``!=`` comparison among ``nodes`` (a module's, already
    walked) of an uppercase 0.x GPU type name with an operand that names a
    GPU, and the message for it."""
    gpu = mapping.gpu
    if gpu is None:
        return
    names = set(gpu.v0_types.values())
    compares = (node for node in nodes if isinstance(node, ast.Compare))
    for node in sorted(compares, key=lambda node: (node.lineno, node.col_offset)):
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
                    and _GPU.search(segment(other) or "")
                ):
                    yield (
                        node,
                        gpu.comparison.replace(
                            "{literal}", _quoted(literal.value)
                        ).replace("{lower}", _quoted(literal.value.lower())),
                    )


def gpu_type_reads(
    nodes: Iterable[ast.AST],
    mapping: Mapping,
    infer: Callable[[ast.expr], str],
    converted: Callable[[ast.expr], bool],
) -> Iterator[tuple[ast.Attribute, str]]:
    """Each read of a 0.x ``GpuType`` member among ``nodes`` that is not part
    of a create the tool converted, and the message for it: its value is the
    uppercase 0.x name, which v2 does not take."""
    gpu = mapping.gpu
    if gpu is None:
        return
    reads = (
        node
        for node in nodes
        if isinstance(node, ast.Attribute)
        and isinstance(node.ctx, ast.Load)
        and node.attr in gpu.v0_types
    )
    for node in sorted(reads, key=lambda node: (node.lineno, node.col_offset)):
        if converted(node) or not v0_member(
            infer(node), gpu.gpu_type + "." + node.attr, mapping
        ):
            continue
        v0 = gpu.v0_types[node.attr]
        template = gpu.member_read if node.attr in gpu.v2_types else gpu.unnamed_read
        yield (
            node,
            template.replace("{name}", node.attr)
            .replace("{v0}", _quoted(v0))
            .replace("{value}", _quoted(gpu.v2_types.get(node.attr, v0.lower()))),
        )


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
            value = node.value.lower()
            if value not in self.gpu.v2_types.values():
                name = next(
                    (
                        member
                        for member, wire in self.gpu.v0_types.items()
                        if wire.lower() == value
                    ),
                    node.value,
                )
                self.unnamed.setdefault(name, value)
            return _quoted(value)
        self.as_written = True
        return self.segment(node) or self.gpu.type

    def member(self, node: ast.expr) -> str | None:
        """The 0.x GpuType member ``node`` provably is."""
        kind = self.infer(node)
        member = kind.rsplit(".", 1)[-1]
        if member in self.gpu.v0_types and v0_member(
            kind, self.gpu.gpu_type + "." + member, self.mapping
        ):
            return member
        return None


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


def _is_zero(node: ast.expr) -> bool:
    return (
        isinstance(node, ast.Constant) and type(node.value) is int and node.value == 0
    )


def _quoted(value: str) -> str:
    return json.dumps(value)
