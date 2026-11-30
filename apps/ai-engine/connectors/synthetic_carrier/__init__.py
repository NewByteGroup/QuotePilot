"""Deterministic offline synthetic carrier connector.

The public surface is the provisional connector-internal request/response
shape, the structural provider protocol, the deterministic provider, and its
lane error. This package performs no HTTP, database, credential, environment,
or live-carrier access.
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
