package webapi

// Pure validation and mapper tests for the /v1/pricing-rules surface —
// no database. The real-Postgres proofs live in pricing_internal_test.go.

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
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
		assert.False(t, margins[1].margin.Valid, "null percent stores NULL — the route default rules")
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
// empty automation list; a present one folds margins, the USD floor and
// the stored toggle.
func TestAssemblePricingRules(t *testing.T) {
	empty := assemblePricingRules(catchAllRule{}, false, nil)
	assert.Equal(t, "0.00", empty.TargetMarginPercent)
	assert.Equal(t, "0.00", empty.FxSpreadPercent)
	assert.Equal(t, authapi.Money{Amount: "0.00", Currency: "USD"}, empty.MinMarkupUsd)
	assert.Equal(t, []authapi.PricingAutomation{}, empty.Automations)
	assert.Equal(t, []authapi.RouteMargin{}, empty.RouteMargins)

	rule := catchAllRule{
		targetMargin: decimal.RequireFromString("0.1800"),
		fxSpread:     decimal.RequireFromString("0.0050"),
		autoApprove:  decimal.RequireFromString("0.95"),
		minMarkup:    decimal.NewNullDecimal(decimal.RequireFromString("400.00")),
	}
	routes := []routeRuleRow{
		{origin: "CNSHA", dest: "BRSSZ",
			routeMargin:    decimal.NullDecimal{Decimal: decimal.RequireFromString("0.1080"), Valid: true},
			fallbackMargin: decimal.RequireFromString("0.1700")},
		{origin: "KRPUS", dest: "BRPNG",
			fallbackMargin: decimal.RequireFromString("0.1600")},
	}
	got := assemblePricingRules(rule, true, routes)
	assert.Equal(t, "18.00", got.TargetMarginPercent)
	assert.Equal(t, "0.50", got.FxSpreadPercent)
	assert.Equal(t, authapi.Money{Amount: "400.00", Currency: "USD"}, got.MinMarkupUsd)
	require.Len(t, got.Automations, 1)
	assert.True(t, got.Automations[0].Enabled)
	require.Len(t, got.RouteMargins, 2)
	assert.Equal(t, authapi.Route{Origin: "CNSHA", Destination: "BRSSZ"}, got.RouteMargins[0].Route)
	assert.Equal(t, "17.00", got.RouteMargins[0].DefaultMarginPercent)
	assert.Equal(t, "10.80", got.RouteMargins[0].AppliedMarginPercent)
	assert.True(t, got.RouteMargins[0].Customized)
	assert.Equal(t, "16.00", got.RouteMargins[1].AppliedMarginPercent,
		"NULL route_target_margin falls back to the row's default")
	assert.False(t, got.RouteMargins[1].Customized, "applied == route default → not customized")

	noFloor := rule
	noFloor.minMarkup = decimal.NullDecimal{}
	assert.Equal(t, authapi.Money{Amount: "0.00", Currency: "USD"},
		assemblePricingRules(noFloor, true, nil).MinMarkupUsd, "NULL min_markup_usd is the engine's zero floor")
}
