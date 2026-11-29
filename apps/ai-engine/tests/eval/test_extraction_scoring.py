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
