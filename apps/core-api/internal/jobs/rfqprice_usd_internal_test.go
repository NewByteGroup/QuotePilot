package jobs

// Unit tests for the pure v2 projection helpers in rfqprice_usd.go. They
// need no database: the pins are plain pricing.FXApplied values.

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

func ptaxPin(currency, rate, spread string) pricing.FXApplied {
	return pricing.FXApplied{
		Source:   pricing.FXSourcePTAX,
		Currency: currency,
		Date:     time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC),
		Rate:     decimal.RequireFromString(rate),
		Spread:   decimal.RequireFromString(spread),
	}
}

func TestUnspreadPTAXPinsIndexesZeroSpreadPTAXOnly(t *testing.T) {
	carrier := pricing.FXApplied{Source: pricing.FXSourceCarrier, Currency: "EUR",
		Rate: decimal.RequireFromString("9"), Spread: decimal.Zero}
	applied := []pricing.FXApplied{
		ptaxPin("USD", "5", "0"),
		ptaxPin("USD", "5.2", "0.02"), // spread copy: carrier-charged cost, not valuation
		ptaxPin("EUR", "6", "0"),
		carrier,
	}

	pins, ok := unspreadPTAXPins(applied)

	require.True(t, ok)
	assert.Len(t, pins, 2)
	assert.True(t, pins["USD"].Equal(decimal.RequireFromString("5")))
	assert.True(t, pins["EUR"].Equal(decimal.RequireFromString("6")))
}

func TestUnspreadPTAXPinsRejectsDuplicateUnspreadPin(t *testing.T) {
	pins, ok := unspreadPTAXPins([]pricing.FXApplied{
		ptaxPin("USD", "5", "0"),
		ptaxPin("USD", "5.1", "0"),
	})

	assert.False(t, ok, "duplicate unspread pins are envelope drift")
	assert.Nil(t, pins)
}

func TestUnspreadPTAXPinsEmptyInput(t *testing.T) {
	pins, ok := unspreadPTAXPins(nil)

	assert.True(t, ok)
	assert.Empty(t, pins)
}
