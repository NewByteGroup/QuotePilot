package pricing_test

// Unit tests for Output.ApplySellEdits after the USD-canonical inversion
// (spec 2026-12-01): edits are USD sells, BRL derives only from the
// version's pinned unspread PTAX USD row, and the output is immutable.

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// editFixture is a coherent two-line v2 output: a carrier-priced USD
// freight line and a BRL local-fee line. The pinned PTAX USD rate is 5.
func editFixture() pricing.Output {
	pin := pricing.FXApplied{Source: pricing.FXSourcePTAX, Currency: "USD", Date: time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC), Rate: dec("5"), Spread: decimal.Zero}
	return pricing.Output{
		EnvelopeVersion: pricing.EnvelopeVersion2,
		Status:          pricing.StatusComplete,
		Lines: []pricing.Line{
			{
				Category: pricing.CategoryIntlFreight, Group: pricing.GroupInternationalFreight,
				ChargeCode: "OCEAN", Description: "Ocean freight", SourceType: pricing.SourcePrivateTariff,
				Currency: "USD", OriginalAmount: dec("1000"), CostUSD: dec("1020"), SellUSD: dec("1150"),
				CostBRL: dec("5100"), SellBRL: dec("5750"), FXRateUsed: dec("5.10"), Flags: []string{"MIN_MARKUP_APPLIED"},
			},
			{
				Category: pricing.CategorySurcharge, Group: pricing.GroupLocalFees,
				ChargeCode: "BL", Description: "BL fee", SourceType: pricing.SourceOrgFixedRule,
				Currency: "BRL", OriginalAmount: dec("800"), CostUSD: dec("160"), SellUSD: dec("160"),
				CostBRL: dec("800"), SellBRL: dec("800"), FXRateUsed: dec("1"), Flags: []string{},
			},
		},
		Groups: []pricing.GroupTotal{
			{Group: pricing.GroupInternationalFreight, Currency: "USD", Cost: dec("1020"), Sell: dec("1150")},
			{Group: pricing.GroupLocalFees, Currency: "USD", Cost: dec("160"), Sell: dec("160")},
		},
		TotalCostUSD:  dec("1180"),
		FinalPriceUSD: dec("1310"),
		TotalCostBRL:  dec("5900"),
		FinalPriceBRL: dec("6550"),
		FXApplied:     []pricing.FXApplied{pin},
		InputsHash:    "hash-edit-fixture",
	}
}

func TestApplySellEditsSubstitutes(t *testing.T) {
	out := editFixture()
	repriced, err := out.ApplySellEdits(map[int]decimal.Decimal{0: dec("1200")}, time.Time{})
	require.NoError(t, err)

	edited := repriced.Lines[0]
	assert.True(t, dec("1200").Equal(edited.SellUSD), "sell_usd substituted: %s", edited.SellUSD)
	assert.True(t, dec("6000").Equal(edited.SellBRL), "sell_brl = 1200 x pinned 5.0: %s", edited.SellBRL)
	assert.True(t, dec("1020").Equal(edited.CostUSD), "costs never move")
	assert.Contains(t, edited.Flags, pricing.FlagManualEdit)
	assert.Contains(t, edited.Flags, "MIN_MARKUP_APPLIED", "prior flags carry over")

	assert.Equal(t, out.Lines[1], repriced.Lines[1], "the untouched line is identical")
	assert.True(t, dec("1150").Equal(out.Lines[0].SellUSD), "the source output is immutable")
	assert.NotContains(t, out.Lines[0].Flags, pricing.FlagManualEdit, "no shared-backing-array leak")

	assert.True(t, dec("1180").Equal(repriced.TotalCostUSD), "costs never move")
	assert.True(t, dec("1360").Equal(repriced.FinalPriceUSD), "final USD = 1200 + 160")
	assert.True(t, dec("6800").Equal(repriced.FinalPriceBRL), "final BRL = 6000 + 800")
	require.Len(t, repriced.Groups, 2)
	assert.True(t, dec("1200").Equal(repriced.Groups[0].Sell), "the freight group re-sums canonical USD")
	assert.True(t, dec("160").Equal(repriced.Groups[1].Sell), "the local group keeps its sell")
	assert.Equal(t, "hash-edit-fixture", repriced.InputsHash, "inputs are identical — only sells moved")
	assert.Equal(t, out.FXApplied, repriced.FXApplied, "FX pins are preserved exactly")
}

func TestApplySellEditsRoundsLikeTheEngine(t *testing.T) {
	out := editFixture()
	repriced, err := out.ApplySellEdits(map[int]decimal.Decimal{1: dec("100.005")}, time.Time{})
	require.NoError(t, err)
	assert.True(t, dec("100.01").Equal(repriced.Lines[1].SellUSD), "half-up cents: %s", repriced.Lines[1].SellUSD)
	assert.True(t, dec("500.05").Equal(repriced.Lines[1].SellBRL), "derived at pinned 5.0: %s", repriced.Lines[1].SellBRL)
}

func TestApplySellEditsRange(t *testing.T) {
	out := editFixture()
	_, err := out.ApplySellEdits(map[int]decimal.Decimal{2: decimal.NewFromInt(1)}, time.Time{})
	require.Error(t, err)
	_, err = out.ApplySellEdits(map[int]decimal.Decimal{-1: decimal.NewFromInt(1)}, time.Time{})
	require.Error(t, err)
}

func TestApplySellEditsUSDDisplay(t *testing.T) {
	out := editFixture()
	out.USDDisplay = &pricing.USDDisplay{Version: 1, Rates: []pricing.FXRate{{Source: pricing.FXSourcePTAX, Currency: "USD", Date: time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC), Rate: dec("5")}}}

	repriced, err := out.ApplySellEdits(map[int]decimal.Decimal{0: dec("1200")}, time.Time{})
	require.NoError(t, err)
	require.NotNil(t, repriced.USDDisplay, "the transitional display is rebuilt from canonical lines")
	assert.True(t, dec("1200").Equal(repriced.USDDisplay.SellLines[0]))
	assert.True(t, dec("160").Equal(repriced.USDDisplay.SellLines[1]))
	assert.True(t, dec("1180").Equal(repriced.USDDisplay.TotalCost))
	assert.True(t, dec("1360").Equal(repriced.USDDisplay.ProposalTotal))
	assert.Equal(t, out.USDDisplay.Rates, repriced.USDDisplay.Rates, "the same stored pins — never re-fetched")

	out.USDDisplay = nil
	repriced, err = out.ApplySellEdits(map[int]decimal.Decimal{0: dec("1200")}, time.Time{})
	require.NoError(t, err)
	assert.Nil(t, repriced.USDDisplay, "a nil display stays nil")
}

func TestApplySellEditsMultiLine(t *testing.T) {
	out := editFixture()
	repriced, err := out.ApplySellEdits(map[int]decimal.Decimal{
		0: dec("2000"),
		1: dec("100.50"),
	}, time.Time{})
	require.NoError(t, err)
	assert.True(t, dec("10000").Equal(repriced.Lines[0].SellBRL))
	assert.True(t, dec("502.50").Equal(repriced.Lines[1].SellBRL))
	assert.True(t, dec("2100.50").Equal(repriced.FinalPriceUSD))
	assert.True(t, dec("10502.50").Equal(repriced.FinalPriceBRL))
	assert.Contains(t, repriced.Lines[0].Flags, pricing.FlagManualEdit)
	assert.Contains(t, repriced.Lines[1].Flags, pricing.FlagManualEdit)
}
