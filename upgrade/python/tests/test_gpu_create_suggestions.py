# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""A create whose resources ask for GPUs gets the create_gpu form, and a
comparison with an uppercase 0.x GPU type name gets a suggestion."""

from __future__ import annotations

import pytest

from daytona_upgrade.flow import SourceContext, build_index
from daytona_upgrade.models import Item, TransformOptions, load_mapping
from daytona_upgrade.transform import transform_source

HEADER = (
    "from daytona import CreateSandboxFromImageParams, CreateSandboxResources, "
    "CreateSandboxFromSnapshotParams, Daytona, GpuType, Resources\n"
    "import daytona as sdk\n"
    "from resources import Resources as Other\n"
    "client = Daytona()\n"
)
UNNAMED = (
    "v2 GpuType does not name {name}: the suggestion passes the type name {value}, "
    "which create_gpu sends unchanged; the API answers 400 naming the valid types "
    "if it does not offer it"
)
COUNT_AS_WRITTEN = (
    "gpu_count is passed as written: if it can be 0, that create asked for no GPUs "
    "in 0.x, so keep create() for that case (the API refuses a gpu_count below 1)"
)
AS_WRITTEN = (
    'gpu_type is passed as written, but v2 GPU type names are lowercase ("h100", not "H100"): '
    "lower-case a 0.x GpuType or an uppercase type name (gpu_type.lower(), or each item of a list)"
)


def run(source: str, mode: str = "suggest-v2") -> tuple[str, list[Item]]:
    mapping = load_mapping()
    result = transform_source(
        source,
        TransformOptions(mapping, mode),  # pyright: ignore[reportArgumentType]
        SourceContext("app.py", "app", build_index({"app": source}, mapping)),
    )
    return result.source, list(result.items)


def creates(source: str) -> list[tuple[str | None, list[str]]]:
    _, items = run(HEADER + source)
    return [
        (item["suggestion"]["v2"], item["suggestion"]["notes"])
        for item in items
        if "suggestion" in item and item["suggestion"]["id"] == "client.create"
    ]


def test_a_gpu_create_gets_create_gpu_with_its_count_and_type_as_in_typescript() -> (
    None
):
    # Given 0.x creates whose resources ask for GPUs: a v2-named type, a list
    # mixing an unnamed member, an uppercase string and a v2 string, and
    # positional resources through the module.
    found = creates(
        'client.create(CreateSandboxFromImageParams(image="img", resources=Resources(cpu=4, gpu=2, gpu_type=GpuType.H100)))\n'
        'client.create(params=CreateSandboxFromImageParams(image="img", resources=CreateSandboxResources(gpu_type=[sdk.GpuType.B200, "RTX-4090", "h100"])))\n'
        'client.create(CreateSandboxFromImageParams(image="img", resources=sdk.Resources(1, 2, 3, 8, GpuType.MI355X)))\n'
    )
    # When / Then each gets the GPU create with its arguments, and an unnamed
    # type is passed as its lowercase name with a note.
    assert [form for form, _ in found] == [
        'client.v2.create_gpu(image, region=region, gpu_type="h100", gpu_count=2)',
        'client.v2.create_gpu(image, region=region, gpu_type=["b200", "rtx-4090", "h100"])',
        'client.v2.create_gpu(image, region=region, gpu_type="mi355x", gpu_count=8)',
    ]
    entry = next(s for s in load_mapping().suggestions if s.id == "client.create")
    assert found[0][1] == list(entry.gpu_notes or ())
    assert found[1][1][-2:] == [
        UNNAMED.format(name="B200", value='"b200"'),
        UNNAMED.format(name="RTX_4090", value='"rtx-4090"'),
    ]
    assert found[2][1][-1] == UNNAMED.format(name="MI355X", value='"mi355x"')


def test_a_type_the_tool_cannot_read_is_passed_as_written_with_a_note() -> None:
    # Given a GPU create whose count and type are variables.
    found = creates(
        'client.create(CreateSandboxFromImageParams(image="img", resources=Resources(gpu=count, gpu_type=kind)))\n'
    )
    # Then both are passed as written, and the notes ask for lowercase names
    # and say a count of 0 keeps create().
    assert found[0][0] == (
        "client.v2.create_gpu(image, region=region, gpu_type=kind, gpu_count=count)"
    )
    assert found[0][1][-2:] == [AS_WRITTEN, COUNT_AS_WRITTEN]


def test_the_gpu_create_is_proven_after_the_default_pass_moved_it_to_v0() -> None:
    # Given upgraded source: the root client and the v0 classes.
    _, items = run(
        "from daytona import Daytona\n"
        "from daytona.v0 import CreateSandboxFromImageParams, GpuType, Resources\n"
        "client = Daytona()\n"
        'client.v0.create(CreateSandboxFromImageParams(image="img", resources=Resources(gpu_type=GpuType.H200)))\n'
    )
    # Then the GPU create is suggested.
    assert [
        (item["kind"], item["suggestion"]["v2"] if "suggestion" in item else None)
        for item in items
    ] == [("suggestion", 'client.v2.create_gpu(image, region=region, gpu_type="h200")')]


@pytest.mark.parametrize(
    "call",
    [
        'client.create(CreateSandboxFromImageParams(image="img", resources=Resources(cpu=2, gpu=0, gpu_type=GpuType.H100)))',
        'client.create(CreateSandboxFromImageParams(image="img", resources=Resources(cpu=2, gpu=None)))',
        'client.create(CreateSandboxFromImageParams(image="img", resources=Resources(gpu_type=None)))',
        'client.create(CreateSandboxFromImageParams(image="img", resources=Resources(gpu=1, **rest)))',
        'client.create(CreateSandboxFromImageParams(image="img", resources=Resources(*sizes, gpu_type=GpuType.H100)))',
        'client.create(CreateSandboxFromImageParams(image="img", resources=Resources(gpu=1), **rest))',
        'client.create(CreateSandboxFromImageParams(image="img", resources=resources))',
        'client.create(CreateSandboxFromImageParams(image="img", resources=Other(gpu=1)))',
        'client.create(CreateSandboxFromSnapshotParams(snapshot="s", resources=Resources(gpu=1)))',
    ],
    ids=[
        "a count of 0",
        "no count and no type",
        "no type",
        "a ** that may replace a field",
        "a * that may shift the fields",
        "a ** on the parameters",
        "resources bound to a name",
        "another package's Resources",
        "the snapshot parameters class",
    ],
)
def test_resources_that_do_not_provably_ask_for_gpus_keep_the_ordinary_form(
    call: str,
) -> None:
    # Given a create whose resources do not provably ask for GPUs.
    found = creates(call + "\n")
    # Then its row keeps the ordinary form.
    assert [form for form, _ in found] == ["client.v2.create(image, region=region)"]


def test_a_comparison_with_an_uppercase_gpu_type_name_gets_a_suggestion_as_in_typescript() -> (
    None
):
    # Given comparisons with 0.x type names, of gpu_type field reads (or
    # their .value) and of other operands.
    source, items = run(
        HEADER + "sandbox = client.create()\n"
        'if sandbox.gpu_type == "H100" or "RTX-4090" != sandbox.gpu_type.value or sdk.GpuType.RTX_4090:\n'
        "    pass\n"
        'same = sandbox.gpu_type == "H100"\n'
        'other = gpu_name == "H100" or sandbox.gpu_type == "h100" or sandbox.gpu_type < "H100" or "B200" == sdk.GpuType.B200\n'
    )
    # When / Then the two comparisons of a type field with an uppercase name
    # get one comment line each on their statement, the 0.x member reads get
    # their own, and nothing else is flagged.
    messages = [item["message"] for item in items if "suggestion" not in item]
    expected = (
        'v2 GPU type names are lowercase (GpuType.H100 == "h100"): this comparison '
        "with {literal} does not match a v2 GPU type; compare with {lower}"
    )
    assert messages == [
        expected.format(literal='"H100"', lower='"h100"'),
        expected.format(literal='"RTX-4090"', lower='"rtx-4090"'),
        expected.format(literal='"H100"', lower='"h100"'),
        "v2 GpuType does not name RTX_4090: when this value moves to v2, use the "
        'type name "rtx-4090", which create_gpu sends unchanged',
        "v2 GpuType does not name B200: when this value moves to v2, use the "
        'type name "b200", which create_gpu sends unchanged',
    ]
    lines = source.splitlines()
    flagged = lines.index(
        'if sandbox.gpu_type == "H100" or "RTX-4090" != sandbox.gpu_type.value or sdk.GpuType.RTX_4090:'
    )
    assert lines[flagged - 3 : flagged] == [
        "# daytona-v2: " + messages[0],
        "# daytona-v2: " + messages[1],
        "# daytona-v2: " + messages[3],
    ]
    assert (
        lines[lines.index('same = sandbox.gpu_type == "H100"') - 1]
        == "# daytona-v2: " + messages[0]
    )


def test_a_read_of_a_v0_gpu_type_member_gets_a_suggestion_as_in_typescript() -> None:
    # Given 0.x GpuType reads outside a converted create: a list, a
    # comparison with a member, and a create that keeps the ordinary form.
    _, items = run(
        HEADER + "preferred = [GpuType.H100, sdk.GpuType.B200]\n"
        "box = client.create()\n"
        "same = box.gpu_type == GpuType.H100\n"
        'cpu = client.create(CreateSandboxFromImageParams(image="img", resources=Resources(gpu=0, gpu_type=GpuType.H100)))\n'
        'gpu = client.create(CreateSandboxFromImageParams(image="img", resources=Resources(gpu_type=GpuType.B200)))\n'
        "other = Other.H100\n"
    )
    # Then each read outside the converted create gets the lowercase name.
    named = (
        'the 0.x GpuType.H100 is "H100" and v2 GPU type names are lowercase: when '
        'this value moves to v2, use "h100" (or GpuType.H100 from daytona.v2)'
    )
    unnamed = (
        "v2 GpuType does not name B200: when this value moves to v2, use the type "
        'name "b200", which create_gpu sends unchanged'
    )
    # (Every report without a v2 call form counts, not only GPU ones.)
    reads = [
        (item["line"], item["kind"], item["message"])
        for item in items
        if "suggestion" not in item
    ]
    assert reads == [
        (5, "suggestion", named),
        (5, "suggestion", unnamed),
        (7, "suggestion", named),
        (8, "suggestion", named),
    ]


def test_the_default_pass_adds_no_gpu_guidance() -> None:
    # Given a GPU create and a comparison, upgraded without --suggest-v2.
    source, items = run(
        HEADER
        + 'box = client.create(CreateSandboxFromImageParams(image="img", resources=Resources(gpu=1)))\n'
        'flag = box.gpu_type == "H100"\n',
        mode="upgrade",
    )
    # Then nothing mentions v2 GPU types; the code stays on v0.
    assert "create_gpu" not in source and "lowercase" not in source
    assert not any("lowercase" in item["message"] for item in items)


def test_a_comparison_in_a_file_that_does_not_import_the_sdk_gets_no_suggestion() -> (
    None
):
    # Given a file that names Daytona only in a comment and compares a
    # gpu_type field with an uppercase name.
    _, items = run('# Runs on a Daytona node.\nflag = node.gpu_type == "H100"\n')
    # Then nothing is suggested, as in TypeScript.
    assert items == []


def test_a_gpu_type_read_keeps_every_line_of_other_suggestions_on_its_statement() -> (
    None
):
    # Given one statement with two git calls (whose suggestions share lines)
    # and a 0.x GpuType read.
    source, _ = run(
        HEADER + 'sandbox = client.get("id")\n'
        'results = [sandbox.git.pull("/repo"), sandbox.git.push("/repo"), GpuType.H100]\n'
    )
    lines = source.splitlines()
    statement = next(
        index for index, line in enumerate(lines) if line.startswith("results = ")
    )
    comments: list[str] = []
    for line in reversed(lines[:statement]):
        if not line.startswith("# daytona-v2:"):
            break
        comments.insert(0, line)
    # Then both git suggestions keep their docs line, and the GpuType note is
    # written once, as in TypeScript.
    assert sum(line.startswith("# daytona-v2:   docs:") for line in comments) == 2
    assert sum('use "h100"' in line for line in comments) == 1


def test_a_mapping_item_named_gpu_type_is_not_a_type_field() -> None:
    # Given a comparison of a mapping's "gpu_type" item with an uppercase name
    # (a 0.x sandbox is not subscriptable, so this is other data).
    _, items = run(HEADER + 'flag = row["gpu_type"] == "H100"\n')
    # Then nothing is reported at all.
    assert items == []


def test_a_local_function_named_getattr_is_not_a_field_read() -> None:
    # Given a comparison through a module's own getattr function.
    _, items = run(
        HEADER + "def getattr(row, name):\n"
        "    return row[name]\n"
        'flag = getattr(row, "gpu_type") == "H100"\n'
    )
    # Then nothing is reported at all: it is not the builtin.
    assert items == []


def test_a_run_time_load_of_the_sdk_counts_as_an_import_as_in_typescript() -> None:
    # Given files that load the SDK with __import__ (as TypeScript loads it
    # with require), and one whose __import__ is a local function.
    loaded, _ = run(
        'box = __import__("daytona").Daytona().get("id")\nflag = box.gpu_type == "H100"\n'
    )
    _, shadowed = run(
        "def __import__(name):\n"
        "    return name\n"
        '__import__("daytona")\n'
        'flag = box.gpu_type == "H100"\n'
    )
    # Then the comparison is flagged only where the builtin loads the SDK.
    assert (
        '# daytona-v2: v2 GPU type names are lowercase (GpuType.H100 == "h100"): this comparison with "H100" does not match a v2 GPU type; compare with "h100"'
        in loaded.splitlines()
    )
    assert shadowed == []


def test_an_import_binding_shadows_only_where_it_is_visible() -> None:
    # Given a module-level __import__ load next to a function whose parameter
    # is named __import__, and a function that binds __import__ locally.
    unrelated, _ = run(
        "def wrap(__import__):\n"
        "    return __import__\n"
        'box = __import__("daytona").Daytona().get("id")\n'
        'flag = box.gpu_type == "H100"\n'
    )
    _, local = run(
        "def load(__import__):\n"
        '    return __import__("daytona")\n'
        'flag = box.gpu_type == "H100"\n'
    )
    # Then the parameter only shadows the builtin inside its own function.
    assert any("compare with \"h100\"" in line for line in unrelated.splitlines())
    assert local == []
