package webapi

// GET/PATCH /v1/organization/identity and PUT/DELETE
// /v1/organization/identity/letterhead-logo — the company identity the
// quote PDF letterhead and outgoing emails render (web-api.yaml's
// organization tag). Reads fold organizations.name/cnpj with the
// branding_json blob that loadRenderOrg (jobs/rfqrender.go) forwards
// verbatim to ai-engine; the logo rides the same blob as a data: URL —
// rule 1 keeps storage credentials in core-api, so the engine can only
// receive content — and the web mock already serves the field that way.
//
// Writes go through the Layer A SECURITY DEFINER seam — qp_app holds no
// grant on app.organizations (migration 0002's REVOKE ALL), so PATCH and
// the logo pair call app.update_organization_identity and
// app.set_organization_letterhead_logo. Those functions are the pending
// schema change flagged in docs/plans/
// web-settings-api-decisions-identity.md; until the migration lands a
// write answers pg's 42883 through the uniform 500 — never a fake
// success.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// maxLetterheadLogoBytes is the contract's upload cap — "PNG, JPEG or
// SVG, up to 2 MB"; reads are capped at max+1 so an oversized part
// rejects as the declared 400 instead of streaming into memory.
const maxLetterheadLogoBytes = 2 << 20

// primaryColorOptions is the palette the contract bounds primaryColor to
// ("must be one of primaryColorOptions"), mirroring the web mock's four
// swatches so live and demo agree; a stored value outside the set reads
// as the first option — the response's pattern leaves no honest way to
// serve drift.
var primaryColorOptions = []string{"#0f172a", "#2563eb", "#0d9488", "#171717"}

var (
	// cnpjPattern is the contract's formatted CNPJ — the column stores
	// the stripped 14 digits.
	cnpjPattern = regexp.MustCompile(`^\d{2}\.\d{3}\.\d{3}/\d{4}-\d{2}$`)
	// hexColorPattern is the contract's primaryColor pattern.
	hexColorPattern = regexp.MustCompile(`^#[0-9a-f]{6}$`)
)

// branding_json keys this surface owns. primary_color is the proven key —
// aiengine/http_test.go pins {"primary_color":"#0047FF"} riding branding
// into POST /v1/render/quote; the rest are new keys the engine reads
// from the same verbatim blob (deltas doc flags the pending alignment).
const (
	brandingLegalName    = "legal_name"
	brandingAddress      = "address"
	brandingPrimary      = "primary_color"
	brandingSignatureKey = "signature"
	brandingLogoDataURL  = "letterhead_logo_url"
)

// The logo MIME allowlist — the contract's "PNG, JPEG or SVG".
const (
	logoPNG  = "image/png"
	logoJPEG = "image/jpeg"
	logoSVG  = "image/svg+xml"
)

// The upload validation vocabulary — every rejection folds to the
// contract's single 400 shape.
var (
	errLogoMissing  = errors.New("webapi: identity: multipart body has no 'file' part")
	errLogoTooLarge = errors.New("webapi: identity: letterhead logo exceeds 2 MB")
	errLogoType     = errors.New("webapi: identity: letterhead logo must be PNG, JPEG or SVG")
	errCNPJTaken    = errors.New("webapi: identity: cnpj already registered to another organization")
)

// GetCompanyIdentity implements GET /v1/organization/identity; the
// fail-closed 401 matches the inbox handlers' mis-mount rule.
func (e *Endpoints) GetCompanyIdentity(ctx context.Context, _ authapi.GetCompanyIdentityRequestObject) (authapi.GetCompanyIdentityResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetCompanyIdentity401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var id authapi.CompanyIdentity
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = loadIdentity(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.GetCompanyIdentity200JSONResponse(id), nil
}

// UpdateCompanyIdentity implements PATCH /v1/organization/identity: a
// partial update — named fields change, the rest ride through as NULLs
// the write function keeps. Validation mirrors the contract's per-field
// constraints plus its minProperties 1 floor.
func (e *Endpoints) UpdateCompanyIdentity(ctx context.Context, req authapi.UpdateCompanyIdentityRequestObject) (authapi.UpdateCompanyIdentityResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.UpdateCompanyIdentity401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	patch, ok := buildIdentityPatch(req.Body)
	if !ok {
		return authapi.UpdateCompanyIdentity400JSONResponse{
			BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeBadRequest)),
		}, nil
	}
	var id authapi.CompanyIdentity
	err := e.runner.InTenantTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if err := patchOrganizationIdentity(ctx, tx, patch); err != nil {
			return err
		}
		var err error
		id, err = loadIdentity(ctx, tx)
		return err
	})
	if errors.Is(err, errCNPJTaken) {
		return authapi.UpdateCompanyIdentity400JSONResponse{
			BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeBadRequest)),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return authapi.UpdateCompanyIdentity200JSONResponse(id), nil
}

