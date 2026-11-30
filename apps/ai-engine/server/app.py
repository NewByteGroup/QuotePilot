"""Private FastAPI host for core-api's internal calls.

The host exposes ``POST /v1/classify``, ``POST /v1/extract`` and
``POST /v1/render/quote`` for core-api inside the private service
boundary. It authenticates one static service header, bounds the raw
HTTP body before JSON validation, delegates email semantics to
``ClassifyRequest``/``InboxClassifier`` and document semantics to
``render.document``, and returns a fixed error contract without logging
payloads or secrets.
"""

from __future__ import annotations

import asyncio
import hmac
import json
import logging
import os
import sys
from base64 import b64encode
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from pathlib import Path
from time import perf_counter
from uuid import UUID

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse
from pydantic import ValidationError
from starlette.concurrency import run_in_threadpool
from starlette.requests import ClientDisconnect

from connectors.carrier_offers import (
    CarrierOfferProvider,
    CarrierOfferSearchRequest,
)
from connectors.openrouter import (
    OpenRouterApiError,
    OpenRouterClient,
    OpenRouterError,
    OpenRouterSchemaError,
    OpenRouterTransportError,
)
from connectors.openrouter.inbox_classifier import (
    JEV_MODEL,
    Classification,
    ClassifyRequest,
    InboxClassifier,
)
from connectors.openrouter.rfq_candidates import EXTRACTION_MODEL
from render.document import render_pdf
from render.models import RenderRequest
from server.extraction import (
    AUDITOR_MODEL,
    DevReferenceData,
    ExtractionResult,
    ExtractRequest,
    ReferenceData,
    RFQExtraction,
)

_MAX_REQUEST_BYTES = 128 * 1024
_CARRIER_OFFER_PATH = "/v1/carrier-offers/search"
_ANSWER_TIMEOUT_SECONDS = 45
_FALLBACK_MODEL = "perplexity/pplx-decider-flash-v1.2"
_PRIMARY_TIMEOUT_SECONDS = 25
_LOG = logging.getLogger("quotepilot.ai_engine.requests")
_SERVICE_HEADER = "X-Internal-Service-Key"


class RequestTooLarge(ValueError):
    """The request exceeds the HTTP body limit."""


async def _bounded_body(request: Request, limit: int = _MAX_REQUEST_BYTES) -> bytes:
    body = bytearray()
    async for chunk in request.stream():
        if len(body) + len(chunk) > limit:
            raise RequestTooLarge
        body.extend(chunk)
    return bytes(body)


def _error(status: int, code: str) -> JSONResponse:
    return JSONResponse({"error": code}, status_code=status)


def _authorized(request: Request, expected: tuple[bytes, ...]) -> bool:
    headers = request.headers.getlist(_SERVICE_HEADER)
    if len(headers) != 1:
        return False
    supplied = headers[0].encode("latin-1")
    matched = False
    for token in expected:
        matched |= hmac.compare_digest(supplied, token)
    return matched


def _get_classifier(request: Request) -> InboxClassifier:
    active: InboxClassifier = request.app.state.classifier
    return active


def _get_fallback(request: Request) -> InboxClassifier | None:
    fallback: InboxClassifier | None = request.app.state.fallback_classifier
    return fallback


def _get_extractor(request: Request) -> RFQExtraction | None:
    extractor: RFQExtraction | None = request.app.state.extractor
    return extractor


async def _classify_with_fallback(
    primary: InboxClassifier,
    fallback: InboxClassifier | None,
    email: ClassifyRequest,
) -> Classification:
    if fallback is None:
        return await primary.classify(email)
    try:
        async with asyncio.timeout(_PRIMARY_TIMEOUT_SECONDS):
            return await primary.classify(email)
    except (TimeoutError, OpenRouterTransportError):
        pass
    except OpenRouterApiError as exc:
        if exc.status not in (408, 425, 429) and not 500 <= exc.status <= 599:
            raise
    return await fallback.classify(email)


