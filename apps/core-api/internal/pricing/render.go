package pricing

import (
	"sort"

	"github.com/shopspring/decimal"
)

// render.go is the output-shaping layer: candidate → Line conversion,
// deterministic ordering, and set draining. Everything that decides how
// an Output *looks* (never how it is *computed*) lives here.

// passThroughSell is spec §5's "every other line sells at its rounded
// cost", evaluated on the canonical USD cost in v2.
func passThroughSell(c candLine) decimal.Decimal {
	return roundMoney(c.netUSD())
}

// brlMaterialization derives the transitional BRL amount from an
// already cent-rounded canonical USD amount at the unspread pinned PTAX
// USD rate. This is deliberately line-by-line: the header BRL totals
// are sums of these materializations, not a second conversion of the
// USD header (spec 2026-12-01 §v2 top level).
func brlMaterialization(usd, ptaxUSD decimal.Decimal) decimal.Decimal {
	return roundMoney(usd.Mul(ptaxUSD))
}

// toLine renders a priced candidate into an audit Line. OriginalAmount
// is the unconverted source-currency net provenance; CostUSD/SellUSD
// are canonical cent amounts; CostBRL/SellBRL derive from those rounded
// canonical amounts at the same unspread USD pin. SellOriginal stays
// zero in memory because it is v1-only state and has no v2 meaning.
func toLine(c candLine, sellUSD decimal.Decimal) Line {
	costUSD := roundMoney(c.netUSD())
	return Line{
		Category:         c.cat,
		Group:            payloadGroup(c.cat),
		ChargeCode:       c.code,
		Description:      c.desc,
		SourceType:       c.src,
		PrivateTariffID:  c.tariffID,
		PublicSnapshotID: c.snapID,
		CarrierOfferID:   c.offerID,
		Currency:         c.ccy,
		OriginalAmount:   c.net,
		CostUSD:          costUSD,
		SellUSD:          sellUSD,
		CostBRL:          brlMaterialization(costUSD, c.conv.denominator),
		SellBRL:          brlMaterialization(sellUSD, c.conv.denominator),
		FXRateUsed:       c.conv.legacyRate,
		Flags:            sortedDedupe(c.flags),
	}
}

// groupTotals sums canonical USD cost and sell per payload group over
// the emitted payable lines — never alternatives. In v2 there is at
// most one total per payload group and its currency is always USD;
// empty groups are omitted. The map is lookup-only and emission follows
// the fixed commercial group order, so no map order reaches Output.
func groupTotals(lines []Line) []GroupTotal {
	sums := make(map[PayloadGroup]GroupTotal)
	for _, l := range lines {
		t := sums[l.Group]
		t.Group = l.Group
		t.Currency = "USD"
		t.Cost = t.Cost.Add(l.CostUSD)
		t.Sell = t.Sell.Add(l.SellUSD)
		sums[l.Group] = t
	}
	groups := make([]PayloadGroup, 0, len(sums))
	for group := range sums {
		groups = append(groups, group)
	}
	sort.Slice(groups, func(i, j int) bool { return groupOrder(groups[i]) < groupOrder(groups[j]) })
	out := make([]GroupTotal, 0, len(groups))
	for _, group := range groups {
		out = append(out, sums[group])
	}
	return out
}

// groupOrder is the fixed customer-facing group order: international
// freight, local fees, service taxes.
func groupOrder(g PayloadGroup) int {
	switch g {
	case GroupInternationalFreight:
		return 0
	case GroupLocalFees:
		return 1
	default:
		return 2
	}
}

// sortLines orders by category asc then charge_code (spec §2), with
// source and pin as deterministic tiebreakers.
func sortLines(ls []Line) []Line {
	out := make([]Line, len(ls))
	copy(out, ls)
	sort.SliceStable(out, func(i, j int) bool { return lineLess(out[i], out[j]) })
	return out
}

// lineLess is the full output ordering: category, charge code, then
// source/currency/amount/description as deterministic tiebreakers.
func lineLess(a, b Line) bool {
	if a.Category != b.Category {
		return a.Category < b.Category
	}
	if a.ChargeCode != b.ChargeCode {
		return a.ChargeCode < b.ChargeCode
	}
	if a.SourceType != b.SourceType {
		return a.SourceType < b.SourceType
	}
	if a.Currency != b.Currency {
		return a.Currency < b.Currency
	}
	if c := a.OriginalAmount.Cmp(b.OriginalAmount); c != 0 {
		return c < 0
	}
	return a.Description < b.Description
}

// sortedSet drains a string-kind set into an ordered slice so no map
// iteration order can reach the Output.
func sortedSet[T ~string](set map[T]struct{}) []T {
	out := make([]T, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func sortedDedupe(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
