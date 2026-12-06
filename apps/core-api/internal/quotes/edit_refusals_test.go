// Refusal coverage of POST /quotes/{id}/edit (issue #122): retired
// statuses, the validation matrix, foreign/unknown line ids, roles and
// malformed bodies — split from edit_test.go under the 500-line rule.

package quotes_test

// Real-Postgres integration tests for POST /quotes/{id}/edit (issue
// #122): the endpoint writes a new version inside InTenantTx under the
// real role model, so only the qp_app pool proves the RLS scope, the
// FOR UPDATE lock, the version+1 insert, the copied line items with
// substituted sells, the supersede and the quote.edited audit row.
// Mounted like cmd/server mounts it — Authenticate + ResolveTenant +
// RequireRole(OWNER, PRICING_ANALYST) around the strict surface (ADMIN is
// deliberately out of the edit set, like reject).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// TestEditRetiredRefused: SUPERSEDED, approved-DRAFT, APPROVED_SENT and
// REJECTED versions all refuse — the eligible state is the live
// unapproved DRAFT only.
func TestEditRetiredRefused(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-retired")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RolePricingAnalyst)

	// SUPERSEDED answers its own 409 code.
	sup, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))
	setQuoteStatus(t, db, org, sup, "SUPERSEDED")
	rec := rig.postEdit(t, user, org, sup,
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"quote_superseded","message":"this quote version was superseded — act on the latest version"}`, rec.Body.String())

	// An approved-but-unsent DRAFT is spoken for by the send worker.
	approved, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))
	stampApproved(t, db, org, approved, user)
	rec = rig.postEdit(t, user, org, approved,
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"quote_not_draft","message":"this quote version is not an unapproved draft — rejected, approved and sent versions are read-only history"}`, rec.Body.String())

	// APPROVED_SENT is history.
	sent, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))
	setQuoteStatus(t, db, org, sent, "APPROVED_SENT")
	rec = rig.postEdit(t, user, org, sent,
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

	// REJECTED is terminal — the customer's path forward is a new
	// version, never an edit of the refused one.
	rejected, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))
	stampRejected(t, db, org, rejected, user)
	rec = rig.postEdit(t, user, org, rejected,
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

	n, _ := auditRows(t, db, org, "quote.edited")
	assert.Equal(t, 0, n, "refusals write no edit audit")
}

