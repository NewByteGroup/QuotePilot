package webapi

// Price-composition mapping for GET /v1/quotes/{quoteId}. The mapper is
// deliberately version-aware: envelope v1 keeps its frozen original-currency
// compatibility reads, while envelope v2 serves the SQL-canonical USD totals
// and the blob-pinned line/FX provenance defined by the USD-canonical spec.

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// priceComposition folds the quote row and the pinned output into the
// contract block. Money rides as decimal strings straight off the engine
// output or the dual-written columns — nothing re-rounds or re-converts here.
func (e *Endpoints) priceComposition(ctx context.Context, tx pgx.Tx, q quoteRow, out pricing.Output) (authapi.PriceComposition, error) {
	lineIDs, err := loadLineItemIDs(ctx, tx, q.id)
	if err != nil {
		return authapi.PriceComposition{}, err
	}
	pins, err := fxRatePins(out)
	if err != nil {
		return authapi.PriceComposition{}, err
	}
	comp := compositionFor(q, out, lineIDs, pins)
	if err := e.fillValidity(ctx, tx, &comp); err != nil {
		return comp, err
	}
	return comp, nil
}

// compositionFor layers the additive USD-canonical reads over the
// compatibility block. The version branches are explicit so no legacy field
// silently changes meaning beyond the spec'd transitional materialization.
func compositionFor(q quoteRow, out pricing.Output, lineIDs []uuid.UUID, pins []authapi.FxRatePin) authapi.PriceComposition {
	comp := compatibilityComposition(q, out, lineIDs)
	version := authapi.PriceCompositionPricingEnvelopeVersion(out.EnvelopeVersion)
	comp.FxPins = &pins
	comp.PricingEnvelopeVersion = &version
	comp.UsdDisplay = usdDisplayFor(out.QuoteUSDDisplay())
	comp.TotalCostUsd, comp.ProposalTotalUsd, comp.MarginUsd = canonicalUSDMoney(q, out.EnvelopeVersion)
	return comp
}

// compatibilityComposition is the pre-cutover contract block. Its fields
// remain populated on v2 as the transitional BRL/materialized legacy view.
func compatibilityComposition(q quoteRow, out pricing.Output, lineIDs []uuid.UUID) authapi.PriceComposition {
	return authapi.PriceComposition{
		Sections:                 priceSections(out, lineIDs),
		TotalCost:                authapi.Money{Amount: q.totalCost.String(), Currency: "BRL"},
		MarginPercent:            q.targetMargin.Mul(decimal.NewFromInt(100)).StringFixed(2),
		Margin:                   authapi.Money{Amount: q.finalPrice.Sub(q.totalCost).String(), Currency: "BRL"},
		ProposalTotal:            legacyProposalTotal(q, out),
		ConfidencePercent:        int(q.overallConf.Mul(decimal.NewFromInt(100)).Round(0).IntPart()),
		Fx:                       appliedFx(out),
		RecalcFxThresholdPercent: recalcFxThresholdPercent,
	}
}

// canonicalUSDMoney projects the dual-written SQL columns into the primary
// USD trio. The columns are authoritative totals for v2; the blob is the
// line/pin source. Transition-era rows keep both columns NULL and therefore
// omit the nullable trio together — never a half-populated money state.
func canonicalUSDMoney(q quoteRow, envelopeVersion int) (*authapi.Money, *authapi.Money, *authapi.Money) {
	if envelopeVersion != pricing.EnvelopeVersion2 {
		return nil, nil, nil
	}
	if !q.totalCostUSD.Valid || !q.finalPriceUSD.Valid {
		// A v2 envelope always dual-writes both columns, so NULL is
		// write-path drift operators need to see. IDs only, no money.
		slog.Warn("webapi: v2 quote has NULL USD columns; omitting USD totals",
			"quote_id", q.id, "total_cost_usd_null", !q.totalCostUSD.Valid,
			"final_price_usd_null", !q.finalPriceUSD.Valid)
		return nil, nil, nil
	}
	cost := usdMoney(q.totalCostUSD.Decimal)
	proposal := usdMoney(q.finalPriceUSD.Decimal)
	margin := usdMoney(q.finalPriceUSD.Decimal.Sub(q.totalCostUSD.Decimal))
	return &cost, &proposal, &margin
}

// legacyProposalTotal keeps the two historical meanings apart. v1 retains
// the pre-existing freight-currency rollup verbatim because historical
// envelope semantics are immutable; v2 never uses that lossy mixed-currency
// rollup and instead exposes the transitional BRL materialization in the
// legacy field. New clients read proposalTotalUsd.
func legacyProposalTotal(q quoteRow, out pricing.Output) authapi.Money {
	if out.EnvelopeVersion == pricing.EnvelopeVersion2 {
		return authapi.Money{Amount: q.finalPrice.String(), Currency: "BRL"}
	}
	if total, currency, ok := sellTotalV1(out.Groups); ok {
		return authapi.Money{Amount: total.String(), Currency: currency}
	}
	// A priced quote with no groups has no customer currency to name —
	// the BRL figure is the honest total then.
	return authapi.Money{Amount: q.finalPrice.String(), Currency: "BRL"}
}

