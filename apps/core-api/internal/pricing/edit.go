package pricing

import (
	"fmt"
	"sort"
	"time"

	"github.com/shopspring/decimal"
)

// edit.go — the pure recompute behind POST /quotes/{id}/edit (issue
// #122): an analyst substitutes sell amounts in each line's ORIGINAL
// currency; everything else derives deterministically from the pins the
// priced version already carries. No I/O, no clock reads — pricedAt is
// an argument like everywhere else in this package.

// ApplySellEdits returns a copy of the priced output with the given
// lines' sells substituted — the whole recompute in one deterministic
// pass:
//
//   - sell_original becomes the analyst amount (minor-unit rounded, the
//     same convention every engine sell follows) and sell_brl re-derives
//     at the line's pinned fx_rate_used — the exact inverse of the
//     engine's sell_brl→sell_original conversion, so untouched lines
//     keep byte-identical values.
//   - Edited lines gain the MANUAL_EDIT flag so the audit view tells a
//     hand-tuned sell from a priced one.
//   - Groups re-sum over the new sells per (payload group, currency);
//     TotalCostBRL re-sums the untouched costs; FinalPriceBRL re-sums
//     the rounded BRL sells — the migration-0002 invariant (final equals
//     the line sum) holds by construction, so no margin formula ever
//     rewrites the final.
//   - The USD display rebuilds off the version's own pinned PTAX rates
//     — never a live fetch. A nil display stays nil (the explicit
//     "not computable" state), and a zero pricedAt filters every pinned
//     rate out through displayPTAX's window, so it collapses to nil too.
//
// edits keys are indexes into o.Lines — the quote_line_items sort_order
// the endpoint resolved each line_item_id to. An out-of-range index is a
// caller bug and earns an error, never a silent skip. Reason and
// assumption vocabularies, the alternatives (whole-option hypotheticals,
// not the customer's quote) and InputsHash carry over unchanged: the
// pricing inputs are identical — only sells moved.
func (o Output) ApplySellEdits(edits map[int]decimal.Decimal, pricedAt time.Time) (Output, error) {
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
		amount := roundMoney(edits[i])
		lines[i].SellOriginal = amount
		lines[i].SellBRL = roundMoney(amount.Mul(lines[i].FXRateUsed))
		// Re-slice before append: Line slices share backing arrays with
		// the untouched output, and an in-place append could write the
		// new flag into a shared slot.
		lines[i].Flags = sortedDedupe(append(append([]string{}, lines[i].Flags...), FlagManualEdit))
	}
	out := o
	out.Lines = lines
	out.Groups = groupTotals(lines)
	out.TotalCostBRL = decimal.Zero
	out.FinalPriceBRL = decimal.Zero
	for _, l := range lines {
		out.TotalCostBRL = out.TotalCostBRL.Add(l.CostBRL)
		out.FinalPriceBRL = out.FinalPriceBRL.Add(l.SellBRL)
	}
	out.USDDisplay = nil
	if o.USDDisplay != nil && !pricedAt.IsZero() {
		out.USDDisplay = BuildUSDDisplay(lines, o.USDDisplay.Rates, pricedAt)
	}
	return out, nil
}
