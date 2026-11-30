package pricing_test

// Unit tests for Output.ApplySellEdits (issue #122): the pure recompute
// behind POST /quotes/{id}/edit. Sell substitution, flag stamping, group
// and total re-sums, the pinned-rate USD-display rebuild and the
// out-of-range refusal are all deterministic — no DB needed.

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// editFixture is a two-line priced output: a USD freight line and a BRL
// surcharge, groups and totals consistent with the lines — the shape the
// worker persists in pricing_result_json.
func editFixture() pricing.Output {
	dec := decimal.NewFromInt
	return pricing.Output{
		Status: pricing.StatusComplete,
		Lines: []pricing.Line{
			{
				Category: pricing.CategoryIntlFreight, Group: pricing.GroupInternationalFreight,
				ChargeCode: "OCEAN", Description: "Ocean freight", SourceType: pricing.SourcePrivateTariff,
				Currency: "USD", OriginalAmount: dec(1000), SellOriginal: dec(1150),
				FXRateUsed: dec(5), CostBRL: dec(5000), SellBRL: dec(5750),
				Flags: []string{"MIN_MARKUP_APPLIED"},
			},
			{
				Category: pricing.CategorySurcharge, Group: pricing.GroupLocalFees,
				ChargeCode: "BL", Description: "BL fee", SourceType: pricing.SourceOrgFixedRule,
				Currency: "BRL", OriginalAmount: dec(800), SellOriginal: dec(920),
				FXRateUsed: dec(1), CostBRL: dec(800), SellBRL: dec(920),
				Flags: []string{},
			},
		},
		Groups: []pricing.GroupTotal{
			{Group: pricing.GroupInternationalFreight, Currency: "USD", Cost: dec(1000), Sell: dec(1150)},
			{Group: pricing.GroupLocalFees, Currency: "BRL", Cost: dec(800), Sell: dec(920)},
		},
		TotalCostBRL:  dec(5800),
		FinalPriceBRL: dec(6670),
		InputsHash:    "hash-edit-fixture",
	}
}

// TestApplySellEditsSubstitutes is the core contract: the edited line's
// sells move at its pinned rate with MANUAL_EDIT appended, the untouched
// line is byte-identical, and the source output is not mutated (the
// caller persists a NEW version, never an overwrite).
func TestApplySellEditsSubstitutes(t *testing.T) {
	out := editFixture()
	repriced, err := out.ApplySellEdits(map[int]decimal.Decimal{0: decimal.NewFromInt(1200)}, time.Time{})
	require.NoError(t, err)

	edited := repriced.Lines[0]
	assert.True(t, decimal.NewFromInt(1200).Equal(edited.SellOriginal), "sell_original substituted: %s", edited.SellOriginal)
	assert.True(t, decimal.NewFromInt(6000).Equal(edited.SellBRL), "sell_brl = 1200 x pinned 5.0: %s", edited.SellBRL)
	assert.Contains(t, edited.Flags, pricing.FlagManualEdit)
	assert.Contains(t, edited.Flags, "MIN_MARKUP_APPLIED", "prior flags carry over")

	assert.Equal(t, out.Lines[1], repriced.Lines[1], "the untouched line is identical")
	assert.True(t, decimal.NewFromInt(1150).Equal(out.Lines[0].SellOriginal), "the source output is immutable")
	assert.NotContains(t, out.Lines[0].Flags, pricing.FlagManualEdit, "no shared-backing-array leak")

	assert.True(t, decimal.NewFromInt(5800).Equal(repriced.TotalCostBRL), "costs never move")
	assert.True(t, decimal.NewFromInt(6920).Equal(repriced.FinalPriceBRL), "final = 6000 + 920")
	require.Len(t, repriced.Groups, 2)
	assert.True(t, decimal.NewFromInt(1200).Equal(repriced.Groups[0].Sell), "the USD group re-sums")
	assert.True(t, decimal.NewFromInt(920).Equal(repriced.Groups[1].Sell), "the BRL group keeps its sell")
	assert.Equal(t, "hash-edit-fixture", repriced.InputsHash, "inputs are identical — only sells moved")
}

