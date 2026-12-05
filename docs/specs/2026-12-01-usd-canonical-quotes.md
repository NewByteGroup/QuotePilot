# Spec: USD-canonical quotes

Date: 2026-12-01. Status: **Approved design baseline for the USD-standardization
epic — Lane L0**. This document is the downstream implementation contract for the
pricing engine, persistence/read lanes and renderer lane. It supersedes the
display-only scope of `2026-11-30-usd-quote-view.md` for new quote versions;
that spec remains the compatibility definition for pre-existing v1 envelopes.

## Approved decisions

Pedro approved these nine decisions verbatim. Lane implementations must not
re-open them here; deviations need a new explicit decision.

- **D1 — Conversion happens at pricing time.** The engine computes in USD
  internally. Line items keep `original_currency`/`original_amount` provenance.
- **D2 — Conversion rate.** PTAX previous business day for everything.
  `fx_safety_spread` remains the engine's internal safety margin on
  carrier-charged lines; it is a pricing input, never a customer-display note.
- **D3 — Storage.** New SQL-queryable `*_usd` columns on `quotes` and
  `quote_line_items`. BRL columns continue to be written in parallel during
  the transition and die in a later migration.
- **D4 — Margin gate.** The negative-margin gate compares in USD.
- **D5 — Line sells.** `quote_line_items` gains `sell_amount_usd`.
- **D6 — History.** Historical versions are immutable and keep rendering in
  their original currency forever (architecture rule 9). The existing
  PTAX-previous-business-day/14-day-window logic in
  `internal/pricing/usd_display.go` is the canonical conversion rule.
- **D7 — Scheduled FX.** A River periodic job syncs PTAX daily; FX is
  load-bearing. CARRIER and CUSTOMS feeds are out of scope for this epic.
- **D8 — Customer output.** Customer PDF/email renders clean USD only, with
  no provenance footnote. Provenance belongs to the internal audit UI.
- **D9 — dispatchFee.** Settings stores USD natively going forward. **Not in
  L0 and not in this epic lane's contract diff**: the parallel pricing-rules
  lane owns the `PricingRules` schema surface (`marginFloorPercent`,
  `minMarkupUsd`, dispatch fee) and is already mid-flight.

## Terms

- **Canonical amount**: the authoritative USD amount computed at pricing time.
- **Legacy amount**: the transitional BRL materialization written only so old
  readers and the migration-era schema keep working. It is derived from the
  canonical USD amount and must never feed pricing back into the engine.
- **Provenance**: the source currency and source net amount of a line, plus
  the FX pins that explain conversion. Provenance is internal audit data, not
  customer document content.
- **Envelope v1**: every `pricing_result_json` blob without a top-level
  `envelope_version`. Its current BRL/internal and original-currency/display
  semantics stay frozen.
- **Envelope v2**: the USD-canonical blob defined below, marked
  `"envelope_version": 2`.

## Canonical conversion rule

The canonical conversion rule is exactly the policy already implemented by
`internal/pricing/usd_display.go` (`displayPTAX` and `usdAmount`), promoted
from a display projection to the pricing basis:

1. Anchor the lookup at `priced_at` in UTC. The target date is the previous
   business day, skipping Saturdays and Sundays only; there is no holiday
   calendar. Holidays are handled because the newest available prior bulletin
   inside the window is selected.
2. Accept only `source='PTAX'`, positive rates, `rate_date <= target date`,
   and `rate_date >= priced_atUTC00:00 - 14 calendar days`. Never accept a
   rate newer than the target date. The 14-day boundary itself is inclusive,
   matching `displayPTAX`.
3. Every conversion pivots through BRL. For an amount `A` in currency `X`:

   ```text
   USD(A, X) = A × PTAX_BRL_per_X / PTAX_BRL_per_USD
   ```

   For BRL the numerator is exactly `1`; for USD the direct amount is the
   pivot result before any carrier safety uplift. Round half-up to cents once
   for each canonical materialized amount; never round an intermediate BRL
   pivot amount and then continue pricing from it.
