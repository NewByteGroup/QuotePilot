package webapi

// Real-Postgres proofs for the /v1/pricing-rules surface, driven through
// the same middleware chain cmd/server mounts — Authenticate →
// ResolveTenantDefault → the strict server — so membership, RLS and the
// tenant write tx are the live behavior (AGENTS.md: no mocked database
// for tenant proofs).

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
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// ---------------------------------------------------------------------------
// Real-Postgres proofs — skipped without POSTGRES_DSN
// ---------------------------------------------------------------------------

// pricingRig mounts the three routes on the production middleware chain.
type pricingRig struct {
	mux *http.ServeMux
	db  *tenantdb.DB
	cfg *platform.Config
}

func newPricingRig(t *testing.T) *pricingRig {
	t.Helper()
	db := testenv.Open(t)
	store := platform.NewStore(db.Pool())
	cfg := &platform.Config{
		WebURL:       "https://web.test",
		JWTKeys:      map[string]string{"k1": strings.Repeat("s", 32)},
		ActiveKID:    "k1",
		AccessTTL:    15 * time.Minute,
		RefreshTTL:   30 * 24 * time.Hour,
		LoginTTL:     15 * time.Minute,
		CookieSecure: true,
	}
	endpoints := auth.NewEndpoints(cfg, store, store.InStorePgxTx, db,
		func(context.Context, pgx.Tx, uuid.UUID) error { return nil },
		platform.NewLimiter(30, time.Hour, time.Now),
		platform.NewLimiter(5, time.Hour, time.Now),
		time.Now)
	endpoints.Web = NewEndpoints(db, store, nil, cfg, time.Now)
	srv := auth.NewServer(endpoints)
	guard := func(h http.Handler) http.Handler {
		return platform.Authenticate(cfg)(platform.ResolveTenantDefault(store)(h))
	}
	mux := http.NewServeMux()
	mux.Handle("GET /v1/pricing-rules", guard(srv))
	mux.Handle("POST /v1/pricing-rules/route-margins", guard(srv))
	mux.Handle("PATCH /v1/pricing-rules/automations/{automationKey}", guard(srv))
	return &pricingRig{mux: mux, db: db, cfg: cfg}
}

