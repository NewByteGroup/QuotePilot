"""Behavior tests for the hand-written JSON Schemas under schemas/.

These prove the contract accepts the shapes the pipelines are specified to
emit (RFC-001 section 4/5, RFC-004 section 3) — e.g. an AIR tariff row priced
per kilogram with equipment_or_unit "KG", and the optional declared
freight/insurance inputs to the import CIF base. They run on the system
python3 (same interpreter the Makefile `check` target uses) plus the
jsonschema package: python3 tests/test_contract_schemas.py -v
"""

import json
import unittest
from copy import deepcopy
from pathlib import Path

import jsonschema
import yaml
from openapi_schema_validator import OAS30Validator
from referencing import Registry, Resource
from referencing.jsonschema import DRAFT202012

SCHEMAS_DIR = Path(__file__).resolve().parents[1] / "schemas"


def _load(name: str) -> dict:
    return json.loads((SCHEMAS_DIR / name).read_text(encoding="utf-8"))


_COMMON = _load("common.schema.json")
_EXTRACTION = _load("extraction_result.schema.json")
_TARIFFS = _load("private_tariffs.schema.json")
_CONNECTOR = _load("connector_output.schema.json")

# Relative $refs ("./common.schema.json#/$defs/...") resolve against each
# schema's $id, so the registry maps every contract's canonical URI.
_REGISTRY = Registry().with_resources(
    [
        (schema["$id"], Resource.from_contents(schema, DRAFT202012))
        for schema in (_COMMON, _EXTRACTION, _TARIFFS, _CONNECTOR)
    ]
)


def _validator(schema: dict) -> jsonschema.Draft202012Validator:
    return jsonschema.Draft202012Validator(schema, registry=_REGISTRY)


def _field_value(value: str, quote: str = "as written in the email") -> dict:
    """A valid FieldValue envelope (common.schema.json $defs/FieldValue)."""
    return {
        "value": value,
        "evidence": {"source": "EMAIL_BODY", "exact_quote": quote},
        "inferred": False,
        "confidence": 0.9,
        "reasons": [],
    }


def _extraction(fields: dict) -> dict:
    """A minimal valid ExtractionResult carrying the given fields object."""
    return {
        "contract_version": "1.0.0",
        "classification": {
            "label": "RFQ",
            "probabilities": {"RFQ": 0.9, "TARIFF_UPDATE": 0.05, "OTHER": 0.05},
        },
        "fields": fields,
        "reference_dataset_version": "2026-11-10",
        "model_info": {
            "extractor_model": "anthropic/claude-haiku-5.5",
            "auditor_model": "perplexity/pplx-decider-v1.2",
        },
    }


def _air_tariff_row(equipment_or_unit: str) -> dict:
    """A minimal valid priced PrivateTariff row (RFC-002 step 3 wire shape)."""
    return {
        "carrier_or_agent": "HAPAG",
        "modal": "AIR",
        "charge_category": "AIR_FREIGHT",
        "charge_code": "AIRF",
        "origin_locode": "DEHAM",
        "dest_locode": "BRGRU",
        "equipment_or_unit": equipment_or_unit,
        "is_removed": False,
        "currency": "USD",
        "net_amount": "4.20",
        "min_amount": "100.00",
        "valid_from": "2026-01-01",
        "valid_until": "2026-12-31",
        "search_description": "Air freight DEHAM-BRGRU per chargeable kg",
        "source": {
            "schema_version": 1,
            "kind": "RESEND_INBOUND",
            "ref": "resend_msg_123",
            "fetched_at": "2026-11-16T12:00:00Z",
            "content_hash": "9f86d081884c7d659a2feaa0c55ad015",
        },
    }


