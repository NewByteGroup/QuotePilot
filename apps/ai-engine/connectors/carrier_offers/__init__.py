"""Shared carrier offer search wire models and provider seam (#73).

The request/response shapes mirror ``POST /v1/carrier-offers/search`` in
``packages/contracts/openapi/ai-engine.yaml``. Provider adapters (offline
normalizers today, live carriers in a follow-up) consume the request and
return the normalized response; Core owns LIVE/MIRROR labeling and
revalidates the untrusted payload before persisting it.
"""

from connectors.carrier_offers.models import (
    CarrierOffer,
    CarrierOfferProvider,
    CarrierOfferSearchRequest,
    CarrierOfferSearchResponse,
    Locode,
    OfferCharge,
)

__all__ = [
    "CarrierOffer",
    "CarrierOfferProvider",
    "CarrierOfferSearchRequest",
    "CarrierOfferSearchResponse",
    "Locode",
    "OfferCharge",
]
