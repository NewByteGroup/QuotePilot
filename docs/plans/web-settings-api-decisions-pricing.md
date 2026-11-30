# Web settings API — /v1/pricing-rules decisions

Working notes for Pedro + Marcelo, written by the `feat/web-pricing-rules`
lane implementing `GET/POST/PATCH /v1/pricing-rules*` over
`app.pricing_rules` (migration 0002, `internal/webapi/pricing.go`). Every
section below is a place where the web contract
(`packages/contracts/openapi/{web-api,core-api}.yaml` +
`apps/web/src/mocks/platform-fixtures.ts`) and the domain schema
disagree. The implemented behavior is stated first, then the decision
the owners must make.

## Served mapping (implemented)

| Contract field | Domain source | Note |
|---|---|---|
| `targetMarginPercent` | catch-all `default_target_margin` ×100 | row: `modal='ALL'`, NULL locodes; `"0.00"` when no row |
| `fxSpreadPercent` | catch-all `fx_safety_spread` ×100 | `"0.00"` matches the column default |
| `dispatchFee` | first `fixed_fees_json` entry with `category=CUSTOMS_DISPATCH` | `{0.00, BRL}` when absent — Delta 3 |
| `marginFloorPercent` | **same column as `targetMarginPercent`** | Delta 1 — flagged, needs a decision |
| `routeMargins[].defaultMarginPercent` | catch-all `default_target_margin` ×100 | what an uncustomized route gets |
| `routeMargins[].appliedMarginPercent` | `route_target_margin`, else the row's `default_target_margin` | the engine's own pick (`loadPriceRule`) |
| `routeMargins[].customized` | `applied ≠ global default` | mirrors the mock's rule |
| `automations[]` | only `auto_approve_high_confidence` | listed only when the catch-all row exists — Delta 2 |

Write paths: `POST route-margins` upserts `(org, 'ALL', origin, dest)`
under the `UNIQUE NULLS NOT DISTINCT` key — idempotent, one tx, the 200
re-reads the committed state. `marginPercent: null` stores
`route_target_margin = NULL`. `PATCH automations/{key}` writes
`auto_approve_threshold` (enable → `0.95`, disable → `1.0`).

## Delta 1 — `marginFloorPercent` (percent)

**Mock:** `"8.0"` — a distinct floor under the 12% target ("piso de
margem por rota"; `AddRouteDialog` applies it when `marginPercent` is
null).

**Domain:** no percent floor exists. The margin floor is
`min_markup_usd` — absolute USD per FCL container (RFC-001 §9: sell =
`Net + max(Net × M_route, min_markup_usd × containers)`). It cannot be
expressed in a percent field without a freight base.

**Implemented:** `marginFloorPercent` serves `default_target_margin` —
the domain's only percent margin, and the margin non-customized routes
actually get. `marginPercent: null` on POST therefore applies the global
default margin, not a distinct floor.

**Decide (Pedro+Marcelo):** (a) add a `margin_floor_percent` column to
`pricing_rules` (schema change — Pedro); (b) change the contract to
expose `minMarkupUsd` as `Money` instead of a percent; (c) accept
floor == target as the v1 truth and adjust the UI copy ("piso global" →
"margem padrão").

## Delta 2 — `automations[]` keys

**Mock keys:** `auto_approve_high_confidence`,
`recalculate_on_fx_change`, `block_negative_margin`,
`alert_sla_under_30_min`, `apply_global_floor`.

**Domain:** only `auto_approve_threshold` exists as storage. The
negative-margin block is the approve gate (`ReasonNegativeMargin`) and
the 30-min SLA flag is an inbox constant — fixed pipeline behavior,
never toggles. `recalculate_on_fx_change` and `apply_global_floor` have
neither storage nor behavior today.

**Implemented:** GET lists only `auto_approve_high_confidence` — and
only when the catch-all row exists (an org with no rules has no
automation resource). PATCH writes the threshold; every other key
answers `404 not_found` — the only refusal the contract declares for
this operation (there is no 422 on `updatePricingAutomation`). Serving
unstorable keys as `enabled:false` would invent a switch that can never
work; serving pipeline constants as `enabled:true` would promise a
switch that must never be flipped — both rejected as dishonest. Note:
re-enabling restores `0.95` — a custom threshold is not preserved (no
"last enabled" storage).

**Decide:** (a) add automation flag storage (a `jsonb` flags column or
per-key columns on `pricing_rules`); (b) trim the contract/UI to the
stored key; (c) turn the pipeline constants into real toggleable
automations with persistence.

## Delta 3 — `dispatchFee`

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

## Delta 4 — modal-less routes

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

- `cmd/server` does not yet mount the three routes — wiring needed
  (`Authenticate` + `ResolveTenantDefault`, same as the other `/v1`
  routes).
- `updatedAt`: the task brief mentioned it, but the generated
  `PricingRules` schema has no such field — nothing to serve.
- `min_markup_usd` (the FCL per-container floor) has no contract field
  at all — see Delta 1 option (b).
