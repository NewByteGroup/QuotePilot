package quotes_test

// Real-Postgres integration tests for POST /quotes/{id}/reject (issue
// #123): the endpoint runs inside InTenantTx under the real role model,
// so only the qp_app pool proves the RLS scope, the FOR UPDATE stamp,
// the trio columns and the quote.rejected audit row. Mounted like
// cmd/server mounts it — Authenticate + ResolveTenant +
// RequireRole(OWNER, PRICING_ANALYST) around the strict surface (ADMIN is
// deliberately out of the rejection set).

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/quotes"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// rejectRig mounts the strict surface behind the production reject chain
// — Correlation/CheckOrigin sit outside it in cmd/server and are
// irrelevant here.
type rejectRig struct {
	handler http.Handler
	cfg     *platform.Config
	db      *tenantdb.DB
}

// newRejectRig builds the whole chain: auth.NewServer (which routes the
// reject path through the same Quotes delegate approve uses) behind the
// three middlewares, with the decision's narrower role set. The River
// client is insert-only and must never see a job — rejection enqueues
// nothing.
func newRejectRig(t *testing.T, db *tenantdb.DB) *rejectRig {
	t.Helper()
	cfg := approveConfig()
	store := platform.NewStore(db.Pool())
	inserter, err := river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{Schema: "river"})
	require.NoError(t, err)
	endpoints := auth.NewEndpoints(cfg, store, store.InStorePgxTx, db,
		func(context.Context, pgx.Tx, uuid.UUID) error {
			t.Fatal("reject never stages mail")
			return nil
		},
		platform.NewLimiter(platform.LoginIPCapacity, platform.LimitWindow, time.Now),
		platform.NewLimiter(platform.LoginEmailCapacity, platform.LimitWindow, time.Now),
		time.Now)
	endpoints.Quotes = quotes.NewEndpoints(db, inserter)
	server := platform.Authenticate(cfg)(
		platform.ResolveTenant(store)(
			platform.RequireRole(platform.RoleOwner, platform.RolePricingAnalyst)(
				auth.NewServer(endpoints))))
	return &rejectRig{handler: server, cfg: cfg, db: db}
}

// postReject fires the request the web app sends: cookie + tenant header
// + the reason body. body == nil sends no JSON payload at all.
func (r *rejectRig) postReject(t *testing.T, userID, orgID, quoteID uuid.UUID, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := r.cfg.SignAccess(userID, uuid.New(), time.Now())
	require.NoError(t, err)
	var payload []byte
	if body != nil {
		payload, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(http.MethodPost, "/quotes/"+quoteID.String()+"/reject", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "qp_access", Value: raw})
	req.Header.Set("X-Organization-Id", orgID.String())
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	return rec
}

func rejectBody(reason string) map[string]any {
	return map[string]any{"reason": reason}
}

// stampApproved marks the seeded version as approved-but-unsent — the
// DRAFT shape an enqueued send leaves before the worker flips it.
func stampApproved(t *testing.T, db *tenantdb.DB, org, quote, user uuid.UUID) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE app.quotes
			SET approved_at = now(), approved_by_user_id = $2, approved_via = 'api'
			WHERE id = $1`, quote, user)
		return err
	}))
}

// rejectColumns reads back the rejection stamp inside the tenant tx.
type rejectColumns struct {
	Status     string
	RejectedAt *time.Time
	RejectedBy *uuid.UUID
	Reason     *string
}

func loadReject(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) rejectColumns {
	t.Helper()
	var q rejectColumns
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT status::text, rejected_at, rejected_by_user_id, rejection_reason
			FROM app.quotes WHERE id = $1`, quote).
			Scan(&q.Status, &q.RejectedAt, &q.RejectedBy, &q.Reason)
	}))
	return q
}