4. PTAX USD is the denominator pin. Because transitional BRL columns are
   derived from canonical USD, a quote with non-zero payable amounts cannot be
   written honestly without the USD pin. It is therefore a required rate even
   when every source line is already USD. The zero-line/nothing-payable cases
   (DDP import, EXW export) remain valid zero quotes and resolve no rate.
5. Carrier-charged lines are the same set the current engine marks as
   `candLine.carrier`: freight and carrier surcharges, including carrier-offer
   charges. For those lines, the numerator rate is multiplied by
   `(1 + fx_safety_spread)` unless the source currency is BRL. This uplift is
   part of the internal cost basis before markup/pass-through pricing. For a
   USD-denominated carrier charge the PTAX denominator cancels arithmetically,
   so the uplift still applies as `amount × (1 + spread)`; that is the legacy
   carrier-path semantic carried into USD. Non-carrier lines use spread zero.
   CUSTOMS and CARRIER rows no longer participate in canonical conversion.
6. Missing, nonpositive or out-of-window PTAX for any required currency keeps
   the current all-or-nothing behavior: the RFQ parks as pricing-incomplete
   with `MISSING_FX:<currency>`; no partial quote, partial USD total or mixed
   live-rate substitute is written. This is the same operational outcome as
   today's MISSING_FX park.
7. Rates pinned into a quote version are never re-resolved. Backfilling PTAX
   later changes only future pricing runs and future versions.

Cheapest-cost comparison, markup aggregation, pass-through amounts,
`min_markup_usd` and the negative-margin comparison all use the unrounded or
cent-rounded USD amounts exactly as the current engine uses BRL today. The FCL
floor is already USD-native in the input, so it no longer converts through the
carrier path.

## Envelope v1 compatibility and envelope v2 shape

### Versioning and reader rules

`pricing_result_json` gains a required top-level `envelope_version` only for
new writes. Absence means v1. Readers in `internal/jobs`, `internal/webapi`,
`internal/quotes` and `internal/pricing` must implement this matrix:

| Stored blob | Reader behavior |
|---|---|
| no `envelope_version` or `1` | decode with the current v1 semantics; do not rewrite or "upgrade" the stored blob |
| `envelope_version: 2` | decode with the USD-canonical semantics below |
| any other value | fail loudly as contract drift; never guess or silently reinterpret |

`fallback_reason` remains a sibling envelope key outside the pure engine
output. It is always present on new writes (`null` when absent) and the edit
path must preserve it exactly as it does today.

### v2 top level

Envelope v2 carries these top-level money fields:

- `total_cost_usd` — sum of rounded payable-line `cost_usd` values.
- `final_price_usd` — sum of rounded payable-line `sell_usd` values; the
  authoritative customer total.
- `total_cost_brl` — transitional sum of derived rounded payable-line BRL
  costs.
- `final_price_brl` — transitional sum of derived rounded payable-line BRL
  sells.

The invariants are per currency independently:

```text
sum(lines.cost_usd)  == total_cost_usd
sum(lines.sell_usd)  == final_price_usd
sum(lines.cost_brl)  == total_cost_brl
sum(lines.sell_brl)  == final_price_brl
```

Alternatives never enter these sums. BRL values are derived line-by-line from
the canonical USD line amounts at the pinned PTAX USD rate, rounded half-up to
cents; the header is their sum. They are compatibility materializations only.

### v2 line shape

A v2 payable line and alternative carry:

- the existing audit identity: category, payload group, charge code,
  description, source type and source pins;
- `currency` — retained under the legacy key for wire stability, but in v2 it
  means **original/provenance currency**, not customer display currency;
- `original_amount` — the source-currency net cost, unchanged provenance;
- `cost_usd`, `sell_usd` — canonical cent-rounded USD amounts;
- `cost_brl`, `sell_brl` — derived transitional amounts;
- `fx_rate_used` — legacy compatibility rate in BRL per original-currency
  unit, including the carrier spread in the numerator when applicable. It is
  provenance for old rows and must not be used to recompute canonical USD;
- `flags` unchanged.

`sell_original` is not part of v2 semantics. A v2 writer may omit it; readers
must not require it. The original currency is provenance only. Customer-facing
sell amounts are USD.

