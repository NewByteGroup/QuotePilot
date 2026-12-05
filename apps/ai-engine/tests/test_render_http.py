"""In-process tests for POST /v1/render/quote and the document template.

The endpoint is exercised through the real ASGI app with the recorded
cross-language fixture (the same payload shape core-api emits): a real
WeasyPrint render proves the template, the escaping and the packaged
CSS — no fake PDF, no live network.
"""

from __future__ import annotations

import asyncio
import base64
import json
import logging
import re

import httpx
import pytest

from render.document import quote_html
from render.models import RenderRequest
from server.app import create_app
from tests.helpers import fixture_json, fixture_text

TOKEN = "test-service-token"
PREVIOUS = "previous-service-token"
HEADER = {"X-Internal-Service-Key": TOKEN}


def quote_request() -> dict[str, object]:
    """The v1 fixture payload as a mutable dict."""
    result: dict[str, object] = fixture_json("render", "quote_request.json")
    return result


def quote_request_v2() -> dict[str, object]:
    """The USD-canonical v2 fixture payload as a mutable dict."""
    result: dict[str, object] = fixture_json("render", "quote_request_v2.json")
    return result


def post_render(
    body: bytes | dict[str, object],
    *,
    headers: httpx.Headers | dict[str, str] | None = None,
    token: str = TOKEN,
    previous: str | None = None,
) -> httpx.Response:
    app = create_app(token, previous_service_token=previous)
    transport = httpx.ASGITransport(app=app)

    async def call() -> httpx.Response:
        async with httpx.AsyncClient(
            transport=transport, base_url="http://ai-engine.test"
        ) as gateway:
            if isinstance(body, bytes):
                return await gateway.post(
                    "/v1/render/quote",
                    content=body,
                    headers=headers if headers is not None else HEADER,
                )
            return await gateway.post(
                "/v1/render/quote",
                json=body,
                headers=headers if headers is not None else HEADER,
            )

    return asyncio.run(call())


def test_render_quote_returns_valid_pdf() -> None:
    response = post_render(fixture_text("render", "quote_request.json").encode())

    assert response.status_code == 200
    result = response.json()
    assert set(result) == {"pdf_b64"}
    pdf = base64.b64decode(result["pdf_b64"], validate=True)
    assert pdf.startswith(b"%PDF-")
    assert len(pdf) < 16 << 20


def test_render_quote_accepts_previous_service_token() -> None:
    response = post_render(
        {"correlation_id": "not-a-uuid"},
        headers={"X-Internal-Service-Key": PREVIOUS},
        previous=PREVIOUS,
    )

    # The rotated credential authenticates; the malformed body is what fails.
    assert response.status_code == 422
    assert response.json() == {"error": "invalid_render_request"}


def test_render_quote_rejects_missing_bad_and_duplicate_auth() -> None:
    body = fixture_text("render", "quote_request.json").encode()

    assert post_render(body, headers={}).status_code == 401
    assert (
        post_render(body, headers={"X-Internal-Service-Key": "wrong"}).status_code
        == 401
    )
    duplicate = httpx.Headers(
        [
            (b"x-internal-service-key", TOKEN.encode()),
            (b"x-internal-service-key", PREVIOUS.encode()),
        ]
    )
    assert post_render(body, headers=duplicate).status_code == 401


def test_render_quote_rejects_invalid_shapes() -> None:
    no_groups = quote_request()
    quote = no_groups["quote"]
    assert isinstance(quote, dict)
    del quote["commercial_groups"]

    missing_version = quote_request()
    quote = missing_version["quote"]
    assert isinstance(quote, dict)
    del quote["pricing_envelope_version"]

    nested_tenant = quote_request()
    quote = nested_tenant["quote"]
    assert isinstance(quote, dict)
    quote["organization_id"] = "5f021e5d-cdce-4a24-919f-7c742c34c138"
    org = nested_tenant["org"]
    assert isinstance(org, dict)
    org["organization_id"] = "5f021e5d-cdce-4a24-919f-7c742c34c138"

    bad_decimal = quote_request()
    quote = bad_decimal["quote"]
    assert isinstance(quote, dict)
    groups = quote["commercial_groups"]
    assert isinstance(groups, list)
    group = groups[0]
    assert isinstance(group, dict)
    group["sell_original"] = "1,033.03"

    bad_json = b'{"correlation_id": '

    for body in (no_groups, missing_version, nested_tenant, bad_decimal, bad_json):
        response = post_render(body)
        assert response.status_code == 422
        assert response.json() == {"error": "invalid_render_request"}


def test_render_quote_bounds_the_body() -> None:
    oversized = b" " * (512 * 1024 + 1)

    response = post_render(oversized)

    assert response.status_code == 413
    assert response.json() == {"error": "request_too_large"}


