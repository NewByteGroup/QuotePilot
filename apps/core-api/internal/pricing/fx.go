package pricing

import (
	"sort"
	"time"

	"github.com/shopspring/decimal"
)

// fxResolver resolves the canonical PTAX conversion pins (spec
// 2026-12-01 D2/D6). The lookup is anchored at PricedAt, targets the
// previous business day and accepts the newest positive PTAX row inside
// the inclusive 14-calendar-day window — exactly displayPTAX's policy,
// promoted from display projection to pricing basis. CARRIER and
// CUSTOMS rows may still be present in Input for historical readers,
// but never participate in v2 conversion.
type fxResolver struct {
	rates       []FXRate
	pricedAt    time.Time
	spread      decimal.Decimal
	applied     []FXApplied
	appliedSeen map[string]struct{}
	missing     map[string]bool
	ptaxUsed    bool
	usdRate     FXRate
	usdOK       bool
	usdLookedUp bool
}

func newFXResolver(in Input) *fxResolver {
	rates := make([]FXRate, len(in.FXRates))
	copy(rates, in.FXRates)
	sort.Slice(rates, func(i, j int) bool {
		return rateLess(rates[i].Source, rates[i].Currency, rates[i].Date,
			rates[j].Source, rates[j].Currency, rates[j].Date)
	})
	return &fxResolver{
		rates:       rates,
		pricedAt:    in.PricedAt,
		spread:      in.FXSafetySpread,
		appliedSeen: make(map[string]struct{}),
		missing:     make(map[string]bool),
	}
}

// rateLess is the (source, currency, date) ordering shared by the raw
// rate table and the applied-rate audit view.
func rateLess(srcA, ccyA string, dA time.Time, srcB, ccyB string, dB time.Time) bool {
	if srcA != srcB {
		return srcA < srcB
	}
	if ccyA != ccyB {
		return ccyA < ccyB
	}
	return dA.Before(dB)
}

// fxConversion is one original-currency-to-USD conversion path.
// Numerator is BRL per source unit (exactly 1 for BRL), already
// including the carrier safety spread when that path applies;
// denominator is the pinned BRL-per-USD PTAX row without spread.
// legacyRate is the v1-compatible numerator materialization stored on
// the line for provenance; it is never a USD conversion factor.
type fxConversion struct {
	numerator   decimal.Decimal
	denominator decimal.Decimal
	legacyRate  decimal.Decimal
}

// usd converts amount without rounding the intermediate BRL pivot as a
// separate pricing input: the multiplication and division are one pivot
// expression, and only the materialized cent amount is rounded later.
func (c fxConversion) usd(amount decimal.Decimal) decimal.Decimal {
	return amount.Mul(c.numerator).Div(c.denominator)
}

// resolve returns the conversion for one candidate and the flags to
// stamp on its line. Carrier-charged candidates multiply a non-BRL
// numerator by (1 + fx_safety_spread); because the same PTAX row is the
// USD numerator and denominator for a USD charge, those legs cancel and
// the charge still takes exactly amount × (1 + spread). BRL never takes
// the spread. The unspread USD pin is always required so transitional
// BRL amounts can derive honestly.
func (r *fxResolver) resolve(carrierPath bool, currency string) (fxConversion, []string, bool) {
	var numeratorRate FXRate
	numeratorNeeded := currency != "BRL"
	numeratorOK := true
	if numeratorNeeded {
		numeratorRate, numeratorOK = r.ptax(currency)
	}
	usdRate, usdOK := r.usdDenominator()
	if !numeratorOK || !usdOK {
		return fxConversion{}, nil, false
	}

	numerator := decimal.NewFromInt(1)
	spread := decimal.Zero
	if numeratorNeeded {
		if carrierPath {
			spread = r.spread
		}
		numerator = withSpread(numeratorRate.Rate, spread)
		r.record(numeratorRate, spread)
	}
	r.record(usdRate, decimal.Zero)
	conv := fxConversion{
		numerator:   numerator,
		denominator: usdRate.Rate,
		legacyRate:  numerator,
	}
	if numeratorNeeded {
		return conv, conversionFlags(r.pricedAt, numeratorRate, usdRate), true
	}
	return conv, conversionFlags(r.pricedAt, usdRate), true
}