// rfqPark reads the parent RFQ's status and review_reason — rejection
// parks it NEEDS_REVIEW/QUOTE_REJECTED so the reprocess gate admits the
// re-quote path (spec Reprocess: NEEDS_REVIEW is the reprocessable park).
func rfqPark(t *testing.T, db *tenantdb.DB, org, rfq uuid.UUID) (status, reason string) {
	t.Helper()
	var r *string
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT status::text, review_reason FROM app.rfq_requests WHERE id = $1`, rfq).Scan(&status, &r)
	}))
	if r != nil {
		reason = *r
	}
	return status, reason
}

// TestRejectHappyPath is the issue-#123 sequence end to end: one tx
// flips the version REJECTED, stamps the trio, audits quote.rejected and
// parks the parent RFQ for repricing — no job enqueued.
func TestRejectHappyPath(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-happy")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RolePricingAnalyst)
	rfq := seedRfq(t, db, org)
	quote := seedQuote(t, db, org, rfq, "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))

	rec := rig.postReject(t, user, org, quote, rejectBody("buyer walked away"))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body authapi.RejectQuoteResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, quote.String(), body.ID)
	assert.Equal(t, authapi.REJECTED, body.Status)
	assert.Equal(t, user.String(), body.RejectedByUserID)
	assert.False(t, body.RejectedAt.IsZero())

	q := loadReject(t, db, org, quote)
	assert.Equal(t, "REJECTED", q.Status)
	require.NotNil(t, q.RejectedAt)
	require.NotNil(t, q.RejectedBy)
	assert.Equal(t, user, *q.RejectedBy)
	require.NotNil(t, q.Reason)
	assert.Equal(t, "buyer walked away", *q.Reason)

	n, meta := auditRows(t, db, org, "quote.rejected")
	assert.Equal(t, 1, n, "one quote.rejected audit row")
	assert.Equal(t, "buyer walked away", meta["reason"])
	assert.EqualValues(t, 1, meta["version"])

	assert.Equal(t, 0, sendJobs(t, db, quote), "rejection never enqueues the send job")
	status, reason := rfqPark(t, db, org, rfq)
	assert.Equal(t, "NEEDS_REVIEW", status, "rejection parks the RFQ for repricing")
	assert.Equal(t, "QUOTE_REJECTED", reason)
}

// TestRejectIdempotentPark: a re-reject is a no-op and must not re-park
// the RFQ — after a reprocess already minted the replacement DRAFT, a
// stray repeat of the old refusal leaves the RFQ alone.
func TestRejectIdempotentPark(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-park-idem")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	rfq := seedRfq(t, db, org)
	quote := seedQuote(t, db, org, rfq, "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))

	require.Equal(t, http.StatusOK, rig.postReject(t, user, org, quote, rejectBody("too high")).Code)
	// Simulate the reprocess the park enables: RFQ back to READY, the
	// rejected version still history. Inside the tenant tx — rfq_requests
	// is FORCE RLS, so a bare qp_migrator UPDATE matches zero rows.
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE app.rfq_requests SET status = 'READY', review_reason = NULL WHERE id = $1`, rfq)
		return err
	}))

	require.Equal(t, http.StatusOK, rig.postReject(t, user, org, quote, rejectBody("second thought")).Code,
		"re-reject no-ops on the stored stamp")
	status, reason := rfqPark(t, db, org, rfq)
	assert.Equal(t, "READY", status, "the no-op never re-parks the RFQ")
	assert.Equal(t, "", reason)
}

// TestRejectIdempotentNoOp: a re-reject of a REJECTED version returns the
// stored stamp byte-identically and writes no second row — approve's
// no-op philosophy applied to the refusal side.
func TestRejectIdempotentNoOp(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-idem")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote := seedQuote(t, db, org, seedRfq(t, db, org), "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))

	first := rig.postReject(t, user, org, quote, rejectBody("not competitive"))
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	second := rig.postReject(t, user, org, quote, rejectBody("changed my mind"))
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	assert.Equal(t, first.Body.String(), second.Body.String(),
		"re-reject returns the stored stamp — the second reason never lands")

	q := loadReject(t, db, org, quote)
	require.NotNil(t, q.Reason)
	assert.Equal(t, "not competitive", *q.Reason, "the no-op keeps the first reason")
	n, _ := auditRows(t, db, org, "quote.rejected")
	assert.Equal(t, 1, n, "the no-op writes no second audit row")
	assert.Equal(t, 0, sendJobs(t, db, quote))
}

// TestRejectRetiredRefused: a SUPERSEDED version is a hard 409 — rejection
// acts on the current version only.
func TestRejectRetiredRefused(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-sup")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote := seedQuote(t, db, org, seedRfq(t, db, org), "SUPERSEDED", pricingJSON(t, 100, 115), renderedKey(org))

	rec := rig.postReject(t, user, org, quote, rejectBody("too late"))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"quote_superseded","message":"this quote version was superseded — act on the latest version"}`, rec.Body.String())

	q := loadReject(t, db, org, quote)
	assert.Equal(t, "SUPERSEDED", q.Status)
	assert.Nil(t, q.RejectedAt, "a refused reject writes nothing")
}

// TestRejectNotDraftRefused: an approved-but-unsent DRAFT and an
// APPROVED_SENT version are both outside the eligible set — 409
// quote_not_draft each (the eligible state is the unapproved DRAFT only).
func TestRejectNotDraftRefused(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-notdraft")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RolePricingAnalyst)
	rfq := seedRfq(t, db, org)

	approved := seedQuote(t, db, org, rfq, "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))
	stampApproved(t, db, org, approved, user)
	rec := rig.postReject(t, user, org, approved, rejectBody("too late"))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"quote_not_draft","message":"this quote version is not an unapproved draft — rejected, approved and sent versions are read-only history"}`, rec.Body.String())

	// A second RFQ: quote versions are unique per (org, rfq, version).
	sent := seedQuote(t, db, org, seedRfq(t, db, org), "APPROVED_SENT", pricingJSON(t, 100, 115), renderedKey(org))
	rec = rig.postReject(t, user, org, sent, rejectBody("too late"))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

	n, _ := auditRows(t, db, org, "quote.rejected")
	assert.Equal(t, 0, n, "refusals write no rejection audit")
}