### v2 groups and FX pins

In v2, `groups` are canonical commercial groups: at most one per payload
group (`INTERNATIONAL_FREIGHT`, `LOCAL_FEES`, `SERVICE_TAXES`), always with
`currency: "USD"`. `cost` and `sell` are the sums of the group's payable
canonical USD line amounts. Empty payload groups are omitted; a
nothing-payable quote has an empty group list and zero totals.

`fx_applied` records the pinned PTAX rows actually required for the version,
including the USD denominator pin when one was required. Each entry keeps
`source`, `currency`, `date`, `rate` (BRL per unit) and `spread`. The same
PTAX row may appear once with spread zero and once with the organization
spread because carrier and non-carrier conversions use different multipliers.
CARRIER/CUSTOMS entries are valid only on v1 historical envelopes.

## Margin gate

`Output.NegativeMargin` in v2 compares `final_price_usd < total_cost_usd`.
Approval and send both read the pinned envelope and apply that comparison in
USD. A v1 envelope keeps its historical BRL comparison for reproduce-only
reads, but no new v1 write is created after the engine cutover. Approval must
not convert currencies live or use a rate other than the envelope pins.

## Storage migration 0024

Migration `0024_usd_canonical_columns.sql` is additive only:

| Table | Column | Type | Transition semantics |
|---|---|---|---|
| `app.quotes` | `cargo_cif_usd` | `numeric(14, 2) NULL` | canonical declared CIF basis when computable; NULL means not computable |
| `app.quotes` | `total_cost_usd` | `numeric(14, 2) NULL` | canonical sum of line costs |
| `app.quotes` | `final_price_usd` | `numeric(14, 2) NULL` | canonical sum of line sells |
| `app.quote_line_items` | `cost_amount_usd` | `numeric(14, 2) NULL` | canonical line cost |
| `app.quote_line_items` | `sell_amount_usd` | `numeric(14, 2) NULL` | canonical line sell |

No backfill is allowed. Rows written before the cutover keep NULL USD columns
and BRL-only semantics forever. New v2 writes dual-write every populated USD
column and the legacy BRL columns in the same transaction. The new columns
must remain NULLable during transition; a later epic can enforce NOT NULL or
drop BRL columns only after readers and historical access no longer need the
split.

`cargo_cif_usd` is the declared CIF base (goods + freight + insurance) after
each component is converted by the canonical PTAX rule, rounded once at the
sum. `cargo_cif_brl` derives from that canonical USD total at the pinned PTAX
USD rate. If any required component or rate is absent, both CIF columns stay
NULL; NULL is the only honest "not computable" value.

## Write-path rules

The S3b worker remains the only caller of the pricing engine (ADR-004). For a
v2 COMPLETE output it writes in one tenant transaction:

- header `total_cost_usd`, `final_price_usd` and, when computable,
  `cargo_cif_usd`;
- line `cost_amount_usd` and `sell_amount_usd` in the same row order as the
  envelope lines;
- all legacy BRL columns populated as derived transition values;
- `fx_rates_applied_json` from the canonical PTAX pins;
- the full envelope v2 blob in `pricing_result_json`.

An INCOMPLETE output still follows the existing park path and does not write a
quote version. Zero-line COMPLETE outputs write zero totals without requiring
FX. Recalculation always creates a new version; it never updates the prior
version's amounts, envelope, PDF or rates.

## Edit path semantics

Manual edits are USD sells for v2. `POST /quotes/{id}/edit` interprets
`LineSellEdit.amount` as a decimal USD sell amount, not the line's original
currency. `ApplySellEdits` therefore inverts direction:

1. store the edited amount as `sell_usd` (cent-rounded);
2. derive the transitional `sell_brl` at the version's pinned PTAX USD rate;
3. recompute groups and USD/BRL totals from the line sums;
4. preserve costs, source pins, inputs hash, rate pins and `fallback_reason`;
5. mark edited lines `MANUAL_EDIT` and audit before/after in USD plus the
   original-currency provenance of the line.

