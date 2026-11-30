-- 0021: quote rejection (issue #123, POST /quotes/{id}/reject) — the analyst's
-- terminal refusal of a draft version: status flips to REJECTED, the who/when/why
-- stamp lands on the row, and the version is read-only history from then on.
-- Rejection never deletes, never sends and never creates a new version — the
-- customer's path forward is a new DRAFT version (recalculation or edit).
--
--   * app.quote_status gains REJECTED. ALTER TYPE ... ADD VALUE runs inside
--     the goose transaction on the 0019 precedent: Postgres has allowed that
--     since 12 and only forbids *using* the new value inside the same
--     transaction — nothing below evaluates it.
--   * app.quotes gains the rejection stamp: rejected_at, rejected_by_user_id
--     and the required free-text rejection_reason. The trio CHECK enforces
--     all-or-nothing so a half-stamped row cannot exist; status-consistency
--     (REJECTED iff the stamp is set) stays the application's contract — the
--     reject endpoint writes all four fields in one UPDATE, and a CHECK that
--     named the enum literal could not run in this transaction anyway.
--
-- Rejected versions retire like SUPERSEDED ones for every consumer: the
-- approve endpoint refuses them (409) and the line-mutation trigger's
-- immutable set already covers every status that must never change again
-- through rule-9 versioning — REJECTED rows are simply never UPDATEd by the
-- application after the stamp (deliberate exclusion: the trigger function
-- predates the enum value and changing it is a separate migration's job).

-- +goose Up
-- +goose StatementBegin
ALTER TYPE app.quote_status ADD VALUE IF NOT EXISTS 'REJECTED';

ALTER TABLE app.quotes
    ADD COLUMN rejected_at timestamptz,
    ADD COLUMN rejected_by_user_id uuid REFERENCES app.users (id),
    ADD COLUMN rejection_reason text,
    ADD CONSTRAINT quotes_rejection_trio CHECK (
        (rejected_at IS NULL AND rejected_by_user_id IS NULL AND rejection_reason IS NULL)
        OR (rejected_at IS NOT NULL AND rejected_by_user_id IS NOT NULL AND rejection_reason IS NOT NULL)
    );
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- IRREVERSIBLE in part: Postgres cannot remove enum values, so REJECTED
-- stays in app.quote_status after the Down (same precedent as 0019). The
-- stamp columns and their CHECK go cleanly. Demote persisted REJECTED
-- versions to SUPERSEDED first: the pre-0021 approval handler refuses
-- SUPERSEDED, so a rolled-back deploy can never approve or send a
-- version someone already rejected (the stamp data is gone either way —
-- the demotion only preserves the terminal refusal).
UPDATE app.quotes SET status = 'SUPERSEDED' WHERE status = 'REJECTED';
ALTER TABLE app.quotes
    DROP CONSTRAINT quotes_rejection_trio,
    DROP COLUMN rejected_at,
    DROP COLUMN rejected_by_user_id,
    DROP COLUMN rejection_reason;
-- +goose StatementEnd
