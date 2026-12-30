# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

"""Generated wire models keep credentials on the wire but out of diagnostics."""

from __future__ import annotations

import ast
import importlib
import json
import pkgutil
from pathlib import Path

import pytest
from _repo import _repo_file
from mark_sensitive import SENSITIVE_NAMES, mark
from pydantic import BaseModel

from daytona.v2._gen import api as api_models
from daytona.v2._gen import toolbox as toolbox_models
from daytona.v2._gen.api.models.aws_secret_credentials import AwsSecretCredentials
from daytona.v2._gen.api.models.billing_session import BillingSession
from daytona.v2._gen.api.models.build_context_upload import BuildContextUpload
from daytona.v2._gen.api.models.charge import Charge
from daytona.v2._gen.api.models.charge_page import ChargePage
from daytona.v2._gen.api.models.invitation_with_token import InvitationWithToken
from daytona.v2._gen.api.models.invoice import Invoice
from daytona.v2._gen.api.models.invoice_page import InvoicePage
from daytona.v2._gen.api.models.lookup_invitation_request import LookupInvitationRequest
from daytona.v2._gen.api.models.preview_url import PreviewUrl
from daytona.v2._gen.api.models.project_api_key_with_token import ProjectApiKeyWithToken
from daytona.v2._gen.api.models.sandbox_event_ticket import SandboxEventTicket
from daytona.v2._gen.api.models.set_registry_request import SetRegistryRequest
from daytona.v2._gen.api.models.set_secret_request import SetSecretRequest
from daytona.v2._gen.api.models.signed_file_url import SignedFileUrl
from daytona.v2._gen.api.models.signed_preview_url import SignedPreviewUrl
from daytona.v2._gen.api.models.sso_setup_link import SsoSetupLink
from daytona.v2._gen.api.models.update_secret_request import UpdateSecretRequest
from daytona.v2._gen.api.models.webhook_portal_access import WebhookPortalAccess
from daytona.v2._gen.toolbox.models.clone_request import CloneRequest
from daytona.v2._gen.toolbox.models.git_config_response import GitConfigResponse
from daytona.v2._gen.toolbox.models.set_config_request import SetConfigRequest

ROOT = Path(__file__).resolve().parents[1]
SECRET = "s3cr3t-credential-value"
PREVIEW_URL = "https://8080-sbx.example.test/"
REPO_URL = "https://git.example.test/repo.git"
CHARGE = {
    "id": "ch_1",
    "amount_cents": 1000,
    "currency": "usd",
    "status": "succeeded",
    "description": "Top-up",
    "created_at": "2026-01-01T00:00:00Z",
    "has_pdf": True,
    "has_invoice": True,
    "invoice_url": f"https://billing.example.test/invoice/{SECRET}",
    "receipt_url": f"https://billing.example.test/receipt/{SECRET}",
}
INVOICE = {
    "id": "in_1",
    "number": "INV-1",
    "payment_overdue": False,
    "type": "subscription",
    "status": "finalized",
    "payment_status": "pending",
    "currency": "usd",
    "subtotal_amount_cents": 1000,
    "total_amount_cents": 1000,
    "total_due_amount_cents": 1000,
    "taxes_amount_cents": 0,
    "file_url": f"https://billing.example.test/invoice/{SECRET}",
    "has_pdf": True,
}


def _generated_models() -> list[type[BaseModel]]:
    found: list[type[BaseModel]] = []
    for package in (api_models, toolbox_models):
        models = importlib.import_module(package.__name__ + ".models")
        for info in pkgutil.iter_modules(models.__path__):
            module = importlib.import_module(f"{models.__name__}.{info.name}")
            for value in vars(module).values():
                if (
                    isinstance(value, type)
                    and issubclass(value, BaseModel)
                    and value.__module__ == module.__name__
                ):
                    found.append(value)
    return found


