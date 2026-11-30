package pricing

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func usdDisplayLine(currency, cost, sell string) Line {
	return Line{
		Currency:       currency,
		OriginalAmount: d(cost),
		SellOriginal:   d(sell),
	}
}

func usdDisplayRates() []FXRate {
	return []FXRate{
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 3, 13), Rate: d("5")},
		{Source: FXSourcePTAX, Currency: "EUR", Date: day(2026, 3, 13), Rate: d("6.25")},
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 3, 16), Rate: d("6")},
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 3, 1), Rate: d("4")},
		{Source: FXSourceCustoms, Currency: "USD", Date: day(2026, 3, 13), Rate: d("8")},
		{Source: FXSourceCarrier, Currency: "USD", Date: day(2026, 3, 13), Rate: d("7")},
	}
}

func TestBuildUSDDisplayMixedLines(t *testing.T) {
	got := BuildUSDDisplay([]Line{
		usdDisplayLine("USD", "1000", "1150"),
		usdDisplayLine("BRL", "850", "850"),
		usdDisplayLine("BRL", "1400", "1400"),
	}, usdDisplayRates(), ts(2026, 3, 16, 12, 0))

	require.NotNil(t, got)
	assert.Equal(t, usdDisplayVersion, got.Version)
	require.Len(t, got.SellLines, 3)
	requireMoneyEq(t, "USD sell", got.SellLines[0], d("1150"))
	requireMoneyEq(t, "BRL customs sell", got.SellLines[1], d("170"))
	requireMoneyEq(t, "BRL terminal sell", got.SellLines[2], d("280"))
	requireMoneyEq(t, "total cost", got.TotalCost, d("1450"))
	requireMoneyEq(t, "proposal", got.ProposalTotal, d("1600"))
	requireMoneyEq(t, "margin", got.Margin, d("150"))
	require.Len(t, got.Rates, 1)
	assert.Equal(t, FXSourcePTAX, got.Rates[0].Source)
	assert.Equal(t, "USD", got.Rates[0].Currency)
	assert.True(t, got.Rates[0].Date.Equal(day(2026, 3, 13)))
	requireMoneyEq(t, "pinned PTAX", got.Rates[0].Rate, d("5"))
}

func TestBuildUSDDisplayBRLAndEUR(t *testing.T) {
	brl := BuildUSDDisplay([]Line{usdDisplayLine("BRL", "420", "420")},
		[]FXRate{{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 3, 13), Rate: d("5")}},
		ts(2026, 3, 16, 12, 0))
	require.NotNil(t, brl)
	requireMoneyEq(t, "BRL-only sell", brl.ProposalTotal, d("84"))

	eur := BuildUSDDisplay([]Line{usdDisplayLine("EUR", "100", "100")}, usdDisplayRates(),
		ts(2026, 3, 16, 12, 0))
	require.NotNil(t, eur)
	requireMoneyEq(t, "EUR sell", eur.ProposalTotal, d("125"))
	require.Len(t, eur.Rates, 2)
}

func TestBuildUSDDisplayUnavailableIsAllOrNothing(t *testing.T) {
	pricedAt := ts(2026, 3, 16, 12, 0)
	lines := []Line{usdDisplayLine("EUR", "100", "100")}
	assert.Nil(t, BuildUSDDisplay(lines, []FXRate{
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 3, 13), Rate: d("5")},
	}, pricedAt), "missing EUR is not a partial view")

	assert.Nil(t, BuildUSDDisplay([]Line{usdDisplayLine("BRL", "420", "420")}, []FXRate{
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 3, 1), Rate: d("4")},
	}, pricedAt), "out-of-window USD is not enough")
}

func TestBuildUSDDisplayZeroAndHalfUp(t *testing.T) {
	zero := BuildUSDDisplay(nil, nil, ts(2026, 3, 16, 12, 0))
	require.NotNil(t, zero)
	requireMoneyEq(t, "zero cost", zero.TotalCost, d("0"))
	requireMoneyEq(t, "zero proposal", zero.ProposalTotal, d("0"))
	requireMoneyEq(t, "zero margin", zero.Margin, d("0"))

	rounded := BuildUSDDisplay([]Line{
		usdDisplayLine("BRL", "5.025", "5.025"),
		usdDisplayLine("BRL", "5.025", "5.025"),
	}, []FXRate{{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 3, 13), Rate: d("5")}},
		ts(2026, 3, 16, 12, 0))
	require.NotNil(t, rounded)
	requireMoneyEq(t, "line half-up", rounded.SellLines[0], d("1.01"))
	requireMoneyEq(t, "summed halves", rounded.ProposalTotal, d("2.02"))
}

func TestQuoteUSDDisplayCompatibility(t *testing.T) {
	usdOnly := Output{
		Status: StatusComplete,
		Lines:  []Line{usdDisplayLine("USD", "100", "115")},
	}
	derived := usdOnly.QuoteUSDDisplay()
	require.NotNil(t, derived)
	requireMoneyEq(t, "historical USD sell", derived.ProposalTotal, d("115"))
	assert.Empty(t, derived.Rates)

	mixed := Output{
		Status: StatusComplete,
		Lines:  []Line{usdDisplayLine("BRL", "420", "420")},
	}
	assert.Nil(t, mixed.QuoteUSDDisplay(), "historical mixed lines never derive a display")

	pinned := BuildUSDDisplay(usdOnly.Lines, nil, time.Time{})
	require.NotNil(t, pinned)
	pinned.Version++
	usdOnly.USDDisplay = pinned
	assert.Nil(t, usdOnly.QuoteUSDDisplay(), "stored envelope version mismatch is unreadable")

	pinned.Version = usdDisplayVersion
	pinned.SellLines = append(pinned.SellLines, decimal.NewFromInt(1))
	assert.Nil(t, usdOnly.QuoteUSDDisplay(), "stored line count must match payable lines")
}
