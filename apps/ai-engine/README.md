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

`server.app` exposes private core-api service-to-service classification and the
bounded local extraction slice described below. It is not a public API and does
not expose OpenAPI/docs.

Required exported environment variables:

- `AI_ENGINE_SERVICE_TOKEN` — shared visible-ASCII token sent by core as the
  exact `X-Internal-Service-Key` header.
- `OPENROUTER_API_KEY` — provider credential used by the application lifespan.

Model selectors are non-secret configuration read once at process startup;
restart the service after changing them. The runtime does not auto-load `.env`.

| Variable | Default | Required capability |
|---|---|---|
| `AI_UC1_CLASSIFY_PRIMARY_MODEL` | `typesafe/jev-1.14` | typed decision answers |
| `AI_UC1_CLASSIFY_FALLBACK_MODEL` | `perplexity/pplx-decider-flash-v1.2` | typed decision answers |
| `AI_UC2_RFQ_PRIMARY_MODEL` | `anthropic/claude-haiku-5.5` | strict JSON-schema chat output |
| `AI_UC4_AUDITOR_PRIMARY_MODEL` | `perplexity/pplx-decider-v1.2` | typed Noul decision answers |

Set the classification fallback variable blank to disable fallback. Only
classification currently has failover: when the configured fallback differs
from the primary, the host makes at most one failover after a retryable
provider status (408/425/429/5xx), transport failure, or 25-second primary
timeout. Extraction and audit selectors have no fallback. The shared provider
client and overall 45-second request deadline still apply. Extraction results
report the actual model identifiers returned by the provider, which may differ
from requested slugs. Tariff extraction and production embeddings do not exist
in this slice; offline benchmark model pins are separate from these runtime
selectors.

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
Dockerfile lands; it does not redeploy ai-engine on Railway. The image includes
classify plus the reference-gated extraction wiring described below.

Core configuration uses `AI_ENGINE_URL` and `AI_ENGINE_SERVICE_TOKEN`. The
test suite uses mocked providers, with no real traffic or live calls.

## Local extraction wiring

`POST /v1/extract` supports text-only FCL RFQs. It returns
`503 extraction_reference_data_unavailable` unless an official reference file is
configured or the isolated demo mode below is enabled. Do not enable the
deployed worker with real tenant data until the official reference and
production review behavior are ready.

The trusted external JSON file must exactly use the pinned shape:

```json
{"version":"2026-11-10","locodes":["NLRTM"],"ncm":["12345678"]}
```

The pinned arrays above illustrate shape only; no fake production dataset is
shipped under this version pin. This slice rejects nonempty parsed attachments,
requires the upstream classification label to be `RFQ`,
echoes the supplied classification, and never invents confidence or reference
provenance when no audited candidates survive validation. It currently returns
`502 invalid_provider_response` when zero reference-backed candidates remain:
core retries rather than parking the RFQ for review, so this restriction must
be resolved before production use; the isolated demo lane may keep it.

A configured but unreadable or invalid reference path fails process startup.
Leaving `AI_ENGINE_REFERENCE_DATA_PATH` unset disables extraction unless the
demo snapshot is explicitly enabled.

## Reference snapshot preflight

Validate an actual reviewed and versioned external reference file offline before
configuring any environment:

```sh
uv run --no-sync python -m server.check_reference_data /path/to/reference.json
```

The command performs no network access and does not start the server. It checks
only the trusted snapshot's pinned shape and count summary; it does not prove
authenticity, completeness, coverage, or provenance. Failure output is static
and does not echo file contents or paths.

Use official source material for review: UNECE publishes UN/LOCODE at
<https://unlocode.unece.org/publications/>, and Receita Federal publishes NCM
downloads at
<https://www.gov.br/receitafederal/pt-br/assuntos/aduana-e-comercio-exterior/classificacao-fiscal-de-mercadorias/download-ncm-nomenclatura-comum-do-mercosul>.
The `2026-11-10` pin is core's provisional snapshot version, not permission to
stamp a current download with an older version. The file must be independently
reviewed and assigned the pinned version only when that provenance is correct.

For the development Railway environment, set `AI_ENGINE_REFERENCE_DATA_PATH`
only after the approved file is staged and readable by the runtime. Do not put
personal data or test fixtures in that file. Validate the shape with this
preflight, then test extraction with synthetic HTTP payloads before exercising
the worker path. This runbook does not authorize or include deployment commands.

## Demo-only synthetic reference smoke lane

For approved demo smoke testing only, both runtimes must independently use
exactly `APP_ENV=demo` and `AI_ENGINE_DEV_REFERENCE_DATA=true`; the Python
runtime must leave `AI_ENGINE_REFERENCE_DATA_PATH` unset. This selects the fixed
in-code `dev-synthetic-v1` snapshot containing LOCODEs `NLRTM`, `BRSSZ` and
`DEHAM`, plus NCM `87089990`. It does not load a file, simulate LLM behavior, or
simulate pricing, and it must never be enabled for real tenants. The core
validator still accepts the official `2026-11-10` version while the flag is on;
the AI Engine loads only the built-in snapshot in that mode.

### Roll out the quote renderer

1. Deploy the matching `core-api` revision first and wait until all render
   workers run it. Core retries a 404 from an older ai-engine while the render
   route is being rolled out.
2. Deploy the matching `ai-engine` image to the same environment. The deploy
   workflow publishes both images but only redeploys Core.
3. After both are ready, reprocess previously cancelled or exhausted renders
   through the normal tenant-scoped `POST /v1/rfqs/{id}/reprocess`. A `READY`
   RFQ with a `DRAFT` quote missing its PDF resumes `rfq_render` for the same
   quote version. Confirm attachment without approving or sending the quote.
   Deploying the new image does not automatically requeue historical jobs.
