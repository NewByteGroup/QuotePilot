# Spec: extracted_rates_json band contract + snapshot wiring (issue #100)

Date: 2026-11-30. Source: GitHub issue #100, contract approved in the issue
comment of the same date; owner decisions 1-5 ratified there.

## Problem

`app.public_snapshots.extracted_rates_json` was created unconstrained and
unspecified (migration 0002): no decoder existed, so the S3b price worker
hardcoded `Input.Snapshots = nil` and every import RFQ whose Incoterm opens
the terminal group (FOB/CFR/CIF/EXW/FCA/FAS/CPT/CIP, or DAP/DPU with
`TerminalRequested`) parked `MISSING_TERMINAL_BAND` deterministically,
regardless of what data sat in the table. The consumer side was already
built and tested — `pricing.FeeBand`, `pickBand`/`bandMatches`,
`quote_line_items.public_snapshot_id`, `inputs_hash` band coverage — so
this spec fixes the wire shape and wires the worker, not the engine.

## The v1 envelope

```json
{
  "schema_version": "1",
  "kind": "terminal_storage_bands",
  "rates": [
    {
      "location": "BRSSZ",
      "cif_min": "100000.00",
      "cif_max": "200000.00",
      "weight_min_kg": null,
      "volume_min_m3": null,
      "period_days": 5,
      "amount": "1400.0000",
      "currency": "BRL"
    }
  ]
}
```

| Field | Shape | Rule |
|---|---|---|
| `schema_version` | string, `"1"` | REQUIRED envelope discriminator. The decoder rejects any other value — deterministic failure, never silent-guess. |
| `kind` | string | REQUIRED. v1 knows exactly one kind: `terminal_storage_bands`. |
| `rates` | array of rate rows | REQUIRED (may be empty). |
| `location` | Locode (`[A-Z]{2}[A-Z0-9]{3}`) | The terminal/location the row prices; matched against `Input.DestLOCODE`. Decoded upper+trim-normalized like every LOCODE in the worker. |
| `cif_min`, `cif_max` | DecimalString | Half-open CIF range `[cif_min, cif_max)` — matches `bandMatches` exactly. `cif_min > cif_max` rejects. |
| `weight_min_kg`, `volume_min_m3` | DecimalString or null | Optional minimums; `null`/absent = unbounded. Negative rejects. |
| `period_days` | JSON integer | Storage period the amount prices (Q9: first period only priced in the MVP). Must be > 0. |
| `amount` | DecimalString | Non-negative money; decimal string, never a JSON number (repo convention, RFC-004). |
| `currency` | Iso4217Currency (`[A-Z]{3}`) | Normalized uppercase like the extraction fields. |

`snapshot_id` is **not** part of the JSON — pinning is by row id
(`public_snapshots.id`, rule 9); the decoder attaches it to each `FeeBand`.

### `kind` discriminator and per-kind extension fields

`kind` exists from v1 even though only `terminal_storage_bands` is defined:
RFC-003 §3 expects mixed fee kinds per terminal (THC vs storage), and the
export matrix will need other kinds. A decoder handles the kinds it knows;
an unknown `kind` or `schema_version` is a rejection, not a skip. Rate rows
may carry extra keys for future per-kind extensions — the v1 decoder
ignores unknown keys (same posture as the FieldValue envelope: consumers
read the contracted members), so adding a field never forces a flag day.
Removing or retyping a contracted field is a `schema_version` bump.

## Owner decisions (issue #100 comment, 2026-11-30)

1. **Loader selection.** Newest snapshot per `(connector, location)` among
   HEALTHY connectors, freshness window 30 days measured on
   `coalesce(scraped_at, created_at)` (RFC-003 §5 terminal-table max age).
   "Newest" orders by that same timestamp, snapshot `id` as the final
   tiebreak. Location candidacy is declared coverage: the payload's
   `rates` array must contain a row whose normalized location equals the
   RFQ's `DestLOCODE`. A payload without a `rates` array declares no
   coverage and is simply never a candidate.
2. **Strict whole-snapshot decode.** Any invalid row makes the whole
   snapshot unusable for pricing — never a partial-silent feed. A
   selected-but-undecodable snapshot contributes no bands, so the engine
   emits its deterministic `MISSING_TERMINAL_BAND`; the worker records an
   `rfq.snapshot_rejected` audit row (snapshot id, connector id, decode
   error). The write path (`platform_insert_public_snapshot`) stays
   schema-agnostic — validation lives at read time.
3. **`FeeBand.validate()` tightened.** Rejects `PeriodDays <= 0` and
   negative `WeightMinKg`/`VolumeMinM3` bounds — the domains the contract
   requires and the engine enforces as untrusted input.
4. **Migration 0020.** `CHECK (jsonb_typeof(extracted_rates_json) =
   'object' AND extracted_rates_json ? 'schema_version')` on
   `app.public_snapshots` — the column must be a versioned object; row
   shape stays the decoder's job (decision 2). Added **NOT VALID**: dev
   databases carry immutable `'{}'` placeholder rows that cannot be
   reconciled (the immutability trigger blocks UPDATE/DELETE), so the
   constraint enforces the envelope on all future writes only; legacy
   placeholders are never loader candidates (no `rates` array declares a
   location).
5. **`terminal_requested` extraction field.** New optional FieldValue key
   in `extraction_result.schema.json`; `value` is `"true"`/`"false"`,
   absent means false. `buildShipment` parses it into
   `Input.TerminalRequested` (a present-but-unparsable value parks
   `PRICING_INCOMPLETE`, the file's malformed-optional rule) so DAP/DPU
   imports can open the terminal group.

## Worker wiring (S3b)

- `loadSnapshotCandidates` (rfqprice_snapshot.go): `DISTINCT ON
  (connector_id)` newest per decision 1, joined `app.connectors` on
  `status = 'HEALTHY'`, runs inside the tenant tx as `qp_app` — Layer C is
  SELECT-only, unchanged.
- `decodeSnapshotBands` (rfqprice_snapshot.go): the strict decoder — one
  row failing its checks rejects the whole payload.
- `price()` populates `Input.Snapshots` with every decoded band from the
  selected snapshots (the engine's `bandMatches` does the final location/
  CIF/weight/volume match — the loader's filters are the dumb pre-filter,
  same posture as `loadTariffCandidates`).
- Audit provenance: `rfq.snapshot_rejected` per refused candidate;
  `rfq.priced` records `snapshot_ids` (sorted, deduped) alongside
  `inputs_hash` — the band pin on each `TERMINAL_STORAGE_THC` line stays
  `public_snapshot_id` (rule 9).

## Verification

- Unit: decoder happy path; every rejection mode (malformed JSON,
  unknown `schema_version`/`kind`, invalid currency, negative amount,
  `cif_min > cif_max`, non-positive `period_days`, negative bounds);
  `terminal_requested` true/false/absent/garbage.
- Engine: CIF boundary inclusive-min/exclusive-max, weight and volume
  minimum filtering, `pickBand` determinism (smallest `PeriodDays`,
  snapshot-id tiebreak), tightened `FeeBand.validate`.
- Integration (real Postgres): seeded snapshot → FOB import completes
  with a `FIRECRAWL_PUBLIC` line pinning `public_snapshot_id`; location
  scoping incl. normalization; health + freshness filters; malformed
  candidate → `rfq.snapshot_rejected` + `MISSING_TERMINAL_BAND` park.
  `qp_app` Layer C grants unchanged (SELECT only).
- `go test -short ./internal/...` and `go build ./...` green; gofmt clean.
