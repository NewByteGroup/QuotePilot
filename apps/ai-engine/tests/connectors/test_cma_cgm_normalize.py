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


def _pricing_row(item: dict[str, Any]) -> dict[str, Any]:
    """The single equipment pricing row of a mutated fixture offer."""
    row = item["quoteLine"]["surcharges"]["matchingSurchargesPerEquipmentTypes"][0]
    assert isinstance(row, dict)
    return row


def _cargo_surcharge(item: dict[str, Any], index: int) -> dict[str, Any]:
    """One cargo surcharge dict of a mutated fixture offer."""
    surcharge = _pricing_row(item)["matchingCargoSurcharges"][index]
    assert isinstance(surcharge, dict)
    return surcharge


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
    # The origin-marked THC maps to the payable origin side; the
    # included-in-basic BAF is never emitted or summed.
    assert charges == [
        ("OCEAN_FREIGHT", "OCEAN", "1950", "USD"),
        ("ORIGIN_CHARGE", "THC20", "380.11", "USD"),
    ]
    for charge in response.offer.charges:
        assert charge.equipment_or_unit == "40GP"


def test_all_in_equal_basic_with_only_included_charges_is_usable() -> None:
    item = _usable_offer()
    _pricing_row(item)["allInRate"] = Decimal("1950")
    _cargo_surcharge(item, 1)["includedInBasicFreight"] = True
    response = normalize_spot_result(_result([item]), _request(), now=NOW)
    assert response.offer is not None
    charges = [
        (charge.category, charge.code, str(charge.amount))
        for charge in response.offer.charges
    ]
    assert charges == [("OCEAN_FREIGHT", "OCEAN", "1950")]


def test_all_in_equal_basic_without_itemized_charges_is_usable() -> None:
    item = _usable_offer()
    row = _pricing_row(item)
    row["allInRate"] = Decimal("1950")
    del row["matchingCargoSurcharges"]
    response = normalize_spot_result(_result([item]), _request(), now=NOW)
    assert response.offer is not None
    assert [charge.code for charge in response.offer.charges] == ["OCEAN"]


def test_destination_named_thc_maps_destination_charge() -> None:
    item = _usable_offer()
    _cargo_surcharge(item, 1)["charge"]["name"] = "TERMINAL HANDLING DESTINATION"
    response = normalize_spot_result(_result([item]), _request(), now=NOW)
    assert response.offer is not None
    charges = [(c.category, c.code) for c in response.offer.charges]
    assert charges == [
        ("OCEAN_FREIGHT", "OCEAN"),
        ("DESTINATION_CHARGE", "THC20"),
    ]


def test_unknown_charge_code_maps_other_preserving_raw_code() -> None:
    item = _usable_offer()
    _cargo_surcharge(item, 1)["charge"]["code"] = "ZZZ99"
    response = normalize_spot_result(_result([item]), _request(), now=NOW)
    assert response.offer is not None
    # allInRate 2330.11 still reconciles: the amount is unchanged.
    charges = [(c.category, c.code, str(c.amount)) for c in response.offer.charges]
    assert charges == [
        ("OCEAN_FREIGHT", "OCEAN", "1950"),
        ("OTHER", "ZZZ99", "380.11"),
    ]


def test_non_included_baf_maps_surcharge() -> None:
    item = _usable_offer()
    row = _pricing_row(item)
    _cargo_surcharge(item, 0)["includedInBasicFreight"] = False
    row["allInRate"] = Decimal("2350.10")  # 1950 + 19.99 + 380.11
    response = normalize_spot_result(_result([item]), _request(), now=NOW)
    assert response.offer is not None
    charges = [(c.category, c.code, str(c.amount)) for c in response.offer.charges]
    assert charges == [
        ("OCEAN_FREIGHT", "OCEAN", "1950"),
        ("SURCHARGE", "BAF03", "19.99"),
        ("ORIGIN_CHARGE", "THC20", "380.11"),
    ]


@pytest.mark.parametrize(
    "name",
    [
        pytest.param("Terminal handling charge", id="no_side_marker"),
        pytest.param(
            "Terminal handling origin and destination",
            id="both_side_markers",
        ),
        pytest.param(None, id="missing_name"),
    ],
)
def test_ambiguous_thc_normalizes_to_no_offer(name: str | None) -> None:
    item = _usable_offer()
    charge = _cargo_surcharge(item, 1)["charge"]
    if name is None:
        del charge["name"]
    else:
        charge["name"] = name
    response = normalize_spot_result(_result([item]), _request(), now=NOW)
    assert response == CarrierOfferSearchResponse(offer=None, offer_reference=None)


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
            lambda item: _pricing_row(item).__setitem__(
                "allInRate", Decimal("2330.12")
            ),
            id="all_in_above_itemized_total",
        ),
        pytest.param(
            lambda item: _pricing_row(item).__setitem__(
                "allInRate", Decimal("2330.10")
            ),
            id="all_in_below_itemized_total",
        ),
        pytest.param(
            lambda item: _pricing_row(item).__delitem__("allInRate"),
            id="missing_all_in_rate",
        ),
        pytest.param(
            lambda item: _pricing_row(item).__setitem__("allInRate", None),
            id="null_all_in_rate",
        ),
        # Nonfinite allInRate cannot reach the normalizer: the pydantic
        # Decimal boundary rejects NaN/Infinity before this code runs —
        # the is_finite check stays as defense-in-depth.
        pytest.param(
            lambda item: _pricing_row(item).__setitem__("allInRate", 0),
            id="zero_all_in_rate",
        ),
        pytest.param(
            lambda item: _pricing_row(item).__setitem__(
                "allInRate", Decimal("-2330.11")
            ),
            id="negative_all_in_rate",
        ),
        pytest.param(
            lambda item: _cargo_surcharge(item, 1)["chargeCurrency"].__setitem__(
                "code", "EUR"
            ),
            id="foreign_currency_surcharge",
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


def test_nonfinite_all_in_rate_rejected_at_model_boundary() -> None:
    # The pydantic Decimal boundary refuses NaN/Infinity, so a nonfinite
    # all-in can never reach the normalizer; ``_row_rates`` keeps its
    # is_finite check only as defense-in-depth.
    item = _usable_offer()
    _pricing_row(item)["allInRate"] = Decimal("Infinity")
    with pytest.raises(ValidationError):
        _result([item])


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
