# Validate synthetic FCL quotes in Railway development

This is a demo data and acceptance plan, not a new pricing contract. It uses
the [export matrix](../specs/2026-11-28-export-matrix-v1.3.md) and
[terminal snapshot v1](../specs/2026-11-30-extracted-rates-json-v1.md) as shipped.
All example amounts are invented. Do not use them for a real shipment.

## Preflight

- Confirm the Core API deployment in Railway `development` includes migrations
  0019 and 0020. Verify the demo reference data is enabled in both services, the
  Core API uses `MIRROR_PORTAL_ENABLED=true`, and the demo organization has a
  pricing rule with manual approval. Do not use these instructions in production.
- Confirm the demo inbound address routes to the intended organization and
  the test user can see that organization in the live inbox.
- **Public snapshots are shared across all organizations in a database.** Use
  an isolated demo database, or have the DEV operator explicitly confirm that
  synthetic Santos data is acceptable for every tenant there. Do not put
  tenant data in the snapshot. Never disable RLS or overwrite an old snapshot.

## Seed: export, Santos to Rotterdam

Use an active private tariff batch for the demo organization, with dates
covering the RFQ's ready date (or the pricing date if no ready date was given).
Run the seed through the Core API tenant transaction (`InTenantTx`). Start the
batch in `PENDING_REVIEW` and activate it after inserting the tariff rows.
Record the batch and tariff IDs. Reuse an existing equivalent active demo
batch instead of inserting duplicates. The raw amounts below are net.

All rows: agent `DEMO_FCL_AGENT`, modal `FCL`, origin `BRSSZ`, destination
`NLRTM`, equipment `40HC`, currency `BRL`.

| `charge_category` | `charge_code` | `charge_basis` | `net_amount` | Purpose |
|---|---|---|---:|---|
| `ORIGIN_CHARGE` | `THC` | `PER_CONTAINER` | `150.00` | Origin handling, block A |
| `ORIGIN_CHARGE` | `BL_FEE` | `PER_PROCESS` | `120.00` | Bill of lading, block A |
| `OCEAN_FREIGHT` | `OCEAN_FREIGHT` | `PER_CONTAINER` | `5000.00` | Synthetic private FAK, block B |

The FOB export is the baseline: for two containers, expect BRL 300 THC
(`PER_CONTAINER:2`) plus BRL 120 BL, BRL 420 total with no ocean freight or
markup on block A. For an optional CFR export, change the Incoterm, subject,
and requested scope to include ocean freight: expect the same origin lines
plus BRL 10,000 **net** ocean freight, with the tenant's freight markup/minimum
applied to its sell amount. If the rule uses a nonzero USD minimum with this
BRL tariff, verify the USD rate needed for that calculation. Export
does not call the carrier in S3a: expect `NOT_APPLICABLE` in both cases and
private tariff pins in pricing. No public snapshot is needed for either.

## Seed: import, Rotterdam to Santos

Verify a fixed fee scoped to `CUSTOMS_DISPATCH` or an applicable private
tariff with `charge_category=CUSTOMS`, and the FX needed for the declared
values and MIRROR offer. Use the existing demo rule rather than changing
margins to make the example pass. A cargo value in BRL reduces FX
dependencies but does not remove those on the USD-denominated MIRROR freight.

Use a dedicated demo connector such as `demo-santos-terminal-v1` with
status `HEALTHY` (register it once as `qp_migrator` if it doesn't exist).
Connect separately as `qp_admin` and use the platform function
`app.platform_insert_public_snapshot`, append the following as
`p_extracted_rates_json` with parser version `demo-fcl-v1`, source URL
`https://example.invalid/demo-santos-terminal`, and the actual seed timestamp
as `p_scraped_at`. There are no scraped bytes: leave hash and storage key unset.
Record the returned ID. The 30-day freshness window uses this timestamp;
refresh by appending a new snapshot only when needed.

```json
{
  "schema_version": "1",
  "kind": "terminal_storage_bands",
  "rates": [
    {
      "location": "BRSSZ",
      "cif_min": "0.00",
      "cif_max": "1000000.00",
      "period_days": 5,
      "amount": "1400.0000",
      "currency": "BRL"
    }
  ]
}
```

This broad synthetic band is intentional. Check that the actual CIF base
(cargo, freight, and declared insurance, if present) is below its exclusive
upper bound. If other healthy Santos connectors have eligible bands, the
engine may select one of those instead. Verify the **selected snapshot ID**,
not just the existence of a snapshot or a price.

## Exercise the live pipeline

Use new subjects and a ready date inside the active tariff validity window.
Address both messages to the configured demo inbound address. Example bodies:

```text
Subject: [SYNTHETIC DEV] FCL import quote - Rotterdam to Santos
Please quote a synthetic import, not a real shipment.
Modal: FCL. Route: Rotterdam (NLRTM) to Santos (BRSSZ).
Equipment: 2 x 40HC. Incoterm: FOB Rotterdam.
Cargo: non-hazardous automotive parts, NCM 8708.99.90, 18,000 kg gross.
Total cargo value: BRL 150000.00. Ready date: <YYYY-MM-DD>.
Please quote the ocean freight and applicable terminal and customs fees.
```

```text
Subject: [SYNTHETIC DEV] FCL export quote - Santos to Rotterdam
Please quote a synthetic export, not a real shipment.
Modal: FCL. Route: Santos (BRSSZ) to Rotterdam (NLRTM).
Equipment: 2 x 40HC. Incoterm: FOB Santos.
Cargo: non-hazardous automotive parts, NCM 8708.99.90, 18,000 kg gross.
Total cargo value: BRL 150000.00. Ready date: <YYYY-MM-DD>.
Please quote the origin handling and documentation payable by the exporter.
```

1. Confirm webhook acceptance, the audited extraction (route, equipment,
   quantity and Incoterm), and the S3a checkpoint: import `MIRROR` /
   `OFFER_FOUND`; export `NOT_APPLICABLE`. The Core API derives direction
   from the Brazilian endpoint, not from an extraction field.
2. Check for `READY` on the RFQ and a `DRAFT` quote with lines. Verify
   `rfq.priced`, the import terminal line's `public_snapshot_id` and BRL
   1,400 amount, and the export line pins and amounts above. If parked,
   inspect the engine reasons rather than re-sending repeatedly.
3. Open both quotes in the live inbox with the demo login. Check PDF
   rendering separately if required: the Go worker calls
   `POST /v1/render/quote`, which the Python server on `develop` does not
   currently mount. `READY` / `DRAFT` proves pricing, not a rendered PDF.
4. Do not approve or send a quote. Reprocess an existing demo RFQ only
   after inputs are verified; keep the previous quote/version and pins.
