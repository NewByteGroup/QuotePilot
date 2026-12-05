package webapi

// Pure mapper tests for the version-aware USD composition helpers. The
// endpoint-level proofs live in usd_canonical_integration_test.go; these
// pin the nullable and contract-drift edges without a database.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

func nullDecimal(s string) decimal.NullDecimal {
	return decimal.NewNullDecimal(decimal.RequireFromString(s))
}

// TestCanonicalUSDMoneyNullability: v2 reads the SQL column trio; a NULL
// pair — and any non-v2 envelope — omits every nullable primary field
// together rather than publishing a partial or second-source total.
func TestCanonicalUSDMoneyNullability(t *testing.T) {
	q := quoteRow{totalCostUSD: nullDecimal("100.00"), finalPriceUSD: nullDecimal("115.00")}
	cost, proposal, margin := canonicalUSDMoney(q, pricing.EnvelopeVersion2)
	require.NotNil(t, cost)
	require.NotNil(t, proposal)
	require.NotNil(t, margin)
	assert.Equal(t, authapi.Money{Amount: "100.00", Currency: "USD"}, *cost)
	assert.Equal(t, authapi.Money{Amount: "115.00", Currency: "USD"}, *proposal)
	assert.Equal(t, authapi.Money{Amount: "15.00", Currency: "USD"}, *margin)

	cost, proposal, margin = canonicalUSDMoney(quoteRow{}, pricing.EnvelopeVersion2)
	assert.Nil(t, cost)
	assert.Nil(t, proposal)
	assert.Nil(t, margin)

	cost, proposal, margin = canonicalUSDMoney(q, pricing.EnvelopeVersion1)
	assert.Nil(t, cost, "v1 history never becomes canonical USD by column accident")
	assert.Nil(t, proposal)
	assert.Nil(t, margin)
}

// TestFxRatePins pins the provenance projection: spread survives as the
// fractional pin, v1 may expose legacy CARRIER/CUSTOMS rows, and a v2
// non-PTAX or unknown source is loud contract drift.
func TestFxRatePins(t *testing.T) {
	day := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	out := pricing.Output{
		EnvelopeVersion: pricing.EnvelopeVersion2,
		FXApplied: []pricing.FXApplied{
			{Source: pricing.FXSourcePTAX, Currency: "USD", Date: day, Rate: decimal.RequireFromString("5"), Spread: decimal.Zero},
			{Source: pricing.FXSourcePTAX, Currency: "USD", Date: day, Rate: decimal.RequireFromString("5"), Spread: decimal.RequireFromString("0.02")},
		},
	}
	pins, err := fxRatePins(out)
	require.NoError(t, err)
	require.Len(t, pins, 2)
	assert.Equal(t, authapi.FxRatePinSourcePTAX, pins[0].Source)
	assert.Equal(t, "0", pins[0].Spread)
	assert.Equal(t, "0.02", pins[1].Spread)
	assert.Equal(t, "2026-11-24", pins[1].RateDate.Format("2006-01-02"))

	legacy := out
	legacy.EnvelopeVersion = pricing.EnvelopeVersion1
	legacy.FXApplied[0].Source = pricing.FXSourceCarrier
	pins, err = fxRatePins(legacy)
	require.NoError(t, err)
	assert.Equal(t, authapi.FxRatePinSourceCARRIER, pins[0].Source)

	_, err = fxRatePins(outWithPinSource(pricing.EnvelopeVersion2, pricing.FXSourceCarrier))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `fx pin source "CARRIER" on envelope v2; expected PTAX`)
	_, err = fxRatePins(outWithPinSource(pricing.EnvelopeVersion1, "MICROSERVICE"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `fx pin source "MICROSERVICE"; expected CARRIER, CUSTOMS or PTAX`)
}

func outWithPinSource(version int, source string) pricing.Output {
	return pricing.Output{
		EnvelopeVersion: version,
		FXApplied: []pricing.FXApplied{{
			Source: source, Currency: "USD", Date: time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC),
			Rate: decimal.RequireFromString("5"), Spread: decimal.Zero,
		}},
	}
}

// TestItemFromPricingV2NullColumn: the inbox read aid still reports v2,
// but a NULL canonical column omits both total fields rather than deriving
// a second answer from the blob.
func TestItemFromPricingV2NullColumn(t *testing.T) {
	raw, err := json.Marshal(pricing.Output{
		EnvelopeVersion: pricing.EnvelopeVersion2,
		Status:          pricing.StatusComplete,
	})
	require.NoError(t, err)
	var item authapi.InboxQuote
	require.NoError(t, itemFromPricing(&item, inboxRow{pricingJSON: raw}))
	require.NotNil(t, item.PricingEnvelopeVersion)
	assert.Equal(t, authapi.InboxQuotePricingEnvelopeVersion(2), *item.PricingEnvelopeVersion)
	assert.Nil(t, item.UsdTotal)
	assert.Nil(t, item.EstimatedTotal)
}

// TestPriceItemsV2CanonicalAndProvenance: the compatibility amount and
// #107 alias are the canonical USD sell; originalAmount preserves the
// source-currency net cost untouched for internal audit.
func TestPriceItemsV2CanonicalAndProvenance(t *testing.T) {
	line := pricing.Line{
		Group: pricing.GroupLocalFees, ChargeCode: "THC", Description: "Terminal handling",
		Currency: "EUR", OriginalAmount: decimal.RequireFromString("100.125"),
		CostUSD: decimal.RequireFromString("120.13"), SellUSD: decimal.RequireFromString("130.25"),
	}
	items := priceItems([]pricing.Line{line}, pricing.GroupLocalFees, nil, nil, pricing.EnvelopeVersion2)
	require.Len(t, items, 1)
	item := items[0]
	assert.Equal(t, authapi.Money{Amount: "130.25", Currency: "USD"}, item.Amount)
	require.NotNil(t, item.CostAmountUsd)
	require.NotNil(t, item.SellAmountUsd)
	require.NotNil(t, item.UsdAmount)
	require.NotNil(t, item.OriginalAmount)
	assert.Equal(t, authapi.Money{Amount: "120.13", Currency: "USD"}, *item.CostAmountUsd)
	assert.Equal(t, item.Amount, *item.SellAmountUsd)
	assert.Equal(t, item.Amount, *item.UsdAmount)
	assert.Equal(t, authapi.Money{Amount: "100.125", Currency: "EUR"}, *item.OriginalAmount)
}
