# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Generated oneOf wrappers accept the wire value of each member when a parent
model validates them (keyword construction, ``model_validate``), not only
through ``from_dict``, and serialize it back unchanged."""

from __future__ import annotations

import importlib
import json
import pkgutil
from typing import Any, Dict, List, Tuple

import pytest
from pydantic import BaseModel, ValidationError

from daytona.v2._gen import api as api_models
from daytona.v2._gen import toolbox as toolbox_models
from daytona.v2._gen.api.models.create_gpu_sandbox_request import CreateGpuSandboxRequest
from daytona.v2._gen.api.models.create_image_request import CreateImageRequest
from daytona.v2._gen.api.models.create_macos_sandbox_request import CreateMacosSandboxRequest
from daytona.v2._gen.api.models.create_sandbox_request import CreateSandboxRequest
from daytona.v2._gen.api.models.image import Image
from daytona.v2._gen.api.models.image_source_value import ImageSourceValue
from daytona.v2._gen.api.models.image_source_value_one_of3 import ImageSourceValueOneOf3
from daytona.v2._gen.api.models.public_image_source import PublicImageSource
from daytona.v2._gen.api.models.public_image_source_one_of import PublicImageSourceOneOf
from daytona.v2._gen.api.models.sandbox_secret_attachment import SandboxSecretAttachment
from daytona.v2._gen.api.models.sandbox_secret_attachment_binding import SandboxSecretAttachmentBinding
from daytona.v2._gen.api.models.set_sandbox_secrets_request import SetSandboxSecretsRequest

ATTACHMENTS: List[Any] = ["TOKEN", {"name": "tenant-a-openai", "env": "OPENAI_API_KEY"}, {"name": "plain"}]


@pytest.mark.parametrize(
    ("model", "required"),
    [
        (CreateSandboxRequest, {}),
        (CreateMacosSandboxRequest, {"image": "macos-15"}),
        (SetSandboxSecretsRequest, {}),
    ],
    ids=lambda value: value.__name__ if isinstance(value, type) else "",
)
def test_secret_attachments_accept_names_and_bindings(model: type[Any], required: Dict[str, Any]) -> None:
    body = {**required, "secrets": ATTACHMENTS}
    for request in (model(**body), model.model_validate(body), model.from_dict(body)):
        assert request.to_dict()["secrets"] == ATTACHMENTS
        assert json.loads(request.to_json())["secrets"] == ATTACHMENTS


def test_an_explicit_null_env_is_kept() -> None:
    request = SetSandboxSecretsRequest.from_dict({"secrets": [{"name": "a", "env": None}]})
    assert request is not None
    assert request.to_dict()["secrets"] == [{"name": "a", "env": None}]


@pytest.mark.parametrize("value", [1, None, {"env": "X"}, {"name": 1}, b"TOKEN"], ids=repr)
def test_a_value_matching_no_member_is_refused(value: object) -> None:
    with pytest.raises(ValidationError):
        SetSandboxSecretsRequest(secrets=[value])


def test_wrapper_construction_keeps_working() -> None:
    assert SandboxSecretAttachment("TOKEN").to_dict() == "TOKEN"
    assert SandboxSecretAttachment(actual_instance="TOKEN").to_dict() == "TOKEN"
    assert SandboxSecretAttachment().to_dict() is None
    wrapped = SandboxSecretAttachment.from_dict({"name": "a", "env": "B"})
    assert SetSandboxSecretsRequest(secrets=[wrapped]).to_dict() == {"secrets": [{"name": "a", "env": "B"}]}


@pytest.mark.parametrize(
    "source",
    [{"type": "registry", "ref": "alpine:3"}, {"type": "named", "name": "base"}],
    ids=lambda s: s["type"],
)
def test_object_members_are_resolved_by_shape(source: Dict[str, Any]) -> None:
    assert CreateImageRequest(source=source).to_dict()["source"] == source
    assert CreateImageRequest.model_validate({"source": source}).to_dict()["source"] == source


_IMAGE: Dict[str, Any] = {
    "id": "img",
    "anonymous": False,
    "class": "linux",
    "created_at": "2026-01-01T00:00:00Z",
    "updated_at": "2026-01-01T00:00:00Z",
    "origin": "registry",
    "region_id": "region-a",
    "retention": "permanent",
    "status": "ready",
    "format_version": 2,
    "format_outdated": False,
    "region_ids": ["region-a"],
    "platform": False,
    "default": False,
    "deprecated": False,
}

# Every generated oneOf wrapper: a parent model and field that hold it, the
# parent's other required fields, and one wire value per member.
WIRE_VALUES: Dict[str, Tuple[type, str, Dict[str, Any], bool, List[Any]]] = {
    "GpuTypeSelector": (
        CreateGpuSandboxRequest,
        "gpu_type",
        {"image": "base", "gpu": 1},
        False,
        ["gb10", ["gb10", "h100"]],
    ),
    "SandboxSecretAttachment": (
        SetSandboxSecretsRequest,
        "secrets",
        {},
        True,
        ["TOKEN", {"name": "tenant-a-openai", "env": "OPENAI_API_KEY"}],
    ),
    "PublicImageSource": (
        CreateImageRequest,
        "source",
        {},
        False,
        [{"type": "registry", "ref": "alpine:3"}, {"type": "named", "name": "base"}],
    ),
    "ImageSourceValue": (
        Image,
        "source",
        _IMAGE,
        False,
        [
            {"type": "registry", "ref": "alpine:3"},
            {"type": "dockerfile", "context_object": "ctx-1", "dockerfile": "Dockerfile"},
            {"type": "named", "name": "base"},
            {"type": "manifest", "name": "base@sha256"},
        ],
    ),
}


def _one_of_wrappers() -> List[type]:
    found: List[type] = []
    for package in (api_models, toolbox_models):
        models = importlib.import_module(package.__name__ + ".models")
        for info in pkgutil.iter_modules(models.__path__):
            module = importlib.import_module(f"{models.__name__}.{info.name}")
            for value in vars(module).values():
                if (
                    isinstance(value, type)
                    and issubclass(value, BaseModel)
                    and value.__module__ == module.__name__
                    and "one_of_schemas" in value.model_fields
                ):
                    found.append(value)
    return found


def test_every_one_of_wrapper_has_wire_fixtures() -> None:
    assert {wrapper.__name__ for wrapper in _one_of_wrappers()} == set(WIRE_VALUES)


@pytest.mark.parametrize(
    ("wrapper", "value"),
    [(wrapper, value) for wrapper in _one_of_wrappers() for value in WIRE_VALUES[wrapper.__name__][4]],
    ids=lambda item: (
        item.__name__
        if isinstance(item, type)
        else str(item.get("type", item))
        if isinstance(item, dict)
        else item
    ),
)
def test_each_wire_value_round_trips_through_its_wrapper_and_parent(
    wrapper: type[Any], value: object
) -> None:
    parent, field, required, is_list, _ = WIRE_VALUES[wrapper.__name__]
    assert wrapper.model_validate(value).to_dict() == value
    assert wrapper.from_dict(value).to_dict() == value

    held = [value] if is_list else value
    body = {**required, field: held}
    for model in (parent(**body), parent.model_validate(body), parent.from_dict(body)):
        assert model.to_dict()[field] == held
        assert json.loads(model.to_json())[field] == held


@pytest.mark.parametrize(
    ("parent", "field", "member"),
    [
        (SetSandboxSecretsRequest, "secrets", SandboxSecretAttachmentBinding(name="a", env="B")),
        (CreateImageRequest, "source", PublicImageSourceOneOf(ref="alpine:3", type="registry")),
        (Image, "source", ImageSourceValueOneOf3(name="base@sha256", type="manifest")),
    ],
    ids=lambda item: type(item).__name__ if isinstance(item, BaseModel) else "",
)
def test_a_member_model_is_held_as_it_is(parent: type[Any], field: str, member: BaseModel) -> None:
    held: object = [member] if field == "secrets" else member
    required = _IMAGE if parent is Image else {}
    expected = member.to_dict()  # type: ignore[attr-defined]
    shown = parent(**required, **{field: held}).to_dict()[field]
    assert shown == ([expected] if field == "secrets" else expected)


def test_a_member_model_of_another_wrapper_is_refused() -> None:
    with pytest.raises(ValidationError):
        SetSandboxSecretsRequest(secrets=[PublicImageSourceOneOf(ref="alpine:3", type="registry")])


def test_a_dict_of_wrapper_field_names_is_resolved_as_a_wire_value() -> None:
    with pytest.raises(ValidationError):
        CreateImageRequest(source={"one_of_schemas": ["str"]})


@pytest.mark.parametrize(
    ("wrapper", "value"),
    [
        (ImageSourceValue, {"type": "registry", "ref": "alpine:3", "digest": "sha256:0"}),
        (PublicImageSource, {"type": "named", "name": "base", "note": "x"}),
        (SandboxSecretAttachment, {"name": "a", "env": "B"}),
    ],
    ids=lambda item: item.__name__ if isinstance(item, type) else "",
)
def test_an_object_given_to_the_wrapper_is_resolved_as_a_wire_value(
    wrapper: type[Any], value: object
) -> None:
    expected = wrapper.from_dict(value).to_dict()
    assert wrapper(value).to_dict() == expected
    assert wrapper(actual_instance=value).to_dict() == expected


def test_an_object_given_to_the_wrapper_that_matches_no_member_is_refused() -> None:
    with pytest.raises(ValidationError):
        SandboxSecretAttachment({"env": "B"})
    with pytest.raises(ValidationError):
        ImageSourceValue(actual_instance={"type": "unknown"})


@pytest.mark.parametrize(
    "wrapper", [SandboxSecretAttachment, PublicImageSource, ImageSourceValue], ids=lambda w: w.__name__
)
def test_an_explicit_null_is_refused_but_the_omitted_default_is_not(wrapper: type[Any]) -> None:
    with pytest.raises(ValidationError):
        wrapper(actual_instance=None)
    with pytest.raises(ValidationError):
        wrapper(None)
    with pytest.raises(ValueError):
        wrapper.from_json("null")
    assert wrapper().actual_instance is None
    assert wrapper().to_dict() is None