// TestEditValidationMatrix: every format-level refusal answers the same
// 422 validation_failed and writes nothing — duplicate ids, bad uuid
// shapes, non-decimal/negative/over-precision/over-ceiling amounts, an
// empty edits list and an oversized note.
func TestEditValidationMatrix(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-valid")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"empty edits", map[string]any{"edits": []any{}}},
		{"missing edits", map[string]any{"note": "x"}},
		{"duplicate line", editBody([]map[string]any{lineEdit(lineIDs[0], "1.00"), lineEdit(lineIDs[0], "2.00")}, "")},
		{"bad uuid", editBody([]map[string]any{{"line_item_id": "not-a-uuid", "amount": "1.00"}}, "")},
		{"negative amount", editBody([]map[string]any{lineEdit(lineIDs[0], "-5.00")}, "")},
		{"over-precision amount", editBody([]map[string]any{lineEdit(lineIDs[0], "1.234")}, "")},
		{"exponent amount", editBody([]map[string]any{lineEdit(lineIDs[0], "1e6")}, "")},
		{"non-numeric amount", editBody([]map[string]any{lineEdit(lineIDs[0], "lots")}, "")},
		{"empty amount", editBody([]map[string]any{lineEdit(lineIDs[0], "")}, "")},
		{"over-ceiling amount", editBody([]map[string]any{lineEdit(lineIDs[0], "1000000000000.00")}, "")},
		{"oversized note", editBody([]map[string]any{lineEdit(lineIDs[0], "1.00")}, strings.Repeat("x", 2001))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := rig.postEdit(t, user, org, quote, tc.body)
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"validation_failed","message":"the request failed validation — check the submitted fields"}`, rec.Body.String())
		})
	}

	// The version never moved — every refusal rolls back.
	fresh := loadEditQuote(t, db, org, quote)
	assert.Equal(t, "DRAFT", fresh.Status)
	assert.Equal(t, 1, fresh.Version)
	n, _ := auditRows(t, db, org, "quote.edited")
	assert.Equal(t, 0, n)
}

// TestEditForeignLineItem: a well-formed line_item_id the version does
// not carry — another quote's line or a minted id — fails the whole
// request 422: the edit is atomic, never partial.
func TestEditForeignLineItem(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-foreign")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))
	_, otherLines := seedEditQuote(t, db, org, seedRfq(t, db, org))

	for _, tc := range []struct {
		name   string
		lineID uuid.UUID
	}{
		{"sibling version's line", otherLines[0]},
		{"never-issued id", uuid.New()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The valid edit lands in the same request: nothing applies.
			rec := rig.postEdit(t, user, org, quote,
				editBody([]map[string]any{lineEdit(lineIDs[0], "1200.00"), lineEdit(tc.lineID, "1.00")}, ""))
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			fresh := loadEditQuote(t, db, org, quote)
			assert.Equal(t, "DRAFT", fresh.Status, "a refused edit never supersedes")
			assert.Equal(t, 1, fresh.Version)
		})
	}
}

// TestEditUnknownAndCrossTenant404 proves the two 404 cases: an id no
// tenant owns and an id another tenant owns both answer the uniform
// not_found — RLS makes the cross-tenant row invisible to the FOR UPDATE.
func TestEditUnknownAndCrossTenant404(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	orgA, orgB := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, orgA, "edit-404a")
	testenv.SeedOrganization(t, orgB, "edit-404b")
	user := seedUser(t)
	seedMembership(t, orgB, user, platform.RoleOwner)
	foreign, foreignLines := seedEditQuote(t, db, orgA, seedRfq(t, db, orgA))

	rec := rig.postEdit(t, user, orgB, uuid.New(),
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"not_found","message":"the requested resource does not exist"}`, rec.Body.String())

	rec = rig.postEdit(t, user, orgB, foreign,
		editBody([]map[string]any{lineEdit(foreignLines[0], "1.00")}, ""))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String(),
		"cross-tenant quote ids are invisible — the same uniform 404")

	q := loadEditQuote(t, db, orgA, foreign)
	assert.Equal(t, "DRAFT", q.Status, "a 404 never writes")
	assert.Equal(t, 1, q.Version)
}

// TestEditRoleMatrix covers the decision's role set: OWNER and
// PRICING_ANALYST may edit; ADMIN — allowed to approve — gets the
// RequireRole 403, like reject.
func TestEditRoleMatrix(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	for _, tc := range []struct {
		role string
		want int
	}{
		{platform.RoleOwner, http.StatusCreated},
		{platform.RolePricingAnalyst, http.StatusCreated},
		{platform.RoleAdmin, http.StatusForbidden},
	} {
		t.Run(tc.role, func(t *testing.T) {
			org := uuid.New()
			testenv.SeedOrganization(t, org, "edit-role-"+strings.ToLower(tc.role))
			user := seedUser(t)
			seedMembership(t, org, user, tc.role)
			quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))
			rec := rig.postEdit(t, user, org, quote,
				editBody([]map[string]any{lineEdit(lineIDs[0], "1300.00")}, ""))
			assert.Equal(t, tc.want, rec.Code, "%s edit: %s", tc.role, rec.Body.String())
		})
	}
}