A v2 edit never performs a live FX fetch and never rewrites the superseded
version. A v1 draft is legacy: it must not be edited into a mixed-semantics
version. The endpoint refuses it with 422 `validation_failed`; reprocessing
creates a v2 draft. This refusal is compatibility behavior, not a crash or
silent reinterpretation.
Historical v1 versions remain readable/renderable in original currency.

## Render contract for Lane L3

Core remains the owner of the render payload; `ai-engine` stays stateless and
never receives organization ids. The evolved internal render wire carries an
explicit `quote.pricing_envelope_version` (`1` or `2`) so historical rendering
is deterministic.

For **v2 customer documents**, Core sends only sell-side USD commercial data.
The JSON example below is the `quote` object member of `RenderRequest`, not a
new top-level envelope:

```json
{
  "pricing_envelope_version": 2,
  "total_usd": "1600.00",
  "commercial_groups": [
    {
      "group": "INTERNATIONAL_FREIGHT",
      "currency": "USD",
      "sell_amount": "1150.00",
      "lines": [
        { "description": "Ocean freight", "sell_amount": "1150.00" }
      ]
    }
  ]
}
```

The exact v2 rules are:

- one commercial group per non-empty payload group, in canonical group order;
- `currency` is always `USD`;
- `sell_amount` is a decimal string rounded to cents; a group subtotal equals
  the sum of its lines;
- `total_usd` equals `final_price_usd` and equals the sum of group subtotals;
- group/line fields are named `sell_amount`, not `sell_original`, because the
  original currency is no longer the commercial currency;
- no `original_amount`, original currency, FX rate, cost, margin, warning,
  assumption or spread appears in the customer document payload;
- no provenance footnote is rendered in PDF or email;
- the empty-group/zero-total shape is valid only for the nothing-payable DDP
  import and EXW export cases.

For **v1 historical versions**, Core may keep sending the legacy grouped
original-currency sell payload. The renderer must not convert it to USD and
must not reinterpret its amounts; rule 9 requires the historical document to
render in the original currency forever. Lane L3 owns the concrete
`ai-engine.yaml` evolution and template changes against this pinned behavior.

## API surface evolution

The public/web read surface is additive and keeps the #107 compatibility
fields. Primary means "the field new clients should use"; legacy means
"kept so existing clients and historical versions do not break".

### Inbox: `GET /v1/inbox/quotes`

- `InboxQuote.usdTotal` is the primary USD proposal total for a priced quote.
  For v2 it comes from `final_price_usd`; for compatible v1 rows it remains
  the pinned #107 display equivalent. Null means processing, missing FX on a
  legacy row, or a legacy row without a computable projection.
- `InboxQuote.pricingEnvelopeVersion` is the same optional `1|2` read aid the
  detail surface carries, so list clients can distinguish immutable legacy
  semantics without inspecting blobs.
- `estimatedTotal` is legacy compatibility. On v1 it is the old per-currency
  rollup; on v2 it may mirror the commercial USD total for old clients, but
  new clients must read `usdTotal`.

### Quote detail: `GET /v1/quotes/{quoteId}`

`PriceComposition` gains nullable primary fields:

- `totalCostUsd`, `proposalTotalUsd`, `marginUsd` — canonical USD totals for
  v2; null on legacy rows whose canonical columns are NULL;
- `fxPins` — the conversion provenance pins (`source`, `currency`,
  `rateDate`, `rate`, `spread`) from the envelope. v2 pins are PTAX-only;
  legacy v1 rows may expose CARRIER/CUSTOMS entries because those were the
  rates actually applied;
- `pricingEnvelopeVersion` — optional integer read aid, `1` or `2`, so the
  internal audit UI can explain semantics without inspecting blobs.

`PriceItem` gains nullable fields:

- `costAmountUsd` and `sellAmountUsd` — canonical USD line amounts;
- `originalAmount` — provenance net cost as a `Money` in the original
  currency.

