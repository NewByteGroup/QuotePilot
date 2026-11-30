# Web settings API decisions — GET /v1/rates/net-rate-tables

Deltas between the contract/web-mock shape and what `internal/webapi/rates.go`
serves over `app.private_tariff_batches` + `app.private_tariffs`. Each section is
one contract field (or the item granularity itself): what the mock shows, what
the handler serves instead, why, and what Pedro + Marcelo must confirm. Fields
not listed map 1:1 (`id` → `batches.id`, `uploadedAt` → `batches.created_at`).

## Item granularity — one row per batch, not per (carrier, lane)

- **Mock:** one table row per carrier+lane+file (`Maersk · Ásia → Santos · maersk-w44.pdf`),
  which implies a table is a single-carrier, single-lane document.
- **Served:** one item per `private_tariff_batches` row — the upload/file is the
  unit the domain owns (`source_filename`, `created_at`, `status`,
  `activated_at`). A batch's rows can span several carriers and lanes, so the
  per-item fields aggregate (below).
- **Why:** `id`/`fileName`/`uploadedAt` only exist at batch grain. Fabricating
  per-lane ids (e.g. hashing batch+carrier+lane) would invent entity ids that
  no table owns — the batch id is also the handle a future "batch detail /
  diff" route needs.
- **Confirm:** that "one uploaded file = one table row" is the intended product
  view; a multi-carrier batch collapses into one row showing its dominant
  carrier/lane (see below).

## `carrier`

- **Mock:** the single carrier whose sheet the file is (`"Maersk"`).
- **Served:** `mode() WITHIN GROUP (ORDER BY carrier_or_agent)` over the batch's
  live (non-tombstone) rows — the dominant carrier; `""` while a pending batch
  has no parsed rows yet.
- **Why:** the schema allows multi-carrier batches; the dominant carrier is the
  most honest single label. `""` over a fabrication for the rowless case (the
  contract requires a string but no minLength).
- **Confirm:** whether multi-carrier uploads happen in the pilot; if so, whether
  the UI should show e.g. `"Maersk +2"` instead of collapsing.

## `lane`

- **Mock:** friendly trade-lane names (`"Ásia → Santos"`).
- **Served:** the dominant `origin_locode → dest_locode` pair rendered
  `"CNSHA → BRSSZ"`; multi-lane batches get `" +N"` for the N extra distinct
  pairs; `""` for a rowless batch.
- **Why:** the domain stores UN/LOCODEs per row — there is no locode→region
  name table to derive "Ásia → Santos" from.
- **Confirm:** whether a lane-name lookup (region dictionary, or a free-text
  lane label captured at upload/review) should be added — until then the locode
  pair is the wire value.

## `weekLabel`

- **Mock:** `"w44"` — ISO week of `validFrom`.
- **Served:** `"w" + ISOWeek(validFrom)` — same derivation, now over the
  aggregated `validFrom`.
- **Why:** no column stores it; it is a presentation derivation of the date.
- **Confirm:** none needed — deterministic given `validFrom` (below).

## `validFrom` / `validTo`

- **Mock:** the table's single coverage window.
- **Served:** `min(t.valid_from)` / `max(t.valid_until)` over the batch's live
  rows (tombstones excluded — a removed price is not coverage). A rowless batch
  falls back to its upload date, the only date the batch itself owns.
- **Why:** validity lives per tariff row, not on the batch; the min/max window
  is the coverage the file actually carries.
- **Confirm:** the tombstone exclusion (a pure-removal batch reports the upload
  date instead of a live window) and the upload-date fallback.

## `status` (+ `expiring` threshold)

- **Mock:** four fixture statuses (`active` ×2, `expiring`, `expired`,
  `processing` 64%).
- **Served:** `PENDING_REVIEW` → `processing`; `ACTIVE` + max `valid_until` <
  today → `expired`; `ACTIVE` + within `expiringSoonDays` (3d) → `expiring`;
  else `active`. Any future enum value defaults to `processing` (never claims
  to be in force).
- **Why:** `app.batch_status` has only `PENDING_REVIEW`/`ACTIVE`; the
  expired/expiring split needs a window the schema does not define. 3 days was
  chosen because it is consistent with the mock data (its `active` items end
  +5d/+6d, `expiring` ends +2d, so the implied threshold is 3–5d).
- **Confirm:** the 3-day expiring threshold, and whether a future-dated ACTIVE
  table (valid_from > today) should read `active` or a new `scheduled` status —
  the contract enum has no such value.

## `processingPercent`

- **Mock:** `64` on the processing item, `null` elsewhere.
- **Served:** always `null`.
- **Why:** no progress signal exists in the domain — `PENDING_REVIEW` is a
  human-review wait, not a mechanical percent. The UI renders `Processando 0%`
  for null, which is honest ("awaiting review") rather than fabricated
  progress.
- **Confirm:** whether a real progress signal (rows parsed vs expected, or a
  batch `progress` column) is wanted, or the label should change to reflect
  "awaiting review" instead of a percent.

## `fileName`

- **Mock:** `"maersk-w44.pdf"`-style upload names.
- **Served:** `source_filename`; when NULL (an inbound-mail batch may carry no
  filename) a deterministic `"<source_type>-<upload date>"` label, e.g.
  `resend_inbound-2026-11-23`.
- **Why:** the contract requires the string; the column is nullable.
- **Confirm:** the fallback label shape — alternatives are the raw Resend
  message id (when present in `source_filename` anyway) or a localized
  "email de <date>" string owned by the UI instead of the API.

## `staleQuoteCount`

- **Mock:** `3`, a flat fixture.
- **Served:** `count(DISTINCT quote_id)` over `quote_line_items` joined to
  `private_tariffs` where the pinned row's `valid_until` < today — i.e. quotes
  priced on a tariff snapshot whose window has since expired.
- **Why:** the pin is the recorded `private_tariff_id` (replay never re-runs
  selection, RFC-002), so staleness is defined on the row's own window, not
  the batch's current status.
- **Confirm:** whether stale should also exclude tombstone pins or draft
  quotes (currently every quote version counts, DRAFT included).

## Params

- `ListNetRateTablesParams` carries only `X-Organization-Id` — no pagination,
  filter or sort exists in the contract, so the page returns every batch
  newest-first (`created_at DESC`). If volume ever matters, pagination is a
  contract change, not a handler concern.