// fxRatePins serves the complete conversion provenance in envelope order.
// v2 is PTAX-only; v1 may legitimately expose the CARRIER/CUSTOMS pins that
// immutable history actually used. A v2 non-PTAX source is contract drift
// and fails loudly. A v1 source outside the enum is skipped with a warning:
// the pre-existing detail read never touched pins, so immutable history must
// not turn that route into a 500.
func fxRatePins(out pricing.Output) ([]authapi.FxRatePin, error) {
	pins := make([]authapi.FxRatePin, 0, len(out.FXApplied))
	for _, pin := range out.FXApplied {
		source, err := fxPinSource(out.EnvelopeVersion, pin.Source)
		if err != nil && out.EnvelopeVersion != pricing.EnvelopeVersion2 {
			slog.Warn("webapi: skipping v1 fx pin with unknown source",
				"currency", pin.Currency, "error", err)
			continue
		}
		if err != nil {
			return nil, err
		}
		pins = append(pins, authapi.FxRatePin{
			Source:   source,
			Currency: pin.Currency,
			RateDate: openapi_types.Date{Time: pin.Date},
			Rate:     pin.Rate.String(),
			Spread:   pin.Spread.String(),
		})
	}
	return pins, nil
}

// fxPinSource validates one stored source against the wire enum and the
// envelope-version rule. The error carries the offending value and the
// expected shape rather than guessing a source enum.
func fxPinSource(envelopeVersion int, raw string) (authapi.FxRatePinSource, error) {
	source := authapi.FxRatePinSource(raw)
	if !source.Valid() {
		return "", fmt.Errorf("webapi: fx pin source %q; expected CARRIER, CUSTOMS or PTAX", raw)
	}
	if envelopeVersion == pricing.EnvelopeVersion2 && source != authapi.FxRatePinSourcePTAX {
		return "", fmt.Errorf("webapi: fx pin source %q on envelope v2; expected PTAX", raw)
	}
	return source, nil
}

// fillValidity stamps validityHours off the org's catch-all
// pricing_rules row (quote_validity_days × 24); the 7-day column default
// is the fallback when no 'ALL' rule exists.
func (e *Endpoints) fillValidity(ctx context.Context, tx pgx.Tx, comp *authapi.PriceComposition) error {
	return tx.QueryRow(ctx, `
		SELECT coalesce(max(quote_validity_days), 7) * 24
		FROM app.pricing_rules
		WHERE modal = 'ALL' AND origin_locode IS NULL AND dest_locode IS NULL`).
		Scan(&comp.ValidityHours)
}

// priceSectionTitles is the PT-BR title the mock's audit view shows per
// payload group — the enum values stay English in the contract data.
var priceSectionTitles = map[pricing.PayloadGroup]string{
	pricing.GroupInternationalFreight: "Frete internacional",
	pricing.GroupLocalFees:            "Taxas locais",
	pricing.GroupServiceTaxes:         "Serviços e impostos",
}

