import json
import subprocess
import sys
from pathlib import Path

import pytest
from pydantic import ValidationError

from tests.eval.extraction_scoring import (
    CORPUS,
    Actual,
    Example,
    Gold,
    load_corpus,
    parse_predictions,
    score,
)


def example() -> Example:
    return Example(
        Gold(
            email="rfq/example.eml.md",
            classification="RFQ",
            expected={"incoterm": "FOB", "equipment_or_unit": "40HC"},
            required_missing=["quantity"],
        ),
        "Incoterm: \uff26\uff2f\uff22.\nReference: 40HC.",
    )


def test_score_separates_values_evidence_and_fabrication() -> None:
    item = example()
    prediction = Actual.model_validate(
        {
            "classification": {"label": "RFQ"},
            "fields": {
                "incoterm": {
                    "value": "FOB",
                    "evidence": {
                        "source": "EMAIL_BODY",
                        "exact_quote": " INCOTERM: fob ",
                    },
                },
                "equipment_or_unit": {
                    "value": "40HC",
                    "evidence": {
                        "source": "ATTACHMENT:quote.pdf",
                        "exact_quote": "40HC",
                    },
                },
                "quantity": {"value": "1"},
            },
        }
    )
    report = score([item], {item.gold.email: prediction})
    assert report["routing_correct"] == 1
    assert report["expected_fields"] == 2
    assert report["correct_values"] == 2
    assert report["correct_values_with_located_quote"] == 1
    assert report["quotes_returned"] == 2
    assert report["quotes_located"] == 1
    assert report["required_missing_fields"] == 1
    assert report["fabricated_required_fields"] == 1


def test_wrong_route_counts_as_missed_extraction_end_to_end() -> None:
    item = example()
    prediction = Actual.model_validate({"classification": {"label": "OTHER"}})
    report = score([item], {item.gold.email: prediction})
    assert report["routing_correct"] == 0
    assert report["expected_fields"] == 2
    assert report["omitted_expected_fields"] == 2
    assert report["required_missing_fields"] == 1
    assert report["fabricated_required_fields"] == 0


def test_missing_and_extra_predictions_cannot_bias_the_aggregate() -> None:
    prediction = Actual.model_validate({"classification": {"label": "RFQ"}})
    with pytest.raises(ValueError, match="exactly match corpus"):
        score([example()], {"extra": prediction})


def test_json_number_is_not_a_normalized_field_value() -> None:
    with pytest.raises(ValidationError):
        Actual.model_validate(
            {
                "classification": {"label": "RFQ"},
                "fields": {"quantity": {"value": 2}},
            }
        )


def test_repository_corpus_loads() -> None:
    assert load_corpus(CORPUS)


def test_duplicate_predictions_are_rejected() -> None:
    with pytest.raises(ValueError, match="duplicate keys"):
        parse_predictions(
            b'{"example":{"classification":{"label":"RFQ"}},'
            b'"example":{"classification":{"label":"OTHER"}}}'
        )


@pytest.mark.parametrize("gold_route", ["RFQ", "TARIFF_UPDATE"])
def test_all_quote_coverage_is_independent_of_value_scoring(gold_route: str) -> None:
    item = example()
    if gold_route == "TARIFF_UPDATE":
        item = Example(
            Gold(
                email="tariff_update/example.eml.md",
                classification="TARIFF_UPDATE",
                expected={},
                required_missing=[],
            ),
            item.body,
        )
    evidence = {"source": "EMAIL_BODY", "exact_quote": "Reference: 40HC"}
    prediction = Actual.model_validate(
        {
            "classification": {"label": "RFQ"},
            "fields": {
                "incoterm": {"value": "CIF", "evidence": evidence},
                "gross_weight_kg": {"value": "1", "evidence": evidence},
            },
        }
    )
    report = score([item], {item.gold.email: prediction})
    assert report["routing_correct"] == (gold_route == "RFQ")
    assert report["correct_values_with_located_quote"] == 0
    assert report["quotes_returned"] == report["quotes_located"] == 2


def _run_cli(predictions: Path) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(CORPUS / "extraction_scoring.py"), str(predictions)],
        check=False,
        capture_output=True,
        text=True,
    )


def test_cli_outputs_json_for_complete_predictions(tmp_path: Path) -> None:
    predictions = tmp_path / "predictions.json"
    rows = load_corpus(CORPUS)
    payload = {row.gold.email: {"classification": {"label": "OTHER"}} for row in rows}
    predictions.write_text(json.dumps(payload), encoding="utf-8")
    result = _run_cli(predictions)
    assert result.returncode == 0
    assert result.stderr == ""
    assert json.loads(result.stdout)["cases"] == len(rows)


def test_cli_fails_without_output_on_incomplete_predictions(tmp_path: Path) -> None:
    predictions = tmp_path / "predictions.json"
    predictions.write_text("{}", encoding="utf-8")
    result = _run_cli(predictions)
    assert result.returncode == 1
    assert result.stdout == ""
    assert "prediction IDs must exactly match corpus IDs" in result.stderr
