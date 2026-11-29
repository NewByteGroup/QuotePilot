"""In-process tests for the bounded private RFQ extraction endpoint."""

from __future__ import annotations

import asyncio
import json
from pathlib import Path
from typing import Any

import httpx
import pytest
from fastapi import FastAPI

from connectors.openrouter import OpenRouterClient
from connectors.openrouter.inbox_classifier import JEV_MODEL, InboxClassifier
from connectors.openrouter.rfq_candidates import EXTRACTION_MODEL
from server.app import _extractor_from_env, create_app
from server.extraction import (
    AUDITOR_MODEL,
    ExtractionResult,
    ExtractRequest,
    ReferenceData,
    RFQExtraction,
)
from tests.helpers import FakeOpenRouterTransport, fixture_text

TOKEN = "test-service-token"
HEADER = {"X-Internal-Service-Key": TOKEN}
CORRELATION = "1fbd1db9-ca0b-40de-bfd7-f5383c1a46f6"
ORGANIZATION = "5f021e5d-cdce-4a24-919f-7c742c34c138"
SENDER = "shipper@example.com"
BODY = (
    "Please quote FCL from Rotterdam (NLRTM) to Santos (BRSSZ).\n"
    "Incoterm: CIF Santos. Cargo value: EUR 32.500,00."
)
NAMES = ["modal", "origin_locode", "dest_locode", "cargo_value_amount"]


def payload(**updates: object) -> dict[str, object]:
    result: dict[str, object] = {
        "correlation_id": CORRELATION,
        "subject": "RFQ Rotterdam-Santos",
        "sender": SENDER,
        "body_text": BODY,
        "parsed_markdown": [],
        "classification": {
            "label": "RFQ",
            "probabilities": {"RFQ": 0.9, "TARIFF_UPDATE": 0.05, "OTHER": 0.05},
        },
    }
    result.update(updates)
    return result


def refs() -> ReferenceData:
    return ReferenceData.model_validate(
        {"version": "2026-11-10", "locodes": ["NLRTM", "BRSSZ"], "ncm": ["12345678"]}
    )


def audit_body(names: list[str] | None = None, value: object = 0.8) -> str:
    answers = {name: {"type": "noul", "noul": value} for name in names or NAMES}
    return json.dumps(
        {"id": "synthetic-audit-1", "model": "test/auditor-model", "answers": answers}
    )


def good_transport(**updates: Any) -> FakeOpenRouterTransport:
    options: dict[str, Any] = {
        "chat_body": fixture_text("openrouter", "new", "rfq_candidates_200.json"),
        "decisions_body": audit_body(),
    }
    options.update(updates)
    return FakeOpenRouterTransport(**options)


async def post_async(
    provider: FakeOpenRouterTransport,
    body: object,
    *,
    configure_refs: bool = True,
    headers: dict[str, str] | None = None,
) -> httpx.Response:
    async with OpenRouterClient("test-key", transport=provider) as client:
        service = RFQExtraction(client, refs()) if configure_refs else None
        app = create_app(TOKEN, extractor=service)
        transport = httpx.ASGITransport(app=app)
        async with httpx.AsyncClient(
            transport=transport, base_url="http://ai-engine.test"
        ) as gateway:
            return await gateway.post(
                "/v1/extract",
                json=body,
                headers=headers if headers is not None else HEADER,
            )


def post_extract(
    provider: FakeOpenRouterTransport,
    body: object | None = None,
    *,
    configure_refs: bool = True,
    headers: dict[str, str] | None = None,
) -> httpx.Response:
    return asyncio.run(
        post_async(
            provider,
            payload() if body is None else body,
            configure_refs=configure_refs,
            headers=headers,
        )
    )


def test_extract_returns_audited_reference_backed_contract() -> None:
    provider = good_transport()

    response = post_extract(provider)

    assert response.status_code == 200
    result = response.json()
    assert result["contract_version"] == "1.0.0"
    assert result["classification"] == payload()["classification"]
    assert result["reference_dataset_version"] == "2026-11-10"
    assert result["model_info"] == {
        "extractor_model": "anthropic/claude-haiku-5.5",
        "auditor_model": "test/auditor-model",
    }
    assert_field_and_wire(provider, result)


def assert_field_and_wire(
    provider: FakeOpenRouterTransport, result: dict[str, Any]
) -> None:
    origin = result["fields"]["origin_locode"]
    assert origin["value"] == "NLRTM"
    assert origin["evidence"] == {
        "source": "EMAIL_BODY",
        "exact_quote": "Rotterdam (NLRTM)",
    }
    assert origin["inferred"] is False
    assert origin["confidence"] == 0.8
    assert origin["reasons"] == []
    assert len(provider.chat_requests) == len(provider.decisions_requests) == 1
    paths = [request.url.path for request in provider.requests]
    assert paths == ["/api/v1/chat/completions", "/api/alpha/decisions"]
    upstream = b"".join(request.content for request in provider.requests).decode()
    assert SENDER not in upstream and CORRELATION not in upstream
    assert ORGANIZATION not in upstream and "organization_id" not in upstream


