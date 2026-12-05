"""Versioned request models for POST /v1/render/quote (ai-engine.yaml).

Envelope v1 is the historical original-currency wire and is rendered
verbatim forever (architecture rule 9). Envelope v2 is the USD-canonical
customer wire: it carries only document metadata, canonical USD commercial
groups and the authoritative USD total. Legacy costs, original-currency
amounts, FX pins, warnings and assumptions never enter the v2 payload
(spec 2026-12-01, D8).

The structured models forbid unknown keys so ``organization_id`` cannot
ride along inside them (rule 2); ``branding`` stays an opaque object Core
owns, carried verbatim. Money arrives as Go decimal strings — validated
as strings, never used in renderer arithmetic.
"""

from __future__ import annotations

import datetime
from decimal import Decimal
from typing import Annotated, Literal, Self
from uuid import UUID

from pydantic import (
    BaseModel,
    ConfigDict,
    Field,
    StringConstraints,
    model_validator,
)

Currency = Annotated[str, StringConstraints(pattern=r"^[A-Z]{3}$")]
Locode = Annotated[str, StringConstraints(pattern=r"^[A-Z]{2}[A-Z0-9]{3}$")]
SaleDecimal = Annotated[
    str, StringConstraints(pattern=r"^-?[0-9]{1,16}(\.[0-9]{1,2})?$")
]
CentDecimal = Annotated[str, StringConstraints(pattern=r"^-?[0-9]{1,16}\.[0-9]{2}$")]
PayloadGroup = Literal["INTERNATIONAL_FREIGHT", "LOCAL_FEES", "SERVICE_TAXES"]

_PAYLOAD_GROUP_ORDER: dict[str, int] = {
    "INTERNATIONAL_FREIGHT": 0,
    "LOCAL_FEES": 1,
    "SERVICE_TAXES": 2,
}


class _Model(BaseModel):
    model_config = ConfigDict(extra="forbid")


class RenderCommercialLineV1(_Model):
    """One historical sell-side row: description and pinned sale amount."""

    description: str
    sell_original: SaleDecimal


class RenderCommercialGroupV1(_Model):
    """A historical pinned (group, currency) subtotal with its lines."""

    group: PayloadGroup
    currency: Currency
    sell_original: SaleDecimal
    lines: Annotated[list[RenderCommercialLineV1], Field(min_length=1)]


class RenderCommercialLineV2(_Model):
    """One USD-canonical sell-side row, without provenance or costs."""

    description: str
    sell_amount: CentDecimal


class RenderCommercialGroupV2(_Model):
    """One canonical payload-group subtotal; v2 commercial money is USD."""

    group: PayloadGroup
    currency: Literal["USD"]
    sell_amount: CentDecimal
    lines: Annotated[list[RenderCommercialLineV2], Field(min_length=1)]


class RenderLine(_Model):
    """Legacy BRL line row — internal v1 figures, never printed on the PDF."""

    category: Literal[
        "INTL_FREIGHT",
        "ORIGIN_CHARGES",
        "TERMINAL_STORAGE_THC",
        "CUSTOMS_DISPATCH",
        "SURCHARGE",
        "INSURANCE",
        "DESTINATION_CHARGES",
    ]
    description: str
    original_currency: Currency
    original_amount: Decimal
    fx_rate_used: Decimal
    sell_amount_brl: Decimal
    flags: list[str]


class RenderQuoteBase(_Model):
    """Document metadata shared by every pricing-envelope version."""

    quote_number: str = Field(min_length=1)
    version: int = Field(gt=0)
    quote_date: datetime.date | None = None
    valid_until: datetime.date | None = None
    modal: Literal["FCL", "LCL", "AIR"]
    direction: Literal["IMPORT", "EXPORT"]
    incoterm: Literal[
        "EXW", "FCA", "FAS", "FOB", "CFR", "CIF", "CPT", "CIP", "DAP", "DPU", "DDP"
    ]
    origin_locode: Locode
    dest_locode: Locode
    equipment_or_unit: str | None = None


class RenderQuoteV1(RenderQuoteBase):
    """The frozen historical render payload (absent blob version means v1)."""

    pricing_envelope_version: Literal[1]
    lines: list[RenderLine]
    commercial_groups: list[RenderCommercialGroupV1]
    total_brl: Decimal
    overall_confidence: Decimal = Field(ge=0, le=1)
    warnings: list[str]
    assumptions: list[str]

    @model_validator(mode="after")
    def _check_priced_collections(self) -> Self:
        # Shape consistency only — Core alone decides which business
        # cases legitimately carry no charges (a pinned nothing-payable
        # result); the engine never derives emptiness itself.
        if bool(self.lines) != bool(self.commercial_groups):
            raise ValueError(
                "lines and commercial_groups must both be empty or both be populated"
            )
        if not self.lines and self.total_brl != 0:
            raise ValueError("a quote without charges requires a zero total")
        return self


class RenderQuoteV2(RenderQuoteBase):
    """The USD-canonical customer payload — sell amounts only, no internals."""

    pricing_envelope_version: Literal[2]
    commercial_groups: list[RenderCommercialGroupV2]
    total_usd: CentDecimal

    @model_validator(mode="after")
    def _check_canonical_groups(self) -> Self:
        if not self.commercial_groups and not Decimal(self.total_usd).is_zero():
            raise ValueError("a v2 quote without charges requires a zero USD total")
        groups = [group.group for group in self.commercial_groups]
        if len(set(groups)) != len(groups):
            raise ValueError("v2 commercial_groups must be unique per payload group")
        positions = [_PAYLOAD_GROUP_ORDER[group] for group in groups]
        if positions != sorted(positions):
            raise ValueError("v2 commercial_groups must use canonical group order")
        return self


RenderQuote = Annotated[
    RenderQuoteV1 | RenderQuoteV2, Field(discriminator="pricing_envelope_version")
]


class RenderOrg(_Model):
    """The tenant's display identity — never an identifier (rule 2)."""

    name: str
    from_name: str
    reply_to: str


class RenderRequest(_Model):
    """POST /v1/render/quote body — validated before any rendering."""

    correlation_id: UUID
    quote: RenderQuote
    branding: dict[str, object]
    org: RenderOrg
