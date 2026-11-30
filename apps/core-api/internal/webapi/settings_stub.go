package webapi

import (
	"context"
	"errors"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// Stubs for the settings/admin surface mirrored from web-api.yaml into
// core-api.yaml. Each operation lands its real implementation on this
// same Endpoints type in its own PR; until then the honest answer is a
// bare error — the strict layer turns it into a 500 `internal` rather
// than silently serving mock-shaped data.

var errSettingsNotImplemented = errors.New("webapi: settings surface not implemented")

func (e *Endpoints) ListNetRateTables(_ context.Context, _ authapi.ListNetRateTablesRequestObject) (authapi.ListNetRateTablesResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) GetPricingRules(_ context.Context, _ authapi.GetPricingRulesRequestObject) (authapi.GetPricingRulesResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) AddRouteMargins(_ context.Context, _ authapi.AddRouteMarginsRequestObject) (authapi.AddRouteMarginsResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) UpdatePricingAutomation(_ context.Context, _ authapi.UpdatePricingAutomationRequestObject) (authapi.UpdatePricingAutomationResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) GetCompanyIdentity(_ context.Context, _ authapi.GetCompanyIdentityRequestObject) (authapi.GetCompanyIdentityResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) UpdateCompanyIdentity(_ context.Context, _ authapi.UpdateCompanyIdentityRequestObject) (authapi.UpdateCompanyIdentityResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) UploadLetterheadLogo(_ context.Context, _ authapi.UploadLetterheadLogoRequestObject) (authapi.UploadLetterheadLogoResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) RemoveLetterheadLogo(_ context.Context, _ authapi.RemoveLetterheadLogoRequestObject) (authapi.RemoveLetterheadLogoResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) GetConnectorOverview(_ context.Context, _ authapi.GetConnectorOverviewRequestObject) (authapi.GetConnectorOverviewResponseObject, error) {
	return nil, errSettingsNotImplemented
}

func (e *Endpoints) GetRepairOverview(_ context.Context, _ authapi.GetRepairOverviewRequestObject) (authapi.GetRepairOverviewResponseObject, error) {
	return nil, errSettingsNotImplemented
}