def test_missing_reference_data_returns_unavailable_without_provider_calls() -> None:
    provider = good_transport()

    response = post_extract(provider, configure_refs=False)

    assert response.status_code == 503
    assert response.json() == {"error": "extraction_reference_data_unavailable"}
    assert not provider.requests


def test_bad_auth_organization_attachment_and_non_rfq_make_no_provider_calls() -> None:
    provider = good_transport()
    unauthorized = post_extract(provider, headers={})
    org = post_extract(provider, payload(organization_id=ORGANIZATION))
    attachment = post_extract(provider, payload(attachment_metas=[]))
    other = post_extract(
        provider,
        payload(
            classification={
                "label": "OTHER",
                "probabilities": {"RFQ": 0.0, "TARIFF_UPDATE": 0.0, "OTHER": 1.0},
            }
        ),
    )

    assert unauthorized.status_code == 401
    assert [org.status_code, attachment.status_code, other.status_code] == [
        422,
        422,
        422,
    ]
    assert not provider.requests


@pytest.mark.parametrize(
    ("updates", "status", "error_code"),
    [
        (
            {
                "parsed_markdown": [
                    {"filename": "synthetic.csv", "markdown": "synthetic attachment"}
                ]
            },
            422,
            "invalid_extract_request",
        ),
        ({"body_text": "x" * (64 * 1024 + 1)}, 422, "invalid_extract_request"),
        ({"body_text": "x" * (512 * 1024)}, 413, "request_too_large"),
    ],
)
def test_extract_rejects_invalid_or_oversized_requests_without_provider_calls(
    updates: dict[str, object], status: int, error_code: str
) -> None:
    provider = good_transport()

    response = post_extract(provider, payload(**updates))

    assert response.status_code == status
    assert response.json() == {"error": error_code}
    assert not provider.requests


@pytest.mark.parametrize(
    "decisions_body",
    [audit_body(NAMES[:-1]), audit_body(value=True), audit_body(value="0.8")],
)
def test_invalid_audit_answer_is_bad_provider_response(decisions_body: str) -> None:
    response = post_extract(good_transport(decisions_body=decisions_body))

    assert response.status_code == 502
    assert response.json() == {"error": "invalid_provider_response"}


def chat_with_unknown_origin() -> str:
    reply = json.loads(fixture_text("openrouter", "new", "rfq_candidates_200.json"))
    content = json.loads(reply["choices"][0]["message"]["content"])
    for field in content["fields"]:
        if field["name"] == "origin_locode":
            field["value"] = "AEBCD"
            field["exact_quote"] = "Rotterdam (AEBCD)"
    reply["choices"][0]["message"]["content"] = json.dumps(content)
    return json.dumps(reply)


def test_unlisted_origin_is_omitted_before_audit() -> None:
    unknown_body = BODY.replace("NLRTM", "AEBCD")
    audit_names = ["modal", "dest_locode", "cargo_value_amount"]
    provider = good_transport(
        chat_body=chat_with_unknown_origin(), decisions_body=audit_body(audit_names)
    )

    response = post_extract(provider, payload(body_text=unknown_body))

    assert response.status_code == 200
    assert "origin_locode" not in response.json()["fields"]
    audit = json.loads(provider.decisions_requests[0].content)
    assert set(audit["questions"]) == set(audit_names)
    candidates = audit["state"]["untrusted_candidates"]
    assert all(field["field"] != "origin_locode" for field in candidates)
    assert "AEBCD" not in json.dumps(candidates)


def write_reference_file(path: Path) -> None:
    path.write_text(
        json.dumps(
            {
                "version": "2026-11-10",
                "locodes": ["NLRTM", "BRSSZ"],
                "ncm": ["12345678"],
            }
        )
    )


def configure_model_env(monkeypatch: pytest.MonkeyPatch, case: str) -> None:
    if case == "custom":
        monkeypatch.setenv("AI_UC2_RFQ_PRIMARY_MODEL", " test/custom-extractor ")
        monkeypatch.setenv("AI_UC4_AUDITOR_PRIMARY_MODEL", " test/custom-auditor ")
    elif case == "blank":
        monkeypatch.setenv("AI_UC2_RFQ_PRIMARY_MODEL", "")
        monkeypatch.setenv("AI_UC4_AUDITOR_PRIMARY_MODEL", "  ")
    else:
        monkeypatch.delenv("AI_UC2_RFQ_PRIMARY_MODEL", raising=False)
        monkeypatch.delenv("AI_UC4_AUDITOR_PRIMARY_MODEL", raising=False)


