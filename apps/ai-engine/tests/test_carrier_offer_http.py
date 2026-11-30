"""In-process tests for POST /v1/carrier-offers/search (issue #73).

The route is exercised through the real ASGI app with a named fake provider
conforming to the shared ``CarrierOfferProvider`` protocol — no live carrier,
no network, no synthetic fallback inside the app. Without a provider the
route answers an explicit configuration error, never a fabricated offer.
"""

from __future__ import annotations

import asyncio
import json
import logging
from pathlib import Path

import httpx
import pytest
from fastapi import FastAPI

from connectors.carrier_offers import (
    CarrierOfferProvider,
    CarrierOfferSearchRequest,
    CarrierOfferSearchResponse,
)
from server.app import create_app

TOKEN = "test-service-token"
PREVIOUS = "previous-service-token"
HEADER = {"X-Internal-Service-Key": TOKEN}
PATH = "/v1/carrier-offers/search"


class FakeProvider:
    """Named fake returning a configured wire response or raising."""

    def __init__(self, response: CarrierOfferSearchResponse) -> None:
        self.response = response
        self.received: CarrierOfferSearchRequest | None = None

    async def search(
        self, request: CarrierOfferSearchRequest
    ) -> CarrierOfferSearchResponse:
        self.received = request
        return self.response


class FailingProvider:
    """Named fake raising a private-detail error."""

    async def search(
        self, request: CarrierOfferSearchRequest
    ) -> CarrierOfferSearchResponse:
        raise RuntimeError("private carrier credential detail")


_OFFER_FIXTURE = (
    Path(__file__).resolve().parents[3]
    / "packages/contracts/fixtures/carrier_offer_response.json"
)


def _success_fixture() -> dict[str, object]:
    payload: dict[str, object] = json.loads(_OFFER_FIXTURE.read_text(encoding="utf-8"))
    return payload


def success_response() -> CarrierOfferSearchResponse:
    return CarrierOfferSearchResponse.model_validate(_success_fixture())


def search_request() -> dict[str, object]:
    return {
        "correlation_id": "1fbd1db9-ca0b-40de-bfd7-f5383c1a46f6",
        "origin_locode": "BRSSZ",
        "dest_locode": "DEHAM",
        "equipment_or_unit": "40HC",
        "quantity": 2,
        "ready_date": "2026-11-28",
    }


def _asgi_client(app: FastAPI) -> httpx.AsyncClient:
    return httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app),
        base_url="http://ai-engine.test",
    )


async def _dispatch_search_post(
    gateway: httpx.AsyncClient,
    body: bytes | dict[str, object],
    headers: httpx.Headers | dict[str, str],
) -> httpx.Response:
    if isinstance(body, bytes):
        return await gateway.post(PATH, content=body, headers=headers)
    return await gateway.post(PATH, json=body, headers=headers)


def post_search(
    body: bytes | dict[str, object],
    *,
    provider: CarrierOfferProvider | None = None,
    headers: httpx.Headers | dict[str, str] | None = None,
    token: str = TOKEN,
    previous: str | None = None,
) -> httpx.Response:
    app = create_app(
        token,
        previous_service_token=previous,
        carrier_offer_provider=provider,
    )
    resolved_headers = headers if headers is not None else HEADER

    async def call() -> httpx.Response:
        async with _asgi_client(app) as gateway:
            return await _dispatch_search_post(gateway, body, resolved_headers)

    return asyncio.run(call())


def test_search_returns_fixture_offer_verbatim() -> None:
    provider = FakeProvider(success_response())
    response = post_search(search_request(), provider=provider)
    assert response.status_code == 200
    assert response.json() == _success_fixture()
    amount = response.json()["offer"]["charges"][0]["amount"]
    assert amount == "900.1234567890123456789" and isinstance(amount, str)
    assert provider.received is not None
    assert provider.received.origin_locode == "BRSSZ"
    assert not hasattr(provider.received, "organization_id")


def test_search_returns_null_offer_envelope() -> None:
    provider = FakeProvider(
        CarrierOfferSearchResponse(offer=None, offer_reference=None)
    )
    response = post_search(search_request(), provider=provider)
    assert response.status_code == 200
    assert response.json() == {"offer": None, "offer_reference": None}


def test_search_without_provider_returns_configuration_error() -> None:
    response = post_search(search_request())
    assert response.status_code == 503
    assert response.json() == {"error": "carrier_offer_provider_unavailable"}


def test_search_provider_failure_leaks_no_details(
    caplog: pytest.LogCaptureFixture,
) -> None:
    logger = logging.getLogger("quotepilot.ai_engine.requests")
    with caplog.at_level(logging.WARNING, logger=logger.name):
        response = post_search(search_request(), provider=FailingProvider())
    assert response.status_code == 502
    assert response.json() == {"error": "carrier_offer_search_failed"}
    assert "RuntimeError" in caplog.text
    assert "private carrier credential detail" not in caplog.text


def test_search_rejects_missing_and_wrong_token() -> None:
    provider = FakeProvider(success_response())
    assert (
        post_search(search_request(), provider=provider, headers={}).status_code == 401
    )
    assert (
        post_search(
            search_request(),
            provider=provider,
            headers={"X-Internal-Service-Key": "wrong"},
        ).status_code
        == 401
    )


def test_search_accepts_previous_token_and_rejects_duplicate_headers() -> None:
    provider = FakeProvider(success_response())
    response = post_search(
        search_request(),
        provider=provider,
        previous=PREVIOUS,
        headers={"X-Internal-Service-Key": PREVIOUS},
    )
    assert response.status_code == 200
    duplicate = httpx.Headers(
        [
            ("X-Internal-Service-Key", TOKEN),
            ("X-Internal-Service-Key", PREVIOUS),
        ]
    )
    response = post_search(
        search_request(), provider=provider, previous=PREVIOUS, headers=duplicate
    )
    assert response.status_code == 401


@pytest.mark.parametrize(
    "update",
    [
        pytest.param({"organization_id": "..."}, id="organization_id"),
        pytest.param({"ready_date": "2026-11-28T10:00:00Z"}, id="datetime_not_date"),
        pytest.param({"ready_date": "28/11/2026"}, id="bad_date"),
        pytest.param({"quantity": 0}, id="zero_quantity"),
        pytest.param({"quantity": 2.0}, id="float_quantity"),
        pytest.param({"equipment_or_unit": ""}, id="empty_equipment"),
        pytest.param({"origin_locode": "brssz"}, id="lowercase_locode"),
        pytest.param({"extra_field": 1}, id="unknown_field"),
    ],
)
def test_search_rejects_invalid_requests(update: dict[str, object]) -> None:
    provider = FakeProvider(success_response())
    response = post_search({**search_request(), **update}, provider=provider)
    assert response.status_code == 422
    assert response.json() == {"error": "invalid_carrier_offer_request"}
    assert provider.received is None


def test_search_rejects_oversized_body_without_calling_provider() -> None:
    provider = FakeProvider(success_response())
    response = post_search(b"x" * 5000, provider=provider)
    assert response.status_code == 413
    assert response.json() == {"error": "request_too_large"}
    assert provider.received is None
