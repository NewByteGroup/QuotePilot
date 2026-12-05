package jobs_test

// Real-Postgres integration tests for the document payload half of S4
// rfq_render: the pinned sell-side projection (commercial_groups), the
// happy path's full request shape and the drift/nothing-payable gates
// around empty pricing output. Shared fixtures live in
// rfqrender_test.go.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// renderPricingOutput is the pinned pricing_result_json the stage
// projects: a COMPLETE output whose two lines cover the two seeded
// quote_line_items rows — a marked-up USD freight line and a
// pass-through BRL local fee — plus their precomputed per-currency
// subtotals. Identifiers and descriptions are synthetic.
func renderPricingOutput() pricing.Output {
	d := decimal.RequireFromString
	return pricing.Output{
		Status:      pricing.StatusComplete,
		Warnings:    []string{"CARRIER_OFFER_EXPIRED_FALLBACK"},
		Assumptions: []pricing.Assumption{pricing.AssumptionTaxesExcluded},
		Lines: []pricing.Line{
			{
				Category:       pricing.CategoryIntlFreight,
				Group:          pricing.GroupInternationalFreight,
				Description:    "Ocean freight (pinned)",
				Currency:       "USD",
				OriginalAmount: d("900"),
				SellOriginal:   d("1033.03"),
			},
			{
				Category:       pricing.CategorySurcharge,
				Group:          pricing.GroupLocalFees,
				Description:    "Local handling fee (pinned)",
				Currency:       "BRL",
				OriginalAmount: d("1750.45"),
				SellOriginal:   d("1750.45"),
			},
		},
		Groups: []pricing.GroupTotal{
			{Group: pricing.GroupInternationalFreight, Currency: "USD", Sell: d("1033.03")},
			{Group: pricing.GroupLocalFees, Currency: "BRL", Sell: d("1750.45")},
		},
	}
}

// renderPricingOutputV2 is the canonical-USD counterpart of the v1 pin:
// provenance currencies differ per line, but the commercial groups are the
// two USD payload groups the customer document consumes.
func renderPricingOutputV2() pricing.Output {
	d := decimal.RequireFromString
	return pricing.Output{
		EnvelopeVersion: pricing.EnvelopeVersion2,
		Status:          pricing.StatusComplete,
		Assumptions:     []pricing.Assumption{pricing.AssumptionTaxesExcluded},
		Lines: []pricing.Line{
			{
				Category: pricing.CategoryIntlFreight, Group: pricing.GroupInternationalFreight,
				Description: "Ocean freight (canonical)", Currency: "EUR", OriginalAmount: d("1000"),
				CostUSD: d("1000.00"), SellUSD: d("1150.00"), CostBRL: d("5000.00"), SellBRL: d("5750.00"),
			},
			{
				Category: pricing.CategorySurcharge, Group: pricing.GroupLocalFees,
				Description: "Terminal handling (canonical)", Currency: "BRL", OriginalAmount: d("1500"),
				CostUSD: d("300.00"), SellUSD: d("300.00"), CostBRL: d("1500.00"), SellBRL: d("1500.00"),
			},
		},
		Groups: []pricing.GroupTotal{
			{Group: pricing.GroupInternationalFreight, Currency: "USD", Cost: d("1000.00"), Sell: d("1150.00")},
			{Group: pricing.GroupLocalFees, Currency: "USD", Cost: d("300.00"), Sell: d("300.00")},
		},
		TotalCostUSD:  d("1300.00"),
		FinalPriceUSD: d("1450.00"),
		TotalCostBRL:  d("6500.00"),
		FinalPriceBRL: d("7250.00"),
	}
}

