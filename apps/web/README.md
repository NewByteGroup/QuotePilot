# web

React + TypeScript + Vite frontend for QuotePilot (Tailwind CSS 4 + shadcn/ui).

## What belongs here

- UI code under `src/`: components, pages, hooks, and their component tests.
- `src/api/`: the single typed HTTP client composed from `@quotepilot/contracts` (`openapi-fetch`).
- `src/mocks/`: the contract mock (MSW + `openapi-msw`), so the UI runs without `core-api`.

## What must never go here

- HTTP calls that bypass the generated client from `packages/contracts`.
- Hand-written types for API payloads (use `Schemas[...]` from `src/api/client.ts`).
- Any direct database access.

## Commands

Requires Node 22 (`.nvmrc`) and pnpm (`corepack enable`). Run `pnpm install` from the repo root.

- `pnpm dev`: dev server on http://localhost:5173, live mode (every route
  reaches the API; `VITE_CORE_API_MOCK=true` mocks the workflow instead).
- `pnpm build` / `pnpm preview`: production build and local preview.
- `pnpm lint`: eslint, prettier --check and tsc.
- `pnpm test` or `make test-web` (from the repo root): vitest.

## Environment

- `VITE_API_MOCK` (`'true' | 'false'`): controls the MSW contract mock. Defaults:
  on for `vite dev`, on for Cloudflare Pages builds of branches other than
  `main` (injected by `vite.config.ts` via `CF_PAGES_BRANCH`), off for
  production builds. Set `VITE_API_MOCK=true` to opt a production build into
  the mock, `false` to call a real `core-api` with no mocked endpoints.
- `VITE_CORE_API_MOCK` (`'true' | 'false'`): with `VITE_API_MOCK=true`, `true`
  keeps the implemented workflow mocked — the auth/session gateway, `/me`,
  the ops reads, and the quote workflow endpoints (`/v1/session`,
  `/v1/session/organization`, `/v1/me/preferences`, `/v1/inbox/quotes`,
  `/v1/quotes/{quoteId}` and its PDF, attachment and reprocess routes).
  Anything else — including unset — mounts no contract handlers at all:
  session, inbox, quote detail and the settings surfaces (rates, pricing
  rules, company identity, connectors, and repairs) all read real data from
  the configured API. Because the preferences mock is not mounted in this
  mode, the settings dialog is absent rather than pretending to save.
- `VITE_API_BASE_URL`: API base URL (default `/api` for the local same-origin
  proxy). Each deployment supplies its own value at build time; for a static
  deployment without a same-origin proxy this is the deployment's public core
  API base, for example
  `VITE_API_BASE_URL=https://api.quotepilot.dev.newbyte.online`. Serve the app
  on a same-site custom domain or use a same-origin proxy so the browser can
  send session cookies; a `pages.dev` preview cannot use those cookies with
  the `newbyte.online` API. No secret is baked into the web build.

A fully live build keeps MSW mounted but mounts no contract handlers — every
call, settings surfaces included, reaches the API:

```sh
VITE_API_MOCK=true \
VITE_CORE_API_MOCK=false \
VITE_API_BASE_URL=https://api.quotepilot.dev.newbyte.online \
pnpm build
```

With `VITE_CORE_API_MOCK=true`, the mocked workflow stays canned whenever
`VITE_API_MOCK=true`. That mock is an opt-in now — `pnpm dev` defaults to
live mode, so the app needs a reachable core-api (`CORE_API_URL` or
http://localhost:8080 through the `/api` proxy); set `VITE_CORE_API_MOCK=true`
for backend-less frontend work on the quote workflow.
