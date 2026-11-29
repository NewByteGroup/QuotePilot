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

Optional: `AI_UC1_CLASSIFY_PRIMARY_MODEL` (defaults to `typesafe/jev-1.14`).
For key rotation (ADR-005), configure `AI_ENGINE_PREVIOUS_SERVICE_TOKEN`
on the ai-engine temporarily. Both keys are accepted until core-api is using
the new key and the previous key can be removed.

Local startup:

```sh
uv sync --locked --extra dev
uv run --no-sync uvicorn server.app:build_app --factory --host 127.0.0.1 --port 8000 --no-access-log
```

Core configuration uses `AI_ENGINE_URL` and `AI_ENGINE_SERVICE_TOKEN`. This
host currently supports classify only; no real traffic or live provider tests
are part of this endpoint's test suite.
