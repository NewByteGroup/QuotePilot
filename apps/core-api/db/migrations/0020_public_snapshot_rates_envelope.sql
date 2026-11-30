-- 0020: extracted_rates_json must be a versioned envelope object (spec
-- 2026-11-30-extracted-rates-json-v1.md, issue #100 decision 4).
--
-- The column now has a reader: S3b decodes it into pricing.FeeBand under
-- the {"schema_version", "kind", "rates"} contract. The CHECK pins only
-- the envelope precondition — a JSON object carrying the schema_version
-- discriminator — because the write path stays schema-agnostic by
-- decision: row-level shape is the strict decoder's job at read time,
-- so a snapshot that breaks the contract is rejected deterministically
-- by the worker, never by a half-duplicated predicate here.
--
-- NOT VALID on purpose: dev databases already carry '{}' placeholder
-- rows, and public_snapshots is immutable — they cannot be reconciled
-- in place (public_snapshots_immutable blocks UPDATE/DELETE for every
-- role). A plain ADD CONSTRAINT would refuse the upgrade on them; NOT
-- VALID enforces the envelope on every row written from here on, which
-- is where the contract matters — legacy placeholders are never loader
-- candidates anyway (no rates array declares a location).

-- +goose Up
-- +goose StatementBegin
ALTER TABLE app.public_snapshots
    ADD CONSTRAINT public_snapshots_rates_envelope
    CHECK (jsonb_typeof(extracted_rates_json) = 'object'
           AND extracted_rates_json ? 'schema_version') NOT VALID;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE app.public_snapshots
    DROP CONSTRAINT public_snapshots_rates_envelope;
-- +goose StatementEnd
