from math import inf

import pytest

from tests.eval.embedding_retrieval import (
    DIMENSIONS,
    MODEL,
    ModelPinError,
    _check_model,
    eligible_candidates,
    evaluate,
    load_benchmark,
    unit_vector,
)


def test_model_pin_accepts_provider_capitalization_only() -> None:
    _check_model(MODEL)
    _check_model("Qwen/Qwen3-Embedding-8B")
    with pytest.raises(ModelPinError):
        _check_model("Qwen/Qwen3-Embedding-4B")
    with pytest.raises(ModelPinError):
        _check_model(f"{MODEL}:latest")


def test_routes_and_equipment_filter_before_ranking() -> None:
    benchmark = load_benchmark()
    queries = {query.id: query for query in benchmark.queries}
    eligible = eligible_candidates(benchmark, queries["import-flexible"])
    assert [row.id for row in eligible] == ["i10", "i20", "i30", "i40"]


def test_ranking_and_metrics_with_known_vectors() -> None:
    benchmark = load_benchmark()
    query = next(row for row in benchmark.queries if row.id == "import-flexible")
    subset = benchmark.model_copy(update={"queries": (query,)})
    vectors = {
        row.id: unit_vector([0.0, 2.0] + [0.0] * (DIMENSIONS - 2))
        for row in (*subset.queries, *subset.candidates)
    }
    vectors["i10"] = unit_vector([1.0, 0.0] + [0.0] * (DIMENSIONS - 2))
    vectors["i20"] = vectors["i10"]
    vectors["i30"] = unit_vector([1.0, 1.0] + [0.0] * (DIMENSIONS - 2))
    report = evaluate(subset, vectors)
    assert report["baseline"] == {"recall_at_3": 0.5, "mrr": 1 / 3}
    assert report["embedding"] == {"recall_at_3": 1.0, "mrr": 1.0}
    assert report["cases"][0]["embedding_order"] == ["i40", "i30", "i10", "i20"]


def test_baseline_does_not_claim_embedding_results() -> None:
    report = evaluate(load_benchmark(), None)
    assert report["embedding"] is None
    assert report["model"] == MODEL
    assert len(report["cases"]) == 4


def test_partial_vector_batch_cannot_report_embedding_scores() -> None:
    with pytest.raises(ValueError, match="missing vector"):
        evaluate(load_benchmark(), {})


@pytest.mark.parametrize(
    "raw",
    [[1.0], [0.0] * DIMENSIONS, [inf] + [0.0] * (DIMENSIONS - 1)],
)
def test_invalid_vectors_fail_closed(raw: list[float]) -> None:
    with pytest.raises(ValueError, match="vector"):
        unit_vector(raw)