// loadLineItemIDs reads the persisted line rows of one quote version in
// sort order — the ids POST /quotes/{id}/edit takes. Index i of the
// result is line i of the pricing output; the two lists are written
// together. priceItem only checks lineIndex < len(ids): a shorter list
// still labels the leading lines and leaves the trailing ones null, so a
// mismatch never attaches an id to the wrong line.
func loadLineItemIDs(ctx context.Context, tx pgx.Tx, quoteID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT id FROM app.quote_line_items WHERE quote_id = $1 ORDER BY sort_order`, quoteID)
	if err != nil {
		return nil, fmt.Errorf("webapi: detail: line items on %s: %w", quoteID, err)
	}
	ids := []uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("webapi: detail: scan line item on %s: %w", quoteID, err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	return ids, rows.Err()
}

// priceSections emits one section per distinct payload group in engine
// order. v1 groups are per-(group, currency) totals but share the audit
// section; v2 groups are already canonical one-per-payload-group USD
// totals. lineIDs carries the persisted line ids for the same version —
// each item's edit handle (issue #122).
func priceSections(out pricing.Output, lineIDs []uuid.UUID) []authapi.PriceSection {
	display := out.QuoteUSDDisplay()
	sections := make([]authapi.PriceSection, 0, len(out.Groups))
	seen := make(map[pricing.PayloadGroup]bool, len(out.Groups))
	for _, g := range out.Groups {
		if seen[g.Group] {
			continue
		}
		seen[g.Group] = true
		title, ok := priceSectionTitles[g.Group]
		if !ok {
			title = humanizeField(strings.ToLower(string(g.Group)))
		}
		sections = append(sections, authapi.PriceSection{
			Title: title,
			Items: priceItems(out.Lines, g.Group, display, lineIDs, out.EnvelopeVersion),
		})
	}
	return sections
}

// priceItems filters the lines of one group into contract items. inferred
// is always false — engine lines are computed, never assumed; the
// extraction list carries the inference flags. In v2 the compatibility
// amount is the canonical USD sell and originalAmount is provenance only;
// in v1 amount remains the pinned original-currency sell exactly as before.
func priceItems(lines []pricing.Line, group pricing.PayloadGroup, display *pricing.USDDisplay, lineIDs []uuid.UUID, envelopeVersion int) []authapi.PriceItem {
	items := []authapi.PriceItem{}
	for i, l := range lines {
		if l.Group != group {
			continue
		}
		item := priceItem(l, lineIDs, i, envelopeVersion)
		applyLineUSD(&item, l, display, i, envelopeVersion)
		items = append(items, item)
	}
	return items
}

// priceItem builds one line's identity, compatibility amount, original-cost
// provenance, edit handle and charge code before the USD fields branch.
func priceItem(l pricing.Line, lineIDs []uuid.UUID, lineIndex int, envelopeVersion int) authapi.PriceItem {
	item := authapi.PriceItem{
		Label:          l.Description,
		Amount:         lineSellMoney(l, envelopeVersion),
		OriginalAmount: originalMoney(l),
	}
	if lineIndex < len(lineIDs) {
		id := openapi_types.UUID(lineIDs[lineIndex])
		item.LineItemID = &id
	}
	if l.ChargeCode != "" {
		detail := l.ChargeCode
		item.Detail = &detail
	}
	return item
}

// lineSellMoney is the compatibility Amount. v2 customer money is USD even
// when the line's Currency records EUR/BRL/USD provenance; v1 keeps the
// frozen original-currency sell.
func lineSellMoney(l pricing.Line, envelopeVersion int) authapi.Money {
	if envelopeVersion == pricing.EnvelopeVersion2 {
		return usdMoney(l.SellUSD)
	}
	return authapi.Money{Amount: l.SellOriginal.String(), Currency: l.Currency}
}

// originalMoney exposes the net source cost in the line's original currency
// for internal audit. It deliberately keeps source precision rather than
// cent-rounding provenance money.
func originalMoney(l pricing.Line) *authapi.Money {
	money := authapi.Money{Amount: l.OriginalAmount.String(), Currency: l.Currency}
	return &money
}

// applyLineUSD fills the canonical v2 line fields straight from the pinned
// blob. v1 leaves them null and keeps only the optional #107 projection.
func applyLineUSD(item *authapi.PriceItem, l pricing.Line, display *pricing.USDDisplay, lineIndex int, envelopeVersion int) {
	if envelopeVersion == pricing.EnvelopeVersion2 {
		cost := usdMoney(l.CostUSD)
		sell := usdMoney(l.SellUSD)
		alias := sell
		item.CostAmountUsd = &cost
		item.SellAmountUsd = &sell
		item.UsdAmount = &alias
		return
	}
	if display != nil && lineIndex < len(display.SellLines) {
		amount := usdMoney(display.SellLines[lineIndex])
		item.UsdAmount = &amount
	}
}

func usdDisplayFor(display *pricing.USDDisplay) *authapi.UsdDisplay {
	if display == nil {
		return nil
	}
	rates := make([]authapi.UsdDisplayRate, 0, len(display.Rates))
	for _, rate := range display.Rates {
		rates = append(rates, authapi.UsdDisplayRate{
			Source:   authapi.UsdDisplayRateSourcePTAX,
			Currency: rate.Currency,
			RateDate: openapi_types.Date{Time: rate.Date},
			Rate:     rate.Rate.String(),
		})
	}
	return &authapi.UsdDisplay{
		TotalCost:     usdMoney(display.TotalCost),
		ProposalTotal: usdMoney(display.ProposalTotal),
		Margin:        usdMoney(display.Margin),
		Rates:         rates,
	}
}

// appliedFx renders the first applied rate — deduped and sorted by the
// engine, so index 0 is the canonical display. The label is source +
// currency (v1 keeps the raw source keys; the mock's "dólar armador" is
// display polish a later pass owns). Rate is the rate the engine actually
// applied — base × (1 + spread), the spread being fractional — while
// ReferenceRate is the pinned base itself, labelled by its real source:
// Source is the controlled CARRIER/PTAX/CUSTOMS enum (a PTAX row
// literally is the PTAX reference; a CARRIER row is the carrier's base).
func appliedFx(out pricing.Output) *authapi.AppliedFxRate {
	if len(out.FXApplied) == 0 {
		return nil
	}
	f := out.FXApplied[0]
	applied := f.Rate.Mul(decimal.NewFromInt(1).Add(f.Spread))
	return &authapi.AppliedFxRate{
		Label:          f.Source + " " + f.Currency,
		Rate:           applied.String(),
		ReferenceLabel: f.Source,
		ReferenceRate:  f.Rate.String(),
	}
}
