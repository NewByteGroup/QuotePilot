package jobs

// rfqprice_usd.go — S3b's USD-canonical persistence projections. The
// engine owns pricing; these helpers only re-read the priced output and
// its pinned PTAX provenance into the transition columns migration 0024
// adds. No rate is re-resolved and no live conversion ever happens here.

import (
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// cargoCIFAmounts is the pair of transition columns for the declared
// CIF base. Invalid means "not computable": both columns stay NULL, the
// only honest representation in spec 2026-12-01.
type cargoCIFAmounts struct {
	usd decimal.NullDecimal
	brl decimal.NullDecimal
}

// cargoCIFColumns recomputes the canonical declared-CIF policy from
// Input plus the completed Output. We deliberately keep this
// seam in L2 rather than widening the engine contract: cargo CIF is a
// persistence/read-model materialization, while Output remains the pure
// pricing envelope. The policy is the engine's exactly: goods + payable
// freight net (or declared freight when freight is not payable) +
// declared insurance-or-zero, each converted through the unspread PTAX
// pivot, with rounding once after the sum. cargo_cif_brl then derives
// from the rounded USD total at the unspread USD pin.
func cargoCIFColumns(in pricing.Input, out pricing.Output) cargoCIFAmounts {
	usd, ok := canonicalCIFUSD(in, out)
	if !ok {
		return cargoCIFAmounts{}
	}
	pins, ok := unspreadPTAXPins(out.FXApplied)
	if !ok {
		return cargoCIFAmounts{}
	}
	usdPin, ok := pins["USD"]
	if !ok || !usdPin.IsPositive() {
		return cargoCIFAmounts{}
	}
	brl := usd.Mul(usdPin).Round(2)
	return cargoCIFAmounts{
		usd: decimal.NullDecimal{Decimal: usd, Valid: true},
		brl: decimal.NullDecimal{Decimal: brl, Valid: true},
	}
}

// canonicalCIFUSD sums the unrounded converted components and rounds
// half-up once. The stored column is the declared valuation basis whenever
// it is computable; it is not conditional on the terminal-storage matrix
// row that also consumes a CIF base. A known-zero component resolves no
// rate; absent cargo or absent required declared freight makes the base
// not computable. Nil insurance is the engine's insurance-or-zero rule,
// not absent input.
func canonicalCIFUSD(in pricing.Input, out pricing.Output) (decimal.Decimal, bool) {
	if in.CargoValue.IsZero() {
		return decimal.Zero, false
	}
	pins, ok := unspreadPTAXPins(out.FXApplied)
	if !ok {
		return decimal.Zero, false
	}
	total, ok := convertCIFComponent(in.CargoValue, in.CargoCurrency, pins)
	if !ok {
		return decimal.Zero, false
	}
	freight := freightCIFLines(out.Lines)
	if len(freight) == 0 && in.DeclaredFreight == nil {
		return decimal.Zero, false
	}
	for _, line := range freight {
		converted, ok := convertCIFComponent(line.OriginalAmount, line.Currency, pins)
		if !ok {
			return decimal.Zero, false
		}
		total = total.Add(converted)
	}
	if len(freight) == 0 {
		converted, ok := convertCIFComponent(in.DeclaredFreight.Amount, in.DeclaredFreight.Currency, pins)
		if !ok {
			return decimal.Zero, false
		}
		total = total.Add(converted)
	}
	if in.DeclaredInsurance != nil {
		converted, ok := convertCIFComponent(in.DeclaredInsurance.Amount, in.DeclaredInsurance.Currency, pins)
		if !ok {
			return decimal.Zero, false
		}
		total = total.Add(converted)
	}
	return total.Round(2), true
}

// freightCIFLines selects only the winning freight candidates — never
// alternatives, because they are not Output.Lines, and never org fixed
// fees merely scoped to the freight category. Those fixed fees are sell
// lines but are not the international freight component of customs'
// CIF valuation base.
func freightCIFLines(lines []pricing.Line) []pricing.Line {
	out := make([]pricing.Line, 0, len(lines))
	for _, line := range lines {
		if line.Category != pricing.CategoryIntlFreight {
			continue
		}
		if line.SourceType == pricing.SourcePrivateTariff || line.SourceType == pricing.SourceCarrierOffer {
			out = append(out, line)
		}
	}
	return out
}

// convertCIFComponent converts one source component through the exact
// unspread PTAX pivot. The intermediate BRL amount is never rounded;
// only the summed CIF total rounds to cents.
func convertCIFComponent(amount decimal.Decimal, currency string, pins map[string]decimal.Decimal) (decimal.Decimal, bool) {
	if amount.IsZero() {
		return decimal.Zero, true
	}
	usdPin, ok := pins["USD"]
	if !ok || !usdPin.IsPositive() {
		return decimal.Zero, false
	}
	numerator := decimal.NewFromInt(1)
	switch currency {
	case "BRL":
	case "USD":
		numerator = usdPin
	default:
		pin, ok := pins[currency]
		if !ok || !pin.IsPositive() {
			return decimal.Zero, false
		}
		numerator = pin
	}
	return amount.Mul(numerator).Div(usdPin), true
}

// unspreadPTAXPins indexes the PTAX pins usable for valuation — spread
// zero only. The same row may additionally appear with the organization
// spread for carrier-charged lines; that spread is part of pricing cost,
// never of the declared CIF valuation. Duplicate unspread pins for one
// currency are envelope drift, so the caller treats the base as not
// computable rather than guessing.
func unspreadPTAXPins(applied []pricing.FXApplied) (map[string]decimal.Decimal, bool) {
	pins := make(map[string]decimal.Decimal, len(applied))
	for _, pin := range applied {
		if pin.Source != pricing.FXSourcePTAX || !pin.Spread.IsZero() {
			continue
		}
		if _, exists := pins[pin.Currency]; exists {
			return nil, false
		}
		pins[pin.Currency] = pin.Rate
	}
	return pins, true
}

// persistedLineFXRate is the numeric written to the legacy
// quote_line_items.fx_rate_used column for v2. The envelope's
// fx_rate_used remains the BRL-per-source numerator required by the v2
// blob contract, but one numeric cannot describe both PTAX legs. The
// most honest single factor for the persisted compatibility column is
// therefore the pivot-combined effective USD-per-source-unit multiplier:
// numerator / unspread PTAX USD, rounded only because numeric(10,6)
// cannot hold more precision. It is provenance and must never feed
// pricing; on v2 rows the column is therefore USD per source unit (6 dp),
// while v1 rows hold BRL per source unit and only the envelope version in
// the blob tells them apart. fx_rates_applied_json carries the two-legged truth.
func persistedLineFXRate(line pricing.Line, applied []pricing.FXApplied) (decimal.Decimal, error) {
	pins, ok := unspreadPTAXPins(applied)
	if !ok {
		return decimal.Zero, fmt.Errorf("jobs: rfq_price: duplicate unspread PTAX pins")
	}
	usdPin, ok := pins["USD"]
	if !ok || !usdPin.IsPositive() {
		return decimal.Zero, fmt.Errorf("jobs: rfq_price: missing unspread PTAX USD pin for line %q", line.ChargeCode)
	}
	return line.FXRateUsed.Div(usdPin).Round(6), nil
}
