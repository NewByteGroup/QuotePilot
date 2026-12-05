package webapi

// /v1/pricing-rules — the org's pricing policy surface: the general
// parameters off the catch-all app.pricing_rules row (modal='ALL', NULL
// locodes), the per-route margin overrides off the 'ALL' route rows, and
// the one automation toggle the schema stores. The v1 contract follows
// the domain truth Pedro+Marcelo ratified on 2025-12-01: min_markup_usd
// is the absolute USD floor per FCL container, and a null route margin
// inherits the route default (docs/plans/web-settings-api-decisions-pricing.md).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// locodePattern mirrors UnLocode's contract pattern — the generated
// binder never validates patterns, so the handler enforces it. The
// stored value is already uppercase; the engine compares
// upper(locode)-normalized (rfqprice_load.go), so only contract-shaped
// input reaches a row this surface writes.
var locodePattern = regexp.MustCompile(`^[A-Z]{2}[A-Z2-9]{3}$`)

// automationKeyAutoApprove is the one automation toggle the schema
// stores: the catch-all row's auto_approve_threshold (RFC-001 §9). The
// column's 1.0 default means "never auto-approve" — loadAutoApprove's
// summary fallback reads the same convention — so enabled ⇔ threshold
// below 1.0. Keys without domain storage are not listed, and PATCH on
// them answers the only refusal the operation declares: 404 not_found.
const automationKeyAutoApprove = "auto_approve_high_confidence"

var (
	// autoApproveOn is the confidence bar the toggle restores: the
	// product's documented 95% (the mock label pins it, and the inbox
	// suite's 0.95→95% seed confirms the convention). The column holds
	// no "last enabled" value, so re-enabling cannot restore a custom
	// threshold — documented as a decisions-delta.
	autoApproveOn = decimal.RequireFromString("0.95")
	// autoApproveOff is the column's own never-approve default.
	autoApproveOff = decimal.RequireFromString("1.0")
)

// errMissingPricingRule marks an org without the catch-all
// pricing_rules row — the mutations refuse rather than fabricate a
// margin (a row carrying a guessed default_target_margin would quietly
// change what the engine prices).
var errMissingPricingRule = errors.New("webapi: pricing: no catch-all pricing_rules row")

// catchAllRule is the org-global pricing_rules slice the settings page
// reads: the percent margins, the FX spread, the auto-approve threshold,
// the FCL minimum markup and the org fixed-fee list.
type catchAllRule struct {
	targetMargin decimal.Decimal
	fxSpread     decimal.Decimal
	autoApprove  decimal.Decimal
	minMarkup    decimal.NullDecimal
	fixedFees    []pricing.FixedFee
}

// routeRuleRow is one 'ALL'-modal route rule — the lane plus its margin
// pair: route_target_margin is the override; default_target_margin is
// the fallback the engine applies when the override is NULL
// (loadPriceRule's route_target_margin-else-default rule).
type routeRuleRow struct {
	origin         string
	dest           string
	routeMargin    decimal.NullDecimal
	fallbackMargin decimal.Decimal
}

// routeMarginWrite is one validated POST row: margin NULL means
// "inherit the route default" — stored as NULL route_target_margin so
// the row's default rules.
type routeMarginWrite struct {
	origin string
	dest   string
	margin decimal.NullDecimal
}