// do serves one request: a non-nil uid mints a real qp_access cookie;
// orgHeader carries the X-Organization-Id tenant transport.
func (r *pricingRig) do(t *testing.T, method, path, body string, uid uuid.UUID, orgHeader string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if uid != uuid.Nil {
		raw, err := r.cfg.SignAccess(uid, uuid.New(), time.Now())
		require.NoError(t, err)
		req.AddCookie(&http.Cookie{Name: "qp_access", Value: raw})
	}
	if orgHeader != "" {
		req.Header.Set(platform.OrgHeader, orgHeader)
	}
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

// pricingMember seeds the org+user+membership trio every proof shares.
func pricingMember(t *testing.T, slug string) (*pricingRig, uuid.UUID, uuid.UUID) {
	t.Helper()
	r := newPricingRig(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, slug)
	email := slug + "-" + uuid.NewString()[:8] + "@test.dev"
	var uid uuid.UUID
	require.NoError(t, testenv.MigratorPool(t).QueryRow(context.Background(),
		`INSERT INTO app.users (email, full_name) VALUES ($1, $2) RETURNING id`,
		email, "Pricing Tester").Scan(&uid))
	_, err := testenv.MigratorPool(t).Exec(context.Background(),
		`INSERT INTO app.organization_memberships (organization_id, user_id, role, created_at)
		 VALUES ($1, $2, $3::app.membership_role, $4)`,
		org, uid, platform.RoleAdmin, time.Now())
	require.NoError(t, err)
	return r, org, uid
}

// seedCatchAllRule writes the org-global pricing_rules row inside the
// tenant tx — the same insert shape the inbox and detail suites use.
func seedCatchAllRule(t *testing.T, db *tenantdb.DB, org uuid.UUID, margin, spread, threshold, minMarkup, fees string) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.pricing_rules
				(organization_id, modal, default_target_margin, fx_safety_spread,
				 auto_approve_threshold, min_markup_usd, fixed_fees_json)
			VALUES ($1, 'ALL', $2, $3, $4, NULLIF($5, '')::numeric, $6::jsonb)`,
			org, margin, spread, threshold, minMarkup, fees)
		return err
	}))
}

// catchAllColumns reads back the stored automation/margin pair — the
// persistence assertions the PATCH/POST proofs make.
func catchAllColumns(t *testing.T, db *tenantdb.DB, org uuid.UUID) (threshold string, found bool) {
	t.Helper()
	err := db.InTenantReadTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		var th decimal.NullDecimal
		qerr := tx.QueryRow(ctx, `
			SELECT auto_approve_threshold FROM app.pricing_rules
			WHERE modal = 'ALL' AND origin_locode IS NULL AND dest_locode IS NULL`).Scan(&th)
		if qerr == pgx.ErrNoRows {
			return nil
		}
		require.NoError(t, qerr)
		if th.Valid {
			threshold = th.Decimal.String()
			found = true
		}
		return nil
	})
	require.NoError(t, err)
	return threshold, found
}

func getRules(t *testing.T, r *pricingRig, uid, org uuid.UUID) authapi.PricingRules {
	t.Helper()
	rec := r.do(t, http.MethodGet, "/v1/pricing-rules", "", uid, org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var rules authapi.PricingRules
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&rules))
	return rules
}

// TestGetPricingRulesEndToEnd: catch-all columns → the parameter block,
// a dispatch-scoped fixed fee → dispatchFee, route rows → the margin
// table, and the threshold → the one stored automation.
func TestGetPricingRulesEndToEnd(t *testing.T) {
	r, org, uid := pricingMember(t, "pr-get")
	seedCatchAllRule(t, r.db, org, "0.1800", "0.0050", "0.95", "400.00",
		`[{"charge_code":"DESP","description":"Despacho","category":"CUSTOMS_DISPATCH","amount":"350.00","currency":"BRL"},
		  {"charge_code":"BOOK","description":"Booking","category":"INTL_FREIGHT","amount":"25","currency":"USD"}]`)
	require.NoError(t, r.db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.pricing_rules
				(organization_id, modal, default_target_margin, origin_locode, dest_locode, route_target_margin)
			VALUES ($1, 'ALL', 0.1800, 'CNSHA', 'BRSSZ', 0.1080),
			       ($1, 'ALL', 0.1700, 'KRPUS', 'BRPNG', NULL)`, org)
		return err
	}))

	rules := getRules(t, r, uid, org)
	assert.Equal(t, "18.00", rules.TargetMarginPercent)
	assert.Equal(t, "0.50", rules.FxSpreadPercent)
	assert.Equal(t, authapi.Money{Amount: "350", Currency: "BRL"}, rules.DispatchFee,
		"the CUSTOMS_DISPATCH-scoped fee, not the booking one")
	assert.Equal(t, authapi.Money{Amount: "400.00", Currency: "USD"}, rules.MinMarkupUsd)
	require.Len(t, rules.RouteMargins, 2)
	assert.Equal(t, authapi.Route{Origin: "CNSHA", Destination: "BRSSZ"}, rules.RouteMargins[0].Route)
	assert.Equal(t, "10.80", rules.RouteMargins[0].AppliedMarginPercent)
	assert.True(t, rules.RouteMargins[0].Customized)
	assert.Equal(t, "17.00", rules.RouteMargins[1].DefaultMarginPercent)
	assert.Equal(t, "17.00", rules.RouteMargins[1].AppliedMarginPercent,
		"NULL override inherits the row's route default")
	assert.False(t, rules.RouteMargins[1].Customized)
	require.Len(t, rules.Automations, 1)
	assert.Equal(t, "auto_approve_high_confidence", rules.Automations[0].Key)
	assert.True(t, rules.Automations[0].Enabled, "0.95 < 1.0 → enabled")
}

// TestGetPricingRulesEmptyOrg: an org with no rules row gets the honest
// zeros — never fabricated margins — and no automation to toggle.
func TestGetPricingRulesEmptyOrg(t *testing.T) {
	r, org, uid := pricingMember(t, "pr-empty")
	rules := getRules(t, r, uid, org)
	assert.Equal(t, "0.00", rules.TargetMarginPercent)
	assert.Equal(t, authapi.Money{Amount: "0.00", Currency: "BRL"}, rules.DispatchFee)
	assert.Equal(t, authapi.Money{Amount: "0.00", Currency: "USD"}, rules.MinMarkupUsd)
	assert.Equal(t, []authapi.RouteMargin{}, rules.RouteMargins)
	assert.Equal(t, []authapi.PricingAutomation{}, rules.Automations)
}

