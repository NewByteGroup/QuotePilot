"""Offline tests for the CMA CGM SpotOn -> wire offer normalizer."""

from __future__ import annotations

import copy
import json
from collections.abc import Callable
from datetime import UTC, date, datetime
from decimal import Decimal
from typing import Any

import pytest
from pydantic import ValidationError

from connectors.carrier_offers import (
    CarrierOfferSearchRequest,
    CarrierOfferSearchResponse,
    OfferCharge,
)
from connectors.cma_cgm.client import SpotSearchResult
from connectors.cma_cgm.models import SPOT_SEARCH_ADAPTER
from connectors.cma_cgm.normalize import build_spot_request, normalize_spot_result
from tests.helpers import fixture_text

NOW = datetime(2026, 11, 20, tzinfo=UTC)


def _request(**updates: object) -> CarrierOfferSearchRequest:
    return CarrierOfferSearchRequest.model_validate(
        {
            "correlation_id": "1fbd1db9-ca0b-40de-bfd7-f5383c1a46f6",
            "origin_locode": "BRSSZ",
            "dest_locode": "DEHAM",
            "equipment_or_unit": "40GP",
            "quantity": 2,
            "ready_date": "2026-11-20",
            **updates,
        }
    )


def _raw_items() -> list[Any]:
    items: list[Any] = json.loads(
        fixture_text("cma_cgm/old/spoton_search_response_200.json"),
        parse_float=Decimal,
    )
    return items


def _result(items: list[Any], status: int = 200) -> SpotSearchResult:
    return SpotSearchResult(
        items=SPOT_SEARCH_ADAPTER.validate_python(items), status=status
    )


def _usable_offer() -> dict[str, Any]:
    """Deep copy of the exact-routing fixture offer minus BL/comment charges."""
    item = copy.deepcopy(_raw_items()[0])
    assert isinstance(item, dict)
    surcharges = item["quoteLine"]["surcharges"]
    del surcharges["matchingBlSurcharges"]
    del surcharges["matchingSurchargesDefinedAsComments"]
    return item


def test_original_fixture_normalizes_to_no_offer() -> None:
    response = normalize_spot_result(_result(_raw_items()), _request(), now=NOW)
    assert response == CarrierOfferSearchResponse(offer=None, offer_reference=None)


def test_exact_offer_maps_deterministic_charges() -> None:
    response = normalize_spot_result(_result([_usable_offer()]), _request(), now=NOW)
    assert response.offer_reference == (
        "6bdac5a3-5a28-447d-b9cb-9eb1c9be2025.6bdac5a3-5a28-447d-b9cb-9eb1c9be2025"
    )
    assert response.offer is not None
    assert response.offer.amount_basis == "PER_CONTAINER"
    assert response.offer.carrier == "CMA_CGM"
    assert response.offer.expires_at == datetime(2026, 12, 8, tzinfo=UTC)
    charges = [
        (charge.category, charge.code, str(charge.amount), charge.currency)
        for charge in response.offer.charges
    ]
    assert charges == [
        ("OCEAN_FREIGHT", "OCEAN", "1950", "USD"),
        ("TERMINAL", "THC20", "380.11", "USD"),
    ]
    for charge in response.offer.charges:
        assert charge.equipment_or_unit == "40GP"


@pytest.mark.parametrize(
    "mutate",
    [
        pytest.param(
            lambda item: item["quoteLine"].__setitem__("validityTo", None),
            id="missing_expiry",
        ),
        pytest.param(
            lambda item: item["quoteLine"].__setitem__("validityTo", "2026-11-19"),
            id="expired_before_now",
        ),
        pytest.param(
            lambda item: item["quoteLine"].__setitem__("validityFrom", "2026-11-21"),
            id="not_yet_valid",
        ),
        pytest.param(
            lambda item: item.__setitem__("offerType", "AlternateRouting"),
            id="alternate_routing",
        ),
        pytest.param(
            lambda item: item.__setitem__("offerId", "Sold-out"),
            id="sentinel_id",
        ),
        pytest.param(lambda item: item.__setitem__("offerId", "   "), id="blank_id"),
        pytest.param(lambda item: item.__delitem__("offerId"), id="missing_id"),
        pytest.param(
            lambda item: item["quoteLine"]["spotEquipments"][0].__setitem__(
                "numberOfContainerRequested", 3
            ),
            id="mismatched_quantity",
        ),
        pytest.param(
            lambda item: item["quoteLine"]["spotEquipments"][0].__setitem__(
                "availableRate", False
            ),
            id="unavailable_rate",
        ),
        pytest.param(
            lambda item: item["quoteLine"].__delitem__("spotEquipments"),
            id="missing_equipments",
        ),
        pytest.param(
            lambda item: item["quoteLine"]["surcharges"][
                "matchingSurchargesPerEquipmentTypes"
            ][0].__setitem__("equipmentGroupIsoCode", "40HC"),
            id="unmatched_pricing_row",
        ),
        pytest.param(
            lambda item: item["quoteLine"]["surcharges"][
                "matchingSurchargesPerEquipmentTypes"
            ][0].__delitem__("matchingCargoSurcharges"),
            id="all_in_without_itemization",
        ),
        pytest.param(
            lambda item: item["quoteLine"]["surcharges"][
                "matchingSurchargesPerEquipmentTypes"
            ][0].__setitem__("basicOceanFreightRate", None),
            id="missing_basic_rate",
        ),
        pytest.param(
            lambda item: item["quoteLine"]["surcharges"][
                "matchingSurchargesPerEquipmentTypes"
            ][0]["matchingCargoSurcharges"][1].__setitem__("amount", None),
            id="surcharge_without_amount",
        ),
        pytest.param(
            lambda item: item["quoteLine"]["surcharges"][
                "matchingSurchargesPerEquipmentTypes"
            ][0]["matchingCargoSurcharges"][1].__setitem__("percentageRate", "10%"),
            id="percentage_rate_surcharge",
        ),
        pytest.param(
            lambda item: item["quoteLine"]["surcharges"][
                "matchingSurchargesPerEquipmentTypes"
            ][0]["matchingCargoSurcharges"][1].__delitem__("includedInBasicFreight"),
            id="undefined_inclusion_flag",
        ),
        pytest.param(
            lambda item: item.__delitem__("quoteLine"), id="missing_quote_line"
        ),
        pytest.param(
            lambda item: item["quoteLine"]["surcharges"].__setitem__(
                "matchingBlSurcharges", [{"charge": {"code": "DDF01"}, "amount": 1}]
            ),
            id="bl_surcharge_present",
        ),
    ],
)
def test_unusable_offers_normalize_to_no_offer(
    mutate: Callable[[dict[str, Any]], None],
) -> None:
    item = _usable_offer()
    mutate(item)
    response = normalize_spot_result(_result([item]), _request(), now=NOW)
    assert response == CarrierOfferSearchResponse(offer=None, offer_reference=None)


