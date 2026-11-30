# Carrier offer search implementation plan

1. Ratify the OpenAPI contract, scale explicitly marked offers in Go, and pin the shared decimal-string fixture in the contract and Go tests.
2. Share normalized Python models and test the CMA request/response mappers with offline fixtures.
3. Add the authenticated, bounded FastAPI route and exercise it with an injected provider. After this step, the route returns 503 without a provider; steps 1–2 alone do not change the existing 404.
4. Update ADR-004's decision records after the contract, models, and route agree; keep live activation as a follow-up.

Review the four changes in order. No migration, live carrier requests, or deployment are needed.