// TestRfqRenderHappyPath is the spec-S4 sequence: render → artifacts
// under the tenant quotes prefix → pdf_storage_key → quote.rendered — all
// inside one tenant tx.
func TestRfqRenderHappyPath(t *testing.T) {
	db := testenv.Open(t)
	f := seedRender(t, db, renderOpts{branding: []byte(`{"primary_color":"#0047FF","logo_key":"brand/logo.png"}`)})
	engine := &fakeAIEngine{render: renderResult("<p>Your quote</p>")}
	storage := platform.NewFakeStorage()
	worker := jobs.NewRfqRenderWorker(db, engine, storage)

	require.NoError(t, worker.Work(context.Background(), renderJob(f.org, f.rfq, f.quote, 0, 0)))

	require.Equal(t, 1, engine.renderCalls)
	req := engine.lastRender
	// rule 2: no organization_id field exists on the request — the check
	// marshals the wire shape and asserts the key is absent, so a future
	// field addition fails loudly instead of leaking the tenant id.
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(raw, &wire))
	_, hasOrg := wire["organization_id"]
	assert.False(t, hasOrg, "organization_id must never reach the render wire")
	quoteWire, _ := wire["quote"].(map[string]any)
	require.NotNil(t, quoteWire)
	assert.EqualValues(t, 1, quoteWire["pricing_envelope_version"], "v1 keeps an explicit historical wire version")
	assert.Equal(t, 1, req.Quote.PricingEnvelopeVersion)
	assert.Equal(t, f.number, req.Quote.QuoteNumber)
	assert.Equal(t, 1, req.Quote.Version)
	assert.Equal(t, "2026-03-15", req.Quote.QuoteDate)
	assert.Equal(t, "FCL", req.Quote.Modal)
	assert.Equal(t, "IMPORT", req.Quote.Direction, "CNSHA→BRSSZ derives IMPORT")
	assert.Equal(t, "FOB", req.Quote.Incoterm)
	assert.Equal(t, "CNSHA", req.Quote.OriginLOCODE)
	assert.Equal(t, "BRSSZ", req.Quote.DestLOCODE)
	assert.Equal(t, "40HC", req.Quote.EquipmentOrUnit)
	require.Len(t, req.Quote.Lines, 2)
	assert.Equal(t, "INTL_FREIGHT", req.Quote.Lines[0].Category)
	assert.Equal(t, []string{"MIN_MARKUP_APPLIED"}, req.Quote.Lines[0].Flags)
	assert.Equal(t, "SURCHARGE", req.Quote.Lines[1].Category)
	assert.Equal(t, "115", req.Quote.TotalBRL.String(), "final_price_brl becomes total_brl")
	assert.Equal(t, []string{"CARRIER_OFFER_EXPIRED_FALLBACK"}, req.Quote.Warnings)
	assert.Equal(t, []string{"TAXES_EXCLUDED"}, req.Quote.Assumptions)
	// RFC-001 §5/6: the PDF payload is the pinned sell-side projection —
	// grouped original-currency sell amounts in the output's pinned
	// order, never costs, BRL totals or FX.
	require.Len(t, req.Quote.CommercialGroups, 2)
	freight := req.Quote.CommercialGroups[0]
	assert.Equal(t, "INTERNATIONAL_FREIGHT", freight.Group)
	assert.Equal(t, "USD", freight.Currency)
	assert.Equal(t, "1033.03", freight.SellOriginal.String())
	require.Len(t, freight.Lines, 1)
	assert.Equal(t, "Ocean freight (pinned)", freight.Lines[0].Description)
	assert.Equal(t, "1033.03", freight.Lines[0].SellOriginal.String())
	local := req.Quote.CommercialGroups[1]
	assert.Equal(t, "LOCAL_FEES", local.Group)
	assert.Equal(t, "BRL", local.Currency)
	assert.Equal(t, "1750.45", local.SellOriginal.String())
	require.Len(t, local.Lines, 1)
	assert.Equal(t, "Local handling fee (pinned)", local.Lines[0].Description)
	assert.Equal(t, "1750.45", local.Lines[0].SellOriginal.String())
	// Branding rides verbatim — org content, not an identifier.
	assert.JSONEq(t, `{"primary_color":"#0047FF","logo_key":"brand/logo.png"}`, string(req.Branding))
	assert.Equal(t, "Test "+f.slug, req.Org.Name)
	assert.Equal(t, "Test "+f.slug, req.Org.FromName)
	assert.Equal(t, "ops@"+f.slug+".test", req.Org.ReplyTo)

	key := renderQuoteKey(t, db, f)
	require.NotNil(t, key)
	assert.Equal(t, f.pdfKey, *key)
	pdf, err := storage.Get(context.Background(), f.pdfKey)
	require.NoError(t, err)
	assert.Equal(t, []byte("%PDF-1.7 fake quote bytes"), pdf)
	html, err := storage.Get(context.Background(), f.htmlKey)
	require.NoError(t, err, "a non-empty email_html is stored beside the pdf")
	assert.Equal(t, "<p>Your quote</p>", string(html))

	n, meta := auditCount(t, db, f.org, "quote.rendered")
	assert.Equal(t, 1, n)
	assert.Equal(t, f.pdfKey, meta["pdf_storage_key"])
	assert.Equal(t, f.htmlKey, meta["html_storage_key"])
	assert.Equal(t, f.number, meta["quote_number"])
}

