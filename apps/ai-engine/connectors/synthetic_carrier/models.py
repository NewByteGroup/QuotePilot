"""Connector-local request narrowing for the synthetic carrier provider.

The response classes and decimal-string money semantics moved to the shared
``connectors.carrier_offers`` seam (#73); this module re-exports them and
keeps only the synthetic-specific request narrowing (fixed equipment tokens,
a quantity cap, and a ``ready_date`` bound that leaves room for the
synthetic validity window).

The synthetic provider is offline-only test data — it is never a LIVE
fallback and must not be wired as one.
"""

from __future__ import annotations

from datetime import date, timedelta
from typing import Annotated, Literal

from pydantic import Field

from connectors.carrier_offers.models import (
    CarrierOffer as CarrierOffer,
)
from connectors.carrier_offers.models import (
    CarrierOfferSearchRequest as WireRequest,
)
from connectors.carrier_offers.models import (
    CarrierOfferSearchResponse as CarrierOfferSearchResponse,
)
from connectors.carrier_offers.models import (
    Locode as Locode,
)
from connectors.carrier_offers.models import (
    OfferCharge as OfferCharge,
)

SYNTHETIC_VALIDITY_DAYS = 30
"""Number of days a synthetic offer remains valid after the ready date."""

EquipmentCode = Literal["20DV", "20GP", "22G1", "40DV", "40GP", "42G1", "40HC", "45G1"]
"""ISO-equipment tokens accepted at this connector seam."""


class CarrierOfferSearchRequest(WireRequest):
    """Shared request narrowed to the synthetic provider's fixed catalog.

    The provider revalidates every wire request through this model before
    catalog use; direct construction keeps the same ``ValidationError``
    behavior.

    Example:
        ``CarrierOfferSearchRequest.model_validate({"correlation_id": ..., ...})``
    """

    equipment_or_unit: EquipmentCode
    quantity: Annotated[int, Field(strict=True, ge=1, le=1000)]
    ready_date: Annotated[
        date, Field(le=date.max - timedelta(days=SYNTHETIC_VALIDITY_DAYS))
    ]
