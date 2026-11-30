"""Offline normalizer from SpotOn search results to the shared offer wire.

``build_spot_request`` maps a validated ``CarrierOfferSearchRequest`` onto
the CMA CGM ``POST /spotOn/search`` body; the caller supplies the net
weight per container because the S3a wire request does not carry it (#73 —
live wiring is a follow-up).

``normalize_spot_result`` picks the first eligible exact-routing offer on
the supplied page — deterministic order, no price ranking — and returns the
null-offer envelope when nothing is usable. An offer is unusable when it
has a blank or sentinel id, a missing or past carrier validity date,
charges that are per-BL or expressed only as comments (the wire contract
cannot represent them, so dropping them would lose known cost), or a
non-basic all-in rate without itemized surcharges. Amounts and currencies
are preserved verbatim: this module never converts currency, sums charges,
or apportions BL fees.
"""

from __future__ import annotations

from datetime import UTC, date, datetime, time, timedelta
from decimal import Decimal

from pydantic import ValidationError

from connectors.carrier_offers import (
    CarrierOffer,
    CarrierOfferSearchRequest,
    CarrierOfferSearchResponse,
    OfferCharge,
)
from connectors.cma_cgm.client import SpotSearchResult
from connectors.cma_cgm.models import (
    OfferType,
    RequestedEquipment,
    SpotOffer,
    SpotQuotationRequest,
    SpotQuoteLine,
    SurchargePerEquipmentType,
)

_SENTINEL_IDS = frozenset(
    {
        "no-offer",
        "sold-out",
        "quantities cannot be confirmed",
        "offer cannot be created under fmc scope",
    }
)
"""``offer_id`` values the SpotOn spec defines as non-references."""

_CHARGE_CATEGORY = {"THC": "TERMINAL", "BAF": "SURCHARGE"}
"""Carrier charge-code prefixes mapped onto the wire category enum."""


def build_spot_request(
    request: CarrierOfferSearchRequest, *, net_kg_per_container: int
) -> SpotQuotationRequest:
    """Map the wire request onto a SpotOn search body.

    ``net_kg_per_container`` is required by SpotOn but absent from the S3a
    wire request, so the caller must supply it; nothing else is invented
    (no commodity, flags or account fields beyond the wire fields).
    """
    if net_kg_per_container <= 0:
        raise ValueError("net_kg_per_container must be positive")
    return SpotQuotationRequest(
        port_of_loading=request.origin_locode,
        port_of_discharge=request.dest_locode,
        departure_date=request.ready_date,
        requested_equipments=[
            RequestedEquipment(
                equipment_group_iso_code=request.equipment_or_unit,
                number_of_containers=request.quantity,
                weight_per_container=Decimal(net_kg_per_container),
            )
        ],
    )


def normalize_spot_result(
    result: SpotSearchResult,
    request: CarrierOfferSearchRequest,
    *,
    now: datetime,
) -> CarrierOfferSearchResponse:
    """Return the first usable offer on this page, else the null envelope.

    ``now`` must be an aware UTC instant; ``result.partial`` only reports
    that more rows exist, so pagination is the live caller's concern.
    """
    for spot_offer in result.offers:
        try:
            response = _normalize_offer(spot_offer, request, now)
        except ValidationError:
            continue  # A malformed item must not hide a later usable one.
        if response is not None:
            return response
    return CarrierOfferSearchResponse(offer=None, offer_reference=None)


def _normalize_offer(
    offer: SpotOffer,
    request: CarrierOfferSearchRequest,
    now: datetime,
) -> CarrierOfferSearchResponse | None:
    if offer.offer_type is not OfferType.EXACT_ROUTING:
        return None
    reference = _offer_reference(offer.offer_id)
    if reference is None:
        return None
    line = offer.quote_line
    if line is None or line.surcharges is None:
        return None
    if (
        line.surcharges.matching_bl_surcharges
        or line.surcharges.matching_surcharges_defined_as_comments
    ):
        # Per-BL and comment-only charges cannot be represented on the wire.
        return None
    expiry = _expiry(line.validity_to)
    if expiry is None or expiry <= now:
        return None
    if line.validity_from is not None and line.validity_from > now.date():
        return None
    if not _matching_equipment(line, request):
        return None
    charges = _charges(line, request)
    if charges is None:
        return None
    return CarrierOfferSearchResponse(
        offer=CarrierOffer(
            amount_basis="PER_CONTAINER",
            carrier="CMA_CGM",
            charges=charges,
            expires_at=expiry,
        ),
        offer_reference=reference,
    )