class EquipmentOrUnitTests(unittest.TestCase):
    """RFC-001 section 5: air freight is priced per chargeable kilogram, so
    KG must be a legal EquipmentOrUnit value on AIR tariff rows."""

    def setUp(self) -> None:
        self.tariffs = _validator(_TARIFFS)
        self.extraction = _validator(_EXTRACTION)

    def test_kg_validates_on_air_tariff_row(self) -> None:
        self.tariffs.validate(_air_tariff_row("KG"))

    def test_kg_validates_on_extraction_equipment_field(self) -> None:
        doc = _extraction({"equipment_or_unit": _field_value("KG", "per kg")})
        self.extraction.validate(doc)

    def test_unknown_unit_still_rejected_on_tariff_row(self) -> None:
        with self.assertRaises(jsonschema.ValidationError):
            self.tariffs.validate(_air_tariff_row("AWB"))


class DeclaredFreightInsuranceTests(unittest.TestCase):
    """RFC-001 section 4: under the CIF family the seller-paid freight and
    the declared insurance enter the import CIF base as document numbers,
    never as charge lines — extraction carries them as optional fields."""

    def setUp(self) -> None:
        self.validator = _validator(_EXTRACTION)

    def test_declared_fields_validate_as_decimal_strings(self) -> None:
        doc = _extraction(
            {
                "declared_freight_amount": _field_value("1200.50", "freight USD 1200.50"),
                "declared_freight_currency": _field_value("USD", "freight USD 1200.50"),
                "declared_insurance_amount": _field_value("0.00", "no insurance"),
                "declared_insurance_currency": _field_value("USD", "USD"),
            }
        )
        self.validator.validate(doc)

    def test_declared_fields_are_not_required(self) -> None:
        doc = _extraction(
            {
                "incoterm": _field_value("CIF", "CIF Santos"),
                "cargo_value_amount": _field_value("45000", "value 45000"),
                "cargo_value_currency": _field_value("USD", "USD"),
            }
        )
        self.validator.validate(doc)

    def test_declared_field_still_needs_a_valid_envelope(self) -> None:
        doc = _extraction(
            {
                "declared_freight_amount": {
                    "value": "1200.50",
                    # missing evidence/inferred/confidence/reasons
                }
            }
        )
        with self.assertRaises(jsonschema.ValidationError):
            self.validator.validate(doc)

    def test_declared_amount_rejects_non_string_value(self) -> None:
        """Money is a decimal string, never a JSON number (ADR-008)."""
        bad = _field_value(1200.50)  # type: ignore[arg-type]
        doc = _extraction({"declared_freight_amount": bad})
        with self.assertRaises(jsonschema.ValidationError):
            self.validator.validate(doc)


def _connector_output() -> dict:
    """A valid v1 ConnectorOutput (RFC-003 section 3 wire shape)."""
    return {
        "connector_slug": "santos_brasil_terminal",
        "parser_version": "2026-11-30.1",
        "source_url": "https://terminal.example.test/fees",
        "fetched_at": "2026-11-30T10:00:00Z",
        # sha256("test"), lowercase hex
        "source_content_hash": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
        "raw_content": "dGVzdA==",  # base64 "test"
        "schema_version": "1",
        "kind": "terminal_storage_bands",
        "rates": [
            {
                "location": "BRSSZ",
                "cif_min": "0.00",
                "cif_max": "200000.00",
                "weight_min_kg": None,
                "volume_min_m3": None,
                "period_days": 5,
                "amount": "1400.0000",
                "currency": "BRL",
            }
        ],
        "diagnostics": {
            "rows_found": 1,
            "columns_seen": ["band", "price"],
            "structure_signature": "sig:v1",
            "notes": [],
        },
    }