// UploadLetterheadLogo implements PUT
// /v1/organization/identity/letterhead-logo: one multipart 'file' part,
// PNG/JPEG/SVG within 2 MB, stored as a data: URL on the branding blob
// (the header comment's rule-1 reasoning). The 200 re-reads the row.
func (e *Endpoints) UploadLetterheadLogo(ctx context.Context, req authapi.UploadLetterheadLogoRequestObject) (authapi.UploadLetterheadLogoResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.UploadLetterheadLogo401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	if req.Body == nil {
		return authapi.UploadLetterheadLogo400JSONResponse{
			BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeBadRequest)),
		}, nil
	}
	body, contentType, err := readLogoFile(req.Body)
	if err != nil {
		if errors.Is(err, errLogoMissing) || errors.Is(err, errLogoTooLarge) || errors.Is(err, errLogoType) {
			return authapi.UploadLetterheadLogo400JSONResponse{
				BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeBadRequest)),
			}, nil
		}
		return nil, err
	}
	dataURL := "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(body)
	var id authapi.CompanyIdentity
	err = e.runner.InTenantTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if err := setLetterheadLogo(ctx, tx, &dataURL); err != nil {
			return err
		}
		var err error
		id, err = loadIdentity(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.UploadLetterheadLogo200JSONResponse(id), nil
}

// RemoveLetterheadLogo implements DELETE
// /v1/organization/identity/letterhead-logo: NULL clears the key — the
// same write function, so set and remove stay one seam.
func (e *Endpoints) RemoveLetterheadLogo(ctx context.Context, _ authapi.RemoveLetterheadLogoRequestObject) (authapi.RemoveLetterheadLogoResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.RemoveLetterheadLogo401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var id authapi.CompanyIdentity
	err := e.runner.InTenantTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if err := setLetterheadLogo(ctx, tx, nil); err != nil {
			return err
		}
		var err error
		id, err = loadIdentity(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.RemoveLetterheadLogo200JSONResponse(id), nil
}

// identityRow is the get_current_organization slice this surface needs —
// the nullable-composite shape orgRow documents: all-NULL outside a
// tenant context. cnpj is the taxId source (digits only, varchar(14));
// branding carries everything with no column.
type identityRow struct {
	id       *uuid.UUID
	name     *string
	cnpj     *string
	branding json.RawMessage
}

// loadIdentity reads the resolved tenant's registry row inside the
// caller's tenant tx — the same accessor the session and render paths
// use, so RLS and the tenant GUC do the scoping.
func loadIdentity(ctx context.Context, tx pgx.Tx) (authapi.CompanyIdentity, error) {
	var row identityRow
	err := tx.QueryRow(ctx, `
		SELECT id, name, cnpj, branding_json
		FROM app.get_current_organization()`).
		Scan(&row.id, &row.name, &row.cnpj, &row.branding)
	if err != nil {
		return authapi.CompanyIdentity{}, fmt.Errorf("webapi: identity: org row: %w", err)
	}
	return row.identity()
}

// identity folds the row onto the contract shape. An all-NULL composite
// inside a tenant tx is drift (membership was already proved), never a
// zero org — same rule GetCurrentOrganization's accessor keeps.
func (r identityRow) identity() (authapi.CompanyIdentity, error) {
	if r.id == nil || r.name == nil {
		return authapi.CompanyIdentity{}, fmt.Errorf("webapi: identity: no org row inside tenant tx")
	}
	branding, err := decodeBranding(r.branding)
	if err != nil {
		return authapi.CompanyIdentity{}, err
	}
	legalName := brandingString(branding, brandingLegalName)
	if legalName == "" {
		legalName = *r.name // the registry name is the only honest default
	}
	color := brandingString(branding, brandingPrimary)
	if !hexColorPattern.MatchString(color) {
		color = primaryColorOptions[0]
	}
	title, details := brandingSignature(branding)
	id := authapi.CompanyIdentity{
		LegalName:           legalName,
		TaxID:               formatCNPJ(stringValue(r.cnpj)),
		Address:             brandingString(branding, brandingAddress),
		PrimaryColor:        color,
		PrimaryColorOptions: slices.Clone(primaryColorOptions),
		Signature:           authapi.CompanySignature{Title: title, Details: details},
	}
	if logo := brandingString(branding, brandingLogoDataURL); logo != "" {
		id.LetterheadLogoURL = &logo
	}
	return id, nil
}

// decodeBranding reads the jsonb blob as an object — migration 0013's
// CHECK pins jsonb_typeof='object', so a scalar/array is drift.
func decodeBranding(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return map[string]any{}, nil
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("webapi: identity: decode branding_json: %w", err)
	}
	return out, nil
}

