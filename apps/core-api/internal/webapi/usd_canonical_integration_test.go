package webapi_test

// Real-Postgres proofs for the USD-canonical web read surface (spec
// 2026-12-01 §API surface evolution): v2 serves the SQL-canonical USD
// totals plus blob-pinned line/FX provenance, while v1 keeps the frozen
// compatibility semantics. The requests travel the production middleware
// chain so tenant isolation and the read tx are live behavior.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
)

// usdCanonicalFixture is a coherent two-line v2 envelope: USD carrier
// freight with a 2% safety uplift and an EUR pass-through local fee.
// PTAX EUR is 6 BRL/unit and PTAX USD is 5 BRL/unit, so the totals are
// cost USD 2058.00 / sell USD 2348.70 and their derived BRL twins are
// 10290.00 / 11743.50.
func usdCanonicalFixture(t *testing.T) []byte {
	t.Helper()
	pinDay := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	out := pricing.Output{
		EnvelopeVersion: pricing.EnvelopeVersion2,
		Status:          pricing.StatusComplete,
		Lines: []pricing.Line{
			{
				Category: pricing.CategoryIntlFreight, Group: pricing.GroupInternationalFreight,
				ChargeCode: "OCEAN", Description: "Ocean freight", SourceType: pricing.SourcePrivateTariff,
				Currency: "USD", OriginalAmount: decimalReq("1900"),
				CostUSD: decimalReq("1938.00"), SellUSD: decimalReq("2228.70"),
				CostBRL: decimalReq("9690.00"), SellBRL: decimalReq("11143.50"),
				FXRateUsed: decimalReq("5.10"),
			},
			{
				Category: pricing.CategoryTerminalStorage, Group: pricing.GroupLocalFees,
				ChargeCode: "THC", Description: "Terminal handling", SourceType: pricing.SourceFirecrawlPublic,
				Currency: "EUR", OriginalAmount: decimalReq("100"),
				CostUSD: decimalReq("120.00"), SellUSD: decimalReq("120.00"),
				CostBRL: decimalReq("600.00"), SellBRL: decimalReq("600.00"),
				FXRateUsed: decimalReq("6.00"),
			},
		},
		Groups: []pricing.GroupTotal{
			{Group: pricing.GroupInternationalFreight, Currency: "USD", Cost: decimalReq("1938.00"), Sell: decimalReq("2228.70")},
			{Group: pricing.GroupLocalFees, Currency: "USD", Cost: decimalReq("120.00"), Sell: decimalReq("120.00")},
		},
		TotalCostUSD:  decimalReq("2058.00"),
		FinalPriceUSD: decimalReq("2348.70"),
		TotalCostBRL:  decimalReq("10290.00"),
		FinalPriceBRL: decimalReq("11743.50"),
		FXApplied: []pricing.FXApplied{
			{Source: pricing.FXSourcePTAX, Currency: "EUR", Date: pinDay, Rate: decimalReq("6"), Spread: decimalReq("0")},
			{Source: pricing.FXSourcePTAX, Currency: "USD", Date: pinDay, Rate: decimalReq("5"), Spread: decimalReq("0")},
			{Source: pricing.FXSourcePTAX, Currency: "USD", Date: pinDay, Rate: decimalReq("5"), Spread: decimalReq("0.02")},
		},
	}
	// Initial v2 envelopes do not embed the transitional usd_display blob:
	// the read path must derive it from the canonical lines and PTAX pins.
	raw, err := json.Marshal(out)
	require.NoError(t, err)
	return raw
}