Existing `amount` stays required for compatibility: on v1 it is the pinned
original-currency sell; on v2 it is the USD commercial sell. New clients use
`sellAmountUsd` for canonical money and `originalAmount` for provenance.
Existing `usdAmount` remains as the #107 compatibility alias and must agree
with `sellAmountUsd` whenever both are present. Existing `usdDisplay` remains;
on v2 it is derived from the canonical totals and pins, never a second source
of truth.

`totalCost`, `proposalTotal`, `margin` and `fx` are legacy compatibility
fields. They are not primary and their descriptions must say so. The internal
audit UI is the only place that shows original currency and FX provenance.

### Approval: `POST /quotes/{id}/approve`

`ApproveQuoteResponse` gains nullable `totalCostUsd`, `finalPriceUsd` and
`marginUsd`, read from the same version the approval gate evaluated. They are
null for transition-era rows with NULL USD columns. The response does not grow
line items; detail remains the line-level read.

## Scheduled PTAX sync job

Lane implementation adds a River worker with these pinned semantics:

- kind `fx_ptax_sync`, empty args, default queue; uniqueness on the empty args
  collapses concurrent live instances to one;
- schedule: once per calendar day at **06:15 America/Sao_Paulo** through a
  custom River `PeriodicSchedule` implementation (no new cron dependency),
  with `RunOnStart: true` so a deploy or leader restart catches up;
  the schedule computes the next São Paulo wall-clock instant and converts it
  to UTC rather than adding 24-hour offsets blindly;
- each run syncs a rolling 14-calendar-day window ending on the run's São
  Paulo date. USD is mandatory. EUR remains in the initial currency set
  because it is already warmed by the pricing path. The per-RFQ warm-up may
  continue as a best-effort backstop for additional extracted currencies;
  it is not a substitute for the daily USD/EUR sync;
- writes use the existing immutable `(source, currency, rate_date)` upsert
  (`ON CONFLICT DO NOTHING`). Re-runs are idempotent and partial progress is
  safe because rows are immutable market facts;
- any fetch/upsert error makes the job fail for River retry. Retryable
  failure is preferable to silent staleness. After final failure the next
  periodic tick still runs; pricing that lacks a required pin parks
  `MISSING_FX` rather than calling a non-PTAX source or inventing a rate;
- logs carry counts, currencies and error class only — never rates, margins
  or tenant content. The job is platform-global and runs outside every tenant
  transaction.

CARRIER and CUSTOMS feed automation remains explicitly out of scope. Their
tables/rows are not deleted by this epic; they simply have no role in v2
canonical conversion.

## Migration notes and non-goals

- Historical rows stay NULL in every new USD column. Do not backfill.
- Historical v1 blobs are never rewritten to add `envelope_version` or USD
  fields. Readers branch by version at read time.
- Old PDFs and stored render payloads are immutable. Re-rendering a v1 version
  means reproducing its original-currency document, not converting it.
- `dispatchFee` becoming USD-native is approved directionally (D9) but belongs
  to the parallel pricing-rules lane. This spec does not change
  `PricingRules`, `marginFloorPercent`, `minMarkupUsd` or any settings API
  schema.
- Removing BRL columns, tightening USD columns to NOT NULL, deleting legacy
  v1 readers, and removing transitional API fields are later cleanup work.

## Acceptance evidence for downstream lanes

A downstream implementation is complete only when:

1. A mixed EUR/USD/BRL quote uses the same pinned PTAX rows for comparison,
   cost, sell, storage columns, API fields and render payload; totals add up
   exactly per currency.
2. A USD carrier charge with spread applies the internal uplift exactly once;
   no spread or provenance appears in customer output.
3. Missing required PTAX produces the same MISSING_FX park behavior as today
   and no partial v2 row.
4. `final_price_usd - total_cost_usd < 0` blocks approve and send; BRL values
   are irrelevant to that decision.
5. A manual edit stores USD natively, derives BRL compatibly, preserves pins,
   supersedes the old version and produces only a USD customer document.
6. A v1 quote still decodes, displays provenance and renders original currency
   without blob mutation; unknown envelope versions fail loudly.
7. Migration 0024 applies and rolls back cleanly, sqlc/models and generated
   contracts have zero drift, and the real-Postgres integration suite passes.