def test_quote_html_renders_pinned_groups_only() -> None:
    request = RenderRequest.model_validate(quote_request())

    html = quote_html(request)

    # Sell-side pinned payload, pt-BR formatting — each row and the
    # group subtotal are asserted tag-scoped so a swapped or missing
    # amount cannot pass.
    assert re.search(
        r'<td>Ocean freight</td>\s*<td class="amount">USD 1\.001,02</td>', html
    )
    assert re.search(
        r'<td>Premium freight service</td>\s*<td class="amount">USD 32,01</td>',
        html,
    )
    assert html.count('<div class="subtotal">Subtotal: USD 1.033,03</div>') == 1
    assert html.count('<div class="subtotal">Subtotal: R$ 1.750,45</div>') == 1
    assert "R$ 1.750,45" in html
    assert "15/03/2026" in html
    assert "CNSHA" in html
    assert "BRSSZ" in html
    assert "Frete internacional" in html
    assert "Taxas locais" in html
    assert "Acme Logistics" in html
    assert "Acme Ops" in html
    # Tenant HTML is text, never markup.
    assert "&lt;img" in html
    assert '<img src="https://unsafe.invalid/test">' not in html
    # Internal figures never reach the document: net cost, BRL sell,
    # the BRL grand total and the FX rate are absent.
    assert "900" not in html
    assert "4.905" not in html
    assert "4905" not in html
    assert "6.655" not in html
    assert "6655" not in html
    assert "5,45" not in html
    assert "5.45" not in html
    assert "total_brl" not in html
    assert "fx" not in html.lower()
    # Internal codes never print: pricing warnings, assumptions and
    # line flags are wire-only fields.
    assert "CARRIER_OFFER_EXPIRED_FALLBACK" not in html
    assert "TAXES_EXCLUDED" not in html
    assert "MIN_MARKUP_APPLIED" not in html


def test_quote_html_rejects_invalid_brand_color() -> None:
    request = RenderRequest.model_validate(quote_request())
    request.branding["primary_color"] = '";background:url(https://evil.invalid/x);x="'

    html = quote_html(request)

    assert "evil.invalid" not in html
    assert "#14314F" in html


def test_render_quote_v2_returns_valid_pdf() -> None:
    response = post_render(quote_request_v2())

    assert response.status_code == 200
    pdf = base64.b64decode(response.json()["pdf_b64"], validate=True)
    assert pdf.startswith(b"%PDF-")
    assert len(pdf) < 16 << 20


def test_quote_html_v2_renders_clean_usd_only() -> None:
    request = RenderRequest.model_validate(quote_request_v2())

    html = quote_html(request)

    assert re.search(
        r'<td>Ocean freight</td>\s*<td class="amount">USD 1\.150,00</td>', html
    )
    assert re.search(
        r'<td>Terminal handling</td>\s*<td class="amount">USD 300,00</td>', html
    )
    assert html.count('<div class="subtotal">Subtotal: USD 1.150,00</div>') == 1
    assert html.count('<div class="subtotal">Subtotal: USD 450,00</div>') == 1
    assert '<div class="total">Total: USD 1.600,00</div>' in html
    assert "16/03/2026" in html
    # D8: the customer document is commercial USD only — no original-currency
    # provenance, conversion rate, spread or explanatory footnote.
    assert "R$" not in html
    assert "PTAX" not in html
    assert "fx" not in html.lower()
    assert "spread" not in html.lower()
    assert "provenan" not in html.lower()
    assert "sell_original" not in html


def test_render_quote_v2_accepts_empty_nothing_payable() -> None:
    payload = quote_request_v2()
    quote = payload["quote"]
    assert isinstance(quote, dict)
    quote.update(commercial_groups=[], total_usd="0.00", incoterm="DDP")

    response = post_render(payload)

    assert response.status_code == 200
    request = RenderRequest.model_validate(payload)
    html = quote_html(request)
    assert "Nenhuma cobran&ccedil;a se aplica a esta cota&ccedil;&atilde;o." in html
    assert '<div class="total">Total: USD 0,00</div>' in html
    assert "Subtotal:" not in html


@pytest.mark.parametrize(
    "field,value",
    [
        ("lines", []),
        ("warnings", []),
        ("assumptions", []),
        ("total_brl", "0"),
        ("overall_confidence", "0.9"),
    ],
)
def test_render_quote_v2_rejects_internal_wire_fields(
    field: str, value: object
) -> None:
    payload = quote_request_v2()
    quote = payload["quote"]
    assert isinstance(quote, dict)
    quote[field] = value

    response = post_render(payload)

    assert response.status_code == 422
    assert response.json() == {"error": "invalid_render_request"}