@pytest.mark.parametrize(
    "model",
    [
        PreviewUrl(token=SECRET, url=PREVIEW_URL),
        LookupInvitationRequest(token=SECRET),
        CloneRequest(url=REPO_URL, path="/w", password=SECRET),
        UpdateSecretRequest(value=SECRET),
        WebhookPortalAccess(token=SECRET, url=f"https://portal.example.test/?token={SECRET}"),
    ],
    ids=lambda model: type(model).__name__,
)
def test_diagnostics_redact_credentials_but_serialization_keeps_them(model: BaseModel) -> None:
    for diagnostic in (model.to_str(), repr(model), str(model)):  # type: ignore[attr-defined]
        assert SECRET not in diagnostic
        assert "<redacted>" in diagnostic

    assert SECRET in model.to_json()  # type: ignore[attr-defined]
    assert SECRET in json.dumps(model.to_dict())  # type: ignore[attr-defined]
    assert SECRET in json.dumps(model.model_dump(by_alias=True))


@pytest.mark.parametrize(
    ("model_type", "payload", "secrets"),
    [
        (
            SignedFileUrl,
            {
                "url": f"https://files.example.test/w/a.txt?signature={SECRET}",
                "method": "GET",
                "path": "/w/a.txt",
                "expires_at": "2026-01-01T00:00:00Z",
                "signature": SECRET,
            },
            {"url", "signature"},
        ),
        (
            InvitationWithToken,
            {
                "id": "00000000-0000-0000-0000-000000000001",
                "org_id": "00000000-0000-0000-0000-000000000002",
                "email": "dev@example.test",
                "roles": ["member"],
                "status": "pending",
                "created_at": "2026-01-01T00:00:00Z",
                "expires_at": "2026-01-08T00:00:00Z",
                "accept_url": f"https://app.example.test/invitations?token={SECRET}",
            },
            {"accept_url"},
        ),
        (
            SandboxEventTicket,
            {"ticket": SECRET, "expires_in_ms": 30000, "subprotocol": "daytona.events.v1"},
            {"ticket"},
        ),
        (SsoSetupLink, {"url": f"https://sso.example.test/setup?token={SECRET}"}, {"url"}),
        (BillingSession, {"url": f"https://billing.example.test/session/{SECRET}"}, {"url"}),
        (Charge, CHARGE, {"invoice_url", "receipt_url"}),
        (Invoice, INVOICE, {"file_url"}),
        (
            SetConfigRequest,
            {
                "key": "http.https://git.example.test/.extraheader",
                "value": f"Authorization: Basic {SECRET}",
                "scope": "global",
            },
            {"value"},
        ),
        (GitConfigResponse, {"value": f"Authorization: Basic {SECRET}"}, {"value"}),
    ],
)
def test_links_tickets_and_git_config_values_stay_out_of_diagnostics(
    model_type: type[BaseModel], payload: dict[str, object], secrets: set[str]
) -> None:
    model = model_type.from_dict(payload)  # type: ignore[attr-defined]

    for diagnostic in (model.to_str(), repr(model), str(model)):
        assert SECRET not in diagnostic
        assert diagnostic.count("<redacted>") == len(secrets)
    for serialized in (model.to_dict(), json.loads(model.to_json()), model.model_dump(by_alias=True)):
        assert {name: serialized[name] for name in secrets} == {name: payload[name] for name in secrets}


def test_billing_pages_hide_the_links_of_their_items() -> None:
    charges = ChargePage.from_dict({"charges": [CHARGE]})
    invoices = InvoicePage.from_dict({"invoices": [INVOICE]})
    assert charges is not None and invoices is not None

    for page in (charges, invoices):
        for diagnostic in (page.to_str(), repr(page), str(page)):
            assert SECRET not in diagnostic
            assert "<redacted>" in diagnostic
    for dumped in (charges.to_dict(), json.loads(charges.to_json()), charges.model_dump(by_alias=True)):
        for name in ("invoice_url", "receipt_url"):
            assert dumped["charges"][0][name] == CHARGE[name]
    for dumped in (invoices.to_dict(), json.loads(invoices.to_json()), invoices.model_dump(by_alias=True)):
        assert dumped["invoices"][0]["file_url"] == INVOICE["file_url"]


