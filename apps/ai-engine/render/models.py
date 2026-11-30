"""Request models for POST /v1/render/quote (ai-engine.yaml).

The wire shape mirrors the provisional OpenAPI contract: one quote
version's display fields, its pinned sell-side commercial groups (the
only amounts the customer PDF may show — RFC-001 §5/6), the legacy BRL
line rows kept for compatibility, the org's verbatim branding blob and
its display identity. No tenant identifier exists on the wire (rule 2):
the structured models forbid unknown keys so ``organization_id`` cannot
ride along inside them; ``branding`` stays an opaque object Core owns,
carried verbatim. Money arrives as Go decimal strings — validated as
strings, never parsed into arithmetic (AGENTS.md: the renderer does no
money math, display formatting only).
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
PayloadGroup = Literal["INTERNATIONAL_FREIGHT", "LOCAL_FEES", "SERVICE_TAXES"]


class _Model(BaseModel):
    model_config = ConfigDict(extra="forbid")


class RenderCommercialLine(_Model):
    """One sell-side document row: description and pinned sale amount."""

    description: str
    sell_original: SaleDecimal


class RenderCommercialGroup(_Model):
    """A pinned (group, currency) subtotal with its document lines."""

    group: PayloadGroup
    currency: Currency
    sell_original: SaleDecimal
    lines: Annotated[list[RenderCommercialLine], Field(min_length=1)]


class RenderLine(_Model):
    """Legacy BRL line row — internal figures, never printed on the PDF."""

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


class RenderQuote(_Model):
    """The quote slice the document renders (``quote`` in the contract)."""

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
    lines: list[RenderLine]
    commercial_groups: list[RenderCommercialGroup]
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
