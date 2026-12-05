package jobs

// White-box unit tests for the worker-side FX seams: the currency
// derivation, the canonical cargo-CIF projection and the v2 provenance
// written to quote_line_items.fx_rate_used. Conversion correctness itself
// is pricing's domain; these tests pin the persistence projection only.

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func TestNeededCurrencies(t *testing.T) {
	fields := map[string]extractedField{
		"cargo_value_currency":         {Value: "usd"},
		"declared_freight_currency":    {Value: "BRL"},
		"declared_insurance_currency":  {Value: "JPY"},
		"modal":                        {Value: "FCL"},
		"not_a_currency_but_confusing": {Value: "EUR"},
	}
	assert.Equal(t, []string{"EUR", "JPY", "USD"}, neededCurrencies(fields))
}

func TestNeededCurrenciesNoKeys(t *testing.T) {
	assert.Equal(t, []string{"EUR", "USD"}, neededCurrencies(map[string]extractedField{"modal": {Value: "FCL"}}))
}

func TestNeededCurrenciesMalformed(t *testing.T) {
	fields := map[string]extractedField{"cargo_value_currency": {Value: "dollars"}}
	assert.Equal(t, []string{"EUR", "USD"}, neededCurrencies(fields))
}

// cifInput is the minimum Input shape cargoCIFColumns reads. DAP import
// with terminal storage requested opens the terminal matrix, so the CIF
// base is applicable even when freight itself is not payable.
func cifInput() pricing.Input {
	return pricing.Input{
		Direction:         pricing.DirectionImport,
		Incoterm:          pricing.IncotermDAP,
		TerminalRequested: true,
		CargoValue:        dec("10000"),
		CargoCurrency:     "USD",
		DeclaredFreight:   &pricing.Money{Amount: dec("1200"), Currency: "USD"},
		QuoteDate:         time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC),
	}
}

func pin(currency, rate, spread string) pricing.FXApplied {
	return pricing.FXApplied{
		Source:   pricing.FXSourcePTAX,
		Currency: currency,
		Date:     time.Date(2026, 3, 13, 0, 0, 0, 0, time.UTC),
		Rate:     dec(rate),
		Spread:   dec(spread),
	}
}

func TestCargoCIFColumnsDeclaredUSD(t *testing.T) {
	in := cifInput()
	in.DeclaredInsurance = &pricing.Money{Amount: dec("300"), Currency: "USD"}
	out := pricing.Output{FXApplied: []pricing.FXApplied{pin("USD", "5", "0")}}

	got := cargoCIFColumns(in, out)
	require.True(t, got.usd.Valid)
	require.True(t, got.brl.Valid)
	assert.True(t, dec("11500").Equal(got.usd.Decimal), "canonical USD CIF: %s", got.usd.Decimal)
	assert.True(t, dec("57500").Equal(got.brl.Decimal), "BRL derives from USD at unspread PTAX 5: %s", got.brl.Decimal)
}

func TestCargoCIFColumnsUsesUnspreadPivot(t *testing.T) {
	in := cifInput()
	in.DeclaredFreight = &pricing.Money{Amount: dec("600"), Currency: "EUR"}
	// Nil insurance is the engine's insurance-or-zero rule, not an absent
	// component. EUR 600 -> BRL 3600 -> USD 720 at 6/5; spread pins are
	// pricing cost provenance and are deliberately ignored.
	out := pricing.Output{FXApplied: []pricing.FXApplied{
		pin("USD", "5", "0"), pin("EUR", "6", "0"), pin("EUR", "6", "0.10"),
	}}

	got := cargoCIFColumns(in, out)
	require.True(t, got.usd.Valid)
	assert.True(t, dec("10720").Equal(got.usd.Decimal), "10000 + 720: %s", got.usd.Decimal)
	assert.True(t, dec("53600").Equal(got.brl.Decimal), "BRL derives after the single USD rounding: %s", got.brl.Decimal)
}

func TestCargoCIFColumnsPayableFreightWins(t *testing.T) {
	in := cifInput()
	in.Incoterm = pricing.IncotermFOB
	in.DeclaredFreight = &pricing.Money{Amount: dec("9999"), Currency: "USD"}
	out := pricing.Output{
		Lines: []pricing.Line{
			{Category: pricing.CategoryIntlFreight, SourceType: pricing.SourcePrivateTariff,
				Currency: "EUR", OriginalAmount: dec("1000")},
			// A fixed fee scoped to freight is commercial sell structure,
			// never the international freight component of customs' CIF base.
			{Category: pricing.CategoryIntlFreight, SourceType: pricing.SourceOrgFixedRule,
				Currency: "USD", OriginalAmount: dec("777")},
		},
		FXApplied: []pricing.FXApplied{pin("USD", "5", "0"), pin("EUR", "6", "0")},
	}

	got := cargoCIFColumns(in, out)
	require.True(t, got.usd.Valid)
	assert.True(t, dec("11200").Equal(got.usd.Decimal), "10000 + payable EUR freight as USD 1200: %s", got.usd.Decimal)
}

func TestCargoCIFColumnsNotComputable(t *testing.T) {
	for name, mutate := range map[string]func(*pricing.Input){
		"missing cargo":      func(in *pricing.Input) { in.CargoValue = decimal.Zero },
		"missing freight":    func(in *pricing.Input) { in.DeclaredFreight = nil },
		"missing eur pin":    func(in *pricing.Input) { in.DeclaredFreight = &pricing.Money{Amount: dec("1"), Currency: "EUR"} },
		"unknown freight fx": func(in *pricing.Input) { in.DeclaredFreight = &pricing.Money{Amount: dec("1"), Currency: "JPY"} },
	} {
		t.Run(name, func(t *testing.T) {
			in := cifInput()
			mutate(&in)
			got := cargoCIFColumns(in, pricing.Output{FXApplied: []pricing.FXApplied{pin("USD", "5", "0")}})
			assert.False(t, got.usd.Valid, name)
			assert.False(t, got.brl.Valid, name)
		})
	}
}

func TestPersistedLineFXRatePivotCombined(t *testing.T) {
	pins := []pricing.FXApplied{pin("USD", "5", "0"), pin("USD", "5", "0.10")}

	carrier, err := persistedLineFXRate(pricing.Line{ChargeCode: "OCEAN", FXRateUsed: dec("5.1")}, pins)
	require.NoError(t, err)
	assert.Equal(t, "1.02", carrier.String(), "carrier numerator 5.1 / unspread USD 5")

	brl, err := persistedLineFXRate(pricing.Line{ChargeCode: "BL", FXRateUsed: dec("1")}, pins)
	require.NoError(t, err)
	assert.Equal(t, "0.2", brl.String(), "BRL numerator 1 / unspread USD 5")
}

func TestPersistedLineFXRateRequiresUSDPin(t *testing.T) {
	_, err := persistedLineFXRate(pricing.Line{ChargeCode: "X", FXRateUsed: dec("1")}, nil)
	require.Error(t, err, "the compatibility column is never fabricated without the pivot denominator")
}
