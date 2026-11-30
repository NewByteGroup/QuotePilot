"""Deterministic offline synthetic carrier connector.

The public surface is the shared ``connectors.carrier_offers`` provider
protocol and decimal-string wire response shapes ratified in #73, the
connector-local narrowed request, the deterministic provider, and its lane
error. This package performs no HTTP, database, credential, environment, or
live-carrier access — it is offline test data only and must never be wired
as a LIVE fallback.
"""

from connectors.carrier_offers import CarrierOfferProvider
from connectors.synthetic_carrier.models import (
    CarrierOffer,
    CarrierOfferSearchRequest,
    CarrierOfferSearchResponse,
    OfferCharge,
)
from connectors.synthetic_carrier.provider import (
    SyntheticCarrierProvider,
    UnsupportedLaneError,
)

__all__ = [
    "CarrierOffer",
    "CarrierOfferProvider",
    "CarrierOfferSearchRequest",
    "CarrierOfferSearchResponse",
    "OfferCharge",
    "SyntheticCarrierProvider",
    "UnsupportedLaneError",
]
