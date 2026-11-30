package webapi

// Unit proofs for the /v1/organization/identity surface: the 401 wall,
// the row→contract fold, PATCH validation semantics, the logo upload
// validators and the write-path SQL shape — all without Postgres. The
// real-Postgres reads run through testenv like the rest of the surface;
// the write-path integration tests skip until the
// update_organization_identity / set_organization_letterhead_logo
// migration lands, then prove the full round-trip (see docs/plans/
// web-settings-api-decisions-identity.md). Handler-level 400 bodies sit
// behind platform.OrgID's unexported context key, so that mapping is
// exercised through buildIdentityPatch / readLogoFile directly.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// TestIdentity401s pins the fail-closed answer for a handler reached
// without the chain's planted org — every op answers its own 401 type.
func TestIdentity401s(t *testing.T) {
	e := &Endpoints{}
	ctx := context.Background()

	get, err := e.GetCompanyIdentity(ctx, authapi.GetCompanyIdentityRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.GetCompanyIdentity401JSONResponse{}, get)

	patch, err := e.UpdateCompanyIdentity(ctx, authapi.UpdateCompanyIdentityRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.UpdateCompanyIdentity401JSONResponse{}, patch)

	upload, err := e.UploadLetterheadLogo(ctx, authapi.UploadLetterheadLogoRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.UploadLetterheadLogo401JSONResponse{}, upload)

	del, err := e.RemoveLetterheadLogo(ctx, authapi.RemoveLetterheadLogoRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.RemoveLetterheadLogo401JSONResponse{}, del)
}

// identityFixture is one scanned organizations row for the mapper
// tests.
func identityFixture(name, cnpj, branding string) identityRow {
	id := uuid.New()
	row := identityRow{id: &id, name: &name}
	if cnpj != "" {
		row.cnpj = &cnpj
	}
	row.branding = []byte(branding)
	return row
}

// TestIdentityMappingDefaults: a bare registry row answers name-derived
// legalName, empty taxId/address, the palette's first color and a null
// logo — no fabrication, never a pattern violation.
func TestIdentityMappingDefaults(t *testing.T) {
	id, err := identityFixture("Acme Carga", "", `{}`).identity()
	require.NoError(t, err)
	assert.Equal(t, "Acme Carga", id.LegalName, "no legal_name key falls back to the org name")
	assert.Equal(t, "", id.TaxID)
	assert.Equal(t, "", id.Address)
	assert.Equal(t, primaryColorOptions[0], id.PrimaryColor)
	assert.Equal(t, primaryColorOptions, id.PrimaryColorOptions)
	assert.Equal(t, authapi.CompanySignature{}, id.Signature)
	assert.Nil(t, id.LetterheadLogoURL)
}

// TestIdentityMappingFull: every branding key and the cnpj column map
// onto the contract — legal_name beats the org name, the logo URL rides
// out verbatim.
func TestIdentityMappingFull(t *testing.T) {
	branding := `{
		"legal_name": "Acme Carga Ltda",
		"address": "Av. Paulista, 1000 · São Paulo/SP",
		"primary_color": "#2563eb",
		"signature": {"title": "Acme Carga Ltda — Comex", "details": "SP · Brasil"},
		"letterhead_logo_url": "data:image/png;base64,AAAA"
	}`
	id, err := identityFixture("Acme Carga", "12345678000190", branding).identity()
	require.NoError(t, err)
	assert.Equal(t, "Acme Carga Ltda", id.LegalName)
	assert.Equal(t, "12.345.678/0001-90", id.TaxID)
	assert.Equal(t, "Av. Paulista, 1000 · São Paulo/SP", id.Address)
	assert.Equal(t, "#2563eb", id.PrimaryColor)
	assert.Equal(t, "Acme Carga Ltda — Comex", id.Signature.Title)
	assert.Equal(t, "SP · Brasil", id.Signature.Details)
	require.NotNil(t, id.LetterheadLogoURL)
	assert.Equal(t, "data:image/png;base64,AAAA", *id.LetterheadLogoURL)
}