// GetPricingRules implements GET /v1/pricing-rules: the whole policy
// snapshot inside one InTenantReadTx, so the parameters, route list and
// automation state can never disagree mid-read.
func (e *Endpoints) GetPricingRules(ctx context.Context, _ authapi.GetPricingRulesRequestObject) (authapi.GetPricingRulesResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetPricingRules401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var rules authapi.PricingRules
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rules, err = pricingRulesFor(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.GetPricingRules200JSONResponse(rules), nil
}

// AddRouteMargins implements POST /v1/pricing-rules/route-margins: an
// idempotent upsert per lane keyed by the table's UNIQUE NULLS NOT
// DISTINCT (organization_id, modal, origin_locode, dest_locode). The
// write and the response re-read share one InTenantTx, so the 200 is the
// committed state, not a second snapshot.
func (e *Endpoints) AddRouteMargins(ctx context.Context, req authapi.AddRouteMarginsRequestObject) (authapi.AddRouteMarginsResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.AddRouteMargins401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	margins, ok := parseRouteMargins(req.Body)
	if !ok {
		return authapi.AddRouteMargins400JSONResponse{
			BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeBadRequest)),
		}, nil
	}
	var rules authapi.PricingRules
	err := e.runner.InTenantTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		rule, found, err := loadCatchAll(ctx, tx)
		if err != nil {
			return err
		}
		if !found {
			return errMissingPricingRule
		}
		for _, m := range margins {
			if err := upsertRouteMargin(ctx, tx, orgID, rule.targetMargin, m); err != nil {
				return err
			}
		}
		rules, err = pricingRulesFor(ctx, tx)
		return err
	})
	if errors.Is(err, errMissingPricingRule) {
		return authapi.AddRouteMargins400JSONResponse{
			BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeBadRequest)),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return authapi.AddRouteMargins200JSONResponse(rules), nil
}

