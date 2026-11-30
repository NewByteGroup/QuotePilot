# Implementation plan: USD quote view (#107)

Design: proposed in PR #109 and authorized by the product owner for
implementation. This change is display-only; commercial prices, FX
already applied by pricing, and outbound documents stay unchanged.

## 1. Core projection and contract

- Implement and test a pure decimal projection from payable original
  line amounts. Use PTAX closing sell rates no later than the previous
  business day before `priced_at`, and no more than 14 calendar days back.
  The display cutoff is independent of the engine's shipment date and FX.
- Load the required display rates from the existing FX table within the
  worker's tenant transaction. Record the optional versioned projection
  in the existing pricing result JSON. No migration or new external call.
  Currencies outside the existing PTAX warm-up set can be displayed when a
  matching row is already available; otherwise the USD view is unavailable.
- Map the persisted USD amounts to additive web fields. Do not change
  the semantics of the original fields. A historical quote with all
  payable lines in USD can be reused without FX; a historical mixed quote
  needs a new version to get a pinned display amount.
- Regenerate OpenAPI clients. Verify rounding, mixed currency and missing
  rate cases, persisted quote values, real Postgres web reads and RLS.

## 2. Workspace presentation

- Use the same Core USD equivalent on inbox, audit and internal approval
  preview. Do not convert in the browser. Show an unavailable state
  instead of the old single-currency subtotal when USD is unavailable.
- Keep original prices and source data in the audit; do not expose the
  display equivalent as a settlement or billing amount.
- Verify a USD-plus-BRL fixture across the three surfaces, and a priced
  historical fixture with no projection. Run web tests, lint and build.

Publish the Core PR against `develop`; the web change depends on its
generated client types. Do not merge, deploy or reprocess RFQs as part of
implementation.
