"""Score saved classification and extraction outputs against labelled emails."""

from __future__ import annotations

import argparse
import json
import unicodedata
from dataclasses import asdict, dataclass
from pathlib import Path
from typing import Literal

from pydantic import BaseModel, ConfigDict, TypeAdapter, ValidationError

CORPUS = Path(__file__).parent
type Label = Literal["RFQ", "TARIFF_UPDATE", "OTHER"]


class ScoringInputError(ValueError):
    """An input error with a diagnostic that does not include prediction data."""


class Gold(BaseModel):
    """Manually curated labels for one email."""

    model_config = ConfigDict(extra="forbid", strict=True)
    email: str
    classification: Label
    expected: dict[str, str]
    required_missing: list[str]
    notes: str = ""


class Route(BaseModel):
    """The label projected from a classify response."""

    label: Label


class Evidence(BaseModel):
    """A field's claimed evidence source and quote."""

    source: str
    exact_quote: str


class Field(BaseModel):
    """The value and evidence projected from a field envelope."""

    value: str
    evidence: Evidence | None = None


class Actual(BaseModel):
    """The classifier label and optional persisted extraction fields."""

    model_config = ConfigDict(extra="forbid")
    classification: Route
    fields: dict[str, Field] | None = None


@dataclass(frozen=True)
class Example:
    """Gold labels paired with the exact text submitted to the pipeline."""

    gold: Gold
    body: str


@dataclass
class Counts:
    cases: int = 0
    routing_correct: int = 0
    expected_fields: int = 0
    correct_values: int = 0
    correct_values_with_located_quote: int = 0
    quotes_returned: int = 0
    quotes_located: int = 0
    omitted_expected_fields: int = 0
    required_missing_fields: int = 0
    fabricated_required_fields: int = 0


def _load_example(corpus: Path, label_file: Path) -> Example:
    try:
        gold = Gold.model_validate_json(label_file.read_bytes())
    except ValidationError as exc:
        raise ScoringInputError(f"{label_file.name}: invalid label schema") from exc
    route_dir = gold.classification.lower()
    parts = Path(gold.email).parts
    if len(parts) != 2 or parts[0] != route_dir or not parts[1].endswith(".eml.md"):
        raise ScoringInputError(f"{label_file.name}: invalid email path or category")
    missing = set(gold.required_missing)
    if len(missing) != len(gold.required_missing) or missing & gold.expected.keys():
        raise ScoringInputError(
            f"{label_file.name}: inconsistent required-missing fields"
        )
    if gold.classification != "RFQ" and (gold.expected or missing):
        raise ScoringInputError(
            f"{label_file.name}: extraction labels require RFQ routing"
        )
    body = (corpus / "emails" / gold.email).read_text(encoding="utf-8")
    return Example(gold=gold, body=body)


def load_corpus(corpus: Path) -> list[Example]:
    """Load labelled Markdown emails, e.g. ``load_corpus(CORPUS)``."""
    rows = [
        _load_example(corpus, path) for path in sorted(corpus.glob("labels/*.json"))
    ]
    if not rows or len({row.gold.email for row in rows}) != len(rows):
        raise ScoringInputError("corpus must have unique, nonempty email labels")
    files = {
        path.relative_to(corpus / "emails").as_posix()
        for path in (corpus / "emails").glob("*/*.eml.md")
    }
    if files != {row.gold.email for row in rows}:
        raise ScoringInputError("corpus emails and labels do not match")
    return rows


def _normalized(text: str) -> str:
    return " ".join(unicodedata.normalize("NFKC", text).casefold().split())


def _located(evidence: Evidence | None, normalized_body: str) -> bool:
    if evidence is None or evidence.source != "EMAIL_BODY":
        return False
    quote = _normalized(evidence.exact_quote)
    return bool(quote) and quote in normalized_body


def _score_example(counts: Counts, row: Example, predicted: Actual) -> None:
    counts.cases += 1
    counts.routing_correct += predicted.classification.label == row.gold.classification
    body = _normalized(row.body)
    _score_returned_quotes(counts, predicted.fields or {}, body)
    if row.gold.classification != "RFQ":
        return
    fields = (predicted.fields or {}) if predicted.classification.label == "RFQ" else {}
    counts.expected_fields += len(row.gold.expected)
    counts.required_missing_fields += len(row.gold.required_missing)
    counts.fabricated_required_fields += len(fields.keys() & row.gold.required_missing)
    for key, expected in row.gold.expected.items():
        result = fields.get(key)
        counts.omitted_expected_fields += result is None
        if result is not None and result.value == expected:
            counts.correct_values += 1
            counts.correct_values_with_located_quote += _located(result.evidence, body)


def _score_returned_quotes(counts: Counts, fields: dict[str, Field], body: str) -> None:
    for field in fields.values():
        if field.evidence is not None:
            counts.quotes_returned += 1
            counts.quotes_located += _located(field.evidence, body)


def score(corpus: list[Example], actual: dict[str, Actual]) -> dict[str, int]:
    """Count exact outcomes, e.g. ``score(load_corpus(CORPUS), predictions)``."""
    ids = {row.gold.email for row in corpus}
    if not ids or len(ids) != len(corpus) or ids != actual.keys():
        raise ScoringInputError("prediction IDs must exactly match corpus IDs")
    counts = Counts()
    for row in corpus:
        _score_example(counts, row, actual[row.gold.email])
    return asdict(counts)


def _unique_object(pairs: list[tuple[str, object]]) -> dict[str, object]:
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ScoringInputError("prediction JSON contains duplicate keys")
    return result


def parse_predictions(raw: bytes) -> dict[str, Actual]:
    """Read saved predictions, e.g. ``parse_predictions(path.read_bytes())``."""
    parsed = json.loads(raw, object_pairs_hook=_unique_object)
    return TypeAdapter(dict[str, Actual]).validate_python(parsed)


def _main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("predictions", type=Path)
    parser.add_argument("--corpus", type=Path, default=CORPUS)
    args = parser.parse_args()
    try:
        rows = load_corpus(args.corpus)
        predictions = parse_predictions(args.predictions.read_bytes())
        report = score(rows, predictions)
    except ScoringInputError as exc:
        parser.exit(1, f"Scoring failed: {exc}; no report emitted.\n")
    except json.JSONDecodeError as exc:
        parser.exit(
            1, f"Invalid prediction JSON at line {exc.lineno}, column {exc.colno}.\n"
        )
    except (OSError, ValueError) as exc:
        parser.exit(1, f"Scoring failed ({type(exc).__name__}); no report emitted.\n")
    print(json.dumps(report, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(_main())