// TestIdentityMappingDrift: a malformed stored color falls back to the
// palette default, a non-object signature reads as absent and a missing
// org row is loud drift — never a zero org.
func TestIdentityMappingDrift(t *testing.T) {
	id, err := identityFixture("Acme", "", `{"primary_color":"red","signature":"flat","letterhead_logo_url":""}`).identity()
	require.NoError(t, err)
	assert.Equal(t, primaryColorOptions[0], id.PrimaryColor)
	assert.Equal(t, authapi.CompanySignature{}, id.Signature)
	assert.Nil(t, id.LetterheadLogoURL, "an empty stored logo serves null")

	_, err = identityRow{}.identity()
	assert.Error(t, err, "the all-NULL composite inside a tenant tx is drift")

	_, err = identityFixture("Acme", "", `[1,2]`).identity()
	assert.Error(t, err, "a non-object branding blob is drift, not an empty map")
}

// TestFormatCNPJ: the stored digits render formatted; anything not 14
// digits collapses to "" rather than break the schema's shape.
func TestFormatCNPJ(t *testing.T) {
	assert.Equal(t, "12.345.678/0001-90", formatCNPJ("12345678000190"))
	assert.Equal(t, "", formatCNPJ(""))
	assert.Equal(t, "", formatCNPJ("123"))
	assert.Equal(t, "", formatCNPJ("1234567800019X"))
	assert.Equal(t, "", formatCNPJ("123456780001901234"), "overrun digits are not a CNPJ")
}

// TestBuildIdentityPatch: the contract's per-field rules — trimmed
// non-empty strings, formatted CNPJ into digits, palette-bound color,
// non-empty signature title — and minProperties 1 on the whole body.
func TestBuildIdentityPatch(t *testing.T) {
	str := func(s string) *string { return &s }
	cases := []struct {
		name string
		body *authapi.UpdateCompanyIdentityRequest
		ok   bool
		want identityPatch
	}{
		{"nil body", nil, false, identityPatch{}},
		{"empty patch", &authapi.UpdateCompanyIdentityRequest{}, false, identityPatch{}},
		{"legalName", &authapi.UpdateCompanyIdentityRequest{LegalName: str("  Acme Ltda  ")}, true,
			identityPatch{legalName: str("Acme Ltda")}},
		{"legalName blank", &authapi.UpdateCompanyIdentityRequest{LegalName: str("   ")}, false, identityPatch{}},
		{"taxId formatted", &authapi.UpdateCompanyIdentityRequest{TaxID: str("12.345.678/0001-90")}, true,
			identityPatch{cnpj: str("12345678000190")}},
		{"taxId digits only", &authapi.UpdateCompanyIdentityRequest{TaxID: str("12345678000190")}, false, identityPatch{}},
		{"taxId bad shape", &authapi.UpdateCompanyIdentityRequest{TaxID: str("12.345.678/0001-9X")}, false, identityPatch{}},
		{"address", &authapi.UpdateCompanyIdentityRequest{Address: str("Av. X, 1")}, true,
			identityPatch{address: str("Av. X, 1")}},
		{"address blank", &authapi.UpdateCompanyIdentityRequest{Address: str("")}, false, identityPatch{}},
		{"color in palette", &authapi.UpdateCompanyIdentityRequest{PrimaryColor: str("#2563eb")}, true,
			identityPatch{primaryColor: str("#2563eb")}},
		{"color off palette", &authapi.UpdateCompanyIdentityRequest{PrimaryColor: str("#0f172b")}, false, identityPatch{}},
		{"color uppercase", &authapi.UpdateCompanyIdentityRequest{PrimaryColor: str("#2563EB")}, false, identityPatch{}},
		{"signature", &authapi.UpdateCompanyIdentityRequest{
			Signature: &authapi.CompanySignature{Title: " T ", Details: "d"}}, true,
			identityPatch{sigTitle: str("T"), sigDetails: str("d")}},
		{"signature empty details ok", &authapi.UpdateCompanyIdentityRequest{
			Signature: &authapi.CompanySignature{Title: "T", Details: ""}}, true,
			identityPatch{sigTitle: str("T"), sigDetails: str("")}},
		{"signature blank title", &authapi.UpdateCompanyIdentityRequest{
			Signature: &authapi.CompanySignature{Title: " ", Details: "d"}}, false, identityPatch{}},
		{"multi field", &authapi.UpdateCompanyIdentityRequest{
			LegalName: str("L"), PrimaryColor: str("#0d9488"),
			Signature: &authapi.CompanySignature{Title: "T", Details: "D"}}, true,
			identityPatch{legalName: str("L"), primaryColor: str("#0d9488"),
				sigTitle: str("T"), sigDetails: str("D")}},
	}
	for _, c := range cases {
		got, ok := buildIdentityPatch(c.body)
		assert.Equal(t, c.ok, ok, c.name)
		if c.ok {
			assert.Equal(t, c.want, got, c.name)
		}
	}
}

