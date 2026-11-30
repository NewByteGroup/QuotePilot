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
cannot represent them, so dropping them would lose known cost), a
surcharge billed in a currency other than the pricing row's, or an all-in
rate that does not equal the basic ocean rate plus the itemized
non-included surcharges exactly. Amounts and currencies are preserved
verbatim: this module never converts currency, apportions BL fees, or
invents residual charges to force a reconciliation.
"""

from __future__ import annotations

import re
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
    CodedName,
    OfferType,
    RequestedEquipment,
    SpotOffer,
    SpotQuotationRequest,
    SpotQuoteLine,
    SurchargePerCargo,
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

_ORIGIN_TOKENS = frozenset({"export", "loading", "origin", "pol"})
"""Name tokens that unambiguously mark a charge as origin-side."""

_DESTINATION_TOKENS = frozenset(
    {"delivery", "destination", "discharge", "import", "pod"}
)
"""Name tokens that unambiguously mark a charge as destination-side."""


def build_spot_request(
    request: CarrierOfferSearchRequest, *, net_kg_per_container: int
) -> SpotQuotationRequest:
    """Map the wire request onto a SpotOn search body.

    ``net_kg_per_container`` is required by SpotOn but absent from the S3a
    wire request, so the caller must supply it; nothing else is invented
    (no commodity, flags or account fields beyond the wire fields).

    Example: ``build_spot_request(wire_request, net_kg_per_container=18000)``
        returns the ``SpotQuotationRequest`` body for ``POST /spotOn/search``.
    """
    if net_kg_per_container <= 0:
        raise ValueError("net_kg_per_container must be positive")
    return SpotQuotationRequest(
        port_of_loading=request.origin_locode,
        port_of_discharge=request.dest_locode,
        departure_date=request.ready_date,
        requested_equipments=[_requested_equipment(request, net_kg_per_container)],
    )


def _requested_equipment(
    request: CarrierOfferSearchRequest, net_kg_per_container: int
) -> RequestedEquipment:
    """The single equipment line SpotOn requires for the request."""
    return RequestedEquipment(
        equipment_group_iso_code=request.equipment_or_unit,
        number_of_containers=request.quantity,
        weight_per_container=Decimal(net_kg_per_container),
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

    Example:
        ``normalize_spot_result(spot_result, wire_request, now=datetime.now(UTC))``
        yields the normalized offer or ``CarrierOfferSearchResponse(None, None)``.
    """
    for spot_offer in result.offers:
        response = _try_normalize_offer(spot_offer, request, now)
        if response is not None:
            return response
    return CarrierOfferSearchResponse(offer=None, offer_reference=None)


def _try_normalize_offer(
    offer: SpotOffer, request: CarrierOfferSearchRequest, now: datetime
) -> CarrierOfferSearchResponse | None:
    """One offer normalized; ``None`` when malformed or unusable."""
    try:
        return _normalize_offer(offer, request, now)
    except ValidationError:
        return None  # A malformed item must not hide a later usable one.


def _normalize_offer(
    offer: SpotOffer,
    request: CarrierOfferSearchRequest,
    now: datetime,
) -> CarrierOfferSearchResponse | None:
    reference = _offer_reference(offer.offer_id)
    line = _eligible_quote_line(offer, request)
    if reference is None or line is None:
        return None
    expiry = _current_expiry(line, now)
    if expiry is None:
        return None
    charges = _charges(line, request)
    if charges is None:
        return None
    return _offer_response(reference, expiry, charges)


def _offer_reference(offer_id: str | None) -> str | None:
    if offer_id is None:
        return None
    reference = offer_id.strip()
    if not reference or reference.casefold() in _SENTINEL_IDS:
        return None
    return reference


def _eligible_quote_line(
    offer: SpotOffer, request: CarrierOfferSearchRequest
) -> SpotQuoteLine | None:
    """The offer's quote line when it can possibly price this request."""
    if offer.offer_type is not OfferType.EXACT_ROUTING:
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
    if not _matching_equipment(line, request):
        return None
    return line


def _current_expiry(line: SpotQuoteLine, now: datetime) -> datetime | None:
    """Carrier validity expiry while the offer is bookable, else ``None``."""
    expiry = _expiry(line.validity_to)
    if expiry is None or expiry <= now:
        return None
    if line.validity_from is not None and line.validity_from > now.date():
        return None
    return expiry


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
    rates = _row_rates(row)
    if rates is None:
        return None
    basic, all_in, currency = rates
    itemized = _cargo_charges(row, currency, request)
    if itemized is None:
        return None
    expected = basic + sum((charge.amount for charge in itemized), Decimal(0))
    if all_in != expected:
        return None  # All-in must reconcile exactly; never invent a residual.
    return (_ocean_charge(basic, currency, request), *itemized)


