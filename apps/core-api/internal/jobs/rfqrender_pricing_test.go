package jobs

// White-box unit tests for decodeRenderPricing — the pinned sell-side
// projection the customer PDF consumes (RFC-001 §5/6). JSON literals
// cover the mapping and every drift shape real Postgres cannot reach
// without planting invalid pricing output.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDecodeRenderPricingMapsGroupsAndLines: two currencies sharing one
// payload group, a multi-line bucket and an explicit zero sale all keep
// the pinned order and values verbatim.
func TestDecodeRenderPricingMapsGroupsAndLines(t *testing.T) {
	raw := []byte(`{
		"status": "COMPLETE",
		"warnings": ["CARRIER_OFFER_EXPIRED_FALLBACK"],
		"assumptions": ["TAXES_EXCLUDED"],
		"lines": [
			{"group": "INTERNATIONAL_FREIGHT", "currency": "USD",
			 "description": "Ocean freight", "sell_original": "1033.03"},
			{"group": "INTERNATIONAL_FREIGHT", "currency": "EUR",
			 "description": "Freight surcharge", "sell_original": "0"},
			{"group": "LOCAL_FEES", "currency": "BRL",
			 "description": "Handling", "sell_original": "1750.45"},
			{"group": "LOCAL_FEES", "currency": "BRL",
			 "description": "Terminal fee", "sell_original": "210.10"}
		],
		"groups": [
			{"group": "INTERNATIONAL_FREIGHT", "currency": "USD", "sell": "1033.03"},
			{"group": "INTERNATIONAL_FREIGHT", "currency": "EUR", "sell": "0"},
			{"group": "LOCAL_FEES", "currency": "BRL", "sell": "1960.55"}
		]
	}`)

	doc, err := decodeRenderPricing(raw, 4)
	require.NoError(t, err)
	assert.Equal(t, []string{"CARRIER_OFFER_EXPIRED_FALLBACK"}, doc.warnings)
	assert.Equal(t, []string{"TAXES_EXCLUDED"}, doc.assumptions)
	require.Len(t, doc.groups, 3)

	usd := doc.groups[0]
	assert.Equal(t, "INTERNATIONAL_FREIGHT", usd.Group)
	assert.Equal(t, "USD", usd.Currency)
	assert.Equal(t, "1033.03", usd.SellOriginal.String())
	require.Len(t, usd.Lines, 1)
	assert.Equal(t, "Ocean freight", usd.Lines[0].Description)

	eur := doc.groups[1]
	assert.Equal(t, "EUR", eur.Currency)
	assert.Equal(t, "0", eur.SellOriginal.String(), "an explicit zero stays valid")
	require.Len(t, eur.Lines, 1)
	assert.Equal(t, "0", eur.Lines[0].SellOriginal.String())

	brl := doc.groups[2]
	assert.Equal(t, "LOCAL_FEES", brl.Group)
	assert.Equal(t, "1960.55", brl.SellOriginal.String())
	require.Len(t, brl.Lines, 2, "both BRL rows land in the same bucket in order")
	assert.Equal(t, "Handling", brl.Lines[0].Description)
	assert.Equal(t, "Terminal fee", brl.Lines[1].Description)
}

// TestDecodeRenderPricingDrift: every drift shape fails loudly — a
// missing/null sell, a line count that does not match the persisted
// rows, a group without a subtotal, a duplicate subtotal and priced
// lines no group covers.
func TestDecodeRenderPricingDrift(t *testing.T) {
	cases := map[string]struct {
		raw       string
		lineCount int
	}{
		"omitted_sale": {
			`{"lines":[{"group":"LOCAL_FEES","currency":"BRL","description":"x"}],
			  "groups":[{"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"}]}`, 1},
		"null_sale": {
			`{"lines":[{"group":"LOCAL_FEES","currency":"BRL","description":"x","sell_original":null}],
			  "groups":[{"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"}]}`, 1},
		"missing_currency": {
			`{"lines":[{"group":"LOCAL_FEES","description":"x","sell_original":"10.00"}],
			  "groups":[{"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"}]}`, 1},
		"line_count_mismatch": {
			`{"lines":[{"group":"LOCAL_FEES","currency":"BRL","description":"x","sell_original":"10.00"}],
			  "groups":[{"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"}]}`, 2},
		"no_groups": {
			`{"lines":[{"group":"LOCAL_FEES","currency":"BRL","description":"x","sell_original":"10.00"}]}`, 1},
		"group_without_subtotal": {
			`{"lines":[{"group":"LOCAL_FEES","currency":"BRL","description":"x","sell_original":"10.00"}],
			  "groups":[{"group":"LOCAL_FEES","currency":"BRL"}]}`, 1},
		"group_without_lines": {
			`{"lines":[{"group":"LOCAL_FEES","currency":"BRL","description":"x","sell_original":"10.00"}],
			  "groups":[{"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"},
			            {"group":"LOCAL_FEES","currency":"USD","sell":"5.00"}]}`, 1},
		"duplicate_subtotal": {
			`{"lines":[{"group":"LOCAL_FEES","currency":"BRL","description":"x","sell_original":"10.00"}],
			  "groups":[{"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"},
			            {"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"}]}`, 1},
		"uncovered_lines": {
			`{"lines":[{"group":"LOCAL_FEES","currency":"BRL","description":"x","sell_original":"10.00"},
			           {"group":"SERVICE_TAXES","currency":"BRL","description":"y","sell_original":"1.00"}],
			  "groups":[{"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"}]}`, 2},
	}
	for name, tc := range cases {
		_, err := decodeRenderPricing([]byte(tc.raw), tc.lineCount)
		assert.Error(t, err, name)
	}
}

// TestDecodeRenderPricingUndecodable: garbage and an empty payload are
// drift, not renderable input.
func TestDecodeRenderPricingUndecodable(t *testing.T) {
	_, err := decodeRenderPricing([]byte(`{`), 1)
	assert.Error(t, err)
	_, err = decodeRenderPricing(nil, 1)
	assert.Error(t, err)
}