// logoFixture is a real PNG/JPEG header for the sniff path — the byte
// signature DetectContentType reads.
var (
	pngBytes  = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	jpegBytes = append([]byte("\xFF\xD8\xFF\xE0"), make([]byte, 64)...)
	svgBytes  = []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"></svg>`)
)

// multipartLogo builds a real *multipart.Reader with one named file
// part — the same shape the strict binder hands req.Body.
func multipartLogo(t *testing.T, field, filename, contentType string, body []byte) *multipart.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name=%q; filename=%q`, field, filename))
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	part, err := w.CreatePart(h)
	require.NoError(t, err)
	_, err = part.Write(body)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return multipart.NewReader(&buf, w.Boundary())
}

// TestReadLogoFile: the contract's upload rules — declared raster types
// must sniff-match, SVG needs its element, octet-stream lets the bytes
// decide (rasters only), the 2 MB cap holds, and a body without 'file'
// rejects.
func TestReadLogoFile(t *testing.T) {
	body, ct, err := readLogoFile(multipartLogo(t, "file", "logo.png", logoPNG, pngBytes))
	require.NoError(t, err)
	assert.Equal(t, logoPNG, ct)
	assert.Equal(t, pngBytes, body)

	_, ct, err = readLogoFile(multipartLogo(t, "file", "logo.jpg", logoJPEG, jpegBytes))
	require.NoError(t, err)
	assert.Equal(t, logoJPEG, ct)

	_, ct, err = readLogoFile(multipartLogo(t, "file", "logo.svg", logoSVG, svgBytes))
	require.NoError(t, err)
	assert.Equal(t, logoSVG, ct)

	_, _, err = readLogoFile(multipartLogo(t, "file", "logo.svg", logoSVG, []byte("just text")))
	assert.ErrorIs(t, err, errLogoType, "an svg declaration without the element")

	_, _, err = readLogoFile(multipartLogo(t, "file", "logo.gif", "image/gif", pngBytes))
	assert.ErrorIs(t, err, errLogoType)

	// A renamed binary cannot ride an image header in.
	_, _, err = readLogoFile(multipartLogo(t, "file", "logo.png", logoPNG, []byte("<html>x</html>")))
	assert.ErrorIs(t, err, errLogoType, "declared png with non-png bytes")

	// Missing declaration: the bytes decide — rasters pass, svg does not.
	_, ct, err = readLogoFile(multipartLogo(t, "file", "logo.png", "", pngBytes))
	require.NoError(t, err)
	assert.Equal(t, logoPNG, ct, "sniffed png with no declared type")

	_, _, err = readLogoFile(multipartLogo(t, "file", "logo.svg", "", svgBytes))
	assert.ErrorIs(t, err, errLogoType, "svg needs its declared type, never a sniff guess")

	// The 2 MB cap rejects before the type check can matter.
	_, _, err = readLogoFile(multipartLogo(t, "file", "big.png", logoPNG,
		append(bytes.Clone(pngBytes), make([]byte, maxLetterheadLogoBytes)...)))
	assert.ErrorIs(t, err, errLogoTooLarge)

	// A body with no 'file' part is missing, not a type error.
	_, _, err = readLogoFile(multipartLogo(t, "other", "x.txt", "text/plain", []byte("hi")))
	assert.ErrorIs(t, err, errLogoMissing)
}

// identityTx is the minimal pgx.Tx double: QueryRow answers through the
// test's switch, everything else fails loudly — the SQL text and arg
// order are the contract under test.
type identityTx struct {
	t        *testing.T
	queryRow func(sql string, args []any) pgx.Row
}

var _ pgx.Tx = (*identityTx)(nil)

func (tx *identityTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return tx.queryRow(sql, args)
}

func (tx *identityTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	tx.t.Fatal("identityTx.Query: not on the identity path")
	return nil, nil
}
func (tx *identityTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	tx.t.Fatal("identityTx.Exec: not on the identity path")
	return pgconn.CommandTag{}, nil
}
func (tx *identityTx) Begin(context.Context) (pgx.Tx, error) {
	tx.t.Fatal("identityTx.Begin: nested tenant txs are forbidden")
	return nil, nil
}
func (tx *identityTx) Commit(context.Context) error { tx.t.Fatal("identityTx.Commit"); return nil }
func (tx *identityTx) Rollback(context.Context) error {
	tx.t.Fatal("identityTx.Rollback")
	return nil
}
func (tx *identityTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	tx.t.Fatal("identityTx.CopyFrom")
	return 0, nil
}
func (tx *identityTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	tx.t.Fatal("identityTx.SendBatch")
	return nil
}
func (tx *identityTx) LargeObjects() pgx.LargeObjects {
	tx.t.Fatal("identityTx.LargeObjects")
	return pgx.LargeObjects{}
}
func (tx *identityTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	tx.t.Fatal("identityTx.Prepare")
	return nil, nil
}
func (tx *identityTx) Conn() *pgx.Conn { tx.t.Fatal("identityTx.Conn"); return nil }

// identityStubRow is the single-row answer: dest positions match the
// SQL's select order.
type identityStubRow struct{ scan func(dest ...any) error }

func (r identityStubRow) Scan(dest ...any) error { return r.scan(dest...) }

// TestLoadIdentitySelect: the read runs the SECURITY DEFINER accessor
// and maps its row — proven end to end on the fake tx.
func TestLoadIdentitySelect(t *testing.T) {
	orgID, name, cnpj := uuid.New(), "Acme", "12345678000190"
	tx := &identityTx{t: t, queryRow: func(sql string, args []any) pgx.Row {
		require.Contains(t, sql, "app.get_current_organization()")
		require.Empty(t, args, "the accessor scopes on the tenant GUC — no args")
		return identityStubRow{scan: func(dest ...any) error {
			*(dest[0].(**uuid.UUID)) = &orgID
			*(dest[1].(**string)) = &name
			*(dest[2].(**string)) = &cnpj
			*(dest[3].(*json.RawMessage)) = json.RawMessage(`{"primary_color":"#171717"}`)
			return nil
		}}
	}}
	id, err := loadIdentity(context.Background(), tx)
	require.NoError(t, err)
	assert.Equal(t, "Acme", id.LegalName)
	assert.Equal(t, "12.345.678/0001-90", id.TaxID)
	assert.Equal(t, "#171717", id.PrimaryColor)
}

// TestPatchOrganizationIdentitySQL: the write calls the proposed
// accessor with one arg per field — nil rides as SQL NULL ("keep"), and
// a 23505 maps to the declared 400 path.
func TestPatchOrganizationIdentitySQL(t *testing.T) {
	str := func(s string) *string { return &s }
	var gotArgs []any
	tx := &identityTx{t: t, queryRow: func(sql string, args []any) pgx.Row {
		require.Contains(t, sql, "app.update_organization_identity($1, $2, $3, $4, $5, $6)")
		gotArgs = args
		return identityStubRow{scan: func(dest ...any) error {
			*(dest[0].(*int)) = 1
			return nil
		}}
	}}
	patch := identityPatch{legalName: str("L"), cnpj: str("12345678000190"),
		sigTitle: str("T"), sigDetails: str("")}
	require.NoError(t, patchOrganizationIdentity(context.Background(), tx, patch))
	require.Len(t, gotArgs, 6)
	assert.Equal(t, "L", *gotArgs[0].(*string))
	assert.Equal(t, "12345678000190", *gotArgs[1].(*string))
	assert.Nil(t, gotArgs[2], "absent address rides NULL — the function keeps the stored value")
	assert.Nil(t, gotArgs[3])
	assert.Equal(t, "T", *gotArgs[4].(*string))
	assert.Equal(t, "", *gotArgs[5].(*string))

	// A cnpj UNIQUE violation collapses to the sentinel the handler maps.
	tx.queryRow = func(string, []any) pgx.Row {
		return identityStubRow{scan: func(...any) error {
			return &pgconn.PgError{Code: "23505"}
		}}
	}
	err := patchOrganizationIdentity(context.Background(), tx, patch)
	assert.ErrorIs(t, err, errCNPJTaken)
}

// TestSetLetterheadLogoSQL: the same accessor writes and clears — the
// data URL in, NULL out.
func TestSetLetterheadLogoSQL(t *testing.T) {
	var gotArgs []any
	tx := &identityTx{t: t, queryRow: func(sql string, args []any) pgx.Row {
		require.Contains(t, sql, "app.set_organization_letterhead_logo($1)")
		gotArgs = args
		return identityStubRow{scan: func(dest ...any) error {
			*(dest[0].(*int)) = 1
			return nil
		}}
	}}
	url := "data:image/png;base64,QUJD"
	require.NoError(t, setLetterheadLogo(context.Background(), tx, &url))
	assert.Equal(t, url, *gotArgs[0].(*string))
	require.NoError(t, setLetterheadLogo(context.Background(), tx, nil))
	assert.Nil(t, gotArgs[0], "DELETE passes NULL — the function clears the key")
}

// ---------------------------------------------------------------------
// Real-Postgres proofs — skipped without POSTGRES_DSN, never faked.
// ---------------------------------------------------------------------

// uniqueCNPJ derives a deterministic 14-digit document id from the org
// uuid — cnpj is UNIQUE, so a literal would collide with the previous
// run's seed on the shared dev database.
func uniqueCNPJ(org uuid.UUID) string {
	var n uint64
	for _, b := range org[:7] {
		n = n<<8 | uint64(b)
	}
	return fmt.Sprintf("%014d", n%100_000_000_000_000)
}

// seedIdentityOrg registers an org through the migrator pool (qp_app
// cannot write Layer A — that is the point of the accessor family) and
// stamps cnpj/branding_json directly. cnpj "auto" derives a unique
// 14-digit value; "" seeds NULL. Returns (org, effective cnpj).
func seedIdentityOrg(t *testing.T, base, cnpj, branding string) (uuid.UUID, string) {
	t.Helper()
	org := uuid.New()
	testenv.SeedOrganization(t, org, base)
	if cnpj == "auto" {
		cnpj = uniqueCNPJ(org)
	}
	_, err := testenv.MigratorPool(t).Exec(context.Background(),
		`UPDATE app.organizations SET cnpj = NULLIF($2, ''), branding_json = $3::jsonb WHERE id = $1`,
		org, cnpj, branding)
	require.NoError(t, err)
	return org, cnpj
}

// TestLoadIdentityIntegration: the read fold end to end — the tenant tx
// scopes the accessor, the mapped contract matches what the seed wrote.
func TestLoadIdentityIntegration(t *testing.T) {
	db := testenv.Open(t)
	ctx := context.Background()
	org, cnpj := seedIdentityOrg(t, "identity-full", "auto",
		`{"legal_name":"Beta Ltda","address":"Rua B, 2","primary_color":"#0d9488",
		  "signature":{"title":"Beta — Comex","details":"SC · BR"},
		  "letterhead_logo_url":"data:image/png;base64,QUJD"}`)
	id := readIdentity(t, ctx, db, org)
	assert.Equal(t, "Beta Ltda", id.LegalName)
	assert.Equal(t, formatCNPJ(cnpj), id.TaxID)
	assert.Equal(t, "#0d9488", id.PrimaryColor)
	assert.Equal(t, "Beta — Comex", id.Signature.Title)
	require.NotNil(t, id.LetterheadLogoURL)
}

// TestLoadIdentityIsolation: two orgs read in sequence on the pooled
// runner — A's branding must never bleed into B's answer.
func TestLoadIdentityIsolation(t *testing.T) {
	db := testenv.Open(t)
	ctx := context.Background()
	orgA, _ := seedIdentityOrg(t, "identity-a", "auto",
		`{"legal_name":"Org A Ltda","primary_color":"#2563eb"}`)
	orgB, _ := seedIdentityOrg(t, "identity-b", "", `{}`)

	a, b := readIdentity(t, ctx, db, orgA), readIdentity(t, ctx, db, orgB)
	assert.Equal(t, "Org A Ltda", a.LegalName)
	assert.Equal(t, primaryColorOptions[0], b.PrimaryColor, "B sees defaults, not A's color")
	assert.Equal(t, "", b.TaxID)
	assert.Nil(t, b.LetterheadLogoURL)
}

// requireOrgWriter skips when the proposed write accessor is absent —
// the gate that turns these into live proofs the moment the migration
// lands, instead of a stub asserting the blocker exists.
func requireOrgWriter(t *testing.T, ctx context.Context, db *tenantdb.DB, org uuid.UUID, signature string) {
	t.Helper()
	var sig *string
	require.NoError(t, db.InTenantReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT to_regprocedure($1)::text`, signature).Scan(&sig)
	}))
	if sig == nil {
		t.Skipf("pending org-identity writer migration: %s", signature)
	}
}