def _row_rates(
    row: SurchargePerEquipmentType,
) -> tuple[Decimal, Decimal, str] | None:
    """``(basic, all_in, row currency)`` — all required, finite, positive."""
    basic = row.basic_ocean_freight_rate
    all_in = row.all_in_rate
    currency = row.currency.code if row.currency is not None else None
    if basic is None or not basic.is_finite() or basic <= 0:
        return None
    if all_in is None or not all_in.is_finite() or all_in <= 0:
        return None
    if not currency:
        return None
    return basic, all_in, currency


def _ocean_charge(
    basic: Decimal, currency: str, request: CarrierOfferSearchRequest
) -> OfferCharge:
    return OfferCharge(
        category="OCEAN_FREIGHT",
        code="OCEAN",
        amount=basic,
        currency=currency,
        equipment_or_unit=request.equipment_or_unit,
    )


def _cargo_charges(
    row: SurchargePerEquipmentType,
    currency: str,
    request: CarrierOfferSearchRequest,
) -> tuple[OfferCharge, ...] | None:
    charges: list[OfferCharge] = []
    for surcharge in row.matching_cargo_surcharges or []:
        if surcharge.included_in_basic_freight is True:
            continue  # Already inside the basic ocean rate — never duplicate.
        charge = _cargo_charge(surcharge, currency, request)
        if charge is None:
            return None
        charges.append(charge)
    return tuple(charges)


def _cargo_charge(
    surcharge: SurchargePerCargo,
    currency: str,
    request: CarrierOfferSearchRequest,
) -> OfferCharge | None:
    """One non-included cargo surcharge as an ``OfferCharge`` (or unusable)."""
    if surcharge.included_in_basic_freight is not False:
        return None  # Undefined inclusion status: cannot presume either way.
    fields = _billable_fields(surcharge, currency)
    category = _charge_category(surcharge.charge)
    if fields is None or category is None:
        return None
    code, amount = fields
    return OfferCharge(
        category=category,
        code=code,
        amount=amount,
        currency=currency,
        equipment_or_unit=request.equipment_or_unit,
    )


def _billable_fields(
    surcharge: SurchargePerCargo, currency: str
) -> tuple[str, Decimal] | None:
    """``(code, amount)`` for a plain positive row-currency charge line."""
    code = surcharge.charge.code if surcharge.charge else None
    charge_currency = (
        surcharge.charge_currency.code
        if surcharge.charge_currency is not None
        else None
    )
    amount = surcharge.amount
    if not code or not code.strip() or surcharge.percentage_rate:
        return None
    if charge_currency != currency:
        return None  # Mixed currencies cannot reconcile with the all-in rate.
    if amount is None or not amount.is_finite() or amount <= 0:
        return None
    return code, amount


def _charge_category(charge: CodedName | None) -> str | None:
    """Wire category for a charge; ``None`` when the side is undecidable.

    ``TERMINAL`` is never emitted: a THC code alone does not say which side
    the handling applies to, so the charge name must mark exactly one.
    """
    code = charge.code if charge else None
    if code is not None and code.startswith("BAF"):
        return "SURCHARGE"
    if code is not None and code.startswith("THC"):
        return _side_category(charge.name if charge else None)
    return "OTHER"


def _side_category(name: str | None) -> str | None:
    """``ORIGIN_CHARGE``/``DESTINATION_CHARGE`` from the name, else ``None``."""
    tokens = frozenset(re.findall(r"[a-z]+", (name or "").casefold()))
    origin = bool(tokens & _ORIGIN_TOKENS)
    destination = bool(tokens & _DESTINATION_TOKENS)
    if origin == destination:
        return None  # Both or neither side marked: ambiguous, fail closed.
    return "ORIGIN_CHARGE" if origin else "DESTINATION_CHARGE"


def _offer_response(
    reference: str, expiry: datetime, charges: tuple[OfferCharge, ...]
) -> CarrierOfferSearchResponse:
    """Wire envelope for a fully validated offer."""
    return CarrierOfferSearchResponse(
        offer=CarrierOffer(
            amount_basis="PER_CONTAINER",
            carrier="CMA_CGM",
            charges=charges,
            expires_at=expiry,
        ),
        offer_reference=reference,
    )
