# Web settings API — /v1/pricing-rules decisions

Working notes for Pedro + Marcelo on `GET/POST/PATCH /v1/pricing-rules*`
over `app.pricing_rules` (migration 0002, `internal/webapi/pricing.go`).
The contract/domain deltas the owners settled are marked **RESOLVED**
with the decision date; the remaining gaps stay open below.

## Served mapping (current)

| Contract field | Domain source | Note |
|---|---|---|
| `targetMarginPercent` | catch-all `default_target_margin` ×100 | row: `modal='ALL'`, NULL locodes; `"0.00"` when no row |
| `fxSpreadPercent` | catch-all `fx_safety_spread` ×100 | `"0.00"` matches the column default |
| `dispatchFee` | first `fixed_fees_json` entry with `category=CUSTOMS_DISPATCH` | `{0.00, BRL}` when absent — Delta 3 |
| `minMarkupUsd` | catch-all `min_markup_usd` | USD `Money`; NULL or no row serves `{"amount":"0.00","currency":"USD"}` — RESOLVED Delta 1 |
| `routeMargins[].defaultMarginPercent` | the route row's `default_target_margin` ×100 | what an uncustomized route gets |
| `routeMargins[].appliedMarginPercent` | `route_target_margin`, else the row's `default_target_margin` | the engine's own pick (`loadPriceRule`) |
| `routeMargins[].customized` | `applied ≠ route default` | matches the null-margin inheritance semantics |
| `automations[]` | only `auto_approve_high_confidence` | listed only when the catch-all row exists — RESOLVED Delta 2 |

Write paths: `POST route-margins` upserts `(org, 'ALL', origin, dest)`
under the `UNIQUE NULLS NOT DISTINCT` key — idempotent, one tx, the 200
re-reads the committed state. `marginPercent: null` stores
`route_target_margin = NULL`, so the row default margin is inherited.
`PATCH automations/{key}` writes `auto_approve_threshold` (enable →
`0.95`, disable → `1.0`).

## Delta 1 — minimum markup (RESOLVED 2025-12-01)

**Decision (Pedro+Marcelo):** align the UI and contract with the domain:
the floor is `minMarkupUsd`, a `Money` object in USD per FCL container.
No new percent-floor column is added, and serving the target margin as if
it were a floor is rejected. RFC-001 §9 remains the pricing truth: sell =
`Net + max(Net × M_route, min_markup_usd × containers)`.

**Consequence:** `PricingRules.minMarkupUsd` reuses the contract's
`Money` schema. The backend reads the catch-all row's `min_markup_usd`
and emits a decimal-string USD amount at cent scale; a missing row or a
NULL column is the engine's zero floor (`0.00`). The route POST keeps
its existing storage behavior, now described honestly: a null
`marginPercent` inherits the route default margin rather than applying a
percent floor.

## Delta 2 — `automations[]` keys (RESOLVED 2025-12-01)

**Decision (Pedro+Marcelo):** keep only
`auto_approve_high_confidence`. The mock-only automation keys are removed
from the contract-facing UI, fixtures and docs instead of being given
storage or fake states.

**Consequence:** GET lists the one stored toggle only when the catch-all
row exists (an org with no rules has no automation resource). PATCH writes
the threshold; every other key answers `404 not_found` — the only refusal
the contract declares for this operation. Re-enabling restores `0.95`: a
custom threshold is still not preserved because there is no "last enabled"
storage.

## Delta 3 — `dispatchFee` (open)

**Mock:** one `Money` `{350.00, BRL}` ("taxa fixa de despacho").

**Domain:** `fixed_fees_json` is a *list* of
`{charge_code, description, category, amount, currency}` entries
(`pricing.FixedFee`); "despacho" maps to `CUSTOMS_DISPATCH`.

**Implemented:** serves the first `CUSTOMS_DISPATCH`-category entry
verbatim (stored amount + currency); absent → `{0.00, BRL}`.

**Decide:** is the dispatch fee a named single fee (dedicated column or
a `charge_code` convention) or a view over the list? Multiple
dispatch-scoped entries currently collapse to the first. Currency is
served verbatim — issue #139's BRL→USD migration may redefine the
configured currency; no conversion is applied anywhere.

## Delta 4 — modal-less routes (open)

**Contract:** `Route = {origin, destination}` — no modal.
**Domain:** `modal` is `FCL/LCL/AIR/ALL`; the engine resolves
route > modal > ALL.

**Implemented:** the surface reads and writes `modal='ALL'` route rows
only (they apply to every modal — engine rank 3). Rows seeded for a
specific modal are invisible to this surface and would shadow the
'ALL' row at price time (rank 1).

**Decide:** `Route` gains a `modal` member, or the surface stays
'ALL'-only.

## Delta 5 — missing catch-all row (write prerequisites)

`default_target_margin` is `NOT NULL` with no column default: a route
row cannot be written honestly without a global margin to anchor its
fallback, and PATCH has no threshold row to flip.

**Implemented:** POST on an org without the catch-all answers
`400 bad_request` (the only refusal the operation declares) — creating a
row with a fabricated margin would silently reprice every quote.
PATCH automation on the same org answers `404` (the automation resource
does not exist). GET still serves zeros — a read describes absence, a
write refuses it.

## Delta 6 — locode case hygiene

`UnLocode` is uppercase-only and the handler validates the pattern itself
(the generated binder does not). The engine compares
`upper(locode)`-normalized, so a row seeded out-of-band in another case
would coexist with an API-written row as a *second* unique tuple — the
upsert cannot deduplicate it. Noted as a caveat: rule writes should go
through this surface (or always be seeded uppercase).

## Out of scope (needs elsewhere)

- `updatedAt`: the task brief mentioned it, but the generated
  `PricingRules` schema has no such field — nothing to serve.