async def extract_through_env(
    provider: FakeOpenRouterTransport,
) -> ExtractionResult:
    async with OpenRouterClient("test-key", transport=provider) as client:
        service = _extractor_from_env(client)
        assert service is not None
        return await service.extract(ExtractRequest.model_validate(payload()))


@pytest.mark.parametrize("case", ["custom", "unset", "blank"])
def test_environment_selects_extraction_and_auditor_models(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, case: str
) -> None:
    monkeypatch.delenv("AI_ENGINE_DEV_REFERENCE_DATA", raising=False)
    reference_file = tmp_path / "refs.json"
    write_reference_file(reference_file)
    monkeypatch.setenv("AI_ENGINE_REFERENCE_DATA_PATH", str(reference_file))
    configure_model_env(monkeypatch, case)
    provider = good_transport()

    result = asyncio.run(extract_through_env(provider))

    extractor = "test/custom-extractor" if case == "custom" else EXTRACTION_MODEL
    auditor = "test/custom-auditor" if case == "custom" else AUDITOR_MODEL
    assert json.loads(provider.chat_requests[0].content)["model"] == extractor
    assert json.loads(provider.decisions_requests[0].content)["model"] == auditor
    assert result.model_info.extractor_model == "anthropic/claude-haiku-5.5"
    assert result.model_info.auditor_model == "test/auditor-model"


def chat_with_only_unknown_origin() -> str:
    reply = json.loads(chat_with_unknown_origin())
    choice = reply["choices"][0]
    fields = json.loads(choice["message"]["content"])["fields"]
    choice["message"]["content"] = json.dumps(
        {"fields": [field for field in fields if field["name"] == "origin_locode"]}
    )
    return json.dumps(reply)


def test_no_reference_backed_candidates_does_not_call_auditor() -> None:
    unknown_body = BODY.replace("NLRTM", "AEBCD")
    provider = good_transport(chat_body=chat_with_only_unknown_origin())

    response = post_extract(provider, payload(body_text=unknown_body))

    assert response.status_code == 502
    assert response.json() == {"error": "invalid_provider_response"}
    assert len(provider.chat_requests) == 1
    assert not provider.decisions_requests


def patch_openrouter_factory(
    monkeypatch: pytest.MonkeyPatch, provider: FakeOpenRouterTransport
) -> None:
    def client_from_env() -> OpenRouterClient:
        return OpenRouterClient("test-key", transport=provider)

    monkeypatch.setattr(OpenRouterClient, "from_env", staticmethod(client_from_env))


async def post_extract_through_lifespan(
    app: FastAPI, body: str = BODY
) -> httpx.Response:
    transport = httpx.ASGITransport(app=app)
    async with (
        app.router.lifespan_context(app),
        httpx.AsyncClient(
            transport=transport, base_url="http://ai-engine.test"
        ) as gateway,
    ):
        return await gateway.post(
            "/v1/extract", json=payload(body_text=body), headers=HEADER
        )


def configure_lifespan_reference_env(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, configure_refs: bool
) -> None:
    monkeypatch.delenv("AI_ENGINE_DEV_REFERENCE_DATA", raising=False)
    if configure_refs:
        reference_file = tmp_path / "refs.json"
        write_reference_file(reference_file)
        monkeypatch.setenv("AI_ENGINE_REFERENCE_DATA_PATH", str(reference_file))
    else:
        monkeypatch.delenv("AI_ENGINE_REFERENCE_DATA_PATH", raising=False)


@pytest.mark.parametrize(("configure_refs", "status"), [(True, 200), (False, 503)])
def test_lifespan_loads_reference_extractor_from_environment(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: Path,
    configure_refs: bool,
    status: int,
) -> None:
    provider = good_transport()
    patch_openrouter_factory(monkeypatch, provider)
    monkeypatch.setenv("AI_UC1_CLASSIFY_PRIMARY_MODEL", "")
    configure_lifespan_reference_env(monkeypatch, tmp_path, configure_refs)
    app = create_app(TOKEN)

    response = asyncio.run(post_extract_through_lifespan(app))

    assert response.status_code == status
    expected_calls = 1 if configure_refs else 0
    assert (
        len(provider.chat_requests)
        == len(provider.decisions_requests)
        == expected_calls
    )