def test_message_only_result_normalizes_to_no_offer() -> None:
    items = json.loads(
        fixture_text("cma_cgm/old/spoton_search_response_message_only.json"),
        parse_float=Decimal,
    )
    response = normalize_spot_result(_result(items), _request(), now=NOW)
    assert response == CarrierOfferSearchResponse(offer=None, offer_reference=None)


def test_exact_expiry_boundary_is_rejected() -> None:
    item = _usable_offer()
    item["quoteLine"]["validityTo"] = "2026-11-19"
    boundary = datetime(2026, 11, 20, tzinfo=UTC)
    response = normalize_spot_result(_result([item]), _request(), now=boundary)
    assert response == CarrierOfferSearchResponse(offer=None, offer_reference=None)


def test_malformed_offer_does_not_hide_later_usable_one() -> None:
    malformed = _usable_offer()
    # Parses as a SpotOffer but fails OfferCharge validation downstream.
    malformed["quoteLine"]["surcharges"]["matchingSurchargesPerEquipmentTypes"][0][
        "currency"
    ] = {"code": "usd"}
    response = normalize_spot_result(
        _result([malformed, _usable_offer()]), _request(), now=NOW
    )
    assert response.offer is not None


def test_build_spot_request_maps_wire_fields_verbatim() -> None:
    request = _request()
    spot = build_spot_request(request, net_kg_per_container=18000)
    assert spot.port_of_loading == "BRSSZ"
    assert spot.port_of_discharge == "DEHAM"
    assert spot.departure_date == date(2026, 11, 20)
    assert len(spot.requested_equipments) == 1
    equipment = spot.requested_equipments[0]
    assert equipment.equipment_group_iso_code == "40GP"
    assert equipment.number_of_containers == 2
    assert equipment.weight_per_container == Decimal(18000)
    assert spot.commodity_code is None
    assert spot.hazardous is None
    assert spot.deciding_party is None


def test_build_spot_request_rejects_nonpositive_weight() -> None:
    with pytest.raises(ValueError, match="net_kg_per_container"):
        build_spot_request(_request(), net_kg_per_container=0)


def test_amount_serializes_exponent_decimals_without_exponent() -> None:
    charge = OfferCharge(
        category="OCEAN_FREIGHT",
        code="OCEAN",
        amount=Decimal("1.95E+3"),
        currency="USD",
        equipment_or_unit="40GP",
    )
    assert json.loads(charge.model_dump_json())["amount"] == "1950"


def test_amount_rejects_numeric_and_nonplain_inputs() -> None:
    base = {
        "category": "OCEAN_FREIGHT",
        "code": "OCEAN",
        "currency": "USD",
        "equipment_or_unit": "40GP",
    }
    for amount in (1950, 19.99, "1e3", "0", "-5", "abc"):
        with pytest.raises(ValidationError):
            OfferCharge.model_validate({**base, "amount": amount})


def _charge_with(amount: object) -> OfferCharge:
    return OfferCharge.model_validate(
        {
            "category": "OCEAN_FREIGHT",
            "code": "OCEAN",
            "amount": amount,
            "currency": "USD",
            "equipment_or_unit": "40GP",
        }
    )


def test_amount_rejects_huge_exponent_decimals_without_expanding() -> None:
    # The width check must run on as_tuple() digits; materializing
    # format(value, "f") for these would allocate megabytes per call.
    for amount in (Decimal("1E+1000000"), Decimal("1E-1000000")):
        with pytest.raises(ValidationError):
            _charge_with(amount)


def test_amount_accepts_128_and_rejects_129_wire_characters() -> None:
    assert _charge_with("0." + "0" * 125 + "1").amount == Decimal(
        "0." + "0" * 125 + "1"
    )
    assert _charge_with("1" + "0" * 127).amount == Decimal("1" + "0" * 127)
    for amount in ("0." + "0" * 126 + "1", "1" + "0" * 128):
        with pytest.raises(ValidationError):
            _charge_with(amount)
