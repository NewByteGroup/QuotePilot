# Deltas: /v1/organization/identity — decisions for Pedro + Marcelo

Implementation: `apps/core-api/internal/webapi/identity.go` on
`feat/web-identity`. This file records every field where contract shape
and storage did not line up one-to-one, what was chosen, and what still
needs a decision. Two out-of-scope blockers gate the write path; see
§4–§5.

## 1. Field mapping (contract → storage)

| Contract field | Storage | Notes |
|---|---|---|
| `legalName` | `branding_json->>'legal_name'`, fallback `organizations.name` | Mock shows a distinct legal name (`Atlântico Cargo Ltda` vs name `Atlântico Cargo`), so it does NOT write `organizations.name` — renaming the registry row would change the session switcher and the render `org.name` block. |
| `taxId` | `organizations.cnpj` (varchar(14), digits only, UNIQUE) | Read: digits → `XX.XXX.XXX/XXXX-XX`; NULL or non-14-digit drift → `""` (the response schema's format leaves no honest way to serve drift). Write: pattern-validated, stripped to digits. UNIQUE collision → contract 400. |
| `address` | `branding_json->>'address'` | No column exists; mock value is a single formatted line (`Av. Paulista, 1000 · São Paulo/SP · Brasil`). Serve `""` when unset. |
| `primaryColor` | `branding_json->>'primary_color'` | **Proven render key**: `internal/aiengine/http_test.go` pins `{"primary_color":"#0047FF"}` riding `branding` into `POST /v1/render/quote`. Absent/malformed → palette default (pattern-constrained response). |
| `primaryColorOptions` | server constant `["#0f172a","#2563eb","#0d9488","#171717"]` | Mirrors the web mock's `PRIMARY_COLOR_OPTIONS` verbatim so live and demo agree. PATCH rejects values outside the set. |
| `signature.title/.details` | `branding_json->'signature'` object `{title, details}` | Nested object mirrors the contract shape. New key — see §3. |
| `letterheadLogoUrl` | `branding_json->>'letterhead_logo_url'` holding a `data:` URL | See §2. New key — see §3. |

## 2. Logo storage: data URL inside branding_json (why, not what)

The upload stores `data:<mime>;base64,<bytes>` directly in
`branding_json.letterhead_logo_url` instead of an R2 object key:

- **Rule 1 / storage.go**: ai-engine receives content, never keys — it
  holds no storage credentials, so an R2 key inside branding would be
  unresolvable on the render side. `loadRenderOrg` forwards
  `branding_json` verbatim into `RenderRequest.Branding`; a data URL is
  the only shape that makes the logo bytes reach the PDF letterhead
  with zero new plumbing.
- **Endpoints has no storage seam**: `webapi.NewEndpoints(runner, store,
  cfg, now)` is not wired an `platform.ObjectStorage` — `newStorage()`
  binds it only for the job workers. Reaching it would require touching
  `webapi.go` + `cmd/server/main.go` (outside this lane's write scope).
- **The mock already serves data URLs**: `fileToDataUrl` produces the
  identical shape, so the frontend needs no adaptation.
- Cost: a ≤2 MB logo is ~2.7 MB of base64 that rides every render
  request to the engine. Acceptable for the pilot; the scale path is an
  R2 object under `tenants/{org}/identity/letterhead-logo` with
  core-side resolution at render or a same-origin proxy route — both
  need Endpoints storage wiring. Decision for Pedro.

## 3. Render-side keys needing engine alignment

`branding` arrives at ai-engine verbatim; only `primary_color` is a
proven key. The keys `legal_name`, `address`, `signature`,
`letterhead_logo_url` are new contract-derived keys — Marcelo should
confirm the engine's template reads this exact shape (especially the
nested `signature` object and a `data:` URL as image source). If the
engine expects different key names, the mapping is a one-place change
in `identity.go`'s constants — no contract change.

## 4. Blocker — write path needs a migration (schema change, needs Pedro)

`qp_app` holds no grant on `app.organizations` (migration 0002's
`REVOKE ALL`; reads work only through `get_current_organization()`).
There is no write function today, so PATCH/PUT/DELETE cannot persist.
The handlers call two proposed SECURITY DEFINER accessors (GUC-scoped
exactly like `get_current_organization`; NULL args = keep stored value):

```sql
app.update_organization_identity(
    p_legal_name text,          -- branding.legal_name
    p_cnpj text,                -- organizations.cnpj, 14 digits
    p_address text,             -- branding.address
    p_primary_color text,       -- branding.primary_color
    p_signature_title text,     -- branding.signature.title
    p_signature_details text    -- branding.signature.details
) RETURNS void

app.set_organization_letterhead_logo(p_data_url text) RETURNS void
-- NULL clears branding.letterhead_logo_url (DELETE path)
```

Shipped as migration `0022_org_identity_writers.sql` (this branch):
both functions match the accessor convention — SECURITY DEFINER, GUC
scope, `search_path = pg_catalog, pg_temp` (the post-0012 lint), REVOKE
PUBLIC + GRANT qp_app. `schema_lint_test.go`'s tenantFunctions list and
`infra/postgres/checks/platform-functions.sql` gained the signatures in
the same change. The previously-gated integration tests
(`TestUpdateOrganizationIdentityIntegration`,
`TestSetLetterheadLogoIntegration`) pass against real Postgres. Naming/
shape stays reviewable — alternatives: one jsonb patch function, or
audit-log emission inside the function.

## 5. Blocker — routes not mounted (cmd/server, out of scope)

`buildMux` mounts no `/v1/organization/identity*` pattern — requests
hit the catch-all `not_found`. Needed (conventions copied from the
existing mounts):

```go
mux.Handle("GET /v1/organization/identity", platform.Correlation(
    platform.Authenticate(cfg)(platform.ResolveTenantDefault(store)(authSrv))))
mux.Handle("PATCH /v1/organization/identity", platform.Correlation(
    platform.CheckOrigin(cfg)(
        platform.Authenticate(cfg)(platform.ResolveTenant(store)(authSrv)))))
mux.Handle("PUT /v1/organization/identity/letterhead-logo", /* same chain as PATCH */)
mux.Handle("DELETE /v1/organization/identity/letterhead-logo", /* same chain as PATCH */)
```

GET gets `ResolveTenantDefault` (safe-method first-membership fallback,
like the inbox); writes get `CheckOrigin` + `ResolveTenant` like every
state-changing mount. Open question: should writes add `RequireRole`
(admin set)? The contract and mock let any member edit — flagged, not
implemented.

## 6. Smaller deltas

- `legalName` fallback is `organizations.name` — an org that never sets
  `legal_name` serves its registry name. If legal-vs-trade distinction
  must be enforced, `legal_name` deserves a real column.
- `signature.details` may be `""` (contract: required key, no
  minLength) — PATCH accepts it, matching the mock.
- Identity edits write no `tenant_audit_logs` row — the patch touches
  org config, not a quoted entity. If identity changes must be audited
  (they land on legal documents), decide whether the write function or
  the handler emits the audit row.
- `primaryColorOptions` is duplicated between server constant and web
  mock. If the palette becomes org-configurable, it moves into
  `branding_json`; until then the constant keeps both sides honest.
