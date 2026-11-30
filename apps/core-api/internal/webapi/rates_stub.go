package webapi

import (
	"context"
	"errors"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// Stub for GET /v1/rates/net-rate-tables — the real read over
// private_tariff batches lands in rates.go; until then a bare error
// answers a 500 `internal` rather than mock-shaped data.

var errRatesNotImplemented = errors.New("webapi: rates surface not implemented")

func (e *Endpoints) ListNetRateTables(_ context.Context, _ authapi.ListNetRateTablesRequestObject) (authapi.ListNetRateTablesResponseObject, error) {
	return nil, errRatesNotImplemented
}
