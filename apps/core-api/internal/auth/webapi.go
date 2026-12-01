package auth

import (
	"context"
	"errors"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// WebAPI is the web v1 surface the strict server delegates to —
// internal/webapi provides it (GET /v1/session, POST
// /v1/session/organization, PATCH /v1/me/preferences, GET
// /v1/inbox/quotes, GET /v1/quotes/{id}, GET /v1/quotes/{id}/pdf and GET
// /v1/rfqs/{rfqId}/attachments/{attachmentId}/content).
// oapi-codegen emits one StrictServerInterface for the whole contract, so
// this surface must expose all of them even though the handlers live in
// their own package — the same seam shape as QuoteActions.
type WebAPI interface {
	GetSession(ctx context.Context, request authapi.GetSessionRequestObject) (authapi.GetSessionResponseObject, error)
	SwitchOrganization(ctx context.Context, request authapi.SwitchOrganizationRequestObject) (authapi.SwitchOrganizationResponseObject, error)
	UpdateUserPreferences(ctx context.Context, request authapi.UpdateUserPreferencesRequestObject) (authapi.UpdateUserPreferencesResponseObject, error)
	ListInboxQuotes(ctx context.Context, request authapi.ListInboxQuotesRequestObject) (authapi.ListInboxQuotesResponseObject, error)
	GetQuoteDetail(ctx context.Context, request authapi.GetQuoteDetailRequestObject) (authapi.GetQuoteDetailResponseObject, error)
	GetQuotePdf(ctx context.Context, request authapi.GetQuotePdfRequestObject) (authapi.GetQuotePdfResponseObject, error)
	GetRfqAttachmentContent(ctx context.Context, request authapi.GetRfqAttachmentContentRequestObject) (authapi.GetRfqAttachmentContentResponseObject, error)
	ListNetRateTables(ctx context.Context, request authapi.ListNetRateTablesRequestObject) (authapi.ListNetRateTablesResponseObject, error)
	GetPricingRules(ctx context.Context, request authapi.GetPricingRulesRequestObject) (authapi.GetPricingRulesResponseObject, error)
	AddRouteMargins(ctx context.Context, request authapi.AddRouteMarginsRequestObject) (authapi.AddRouteMarginsResponseObject, error)
	UpdatePricingAutomation(ctx context.Context, request authapi.UpdatePricingAutomationRequestObject) (authapi.UpdatePricingAutomationResponseObject, error)
	GetCompanyIdentity(ctx context.Context, request authapi.GetCompanyIdentityRequestObject) (authapi.GetCompanyIdentityResponseObject, error)
	UpdateCompanyIdentity(ctx context.Context, request authapi.UpdateCompanyIdentityRequestObject) (authapi.UpdateCompanyIdentityResponseObject, error)
	UploadLetterheadLogo(ctx context.Context, request authapi.UploadLetterheadLogoRequestObject) (authapi.UploadLetterheadLogoResponseObject, error)
	RemoveLetterheadLogo(ctx context.Context, request authapi.RemoveLetterheadLogoRequestObject) (authapi.RemoveLetterheadLogoResponseObject, error)
	GetConnectorOverview(ctx context.Context, request authapi.GetConnectorOverviewRequestObject) (authapi.GetConnectorOverviewResponseObject, error)
	GetRepairOverview(ctx context.Context, request authapi.GetRepairOverviewRequestObject) (authapi.GetRepairOverviewResponseObject, error)
}

// errWebNotWired means cmd/server forgot the post-build Web assignment —
// a wiring bug that surfaces through writeInternal like any other server
// fault rather than answering on an unwired route.
var errWebNotWired = errors.New("auth: webapi delegate not wired")

// GetSession forwards to the injected WebAPI; see WebAPI's doc for why
// the delegate exists.
func (e *Endpoints) GetSession(ctx context.Context, req authapi.GetSessionRequestObject) (authapi.GetSessionResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.GetSession(ctx, req)
}

// SwitchOrganization forwards to the injected WebAPI.
func (e *Endpoints) SwitchOrganization(ctx context.Context, req authapi.SwitchOrganizationRequestObject) (authapi.SwitchOrganizationResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.SwitchOrganization(ctx, req)
}

// UpdateUserPreferences forwards to the injected WebAPI.
func (e *Endpoints) UpdateUserPreferences(ctx context.Context, req authapi.UpdateUserPreferencesRequestObject) (authapi.UpdateUserPreferencesResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.UpdateUserPreferences(ctx, req)
}

// ListInboxQuotes forwards to the injected WebAPI.
func (e *Endpoints) ListInboxQuotes(ctx context.Context, req authapi.ListInboxQuotesRequestObject) (authapi.ListInboxQuotesResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.ListInboxQuotes(ctx, req)
}

// GetQuoteDetail forwards to the injected WebAPI.
func (e *Endpoints) GetQuoteDetail(ctx context.Context, req authapi.GetQuoteDetailRequestObject) (authapi.GetQuoteDetailResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.GetQuoteDetail(ctx, req)
}

// GetQuotePdf forwards to the injected WebAPI.
func (e *Endpoints) GetQuotePdf(ctx context.Context, req authapi.GetQuotePdfRequestObject) (authapi.GetQuotePdfResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.GetQuotePdf(ctx, req)
}

// GetRfqAttachmentContent forwards to the injected WebAPI.
func (e *Endpoints) GetRfqAttachmentContent(ctx context.Context, req authapi.GetRfqAttachmentContentRequestObject) (authapi.GetRfqAttachmentContentResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.GetRfqAttachmentContent(ctx, req)
}

// ListNetRateTables forwards to the injected WebAPI.
func (e *Endpoints) ListNetRateTables(ctx context.Context, req authapi.ListNetRateTablesRequestObject) (authapi.ListNetRateTablesResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.ListNetRateTables(ctx, req)
}

// GetPricingRules forwards to the injected WebAPI.
func (e *Endpoints) GetPricingRules(ctx context.Context, req authapi.GetPricingRulesRequestObject) (authapi.GetPricingRulesResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.GetPricingRules(ctx, req)
}

// AddRouteMargins forwards to the injected WebAPI.
func (e *Endpoints) AddRouteMargins(ctx context.Context, req authapi.AddRouteMarginsRequestObject) (authapi.AddRouteMarginsResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.AddRouteMargins(ctx, req)
}

// UpdatePricingAutomation forwards to the injected WebAPI.
func (e *Endpoints) UpdatePricingAutomation(ctx context.Context, req authapi.UpdatePricingAutomationRequestObject) (authapi.UpdatePricingAutomationResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.UpdatePricingAutomation(ctx, req)
}

// GetCompanyIdentity forwards to the injected WebAPI.
func (e *Endpoints) GetCompanyIdentity(ctx context.Context, req authapi.GetCompanyIdentityRequestObject) (authapi.GetCompanyIdentityResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.GetCompanyIdentity(ctx, req)
}

// UpdateCompanyIdentity forwards to the injected WebAPI.
func (e *Endpoints) UpdateCompanyIdentity(ctx context.Context, req authapi.UpdateCompanyIdentityRequestObject) (authapi.UpdateCompanyIdentityResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.UpdateCompanyIdentity(ctx, req)
}

// UploadLetterheadLogo forwards to the injected WebAPI.
func (e *Endpoints) UploadLetterheadLogo(ctx context.Context, req authapi.UploadLetterheadLogoRequestObject) (authapi.UploadLetterheadLogoResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.UploadLetterheadLogo(ctx, req)
}

// RemoveLetterheadLogo forwards to the injected WebAPI.
func (e *Endpoints) RemoveLetterheadLogo(ctx context.Context, req authapi.RemoveLetterheadLogoRequestObject) (authapi.RemoveLetterheadLogoResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.RemoveLetterheadLogo(ctx, req)
}

// GetConnectorOverview forwards to the injected WebAPI.
func (e *Endpoints) GetConnectorOverview(ctx context.Context, req authapi.GetConnectorOverviewRequestObject) (authapi.GetConnectorOverviewResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.GetConnectorOverview(ctx, req)
}

// GetRepairOverview forwards to the injected WebAPI.
func (e *Endpoints) GetRepairOverview(ctx context.Context, req authapi.GetRepairOverviewRequestObject) (authapi.GetRepairOverviewResponseObject, error) {
	if e.Web == nil {
		return nil, errWebNotWired
	}
	return e.Web.GetRepairOverview(ctx, req)
}
