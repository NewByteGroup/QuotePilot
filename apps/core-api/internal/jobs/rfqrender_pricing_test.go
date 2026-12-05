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

// TestDecodeRenderPricingV2MapsCanonicalUSD: envelope v2 projects only
// canonical USD sell amounts. Original currency and cost provenance may
// exist in the stored pricing line, but they never join the render wire;
// sell_original is deliberately absent in v2.
func TestDecodeRenderPricingV2MapsCanonicalUSD(t *testing.T) {
	raw := []byte(`{
		"envelope_version": 2,
		"status": "COMPLETE",
		"warnings": ["CARRIER_OFFER_EXPIRED_FALLBACK"],
		"assumptions": ["TAXES_EXCLUDED"],
		"lines": [
			{"group": "INTERNATIONAL_FREIGHT", "currency": "EUR",
			 "original_amount": "1000", "cost_usd": "1000.00",
			 "description": "Ocean freight", "sell_usd": "1150.00"},
			{"group": "LOCAL_FEES", "currency": "BRL",
			 "original_amount": "1500", "cost_usd": "300.00",
			 "description": "Terminal handling", "sell_usd": "300.00"},
			{"group": "INTERNATIONAL_FREIGHT", "currency": "USD",
			 "original_amount": "0", "cost_usd": "0",
			 "description": "Zero surcharge", "sell_usd": "0"}
		],
		"groups": [
			{"group": "INTERNATIONAL_FREIGHT", "currency": "USD", "sell": "1150.00"},
			{"group": "LOCAL_FEES", "currency": "USD", "sell": "300.00"}
		],
		"final_price_usd": "1450.00"
	}`)

	doc, err := decodeRenderPricing(raw, 3)
	require.NoError(t, err)
	assert.Equal(t, 2, doc.envelopeVersion)
	assert.Equal(t, "1450.00", doc.totalUSD.StringFixed(2))
	require.Len(t, doc.groups, 2)

	freight := doc.groups[0]
	assert.Equal(t, "INTERNATIONAL_FREIGHT", freight.Group)
	assert.Equal(t, "USD", freight.Currency)
	assert.Nil(t, freight.SellOriginal)
	require.NotNil(t, freight.SellAmount)
	assert.Equal(t, "1150.00", freight.SellAmount.StringFixed(2))
	require.Len(t, freight.Lines, 2)
	assert.Equal(t, "Ocean freight", freight.Lines[0].Description)
	assert.Equal(t, "Zero surcharge", freight.Lines[1].Description)
	require.NotNil(t, freight.Lines[0].SellAmount)
	assert.Equal(t, "1150.00", freight.Lines[0].SellAmount.StringFixed(2))
	assert.Nil(t, freight.Lines[0].SellOriginal)
	require.NotNil(t, freight.Lines[1].SellAmount)
	assert.Equal(t, "0", freight.Lines[1].SellAmount.String(), "an explicit zero stays valid")

	local := doc.groups[1]
	assert.Equal(t, "LOCAL_FEES", local.Group)
	require.NotNil(t, local.SellAmount)
	assert.Equal(t, "300.00", local.SellAmount.StringFixed(2))
	require.Len(t, local.Lines, 1)
	assert.Equal(t, "Terminal handling", local.Lines[0].Description)
}

// TestDecodeRenderPricingV2Drift: v2 refuses missing canonical sells,
// legacy sell_original-only lines, non-USD commercial groups, duplicate
// or non-canonical group order, and a missing authoritative USD total.
func TestDecodeRenderPricingV2Drift(t *testing.T) {
	line := `"group":"LOCAL_FEES","description":"x"`
	group := `"group":"LOCAL_FEES","currency":"USD","sell":"10.00"`
	cases := map[string]struct {
		raw       string
		lineCount int
	}{
		"missing_sell_usd":   {`{"envelope_version":2,"lines":[{` + line + `}],"groups":[{` + group + `}],"final_price_usd":"10.00"}`, 1},
		"null_sell_usd":      {`{"envelope_version":2,"lines":[{` + line + `,"sell_usd":null}],"groups":[{` + group + `}],"final_price_usd":"10.00"}`, 1},
		"sell_original_only": {`{"envelope_version":2,"lines":[{` + line + `,"sell_original":"10.00"}],"groups":[{` + group + `}],"final_price_usd":"10.00"}`, 1},
		"missing_group":      {`{"envelope_version":2,"lines":[{"description":"x","sell_usd":"10.00"}],"groups":[{` + group + `}],"final_price_usd":"10.00"}`, 1},
		"non_usd_group":      {`{"envelope_version":2,"lines":[{` + line + `,"sell_usd":"10.00"}],"groups":[{"group":"LOCAL_FEES","currency":"BRL","sell":"10.00"}],"final_price_usd":"10.00"}`, 1},
		"missing_total":      {`{"envelope_version":2,"lines":[{` + line + `,"sell_usd":"10.00"}],"groups":[{` + group + `}]}`, 1},
		"null_total":         {`{"envelope_version":2,"lines":[{` + line + `,"sell_usd":"10.00"}],"groups":[{` + group + `}],"final_price_usd":null}`, 1},
		"out_of_order_groups": {`{"envelope_version":2,"lines":[
			{"group":"LOCAL_FEES","description":"x","sell_usd":"10.00"},
			{"group":"INTERNATIONAL_FREIGHT","description":"y","sell_usd":"5.00"}],
			"groups":[
			{"group":"LOCAL_FEES","currency":"USD","sell":"10.00"},
			{"group":"INTERNATIONAL_FREIGHT","currency":"USD","sell":"5.00"}],
			"final_price_usd":"15.00"}`, 2},
		"duplicate_group": {`{"envelope_version":2,"lines":[{` + line + `,"sell_usd":"10.00"}],"groups":[{` + group + `},{` + group + `}],"final_price_usd":"10.00"}`, 1},
	}
	for name, tc := range cases {
		_, err := decodeRenderPricing([]byte(tc.raw), tc.lineCount)
		assert.Error(t, err, name)
	}
}

// TestDecodeRenderPricingEnvelopeVersionMatrix: absence means v1, explicit
// 1 decodes as the same frozen shape, and unknown or null versions fail
// loudly instead of being reinterpreted.
func TestDecodeRenderPricingEnvelopeVersionMatrix(t *testing.T) {
	base := `"lines":[],"groups":[]`
	for _, raw := range []string{
		`{` + base + `}`,
		`{"envelope_version":1,` + base + `}`,
	} {
		doc, err := decodeRenderPricing([]byte(raw), 0)
		require.NoError(t, err)
		assert.Equal(t, 1, doc.envelopeVersion)
	}
	for _, raw := range []string{
		`{"envelope_version":null,` + base + `}`,
		`{"envelope_version":3,` + base + `}`,
		`{"envelope_version":"2",` + base + `}`,
	} {
		_, err := decodeRenderPricing([]byte(raw), 0)
		assert.Error(t, err, raw)
	}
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