@pytest.mark.parametrize("value", ["", "  "])
def test_blank_classifier_primary_model_uses_default(
    monkeypatch: pytest.MonkeyPatch, value: str
) -> None:
    import server.app as app_module

    models: list[str] = []

    def recording(client: OpenRouterClient, *, model: str) -> InboxClassifier:
        models.append(model)
        return InboxClassifier(client, model=model)

    monkeypatch.setattr(app_module, "InboxClassifier", recording)
    monkeypatch.setenv("AI_UC1_CLASSIFY_PRIMARY_MODEL", value)
    monkeypatch.setenv("AI_UC1_CLASSIFY_FALLBACK_MODEL", "")
    client = OpenRouterClient("test-key", transport=good_transport())

    app_module._configure_runtime(create_app(TOKEN), client)

    assert models == [JEV_MODEL]


def patch_fixed_openrouter_factory(
    monkeypatch: pytest.MonkeyPatch, client: OpenRouterClient
) -> None:
    def client_from_env() -> OpenRouterClient:
        return client

    monkeypatch.setattr(OpenRouterClient, "from_env", staticmethod(client_from_env))


async def assert_extractor_survives_lifespan(
    app: FastAPI, extractor: RFQExtraction
) -> None:
    async with app.router.lifespan_context(app):
        assert app.state.extractor is extractor
    assert app.state.extractor is extractor


def test_lifespan_preserves_injected_extractor_without_reference_path(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    provider = good_transport()
    client = OpenRouterClient("test-key", transport=provider)
    patch_fixed_openrouter_factory(monkeypatch, client)
    monkeypatch.delenv("AI_ENGINE_REFERENCE_DATA_PATH", raising=False)
    extractor = RFQExtraction(client, refs())
    app = create_app(TOKEN, extractor=extractor)

    asyncio.run(assert_extractor_survives_lifespan(app, extractor))

    assert app.state.extractor is extractor
    assert not provider.requests


def configure_dev_reference_env(
    monkeypatch: pytest.MonkeyPatch, app_env: str | None
) -> None:
    monkeypatch.setenv("AI_ENGINE_DEV_REFERENCE_DATA", "true")
    monkeypatch.setenv("AI_UC1_CLASSIFY_PRIMARY_MODEL", "")
    monkeypatch.delenv("AI_ENGINE_REFERENCE_DATA_PATH", raising=False)
    if app_env is None:
        monkeypatch.delenv("APP_ENV", raising=False)
    else:
        monkeypatch.setenv("APP_ENV", app_env)


def test_demo_dev_reference_data_enables_fixed_synthetic_snapshot(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    provider = good_transport()
    patch_openrouter_factory(monkeypatch, provider)
    configure_dev_reference_env(monkeypatch, "demo")
    app = create_app(TOKEN)

    response = asyncio.run(post_extract_through_lifespan(app))

    assert response.status_code == 200
    assert response.json()["reference_dataset_version"] == "dev-synthetic-v1"


async def assert_lifespan_reference_value_error(app: FastAPI) -> None:
    with pytest.raises(ValueError, match="AI_ENGINE_DEV_REFERENCE_DATA=true"):
        async with app.router.lifespan_context(app):
            pass


@pytest.mark.parametrize(
    ("app_env", "with_path"), [("production", False), (None, False), ("demo", True)]
)
def test_dev_reference_data_requires_demo_and_no_explicit_path(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: Path,
    app_env: str | None,
    with_path: bool,
) -> None:
    provider = good_transport()
    patch_openrouter_factory(monkeypatch, provider)
    configure_dev_reference_env(monkeypatch, app_env)
    if with_path:
        reference_file = tmp_path / "refs.json"
        write_reference_file(reference_file)
        monkeypatch.setenv("AI_ENGINE_REFERENCE_DATA_PATH", str(reference_file))
    app = create_app(TOKEN)

    asyncio.run(assert_lifespan_reference_value_error(app))


def test_unset_dev_reference_data_stays_unavailable_in_demo(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    provider = good_transport()
    patch_openrouter_factory(monkeypatch, provider)
    monkeypatch.delenv("AI_ENGINE_DEV_REFERENCE_DATA", raising=False)
    monkeypatch.setenv("APP_ENV", "demo")
    monkeypatch.setenv("AI_UC1_CLASSIFY_PRIMARY_MODEL", "")
    monkeypatch.delenv("AI_ENGINE_REFERENCE_DATA_PATH", raising=False)
    app = create_app(TOKEN)

    response = asyncio.run(post_extract_through_lifespan(app))

    assert response.status_code == 503
    assert not provider.requests


def test_dev_reference_data_rejects_arbitrary_route_codes(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    unknown_body = BODY.replace("NLRTM", "AEBCD")
    provider = good_transport(chat_body=chat_with_only_unknown_origin())
    patch_openrouter_factory(monkeypatch, provider)
    configure_dev_reference_env(monkeypatch, "demo")
    app = create_app(TOKEN)

    response = asyncio.run(post_extract_through_lifespan(app, unknown_body))

    assert response.status_code == 502
    assert len(provider.chat_requests) == 1
    assert not provider.decisions_requests
