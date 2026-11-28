# synthetic_carrier connector

Deterministic, offline carrier-offer provider used to exercise QuotePilot's
carrier connector seam before live carrier adapters are wired. It is **not** a
live integration and does not perform HTTP, database, storage, credential, or
environment access.

The request/response shape is provisional and connector-internal. It is shaped
like the expected wire seam, but it is not a change to the shared contract
schema and still requires owner approval before cross-service use.

**HTTP wiring gate (#73):** This connector serializes `amount` as a decimal
string and rejects numeric input at its local model boundary. The provisional
`packages/contracts/openapi/ai-engine.yaml` still declares `amount` as `number`.
Do not use these connector models as HTTP schemas until the contract owner
approves one representation and Go/Python wire tests pin it.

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
