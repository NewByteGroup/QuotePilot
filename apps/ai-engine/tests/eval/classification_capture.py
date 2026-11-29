"""Capture classifications for the checked-in synthetic corpus."""

from __future__ import annotations

import argparse
import asyncio
import json
from typing import TypedDict
from uuid import NAMESPACE_URL, uuid5

from connectors.openrouter import OpenRouterClient, OpenRouterError
from connectors.openrouter.inbox_classifier import (
    Classification,
    ClassifyRequest,
    InboxClassifier,
)
from tests.eval.extraction_scoring import CORPUS, Example, load_corpus

_MAX_CALLS = 5
# Match the classify wire contract's UTF-8 body cap.
_BODY_BYTES = 16 * 1024


class CaptureInputError(ValueError):
    """An invalid corpus with a diagnostic that omits message content."""


class Prediction(TypedDict):
    classification: Classification


def _request(example: Example) -> ClassifyRequest:
    headers, separator, body = example.body.partition("\n\n")
    values = dict(line.split(": ", 1) for line in headers.splitlines() if ": " in line)
    if not separator or not values.get("Subject", "").strip():
        raise CaptureInputError(
            f"{example.gold.email}: expected a Subject header "
            "and a blank line before each body"
        )
    return ClassifyRequest(
        correlation_id=uuid5(NAMESPACE_URL, example.gold.email),
        subject=values["Subject"],
        sender=values.get("From", "shipper@example.invalid"),
        body_text=body.encode("utf-8")[:_BODY_BYTES].decode("utf-8", errors="ignore"),
        attachment_metas=(),
    )


async def capture(
    rows: list[Example], classifier: InboxClassifier
) -> dict[str, Prediction]:
    """Return scorer-ready predictions, e.g. ``await capture(rows, classifier)``."""
    if not 1 <= len(rows) <= _MAX_CALLS:
        raise CaptureInputError(
            f"corpus has {len(rows)} cases; expected 1 to {_MAX_CALLS} "
            "within the live request cap"
        )
    if len({row.gold.email for row in rows}) != len(rows):
        raise CaptureInputError(f"expected {len(rows)} unique corpus case IDs")
    requests = [(row.gold.email, _request(row)) for row in rows]
    return {
        email: {"classification": await classifier.classify(request)}
        for email, request in requests
    }


async def _live(rows: list[Example]) -> dict[str, Prediction]:
    async with OpenRouterClient.from_env() as client:
        return await capture(rows, InboxClassifier(client))


def _main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--live", action="store_true", help="allow up to five API calls"
    )
    args = parser.parse_args()
    if not args.live:
        parser.error("pass --live to authorize OpenRouter calls for synthetic emails")
    try:
        result = asyncio.run(_live(load_corpus(CORPUS)))
    except (OSError, OpenRouterError, ValueError) as exc:
        detail = str(exc) if isinstance(exc, CaptureInputError) else type(exc).__name__
        parser.exit(1, f"Capture failed ({detail}); no output emitted.\n")
    output = {
        email: {"classification": row["classification"].model_dump(mode="json")}
        for email, row in result.items()
    }
    print(json.dumps(output, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(_main())
