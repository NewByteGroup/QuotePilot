package pricing

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/shopspring/decimal"
)

// edit.go — the pure recompute behind POST /quotes/{id}/edit (issue
// #122, inverted by spec 2026-12-01): for envelope v2 an analyst
// substitutes USD sell amounts; everything else derives deterministically
// from the pins the priced version already carries. No I/O, no clock
// reads, no live FX — pricedAt remains in the signature for the existing
// caller seam but is not needed by the pinned conversion.

// ErrLegacyEnvelopeEdit is the typed refusal the edit endpoint maps to
// 422 validation_failed. A v1 draft must be reprocessed into a v2 draft;
// editing it would create mixed original-currency/USD semantics.
var ErrLegacyEnvelopeEdit = errors.New("pricing: envelope v1 sell edits refused; reprocess to envelope v2")

// ApplySellEdits returns a copy of the priced v2 output with the given
// lines' USD sells substituted — the whole recompute in one deterministic
// pass:
//
//   - sell_usd becomes the analyst amount cent-rounded; sell_brl derives
//     at the version's pinned unspread PTAX USD rate.
//   - Edited lines gain MANUAL_EDIT. Costs, provenance, source pins,
//     InputsHash, FX pins, reasons, assumptions and alternatives carry
//     over unchanged.
//   - Groups and both currency total pairs re-sum from the lines, so
//     each currency's line-sum invariant holds independently.
//
// edits keys are indexes into o.Lines — the quote_line_items sort_order
// the endpoint resolved each line_item_id to. An out-of-range index is a
// caller bug and earns an error, never a silent skip. A v1 or unknown
// envelope is refused rather than reinterpreted.
func (o Output) ApplySellEdits(edits map[int]decimal.Decimal, pricedAt time.Time) (Output, error) {
	if o.EnvelopeVersion != EnvelopeVersion2 {
		if o.EnvelopeVersion == 0 || o.EnvelopeVersion == EnvelopeVersion1 {
			return Output{}, ErrLegacyEnvelopeEdit
		}
		return Output{}, fmt.Errorf("pricing: unknown envelope_version %d; expected 2 for sell edits", o.EnvelopeVersion)
	}
	idxs := make([]int, 0, len(edits))
	for i := range edits {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	lines := make([]Line, len(o.Lines))
	copy(lines, o.Lines)
	for _, i := range idxs {
		if i < 0 || i >= len(lines) {
			return Output{}, fmt.Errorf("pricing: sell edit index %d out of range (%d lines)", i, len(lines))
		}
	}

	var usdPin decimal.Decimal
	if len(edits) > 0 {
		pin, err := pinnedUSDConversionRate(o.FXApplied)
		if err != nil {
			return Output{}, err
		}
		usdPin = pin
	}
	for _, i := range idxs {
		amount := roundMoney(edits[i])
		lines[i].SellUSD = amount
		lines[i].SellBRL = brlMaterialization(amount, usdPin)
		// Re-slice before append: Line slices share backing arrays with
		// the untouched output, and an in-place append could write the
		// new flag into a shared slot.
		lines[i].Flags = sortedDedupe(append(append([]string{}, lines[i].Flags...), FlagManualEdit))
	}
	out := o
	out.Lines = lines
	out.Groups = groupTotals(lines)
	out.recomputeTotals()
	if o.USDDisplay != nil {
		out.USDDisplay = canonicalUSDDisplay(lines, o.USDDisplay.Rates)
	}
	return out, nil
}

// recomputeTotals rebuilds the four independent header invariants from
// rounded line amounts after an edit.
func (o *Output) recomputeTotals() {
	o.TotalCostUSD = decimal.Zero
	o.FinalPriceUSD = decimal.Zero
	o.TotalCostBRL = decimal.Zero
	o.FinalPriceBRL = decimal.Zero
	for _, l := range o.Lines {
		o.TotalCostUSD = o.TotalCostUSD.Add(l.CostUSD)
		o.FinalPriceUSD = o.FinalPriceUSD.Add(l.SellUSD)
		o.TotalCostBRL = o.TotalCostBRL.Add(l.CostBRL)
		o.FinalPriceBRL = o.FinalPriceBRL.Add(l.SellBRL)
	}
}

// pinnedUSDConversionRate finds the single unspread PTAX USD pin a v2
// version must carry before any nonzero payable line can derive its BRL
// transition values. Multiple or absent pins are contract drift: the
// edit path must fail rather than guess at a rate.
func pinnedUSDConversionRate(pins []FXApplied) (decimal.Decimal, error) {
	var rate decimal.Decimal
	count := 0
	for _, pin := range pins {
		if pin.Source != FXSourcePTAX || pin.Currency != "USD" || !pin.Spread.IsZero() {
			continue
		}
		rate = pin.Rate
		count++
	}
	if count != 1 {
		return decimal.Zero, fmt.Errorf("pricing: v2 sell edit requires exactly one unspread PTAX USD pin, got %d", count)
	}
	if !rate.IsPositive() {
		return decimal.Zero, fmt.Errorf("pricing: non-positive pinned PTAX USD rate %s", rate)
	}
	return rate, nil
}

// canonicalUSDDisplay projects the already-canonical USD line amounts
// into the transitional USDDisplay shape. It performs no conversion and
// is never a second source of truth: every number is a line sum.
func canonicalUSDDisplay(lines []Line, rates []FXRate) *USDDisplay {
	display := &USDDisplay{
		Version:   usdDisplayVersion,
		Rates:     append([]FXRate{}, rates...),
		SellLines: make([]decimal.Decimal, 0, len(lines)),
	}
	for _, line := range lines {
		display.SellLines = append(display.SellLines, line.SellUSD)
		display.TotalCost = display.TotalCost.Add(line.CostUSD)
		display.ProposalTotal = display.ProposalTotal.Add(line.SellUSD)
	}
	display.Margin = display.ProposalTotal.Sub(display.TotalCost)
	return display
}
