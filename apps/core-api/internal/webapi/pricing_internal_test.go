package webapi

// Tests for the /v1/pricing-rules surface: pure validation and mapper
// units that need no database, plus real-Postgres proofs driven through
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
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// ---------------------------------------------------------------------------
// Pure unit tests — no database
// ---------------------------------------------------------------------------

// TestPricingUnauthenticated: an org-less context — the fail-closed case
// of a mis-mounted route — answers each operation's declared 401 before
// any tenant access. The zero-value Endpoints is enough: the guard runs
// before e.runner is touched.
func TestPricingUnauthenticated(t *testing.T) {
	e := &Endpoints{}
	ctx := context.Background()

	get, err := e.GetPricingRules(ctx, authapi.GetPricingRulesRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.GetPricingRules401JSONResponse{}, get)

	post, err := e.AddRouteMargins(ctx, authapi.AddRouteMarginsRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.AddRouteMargins401JSONResponse{}, post)

	patch, err := e.UpdatePricingAutomation(ctx, authapi.UpdatePricingAutomationRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.UpdatePricingAutomation401JSONResponse{}, patch)
}

// TestParseRouteMargins pins the validation the generated binder cannot
// express: minItems 1, UnLocode shape, 0–100 percent, duplicate lanes.
func TestParseRouteMargins(t *testing.T) {
	pct := func(s string) *authapi.DecimalPercent { return &s }
	body := func(routes ...authapi.NewRouteMargin) *authapi.AddRouteMarginsRequest {
		return &authapi.AddRouteMarginsRequest{Routes: routes}
	}
	lane := func(o, d string, p *authapi.DecimalPercent) authapi.NewRouteMargin {
		return authapi.NewRouteMargin{Route: authapi.Route{Origin: o, Destination: d}, MarginPercent: p}
	}

	t.Run("rejects", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body *authapi.AddRouteMarginsRequest
		}{
			{"nil body", nil},
			{"empty routes", body()},
			{"bad origin", body(lane("brssz", "BRPNG", pct("12")))},
			{"short locode", body(lane("BRS", "BRPNG", pct("12")))},
			{"bad destination", body(lane("BRSSZ", "x", pct("12")))},
			{"unparseable margin", body(lane("CNSHA", "BRSSZ", pct("twelve")))},
			{"negative margin", body(lane("CNSHA", "BRSSZ", pct("-1")))},
			{"over 100 margin", body(lane("CNSHA", "BRSSZ", pct("100.01")))},
			{"duplicate lane", body(lane("CNSHA", "BRSSZ", pct("12")), lane("CNSHA", "BRSSZ", pct("9")))},
		} {
			_, ok := parseRouteMargins(tc.body)
			assert.False(t, ok, tc.name)
		}
	})

	t.Run("accepts", func(t *testing.T) {
		margins, ok := parseRouteMargins(body(
			lane("CNSHA", "BRSSZ", pct("12.5")),
			lane("KRPUS", "BRPNG", nil),
			lane("USMIA", "BRSSZ", pct("0")),
		))
		require.True(t, ok)
		require.Len(t, margins, 3)
		assert.Equal(t, "0.125", margins[0].margin.Decimal.String())
		assert.False(t, margins[1].margin.Valid, "null percent stores NULL — the global margin rules")
		assert.Equal(t, "0", margins[2].margin.Decimal.String())
	})
}

// TestDispatchFeeMoney: the first CUSTOMS_DISPATCH-scoped fee is the
// contract's single dispatchFee; other categories and an absent fee
// report the honest zero.
func TestDispatchFeeMoney(t *testing.T) {
	fee := func(cat pricing.Category, amount, currency string) pricing.FixedFee {
		return pricing.FixedFee{ChargeCode: "X", Category: cat,
			Amount: decimal.RequireFromString(amount), Currency: currency}
	}
	assert.Equal(t, authapi.Money{Amount: "0.00", Currency: "BRL"},
		dispatchFeeMoney(nil), "no fees → zero BRL")
	assert.Equal(t, authapi.Money{Amount: "0.00", Currency: "BRL"},
		dispatchFeeMoney([]pricing.FixedFee{fee(pricing.CategoryIntlFreight, "10", "USD")}),
		"a non-dispatch fee is not the dispatch fee")
	assert.Equal(t, authapi.Money{Amount: "350.5", Currency: "BRL"},
		dispatchFeeMoney([]pricing.FixedFee{
			fee(pricing.CategoryIntlFreight, "10", "USD"),
			fee(pricing.CategoryCustomsDispatch, "350.50", "BRL"),
		}))
}

// TestAutomationItem: enabled ⇔ threshold below the never-approve 1.0;
// the label carries the live threshold.
func TestAutomationItem(t *testing.T) {
	on := automationItem(decimal.RequireFromString("0.95"))
	assert.Equal(t, "auto_approve_high_confidence", on.Key)
	assert.True(t, on.Enabled)
	assert.Equal(t, "Aprovar automaticamente se confiança ≥ 95%", on.Label)

	off := automationItem(decimal.RequireFromString("1.0"))
	assert.False(t, off.Enabled)
}

