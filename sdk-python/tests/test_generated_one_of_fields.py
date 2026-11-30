# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Generated oneOf wrappers accept the wire value of each member when a parent
model validates them (keyword construction, ``model_validate``), not only
through ``from_dict``, and serialize it back unchanged."""

from __future__ import annotations

import importlib
import json
import pkgutil
from typing import Any, Dict, List

import pytest
from pydantic import BaseModel, ValidationError

from daytona.v2._gen import api as api_models
from daytona.v2._gen import toolbox as toolbox_models
from daytona.v2._gen.api.models.create_image_request import CreateImageRequest
from daytona.v2._gen.api.models.create_macos_sandbox_request import CreateMacosSandboxRequest
from daytona.v2._gen.api.models.create_sandbox_request import CreateSandboxRequest
from daytona.v2._gen.api.models.sandbox_secret_attachment import SandboxSecretAttachment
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


def test_every_one_of_wrapper_resolves_wire_values() -> None:
    wrappers = _one_of_wrappers()
    assert wrappers
    for wrapper in wrappers:
        assert "_wrap_wire_value" in wrapper.__pydantic_decorators__.model_validators, wrapper.__name__
