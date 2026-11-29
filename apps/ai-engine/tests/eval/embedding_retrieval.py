"""Measure retrieval on synthetic tariffs, independently of RFQ extraction."""

from __future__ import annotations

import argparse
import asyncio
import json
import math
from pathlib import Path
from statistics import mean
from typing import TypedDict

from pydantic import BaseModel, ConfigDict, ValidationError

from connectors.openrouter import EmbeddingRequest, OpenRouterClient
from connectors.openrouter.errors import OpenRouterError

MODEL = "qwen/qwen3-embedding-8b"
DIMENSIONS = 1024
TOP_K = 3
DATASET = Path(__file__).with_name("embedding_retrieval_v1.json")
type Vector = tuple[float, ...]


class VectorError(ValueError):
    """A vector cannot be used for this benchmark."""


class ModelPinError(ValueError):
    """The provider did not identify the requested model."""


class TextRow(BaseModel):
    """A synthetic search description with normalized matching codes."""

    model_config = ConfigDict(extra="forbid", frozen=True)
    id: str
    lane: tuple[str, str, str, str]
    text: str


class Query(TextRow):
    """A search description with human-authored relevant candidate IDs."""

    relevant: tuple[str, ...]


class Benchmark(BaseModel):
    """Versioned retrieval corpus, separate from the extraction labels."""

    model_config = ConfigDict(extra="forbid", frozen=True)
    version: str
    queries: tuple[Query, ...]
    candidates: tuple[TextRow, ...]


class Metrics(TypedDict):
    recall_at_3: float
    mrr: float


class CaseResult(TypedDict):
    query: str
    relevant: tuple[str, ...]
    baseline_order: list[str]
    embedding_order: list[str] | None


class Report(TypedDict):
    dataset: str
    model: str
    dimensions: int
    baseline: Metrics
    embedding: Metrics | None
    cases: list[CaseResult]


def load_benchmark() -> Benchmark:
    """Load and validate the checked-in corpus, e.g. ``load_benchmark()``."""
    benchmark = Benchmark.model_validate_json(DATASET.read_bytes())
    if not benchmark.queries or not benchmark.candidates:
        raise ValueError("benchmark must contain queries and candidates")
    rows = (*benchmark.queries, *benchmark.candidates)
    if len({row.id for row in rows}) != len(rows):
        raise ValueError("benchmark row IDs must be unique")
    for query in benchmark.queries:
        eligible = {row.id for row in eligible_candidates(benchmark, query)}
        gold = set(query.relevant)
        if not gold or len(gold) != len(query.relevant) or not gold <= eligible:
            raise ValueError(f"{query.id}: expected relevant IDs within {eligible}")
    return benchmark


def eligible_candidates(benchmark: Benchmark, query: Query) -> list[TextRow]:
    """Filter before ranking, e.g. ``eligible_candidates(corpus, query)``."""
    return sorted(
        (row for row in benchmark.candidates if row.lane == query.lane),
        key=lambda row: row.id,
    )


def unit_vector(values: list[float]) -> Vector:
    """Validate and normalize a vector, e.g. ``unit_vector(item.embedding)``."""
    if len(values) != DIMENSIONS or not all(map(math.isfinite, values)):
        raise VectorError(f"expected a finite vector with {DIMENSIONS} dimensions")
    norm = math.hypot(*values)
    if norm == 0 or not math.isfinite(norm):
        raise VectorError("expected a vector with finite, non-zero norm")
    return tuple(value / norm for value in values)


def _case(
    benchmark: Benchmark, query: Query, vectors: dict[str, Vector] | None
) -> CaseResult:
    ids = [row.id for row in eligible_candidates(benchmark, query)]
    ranked = None
    if vectors is not None:
        ranked = sorted(
            ids,
            key=lambda id_: (
                -math.fsum(
                    left * right
                    for left, right in zip(vectors[query.id], vectors[id_], strict=True)
                ),
                id_,
            ),
        )
    return {
        "query": query.id,
        "relevant": query.relevant,
        "baseline_order": ids,
        "embedding_order": ranked,
    }


def _metrics(rows: list[tuple[list[str], set[str]]]) -> Metrics:
    return {
        "recall_at_3": mean(
            len(set(order[:TOP_K]) & gold) / len(gold) for order, gold in rows
        ),
        "mrr": mean(
            next((1 / rank for rank, id_ in enumerate(order, 1) if id_ in gold), 0.0)
            for order, gold in rows
        ),
    }


def evaluate(benchmark: Benchmark, vectors: dict[str, Vector] | None) -> Report:
    """Score a loaded corpus; ``evaluate(corpus, None)`` measures the baseline."""
    if vectors is not None:
        expected_ids = {row.id for row in (*benchmark.queries, *benchmark.candidates)}
        if expected_ids - vectors.keys():
            raise VectorError("missing vector for a benchmark row")
    cases = [_case(benchmark, query, vectors) for query in benchmark.queries]
    baseline = [(case["baseline_order"], set(case["relevant"])) for case in cases]
    embedding = [
        (order, set(case["relevant"]))
        for case in cases
        if (order := case["embedding_order"]) is not None
    ]
    return {
        "dataset": benchmark.version,
        "model": MODEL,
        "dimensions": DIMENSIONS,
        "baseline": _metrics(baseline),
        "embedding": _metrics(embedding) if embedding else None,
        "cases": cases,
    }


def _check_model(reported: str) -> None:
    if not reported.isascii() or reported.lower() != MODEL:
        raise ModelPinError("embedding response did not identify the pinned model")


async def _fetch_vectors(benchmark: Benchmark) -> dict[str, Vector]:
    rows = (*benchmark.queries, *benchmark.candidates)
    async with OpenRouterClient.from_env() as client:
        reply = await client.embed(
            EmbeddingRequest(model=MODEL, input=[row.text for row in rows]),
            expected_dimensions=DIMENSIONS,
        )
    _check_model(reply.model)
    return {
        row.id: unit_vector(item.embedding)
        for row, item in zip(rows, reply.data, strict=True)
    }


def _main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--live", action="store_true", help="send synthetic texts to OpenRouter"
    )
    args = parser.parse_args()
    try:
        benchmark = load_benchmark()
        vectors = asyncio.run(_fetch_vectors(benchmark)) if args.live else None
        report = evaluate(benchmark, vectors)
    except (OSError, OpenRouterError, ValidationError, ValueError) as exc:
        # Upstream error strings may contain request material; print only the type.
        parser.exit(1, f"Eval failed ({type(exc).__name__}); no scores reported.\n")
    print(json.dumps(report, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(_main())