def _offer_reference(offer_id: str | None) -> str | None:
    if offer_id is None:
        return None
    reference = offer_id.strip()
    if not reference or reference.casefold() in _SENTINEL_IDS:
        return None
    return reference


def _expiry(validity_to: date | None) -> datetime | None:
    """Carrier ``validityTo`` is inclusive of that UTC day."""
    if validity_to is None or validity_to == date.max:
        return None
    return datetime.combine(validity_to + timedelta(days=1), time.min, UTC)


def _matching_equipment(
    line: SpotQuoteLine, request: CarrierOfferSearchRequest
) -> bool:
    matches = [
        equipment
        for equipment in line.spot_equipments or []
        if equipment.equipment_group_iso_code == request.equipment_or_unit
    ]
    if len(matches) != 1:
        return False
    equipment = matches[0]
    return (
        equipment.available_rate is True
        and equipment.number_of_container_requested == request.quantity
    )


def _matching_pricing_row(
    line: SpotQuoteLine, request: CarrierOfferSearchRequest
) -> SurchargePerEquipmentType | None:
    assert line.surcharges is not None
    matches = [
        row
        for row in line.surcharges.matching_surcharges_per_equipment_types or []
        if row.equipment_group_iso_code == request.equipment_or_unit
    ]
    if len(matches) != 1:
        return None
    return matches[0]


def _charges(
    line: SpotQuoteLine, request: CarrierOfferSearchRequest
) -> tuple[OfferCharge, ...] | None:
    row = _matching_pricing_row(line, request)
    if row is None:
        return None
    basic = row.basic_ocean_freight_rate
    currency = row.currency.code if row.currency is not None else None
    if basic is None or not basic.is_finite() or basic <= 0 or not currency:
        return None
    charges = [
        OfferCharge(
            category="OCEAN_FREIGHT",
            code="OCEAN",
            amount=basic,
            currency=currency,
            equipment_or_unit=request.equipment_or_unit,
        )
    ]
    itemized = _cargo_surcharges(row, request)
    if itemized is None:
        return None
    if row.all_in_rate is not None and row.all_in_rate != basic and not itemized:
        # A non-basic all-in with no itemized lines would hide known cost.
        return None
    return (*charges, *itemized)


def _cargo_surcharges(
    row: SurchargePerEquipmentType, request: CarrierOfferSearchRequest
) -> tuple[OfferCharge, ...] | None:
    charges: list[OfferCharge] = []
    for surcharge in row.matching_cargo_surcharges or []:
        if surcharge.included_in_basic_freight is True:
            continue  # Already inside the basic ocean rate — never duplicate.
        if surcharge.included_in_basic_freight is not False:
            return None  # Undefined inclusion status: cannot presume either way.
        code = surcharge.charge.code if surcharge.charge else None
        currency = (
            surcharge.charge_currency.code
            if surcharge.charge_currency is not None
            else None
        )
        amount = surcharge.amount
        if (
            not code
            or not code.strip()
            or surcharge.percentage_rate
            or amount is None
            or not amount.is_finite()
            or amount <= 0
            or not currency
        ):
            return None
        charges.append(
            OfferCharge(
                category=_charge_category(code),
                code=code,
                amount=amount,
                currency=currency,
                equipment_or_unit=request.equipment_or_unit,
            )
        )
    return tuple(charges)


def _charge_category(code: str) -> str:
    for prefix, category in _CHARGE_CATEGORY.items():
        if code.startswith(prefix):
            return category
    return "OTHER"
