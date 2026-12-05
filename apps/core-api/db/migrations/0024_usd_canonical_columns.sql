-- 0024: USD-canonical quote columns (spec
-- 2026-12-01-usd-canonical-quotes, decisions D1/D3/D5). The pricing
-- engine becomes USD-internal, but the migration itself is deliberately
-- only additive: five NULLable numeric(14, 2) columns beside the
-- existing BRL money columns, no rewrite, no backfill and no change to
-- row ownership or RLS.
--
-- NULL is a load-bearing transition state. Rows written before the
-- engine cutover are historical envelope-v1 versions: their authoritative
-- customer amount is still the pinned original/BRL materialization and
-- rule 9 forbids rewriting them. They therefore keep NULL USD columns
-- forever. New v2 writes populate USD and legacy BRL columns in one
-- transaction so pre-cutover readers continue to work while the web,
-- render and approval lanes migrate. A later cleanup epic may tighten or
-- drop legacy columns only after no reader needs that split.
--
-- The line and quote totals are independently invariant in each currency
-- (the USD sums and the BRL sums each reconcile to their own header).
-- cost/sell columns are cent money, hence numeric(14, 2) like their BRL
-- siblings; original_amount remains numeric(14, 4) because it is source
-- provenance, not rounded customer money.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE app.quotes ADD COLUMN cargo_cif_usd numeric(14, 2);
ALTER TABLE app.quotes ADD COLUMN total_cost_usd numeric(14, 2);
ALTER TABLE app.quotes ADD COLUMN final_price_usd numeric(14, 2);

COMMENT ON COLUMN app.quotes.cargo_cif_usd IS
    'Canonical USD declared CIF basis for v2 quote versions, rounded once to cents after summing converted goods, freight and insurance. NULL when the CIF base is not computable and on immutable pre-cutover v1 rows; never backfilled. cargo_cif_brl remains the transitional derived BRL materialization.';
COMMENT ON COLUMN app.quotes.total_cost_usd IS
    'Canonical USD total cost for v2 quote versions: sum of rounded quote_line_items.cost_amount_usd values. NULL on immutable pre-cutover v1 rows; never backfilled. total_cost_brl remains the transitional derived BRL materialization.';
COMMENT ON COLUMN app.quotes.final_price_usd IS
    'Canonical USD customer proposal total for v2 quote versions: sum of rounded quote_line_items.sell_amount_usd values and the amount used by the negative-margin gate. NULL on immutable pre-cutover v1 rows; never backfilled. final_price_brl remains the transitional derived BRL materialization.';
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE app.quote_line_items ADD COLUMN cost_amount_usd numeric(14, 2);
ALTER TABLE app.quote_line_items ADD COLUMN sell_amount_usd numeric(14, 2);

COMMENT ON COLUMN app.quote_line_items.cost_amount_usd IS
    'Canonical USD cost for a v2 quote line, converted at pricing time through pinned PTAX BRL rates and rounded once to cents. NULL on immutable pre-cutover v1 rows; never backfilled. cost_amount_brl remains the transitional derived BRL materialization.';
COMMENT ON COLUMN app.quote_line_items.sell_amount_usd IS
    'Canonical USD customer sell for a v2 quote line, including manual-edit amounts after the edit-path inversion. NULL on immutable pre-cutover v1 rows; never backfilled. sell_amount_brl remains the transitional derived BRL materialization.';
-- +goose StatementEnd

-- =========================================================================
-- +goose Down
-- =========================================================================
-- Reverse dependency-free drops only. No UPDATEs are needed because the
-- columns are additive and NULLable; dropping them cannot resurrect a
-- mixed row state.
-- +goose StatementBegin
ALTER TABLE app.quote_line_items DROP COLUMN sell_amount_usd;
ALTER TABLE app.quote_line_items DROP COLUMN cost_amount_usd;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE app.quotes DROP COLUMN final_price_usd;
ALTER TABLE app.quotes DROP COLUMN total_cost_usd;
ALTER TABLE app.quotes DROP COLUMN cargo_cif_usd;
-- +goose StatementEnd
