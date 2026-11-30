"""Deterministic offline synthetic carrier connector.

The public surface is the shared ``connectors.carrier_offers`` provider
protocol and wire response shapes, the connector-local narrowed request,
the deterministic provider, and its lane error. This package performs no
HTTP, database, credential, environment, or live-carrier access.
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