// markQuoteUSD seeds the two canonical header columns exactly as the S3b
// writer dual-writes them; seedQuoteRow's legacy shape predates migration
// 0024 and remains the v1 fixture path.
func markQuoteUSD(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID, costUSD, finalUSD string) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE app.quotes SET total_cost_usd = $2, final_price_usd = $3 WHERE id = $1`,
			quote, costUSD, finalUSD)
		return err
	}))
}

// seedCanonicalLines writes line rows in envelope order so the edit
// handles line up with the two blob lines. The web read still takes the
// money/provenance values from the pinned blob, as the spec pins.
func seedCanonicalLines(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) []uuid.UUID {
	t.Helper()
	ids := make([]uuid.UUID, 2)
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		rows := []struct {
			category, currency, original, fx, costBRL, costUSD, sellBRL, sellUSD string
		}{
			{"INTL_FREIGHT", "USD", "1900", "5.10", "9690.00", "1938.00", "11143.50", "2228.70"},
			{"TERMINAL_STORAGE_THC", "EUR", "100", "6.00", "600.00", "120.00", "600.00", "120.00"},
		}
		for i, row := range rows {
			if err := tx.QueryRow(ctx, `
				INSERT INTO app.quote_line_items
					(organization_id, quote_id, sort_order, category, description,
					 source_type, original_currency, original_amount, fx_rate_used,
					 cost_amount_brl, cost_amount_usd, sell_amount_brl, sell_amount_usd,
					 line_confidence)
				VALUES ($1, $2, $3, $4::app.quote_line_category, 'line', 'PRIVATE_TARIFF',
				        $5, $6, $7, $8, $9, $10, $11, 0.9)
				RETURNING id`, org, quote, i, row.category, row.currency, row.original,
				row.fx, row.costBRL, row.costUSD, row.sellBRL, row.sellUSD).Scan(&ids[i]); err != nil {
				return err
			}
		}
		return nil
	}))
	return ids
}

func TestQuoteDetailUSDCanonicalV2(t *testing.T) {
	r, org, uid := approvalRig(t, "usd-v2")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 141, customerEmail: "canonical@cust.dev", subject: "Canonical USD",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	quote := seedQuote(t, r.db, org, rfq, "0.15", "10290.00", "11743.50", "0.91", usdCanonicalFixture(t), nil)
	markQuoteUSD(t, r.db, org, quote, "2058.00", "2348.70")
	lineIDs := seedCanonicalLines(t, r.db, org, quote)

	rec := r.get(t, uid, "/v1/quotes/"+rfq.String(), org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var d authapi.QuoteDetail
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&d))

	require.NotNil(t, d.Quote.PricingEnvelopeVersion)
	assert.Equal(t, authapi.InboxQuotePricingEnvelopeVersion(2), *d.Quote.PricingEnvelopeVersion)
	require.NotNil(t, d.Quote.UsdTotal)
	assert.Equal(t, authapi.Money{Amount: "2348.70", Currency: "USD"}, *d.Quote.UsdTotal)
	require.NotNil(t, d.Quote.EstimatedTotal)
	assert.Equal(t, *d.Quote.UsdTotal, *d.Quote.EstimatedTotal,
		"v2 estimatedTotal mirrors the commercial USD total for old clients")

	p := d.Pricing
	require.NotNil(t, p)
	require.NotNil(t, p.PricingEnvelopeVersion)
	assert.Equal(t, authapi.PriceCompositionPricingEnvelopeVersion(2), *p.PricingEnvelopeVersion)
	require.NotNil(t, p.TotalCostUsd)
	require.NotNil(t, p.ProposalTotalUsd)
	require.NotNil(t, p.MarginUsd)
	assert.Equal(t, authapi.Money{Amount: "2058.00", Currency: "USD"}, *p.TotalCostUsd)
	assert.Equal(t, authapi.Money{Amount: "2348.70", Currency: "USD"}, *p.ProposalTotalUsd)
	assert.Equal(t, authapi.Money{Amount: "290.70", Currency: "USD"}, *p.MarginUsd)

	assert.Equal(t, authapi.Money{Amount: "10290", Currency: "BRL"}, p.TotalCost)
	assert.Equal(t, authapi.Money{Amount: "11743.5", Currency: "BRL"}, p.ProposalTotal,
		"the legacy v2 total is the transitional BRL materialization")
	assert.Equal(t, authapi.Money{Amount: "1453.5", Currency: "BRL"}, p.Margin)

	require.NotNil(t, p.FxPins)
	require.Len(t, *p.FxPins, 3)
	pins := *p.FxPins
	assert.Equal(t, authapi.FxRatePinSourcePTAX, pins[0].Source)
	assert.Equal(t, "EUR", pins[0].Currency)
	assert.Equal(t, "6", pins[0].Rate)
	assert.Equal(t, "0", pins[0].Spread)
	assert.Equal(t, "USD", pins[1].Currency)
	assert.Equal(t, "0", pins[1].Spread)
	assert.Equal(t, "USD", pins[2].Currency)
	assert.Equal(t, "0.02", pins[2].Spread,
		"the same PTAX row can recur with the carrier safety multiplier")
	assert.Equal(t, "2026-11-24", pins[2].RateDate.Format("2006-01-02"))

	require.Len(t, p.Sections, 2)
	freight := p.Sections[0].Items[0]
	assert.Equal(t, authapi.Money{Amount: "2228.70", Currency: "USD"}, freight.Amount)
	require.NotNil(t, freight.CostAmountUsd)
	require.NotNil(t, freight.SellAmountUsd)
	require.NotNil(t, freight.OriginalAmount)
	require.NotNil(t, freight.UsdAmount)
	assert.Equal(t, authapi.Money{Amount: "1938.00", Currency: "USD"}, *freight.CostAmountUsd)
	assert.Equal(t, freight.Amount, *freight.SellAmountUsd)
	assert.Equal(t, *freight.SellAmountUsd, *freight.UsdAmount,
		"the #107 alias agrees with canonical sellAmountUsd")
	assert.Equal(t, authapi.Money{Amount: "1900", Currency: "USD"}, *freight.OriginalAmount)
	require.NotNil(t, freight.LineItemID)
	assert.Equal(t, lineIDs[0], uuid.UUID(*freight.LineItemID))

	require.Len(t, p.Sections[1].Items, 1)
	local := p.Sections[1].Items[0]
	assert.Equal(t, authapi.Money{Amount: "120.00", Currency: "USD"}, local.Amount)
	require.NotNil(t, local.OriginalAmount)
	assert.Equal(t, authapi.Money{Amount: "100", Currency: "EUR"}, *local.OriginalAmount,
		"the original currency survives as internal provenance")
	require.NotNil(t, local.LineItemID)
	assert.Equal(t, lineIDs[1], uuid.UUID(*local.LineItemID))

	require.NotNil(t, p.UsdDisplay)
	assert.Equal(t, *p.ProposalTotalUsd, p.UsdDisplay.ProposalTotal)
	assert.Equal(t, *p.TotalCostUsd, p.UsdDisplay.TotalCost)
	assert.Equal(t, *p.MarginUsd, p.UsdDisplay.Margin)
	require.Len(t, p.UsdDisplay.Rates, 2, "display rates dedupe the repeated USD pin")

	rec = r.get(t, uid, "/v1/inbox/quotes", org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var page authapi.InboxQuotePage
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&page))
	require.Len(t, page.Items, 1)
	require.NotNil(t, page.Items[0].PricingEnvelopeVersion)
	assert.Equal(t, authapi.InboxQuotePricingEnvelopeVersion(2), *page.Items[0].PricingEnvelopeVersion)
	require.NotNil(t, page.Items[0].UsdTotal)
	assert.Equal(t, authapi.Money{Amount: "2348.70", Currency: "USD"}, *page.Items[0].UsdTotal)
	require.NotNil(t, page.Items[0].EstimatedTotal)
	assert.Equal(t, *page.Items[0].UsdTotal, *page.Items[0].EstimatedTotal)
}

// TestQuoteDetailUSDCanonicalTransitionNulls is the cutover edge: the blob
// is already v2, but the dual-written columns are still NULL. The read aid
// may say v2 while every SQL-canonical nullable total stays absent — the
// API never falls back to deriving a second primary answer from the blob.
func TestQuoteDetailUSDCanonicalTransitionNulls(t *testing.T) {
	r, org, uid := approvalRig(t, "usd-transition")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 143, customerEmail: "transition@cust.dev", subject: "Transition USD",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	seedQuote(t, r.db, org, rfq, "0.15", "10290.00", "11743.50", "0.91", usdCanonicalFixture(t), nil)

	rec := r.get(t, uid, "/v1/quotes/"+rfq.String(), org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body := rec.Body.Bytes()
	var d authapi.QuoteDetail
	require.NoError(t, json.Unmarshal(body, &d))
	require.NotNil(t, d.Pricing)
	require.NotNil(t, d.Pricing.PricingEnvelopeVersion)
	assert.Equal(t, authapi.PriceCompositionPricingEnvelopeVersion(2), *d.Pricing.PricingEnvelopeVersion)
	assert.Nil(t, d.Pricing.TotalCostUsd)
	assert.Nil(t, d.Pricing.ProposalTotalUsd)
	assert.Nil(t, d.Pricing.MarginUsd)
	assert.Nil(t, d.Quote.UsdTotal)
	assert.Nil(t, d.Quote.EstimatedTotal)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(body, &raw))
	pricingRaw := jsonObjectAt(t, raw, "pricing")
	for _, key := range []string{"totalCostUsd", "proposalTotalUsd", "marginUsd"} {
		_, present := pricingRaw[key]
		assert.False(t, present, "%s is omitted while its SQL source is NULL", key)
	}
	quoteRaw := jsonObjectAt(t, raw, "quote")
	_, present := quoteRaw["usdTotal"]
	assert.False(t, present, "the optional primary inbox total is omitted, not fabricated")
	assert.Contains(t, quoteRaw, "estimatedTotal")
	assert.Nil(t, quoteRaw["estimatedTotal"], "the required legacy nullable stays an explicit JSON null")
}

func jsonObjectAt(t *testing.T, raw map[string]any, key string) map[string]any {
	t.Helper()
	value, ok := raw[key].(map[string]any)
	require.True(t, ok, "%s is a JSON object", key)
	return value
}

func TestQuoteDetailLegacyV1Compatibility(t *testing.T) {
	r, org, uid := approvalRig(t, "usd-v1")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 142, customerEmail: "legacy@cust.dev", subject: "Legacy mixed",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	var out pricing.Output
	require.NoError(t, json.Unmarshal(pricingFixture(t), &out))
	out.Lines[0].OriginalAmount = decimalReq("1800")
	out.Lines[1].OriginalAmount = decimalReq("500")
	// Decode normalizes the in-memory read aid to 1; reset it before the
	// fixture write so the blob keeps the historical absent-key v1 shape.
	out.EnvelopeVersion = 0
	blob, err := json.Marshal(out)
	require.NoError(t, err)
	seedQuote(t, r.db, org, rfq, "0.15", "9800.00", "11270.00", "0.91", blob, nil)

	rec := r.get(t, uid, "/v1/quotes/"+rfq.String(), org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var d authapi.QuoteDetail
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&d))

	require.NotNil(t, d.Quote.PricingEnvelopeVersion)
	assert.Equal(t, authapi.InboxQuotePricingEnvelopeVersion(1), *d.Quote.PricingEnvelopeVersion)
	assert.Nil(t, d.Quote.UsdTotal, "the mixed legacy row has no computable #107 projection")
	require.NotNil(t, d.Quote.EstimatedTotal)
	assert.Equal(t, authapi.Money{Amount: "2070", Currency: "USD"}, *d.Quote.EstimatedTotal,
		"v1 keeps the frozen freight-currency rollup even though it understates mixed quotes")

	p := d.Pricing
	require.NotNil(t, p)
	require.NotNil(t, p.PricingEnvelopeVersion)
	assert.Equal(t, authapi.PriceCompositionPricingEnvelopeVersion(1), *p.PricingEnvelopeVersion)
	assert.Nil(t, p.TotalCostUsd)
	assert.Nil(t, p.ProposalTotalUsd)
	assert.Nil(t, p.MarginUsd)
	assert.Equal(t, authapi.Money{Amount: "2070", Currency: "USD"}, p.ProposalTotal,
		"v1 proposalTotal remains the historical per-currency compatibility total")
	require.NotNil(t, p.FxPins)
	require.Len(t, *p.FxPins, 1)
	pin := (*p.FxPins)[0]
	assert.Equal(t, authapi.FxRatePinSourceCARRIER, pin.Source)
	assert.Equal(t, "USD", pin.Currency)
	assert.Equal(t, "5.32", pin.Rate)
	assert.Equal(t, "0.05", pin.Spread)

	require.Len(t, p.Sections, 2)
	freight := p.Sections[0].Items[0]
	assert.Equal(t, authapi.Money{Amount: "2070", Currency: "USD"}, freight.Amount)
	assert.Nil(t, freight.CostAmountUsd)
	assert.Nil(t, freight.SellAmountUsd)
	assert.Nil(t, freight.UsdAmount)
	require.NotNil(t, freight.OriginalAmount)
	assert.Equal(t, authapi.Money{Amount: "1800", Currency: "USD"}, *freight.OriginalAmount)
	local := p.Sections[1].Items[0]
	assert.Equal(t, authapi.Money{Amount: "575", Currency: "BRL"}, local.Amount)
	require.NotNil(t, local.OriginalAmount)
	assert.Equal(t, authapi.Money{Amount: "500", Currency: "BRL"}, *local.OriginalAmount)
}