// TestRfqRenderV2SendsCleanUSDWire: envelope v2 projects canonical USD
// groups/lines onto sell_amount and strips every internal pricing field
// from the customer-document payload (spec 2026-12-01 D8).
func TestRfqRenderV2SendsCleanUSDWire(t *testing.T) {
	db := testenv.Open(t)
	pricingJSON, err := json.Marshal(renderPricingOutputV2())
	require.NoError(t, err)
	f := seedRender(t, db, renderOpts{
		pricingJSON:   pricingJSON,
		finalPrice:    "7250.00",
		finalPriceUSD: "1450.00",
	})
	engine := &fakeAIEngine{render: renderResult("")}
	worker := jobs.NewRfqRenderWorker(db, engine, platform.NewFakeStorage())

	require.NoError(t, worker.Work(context.Background(), renderJob(f.org, f.rfq, f.quote, 0, 0)))
	require.Equal(t, 1, engine.renderCalls)
	req := engine.lastRender
	assert.Equal(t, 2, req.Quote.PricingEnvelopeVersion)
	assert.Equal(t, "1450.00", req.Quote.TotalUSD.StringFixed(2))
	assert.Nil(t, req.Quote.Lines, "v2 does not carry legacy internal rows in memory")
	require.Len(t, req.Quote.CommercialGroups, 2)
	freight := req.Quote.CommercialGroups[0]
	assert.Equal(t, "USD", freight.Currency)
	assert.Nil(t, freight.SellOriginal)
	require.NotNil(t, freight.SellAmount)
	assert.Equal(t, "1150.00", freight.SellAmount.StringFixed(2))
	require.Len(t, freight.Lines, 1)
	require.NotNil(t, freight.Lines[0].SellAmount)
	assert.Equal(t, "1150.00", freight.Lines[0].SellAmount.StringFixed(2))
	assert.Nil(t, freight.Lines[0].SellOriginal)

	raw, err := json.Marshal(req)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(raw, &wire))
	quoteWire, _ := wire["quote"].(map[string]any)
	require.NotNil(t, quoteWire)
	assert.EqualValues(t, 2, quoteWire["pricing_envelope_version"])
	assert.Equal(t, "1450.00", quoteWire["total_usd"])
	for _, key := range []string{
		"lines", "total_brl", "overall_confidence", "warnings", "assumptions",
		"original_amount", "fx_rate_used", "cost", "margin", "spread",
	} {
		assert.NotContains(t, quoteWire, key)
	}
	groupsWire, ok := quoteWire["commercial_groups"].([]any)
	require.True(t, ok, "commercial_groups must be an array")
	require.Len(t, groupsWire, 2)
	freightWire, _ := groupsWire[0].(map[string]any)
	require.NotNil(t, freightWire)
	assert.Equal(t, "USD", freightWire["currency"])
	assert.Equal(t, "1150.00", freightWire["sell_amount"])
	assert.NotContains(t, freightWire, "sell_original")
	linesWire, ok := freightWire["lines"].([]any)
	require.True(t, ok)
	require.Len(t, linesWire, 1)
	lineWire, _ := linesWire[0].(map[string]any)
	require.NotNil(t, lineWire)
	assert.Equal(t, map[string]any{
		"description": "Ocean freight (canonical)",
		"sell_amount": "1150.00",
	}, lineWire)
}

// TestRfqRenderV2MissingUSDTotalCancels: the SQL canonical total is part
// of the write-path contract. If it is absent or disagrees with the pinned
// envelope, rendering would invent authority — stored drift, no paid call.
func TestRfqRenderV2MissingUSDTotalCancels(t *testing.T) {
	db := testenv.Open(t)
	pricingJSON, err := json.Marshal(renderPricingOutputV2())
	require.NoError(t, err)
	f := seedRender(t, db, renderOpts{pricingJSON: pricingJSON})
	engine := &fakeAIEngine{render: renderResult("")}

	err = jobs.NewRfqRenderWorker(db, engine, platform.NewFakeStorage()).Work(
		context.Background(), renderJob(f.org, f.rfq, f.quote, 0, 0))
	assertJobCancel(t, err)
	assert.Equal(t, 0, engine.renderCalls)
	n, meta := auditCount(t, db, f.org, "quote.render_failed")
	assert.Equal(t, 1, n)
	assert.Equal(t, "stored_drift", meta["error_class"])
}

