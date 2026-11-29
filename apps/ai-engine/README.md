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
`PORT` to choose another local port. Request logs are emitted as bare JSON.

Core configuration uses `AI_ENGINE_URL` and `AI_ENGINE_SERVICE_TOKEN`. The
test suite uses mocked providers, with no real traffic or live calls.

## Local extraction wiring

`POST /v1/extract` is strict text-only FCL extraction wiring for local validation.
It intentionally returns `503 extraction_reference_data_unavailable` unless a
locally provisioned versioned reference file is configured through
`AI_ENGINE_REFERENCE_DATA_PATH`. Do not expose this operation through a deployed
worker yet.

The trusted external JSON file must exactly use the pinned shape:

```json
{"version":"2026-11-10","locodes":["NLRTM"],"ncm":["12345678"]}
```

The pinned arrays above illustrate shape only; no fake production dataset is
shipped under this version pin. This slice rejects nonempty parsed attachments,
requires the upstream classification label to be `RFQ`,
echoes the supplied classification, and never invents confidence or reference
provenance when no audited candidates survive validation.