// TestUpdateOrganizationIdentityIntegration: PATCH semantics end to end
// — a full patch writes every field, a partial patch preserves the rest,
// and a cnpj collision answers the conflict sentinel.
func TestUpdateOrganizationIdentityIntegration(t *testing.T) {
	db := testenv.Open(t)
	ctx := context.Background()
	org, cnpj := seedIdentityOrg(t, "identity-patch", "auto",
		`{"address":"old","primary_color":"#0f172a"}`)
	requireOrgWriter(t, ctx, db, org,
		"app.update_organization_identity(text,text,text,text,text,text)")

	str := func(s string) *string { return &s }
	require.NoError(t, db.InTenantTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		return patchOrganizationIdentity(ctx, tx, identityPatch{
			legalName: str("Patch Ltda"), primaryColor: str("#171717"),
			sigTitle: str("Sig"), sigDetails: str("D"),
		})
	}))
	id := readIdentity(t, ctx, db, org)
	assert.Equal(t, "Patch Ltda", id.LegalName)
	assert.Equal(t, "#171717", id.PrimaryColor)
	assert.Equal(t, "Sig", id.Signature.Title)
	assert.Equal(t, "old", id.Address, "an absent field keeps the stored value")
	assert.Equal(t, formatCNPJ(cnpj), id.TaxID)

	// A cnpj taken by another org answers the conflict sentinel.
	other, _ := seedIdentityOrg(t, "identity-patch-b", "auto", `{}`)
	err := db.InTenantTx(ctx, other, func(ctx context.Context, tx pgx.Tx) error {
		return patchOrganizationIdentity(ctx, tx, identityPatch{cnpj: str(cnpj)})
	})
	assert.ErrorIs(t, err, errCNPJTaken)
}