// TestRfqRenderV2NoChargesSendsZeroUSD: the v2 nothing-payable shape has
// empty commercial groups and a zero authoritative USD total, still without
// the legacy internal collections on the wire.
func TestRfqRenderV2NoChargesSendsZeroUSD(t *testing.T) {
	db := testenv.Open(t)
	out := pricing.Output{
		EnvelopeVersion: pricing.EnvelopeVersion2,
		Status:          pricing.StatusComplete,
		Lines:           []pricing.Line{},
		Alternatives:    []pricing.Line{},
		Groups:          []pricing.GroupTotal{},
		Assumptions:     []pricing.Assumption{pricing.AssumptionDDPNothingPayable},
	}
	pricingJSON, err := json.Marshal(out)
	require.NoError(t, err)
	f := seedRender(t, db, renderOpts{
		payload:       renderExtractionDoc(t, "DDP", "CNSHA", "BRSSZ"),
		pricingJSON:   pricingJSON,
		noLines:       true,
		finalPrice:    "0",
		finalPriceUSD: "0",
	})
	engine := &fakeAIEngine{render: renderResult("")}
	worker := jobs.NewRfqRenderWorker(db, engine, platform.NewFakeStorage())

	require.NoError(t, worker.Work(context.Background(), renderJob(f.org, f.rfq, f.quote, 0, 0)))
	require.Equal(t, 1, engine.renderCalls)
	raw, err := json.Marshal(engine.lastRender)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(raw, &wire))
	quoteWire, _ := wire["quote"].(map[string]any)
	require.NotNil(t, quoteWire)
	assert.Equal(t, "0.00", quoteWire["total_usd"])
	groupsWire, ok := quoteWire["commercial_groups"].([]any)
	require.True(t, ok, "empty commercial_groups encode as [], never null")
	assert.Empty(t, groupsWire)
	assert.NotContains(t, quoteWire, "lines")
	assert.NotContains(t, quoteWire, "total_brl")
}

// TestRfqRenderMissingCommercialPricingCancels: a pricing_result_json
// without the pinned sell-side lines/groups (e.g. a bare COMPLETE
// envelope) can never produce the customer document — stored drift,
// cancelled before the paid render call, no PDF pinned.
func TestRfqRenderMissingCommercialPricingCancels(t *testing.T) {
	db := testenv.Open(t)
	f := seedRender(t, db, renderOpts{pricingJSON: []byte(`{"status":"COMPLETE"}`)})
	engine := &fakeAIEngine{render: renderResult("")}
	storage := platform.NewFakeStorage()
	worker := jobs.NewRfqRenderWorker(db, engine, storage)

	err := worker.Work(context.Background(), renderJob(f.org, f.rfq, f.quote, 0, 0))
	assertJobCancel(t, err)
	assert.Equal(t, 0, engine.renderCalls, "drift is detected before the paid call")
	assert.Nil(t, renderQuoteKey(t, db, f))
	assert.Empty(t, storage.Keys(), "no artifact is written")
	n, meta := auditCount(t, db, f.org, "quote.render_failed")
	assert.Equal(t, 1, n)
	assert.Equal(t, "stored_drift", meta["error_class"])
}

// TestRfqRenderNoLineItemsCancels: a DRAFT quote with no line rows is
// stored drift — S3b commits lines with the quote — so it cancels as
// stored_drift before the paid call.
func TestRfqRenderNoLineItemsCancels(t *testing.T) {
	db := testenv.Open(t)
	f := seedRender(t, db, renderOpts{noLines: true})
	engine := &fakeAIEngine{render: renderResult("")}
	worker := jobs.NewRfqRenderWorker(db, engine, platform.NewFakeStorage())

	err := worker.Work(context.Background(), renderJob(f.org, f.rfq, f.quote, 0, 0))
	assertJobCancel(t, err)
	assert.Equal(t, 0, engine.renderCalls)
	n, meta := auditCount(t, db, f.org, "quote.render_failed")
	assert.Equal(t, 1, n)
	assert.Equal(t, "stored_drift", meta["error_class"])
}

