package webapi

import (
	"context"
	"errors"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// Stubs for the /v1/pricing-rules surface — the real handlers over
// app.pricing_rules land in pricing.go; until then bare errors answer
// a 500 `internal` rather than mock-shaped data.

var errPricingNotImplemented = errors.New("webapi: pricing surface not implemented")

func (e *Endpoints) GetPricingRules(_ context.Context, _ authapi.GetPricingRulesRequestObject) (authapi.GetPricingRulesResponseObject, error) {
	return nil, errPricingNotImplemented
}

func (e *Endpoints) AddRouteMargins(_ context.Context, _ authapi.AddRouteMarginsRequestObject) (authapi.AddRouteMarginsResponseObject, error) {
	return nil, errPricingNotImplemented
}

func (e *Endpoints) UpdatePricingAutomation(_ context.Context, _ authapi.UpdatePricingAutomationRequestObject) (authapi.UpdatePricingAutomationResponseObject, error) {
	return nil, errPricingNotImplemented
}
