# Spec: complete USD equivalent for the quote workspace

Status: **Proposed; requires pricing-owner approval.** Issue: #107.

## Problem and scope

The workspace can display a USD total that excludes BRL terminal and customs
fees. `internal/webapi.sellTotal` adds only groups in the freight currency
(or the first group's currency). The quote detail also displays cost and
margin in BRL and exposes only its first applied FX rate. The browser
cannot recover a complete USD total from these fields, especially for
BRL-only exports that do not apply any pricing FX.

Add a **USD equivalent** for amounts displayed in the inbox, quote audit,
and internal approval preview. Keep the original line amounts, per-currency
totals, quote approval checks, render/send payloads and billing unchanged.
RFC-001 requires original-currency commercial quote lines; changing the
currency of documents sent to customers is a separate decision.

## Proposed rate policy

- Use the latest available official **PTAX closing sell** rate for each
  required currency, as of the previous business day before `priced_at`
  (UTC, matching the Core's existing business-day helper). Use only rows
  available when pricing runs, within its existing 14-calendar-day window.
  Choosing the last available row accommodates holidays; a future
  `ready_date` must not select future rates.
- Store the actual currency, rate date and decimal rate from each selected
  row, alongside `source: PTAX`. This is separate from rates applied by the
  engine. Do not apply the organization spread, use `CUSTOMS` rates, or
  replace a missing PTAX rate with a carrier quote.
- USD lines use their original USD values and do not need a rate. For each
  other line: `USD = original_amount * (BRL per original currency) /
  (BRL per USD)`. For BRL the numerator's rate is `1`. Do not use
  `SellBRL` as the conversion basis: an import can include a commercial
  spread there, and an export can retain original values.
- Apply the same conversion independently to `OriginalAmount` (net cost)
  and `SellOriginal` (proposed sell). Round each converted value half up
  to two decimal places, then sum all payable lines, not alternatives. Display
  margin as USD sell total minus USD cost total. For an amount divided
  by an FX rate, round only once, at cent precision.
- Missing, nonpositive or out-of-window rate for a required currency:
  the **entire USD view** is unavailable, not just its affected lines.
  Original-currency pricing can still complete. A complete quote with no
  payable lines has a valid USD zero total without any rates.

## Pinning and reads

1. Compute the optional projection in a pure `internal/pricing` helper.
   The pricing worker can reuse its PTAX load. Select required currencies
   from the actual payable lines; if an extra currency lacks a loaded
   bulletin, mark the equivalent unavailable rather than making an
   external call inside the tenant transaction.
2. Add a `usd_display` member (`version: 1`) to the existing quote-version
   `pricing_result_json` envelope. For a complete projection record the
   rate pins, USD cost and sell per line in stored line order, and the
   summed cost, sell and margin. Null or absent means unavailable. Do
   not repurpose `fx_rates_applied_json` or change engine pricing inputs,
   `inputs_hash`, or the database schema.
3. Extend the web contract additively: `InboxQuote.usdTotal`,
   `PriceComposition.usdDisplay` (cost, sell, margin, and display FX pins),
   and `PriceItem.usdAmount`. Values are optional/nullable; money
   uses the existing decimal-string shape with `currency: USD`. List and
   detail read the same persisted summary; item mapping uses the
   corresponding line index. Publish no partial or mismatched projection.
4. In the workspace, label the total `Equivalente em USD` and use the
   same view for the price lines, cost, margin and internal preview.
   Keep original-currency prices and applied-rate provenance available
   in the audit. If the USD view is missing, show `Equivalente em USD
   indisponível` for a priced quote, and do not present the old
   single-currency subtotal as the complete total. Leave the existing
   processing state for RFQs without a quote version.
5. Do not recalculate historical mixed-currency quotes on GET or change
   their stored blobs. Historical USD-only quotes can still derive the
   display from immutable USD lines; others get the unavailable state.
   Use the normal reprice flow to generate a new version for selected
   eligible RFQs, never overwrite or resend the original quote.

## Acceptance

- Mixed FCL import: USD 1,000 cost / USD 1,150 sell freight plus BRL 850
  customs and BRL 1,400 terminal at BRL 5 per USD produces USD 1,450 cost,
  USD 1,600 sell and USD 150 margin. All three screens agree.
- BRL-only FOB export: BRL 420 becomes USD 84 at BRL 5 per USD even
  when the pricing FX list is empty; the original payable amount remains
  BRL 420. EUR 100 with PTAX EUR at BRL 6.25 and USD at BRL 5 becomes
  USD 125, independently of any higher carrier or customs rates.
- Verify deterministic cent rounding and the sum of visible payable
  amounts; alternatives never count. A missing required FX rate does
  not prevent the original quote from being priced and never produces
  a partial USD total. A future bulletin and one outside the lookback
  are not used. Weekend and holiday fallback picks the preceding
  available closing rate.
- Backfilling PTAX does not change a previously written quote version.
  A reprice can produce a distinct version using the new available
  input. Any old view without the required pins remains valid and
  readable at its original amounts.
- Verify line pins and amounts remain unchanged, generated contracts
  have no drift, and real-Postgres endpoint tests enforce the existing
  tenant isolation. No worker email or PDF behavior changes.

## Review and sequencing

Pedro to approve the USD display-only scope, the rate source/cutoff, and
the historical fallback before changes to the persisted or public contract.
After approval, write the implementation plan and split implementation
into pure projection and persistence, the web read contract, and the UI.
