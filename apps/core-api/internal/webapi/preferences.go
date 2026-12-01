package webapi

// PATCH /v1/me/preferences — the signed-in user's own display name and
// language (the settings dialog's account section; the last surface the
// web app still mocked). The write is user-scoped, not org-scoped:
// app.users is Layer A pre-tenant state, so the route carries no tenant
// resolution and no role gate, and the patch goes through
// app.update_user_preferences as the caller's own user id — never the
// tenant GUC the 0022 organization writers scope by. The 200 is the same
// rebuilt Session GET /v1/session answers, org hints included, so the
// web client's cache update is the single response body.

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// maxNameLen mirrors the contract's maxLength on the display name; the
// generated binder does not enforce it, and the measure is runes — the
// JSON Schema length unit — not bytes.
const maxNameLen = 120

// UpdateUserPreferences implements PATCH /v1/me/preferences: validate,
// write, rebuild. Validation mirrors the mock contract's semantics
// (language membership, trimmed-name length) plus the schema's
// minProperties-1 floor the binder cannot enforce — every rejection is
// the uniform bad_request, never a partial write. The write commits
// before the Session rebuild reads it back, so a hint-resolution failure
// afterwards can report the org problem without having skipped a valid
// patch: the failure classes are the client-bug ones GET /v1/session
// already documents (an explicit malformed or non-member header — the
// cookie alone can never produce them), and the patch itself is
// idempotent under any retry.
func (e *Endpoints) UpdateUserPreferences(ctx context.Context, req authapi.UpdateUserPreferencesRequestObject) (authapi.UpdateUserPreferencesResponseObject, error) {
	userID, ok := platform.UserID(ctx)
	if !ok {
		return authapi.UpdateUserPreferences401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	patch, ok := buildPreferencesPatch(req.Body)
	if !ok {
		return authapi.UpdateUserPreferences400JSONResponse{
			BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeBadRequest)),
		}, nil
	}
	if err := e.store.UpdateUserPreferences(ctx, userID, patch.fullName, patch.language); err != nil {
		return nil, err
	}
	h := hintsFromContext(ctx)
	s, fail, err := e.sessionFor(ctx, userID, h.header, h.cookie)
	if err != nil {
		return nil, err
	}
	if resp := preferencesFailResponse(fail); resp != nil {
		return resp, nil
	}
	return preferencesOK{cfg: e.cfg, org: uuid.UUID(s.Organization.ID), body: s}, nil
}

// preferencesPatch is a validated partial update — nil per field is the
// write function's NULL "leave it" convention; the name carries its
// trimmed form, never the raw input.
type preferencesPatch struct {
	fullName *string
	language *string
}

// buildPreferencesPatch validates the PATCH body against the contract's
// own rules, in the mock's own order — language membership first, then
// the trimmed-name bounds — so live and demo agree on which field a
// doubly-invalid body blames. An all-absent body fails too: the schema's
// minProperties 1 has no generated enforcement (buildIdentityPatch's
// twin rule).
func buildPreferencesPatch(body *authapi.UpdateUserPreferencesRequest) (preferencesPatch, bool) {
	if body == nil {
		return preferencesPatch{}, false
	}
	var p preferencesPatch
	if v := body.Language; v != nil {
		if !v.Valid() {
			return preferencesPatch{}, false
		}
		language := string(*v)
		p.language = &language
	}
	if v := body.Name; v != nil {
		name := strings.TrimSpace(*v)
		if name == "" || utf8.RuneCountInString(name) > maxNameLen {
			return preferencesPatch{}, false
		}
		p.fullName = &name
	}
	if p.fullName == nil && p.language == nil {
		return preferencesPatch{}, false
	}
	return p, true
}

// preferencesFailResponse maps the session builder's failure classes onto
// the PATCH response shapes — the same mapping GetSession's
// sessionFailResponse applies, re-keyed because the strict generator
// emits one response type per operation.
func preferencesFailResponse(f sessionFail) authapi.UpdateUserPreferencesResponseObject {
	switch f {
	case failBadHint:
		return authapi.UpdateUserPreferences400JSONResponse{
			BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeMissingOrganization)),
		}
	case failOrg, failNoOrgs:
		return authapi.UpdateUserPreferences404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}
	}
	return nil
}

// preferencesOK is the 200 that also writes qp_org for the resolved
// active org — the same self-healing stamp GET /v1/session's getOK
// applies, so the session-shaped body and the cookie transport never
// disagree about which organization is active.
type preferencesOK struct {
	cfg  *platform.Config
	org  uuid.UUID
	body authapi.Session
}

// VisitUpdateUserPreferencesResponse sets qp_org then delegates to the
// generated 200 writer — the cookie lands before WriteHeader, exactly
// like the session bootstrap pair.
func (r preferencesOK) VisitUpdateUserPreferencesResponse(w http.ResponseWriter) error {
	platform.SetOrgCookie(r.cfg, w, r.org)
	return authapi.UpdateUserPreferences200JSONResponse(r.body).VisitUpdateUserPreferencesResponse(w)
}
