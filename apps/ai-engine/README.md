# ai-engine

Python, stateless service: LLM agents, Firecrawl connectors, document rendering and
embeddings calls. Core-api is its only caller.

## What belongs here

- `agents/`: LLM agents.
- `connectors/`: connectors, code with fixture tests.
- `render/`: PDF and email HTML rendering.
- `tests/`: tests; fixtures under `tests/fixtures/<connector>/{old,new}`.

## What must never go here

- Database drivers, storage SDKs, or DB and storage credentials.
- The `organization_id` field: tenant context never reaches this service.
- Logging of request payloads.
- Money arithmetic.
- Hot-reloaded LLM-written parsers.
- Live network calls in tests.

Devin may only change `connectors/**` and `tests/**`.

## Commands

- `pip install -e ".[dev]"` — one-time env setup (or `uv pip install -e ".[dev]"`).
- `make test-ai` (from the repo root, or `make test` here): `pytest` with coverage.
- `make lint`: `ruff format --check`, `ruff check`, `mypy` (strict).

## Private classify HTTP host

`server.app` exposes only `POST /v1/classify` for core-api service-to-service
classification. It is not a public API and does not expose OpenAPI/docs.

Required exported environment variables:

- `AI_ENGINE_SERVICE_TOKEN` — shared visible-ASCII token sent by core as the
  exact `X-Internal-Service-Key` header.
- `OPENROUTER_API_KEY` — provider credential used by the application lifespan.

Optional: `AI_UC1_CLASSIFY_PRIMARY_MODEL` (defaults to `typesafe/jev-1.14`)
and `AI_UC1_CLASSIFY_FALLBACK_MODEL` (defaults to
`perplexity/pplx-decider-flash-v1.2`). Set the fallback variable blank to
disable fallback. When the configured fallback differs from the primary, the
host makes at most one failover after a retryable provider status
(408/425/429/5xx), transport failure, or 25-second primary timeout. The shared
provider client and overall 45-second request deadline still apply.

For key rotation (ADR-005), configure `AI_ENGINE_PREVIOUS_SERVICE_TOKEN`
on the ai-engine temporarily. Both keys are accepted until core-api is using
the new key and the previous key can be removed.

Each authorized, schema-valid classify request emits one correlated JSON log
message containing only `correlation_id`, `route`, `status`, and `latency_ms`.
It never logs email payloads, provider errors, or service keys. Provider token
counts are unavailable from the current classifier adapter and are not logged.

Local startup:

```sh
uv sync --locked --extra dev
uv run --no-sync python -m server
```

The module runner uses loopback `127.0.0.1` and port `8000` by default; set
`HOST` and `PORT` to choose another local binding. Request logs are emitted as
bare JSON.

## Local container image

From the repository root, build the local-only image:

```sh
docker build -t quotepilot-ai-engine:local apps/ai-engine
```

Run it bound to loopback with environment variable names only; never bake keys
or other secrets into the image:

```sh
docker run --rm -p 127.0.0.1:8000:8000 -e AI_ENGINE_SERVICE_TOKEN -e OPENROUTER_API_KEY quotepilot-ai-engine:local
```

The local command publishes only to loopback. The existing GitHub Actions
workflow publishes the image to GHCR on updates to develop or main once the
Dockerfile lands; it does not redeploy ai-engine on Railway. The image currently
supports classify only.

Core configuration uses `AI_ENGINE_URL` and `AI_ENGINE_SERVICE_TOKEN`. This
host currently supports classify only; no real traffic or live provider tests
are part of this endpoint's test suite.