def test_redaction_keeps_other_fields_and_missing_credentials_visible() -> None:
    preview = PreviewUrl(token=SECRET, url=PREVIEW_URL)
    clone = CloneRequest(url=REPO_URL, path="/w")

    assert ast.literal_eval(preview.to_str()) == {
        "token": "<redacted>",
        "url": PREVIEW_URL,
        "additional_properties": {},
    }
    shown = ast.literal_eval(clone.to_str())
    assert shown["url"] == REPO_URL
    assert shown["password"] is None


def test_aws_credentials_are_redacted_alone_and_inside_secret_requests() -> None:
    aws = {
        "access_key_id": "AKIAIOSFODNN7EXAMPLE",
        "secret_access_key": "aws-secret-access-key-value",
        "session_token": "aws-session-token-value",
    }
    credentials = AwsSecretCredentials.from_dict(aws)
    created = SetSecretRequest.from_dict({"aws": aws, "allowed_domains": ["*.amazonaws.com"]})
    updated = UpdateSecretRequest.from_dict({"aws": aws})
    assert credentials is not None and created is not None and updated is not None

    for model in (credentials, created, updated):
        for diagnostic in (model.to_str(), repr(model), str(model)):
            assert aws["secret_access_key"] not in diagnostic
            assert aws["session_token"] not in diagnostic
            assert aws["access_key_id"] in diagnostic
    assert credentials.to_dict() == json.loads(credentials.to_json()) == aws
    for request in (created, updated):
        assert request.to_dict()["aws"] == json.loads(request.to_json())["aws"] == aws


def test_flattened_all_of_credentials_are_redacted() -> None:
    created = ProjectApiKeyWithToken.from_dict(
        {
            "id": "00000000-0000-0000-0000-000000000001",
            "name": "ci",
            "project_id": "00000000-0000-0000-0000-000000000002",
            "project_permissions": [],
            "created_at": "2026-01-01T00:00:00Z",
            "sync_to_v0": False,
            "token": SECRET,
        }
    )
    assert created is not None

    assert SECRET not in created.to_str()
    assert SECRET not in repr(created)
    assert created.to_dict()["token"] == SECRET


def _contract_marked_fields() -> dict[str, frozenset[str]]:
    """The redaction set every generated model must carry, recomputed from the
    committed contracts with the generator's own marking pass."""
    expected: dict[str, set[str]] = {}
    for name in ("api-openapi.json", "toolbox-openapi.json"):
        spec = json.loads(_repo_file(f"contract/{name}").read_text())
        properties, models = mark(spec)
        for model in models:
            expected.setdefault(model, set())
        for model, prop in properties:
            expected[model].add(prop)
    return {model: frozenset(props) for model, props in expected.items()}


def test_generated_redaction_matches_the_marking_of_the_contract() -> None:
    expected = _contract_marked_fields()
    actual: dict[str, frozenset[str]] = {}
    for model in _generated_models():
        redacted = getattr(model, "_daytona_redacted_fields", None)
        if redacted is None:
            continue
        aliases = {name: field.alias or name for name, field in model.model_fields.items()}
        actual[model.__name__] = frozenset(aliases[name] for name in redacted)

    assert actual == expected
    for model, props in {
        "SetSecretRequest": {"value"},
        "UpdateSecretRequest": {"value"},
        "AwsSecretCredentials": {"secret_access_key", "session_token"},
        "WebhookPortalAccess": {"token", "url"},
        "SetOtelConfigRequest": {"headers"},
        "CloneRequest": {"username", "password"},
        "SignedPreviewUrl": {"token", "url"},
        "BuildContextUploadPart": {"url"},
        "SignedFileUrl": {"signature", "url"},
        "InvitationWithToken": {"accept_url"},
        "SandboxEventTicket": {"ticket"},
        "SsoSetupLink": {"url"},
        "BillingSession": {"url"},
        "Charge": {"invoice_url", "receipt_url"},
        "Invoice": {"file_url"},
        "SetConfigRequest": {"value"},
        "GitConfigResponse": {"value"},
    }.items():
        assert props <= expected[model], model


