"""Shared wire-shaped models for the carrier offer search seam (S3a).

This is the Python mirror of the ``/v1/carrier-offers/search`` contract in
``packages/contracts/openapi/ai-engine.yaml`` (#73). Models are immutable,
reject unknown fields, and keep money as ``Decimal`` so no float can enter
pricing input. Amounts serialize as positive plain decimal strings —
``format(amount, "f")`` removes any exponent — matching the contract's
``OfferCharge.amount`` pattern.

Core owns LIVE/MIRROR source labeling; these models carry only the
normalized offer payload a provider adapter may return.
"""

from __future__ import annotations

import re
from datetime import date
from decimal import Decimal
from typing import Annotated, Literal, Protocol
from uuid import UUID

from pydantic import (
    AwareDatetime,
    BaseModel,
    BeforeValidator,
    ConfigDict,
    Field,
    PlainSerializer,
    field_validator,
)

Locode = Annotated[str, Field(pattern=r"^[A-Z]{2}[A-Z0-9]{3}$")]
"""UN/LOCODE-shaped five-letter port code, for example ``BRSSZ``."""

_AMOUNT_PATTERN = r"([1-9][0-9]*([.][0-9]+)?|0[.][0-9]*[1-9][0-9]*)"
"""Positive plain decimal, identical to the OpenAPI ``amount`` pattern."""

_MAX_AMOUNT_LENGTH = 128
"""Wire cap on the decimal string — the OpenAPI ``maxLength``."""


def _require_decimal_input(value: object) -> Decimal | str:
    if isinstance(value, Decimal):
        digits = value.as_tuple()
        exponent = digits.exponent
        if not isinstance(exponent, int):
            raise ValueError("amount must be finite")
        # Width of format(value, "f") without materializing the expansion.
        width = (
            len(digits.digits) + exponent
            if exponent >= 0
            else max(len(digits.digits), 1 - exponent) + 1
        )
        if width > _MAX_AMOUNT_LENGTH:
            raise ValueError("amount exceeds 128 wire characters")
        return value
    if (
        isinstance(value, str)
        and len(value) <= _MAX_AMOUNT_LENGTH
        and re.fullmatch(_AMOUNT_PATTERN, value)
    ):
        return value
    raise ValueError("amount must be a positive plain decimal string")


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
    equipment_or_unit: Annotated[str, Field(min_length=1, pattern=r"\S")]
    quantity: Annotated[int, Field(strict=True, ge=1)]
    ready_date: date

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
        PlainSerializer(
            lambda amount: format(amount, "f"),
            return_type=str,
            when_used="json",
        ),
    ]
    currency: Annotated[str, Field(pattern=r"^[A-Z]{3}$")]
    equipment_or_unit: Annotated[str, Field(min_length=1, pattern=r"\S")]


class CarrierOffer(_CarrierModel):
    """One carrier offer with charge lines and an absolute UTC expiry.

    ``amount_basis`` is required on the new wire: amounts are per
    requested container and Core extends them by quantity exactly once.
    """

    amount_basis: Literal["PER_CONTAINER"]
    carrier: Annotated[str, Field(min_length=1, pattern=r"\S")]
    charges: Annotated[tuple[OfferCharge, ...], Field(min_length=1, max_length=50)]
    expires_at: AwareDatetime


class CarrierOfferSearchResponse(_CarrierModel):
    """Provider search result; both fields are null when no offer exists."""

    offer: CarrierOffer | None
    offer_reference: str | None


class CarrierOfferProvider(Protocol):
    """Async structural seam every carrier offer provider must satisfy."""

    async def search(
        self, request: CarrierOfferSearchRequest
    ) -> CarrierOfferSearchResponse:
        """Return one wire-shaped offer result for a validated request."""
        ...
