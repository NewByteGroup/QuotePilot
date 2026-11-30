"""Tests for the deterministic synthetic carrier connector seam."""

from __future__ import annotations

import asyncio
import json
from datetime import UTC, datetime
from decimal import Decimal, localcontext

import pytest
from pydantic import ValidationError

from connectors.carrier_offers import (
    CarrierOfferSearchRequest as WireSearchRequest,
)
from connectors.synthetic_carrier import (
    CarrierOfferProvider,
    CarrierOfferSearchRequest,
    CarrierOfferSearchResponse,
    OfferCharge,
    SyntheticCarrierProvider,
    UnsupportedLaneError,
)
from tests.helpers import fixture_text

PORTS = frozenset({"BRSSZ", "BRRIO", "DEHAM", "NLRTM", "USNYC"})
BR_PORTS = ("BRSSZ", "BRRIO")
FOREIGN_PORTS = ("DEHAM", "NLRTM", "USNYC")
CANONICAL_EQUIPMENT = ("20DV", "40DV", "40HC")


def _payload(
    origin: str = "DEHAM", dest: str = "BRSSZ", **updates: object
) -> dict[str, object]:
    return {
        "correlation_id": "1fbd1db9-ca0b-40de-bfd7-f5383c1a46f6",
        "origin_locode": origin,
        "dest_locode": dest,
        "equipment_or_unit": "40HC",
        "quantity": 2,
        "ready_date": "2026-11-28",
        **updates,
    }


def request_for(
    origin: str = "DEHAM", dest: str = "BRSSZ", **updates: object
) -> CarrierOfferSearchRequest:
    """Build a catalog-narrowed request, overriding fields for negative cases."""
    return CarrierOfferSearchRequest.model_validate(_payload(origin, dest, **updates))


def wire_request_for(
    origin: str = "DEHAM", dest: str = "BRSSZ", **updates: object
) -> WireSearchRequest:
    """Build a shared wire request; the provider narrows it internally."""
    return WireSearchRequest.model_validate(_payload(origin, dest, **updates))


def search(request: WireSearchRequest) -> CarrierOfferSearchResponse:
    """Run one provider search without adding pytest-asyncio as a dependency."""
    provider: CarrierOfferProvider = SyntheticCarrierProvider(PORTS)
    return asyncio.run(provider.search(request))


@pytest.mark.parametrize("equipment", CANONICAL_EQUIPMENT)
@pytest.mark.parametrize("foreign_port", FOREIGN_PORTS)
@pytest.mark.parametrize("br_port", BR_PORTS)
@pytest.mark.parametrize("brazil_is_origin", [False, True])
def test_search_matrix_returns_deterministic_wire_shaped_offers(
    br_port: str, foreign_port: str, equipment: str, brazil_is_origin: bool
) -> None:
    origin, dest = (
        (br_port, foreign_port) if brazil_is_origin else (foreign_port, br_port)
    )
    response = search(request_for(origin, dest, equipment_or_unit=equipment))
    assert response.offer is not None
    assert response.offer.amount_basis == "PER_CONTAINER"
    assert response.offer_reference is not None
    assert response.offer_reference.startswith("MIR-")
    assert response.offer.expires_at == datetime(2026, 12, 28, tzinfo=UTC)
    _assert_charge_lines(response, equipment)


def _assert_charge_lines(response: CarrierOfferSearchResponse, equipment: str) -> None:
    assert response.offer is not None
    assert [charge.category for charge in response.offer.charges] == [
        "OCEAN_FREIGHT",
        "ORIGIN_CHARGE",
    ]
    assert {charge.currency for charge in response.offer.charges} == {"USD"}
    assert {charge.equipment_or_unit for charge in response.offer.charges} == {
        equipment
    }
    ocean, terminal = response.offer.charges
    assert Decimal("900") <= ocean.amount <= Decimal("4099.99")
    assert Decimal("150") <= terminal.amount <= Decimal("699.99")
    assert all(charge.amount.is_finite() for charge in response.offer.charges)


def test_serialized_response_uses_json_decimal_strings_and_utc_datetime() -> None:
    payload = search(request_for()).model_dump(mode="json")
    assert payload["offer"]["expires_at"] == "2026-12-28T00:00:00Z"
    amounts = [charge["amount"] for charge in payload["offer"]["charges"]]
    assert all(type(amount) is str for amount in amounts)
    json.dumps(payload)


@pytest.mark.parametrize(
    ("origin", "dest", "fixture_name"),
    [
        ("DEHAM", "BRSSZ", "import_40hc.json"),
        ("BRSSZ", "DEHAM", "export_40hc.json"),
    ],
)
def test_search_matches_pinned_reference_fixture(
    origin: str, dest: str, fixture_name: str
) -> None:
    fixture = fixture_text("synthetic_carrier", "old", fixture_name)
    response = search(request_for(origin, dest))
    assert response == CarrierOfferSearchResponse.model_validate_json(fixture)
    assert response.model_dump(mode="json") == json.loads(fixture)


@pytest.mark.parametrize("amount", [1.25, 1, True])
def test_offer_charge_rejects_non_decimal_or_string_amount(amount: object) -> None:
    with pytest.raises(ValidationError, match="decimal string"):
        OfferCharge.model_validate(
            {
                "category": "OCEAN_FREIGHT",
                "code": "OCEAN",
                "amount": amount,
                "currency": "USD",
                "equipment_or_unit": "40HC",
            }
        )


