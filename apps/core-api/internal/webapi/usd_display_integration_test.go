package webapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

func usdPricingFixture(t *testing.T) []byte {
	t.Helper()
	var out pricing.Output
	require.NoError(t, json.Unmarshal(pricingFixture(t), &out))
	out.Lines[0].OriginalAmount = decimal.NewFromInt(1800)
	out.Lines[1].OriginalAmount = decimal.NewFromInt(500)
	out.USDDisplay = pricing.BuildUSDDisplay(out.Lines, []pricing.FXRate{{
		Source:   pricing.FXSourcePTAX,
		Currency: "USD",
		Date:     now.AddDate(0, 0, -5),
		Rate:     decimal.NewFromInt(5),
	}}, now)
	require.NotNil(t, out.USDDisplay)
	b, err := json.Marshal(out)
	require.NoError(t, err)
	return b
}

func TestQuoteDetailUSDDisplay(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "usd-a")
	uid, _ := seedWebUser(t, "usd", "USD User")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-72*time.Hour))
	require.NoError(t, r.db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.pricing_rules
				(organization_id, modal, default_target_margin, quote_validity_days)
			VALUES ($1, 'ALL', 0.2, 3)`, org)
		return err
	}))
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 18, customerEmail: "usd@customer.dev", customerName: strPtr("USD Co"),
		subject: "FCL USD view", status: "READY", receivedAt: now.Add(-time.Hour),
		extraction: extractionFixture, confidence: strPtr("0.91"),
	})
	seedQuote(t, r.db, org, rfq, "0.15", "9800.00", "11270.00", "0.91", usdPricingFixture(t), nil)

	rec := r.get(t, uid, "/v1/quotes/"+rfq.String(), org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var detail authapi.QuoteDetail
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&detail))
	require.NotNil(t, detail.Quote.UsdTotal)
	require.NotNil(t, detail.Pricing)
	require.NotNil(t, detail.Pricing.UsdDisplay)
	assert.Equal(t, *detail.Quote.UsdTotal, detail.Pricing.UsdDisplay.ProposalTotal)
	assert.Equal(t, authapi.Money{Amount: "2185.00", Currency: "USD"}, *detail.Quote.UsdTotal)
	assert.Equal(t, authapi.Money{Amount: "1900.00", Currency: "USD"}, detail.Pricing.UsdDisplay.TotalCost)
	assert.Equal(t, authapi.Money{Amount: "285.00", Currency: "USD"}, detail.Pricing.UsdDisplay.Margin)

	require.Len(t, detail.Pricing.Sections, 2)
	require.Len(t, detail.Pricing.Sections[0].Items, 1)
	require.NotNil(t, detail.Pricing.Sections[0].Items[0].UsdAmount)
	assert.Equal(t, authapi.Money{Amount: "2070.00", Currency: "USD"},
		*detail.Pricing.Sections[0].Items[0].UsdAmount)
	require.Len(t, detail.Pricing.Sections[1].Items, 1)
	require.NotNil(t, detail.Pricing.Sections[1].Items[0].UsdAmount)
	assert.Equal(t, authapi.Money{Amount: "115.00", Currency: "USD"},
		*detail.Pricing.Sections[1].Items[0].UsdAmount, "BRL 575 at pinned PTAX 5")

	require.Len(t, detail.Pricing.UsdDisplay.Rates, 1)
	assert.Equal(t, authapi.UsdDisplayRateSourcePTAX, detail.Pricing.UsdDisplay.Rates[0].Source)
	assert.Equal(t, "USD", detail.Pricing.UsdDisplay.Rates[0].Currency)
	assert.Equal(t, now.AddDate(0, 0, -5).Format("2006-01-02"),
		detail.Pricing.UsdDisplay.Rates[0].RateDate.Format("2006-01-02"))
	assert.Equal(t, "5", detail.Pricing.UsdDisplay.Rates[0].Rate)

	assert.Equal(t, authapi.Money{Amount: "2070", Currency: "USD"}, *detail.Quote.EstimatedTotal)
	assert.Equal(t, authapi.Money{Amount: "2070", Currency: "USD"}, detail.Pricing.ProposalTotal)
	assert.Equal(t, authapi.Money{Amount: "575", Currency: "BRL"},
		detail.Pricing.Sections[1].Items[0].Amount)
	require.NotNil(t, detail.Pricing.Fx)
	assert.Equal(t, "CARRIER USD", detail.Pricing.Fx.Label)

	rec = r.get(t, uid, "/v1/inbox/quotes", org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var page authapi.InboxQuotePage
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&page))
	var inbox *authapi.InboxQuote
	for i := range page.Items {
		if uuid.UUID(page.Items[i].ID) == rfq {
			inbox = &page.Items[i]
		}
	}
	require.NotNil(t, inbox)
	require.NotNil(t, inbox.UsdTotal)
	assert.Equal(t, authapi.Money{Amount: "2185.00", Currency: "USD"}, *inbox.UsdTotal)

	legacy := seedRfq(t, r.db, org, rfqSeed{
		number: 19, customerEmail: "usd@customer.dev", subject: "Historical FCL",
		status: "READY", receivedAt: now.Add(-2 * time.Hour),
		extraction: extractionFixture, confidence: strPtr("0.91"),
	})
	seedQuote(t, r.db, org, legacy, "0.15", "9800.00", "11270.00", "0.91", pricingFixture(t), nil)
	assertLegacyUSDUnavailable(t, r, uid, org, legacy)

	other := uuid.New()
	testenv.SeedOrganization(t, other, "usd-b")
	seedWebMembership(t, other, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rec = r.get(t, uid, "/v1/quotes/"+rfq.String(), other.String())
	assert.Equal(t, http.StatusNotFound, rec.Code, "the pinned USD view stays behind tenant isolation")
}

func assertLegacyUSDUnavailable(t *testing.T, r *rig, uid, org, rfq uuid.UUID) {
	t.Helper()
	rec := r.get(t, uid, "/v1/quotes/"+rfq.String(), org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var detail authapi.QuoteDetail
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&detail))
	assert.Nil(t, detail.Quote.UsdTotal)
	require.NotNil(t, detail.Pricing)
	assert.Nil(t, detail.Pricing.UsdDisplay)
	require.Len(t, detail.Pricing.Sections, 2)
	require.NotEmpty(t, detail.Pricing.Sections[0].Items)
	assert.Nil(t, detail.Pricing.Sections[0].Items[0].UsdAmount)
	assert.Equal(t, authapi.Money{Amount: "2070", Currency: "USD"},
		detail.Pricing.Sections[0].Items[0].Amount)
}
