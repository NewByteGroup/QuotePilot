package webapi

import (
	"context"
	"errors"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// Stubs for the /v1/organization/identity surface — the real handlers
// over organizations.branding_json (+ R2 logo objects, same path as the
// rendered PDF) land in identity.go; until then bare errors answer a
// 500 `internal` rather than mock-shaped data.

var errIdentityNotImplemented = errors.New("webapi: identity surface not implemented")

func (e *Endpoints) GetCompanyIdentity(_ context.Context, _ authapi.GetCompanyIdentityRequestObject) (authapi.GetCompanyIdentityResponseObject, error) {
	return nil, errIdentityNotImplemented
}

func (e *Endpoints) UpdateCompanyIdentity(_ context.Context, _ authapi.UpdateCompanyIdentityRequestObject) (authapi.UpdateCompanyIdentityResponseObject, error) {
	return nil, errIdentityNotImplemented
}

func (e *Endpoints) UploadLetterheadLogo(_ context.Context, _ authapi.UploadLetterheadLogoRequestObject) (authapi.UploadLetterheadLogoResponseObject, error) {
	return nil, errIdentityNotImplemented
}

func (e *Endpoints) RemoveLetterheadLogo(_ context.Context, _ authapi.RemoveLetterheadLogoRequestObject) (authapi.RemoveLetterheadLogoResponseObject, error) {
	return nil, errIdentityNotImplemented
}
