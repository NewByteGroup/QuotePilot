package jobs_test

// Real-Postgres test for the S3a → S3b amount_basis handoff (issue
// #73): a PER_CONTAINER wire offer checkpointed by rfq_fetch_rates must
// reload through pricing.CarrierOffer and extend each charge by the
// container count exactly once — the totals below are 2× the wire
// amounts. Its terminal-band fixture uses a reserved test destination.

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/carrier"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// carrierBasisOffer is the marked wire shape (issue #73): string
// amounts, BRL to skip FX, equipment matching the FOB extraction's
// two 40HC containers.
const carrierBasisOffer = `{"amount_basis":"PER_CONTAINER","carrier":"CMA_CGM",` +
	`"charges":[` +
	`{"category":"OCEAN_FREIGHT","code":"OCEAN","amount":"900.00","currency":"BRL","equipment_or_unit":"40HC"},` +
	`{"category":"SURCHARGE","code":"BAF","amount":"25.00","currency":"BRL","equipment_or_unit":"40HC"}],"expires_at":"2026-04-01T00:00:00Z"}`

func TestRfqPriceReloadsPerContainerOffer(t *testing.T) {
	db := testenv.Open(t)
	org, corr := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, org, "price-carrier-basis")
	rfq := seedCarrierBasisRFQ(t, db, org)
	result := &carrier.Result{Offer: []byte(carrierBasisOffer)}
	rates := newRatesRig(t, db, liveFetcher(result, nil))
	require.NoError(t, rates.worker.Work(context.Background(), rateJob(org, corr, rfq, 1)))
	offers := loadOffers(t, db, org, rfq)
	require.Len(t, offers, 1)
	require.Equal(t, "OFFER_FOUND", offers[0].Outcome)
	price := newPriceRig(t, db)
	require.NoError(t, price.worker.Work(context.Background(), priceJob(org, corr, rfq)))
	assertCarrierBasisQuote(t, db, org, rfq)
}

func seedCarrierBasisRFQ(t *testing.T, db *tenantdb.DB, org uuid.UUID) uuid.UUID {
	t.Helper()
	// Keep this fixture outside the hex-only destinations used by the snapshot tests.
	const dest = "BRXYZ"
	rfq := seedPricedRFQ(t, db, org, extractionDoc(fobFields(dest)), "0.9000")
	seedPriceRule(t, db, org, "ALL", "", "", "0.1800", "")
	seedFOBRoute(t, db, org, dest)
	migrator := testenv.MigratorPool(t)
	conn, _ := seedConnector(t, migrator, "HEALTHY")
	seedSnapshot(t, migrator, conn, bandDoc(dest, "100000.00", "200000.00", "", "", 5, "1400.0000", "BRL"), "2026-03-09T00:00:00Z")
	return rfq
}

func assertCarrierBasisQuote(t *testing.T, db *tenantdb.DB, org, rfq uuid.UUID) {
	t.Helper()
	quotes := loadQuotes(t, db, org, rfq)
	require.Len(t, quotes, 1)
	require.NotNil(t, quotes[0].CarrierOffer)
	var lines []string
	for _, line := range loadLines(t, db, org, quotes[0].ID) {
		if line.SourceType == string(pricing.SourceCarrierOffer) {
			lines = append(lines, line.Category+":"+line.Amount)
		}
	}
	assert.ElementsMatch(t, []string{
		string(pricing.CategoryIntlFreight) + ":1800.0000",
		string(pricing.CategorySurcharge) + ":50.0000",
	}, lines)
}