// TestRfqRenderNoChargesRendersExistingQuote: the one legitimate empty
// render — a COMPLETE nothing-payable pin (DDP import, EXW export) with
// a zero total — ships a document whose priced collections are empty
// but non-null ([] on the wire, never null).
func TestRfqRenderNoChargesRendersExistingQuote(t *testing.T) {
	for _, tc := range []struct {
		name       string
		incoterm   string
		origin     string
		dest       string
		direction  string
		assumption string
	}{
		{"ddp_import", "DDP", "CNSHA", "BRSSZ", "IMPORT", "DDP_NOTHING_PAYABLE"},
		{"exw_export", "EXW", "BRSSZ", "CNSHA", "EXPORT", "EXPORTER_PAYABLE_NONE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testenv.Open(t)
			pricingJSON := []byte(`{"status":"COMPLETE","lines":[],"groups":[],` +
				`"assumptions":["` + tc.assumption + `"]}`)
			f := seedRender(t, db, renderOpts{
				payload:     renderExtractionDoc(t, tc.incoterm, tc.origin, tc.dest),
				pricingJSON: pricingJSON,
				noLines:     true,
				finalPrice:  "0",
			})
			engine := &fakeAIEngine{render: renderResult("")}
			storage := platform.NewFakeStorage()
			worker := jobs.NewRfqRenderWorker(db, engine, storage)

			require.NoError(t, worker.Work(context.Background(), renderJob(f.org, f.rfq, f.quote, 0, 0)))

			require.Equal(t, 1, engine.renderCalls)
			req := engine.lastRender
			assert.NotNil(t, req.Quote.Lines, "the wire sends [], never null")
			assert.Empty(t, req.Quote.Lines)
			assert.NotNil(t, req.Quote.CommercialGroups, "the wire sends [], never null")
			assert.Empty(t, req.Quote.CommercialGroups)
			assert.Equal(t, "0", req.Quote.TotalBRL.String())
			assert.Equal(t, tc.direction, req.Quote.Direction)
			assert.Equal(t, tc.incoterm, req.Quote.Incoterm)

			key := renderQuoteKey(t, db, f)
			require.NotNil(t, key)
			assert.Equal(t, f.pdfKey, *key)
			pdf, err := storage.Get(context.Background(), f.pdfKey)
			require.NoError(t, err)
			assert.NotEmpty(t, pdf)
			n, _ := auditCount(t, db, f.org, "quote.rendered")
			assert.Equal(t, 1, n)
		})
	}
}

// TestRfqRenderEmptyPricingWithoutZeroChargeCancels: an empty pinned
// output is only valid inside the nothing-payable gate — a missing
// marker, a nonzero total or a non-COMPLETE status is drift, cancelled
// before the paid call (fail-closed: no accidental empty documents).
func TestRfqRenderEmptyPricingWithoutZeroChargeCancels(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pricingJSON string
		finalPrice  string
	}{
		{"missing_marker",
			`{"status":"COMPLETE","lines":[],"groups":[],"assumptions":["TAXES_EXCLUDED"]}`,
			"0"},
		{"nonzero_total",
			`{"status":"COMPLETE","lines":[],"groups":[],"assumptions":["DDP_NOTHING_PAYABLE"]}`,
			"50.00"},
		{"not_complete_status",
			`{"status":"INCOMPLETE","lines":[],"groups":[],"assumptions":["DDP_NOTHING_PAYABLE"]}`,
			"0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testenv.Open(t)
			f := seedRender(t, db, renderOpts{
				payload:     renderExtractionDoc(t, "DDP", "CNSHA", "BRSSZ"),
				pricingJSON: []byte(tc.pricingJSON),
				noLines:     true,
				finalPrice:  tc.finalPrice,
			})
			engine := &fakeAIEngine{render: renderResult("")}
			worker := jobs.NewRfqRenderWorker(db, engine, platform.NewFakeStorage())

			err := worker.Work(context.Background(), renderJob(f.org, f.rfq, f.quote, 0, 0))
			assertJobCancel(t, err)
			assert.Equal(t, 0, engine.renderCalls, "drift is detected before the paid call")
			assert.Nil(t, renderQuoteKey(t, db, f))
			n, meta := auditCount(t, db, f.org, "quote.render_failed")
			assert.Equal(t, 1, n)
			assert.Equal(t, "stored_drift", meta["error_class"])
		})
	}
}