def test_render_quote_v2_rejects_legacy_or_noncanonical_amounts() -> None:
    legacy_amount = quote_request_v2()
    quote = legacy_amount["quote"]
    assert isinstance(quote, dict)
    groups = quote["commercial_groups"]
    assert isinstance(groups, list)
    group = groups[0]
    assert isinstance(group, dict)
    group["sell_original"] = group.pop("sell_amount")

    non_usd = quote_request_v2()
    quote = non_usd["quote"]
    assert isinstance(quote, dict)
    groups = quote["commercial_groups"]
    assert isinstance(groups, list)
    group = groups[0]
    assert isinstance(group, dict)
    group["currency"] = "EUR"

    out_of_order = quote_request_v2()
    quote = out_of_order["quote"]
    assert isinstance(quote, dict)
    groups = quote["commercial_groups"]
    assert isinstance(groups, list)
    groups.reverse()

    missing_total = quote_request_v2()
    quote = missing_total["quote"]
    assert isinstance(quote, dict)
    del quote["total_usd"]

    for body in (legacy_amount, non_usd, out_of_order, missing_total):
        response = post_render(body)
        assert response.status_code == 422
        assert response.json() == {"error": "invalid_render_request"}


def test_render_quote_accepts_empty_pinned_prices() -> None:
    # A pinned nothing-payable result (Core decides the business case;
    # the engine only sees empty arrays plus a zero total).
    payload = quote_request()
    quote = payload["quote"]
    assert isinstance(quote, dict)
    quote.update(
        lines=[],
        commercial_groups=[],
        total_brl="0",
        incoterm="DDP",
        assumptions=["DDP_NOTHING_PAYABLE"],
    )

    response = post_render(payload)

    assert response.status_code == 200
    pdf = base64.b64decode(response.json()["pdf_b64"], validate=True)
    assert pdf.startswith(b"%PDF-")
    request = RenderRequest.model_validate(payload)
    html = quote_html(request)
    assert "Nenhuma cobran&ccedil;a se aplica a esta cota&ccedil;&atilde;o." in html
    assert "Subtotal:" not in html
    assert "USD" not in html
    assert "R$" not in html


@pytest.mark.parametrize(
    "lines,groups,total",
    [
        (
            [
                {
                    "category": "SURCHARGE",
                    "description": "x",
                    "original_currency": "BRL",
                    "original_amount": "10",
                    "fx_rate_used": "1",
                    "sell_amount_brl": "10",
                    "flags": [],
                }
            ],
            [],
            "10",
        ),
        (
            [],
            [
                {
                    "group": "LOCAL_FEES",
                    "currency": "BRL",
                    "sell_original": "10.00",
                    "lines": [{"description": "x", "sell_original": "10.00"}],
                }
            ],
            "10",
        ),
        ([], [], "10.00"),
    ],
    ids=["lines_without_groups", "groups_without_lines", "empty_nonzero_total"],
)
def test_render_quote_rejects_inconsistent_empty_pricing(
    lines: list[object], groups: list[object], total: str
) -> None:
    payload = quote_request()
    quote = payload["quote"]
    assert isinstance(quote, dict)
    quote.update(lines=lines, commercial_groups=groups, total_brl=total, incoterm="DDP")

    response = post_render(payload)

    assert response.status_code == 422
    assert response.json() == {"error": "invalid_render_request"}


@pytest.mark.parametrize("category", ["INSURANCE", "DESTINATION_CHARGES"])
def test_render_quote_accepts_all_core_categories(category: str) -> None:
    payload = quote_request()
    quote = payload["quote"]
    assert isinstance(quote, dict)
    lines = quote["lines"]
    assert isinstance(lines, list)
    line = lines[1]
    assert isinstance(line, dict)
    line["category"] = category

    assert post_render(payload).status_code == 200


@pytest.mark.parametrize("field", ["name", "from_name", "reply_to"])
def test_render_org_requires_display_fields(field: str) -> None:
    payload = quote_request()
    org = payload["org"]
    assert isinstance(org, dict)
    del org[field]

    response = post_render(payload)

    assert response.status_code == 422
    assert response.json() == {"error": "invalid_render_request"}


class FailingPdfRenderer:
    """Named fake whose render always raises — proves the log stays terse."""

    def __call__(self, request: RenderRequest) -> bytes:
        raise RuntimeError("private render error detail")


def test_render_failure_logs_exception_class_without_details(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    monkeypatch.setattr("server.app.render_pdf", FailingPdfRenderer())
    logger = logging.getLogger("quotepilot.ai_engine.requests")
    response = post_render(quote_request())
    assert response.status_code == 500
    assert response.json() == {"error": "render_failed"}
    records = [
        record
        for record in caplog.records
        if record.name == logger.name and record.levelno == logging.WARNING
    ]
    assert len(records) == 1
    assert json.loads(records[0].getMessage()) == {
        "correlation_id": quote_request()["correlation_id"],
        "route": "/v1/render/quote",
        "error_class": "RuntimeError",
    }
    assert "private render error detail" not in caplog.text