// TestRejectUnknownAndCrossTenant404 proves the two 404 cases: an id no
// tenant owns and an id another tenant owns both answer the uniform
// not_found — RLS makes the cross-tenant row invisible to the FOR UPDATE.
func TestRejectUnknownAndCrossTenant404(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	orgA, orgB := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, orgA, "reject-404a")
	testenv.SeedOrganization(t, orgB, "reject-404b")
	user := seedUser(t)
	seedMembership(t, orgB, user, platform.RoleOwner)
	foreignQuote := seedQuote(t, db, orgA, seedRfq(t, db, orgA), "DRAFT", pricingJSON(t, 100, 115), renderedKey(orgA))

	rec := rig.postReject(t, user, orgB, uuid.New(), rejectBody("gone"))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"not_found","message":"the requested resource does not exist"}`, rec.Body.String())

	rec = rig.postReject(t, user, orgB, foreignQuote, rejectBody("gone"))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String(),
		"cross-tenant quote ids are invisible — the same uniform 404")

	q := loadReject(t, db, orgA, foreignQuote)
	assert.Equal(t, "DRAFT", q.Status, "a 404 never stamps")
}

// TestRejectRoleMatrix covers the decision's role set: OWNER and
// PRICING_ANALYST may reject; ADMIN — allowed to approve — gets the
// RequireRole 403.
func TestRejectRoleMatrix(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	for _, tc := range []struct {
		role string
		want int
	}{
		{platform.RoleOwner, http.StatusOK},
		{platform.RolePricingAnalyst, http.StatusOK},
		{platform.RoleAdmin, http.StatusForbidden},
	} {
		t.Run(tc.role, func(t *testing.T) {
			org := uuid.New()
			testenv.SeedOrganization(t, org, "reject-role-"+strings.ToLower(tc.role))
			user := seedUser(t)
			seedMembership(t, org, user, tc.role)
			quote := seedQuote(t, db, org, seedRfq(t, db, org), "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))
			rec := rig.postReject(t, user, org, quote, rejectBody("no deal"))
			assert.Equal(t, tc.want, rec.Code, "%s reject: %s", tc.role, rec.Body.String())
		})
	}
}

// TestRejectReasonValidation: the free-text reason is required and
// bounded — absent, empty, whitespace-only and oversized bodies all
// answer the same 422 validation_failed, and a malformed JSON body keeps
// the uniform 400.
func TestRejectReasonValidation(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-valid")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote := seedQuote(t, db, org, seedRfq(t, db, org), "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))

	for _, tc := range []struct {
		name string
		body any
	}{
		{"empty reason", rejectBody("")},
		{"whitespace reason", rejectBody("   \n\t  ")},
		{"oversized reason", rejectBody(strings.Repeat("x", 2001))},
		{"missing reason", map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := rig.postReject(t, user, org, quote, tc.body)
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"validation_failed","message":"the request failed validation — check the submitted fields"}`, rec.Body.String())
		})
	}

	// No body at all is the binder's malformed 400, not semantic 422 —
	// requestBody is required, so an absent payload is bad_request.
	rec := rig.postReject(t, user, org, quote, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	// Malformed JSON dies at the binder as the uniform 400.
	raw, err := rig.cfg.SignAccess(user, uuid.New(), time.Now())
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/quotes/"+quote.String()+"/reject",
		strings.NewReader(`{"reason":`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "qp_access", Value: raw})
	req.Header.Set("X-Organization-Id", org.String())
	rec = httptest.NewRecorder()
	rig.handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	q := loadReject(t, db, org, quote)
	assert.Equal(t, "DRAFT", q.Status, "validation failures never stamp")
}

// TestRejectUnauthenticated: no qp_access cookie → the middleware's 401
// before any tenant work; a memberless user → ResolveTenant's 404.
func TestRejectUnauthenticated(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-unauth")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote := seedQuote(t, db, org, seedRfq(t, db, org), "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))

	req := httptest.NewRequest(http.MethodPost, "/quotes/"+quote.String()+"/reject",
		strings.NewReader(`{"reason":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Organization-Id", org.String())
	rec := httptest.NewRecorder()
	rig.handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	stranger := seedUser(t)
	rec = rig.postReject(t, stranger, org, quote, rejectBody("x"))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	q := loadReject(t, db, org, quote)
	assert.Nil(t, q.RejectedAt)
}
