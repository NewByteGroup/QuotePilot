"""In-process tests for the private inbox classification HTTP endpoint."""

from __future__ import annotations

import asyncio
import json
import logging
from collections.abc import AsyncIterator
from types import TracebackType
from typing import Any, ClassVar, Self
from uuid import UUID

import httpx
import pytest
from fastapi import FastAPI

from connectors.openrouter import OpenRouterClient
from connectors.openrouter.inbox_classifier import JEV_MODEL, InboxClassifier
from server.__main__ import _listen_host, _local_port, request_log_config
from server.app import _ANSWER_TIMEOUT_SECONDS, build_app, create_app
from tests.helpers import FakeOpenRouterTransport, fixture_text

SERVICE_TOKEN = "test-service-token"
SERVICE_HEADER = "X-Internal-Service-Key"
SECRET_BODY = "Quote this confidential shipment"
ORGANIZATION_ID = "5f021e5d-cdce-4a24-919f-7c742c34c138"


def request_payload(**updates: object) -> dict[str, object]:
    payload: dict[str, object] = {
        "correlation_id": "1fbd1db9-ca0b-40de-bfd7-f5383c1a46f6",
        "subject": "RFQ: 2x40HC Santos to Hamburg",
        "sender": "shipper@example.com",
        "body_text": SECRET_BODY,
        "attachment_metas": [],
    }
    payload.update(updates)
    return payload


def good_transport(**updates: Any) -> FakeOpenRouterTransport:
    options: dict[str, Any] = {
        "decisions_body": fixture_text("openrouter", "new", "inbox_decisions_200.json")
    }
    options.update(updates)
    return FakeOpenRouterTransport(**options)


def auth_headers() -> dict[str, str]:
    return {SERVICE_HEADER: SERVICE_TOKEN}


async def post_with_provider(
    provider: FakeOpenRouterTransport,
    *,
    content: bytes | AsyncIterator[bytes] | None = None,
    json_body: object | None = None,
    headers: dict[str, str] | list[tuple[str, str]] | None = None,
    previous_token: str | None = None,
    fallback_model: str | None = None,
) -> httpx.Response:
    async with OpenRouterClient("test-key", transport=provider) as client:
        fallback = (
            InboxClassifier(client, model=fallback_model)
            if fallback_model is not None
            else None
        )
        app = create_app(
            SERVICE_TOKEN,
            previous_service_token=previous_token,
            classifier=InboxClassifier(client),
            fallback_classifier=fallback,
        )
        transport = httpx.ASGITransport(app=app)
        async with httpx.AsyncClient(
            transport=transport, base_url="http://ai-engine.test"
        ) as gateway:
            return await gateway.post(
                "/v1/classify",
                content=content,
                json=json_body,
                headers=headers if headers is not None else auth_headers(),
            )


def post_json(
    provider: FakeOpenRouterTransport,
    payload: object | None = None,
    *,
    headers: dict[str, str] | list[tuple[str, str]] | None = None,
    fallback_model: str | None = None,
) -> httpx.Response:
    body = request_payload() if payload is None else payload
    return asyncio.run(
        post_with_provider(
            provider,
            json_body=body,
            headers=headers,
            fallback_model=fallback_model,
        )
    )


def post_content(
    provider: FakeOpenRouterTransport, content: bytes | AsyncIterator[bytes]
) -> httpx.Response:
    return asyncio.run(post_with_provider(provider, content=content))


def assert_error(response: httpx.Response, status: int, code: str) -> None:
    assert response.status_code == status
    assert response.json() == {"error": code}


def test_valid_go_shaped_request_returns_exact_classification() -> None:
    provider = good_transport()

    response = post_json(provider)

    assert response.status_code == 200
    assert response.json() == {
        "label": "RFQ",
        "probabilities": {"RFQ": 0.9, "TARIFF_UPDATE": 0.05, "OTHER": 0.05},
        "model": "typesafe/jev-1.14",
    }
    assert len(provider.decisions_requests) == 1


@pytest.mark.parametrize("case", ["absent", "wrong", "duplicate"])
def test_missing_wrong_or_duplicate_service_key_is_unauthorized(case: str) -> None:
    headers: dict[str, str] | list[tuple[str, str]]
    if case == "absent":
        headers = {}
    elif case == "wrong":
        headers = {SERVICE_HEADER: "wrong-token"}
    else:
        headers = [(SERVICE_HEADER, SERVICE_TOKEN), (SERVICE_HEADER, SERVICE_TOKEN)]
    provider = good_transport()

    response = post_json(provider, headers=headers)

    assert_error(response, 401, "unauthorized")
    assert not provider.decisions_requests


@pytest.mark.parametrize("token", [SERVICE_TOKEN, "previous-token"])
def test_classify_accepts_both_tokens_during_rotation(token: str) -> None:
    provider = good_transport()
    response = asyncio.run(
        post_with_provider(
            provider,
            json_body=request_payload(),
            headers={SERVICE_HEADER: token},
            previous_token="previous-token",
        )
    )
    assert response.status_code == 200
    assert len(provider.decisions_requests) == 1


