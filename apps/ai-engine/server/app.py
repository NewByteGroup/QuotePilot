"""Private FastAPI host for inbox classification.

The host exposes only ``POST /v1/classify`` for core-api inside the private
service boundary. It authenticates one static service header, bounds the raw
HTTP body before JSON validation, delegates email semantics to
``ClassifyRequest``/``InboxClassifier``, and returns a fixed error contract
without logging payloads or secrets.
"""

from __future__ import annotations

import asyncio
import hmac
import os
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse
from starlette.requests import ClientDisconnect

from connectors.openrouter import (
    OpenRouterApiError,
    OpenRouterClient,
    OpenRouterError,
    OpenRouterSchemaError,
)
from connectors.openrouter.inbox_classifier import (
    JEV_MODEL,
    Classification,
    ClassifyRequest,
    InboxClassifier,
)

_MAX_REQUEST_BYTES = 128 * 1024
_ANSWER_TIMEOUT_SECONDS = 45
_SERVICE_HEADER = "X-Internal-Service-Key"


class RequestTooLarge(ValueError):
    """The request exceeds the HTTP body limit."""


async def _bounded_body(request: Request) -> bytes:
    body = bytearray()
    async for chunk in request.stream():
        if len(body) + len(chunk) > _MAX_REQUEST_BYTES:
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


async def _call_classifier(
    classifier: InboxClassifier, email: ClassifyRequest
) -> Classification | JSONResponse:
    try:
        async with asyncio.timeout(_ANSWER_TIMEOUT_SECONDS):
            return await classifier.classify(email)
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


def _check_token(service_token: str, name: str) -> bytes:
    if not service_token or any(not 33 <= ord(char) <= 126 for char in service_token):
        raise ValueError(f"{name} must contain nonempty visible ASCII without spaces")
    return service_token.encode("ascii")


def create_app(
    service_token: str,
    *,
    previous_service_token: str | None = None,
    classifier: InboxClassifier | None = None,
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
    _mount_classify(app, expected)
    return app


@asynccontextmanager
async def _lifespan(app: FastAPI) -> AsyncIterator[None]:
    if app.state.classifier is not None:
        yield
        return
    model = os.getenv("AI_UC1_CLASSIFY_PRIMARY_MODEL", JEV_MODEL)
    async with OpenRouterClient.from_env() as client:
        app.state.classifier = InboxClassifier(client, model=model)
        try:
            yield
        finally:
            app.state.classifier = None


def _mount_classify(app: FastAPI, expected: tuple[bytes, ...]) -> None:
    @app.post("/v1/classify", response_model=Classification)
    async def classify(request: Request) -> Classification | JSONResponse:
        if not _authorized(request, expected):
            return _error(401, "unauthorized")
        try:
            email = ClassifyRequest.model_validate_json(await _bounded_body(request))
        except RequestTooLarge:
            return _error(413, "request_too_large")
        except (ValueError, ClientDisconnect):
            return _error(422, "invalid_classify_request")
        return await _call_classifier(_get_classifier(request), email)


def build_app() -> FastAPI:
    """Build from process configuration: ``uvicorn server.app:build_app --factory``."""
    return create_app(
        os.getenv("AI_ENGINE_SERVICE_TOKEN", ""),
        previous_service_token=os.getenv("AI_ENGINE_PREVIOUS_SERVICE_TOKEN") or None,
    )
