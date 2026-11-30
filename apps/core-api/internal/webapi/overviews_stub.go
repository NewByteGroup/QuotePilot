package webapi

import (
	"context"
	"errors"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// Stubs for the /v1/connectors/overview + /v1/repairs/overview
// surfaces — the real reads land in overviews.go wrapping the domain
// the /ops/* handlers already query; until then bare errors answer a
// 500 `internal` rather than mock-shaped data.

var errOverviewsNotImplemented = errors.New("webapi: overviews surface not implemented")

func (e *Endpoints) GetConnectorOverview(_ context.Context, _ authapi.GetConnectorOverviewRequestObject) (authapi.GetConnectorOverviewResponseObject, error) {
	return nil, errOverviewsNotImplemented
}

func (e *Endpoints) GetRepairOverview(_ context.Context, _ authapi.GetRepairOverviewRequestObject) (authapi.GetRepairOverviewResponseObject, error) {
	return nil, errOverviewsNotImplemented
}
