# Carrier offer search implementation plan

1. Ratify the OpenAPI contract and validate the money and null-offer schemas.
2. Share normalized Python models and test the CMA request/response mappers with offline fixtures.
3. Add the authenticated, bounded FastAPI route and exercise it with an injected provider. Default to an explicit configuration error.
4. Pin the shared HTTP success fixture in Go, update ADR-004's decision records, and keep live activation as a follow-up.

Review the four changes in order. No migration, live carrier requests, or deployment are needed.
