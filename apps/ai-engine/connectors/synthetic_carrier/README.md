# synthetic_carrier connector

Deterministic, offline carrier-offer provider used to exercise QuotePilot's
carrier connector seam before live carrier adapters are wired. It is **not** a
live integration and does not perform HTTP, database, storage, credential, or
environment access.

Request and response use the shared `connectors.carrier_offers` wire models,
which mirror `POST /v1/carrier-offers/search` in
`packages/contracts/openapi/ai-engine.yaml` (#73). The provider accepts the
shared wire request and narrows it to its fixed catalog (equipment tokens,
quantity 1-1000, a bounded `ready_date`) before any catalog lookup; wire
values outside the catalog fail validation during `search` rather than
reaching a lookup.

Money on the wire is a decimal string: `amount` serializes as a positive
plain decimal string and JSON numbers are rejected at the model boundary.
Core owns LIVE/MIRROR source labeling.

**Offline only — never a LIVE fallback.** This provider fabricates
deterministic answers from literal catalogs; wiring it behind the S3a route
would let Core's `LiveFetcher` label fabricated data as LIVE. It exists for
tests and local development only.

## Usage

The maritime-port catalog is mandatory caller-provided offline configuration.
There is no hidden origin-data lookup, lane-specific fallback, dataset bundled
here, or magical acceptance of arbitrary ports.

```python
from connectors.synthetic_carrier import (
    CarrierOfferSearchRequest,
    SyntheticCarrierProvider,
)

ports = frozenset({"BRSSZ", "DEHAM"})
provider = SyntheticCarrierProvider(ports)
request = CarrierOfferSearchRequest.model_validate(
    {
        "correlation_id": "1fbd1db9-ca0b-40de-bfd7-f5383c1a46f6",
        "origin_locode": "DEHAM",
        "dest_locode": "BRSSZ",
        "equipment_or_unit": "40HC",
        "quantity": 2,
        "ready_date": "2026-11-28",
    }
)
response = await provider.search(request)
```

The exported `CarrierOfferSearchRequest` is the catalog-narrowed model; the
shared `connectors.carrier_offers.CarrierOfferSearchRequest` is equally
accepted and is revalidated to the same bounds inside `search`.

Supported lanes cross Brazil exactly once (for example `DEHAM -> BRSSZ` or
`BRSSZ -> DEHAM`). Unsupported lanes raise `UnsupportedLaneError`.

This provider handles dry FCL only (`20DV`, `40DV`, `40HC` and their listed
aliases), with a connector-local quantity limit of 1-1000; larger counts and
other equipment are outside this connector's test contract. Aliases are
`20GP`/`22G1` for `20DV`, `40GP`/`42G1` for `40DV`, and `45G1` for `40HC`.

## Determinism

Amounts are selected from fixed literal USD catalogs. SHA-256 arithmetic is
used only to choose a deterministic catalog index from:

- the `synthetic-fcl-v2` seed version,
- origin and destination UN/LOCODEs in request order,
- the canonical equipment family (`20DV`, `40DV`, `40HC`; accepted aliases
  resolve to these), and
- the cargo-ready date.

No monetary arithmetic happens in this connector; quote math belongs to the Go
pricing engine.

Quantity changes the `MIR-...` offer reference, not per-unit amounts. Equipment
aliases share canonical prices while charge lines echo the originally requested
equipment token, because core matches those charge tokens verbatim. Charge
amounts serialize in JSON as decimal strings and `expires_at` as an ISO UTC
datetime.

## Tests

Tests use only the synthetic port catalog, `asyncio.run`, and pinned golden
fixtures under `tests/fixtures/synthetic_carrier/old/`; there is no live
network, carrier API, HTTP adapter, or database in this slice.