// TestSetLetterheadLogoIntegration: PUT sets the data URL; DELETE's NULL
// clears the key — read back through the same mapper.
func TestSetLetterheadLogoIntegration(t *testing.T) {
	db := testenv.Open(t)
	ctx := context.Background()
	org, _ := seedIdentityOrg(t, "identity-logo", "", `{}`)
	requireOrgWriter(t, ctx, db, org, "app.set_organization_letterhead_logo(text)")

	url := "data:image/png;base64,QUJD"
	require.NoError(t, db.InTenantTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		return setLetterheadLogo(ctx, tx, &url)
	}))
	assert.Equal(t, url, *readIdentity(t, ctx, db, org).LetterheadLogoURL)

	require.NoError(t, db.InTenantTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		return setLetterheadLogo(ctx, tx, nil)
	}))
	assert.Nil(t, readIdentity(t, ctx, db, org).LetterheadLogoURL)
}

// readIdentity is the shared tenant-tx read the integration proofs use.
func readIdentity(t *testing.T, ctx context.Context, db *tenantdb.DB, org uuid.UUID) authapi.CompanyIdentity {
	t.Helper()
	var id authapi.CompanyIdentity
	require.NoError(t, db.InTenantReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = loadIdentity(ctx, tx)
		return err
	}))
	return id
}