def test_correlation_id_does_not_change_offer() -> None:
    first = search(request_for())
    second = search(request_for(correlation_id="9f5f4306-51c6-4cd0-a584-e7f6f813b47a"))
    assert first == second


def test_quantity_changes_only_offer_reference() -> None:
    first = search(request_for(quantity=1))
    second = search(request_for(quantity=2))
    assert first.offer_reference != second.offer_reference
    assert first.offer is not None and second.offer is not None
    first_amounts = [charge.amount for charge in first.offer.charges]
    second_amounts = [charge.amount for charge in second.offer.charges]
    assert first_amounts == second_amounts


@pytest.mark.parametrize(
    ("alias", "canonical"),
    [
        ("20GP", "20DV"),
        ("22G1", "20DV"),
        ("40GP", "40DV"),
        ("42G1", "40DV"),
        ("45G1", "40HC"),
    ],
)
def test_equipment_alias_shares_price_but_echoes_requested_token(
    alias: str, canonical: str
) -> None:
    alias_response = search(request_for(equipment_or_unit=alias))
    canonical_response = search(request_for(equipment_or_unit=canonical))
    assert alias_response.offer_reference == canonical_response.offer_reference
    assert alias_response.offer is not None and canonical_response.offer is not None
    alias_amounts = [charge.amount for charge in alias_response.offer.charges]
    canonical_amounts = [charge.amount for charge in canonical_response.offer.charges]
    assert alias_amounts == canonical_amounts
    assert {charge.equipment_or_unit for charge in alias_response.offer.charges} == {
        alias
    }
    assert {
        charge.equipment_or_unit for charge in canonical_response.offer.charges
    } == {canonical}


@pytest.mark.parametrize(
    ("origin", "dest"),
    [
        ("BRSSZ", "BRRIO"),
        ("DEHAM", "NLRTM"),
        ("GBZZZ", "BRSSZ"),
        ("BRSSZ", "BRSSZ"),
        ("DEHAM", "DEHAM"),
    ],
)
def test_unsupported_lanes_are_rejected(origin: str, dest: str) -> None:
    with pytest.raises(UnsupportedLaneError, match="expected"):
        search(request_for(origin, dest))


def test_empty_port_catalog_is_rejected() -> None:
    with pytest.raises(ValueError, match="maritime_ports"):
        SyntheticCarrierProvider(frozenset())


def test_wire_request_with_supported_values_is_accepted() -> None:
    """A shared-protocol provider accepts a wire request inside its catalog."""
    provider: CarrierOfferProvider = SyntheticCarrierProvider(PORTS)
    response = asyncio.run(provider.search(wire_request_for()))
    assert response.offer is not None
    assert response.offer_reference is not None


@pytest.mark.parametrize(
    "updates",
    [
        pytest.param({"equipment_or_unit": "53FT"}, id="unknown_equipment"),
        pytest.param({"equipment_or_unit": "20RF"}, id="reefer_equipment"),
        pytest.param({"quantity": 5000}, id="quantity_above_cap"),
        pytest.param({"ready_date": "9999-12-02"}, id="ready_date_beyond_bound"),
    ],
)
def test_out_of_catalog_wire_request_fails_during_search(
    updates: dict[str, object],
) -> None:
    """Out-of-catalog wire values raise ValidationError, never a KeyError."""
    request = WireSearchRequest.model_validate({**_payload(), **updates})
    with pytest.raises(ValidationError):
        search(request)


@pytest.mark.parametrize(
    "field_value",
    [
        {"origin_locode": "deham"},
        {"origin_locode": "DEHAMB"},
        {"origin_locode": "DE1M"},
        {"dest_locode": "BRSS"},
    ],
)
def test_malformed_locodes_are_rejected(field_value: dict[str, str]) -> None:
    with pytest.raises(ValidationError):
        request_for(**field_value)


@pytest.mark.parametrize("equipment", ["20DC", "40hc", "", "53FT"])
def test_unsupported_equipment_is_rejected(equipment: str) -> None:
    with pytest.raises(ValidationError):
        request_for(equipment_or_unit=equipment)


@pytest.mark.parametrize("quantity", [0, 1001, True, 2.5, "2"])
def test_invalid_quantity_is_rejected(quantity: object) -> None:
    with pytest.raises(ValidationError):
        request_for(quantity=quantity)


@pytest.mark.parametrize(
    "ready_date",
    [
        "2026-02-30",
        "2026-11-28T00:00:00",
        "2026-11-28 00:00:00",
        "1764288000",
        "20261128",
        "9999-12-02",
        datetime(2026, 11, 28, tzinfo=UTC),
    ],
)
def test_non_calendar_dates_are_rejected(ready_date: object) -> None:
    with pytest.raises(ValidationError):
        request_for(ready_date=ready_date)


def test_tenant_field_is_not_accepted_at_connector_seam() -> None:
    with pytest.raises(ValidationError):
        request_for(organization_id="1fbd1db9-ca0b-40de-bfd7-f5383c1a46f6")


def test_explicit_null_offer_is_valid_response_shape() -> None:
    response = CarrierOfferSearchResponse.model_validate(
        {"offer": None, "offer_reference": None}
    )
    assert response.offer is None
    assert response.offer_reference is None


def test_price_is_independent_of_the_decimal_context() -> None:
    request = request_for()
    expected = search(request)
    with localcontext() as context:
        context.prec = 3
        assert search(request) == expected