async def _call_classifier(
    classifier: InboxClassifier,
    email: ClassifyRequest,
    fallback: InboxClassifier | None,
) -> Classification | JSONResponse:
    try:
        async with asyncio.timeout(_ANSWER_TIMEOUT_SECONDS):
            return await _classify_with_fallback(classifier, fallback, email)
    except TimeoutError:
        return _error(504, "classification_timeout")
    except OpenRouterSchemaError:
        return _error(502, "invalid_provider_response")
    except OpenRouterApiError as exc:
        if exc.status == 429:
            return _error(429, "classification_rate_limited")
        return _error(503, "classification_unavailable")
    except OpenRouterError:
        return _error(503, "classification_unavailable")


async def _call_extractor(
    extractor: RFQExtraction, email: ExtractRequest
) -> ExtractionResult | JSONResponse:
    try:
        async with asyncio.timeout(_ANSWER_TIMEOUT_SECONDS):
            return await extractor.extract(email)
    except TimeoutError:
        return _error(504, "extraction_timeout")
    except OpenRouterSchemaError:
        return _error(502, "invalid_provider_response")
    except OpenRouterApiError as exc:
        if exc.status == 429:
            return _error(429, "extraction_rate_limited")
        return _error(503, "extraction_unavailable")
    except OpenRouterError:
        return _error(503, "extraction_unavailable")


def _log_request(
    correlation_id: UUID,
    route: str,
    result: Classification | ExtractionResult | JSONResponse,
    started: float,
) -> None:
    status = result.status_code if isinstance(result, JSONResponse) else 200
    payload = {
        "correlation_id": str(correlation_id),
        "route": route,
        "status": status,
        "latency_ms": round((perf_counter() - started) * 1000, 2),
    }
    _LOG.info("%s", json.dumps(payload))


def _configure_request_logger() -> None:
    if _LOG.handlers:
        return
    handler = logging.StreamHandler(sys.stdout)
    handler.setFormatter(logging.Formatter("%(message)s"))
    _LOG.addHandler(handler)
    _LOG.setLevel(logging.INFO)
    _LOG.propagate = False


def _check_token(service_token: str, name: str) -> bytes:
    if not service_token or any(not 33 <= ord(char) <= 126 for char in service_token):
        raise ValueError(f"{name} must contain nonempty visible ASCII without spaces")
    return service_token.encode("ascii")


def create_app(
    service_token: str,
    *,
    previous_service_token: str | None = None,
    classifier: InboxClassifier | None = None,
    fallback_classifier: InboxClassifier | None = None,
    extractor: RFQExtraction | None = None,
    carrier_offer_provider: CarrierOfferProvider | None = None,
) -> FastAPI:
    """Build the private classify host.

    Example:
        >>> app = create_app(token, classifier=adapter)
    """
    expected: tuple[bytes, ...] = (
        _check_token(service_token, "AI_ENGINE_SERVICE_TOKEN"),
    )
    if previous_service_token is not None:
        expected += (
            _check_token(previous_service_token, "AI_ENGINE_PREVIOUS_SERVICE_TOKEN"),
        )
    app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None, lifespan=_lifespan)
    app.state.classifier = classifier
    app.state.fallback_classifier = fallback_classifier
    app.state.extractor = extractor
    _mount_classify(app, expected)
    _mount_extract(app, expected)
    _mount_render(app, expected)
    _mount_carrier_offer_search(app, expected, carrier_offer_provider)
    return app


def _load_reference_data() -> ReferenceData | DevReferenceData | None:
    path = os.getenv("AI_ENGINE_REFERENCE_DATA_PATH", "").strip()
    if os.getenv("AI_ENGINE_DEV_REFERENCE_DATA") == "true":
        if os.getenv("APP_ENV") != "demo" or path:
            raise ValueError(
                "AI_ENGINE_DEV_REFERENCE_DATA=true requires APP_ENV=demo "
                "and no AI_ENGINE_REFERENCE_DATA_PATH"
            )
        return DevReferenceData(
            locodes=frozenset({"NLRTM", "BRSSZ", "DEHAM"}),
            ncm=frozenset({"87089990"}),
        )
    if not path:
        return None
    try:
        return ReferenceData.model_validate_json(Path(path).read_bytes())
    except (OSError, ValidationError):
        raise ValueError(
            "invalid AI_ENGINE_REFERENCE_DATA_PATH or reference dataset"
        ) from None