class ConnectorOutputTests(unittest.TestCase):
    """RFC-003 section 3: the connector output is what connector.run wraps
    verbatim into extracted_rates_json — decimals are strings, the cargo
    bounds are nullable, and the integrity metadata is pinned."""

    def setUp(self) -> None:
        self.validator = _validator(_CONNECTOR)

    def test_healthy_output_validates(self) -> None:
        self.validator.validate(_connector_output())

    def test_decimal_bounds_accept_null_or_string(self) -> None:
        doc = _connector_output()
        doc["rates"][0]["weight_min_kg"] = "1500.0"
        doc["rates"][0]["volume_min_m3"] = "3.5"
        self.validator.validate(doc)

    def test_amount_as_json_number_rejected(self) -> None:
        """Money is a decimal string, never a JSON number (ADR-008)."""
        doc = _connector_output()
        doc["rates"][0]["amount"] = 1400.0  # type: ignore[assignment]
        with self.assertRaises(jsonschema.ValidationError):
            self.validator.validate(doc)

    def test_empty_rates_rejected(self) -> None:
        doc = _connector_output()
        doc["rates"] = []
        with self.assertRaises(jsonschema.ValidationError):
            self.validator.validate(doc)

    def test_bad_locode_rejected(self) -> None:
        doc = _connector_output()
        doc["rates"][0]["location"] = "Santos"
        with self.assertRaises(jsonschema.ValidationError):
            self.validator.validate(doc)

    def test_hash_must_be_lowercase_sha256(self) -> None:
        doc = _connector_output()
        doc["source_content_hash"] = "DEADBEEF"
        with self.assertRaises(jsonschema.ValidationError):
            self.validator.validate(doc)

    def test_unknown_top_level_key_rejected(self) -> None:
        """The envelope is closed (additionalProperties: false) — drift
        must fail loudly, but row keys stay open for forward compat."""
        doc = _connector_output()
        doc["organization_id"] = "8f6f0f0f-0000-4000-8000-000000000000"
        with self.assertRaises(jsonschema.ValidationError):
            self.validator.validate(doc)


class TerminalRequestedTests(unittest.TestCase):
    """Issue #100 decision 5: the optional terminal_requested key carries a
    boolean string and gates the import terminal group under DAP/DPU."""

    def setUp(self) -> None:
        self.validator = _validator(_EXTRACTION)

    def test_terminal_requested_validates(self) -> None:
        doc = _extraction({"terminal_requested": _field_value("true", "sim, terminal")})
        self.validator.validate(doc)

    def test_terminal_requested_is_not_required(self) -> None:
        self.validator.validate(_extraction({"incoterm": _field_value("DAP", "DAP Santos")}))

    def test_unknown_field_key_still_rejected(self) -> None:
        """fields is additionalProperties: false — uncontracted keys fail."""
        doc = _extraction({"terminal_reqested": _field_value("true")})
        with self.assertRaises(jsonschema.ValidationError):
            self.validator.validate(doc)


class CarrierOfferContractTest(unittest.TestCase):
    """The OpenAPI S3a carrier-offer response schema accepts the shared
    fixture (decimal-string money, PER_CONTAINER marker) and rejects
    anything that would let a float or an unmarked amount through."""

    def setUp(self) -> None:
        contracts = SCHEMAS_DIR.parent
        contract = yaml.safe_load(
            (contracts / "openapi/ai-engine.yaml").read_text(encoding="utf-8")
        )
        route = contract["paths"]["/v1/carrier-offers/search"]["post"]
        schema = route["responses"]["200"]["content"]["application/json"]["schema"]
        self.validator = OAS30Validator(
            {**schema, "components": contract["components"]},
            format_checker=OAS30Validator.FORMAT_CHECKER,
        )
        self.fixture = json.loads(
            (contracts / "fixtures/carrier_offer_response.json").read_text(
                encoding="utf-8"
            )
        )

    def test_accepts_precise_decimal_string_and_null_offer(self) -> None:
        assert self.validator.is_valid(self.fixture)
        assert self.validator.is_valid({"offer": None, "offer_reference": None})

    def test_rejects_invalid_money(self) -> None:
        for amount in (900.0, "1e2", "0", "1.0\n", "1" * 129):
            with self.subTest(amount=amount):
                doc = deepcopy(self.fixture)
                doc["offer"]["charges"][0]["amount"] = amount
                assert not self.validator.is_valid(doc)

    def test_requires_per_container_marker(self) -> None:
        missing = deepcopy(self.fixture)
        del missing["offer"]["amount_basis"]
        assert not self.validator.is_valid(missing)
        wrong = deepcopy(self.fixture)
        wrong["offer"]["amount_basis"] = "PER_SHIPMENT"
        assert not self.validator.is_valid(wrong)


if __name__ == "__main__":
    unittest.main()