// TestAssemblePricingRules: a missing catch-all reports zeros and an
// empty automation list; a present one folds margins, the floor alias
// and the stored toggle.
func TestAssemblePricingRules(t *testing.T) {
	empty := assemblePricingRules(catchAllRule{}, false, nil)
	assert.Equal(t, "0.00", empty.TargetMarginPercent)
	assert.Equal(t, "0.00", empty.FxSpreadPercent)
	assert.Equal(t, empty.TargetMarginPercent, empty.MarginFloorPercent)
	assert.Equal(t, []authapi.PricingAutomation{}, empty.Automations)
	assert.Equal(t, []authapi.RouteMargin{}, empty.RouteMargins)

	rule := catchAllRule{
		targetMargin: decimal.RequireFromString("0.1800"),
		fxSpread:     decimal.RequireFromString("0.0050"),
		autoApprove:  decimal.RequireFromString("0.95"),
	}
	routes := []routeRuleRow{
		{origin: "CNSHA", dest: "BRSSZ",
			routeMargin:    decimal.NullDecimal{Decimal: decimal.RequireFromString("0.1080"), Valid: true},
			fallbackMargin: decimal.RequireFromString("0.1800")},
		{origin: "KRPUS", dest: "BRPNG",
			fallbackMargin: decimal.RequireFromString("0.1800")},
	}
	got := assemblePricingRules(rule, true, routes)
	assert.Equal(t, "18.00", got.TargetMarginPercent)
	assert.Equal(t, "0.50", got.FxSpreadPercent)
	assert.Equal(t, got.TargetMarginPercent, got.MarginFloorPercent,
		"the domain has one percent margin — floor aliases target (Delta 1)")
	require.Len(t, got.Automations, 1)
	assert.True(t, got.Automations[0].Enabled)
	require.Len(t, got.RouteMargins, 2)
	assert.Equal(t, authapi.Route{Origin: "CNSHA", Destination: "BRSSZ"}, got.RouteMargins[0].Route)
	assert.Equal(t, "10.80", got.RouteMargins[0].AppliedMarginPercent)
	assert.True(t, got.RouteMargins[0].Customized)
	assert.Equal(t, "18.00", got.RouteMargins[1].AppliedMarginPercent,
		"NULL route_target_margin falls back to the row's default")
	assert.False(t, got.RouteMargins[1].Customized, "applied == global default → not customized")
}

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
func seedCatchAllRule(t *testing.T, db *tenantdb.DB, org uuid.UUID, margin, spread, threshold, fees string) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.pricing_rules
				(organization_id, modal, default_target_margin, fx_safety_spread,
				 auto_approve_threshold, fixed_fees_json)
			VALUES ($1, 'ALL', $2, $3, $4, $5::jsonb)`,
			org, margin, spread, threshold, fees)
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
	seedCatchAllRule(t, r.db, org, "0.1800", "0.0050", "0.95",
		`[{"charge_code":"DESP","description":"Despacho","category":"CUSTOMS_DISPATCH","amount":"350.00","currency":"BRL"},
		  {"charge_code":"BOOK","description":"Booking","category":"INTL_FREIGHT","amount":"25","currency":"USD"}]`)
	require.NoError(t, r.db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.pricing_rules
				(organization_id, modal, default_target_margin, origin_locode, dest_locode, route_target_margin)
			VALUES ($1, 'ALL', 0.1800, 'CNSHA', 'BRSSZ', 0.1080),
			       ($1, 'ALL', 0.1800, 'KRPUS', 'BRPNG', NULL)`, org)
		return err
	}))

	rules := getRules(t, r, uid, org)
	assert.Equal(t, "18.00", rules.TargetMarginPercent)
	assert.Equal(t, "0.50", rules.FxSpreadPercent)
	assert.Equal(t, authapi.Money{Amount: "350", Currency: "BRL"}, rules.DispatchFee,
		"the CUSTOMS_DISPATCH-scoped fee, not the booking one")
	require.Len(t, rules.RouteMargins, 2)
	assert.Equal(t, authapi.Route{Origin: "CNSHA", Destination: "BRSSZ"}, rules.RouteMargins[0].Route)
	assert.Equal(t, "10.80", rules.RouteMargins[0].AppliedMarginPercent)
	assert.True(t, rules.RouteMargins[0].Customized)
	assert.False(t, rules.RouteMargins[1].Customized, "NULL override applies the global default")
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
	assert.Equal(t, []authapi.RouteMargin{}, rules.RouteMargins)
	assert.Equal(t, []authapi.PricingAutomation{}, rules.Automations)
}

// TestGetPricingRulesTenantIsolation: org B's rules never surface under
// org A's tenant — RLS is the live boundary, not a WHERE clause.
func TestGetPricingRulesTenantIsolation(t *testing.T) {
	r, orgA, uid := pricingMember(t, "pr-iso")
	orgB := uuid.New()
	testenv.SeedOrganization(t, orgB, "pr-iso-b")
	seedCatchAllRule(t, r.db, orgB, "0.5500", "0.05", "0.5", "[]")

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
	seedCatchAllRule(t, r.db, org, "0.1800", "0", "1.0", "[]")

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
		"null percent applies the global margin")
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
	seedCatchAllRule(t, r.db, org, "0.1800", "0", "1.0", "[]")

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
	seedCatchAllRule(t, r.db, org, "0.1800", "0", "1.0", "[]")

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
	seedCatchAllRule(t, r.db, org, "0.1800", "0", "1.0", "[]")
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
		{"unstored key", uid, org, "block_negative_margin"},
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