def _extractor_from_env(client: OpenRouterClient) -> RFQExtraction | None:
    refs = _load_reference_data()
    if refs is None:
        return None
    return RFQExtraction(
        client,
        refs,
        extractor_model=os.getenv("AI_UC2_RFQ_PRIMARY_MODEL", "").strip()
        or EXTRACTION_MODEL,
        auditor_model=os.getenv("AI_UC4_AUDITOR_PRIMARY_MODEL", "").strip()
        or AUDITOR_MODEL,
    )


def _configure_runtime(app: FastAPI, client: OpenRouterClient) -> None:
    model = os.getenv("AI_UC1_CLASSIFY_PRIMARY_MODEL", "").strip() or JEV_MODEL
    fallback_model = os.getenv(
        "AI_UC1_CLASSIFY_FALLBACK_MODEL", _FALLBACK_MODEL
    ).strip()
    app.state.classifier = InboxClassifier(client, model=model)
    app.state.fallback_classifier = (
        InboxClassifier(client, model=fallback_model)
        if fallback_model and fallback_model != model
        else None
    )


@asynccontextmanager
async def _lifespan(app: FastAPI) -> AsyncIterator[None]:
    if app.state.classifier is not None:
        yield
        return
    injected_extractor: RFQExtraction | None = app.state.extractor
    async with OpenRouterClient.from_env() as client:
        try:
            _configure_runtime(app, client)
            app.state.extractor = (
                injected_extractor
                if injected_extractor is not None
                else _extractor_from_env(client)
            )
            yield
        finally:
            app.state.classifier = None
            app.state.fallback_classifier = None
            app.state.extractor = injected_extractor


def _mount_classify(app: FastAPI, expected: tuple[bytes, ...]) -> None:
    @app.post("/v1/classify", response_model=Classification)
    async def classify(request: Request) -> Classification | JSONResponse:
        started = perf_counter()
        if not _authorized(request, expected):
            return _error(401, "unauthorized")
        try:
            email = ClassifyRequest.model_validate_json(await _bounded_body(request))
        except RequestTooLarge:
            return _error(413, "request_too_large")
        except (ValueError, ClientDisconnect):
            return _error(422, "invalid_classify_request")
        fallback = _get_fallback(request)
        result = await _call_classifier(_get_classifier(request), email, fallback)
        _log_request(email.correlation_id, "/v1/classify", result, started)
        return result


def _mount_extract(app: FastAPI, expected: tuple[bytes, ...]) -> None:
    @app.post(
        "/v1/extract", response_model=ExtractionResult, response_model_exclude_none=True
    )
    async def extract(request: Request) -> ExtractionResult | JSONResponse:
        started = perf_counter()
        if not _authorized(request, expected):
            return _error(401, "unauthorized")
        try:
            email = ExtractRequest.model_validate_json(
                await _bounded_body(request, 512 * 1024)
            )
        except RequestTooLarge:
            return _error(413, "request_too_large")
        except (ValueError, ClientDisconnect):
            return _error(422, "invalid_extract_request")
        if email.classification.label != "RFQ" or email.parsed_markdown:
            return _error(422, "invalid_extract_request")
        extractor = _get_extractor(request)
        if extractor is None:
            return _error(503, "extraction_reference_data_unavailable")
        result = await _call_extractor(extractor, email)
        _log_request(email.correlation_id, "/v1/extract", result, started)
        return result


