# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Both migration tools report the same GPU suggestions for the same 0.x
code: upgrade/mapping/gpu-parity-cases.json holds the cases both suites run."""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path
from typing import Any, cast

import pytest

from daytona_upgrade.flow import SourceContext, build_index
from daytona_upgrade.models import TransformOptions, load_mapping
from daytona_upgrade.transform import transform_source

CASES: list[dict[str, Any]] = json.loads(
    (Path(__file__).parents[2] / "mapping/gpu-parity-cases.json").read_text()
)["cases"]
HEADER = (
    "from daytona import CreateSandboxFromImageParams, Daytona, GpuType, Image, Resources\n"
    "import daytona as sdk\n"
    "client = Daytona()\n"
)


def fill(template: str, **values: str) -> str:
    return re.sub(
        r"\{(\w+)\}",
        lambda match: values.get(match.group(1), match.group(0)),
        template,
    )


def py(text: object) -> str:
    """A case text, or its Python side when it differs by language."""
    if isinstance(text, dict):
        return str(cast("dict[str, object]", text)["py"])
    return str(text)


def expected(case: dict[str, Any]) -> list[str]:
    mapping = load_mapping()
    gpu = mapping.gpu
    assert gpu is not None
    entry = next(s for s in mapping.suggestions if s.id == "client.create")
    found: list[str] = []
    for outcome in case["expect"]:
        if "comparison" in outcome:
            name = outcome["comparison"]
            found.append(
                fill(
                    gpu.comparison,
                    literal=json.dumps(name),
                    lower=json.dumps(name.lower()),
                )
            )
        elif "read" in outcome:
            name = outcome["read"]
            v0 = gpu.v0_types[name]
            template = gpu.member_read if name in gpu.v2_types else gpu.unnamed_read
            found.append(
                fill(
                    template,
                    name=name,
                    v0=json.dumps(v0),
                    value=json.dumps(gpu.v2_types.get(name, v0.lower())),
                )
            )
        elif outcome["create"] == "plain":
            found.append("create: client.v2.create(image, region=region)")
        else:
            arguments = ""
            if "type" in outcome:
                kind = outcome["type"]
                arguments += ", gpu_type=" + (
                    py(kind["asWritten"])
                    if isinstance(kind, dict)
                    else "[" + ", ".join(json.dumps(item) for item in kind) + "]"
                    if isinstance(kind, list)
                    else json.dumps(kind)
                )
            if "count" in outcome:
                count = outcome["count"]
                arguments += ", gpu_count=" + (
                    count["py"] if isinstance(count, dict) else count
                )
            notes = list(entry.gpu_notes or ())
            if "dockerfile" in outcome["notes"]:
                notes.extend(entry.gpu_dockerfile_notes or ())
            notes = [note.replace("{client}", "client") for note in notes]
            for note in outcome["notes"]:
                if isinstance(note, dict) and "countInvalid" in note:
                    notes.append(
                        fill(gpu.count_invalid, count=py(note["countInvalid"]))
                    )
                elif isinstance(note, dict) and "typeInvalid" in note:
                    notes.append(fill(gpu.type_invalid, value=py(note["typeInvalid"])))
                elif isinstance(note, dict):
                    notes.append(
                        fill(
                            gpu.unnamed,
                            name=note["unnamed"],
                            value=json.dumps(note["value"]),
                        )
                    )
                elif note == "asWritten":
                    notes.append(gpu.as_written)
                elif note == "countAsWritten":
                    notes.append(gpu.count_as_written)
                elif note != "dockerfile":
                    raise ValueError(f"{case['name']}: unknown note {note}")
            found.append(
                f"create: client.v2.create_gpu(image, region=region{arguments}) "
                + json.dumps(notes)
            )
    return sorted(found)


def reported(case: dict[str, Any]) -> list[str]:
    source = (HEADER if case.get("sdk", True) else "") + case["py"] + "\n"
    mapping = load_mapping()
    result = transform_source(
        source,
        TransformOptions(mapping, "suggest-v2"),  # pyright: ignore[reportArgumentType]
        SourceContext("app.py", "app", build_index({"app": source}, mapping)),
    )
    # Every item counts: one the case does not expect fails it.
    found: list[str] = []
    for item in result.items:
        suggestion = item.get("suggestion")
        if item["kind"] != "suggestion":
            found.append(f"{item['kind']}: {item['message']}")
        elif suggestion is None:
            found.append(item["message"])
        elif suggestion["id"] == "client.create":
            text = "create: " + str(suggestion["v2"])
            if "create_gpu" in text:
                text += " " + json.dumps(suggestion["notes"])
            found.append(text)
        else:
            found.append(f"{suggestion['id']}: {suggestion['v2']}")
    return sorted(found)


@pytest.mark.parametrize("case", CASES, ids=[case["name"] for case in CASES])
def test_the_python_tool_reports_each_shared_gpu_case_as_the_typescript_tool(
    case: dict[str, Any],
) -> None:
    # Given one 0.x statement of the shared cases, in syntax this Python parses.
    minimum = tuple(int(part) for part in case.get("python", "3.9").split("."))
    if sys.version_info < minimum:
        pytest.skip(f"needs Python {case['python']}")
    # When the Python tool suggests v2 for it.
    # Then it reports exactly what the case expects of both tools.
    assert reported(case) == expected(case)
