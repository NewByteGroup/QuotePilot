"""Deterministic offline synthetic carrier connector.

The response models are the shared ``connectors.carrier_offers``
decimal-string wire shapes ratified in #73; the request is narrowed to this
provider's fixed catalog. This package performs no HTTP, database,
credential, environment, or live-carrier access — it is offline test data
only and must never be wired as a LIVE fallback.
"""

from connectors.synthetic_carrier.models import (
    CarrierOffer,
    CarrierOfferSearchRequest,
    CarrierOfferSearchResponse,
    OfferCharge,
)
from connectors.synthetic_carrier.provider import (
    CarrierOfferProvider,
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
