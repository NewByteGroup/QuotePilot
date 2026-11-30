"""Deterministic offline carrier-offer provider for connector integration tests.

``SyntheticCarrierProvider`` performs no network, storage, credential, or
environment access. It satisfies the shared ``CarrierOfferProvider`` seam:
``search`` takes the wire ``CarrierOfferSearchRequest`` and narrows it to
the connector-local model before any catalog use. It selects charge values
from fixed literal USD catalogs: SHA-256 only chooses deterministic catalog
indexes from the versioned ``synthetic-fcl-v2`` lane seed. Quantity affects
only the offer reference. No monetary arithmetic happens here; quote math
belongs to the Go pricing engine. Golden fixtures under
``tests/fixtures/synthetic_carrier/old/`` pin the resulting wire
representation.
"""

from __future__ import annotations

from datetime import UTC, date, datetime, time, timedelta
from decimal import Decimal
from hashlib import sha256

from connectors.carrier_offers import (
    CarrierOfferProvider,
)
from connectors.carrier_offers import (
    CarrierOfferSearchRequest as WireRequest,
)
from connectors.synthetic_carrier.models import (
    SYNTHETIC_VALIDITY_DAYS,
    CarrierOffer,
    CarrierOfferSearchRequest,
    CarrierOfferSearchResponse,
    EquipmentCode,
    OfferCharge,
)

_CANONICAL_EQUIPMENT: dict[EquipmentCode, str] = {
    "20DV": "20DV",
    "20GP": "20DV",
    "22G1": "20DV",
    "40DV": "40DV",
    "40GP": "40DV",
    "42G1": "40DV",
    "40HC": "40HC",
    "45G1": "40HC",
}

_OCEAN_RATES_USD = (
    "925.00",
    "1175.25",
    "1490.50",
    "1830.75",
    "2205.00",
    "2675.50",
    "3120.25",
    "3860.00",
)
_ORIGIN_RATES_USD = (
    "155.00",
    "190.25",
    "245.50",
    "310.75",
    "390.00",
    "470.25",
    "550.50",
    "645.00",
)


class UnsupportedLaneError(ValueError):
    """The request is outside eligible Brazil-to-foreign FCL lanes."""


class SyntheticCarrierProvider(CarrierOfferProvider):
    """Offline deterministic provider for synthetic Brazil-foreign FCL lanes.

    The caller must supply the maritime-port catalog explicitly. There is no
    hidden origin-data lookup, live fallback, or arbitrary-port fallback.

    Example:
        ``provider = SyntheticCarrierProvider(frozenset({"BRSSZ", "DEHAM"}))``
    """

    def __init__(self, maritime_ports: frozenset[str]) -> None:
        if not maritime_ports:
            raise ValueError("maritime_ports must contain supported UN/LOCODEs")
        self._maritime_ports = frozenset(maritime_ports)

    async def search(self, request: WireRequest) -> CarrierOfferSearchResponse:
        """Return a reproducible synthetic offer for a supported request.

        The shared wire request is revalidated against the connector-local
        narrowed model before catalog use, so out-of-catalog equipment,
        quantity or dates raise ``ValidationError`` instead of reaching a
        catalog lookup. Unsupported port pairs raise
        ``UnsupportedLaneError``.

        Example:
            ``response = await provider.search(wire_request)``
        """
        narrowed = _narrow_request(request)
        self._validate_lane(narrowed.origin_locode, narrowed.dest_locode)
        rate_key = _rate_key(narrowed)
        return _build_response(narrowed, rate_key)

    def _validate_lane(self, origin: str, dest: str) -> None:
        if origin not in self._maritime_ports or dest not in self._maritime_ports:
            raise UnsupportedLaneError(
                f"{origin}->{dest}: expected two known maritime UN/LOCODEs"
            )
        if origin.startswith("BR") == dest.startswith("BR"):
            raise UnsupportedLaneError(
                f"{origin}->{dest}: expected exactly one Brazilian port"
            )


def _narrow_request(request: WireRequest) -> CarrierOfferSearchRequest:
    """Revalidate the shared wire request against the synthetic catalog."""
    return CarrierOfferSearchRequest.model_validate(request, from_attributes=True)


def _rate_key(request: CarrierOfferSearchRequest) -> str:
    return "|".join(
        (
            "synthetic-fcl-v2",
            request.origin_locode,
            request.dest_locode,
            _CANONICAL_EQUIPMENT[request.equipment_or_unit],
            request.ready_date.isoformat(),
        )
    )


def _build_response(
    request: CarrierOfferSearchRequest, rate_key: str
) -> CarrierOfferSearchResponse:
    digest = sha256(rate_key.encode("ascii")).hexdigest()
    reference = sha256(f"{rate_key}|{request.quantity}".encode("ascii")).hexdigest()
    return CarrierOfferSearchResponse(
        offer=CarrierOffer(
            amount_basis="PER_CONTAINER",
            carrier="MIRROR",
            charges=_charges(request.equipment_or_unit, digest),
            expires_at=_expires_at(request.ready_date),
        ),
        offer_reference=f"MIR-{reference[:12]}",
    )


def _expires_at(ready_date: date) -> datetime:
    return datetime.combine(
        ready_date + timedelta(days=SYNTHETIC_VALIDITY_DAYS), time.min, UTC
    )


def _charges(equipment: EquipmentCode, digest: str) -> tuple[OfferCharge, ...]:
    return (
        OfferCharge(
            category="OCEAN_FREIGHT",
            code="OCEAN",
            amount=_pick_rate(digest[:8], _OCEAN_RATES_USD),
            currency="USD",
            equipment_or_unit=equipment,
        ),
        OfferCharge(
            category="ORIGIN_CHARGE",
            code="THC_ORIGIN",
            amount=_pick_rate(digest[8:16], _ORIGIN_RATES_USD),
            currency="USD",
            equipment_or_unit=equipment,
        ),
    )


def _pick_rate(seed: str, catalog: tuple[str, ...]) -> Decimal:
    return Decimal(catalog[int(seed, 16) % len(catalog)])
