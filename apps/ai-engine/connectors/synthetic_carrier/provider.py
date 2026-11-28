"""Deterministic offline carrier-offer provider for connector integration tests.

``SyntheticCarrierProvider`` performs no network, storage, credential, or
environment access. Its prices are stable pseudo-random values derived from
the canonical lane, canonical equipment family, and cargo-ready date; quantity
only affects the offer reference. It exists so downstream connector plumbing
can be tested before a live carrier adapter and its owner-approved wire types
exist.
"""

from __future__ import annotations

from datetime import UTC, date, datetime, time, timedelta
from decimal import Decimal
from hashlib import sha256
from typing import Protocol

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


class UnsupportedLaneError(ValueError):
    """The request is outside eligible Brazil-to-foreign FCL lanes."""


class CarrierOfferProvider(Protocol):
    """Async structural seam every carrier offer provider must satisfy."""

    async def search(
        self, request: CarrierOfferSearchRequest
    ) -> CarrierOfferSearchResponse:
        """Return one wire-shaped offer result for a validated request."""
        ...


class SyntheticCarrierProvider:
    """Offline deterministic provider for synthetic Brazil-foreign FCL lanes.

    The caller must supply the maritime-port catalog explicitly. There is no
    hidden origin-data lookup, live fallback, or arbitrary-port fallback.

    Example:
        ``await SyntheticCarrierProvider(ports).search(request)``
    """

    def __init__(self, maritime_ports: frozenset[str]) -> None:
        if not maritime_ports:
            raise ValueError("maritime_ports must contain supported UN/LOCODEs")
        self._maritime_ports = frozenset(maritime_ports)

    async def search(
        self, request: CarrierOfferSearchRequest
    ) -> CarrierOfferSearchResponse:
        """Return a reproducible synthetic offer or raise ``UnsupportedLaneError``."""
        self._validate_lane(request.origin_locode, request.dest_locode)
        rate_key = _rate_key(request)
        return _build_response(request, rate_key)

    def _validate_lane(self, origin: str, dest: str) -> None:
        if origin not in self._maritime_ports or dest not in self._maritime_ports:
            raise UnsupportedLaneError(
                f"{origin}->{dest}: expected two known maritime UN/LOCODEs"
            )
        if origin.startswith("BR") == dest.startswith("BR"):
            raise UnsupportedLaneError(
                f"{origin}->{dest}: expected exactly one Brazilian port"
            )


def _rate_key(request: CarrierOfferSearchRequest) -> str:
    return "|".join(
        (
            "synthetic-fcl-v1",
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
            amount=_usd_amount(digest[:8], 90_000, 320_000),
            currency="USD",
            equipment_or_unit=equipment,
        ),
        OfferCharge(
            category="ORIGIN_CHARGE",
            code="THC_ORIGIN",
            amount=_usd_amount(digest[8:16], 15_000, 55_000),
            currency="USD",
            equipment_or_unit=equipment,
        ),
    )


def _usd_amount(seed: str, floor_cents: int, span_cents: int) -> Decimal:
    dollars, cents = divmod(floor_cents + int(seed, 16) % span_cents, 100)
    return Decimal(f"{dollars}.{cents:02d}")