// TestGetPricingRulesTenantIsolation: org B's rules never surface under
// org A's tenant — RLS is the live boundary, not a WHERE clause.
func TestGetPricingRulesTenantIsolation(t *testing.T) {
	r, orgA, uid := pricingMember(t, "pr-iso")
	orgB := uuid.New()
	testenv.SeedOrganization(t, orgB, "pr-iso-b")
	seedCatchAllRule(t, r.db, orgB, "0.5500", "0.05", "0.5", "", "[]")

	rules := getRules(t, r, uid, orgA)
	assert.Equal(t, "0.00", rules.TargetMarginPercent, "org B's 55% margin must not leak")
}

// TestPricingRulesNoCookie: without qp_access the chain refuses before
// the handler — the middleware's uniform 401.
func TestPricingRulesNoCookie(t *testing.T) {
	r, _, _ := pricingMember(t, "pr-401")
	rec := r.do(t, http.MethodGet, "/v1/pricing-rules", "", uuid.Nil, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

// TestAddRouteMarginsEndToEnd: the POST upserts under the NULLS NOT
// DISTINCT key — a margin row and a null-margin row land, the same lane
// re-posted updates in place, and the 200 is the committed snapshot.
func TestAddRouteMarginsEndToEnd(t *testing.T) {
	r, org, uid := pricingMember(t, "pr-post")
	seedCatchAllRule(t, r.db, org, "0.1800", "0", "1.0", "", "[]")

	body := `{"routes":[
		{"route":{"origin":"CNSHA","destination":"BRSSZ"},"marginPercent":"10.8"},
		{"route":{"origin":"KRPUS","destination":"BRPNG"},"marginPercent":null}]}`
	rec := r.do(t, http.MethodPost, "/v1/pricing-rules/route-margins", body, uid, org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var rules authapi.PricingRules
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&rules))
	require.Len(t, rules.RouteMargins, 2)
	assert.Equal(t, "10.80", rules.RouteMargins[0].AppliedMarginPercent)
	assert.True(t, rules.RouteMargins[0].Customized)
	assert.Equal(t, "18.00", rules.RouteMargins[1].AppliedMarginPercent,
		"null percent inherits the route default")
	assert.False(t, rules.RouteMargins[1].Customized)

	// Re-posting the lane overrides it — one row, updated margin.
	rec = r.do(t, http.MethodPost, "/v1/pricing-rules/route-margins",
		`{"routes":[{"route":{"origin":"CNSHA","destination":"BRSSZ"},"marginPercent":"15.2"}]}`,
		uid, org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&rules))
	require.Len(t, rules.RouteMargins, 2, "the upsert must not duplicate the lane")
	assert.Equal(t, "15.20", rules.RouteMargins[0].AppliedMarginPercent)
}

// TestAddRouteMarginsValidation: the contract-declared 400 — the only
// refusal the operation carries — covers every rejected shape.
func TestAddRouteMarginsValidation(t *testing.T) {
	r, org, uid := pricingMember(t, "pr-400")
	seedCatchAllRule(t, r.db, org, "0.1800", "0", "1.0", "", "[]")

	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty routes", `{"routes":[]}`},
		{"lowercase locode", `{"routes":[{"route":{"origin":"cnsha","destination":"BRSSZ"},"marginPercent":"10"}]}`},
		{"unparseable margin", `{"routes":[{"route":{"origin":"CNSHA","destination":"BRSSZ"},"marginPercent":"x"}]}`},
		{"negative margin", `{"routes":[{"route":{"origin":"CNSHA","destination":"BRSSZ"},"marginPercent":"-5"}]}`},
		{"over-100 margin", `{"routes":[{"route":{"origin":"CNSHA","destination":"BRSSZ"},"marginPercent":"150"}]}`},
		{"duplicate lane", `{"routes":[
			{"route":{"origin":"CNSHA","destination":"BRSSZ"},"marginPercent":"10"},
			{"route":{"origin":"CNSHA","destination":"BRSSZ"},"marginPercent":"12"}]}`},
	} {
		rec := r.do(t, http.MethodPost, "/v1/pricing-rules/route-margins", tc.body, uid, org.String())
		assert.Equal(t, http.StatusBadRequest, rec.Code, tc.name)
		assert.JSONEq(t, `{"error":"bad_request","message":"the request is malformed or invalid"}`,
			rec.Body.String(), tc.name)
	}

	// Nothing partial committed after the rejected batch.
	rules := getRules(t, r, uid, org)
	assert.Equal(t, []authapi.RouteMargin{}, rules.RouteMargins, "a refused write leaves no rows")
}