def test_malformed_json_is_rejected_without_reflecting_input() -> None:
    provider = good_transport()
    body = b'{"broken": ' + SECRET_BODY.encode()

    response = post_content(provider, body)

    assert_error(response, 422, "invalid_classify_request")
    assert SECRET_BODY not in response.text
    assert not provider.decisions_requests


def test_organization_id_is_rejected_without_reflecting_input() -> None:
    provider = good_transport()
    payload = request_payload(organization_id=ORGANIZATION_ID)

    response = post_json(provider, payload)

    assert_error(response, 422, "invalid_classify_request")
    assert ORGANIZATION_ID not in response.text
    assert SECRET_BODY not in response.text
    assert not provider.decisions_requests


async def oversized_body() -> AsyncIterator[bytes]:
    yield b" " * (64 * 1024)
    yield b" " * (64 * 1024 + 1)


def test_streamed_body_over_http_limit_is_rejected() -> None:
    provider = good_transport()

    response = post_content(provider, oversized_body())

    assert_error(response, 413, "request_too_large")
    assert not provider.decisions_requests


def test_provider_rate_limit_is_retriable_for_core() -> None:
    provider = good_transport(decisions_status=429)

    response = post_json(provider)

    assert_error(response, 429, "classification_rate_limited")
    assert len(provider.decisions_requests) == 1


@pytest.mark.parametrize("status", [401, 403, 500])
def test_provider_auth_and_server_errors_are_sanitized(status: int) -> None:
    provider = good_transport(decisions_status=status)

    response = post_json(provider)

    assert_error(response, 503, "classification_unavailable")
    assert len(provider.decisions_requests) == 1


def test_malformed_provider_success_shape_is_bad_gateway() -> None:
    provider = good_transport(decisions_body="{}")

    response = post_json(provider)

    assert_error(response, 502, "invalid_provider_response")
    assert len(provider.decisions_requests) == 1


class FailPrimaryDecisionTransport(FakeOpenRouterTransport):
    async def handle_async_request(self, request: httpx.Request) -> httpx.Response:
        self.decisions_status = 503 if not self.decisions_requests else 200
        return await super().handle_async_request(request)


def test_retryable_primary_failure_uses_one_fallback_call() -> None:
    provider = FailPrimaryDecisionTransport(
        decisions_body=fixture_text("openrouter", "new", "inbox_decisions_200.json")
    )

    response = post_json(provider, fallback_model="test/fallback-model")

    assert response.status_code == 200
    models = [
        json.loads(request.content)["model"] for request in provider.decisions_requests
    ]
    assert models == [JEV_MODEL, "test/fallback-model"]


def test_nonretryable_primary_auth_failure_does_not_use_fallback() -> None:
    provider = good_transport(decisions_status=401)

    response = post_json(provider, fallback_model="test/fallback-model")

    assert_error(response, 503, "classification_unavailable")
    assert len(provider.decisions_requests) == 1


def test_valid_request_emits_correlated_key_only_log(
    caplog: pytest.LogCaptureFixture,
) -> None:
    provider = good_transport()

    with caplog.at_level(logging.INFO, logger="quotepilot.ai_engine.requests"):
        response = post_json(provider)

    assert response.status_code == 200
    record = caplog.records[-1]
    formatter = request_log_config()["formatters"]["quotepilot_json"]["format"]
    message = logging.Formatter(formatter).format(record)
    assert_request_log_payload(json.loads(message), message)


def assert_request_log_payload(payload: dict[str, Any], message: str) -> None:
    assert set(payload) == {"correlation_id", "route", "status", "latency_ms"}
    assert UUID(payload["correlation_id"])
    assert payload["route"] == "/v1/classify"
    assert payload["status"] == 200
    assert payload["latency_ms"] >= 0
    assert SECRET_BODY not in message
    assert SERVICE_TOKEN not in message


class SlowDecisionTransport(FakeOpenRouterTransport):
    async def handle_async_request(self, request: httpx.Request) -> httpx.Response:
        await asyncio.sleep(0)
        return await super().handle_async_request(request)


