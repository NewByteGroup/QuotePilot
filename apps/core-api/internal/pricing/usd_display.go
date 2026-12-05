package pricing

import (
	"sort"
	"time"

	"github.com/shopspring/decimal"
)

const usdDisplayVersion = 1
const usdDisplayWindowDays = 14

// USDDisplay is the pinned internal USD equivalent stored with a quote
// version. It is display-only and never replaces the original-currency
// commercial amounts.
type USDDisplay struct {
	Version       int               `json:"version"`
	Rates         []FXRate          `json:"rates"`
	SellLines     []decimal.Decimal `json:"sell_lines"`
	TotalCost     decimal.Decimal   `json:"total_cost"`
	ProposalTotal decimal.Decimal   `json:"proposal_total"`
	Margin        decimal.Decimal   `json:"margin"`
}

// USDDisplayCurrencies returns sorted PTAX currencies required by non-USD lines.
func USDDisplayCurrencies(lines []Line) []string {
	set := make(map[string]bool)
	for _, line := range lines {
		if line.Currency == "USD" {
			continue
		}
		set["USD"] = true
		if line.Currency != "BRL" {
			set[line.Currency] = true
		}
	}
	currencies := make([]string, 0, len(set))
	for currency := range set {
		currencies = append(currencies, currency)
	}
	sort.Strings(currencies)
	return currencies
}

func displayPTAX(rates []FXRate, currency string, pricedAt time.Time) (FXRate, bool) {
	cutoff := prevBusinessDay(pricedAt)
	since := pricedAt.UTC().Truncate(24*time.Hour).AddDate(0, 0, -usdDisplayWindowDays)
	var best FXRate
	for _, rate := range rates {
		day := rate.Date.UTC().Truncate(24 * time.Hour)
		if rate.Source != FXSourcePTAX || rate.Currency != currency || !rate.Rate.IsPositive() ||
			day.After(cutoff) || day.Before(since) {
			continue
		}
		if best.Date.IsZero() || day.After(best.Date) {
			best = rate
			best.Date = day
		}
	}
	return best, !best.Date.IsZero()
}

func usdAmount(amount decimal.Decimal, currency string, rates map[string]decimal.Decimal) decimal.Decimal {
	if currency == "USD" {
		return amount.Round(2)
	}
	if currency != "BRL" {
		amount = amount.Mul(rates[currency])
	}
	return amount.DivRound(rates["USD"], 2)
}

// BuildUSDDisplay produces an all-or-nothing USD projection without changing pricing.
func BuildUSDDisplay(lines []Line, rates []FXRate, pricedAt time.Time) *USDDisplay {
	currencies := USDDisplayCurrencies(lines)
	display := &USDDisplay{
		Version:   usdDisplayVersion,
		Rates:     make([]FXRate, 0, len(currencies)),
		SellLines: make([]decimal.Decimal, 0, len(lines)),
	}
	byCurrency := make(map[string]decimal.Decimal, len(currencies))
	for _, currency := range currencies {
		rate, ok := displayPTAX(rates, currency, pricedAt)
		if !ok {
			return nil
		}
		display.Rates = append(display.Rates, rate)
		byCurrency[currency] = rate.Rate
	}
	for _, line := range lines {
		cost := usdAmount(line.OriginalAmount, line.Currency, byCurrency)
		sell := usdAmount(line.SellOriginal, line.Currency, byCurrency)
		display.SellLines = append(display.SellLines, sell)
		display.TotalCost = display.TotalCost.Add(cost)
		display.ProposalTotal = display.ProposalTotal.Add(sell)
	}
	display.Margin = display.ProposalTotal.Sub(display.TotalCost)
	return display
}

// QuoteUSDDisplay returns a compatible stored projection. For v2 the
// projection is a straight read of the canonical USD lines and pins —
// never a second conversion. For v1 it preserves the historical
// original-currency projection behavior, including the rate-free USD-only
// fallback for old rows.
func (o Output) QuoteUSDDisplay() *USDDisplay {
	if o.USDDisplay != nil {
		if o.USDDisplay.Version != usdDisplayVersion || len(o.USDDisplay.SellLines) != len(o.Lines) {
			return nil
		}
		return o.USDDisplay
	}
	if o.Status != StatusComplete {
		return nil
	}
	if o.EnvelopeVersion == EnvelopeVersion2 {
		return canonicalUSDDisplay(o.Lines, ptaxPinRates(o.FXApplied))
	}
	if len(USDDisplayCurrencies(o.Lines)) != 0 {
		return nil
	}
	return BuildUSDDisplay(o.Lines, nil, time.Time{})
}

// ptaxPinRates projects unique PTAX pins back to FXRate rows for the
// transitional display shape. Spread is intentionally dropped because
// USDDisplay.Rates has no spread member; dedupe keeps one row per
// (currency, date, rate) even when carrier and unspread uses both pin
// the same PTAX row.
func ptaxPinRates(pins []FXApplied) []FXRate {
	type key struct {
		currency string
		date     time.Time
		rate     string
	}
	seen := make(map[key]struct{}, len(pins))
	out := make([]FXRate, 0, len(pins))
	for _, pin := range pins {
		if pin.Source != FXSourcePTAX {
			continue
		}
		day := pin.Date.UTC().Truncate(24 * time.Hour)
		k := key{pin.Currency, day, pin.Rate.String()}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, FXRate{Source: pin.Source, Currency: pin.Currency, Date: day, Rate: pin.Rate})
	}
	sort.Slice(out, func(i, j int) bool {
		return rateLess(out[i].Source, out[i].Currency, out[i].Date, out[j].Source, out[j].Currency, out[j].Date)
	})
	return out
}
