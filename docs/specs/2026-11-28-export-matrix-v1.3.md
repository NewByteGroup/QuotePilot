# Spec: export pricing matrix + charge basis v1.3

Date: 2026-11-28. Source: RFC-001 §4 export answers (pilot operator, recorded in
PR #79) + Marcelo's request 2026-11-26: "implementar a matriz de exportação no
Go e ligar os dados de terminal à importação".

## Problem

`Direction == EXPORT` exits `requiredGroups` early with `EXPORT_MATRIX_OPEN`.
The import path prices the four groups the requesting customer owes
(origin/freight/terminal/customs). Export asks the mirror question: which
cost blocks the Brazilian exporter must show on its proposal.

Separately, `private_tariffs` rows price only at a flat `net_amount` —
no unit basis — and AIR freight has no weight-break semantics.

## Export matrix (decided by the pilot operator)

Four blocks: **A** origin (factory pickup + DU-E export dispatch +
origin THC/BL/ISPS), **B** international freight, **C** international
insurance, **D** destination (destination fees + import customs +
final delivery; DDP adds destination duties).

| Incoterm | Blocks in the proposal |
|---|---|
| EXW | none — exporter sells goods only |
| FOB, FAS, FCA | A |
| CFR, CPT | A + B |
| CIF, CIP | A + B + C |
| DAP, DPU | A + B + C + D |
| DDP | A + B + C + D (D includes import duties) |

## Engine changes (internal/pricing, pure — rule 5)

1. `exportMatrix map[Incoterm]exportGroups` beside `importMatrix`;
   `groups` gains `insurance` and `destination` bools (import rows leave
   both false). `requiredGroups` routes by Direction.
2. EXW export = COMPLETE, zero lines, assumption
   `EXPORTER_PAYABLE_NONE` (mirrors DDP import).
3. New `Category` values (also added to `app.quote_line_category`):
   - `INSURANCE` — block C. Priced from `Input.DeclaredInsurance` as a
     pass-through line flagged `DECLARED_BASIS`; nil declared when the
     matrix opens C → reason `MISSING_DECLARED_INSURANCE`.
   - `DESTINATION_CHARGES` — block D. Pool = `DESTINATION_CHARGE`
     tariff rows (+ fixed fees scoped to the category); empty required
     pool → `MISSING_TARIFF_GROUP:DESTINATION_CHARGES`. DDP duties are
     destination-charge rows (assumption `EXPORT_DUTIES_AS_DESTINATION`).
4. Export origin (block A) = `ORIGIN_CHARGES` category fed by
   `ORIGIN_CHARGE` + `CUSTOMS` + `TERMINAL` charge rows **including
   pre-carriage codes** — factory pickup is part of block A for export
   (assumption `EXPORT_PRE_CARRIAGE_IN_SCOPE`); import keeps skipping
   them (MVP unchanged).
5. Freight (block B) and surcharges reuse the exact import machinery:
   same tariff/offer pools, same markup aggregate, surcharge pool opens
   with the freight block. CIF base / terminal bands / customs FX stay
   import-only — export never touches them.
6. `payloadGroup`: `INSURANCE` and `DESTINATION_CHARGES` map to
   `LOCAL_FEES` (everything non-freight; can split later).
7. `AssumptionImportMatrixOnly` is dropped from export outputs; export
   emits its own assumption set.

## Schema v1.3 (migration 0019)

- `app.quote_line_category` ALTER TYPE ADD VALUE `INSURANCE`,
  `DESTINATION_CHARGES`.
- `private_tariffs` gains:
  - `charge_basis app.charge_basis NOT NULL DEFAULT 'PER_PROCESS'`
    (enum: `PER_PROCESS | PER_CONTAINER | PER_WM | PER_KG`),
  - `weight_break varchar NULL` — AIR rows only
    (`MIN`, `-45`, `+45`, `+100`, `+300`, `+500`, `+1000`),
  - `all_in boolean NOT NULL DEFAULT false` — AIR rate bundles FSC/SSC.
- `TariffCandidate` gains `ChargeBasis`, `WeightBreak`, `AllIn`;
  sqlc/jobs mapping updated; `hashInput` adds the three fields.

## Charge basis (both directions — this is the "terminal data" ask)

`toTariffCand` resolves net by basis instead of flat `net_amount`:
- `PER_PROCESS` → `net_amount`
- `PER_CONTAINER` → `net_amount × ContainerCount`
- `PER_WM` → `net_amount × max(GrossKg/1000, VolumeM3)`
- `PER_KG` → `net_amount × GrossKg`
- `MinAmount` when set floors the computed total.
`AIR_FREIGHT` rows keep freight.go's chargeable-kg semantics (excluded
from basis math). Default `PER_PROCESS` = today's flat behaviour, so
existing import fixtures are unchanged.

## AIR export weight breaks + break-even

- Row selection: the break whose bracket covers `chargeable_kg`
  (`MIN` = flat minimum, `-45` <45, `+45` 45–100, `+100` 100–300,
  `+300` 300–500, `+500` 500–1000, `+1000` ≥1000).
- Break-even rule (operator's "pulo do gato"): also price the next
  higher break's minimum charge (`rate × breakMinKg`); the billed
  amount is the cheaper of the two — 92 kg may bill as 100 kg.
- `all_in` winner → assumption `AIR_ALL_IN_RATE` (FSC/SSC bundled);
  surcharge rows still pass through if they exist.

## Out of scope

LCL export (modal stays out of MVP), spot/manual override UI, separate
payload group for insurance, destination duty estimation under DDP
beyond `DESTINATION_CHARGE` rows.

## Verification

- Unit: matrix table per direction, EXW zero-line complete, insurance
  declared/missing paths, destination pool, pre-carriage scoping, basis
  math per enum, AIR break selection + break-even cases.
- `go test -short ./internal/pricing` green; isolation suite untouched.
- Migration: apply/revert on dev DB as `qp_migrator`; head pin → 19.