def test_classifier_answer_deadline_returns_gateway_timeout(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setattr("server.app._ANSWER_TIMEOUT_SECONDS", 0)
    provider = SlowDecisionTransport(
        decisions_body=fixture_text("openrouter", "new", "inbox_decisions_200.json")
    )

    response = post_json(provider)

    assert_error(response, 504, "classification_timeout")


class TimeoutPrimaryDecisionTransport(FakeOpenRouterTransport):
    def __init__(self, *, stall_fallback: bool = False, **kwargs: Any) -> None:
        super().__init__(**kwargs)
        self._stall_fallback = stall_fallback
        self.attempted_models: list[str] = []

    async def handle_async_request(self, request: httpx.Request) -> httpx.Response:
        self.attempted_models.append(json.loads(request.content)["model"])
        if len(self.attempted_models) == 1 or self._stall_fallback:
            await asyncio.Event().wait()
        return await super().handle_async_request(request)


@pytest.mark.parametrize(("stall_fallback", "status"), [(False, 200), (True, 504)])
def test_retryable_primary_timeout_falls_back_within_outer_deadline(
    monkeypatch: pytest.MonkeyPatch, stall_fallback: bool, status: int
) -> None:
    monkeypatch.setattr("server.app._PRIMARY_TIMEOUT_SECONDS", 0)
    monkeypatch.setattr("server.app._ANSWER_TIMEOUT_SECONDS", 0.1)
    provider = TimeoutPrimaryDecisionTransport(
        stall_fallback=stall_fallback,
        decisions_body=fixture_text("openrouter", "new", "inbox_decisions_200.json"),
    )

    response = post_json(provider, fallback_model="test/fallback-model")

    assert provider.attempted_models == [JEV_MODEL, "test/fallback-model"]
    assert response.status_code == status
    if status == 504:
        assert response.json() == {"error": "classification_timeout"}


def test_factory_rejects_missing_service_token(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.delenv("AI_ENGINE_SERVICE_TOKEN", raising=False)

    with pytest.raises(ValueError, match="AI_ENGINE_SERVICE_TOKEN"):
        build_app()


@pytest.mark.parametrize("token", ["has spaces", "invalid-\u00fcmlaut"])
def test_factory_rejects_invalid_service_token(
    monkeypatch: pytest.MonkeyPatch, token: str
) -> None:
    monkeypatch.setenv("AI_ENGINE_SERVICE_TOKEN", token)

    with pytest.raises(ValueError, match="visible ASCII"):
        build_app()


@pytest.mark.parametrize("port", [None, "", "  ", "8123"])
def test_local_port_defaults_or_uses_explicit_value(
    monkeypatch: pytest.MonkeyPatch, port: str | None
) -> None:
    if port is None:
        monkeypatch.delenv("PORT", raising=False)
    else:
        monkeypatch.setenv("PORT", port)

    assert _local_port() == (8123 if port == "8123" else 8000)


@pytest.mark.parametrize(
    ("host", "expected"),
    [
        (None, "127.0.0.1"),
        ("", "127.0.0.1"),
        ("  ", "127.0.0.1"),
        (" 0.0.0.0 ", "0.0.0.0"),
    ],
)
def test_listen_host_defaults_or_uses_explicit_value(
    monkeypatch: pytest.MonkeyPatch, host: str | None, expected: str
) -> None:
    if host is None:
        monkeypatch.delenv("HOST", raising=False)
    else:
        monkeypatch.setenv("HOST", host)

    assert _listen_host() == expected


def test_direct_factory_configures_one_bare_json_stdout_handler(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    logger = logging.Logger("test.ai_engine.requests")
    monkeypatch.setattr("server.app._LOG", logger)
    monkeypatch.setenv("AI_ENGINE_SERVICE_TOKEN", SERVICE_TOKEN)

    build_app()
    build_app()
    logger.info("%s", '{"status":200}')

    assert capsys.readouterr().out.splitlines() == ['{"status":200}']
    assert logger.level == logging.INFO
    assert logger.propagate is False


def test_direct_factory_preserves_preconfigured_request_logger(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    logger = logging.Logger("test.ai_engine.requests", logging.ERROR)
    handler = logging.NullHandler()
    logger.addHandler(handler)
    monkeypatch.setattr("server.app._LOG", logger)
    monkeypatch.setenv("AI_ENGINE_SERVICE_TOKEN", SERVICE_TOKEN)

    build_app()

    assert logger.handlers == [handler]
    assert logger.level == logging.ERROR
    assert logger.propagate is True


class FakeLifespanOpenRouterClient:
    instances: ClassVar[list[FakeLifespanOpenRouterClient]] = []

    def __init__(self) -> None:
        self.closed = False
        self.instances.append(self)

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        self.closed = True


async def exercise_lifespan(app: FastAPI) -> None:
    async with app.router.lifespan_context(app):
        assert isinstance(app.state.classifier, InboxClassifier)
        assert isinstance(app.state.fallback_classifier, InboxClassifier)
    assert app.state.classifier is None
    assert app.state.fallback_classifier is None


def test_lifespan_constructs_and_closes_provider_client(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    FakeLifespanOpenRouterClient.instances.clear()
    monkeypatch.setattr(
        OpenRouterClient, "from_env", staticmethod(FakeLifespanOpenRouterClient)
    )
    monkeypatch.setenv("AI_UC1_CLASSIFY_PRIMARY_MODEL", JEV_MODEL)
    monkeypatch.delenv("AI_UC1_CLASSIFY_FALLBACK_MODEL", raising=False)
    app = create_app(SERVICE_TOKEN)

    asyncio.run(exercise_lifespan(app))
    asyncio.run(exercise_lifespan(app))

    assert len(FakeLifespanOpenRouterClient.instances) == 2
    assert all(client.closed for client in FakeLifespanOpenRouterClient.instances)


def test_exported_answer_timeout_is_within_core_timeout() -> None:
    assert 0 < _ANSWER_TIMEOUT_SECONDS < 60