// TestAddRouteMarginsNoCatchAll: without the org-global row the write
// refuses — fabricating a margin would silently reprice every quote.
func TestAddRouteMarginsNoCatchAll(t *testing.T) {
	r, org, uid := pricingMember(t, "pr-norule")
	rec := r.do(t, http.MethodPost, "/v1/pricing-rules/route-margins",
		`{"routes":[{"route":{"origin":"CNSHA","destination":"BRSSZ"},"marginPercent":"10"}]}`,
		uid, org.String())
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// TestUpdatePricingAutomationEndToEnd: the toggle persists the
// threshold — enable writes the product's 0.95 bar, disable restores
// the never-approve 1.0 — and the 200 reports the stored state.
func TestUpdatePricingAutomationEndToEnd(t *testing.T) {
	r, org, uid := pricingMember(t, "pr-patch")
	seedCatchAllRule(t, r.db, org, "0.1800", "0", "1.0", "", "[]")

	rec := r.do(t, http.MethodPatch,
		"/v1/pricing-rules/automations/auto_approve_high_confidence",
		`{"enabled":true}`, uid, org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var a authapi.PricingAutomation
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&a))
	assert.Equal(t, "auto_approve_high_confidence", a.Key)
	assert.True(t, a.Enabled)
	assert.Equal(t, "Aprovar automaticamente se confiança ≥ 95%", a.Label)

	threshold, found := catchAllColumns(t, r.db, org)
	require.True(t, found)
	assert.Equal(t, "0.95", threshold, "enabled persists the 95% bar")
	assert.True(t, getRules(t, r, uid, org).Automations[0].Enabled)

	rec = r.do(t, http.MethodPatch,
		"/v1/pricing-rules/automations/auto_approve_high_confidence",
		`{"enabled":false}`, uid, org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&a))
	assert.False(t, a.Enabled)
	threshold, _ = catchAllColumns(t, r.db, org)
	assert.Equal(t, "1", threshold, "disabled restores the never-approve default")
}

// TestUpdatePricingAutomation404s: keys with no domain storage — and an
// org with no rules row at all — are the same not_found: the automation
// resource does not exist.
func TestUpdatePricingAutomation404s(t *testing.T) {
	r, org, uid := pricingMember(t, "pr-404")
	seedCatchAllRule(t, r.db, org, "0.1800", "0", "1.0", "", "[]")
	orgEmpty := uuid.New()
	testenv.SeedOrganization(t, orgEmpty, "pr-404-b")
	uid2, _ := uuid.New(), uuid.New()
	require.NoError(t, testenv.MigratorPool(t).QueryRow(context.Background(),
		`INSERT INTO app.users (email) VALUES ($1) RETURNING id`,
		"pr-404b-"+uuid.NewString()[:8]+"@test.dev").Scan(&uid2))
	_, err := testenv.MigratorPool(t).Exec(context.Background(),
		`INSERT INTO app.organization_memberships (organization_id, user_id, role, created_at)
		 VALUES ($1, $2, 'ADMIN'::app.membership_role, $3)`,
		orgEmpty, uid2, time.Now())
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		uid  uuid.UUID
		org  uuid.UUID
		key  string
	}{
		{"unknown key", uid, org, "made_up_toggle"},
		{"no rules row", uid2, orgEmpty, "auto_approve_high_confidence"},
	} {
		rec := r.do(t, http.MethodPatch,
			"/v1/pricing-rules/automations/"+tc.key, `{"enabled":true}`, tc.uid, tc.org.String())
		assert.Equal(t, http.StatusNotFound, rec.Code, tc.name)
		assert.JSONEq(t, `{"error":"not_found","message":"the requested resource does not exist"}`,
			rec.Body.String(), tc.name)
	}
}
