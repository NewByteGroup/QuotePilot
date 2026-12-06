package quotes

// Pure unit tests for quoteRow.approveUSD: the USD trio the approval
// response exposes. No database; the end-to-end path is covered by the
// real-Postgres approve tests.

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
)

func TestApproveUSDProjectsTrioFromColumns(t *testing.T) {
	q := quoteRow{
		totalCostUSD: decimal.NewNullDecimal(decimal.RequireFromString("1000.10")),
		finalUSD:     decimal.NewNullDecimal(decimal.RequireFromString("1250.55")),
	}

	got := q.approveUSD()

	if assert.NotNil(t, got.totalCost) && assert.NotNil(t, got.final) && assert.NotNil(t, got.margin) {
		assert.Equal(t, "1000.10", got.totalCost.Amount)
		assert.Equal(t, "1250.55", got.final.Amount)
		assert.Equal(t, "250.45", got.margin.Amount)
		assert.Equal(t, "USD", got.margin.Currency)
	}
}

func TestApproveUSDNegativeMarginKeepsSign(t *testing.T) {
	q := quoteRow{
		totalCostUSD: decimal.NewNullDecimal(decimal.RequireFromString("100")),
		finalUSD:     decimal.NewNullDecimal(decimal.RequireFromString("90.5")),
	}

	got := q.approveUSD()

	if assert.NotNil(t, got.margin) {
		assert.Equal(t, "-9.50", got.margin.Amount)
	}
}

func TestApproveUSDStaysAbsentWhenEitherColumnIsNull(t *testing.T) {
	cost := decimal.NewNullDecimal(decimal.RequireFromString("10"))
	final := decimal.NewNullDecimal(decimal.RequireFromString("12"))

	for name, q := range map[string]quoteRow{
		"both null":  {},
		"cost only":  {totalCostUSD: cost},
		"final only": {finalUSD: final},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, approveUSD{}, q.approveUSD(),
				"transition-era v1 rows expose no partial USD trio")
		})
	}
}