// TestApplySellEditsRoundsLikeTheEngine: minor-unit amounts pass through
// untouched and sub-minor inputs round half-up — the same convention
// every engine sell follows (the endpoint's wire pattern already keeps
// sub-cent strings out, so this is the guard for direct callers).
func TestApplySellEditsRoundsLikeTheEngine(t *testing.T) {
	out := editFixture()
	repriced, err := out.ApplySellEdits(map[int]decimal.Decimal{
		1: decimal.RequireFromString("920.005"),
	}, time.Time{})
	require.NoError(t, err)
	assert.True(t, decimal.RequireFromString("920.01").Equal(repriced.Lines[1].SellOriginal),
		"half-up to the minor unit: %s", repriced.Lines[1].SellOriginal)
	assert.True(t, decimal.RequireFromString("920.01").Equal(repriced.Lines[1].SellBRL),
		"fx_rate_used 1 keeps BRL in lockstep: %s", repriced.Lines[1].SellBRL)
}

// TestApplySellEditsRange: an index outside the line slice is a caller
// bug — an error, never a silent skip.
func TestApplySellEditsRange(t *testing.T) {
	out := editFixture()
	_, err := out.ApplySellEdits(map[int]decimal.Decimal{2: decimal.NewFromInt(1)}, time.Time{})
	require.Error(t, err)
	_, err = out.ApplySellEdits(map[int]decimal.Decimal{-1: decimal.NewFromInt(1)}, time.Time{})
	require.Error(t, err)
}

// TestApplySellEditsUSDDisplay: when the version carries a USD display,
// the new version's rebuilds off the SAME pinned PTAX rates — never a
// live fetch — so the projection reflects the edited sells.
func TestApplySellEditsUSDDisplay(t *testing.T) {
	out := editFixture()
	pricedAt := time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC) // Wednesday
	pins := []pricing.FXRate{
		{Source: pricing.FXSourcePTAX, Currency: "USD", Date: time.Date(2025, 1, 14, 0, 0, 0, 0, time.UTC), Rate: decimal.NewFromInt(5)},
	}
	display := pricing.BuildUSDDisplay(out.Lines, pins, pricedAt)
	require.NotNil(t, display, "fixture displays: USD pin inside the window")
	out.USDDisplay = display

	repriced, err := out.ApplySellEdits(map[int]decimal.Decimal{0: decimal.NewFromInt(1200)}, pricedAt)
	require.NoError(t, err)
	require.NotNil(t, repriced.USDDisplay, "the display rebuilds off stored pins")
	assert.True(t, decimal.NewFromInt(1200).Equal(repriced.USDDisplay.SellLines[0]),
		"USD line displays its own edited sell: %s", repriced.USDDisplay.SellLines[0])
	assert.Equal(t, display.Rates, repriced.USDDisplay.Rates, "the same stored pins — never re-fetched")

	// The explicit missing-pin state stays missing: an edit must never
	// conjure a live rate to fill it.
	out.USDDisplay = nil
	repriced, err = out.ApplySellEdits(map[int]decimal.Decimal{0: decimal.NewFromInt(1200)}, pricedAt)
	require.NoError(t, err)
	assert.Nil(t, repriced.USDDisplay, "a nil display stays nil")

	// A zero pricing instant cannot evaluate the pin window either —
	// the display collapses to the explicit state rather than lying.
	out.USDDisplay = display
	repriced, err = out.ApplySellEdits(map[int]decimal.Decimal{0: decimal.NewFromInt(1200)}, time.Time{})
	require.NoError(t, err)
	assert.Nil(t, repriced.USDDisplay, "no pricedAt, no display")
}

// TestApplySellEditsMultiLine: several edits in one pass land together —
// the atomicity the endpoint guarantees.
func TestApplySellEditsMultiLine(t *testing.T) {
	out := editFixture()
	repriced, err := out.ApplySellEdits(map[int]decimal.Decimal{
		0: decimal.NewFromInt(2000),
		1: decimal.RequireFromString("100.50"),
	}, time.Time{})
	require.NoError(t, err)
	assert.True(t, decimal.NewFromInt(10000).Equal(repriced.Lines[0].SellBRL))
	assert.True(t, decimal.RequireFromString("100.50").Equal(repriced.Lines[1].SellBRL))
	assert.True(t, decimal.RequireFromString("10100.50").Equal(repriced.FinalPriceBRL))
	assert.Contains(t, repriced.Lines[0].Flags, pricing.FlagManualEdit)
	assert.Contains(t, repriced.Lines[1].Flags, pricing.FlagManualEdit)
}