// UpdatePricingAutomation implements PATCH
// /v1/pricing-rules/automations/{automationKey}: the toggle writes the
// catch-all row's threshold — 0.95 on enable, the never-approve 1.0 on
// disable. An unknown key or an org without the catch-all row answers
// 404: the automation resource does not exist (the contract declares no
// 422 for this operation).
func (e *Endpoints) UpdatePricingAutomation(ctx context.Context, req authapi.UpdatePricingAutomationRequestObject) (authapi.UpdatePricingAutomationResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.UpdatePricingAutomation401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	if req.AutomationKey != automationKeyAutoApprove {
		return authapi.UpdatePricingAutomation404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}, nil
	}
	// req.Body is guaranteed non-nil by the generated binder; the nil
	// guard stays defensive for direct-call tests.
	enabled := req.Body != nil && req.Body.Enabled
	threshold := autoApproveOff
	if enabled {
		threshold = autoApproveOn
	}
	var updated bool
	err := e.runner.InTenantTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE app.pricing_rules
			SET auto_approve_threshold = $1, updated_at = now()
			WHERE modal = 'ALL' AND origin_locode IS NULL AND dest_locode IS NULL`,
			threshold)
		if err != nil {
			return fmt.Errorf("webapi: pricing: automation update: %w", err)
		}
		updated = tag.RowsAffected() > 0
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !updated {
		return authapi.UpdatePricingAutomation404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}, nil
	}
	return authapi.UpdatePricingAutomation200JSONResponse(automationItem(threshold)), nil
}

// pricingRulesFor is the shared read behind the GET and the POST's 200:
// the catch-all row plus the 'ALL' route rows folded into the contract
// shape.
func pricingRulesFor(ctx context.Context, tx pgx.Tx) (authapi.PricingRules, error) {
	rule, found, err := loadCatchAll(ctx, tx)
	if err != nil {
		return authapi.PricingRules{}, err
	}
	routes, err := loadRouteRules(ctx, tx)
	if err != nil {
		return authapi.PricingRules{}, err
	}
	return assemblePricingRules(rule, found, routes), nil
}

// loadCatchAll reads the org-global rule row. found=false means the org
// never configured pricing rules — the caller decides whether that is a
// zeroed response (GET) or a refusal (the writes). A NULL threshold
// collapses to the never-approve default, the same reading
// loadAutoApprove gives an absent row.
func loadCatchAll(ctx context.Context, tx pgx.Tx) (catchAllRule, bool, error) {
	var r catchAllRule
	var threshold decimal.NullDecimal
	var fees []byte
	err := tx.QueryRow(ctx, `
		SELECT default_target_margin, fx_safety_spread,
		       auto_approve_threshold, min_markup_usd, fixed_fees_json::text
		FROM app.pricing_rules
		WHERE modal = 'ALL' AND origin_locode IS NULL AND dest_locode IS NULL`).
		Scan(&r.targetMargin, &r.fxSpread, &threshold, &r.minMarkup, &fees)
	if errors.Is(err, pgx.ErrNoRows) {
		return catchAllRule{}, false, nil
	}
	if err != nil {
		return catchAllRule{}, false, fmt.Errorf("webapi: pricing: catch-all rule: %w", err)
	}
	r.autoApprove = autoApproveOff
	if threshold.Valid {
		r.autoApprove = threshold.Decimal
	}
	if len(fees) > 0 {
		if err := json.Unmarshal(fees, &r.fixedFees); err != nil {
			return catchAllRule{}, false, fmt.Errorf("webapi: pricing: fixed_fees_json: %w", err)
		}
	}
	return r, true, nil
}

// loadRouteRules lists the 'ALL'-modal route rows — the only lane
// granularity the modal-less web Route can carry (decisions doc Delta
// 4). Ordered by lane so the response is deterministic.
func loadRouteRules(ctx context.Context, tx pgx.Tx) ([]routeRuleRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT origin_locode, dest_locode, route_target_margin, default_target_margin
		FROM app.pricing_rules
		WHERE modal = 'ALL' AND origin_locode IS NOT NULL AND dest_locode IS NOT NULL
		ORDER BY origin_locode, dest_locode`)
	if err != nil {
		return nil, fmt.Errorf("webapi: pricing: route rules: %w", err)
	}
	defer rows.Close()
	out := []routeRuleRow{}
	for rows.Next() {
		var r routeRuleRow
		if err := rows.Scan(&r.origin, &r.dest, &r.routeMargin, &r.fallbackMargin); err != nil {
			return nil, fmt.Errorf("webapi: pricing: route rule scan: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("webapi: pricing: route rule rows: %w", err)
	}
	return out, nil
}

// upsertRouteMargin writes one 'ALL' route row. A NULL margin keeps the
// row with no override — the fallback default (the catch-all's margin,
// refreshed on every write through this surface) is what the engine then
// applies.
func upsertRouteMargin(ctx context.Context, tx pgx.Tx, org uuid.UUID, globalDefault decimal.Decimal, m routeMarginWrite) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO app.pricing_rules
			(organization_id, modal, default_target_margin, origin_locode, dest_locode, route_target_margin)
		VALUES ($1, 'ALL', $2, $3, $4, $5)
		ON CONFLICT (organization_id, modal, origin_locode, dest_locode)
		DO UPDATE SET route_target_margin = EXCLUDED.route_target_margin,
		              default_target_margin = EXCLUDED.default_target_margin,
		              updated_at = now()`,
		org, globalDefault, m.origin, m.dest, m.margin)
	if err != nil {
		return fmt.Errorf("webapi: pricing: upsert route %s→%s: %w", m.origin, m.dest, err)
	}
	return nil
}

// assemblePricingRules folds the catch-all row and the route rows into
// the contract shape. A missing catch-all reports honest zeros — never
// fabricated margins.
func assemblePricingRules(rule catchAllRule, hasRule bool, routes []routeRuleRow) authapi.PricingRules {
	out := authapi.PricingRules{
		TargetMarginPercent: percentStr(rule.targetMargin),
		FxSpreadPercent:     percentStr(rule.fxSpread),
		DispatchFee:         dispatchFeeMoney(rule.fixedFees),
		MinMarkupUsd:        minMarkupMoney(rule.minMarkup),
		RouteMargins:        routeMarginItems(routes),
		Automations:         []authapi.PricingAutomation{},
	}
	if hasRule {
		out.Automations = append(out.Automations, automationItem(rule.autoApprove))
	}
	return out
}

// routeMarginItems renders the route rows. defaultMarginPercent is the
// row's own fallback — what an uncustomized route gets;
// appliedMarginPercent is the engine's own pick (route_target_margin
// when set, else that fallback); customized means the applied margin
// departs from the route default.
func routeMarginItems(routes []routeRuleRow) []authapi.RouteMargin {
	out := make([]authapi.RouteMargin, 0, len(routes))
	for _, r := range routes {
		applied := r.fallbackMargin
		if r.routeMargin.Valid {
			applied = r.routeMargin.Decimal
		}
		out = append(out, authapi.RouteMargin{
			Route:                authapi.Route{Origin: r.origin, Destination: r.dest},
			DefaultMarginPercent: percentStr(r.fallbackMargin),
			AppliedMarginPercent: percentStr(applied),
			Customized:           applied.Cmp(r.fallbackMargin) != 0,
		})
	}
	return out
}

// minMarkupMoney renders the nullable FCL floor as USD Money at the
// currency's cent scale. NULL is the engine's zero floor (RFC-001 §9),
// so both absence and an unconfigured row report an honest 0.00.
func minMarkupMoney(minMarkup decimal.NullDecimal) authapi.Money {
	if !minMarkup.Valid {
		return usdMoney(decimal.Zero)
	}
	return usdMoney(minMarkup.Decimal)
}

// dispatchFeeMoney reads the "taxa fixa de despacho" off fixed_fees_json:
// the fee scoped to CUSTOMS_DISPATCH (despacho aduaneiro). The column is
// a list while the contract shows one Money — the first dispatch-scoped
// entry wins; absent reports a zero BRL fee (decisions doc Delta 3).
func dispatchFeeMoney(fees []pricing.FixedFee) authapi.Money {
	for _, f := range fees {
		if f.Category == pricing.CategoryCustomsDispatch {
			return authapi.Money{Amount: f.Amount.String(), Currency: f.Currency}
		}
	}
	return authapi.Money{Amount: "0.00", Currency: "BRL"}
}

// automationItem renders the stored toggle: enabled ⇔ the threshold is
// below the column's never-approve default. The label carries the live
// threshold at natural scale — the mock's ≥95% wording when the product
// default holds, honest copy when it does not.
func automationItem(threshold decimal.Decimal) authapi.PricingAutomation {
	return authapi.PricingAutomation{
		Key:     automationKeyAutoApprove,
		Label:   fmt.Sprintf("Aprovar automaticamente se confiança ≥ %s%%", threshold.Mul(decimal.NewFromInt(100)).String()),
		Enabled: threshold.Cmp(autoApproveOff) < 0,
	}
}

// percentStr renders a stored fraction as the contract's DecimalPercent
// (0.1800 → "18.00") — string decimals, never floats (AGENTS.md), at the
// same two-digit scale detail.go's MarginPercent emits.
func percentStr(d decimal.Decimal) string {
	return d.Mul(decimal.NewFromInt(100)).StringFixed(2)
}

// parseRouteMargins validates the POST body: minItems 1, the UnLocode
// shape and a 0–100 percent — the generated binder enforces none of
// these. A duplicated lane is rejected outright: the write is atomic,
// the same refusal the quote-edit request gives a repeated line_item_id.
func parseRouteMargins(body *authapi.AddRouteMarginsRequest) ([]routeMarginWrite, bool) {
	if body == nil || len(body.Routes) == 0 {
		return nil, false
	}
	seen := map[string]bool{}
	out := make([]routeMarginWrite, 0, len(body.Routes))
	for _, r := range body.Routes {
		origin, dest := string(r.Route.Origin), string(r.Route.Destination)
		if !locodePattern.MatchString(origin) || !locodePattern.MatchString(dest) {
			return nil, false
		}
		key := origin + "→" + dest
		if seen[key] {
			return nil, false
		}
		seen[key] = true
		margin, ok := parseMarginPercent(r.MarginPercent)
		if !ok {
			return nil, false
		}
		out = append(out, routeMarginWrite{origin: origin, dest: dest, margin: margin})
	}
	return out, true
}

// parseMarginPercent converts the contract's percent string into the
// stored fraction (÷100). nil is "inherit the route default" and maps
// to NULL; anything outside [0,100] or unparseable is rejected — the
// column CHECK admits [0,1] and nothing wider.
func parseMarginPercent(p *authapi.DecimalPercent) (decimal.NullDecimal, bool) {
	if p == nil {
		return decimal.NullDecimal{}, true
	}
	d, err := decimal.NewFromString(*p)
	if err != nil {
		return decimal.NullDecimal{}, false
	}
	if d.IsNegative() || d.GreaterThan(decimal.NewFromInt(100)) {
		return decimal.NullDecimal{}, false
	}
	return decimal.NullDecimal{Decimal: d.Div(decimal.NewFromInt(100)), Valid: true}, true
}
