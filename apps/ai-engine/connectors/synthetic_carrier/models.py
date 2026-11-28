"""Connector-local wire-shaped models for synthetic carrier offers.

This seam is provisional and internal to the carrier connector boundary. It
is not the shared contract schema: core keeps ownership of cross-service wire
approval. Models are immutable, reject unknown tenant fields, and keep money
as ``Decimal`` so no float can enter pricing input.

Do not expose these models as HTTP schemas: #73 must reconcile the local
decimal-string amount with the provisional OpenAPI number first.
"""

from __future__ import annotations

import re
from datetime import date, timedelta
from decimal import Decimal
from typing import Annotated, Literal
from uuid import UUID

from pydantic import (
    AwareDatetime,
    BaseModel,
    BeforeValidator,
    ConfigDict,
    Field,
    field_validator,
)

SYNTHETIC_VALIDITY_DAYS = 30
"""Number of days a synthetic offer remains valid after the ready date."""

Locode = Annotated[str, Field(pattern=r"^[A-Z]{2}[A-Z0-9]{3}$")]
"""UN/LOCODE-shaped five-letter port code, for example ``BRSSZ``."""

EquipmentCode = Literal["20DV", "20GP", "22G1", "40DV", "40GP", "42G1", "40HC", "45G1"]
"""ISO-equipment tokens accepted at this connector seam."""


def _require_decimal_input(value: object) -> Decimal | str:
    if isinstance(value, (Decimal, str)):
        return value
    raise ValueError("amount must be a Decimal or decimal string")


class _CarrierModel(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)


class CarrierOfferSearchRequest(_CarrierModel):
    """One carrier-offer search request crossing into a provider adapter.

    Example:
        ``CarrierOfferSearchRequest.model_validate({"correlation_id": ..., ...})``
    """

    correlation_id: UUID
    origin_locode: Locode
    dest_locode: Locode
    equipment_or_unit: EquipmentCode
    quantity: Annotated[int, Field(strict=True, ge=1, le=1000)]
    ready_date: Annotated[
        date, Field(le=date.max - timedelta(days=SYNTHETIC_VALIDITY_DAYS))
    ]

    @field_validator("ready_date", mode="before")
    @classmethod
    def _validate_date_only(cls, value: object) -> object:
        if type(value) is date:
            return value
        if isinstance(value, str) and re.fullmatch(
            r"\d{4}-\d{2}-\d{2}", value, flags=re.ASCII
        ):
            return value
        raise ValueError("ready_date must be an ISO calendar date")


class OfferCharge(_CarrierModel):
    """One positive-money charge line, echoed per requested equipment token."""

    category: Literal[
        "OCEAN_FREIGHT",
        "AIR_FREIGHT",
        "SURCHARGE",
        "ORIGIN_CHARGE",
        "DESTINATION_CHARGE",
        "TERMINAL",
        "CUSTOMS",
        "OTHER",
    ]
    code: Annotated[str, Field(min_length=1, max_length=64, pattern=r"\S")]
    amount: Annotated[
        Decimal,
        BeforeValidator(_require_decimal_input),
        Field(gt=0, allow_inf_nan=False),
    ]
    currency: Annotated[str, Field(pattern=r"^[A-Z]{3}$")]
    equipment_or_unit: Annotated[str, Field(min_length=1, pattern=r"\S")]


class CarrierOffer(_CarrierModel):
    """One carrier offer with charge lines and an absolute UTC expiry."""

    carrier: Annotated[str, Field(min_length=1, pattern=r"\S")]
    charges: Annotated[tuple[OfferCharge, ...], Field(min_length=1, max_length=50)]
    expires_at: AwareDatetime


class CarrierOfferSearchResponse(_CarrierModel):
    """Provider search result; both fields are null when no offer exists."""

    offer: CarrierOffer | None
    offer_reference: str | None