// TestEditNoBodyAndMalformed: an absent payload is the binder's 400, not
// semantic 422 — requestBody is required; malformed JSON dies the same
// way.
func TestEditNoBodyAndMalformed(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-body")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))

	rec := rig.postEdit(t, user, org, quote, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	raw, err := rig.cfg.SignAccess(user, uuid.New(), time.Now())
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/quotes/"+quote.String()+"/edit",
		strings.NewReader(`{"edits":[`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "qp_access", Value: raw})
	req.Header.Set("X-Organization-Id", org.String())
	rec = httptest.NewRecorder()
	rig.handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// TestEditUnauthenticated: no qp_access cookie → the middleware's 401
// before any tenant work; a memberless user → ResolveTenant's 404.
func TestEditUnauthenticated(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-unauth")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))

	req := httptest.NewRequest(http.MethodPost, "/quotes/"+quote.String()+"/edit",
		strings.NewReader(`{"edits":[{"line_item_id":"`+lineIDs[0].String()+`","amount":"1.00"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Organization-Id", org.String())
	rec := httptest.NewRecorder()
	rig.handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	stranger := seedUser(t)
	rec = rig.postEdit(t, stranger, org, quote,
		editBody([]map[string]any{lineEdit(lineIDs[0], "1.00")}, ""))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	fresh := loadEditQuote(t, db, org, quote)
	assert.Equal(t, 1, fresh.Version, "an unauthorized edit writes nothing")
}

// TestEditLegacyEnvelopeRefused: envelope v1 drafts are immutable
// history. The pricing engine's typed refusal reaches the wire as the
// contract's validation_failed 422, and the transaction writes nothing —
// no supersede, no copied version, no audit, no render.
func TestEditLegacyEnvelopeRefused(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-legacy")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE app.quotes
			SET pricing_result_json = '{"status":"COMPLETE","lines":[{},{}],"total_cost_brl":"100","final_price_brl":"110"}'::jsonb
			WHERE id = $1`, quote)
		return err
	}))

	rec := rig.postEdit(t, user, org, quote,
		editBody([]map[string]any{lineEdit(lineIDs[0], "100.00")}, ""))
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"validation_failed","message":"this quote was priced under the legacy envelope and cannot be edited — reprocess the RFQ to create a USD-canonical version"}`, rec.Body.String())

	fresh := loadEditQuote(t, db, org, quote)
	assert.Equal(t, "DRAFT", fresh.Status, "the v1 version is left untouched for reprocessing")
	assert.Equal(t, 1, fresh.Version)
	n, _ := auditRows(t, db, org, "quote.edited")
	assert.Equal(t, 0, n, "a typed v1 refusal audits nothing")
	assert.Equal(t, 0, renderJobs(t, db, quote), "no replacement render is staged")
}

// TestEditEditedVersionEditableAgain: the new DRAFT version is itself
// editable — chained edits keep superseding the previous current
// version (the analyst iterating on a quote).
func TestEditEditedVersionEditableAgain(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-chain")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))

	first := rig.postEdit(t, user, org, quote,
		editBody([]map[string]any{lineEdit(lineIDs[0], "1200.00")}, ""))
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	var v2 authapi.EditQuoteResponse
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &v2))
	v2ID := uuid.MustParse(v2.ID)

	// The new version's line ids are fresh copies — resolve them, then
	// edit v2 itself.
	var v2Line uuid.UUID
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT id FROM app.quote_line_items WHERE quote_id = $1 AND sort_order = 0`, v2ID).Scan(&v2Line)
	}))
	second := rig.postEdit(t, user, org, v2ID,
		editBody([]map[string]any{lineEdit(v2Line, "1400.00")}, ""))
	require.Equal(t, http.StatusCreated, second.Code, second.Body.String())
	var v3 authapi.EditQuoteResponse
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &v3))
	assert.Equal(t, 3, v3.Version, "v2's edit mints v3")
	assert.NotEqual(t, v2.QuoteNumber, v3.QuoteNumber, "every version carries its own number")

	mid := loadEditQuote(t, db, org, v2ID)
	assert.Equal(t, "SUPERSEDED", mid.Status, "v2 retires when v3 lands")
	latest := loadEditQuote(t, db, org, uuid.MustParse(v3.ID))
	assert.Equal(t, "DRAFT", latest.Status)
	assert.Equal(t, "7800.00", latest.FinalPrice, "final BRL = 1400 x pinned 5 + 800")
	assert.Equal(t, "1560.00", latest.FinalUSD, "final USD = 1400 + 160")

	n, _ := auditRows(t, db, org, "quote.edited")
	assert.Equal(t, 2, n, "each edit audits")
}