// ptax returns the newest acceptable PTAX row for currency under the
// canonical window. A missing row is a generic MISSING_FX currency gap;
// there is no live-rate or CARRIER/CUSTOMS substitute in v2.
func (r *fxResolver) ptax(currency string) (FXRate, bool) {
	rate, ok := displayPTAX(r.rates, currency, r.pricedAt)
	if !ok {
		r.missing[currency] = true
		return FXRate{}, false
	}
	r.ptaxUsed = true
	return rate, true
}

// usdDenominator resolves the single USD pin once per pricing run. It
// is deliberately unspread: the pin both cancels the USD pivot leg and
// derives transitional BRL materializations from canonical USD amounts.
func (r *fxResolver) usdDenominator() (FXRate, bool) {
	if r.usdLookedUp {
		return r.usdRate, r.usdOK
	}
	r.usdLookedUp = true
	r.usdRate, r.usdOK = r.ptax("USD")
	return r.usdRate, r.usdOK
}

// record appends to FXApplied deduped by the full applied tuple — the
// same PTAX row legitimately appears with spread zero and with the org
// spread because non-carrier/denominator and carrier-numerator uses are
// different multipliers (spec 2026-12-01 §v2 groups and FX pins).
func (r *fxResolver) record(rate FXRate, spread decimal.Decimal) {
	key := rate.Source + "|" + rate.Currency + "|" +
		rate.Date.UTC().Truncate(24*time.Hour).Format(time.RFC3339) + "|" +
		rate.Rate.String() + "|" + spread.String()
	if _, seen := r.appliedSeen[key]; seen {
		return
	}
	r.appliedSeen[key] = struct{}{}
	r.applied = append(r.applied, FXApplied{
		Source:   rate.Source,
		Currency: rate.Currency,
		Date:     rate.Date.UTC().Truncate(24 * time.Hour),
		Rate:     rate.Rate,
		Spread:   spread,
	})
}

// appliedRates returns the deduped applied rates sorted by (source,
// currency, date, spread) so no map order reaches the output.
func (r *fxResolver) appliedRates() []FXApplied {
	out := make([]FXApplied, len(r.applied))
	copy(out, r.applied)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rateLess(a.Source, a.Currency, a.Date, b.Source, b.Currency, b.Date) {
			return true
		}
		if rateLess(b.Source, b.Currency, b.Date, a.Source, a.Currency, a.Date) {
			return false
		}
		return a.Spread.Cmp(b.Spread) < 0
	})
	return out
}

// missingCurrencies returns sorted MISSING_FX reason currencies.
func (r *fxResolver) missingCurrencies() []string {
	out := make([]string, 0, len(r.missing))
	for c := range r.missing {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func withSpread(rate, spread decimal.Decimal) decimal.Decimal {
	return rate.Mul(decimal.NewFromInt(1).Add(spread))
}

// conversionFlags preserves the v1 audit flag vocabulary where it still
// applies: any pinned PTAX row older than one business day before the
// pricing anchor marks STALE_FX. FX_FALLBACK is not emitted in v2
// because there is no carrier-rate path to fall back from.
func conversionFlags(pricedAt time.Time, rates ...FXRate) []string {
	for _, rate := range rates {
		if businessDaysBetween(rate.Date, pricedAt) > 1 {
			return []string{FlagStaleFX}
		}
	}
	return nil
}

// staleFlag is retained for the v1 reader/test vocabulary. v2 uses
// conversionFlags directly because a conversion has numerator and
// denominator pins rather than one effective rate.
func staleFlag(rate FXRate, quoteDate time.Time) []string {
	if businessDaysBetween(rate.Date, quoteDate) > 1 {
		return []string{FlagStaleFX}
	}
	return nil
}

// prevBusinessDay steps one business day back from d, skipping weekend
// days only — holidays need a calendar the MVP does not have. Holiday
// gaps are instead covered by the canonical window selecting the newest
// available prior bulletin.
func prevBusinessDay(d time.Time) time.Time {
	day := d.UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		day = day.AddDate(0, 0, -1)
	}
	return day
}

// businessDaysBetween counts business days strictly after a up to b
// inclusive of b's own weekday; a is assumed <= b.
func businessDaysBetween(a, b time.Time) int {
	day := a.UTC().Truncate(24 * time.Hour)
	end := b.UTC().Truncate(24 * time.Hour)
	n := 0
	for day.Before(end) {
		day = day.AddDate(0, 0, 1)
		if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			continue
		}
		if !day.After(end) {
			n++
		}
	}
	return n
}