def test_every_generated_credential_named_field_is_redacted() -> None:
    missed = []
    for model in _generated_models():
        redacted = getattr(model, "_daytona_redacted_fields", frozenset())
        for name, field in model.model_fields.items():
            if (field.alias or name) in SENSITIVE_NAMES and name not in redacted:
                missed.append(f"{model.__name__}.{name}")
    assert missed == []


def test_signed_preview_url_hides_the_token_in_the_hostname() -> None:
    token = "s" + "0" * 32
    signed = SignedPreviewUrl.from_dict(
        {"token": token, "url": f"https://8080-{token}.example.test/", "expires_at": "2026-01-01T00:00:00Z"}
    )
    assert signed is not None

    for diagnostic in (signed.to_str(), repr(signed)):
        assert token not in diagnostic
    assert signed.to_dict()["url"] == f"https://8080-{token}.example.test/"


def test_build_context_part_urls_stay_out_of_diagnostics() -> None:
    url = f"https://bucket.example.test/ctx?partNumber=1&X-Amz-Signature={SECRET}"
    upload = BuildContextUpload.from_dict(
        {
            "id": "7f2c9a8e-0d6b-4c43-9a51-3f0d2c1b5e77",
            "state": "uploading",
            "region_id": "eu",
            "dockerfile": "Dockerfile",
            "bytes": 1,
            "sha256": "0" * 64,
            "parts": [{"part_number": 1, "bytes": 1, "url": url}],
        }
    )
    assert upload is not None

    for model in (upload, upload.parts[0]):
        for diagnostic in (model.to_str(), repr(model)):
            assert SECRET not in diagnostic
    assert upload.to_dict()["parts"][0]["url"] == url


def test_credential_named_extras_are_redacted() -> None:
    registry = SetRegistryRequest.from_dict(
        {"password": SECRET, "username": "ci", "token": SECRET, "region": "eu"}
    )
    assert registry is not None

    for diagnostic in (registry.to_str(), repr(registry)):
        assert SECRET not in diagnostic
        assert "'region': 'eu'" in diagnostic
    assert registry.to_dict()["token"] == SECRET


def test_marking_follows_contract_markers_names_and_nesting() -> None:
    spec = {
        "components": {
            "schemas": {
                "Creds": {
                    "properties": {
                        "token": {"type": "string"},
                        "pin": {"type": "string", "format": "password"},
                        "note": {"type": "string", "writeOnly": True},
                        "headers": {
                            "type": "object",
                            "additionalProperties": {"type": "string", "writeOnly": True},
                        },
                        "name": {"type": "string"},
                    }
                },
                "Holder": {
                    "properties": {
                        "items": {"type": "array", "items": {"$ref": "#/components/schemas/Creds"}}
                    }
                },
                "Outer": {"allOf": [{"$ref": "#/components/schemas/Holder"}]},
                "Plain": {"properties": {"name": {"type": "string"}}},
            }
        }
    }

    properties, models = mark(spec)

    assert properties == {("Creds", "token"), ("Creds", "pin"), ("Creds", "note"), ("Creds", "headers")}
    assert models == {"Creds", "Holder", "Outer"}
    schemas = spec["components"]["schemas"]
    assert schemas["Creds"]["properties"]["token"]["x-daytona-redact"] is True
    assert "x-daytona-redact" not in schemas["Creds"]["properties"]["name"]
    assert "x-daytona-redact-model" not in schemas["Plain"]


def test_marking_does_not_touch_the_committed_contract() -> None:
    for name in ("api-openapi.json", "toolbox-openapi.json"):
        text = _repo_file(f"contract/{name}").read_text()
        assert "x-daytona-redact" not in text
