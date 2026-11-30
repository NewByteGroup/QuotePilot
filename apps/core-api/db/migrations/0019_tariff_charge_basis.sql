-- 0019: tariff charge basis + export quote-line categories (export matrix
-- spec v1.3, "Schema v1.3" and "Charge basis" sections).
--
--   * app.quote_line_category gains INSURANCE and DESTINATION_CHARGES — the
--     two export-matrix groups the v1.3 taxonomy adds to the quote
--     vocabulary. ALTER TYPE ... ADD VALUE runs inside the goose
--     transaction on purpose: Postgres has allowed that since 12 and only
--     forbids *using* a new value inside the same transaction — nothing
--     here touches the new labels.
--   * app.charge_basis is the new enum for how a private tariff row is
--     rated: PER_PROCESS (flat per shipment), PER_CONTAINER, PER_WM
--     (weight-or-measure, the LCL/AIR convention) and PER_KG.
--   * private_tariffs gains the three basis fields the engine needs to
--     multiply correctly: charge_basis (default PER_PROCESS — every row
--     written before this migration was flat-rated), weight_break (the
--     tariff weight bracket: MIN, -45, +45, +100, +300, +500, +1000 or
--     NULL when the row carries no break) and all_in (the rate already
--     includes surcharges).

-- +goose Up
-- +goose StatementBegin
ALTER TYPE app.quote_line_category ADD VALUE IF NOT EXISTS 'INSURANCE';
ALTER TYPE app.quote_line_category ADD VALUE IF NOT EXISTS 'DESTINATION_CHARGES';

CREATE TYPE app.charge_basis AS ENUM ('PER_PROCESS', 'PER_CONTAINER', 'PER_WM', 'PER_KG');

ALTER TABLE app.private_tariffs
    ADD COLUMN charge_basis app.charge_basis NOT NULL DEFAULT 'PER_PROCESS',
    ADD COLUMN weight_break varchar NULL,
    ADD COLUMN all_in boolean NOT NULL DEFAULT false;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- IRREVERSIBLE in part: Postgres cannot remove enum values, so
-- INSURANCE and DESTINATION_CHARGES stay in app.quote_line_category after
-- the Down. The columns and the new charge_basis type are dropped —
-- charge_basis can go because the column holding it goes first.
ALTER TABLE app.private_tariffs
    DROP COLUMN charge_basis,
    DROP COLUMN weight_break,
    DROP COLUMN all_in;
DROP TYPE app.charge_basis;
-- +goose StatementEnd