async def _render_quote(document: RenderRequest) -> JSONResponse:
    # The PDF is the only artifact on this route — email_html stays
    # absent while S5 owns the send body (see ai-engine.yaml).
    try:
        pdf = await run_in_threadpool(render_pdf, document)
    except Exception as exc:
        # Exception class only — the message may carry tenant content.
        _LOG.warning(
            "%s",
            json.dumps(
                {
                    "correlation_id": str(document.correlation_id),
                    "route": "/v1/render/quote",
                    "error_class": type(exc).__name__,
                }
            ),
        )
        return _error(500, "render_failed")
    return JSONResponse({"pdf_b64": b64encode(pdf).decode("ascii")})


def _mount_render(app: FastAPI, expected: tuple[bytes, ...]) -> None:
    @app.post("/v1/render/quote")
    async def render_quote(request: Request) -> JSONResponse:
        started = perf_counter()
        if not _authorized(request, expected):
            return _error(401, "unauthorized")
        try:
            document = RenderRequest.model_validate_json(
                await _bounded_body(request, 512 * 1024)
            )
        except RequestTooLarge:
            return _error(413, "request_too_large")
        except (ValueError, ClientDisconnect):
            return _error(422, "invalid_render_request")
        response = await _render_quote(document)
        # Logs carry correlation/status/timing only — never payloads.
        _log_request(document.correlation_id, "/v1/render/quote", response, started)
        return response


def _log_carrier_offer_error(correlation_id: UUID, exc: Exception) -> None:
    # Exception class only — the message may carry carrier credentials.
    _LOG.warning(
        "%s",
        json.dumps(
            {
                "correlation_id": str(correlation_id),
                "route": _CARRIER_OFFER_PATH,
                "error_class": type(exc).__name__,
            }
        ),
    )


async def _call_carrier_offer_provider(
    provider: CarrierOfferProvider, query: CarrierOfferSearchRequest
) -> JSONResponse:
    try:
        result = await provider.search(query)
        return JSONResponse(result.model_dump(mode="json"))
    except Exception as exc:
        _log_carrier_offer_error(query.correlation_id, exc)
        return _error(502, "carrier_offer_search_failed")


async def _search_carrier_offer(
    provider: CarrierOfferProvider | None, query: CarrierOfferSearchRequest
) -> JSONResponse:
    if provider is None:
        return _error(503, "carrier_offer_provider_unavailable")
    return await _call_carrier_offer_provider(provider, query)


async def _parse_carrier_offer_request(
    request: Request,
) -> CarrierOfferSearchRequest | JSONResponse:
    try:
        return CarrierOfferSearchRequest.model_validate_json(
            await _bounded_body(request, 4096)
        )
    except RequestTooLarge:
        return _error(413, "request_too_large")
    except (ValueError, ClientDisconnect):
        return _error(422, "invalid_carrier_offer_request")


def _mount_carrier_offer_search(
    app: FastAPI,
    expected: tuple[bytes, ...],
    provider: CarrierOfferProvider | None,
) -> None:
    # Mount only; no build_app runtime injection — a provider is bound by a
    # live-wiring follow-up, and without one the route answers 503.

    @app.post(_CARRIER_OFFER_PATH)
    async def search_carrier_offer(request: Request) -> JSONResponse:
        started = perf_counter()
        if not _authorized(request, expected):
            return _error(401, "unauthorized")
        parsed = await _parse_carrier_offer_request(request)
        if isinstance(parsed, JSONResponse):
            return parsed
        response = await _search_carrier_offer(provider, parsed)
        _log_request(parsed.correlation_id, _CARRIER_OFFER_PATH, response, started)
        return response


def build_app() -> FastAPI:
    """Build from process configuration.

    Example:
        >>> uvicorn.run(
        ...     "server.app:build_app", factory=True, access_log=False
        ... )
    """
    app = create_app(
        os.getenv("AI_ENGINE_SERVICE_TOKEN", ""),
        previous_service_token=os.getenv("AI_ENGINE_PREVIOUS_SERVICE_TOKEN") or None,
    )
    _configure_request_logger()
    return app