// brandingString pulls one optional string key; a non-string value reads
// as absent — only this surface writes these keys.
func brandingString(branding map[string]any, key string) string {
	s, _ := branding[key].(string)
	return s
}

// brandingSignature pulls the nested {title, details} object — a
// non-object value degrades to empty strings.
func brandingSignature(branding map[string]any) (title, details string) {
	sig, _ := branding[brandingSignatureKey].(map[string]any)
	return brandingString(sig, "title"), brandingString(sig, "details")
}

func stringValue(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// formatCNPJ renders the stored 14 digits as the contract's formatted
// CNPJ; anything else — NULL, short, non-digit drift — serves "" rather
// than a pattern-violating value in a response the schema constrains.
func formatCNPJ(digits string) string {
	if len(digits) != 14 {
		return ""
	}
	for i := range 14 {
		if digits[i] < '0' || digits[i] > '9' {
			return ""
		}
	}
	return digits[:2] + "." + digits[2:5] + "." + digits[5:8] +
		"/" + digits[8:12] + "-" + digits[12:]
}

// digitsOnly strips the formatted CNPJ to the column's digits-only
// form; the caller already pattern-checked the input.
func digitsOnly(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		if s[i] >= '0' && s[i] <= '9' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// identityPatch is a validated partial update — nil per field is the
// write function's NULL "leave it" convention; cnpj carries digits,
// never the formatted form.
type identityPatch struct {
	legalName    *string
	cnpj         *string
	address      *string
	primaryColor *string
	sigTitle     *string
	sigDetails   *string
}

// buildIdentityPatch validates the PATCH body against the contract's own
// rules — every rejection maps to the declared 400; an all-nil body
// fails too (the schema's minProperties 1 has no generated enforcement).
func buildIdentityPatch(body *authapi.UpdateCompanyIdentityRequest) (identityPatch, bool) {
	if body == nil {
		return identityPatch{}, false
	}
	var p identityPatch
	if v := body.LegalName; v != nil {
		s := strings.TrimSpace(*v)
		if s == "" {
			return identityPatch{}, false
		}
		p.legalName = &s
	}
	if v := body.TaxID; v != nil {
		if !cnpjPattern.MatchString(*v) {
			return identityPatch{}, false
		}
		digits := digitsOnly(*v)
		p.cnpj = &digits
	}
	if v := body.Address; v != nil {
		s := strings.TrimSpace(*v)
		if s == "" {
			return identityPatch{}, false
		}
		p.address = &s
	}
	if v := body.PrimaryColor; v != nil {
		if !hexColorPattern.MatchString(*v) || !slices.Contains(primaryColorOptions, *v) {
			return identityPatch{}, false
		}
		p.primaryColor = v
	}
	if sig := body.Signature; sig != nil {
		title := strings.TrimSpace(sig.Title)
		if title == "" {
			return identityPatch{}, false
		}
		details := sig.Details
		p.sigTitle, p.sigDetails = &title, &details
	}
	if p.legalName == nil && p.cnpj == nil && p.address == nil &&
		p.primaryColor == nil && p.sigTitle == nil {
		return identityPatch{}, false
	}
	return p, true
}

// patchOrganizationIdentity issues the write through
// app.update_organization_identity — the proposed SECURITY DEFINER
// accessor (Layer A: qp_app holds no table grant; NULL args keep the
// stored value, cnpj arrives as 14 digits). Pending its migration pg
// answers 42883 — the wrapped error names the missing function. A cnpj
// UNIQUE violation collapses to errCNPJTaken for the contract's 400,
// its only declared client error.
func patchOrganizationIdentity(ctx context.Context, tx pgx.Tx, p identityPatch) error {
	var applied int
	err := tx.QueryRow(ctx, `
		SELECT 1 FROM app.update_organization_identity($1, $2, $3, $4, $5, $6)`,
		p.legalName, p.cnpj, p.address, p.primaryColor, p.sigTitle, p.sigDetails).
		Scan(&applied)
	if err != nil {
		if isUniqueViolation(err) {
			return errCNPJTaken
		}
		return fmt.Errorf("webapi: identity: update organization identity: %w", err)
	}
	return nil
}

// setLetterheadLogo issues the logo write through
// app.set_organization_letterhead_logo — the same proposed seam; a NULL
// arg clears the key (the DELETE path).
func setLetterheadLogo(ctx context.Context, tx pgx.Tx, dataURL *string) error {
	var applied int
	err := tx.QueryRow(ctx,
		`SELECT 1 FROM app.set_organization_letterhead_logo($1)`, dataURL).Scan(&applied)
	if err != nil {
		return fmt.Errorf("webapi: identity: set letterhead logo: %w", err)
	}
	return nil
}

// isUniqueViolation reports a 23505 from the driver — the cnpj UNIQUE is
// the only constraint a valid patch can trip.
func isUniqueViolation(err error) bool {
	var pge *pgconn.PgError
	return errors.As(err, &pge) && pge.Code == "23505"
}

// readLogoFile extracts the single 'file' part — NextPart drains each
// skipped part, so unknown fields pass through. Every client-side
// failure folds to the contract's one 400.
func readLogoFile(r *multipart.Reader) (body []byte, contentType string, err error) {
	for {
		part, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, "", errLogoMissing
		}
		if err != nil {
			return nil, "", fmt.Errorf("webapi: identity: read multipart: %w", err)
		}
		if part.FormName() == "file" {
			return readLogoPart(part)
		}
	}
}

// readLogoPart caps the read at max+1, then validates — size first so a
// huge part never buffers whole.
func readLogoPart(part *multipart.Part) ([]byte, string, error) {
	body, err := io.ReadAll(io.LimitReader(part, maxLetterheadLogoBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("webapi: identity: read logo part: %w", err)
	}
	if len(body) > maxLetterheadLogoBytes {
		return nil, "", errLogoTooLarge
	}
	ct, ok := logoContentType(part.Header.Get("Content-Type"), body)
	if !ok {
		return nil, "", errLogoType
	}
	return body, ct, nil
}

// logoContentType resolves the stored MIME: declared image/png|jpeg must
// sniff-match (DetectContentType reads magic bytes — a renamed binary
// cannot ride an image/* header in); image/svg+xml is text with no
// magic, so it needs the root element inside the head — an arbitrary
// text file must not claim the script-bearing type. An absent or
// octet-stream declaration lets the bytes decide, raster types only.
func logoContentType(declared string, body []byte) (string, bool) {
	head := body[:min(len(body), 512)]
	sniffed := http.DetectContentType(head)
	switch declared {
	case logoPNG, logoJPEG:
		return declared, sniffed == declared
	case logoSVG:
		return declared, bytes.Contains(head, []byte("<svg"))
	case "", "application/octet-stream":
		if sniffed == logoPNG || sniffed == logoJPEG {
			return sniffed, true
		}
		return "", false
	}
	return "", false
}
