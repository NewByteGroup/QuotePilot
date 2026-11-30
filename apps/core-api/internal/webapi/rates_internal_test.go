package webapi

// Rates-surface proofs: the pure mappers (status rollup, lane label, week
// label, filename fallback, row folding) run without a database; the happy
// path runs the page query inside a real InTenantReadTx so the aggregate
// SQL and RLS scoping are the live behavior (skipped without POSTGRES_DSN,
// like the rest of the suite).

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// ratesNow is the frozen clock the integration page read shares — one
// instant drives both the status rollup and the stale-quote tally.
var ratesNow = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

// TestListNetRateTablesUnauthenticated: no org claim on ctx (the
// ResolveTenant mount did not run) is the fail-closed 401 — before any
// runner call, so the bare Endpoints suffices.
func TestListNetRateTablesUnauthenticated(t *testing.T) {
	resp, err := (&Endpoints{}).ListNetRateTables(context.Background(), authapi.ListNetRateTablesRequestObject{})
	require.NoError(t, err)
	unauthorized, ok := resp.(authapi.ListNetRateTables401JSONResponse)
	require.True(t, ok, "a missing org context must answer the 401 shape, got %T", resp)
	assert.Equal(t, authapi.ErrorCodeUnauthenticated, unauthorized.Error)
}

// TestNetRateStatus pins the two-value batch enum onto the contract's four
// statuses: non-ACTIVE is always processing (the loud default a future enum
// value lands on); ACTIVE rolls on the coverage end — expired before today,
// expiring inside expiringSoonDays, active beyond.
func TestNetRateStatus(t *testing.T) {
	day := func(d int) time.Time { return ratesNow.AddDate(0, 0, d) }
	cases := []struct {
		name     string
		status   string
		validTo  time.Time
		expected authapi.NetRateTableStatus
	}{
		{"pending is processing", "PENDING_REVIEW", day(30), authapi.RateTableProcessing},
		{"unknown status is processing, not active", "FUTURE_STATUS", day(30), authapi.RateTableProcessing},
		{"ended yesterday is expired", statusBatchActive, day(-1), authapi.RateTableExpired},
		{"ends today is expiring", statusBatchActive, day(0), authapi.RateTableExpiring},
		{"ends at the boundary is expiring", statusBatchActive, day(expiringSoonDays), authapi.RateTableExpiring},
		{"ends one day past is active", statusBatchActive, day(expiringSoonDays + 1), authapi.RateTableActive},
		{"long coverage is active", statusBatchActive, day(30), authapi.RateTableActive},
		{"future-dated window is active", statusBatchActive, day(10), authapi.RateTableActive},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.expected, netRateStatus(tc.status, tc.validTo, ratesNow), tc.name)
	}
}

// TestWeekLabel: the mock's unpadded "w44" shape off ISO-8601 weeks —
// including the year boundary (Dec 29 2025 is ISO 2026 week 1; 2026 has
// 53 ISO weeks).
func TestWeekLabel(t *testing.T) {
	assert.Equal(t, "w48", weekLabel(time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, "w1", weekLabel(time.Date(2025, 12, 29, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, "w44", weekLabel(time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, "w53", weekLabel(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)))
}

// TestLaneLabel: single-lane renders the pair, multi-lane earns "+N", a
// rowless batch renders "".
func TestLaneLabel(t *testing.T) {
	pair := "CNSHA|BRSSZ"
	assert.Equal(t, "", laneLabel(nil, 0))
	assert.Equal(t, "CNSHA → BRSSZ", laneLabel(&pair, 1))
	assert.Equal(t, "CNSHA → BRSSZ +2", laneLabel(&pair, 3))
}

// TestFileNameOr: the stored name wins; a NULL filename (inbound mail)
// falls back to the deterministic "<source>-<date>" label.
func TestFileNameOr(t *testing.T) {
	upload := time.Date(2026, 11, 24, 9, 30, 0, 0, time.UTC)
	assert.Equal(t, "maersk-w44.pdf", fileNameOr("maersk-w44.pdf", "CSV_UPLOAD", upload))
	assert.Equal(t, "resend_inbound-2026-11-24", fileNameOr("", "RESEND_INBOUND", upload))
}

// TestMapNetRateTable: a fully-aggregated row folds to the contract item;
// a rowless pending batch degrades to the documented fallbacks — upload
// date as the window, "" carrier/lane, processing status, null percent.
func TestMapNetRateTable(t *testing.T) {
	carrier, pair := "Maersk", "CNSHA|BRSSZ"
	from := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	id := uuid.New()
	uploaded := ratesNow.Add(-48 * time.Hour)
	item := mapNetRateTable(netRateRow{
		id: id, sourceName: "maersk-w44.csv", sourceType: "CSV_UPLOAD",
		status: statusBatchActive, uploadedAt: uploaded,
		carrier: &carrier, lanePair: &pair, laneCount: 1,
		validFrom: &from, validTo: &to,
	}, ratesNow)

	assert.Equal(t, uuid.UUID(item.ID), id)
	assert.Equal(t, "Maersk", item.Carrier)
	assert.Equal(t, "CNSHA → BRSSZ", item.Lane)
	assert.Equal(t, "w44", item.WeekLabel)
	assert.Equal(t, "2026-10-26", item.ValidFrom.String())
	assert.Equal(t, "2026-12-10", item.ValidTo.String())
	assert.True(t, item.UploadedAt.Equal(uploaded))
	assert.Equal(t, "maersk-w44.csv", item.FileName)
	assert.Equal(t, authapi.RateTableActive, item.Status)
	assert.Nil(t, item.ProcessingPercent, "no progress signal exists — null, never a fabricated percent")

	rowless := mapNetRateTable(netRateRow{
		id: uuid.New(), sourceType: "RESEND_INBOUND",
		status: "PENDING_REVIEW", uploadedAt: uploaded,
	}, ratesNow)
	assert.Equal(t, authapi.RateTableProcessing, rowless.Status)
	assert.Equal(t, "", rowless.Carrier)
	assert.Equal(t, "", rowless.Lane)
	assert.Equal(t, "resend_inbound-2026-11-23", rowless.FileName)
	assert.Equal(t, uploaded.Format(isoDate), rowless.ValidFrom.String(),
		"a rowless batch reports the only date it owns — the upload's")
}

// batchSeed is the column set one private_tariff_batches row carries.
type batchSeed struct {
	filename  string // "" seeds NULL, like an inbound-mail batch
	source    string
	status    string
	createdAt time.Time
}

// seedBatch inserts one batch inside the tenant tx and returns its id.
func seedBatch(t *testing.T, db *tenantdb.DB, org uuid.UUID, o batchSeed) uuid.UUID {
	t.Helper()
	source, status := o.source, o.status
	if source == "" {
		source = "CSV_UPLOAD"
	}
	if status == "" {
		status = "PENDING_REVIEW"
	}
	var id uuid.UUID
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO app.private_tariff_batches
				(organization_id, source_type, source_filename, status, created_at)
			VALUES ($1, $2::app.tariff_source_type, NULLIF($3, ''), $4::app.batch_status, $5)
			RETURNING id`, org, source, o.filename, status, o.createdAt).Scan(&id)
	}))
	return id
}

// tariffSeed is the column set one live private_tariffs row needs.
type tariffSeed struct {
	carrier   string
	origin    string
	dest      string
	validFrom time.Time
	validTo   time.Time
	removed   bool
}

// seedTariff inserts one tariff row inside the tenant tx and returns its
// id — the pin quote_line_items.private_tariff_id takes for the stale
// tally.
func seedTariff(t *testing.T, db *tenantdb.DB, org, batch uuid.UUID, o tariffSeed) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO app.private_tariffs
				(organization_id, batch_id, carrier_or_agent, modal, origin_locode,
				 dest_locode, equipment_or_unit, charge_category, charge_code,
				 currency, net_amount, valid_from, valid_until, search_description,
				 is_removed)
			VALUES ($1, $2, $3, 'FCL', $4, $5, '40HC', 'OCEAN_FREIGHT', 'OFE',
			        'USD', 1800, $6, $7, 'ocean freight', $8)
			RETURNING id`, org, batch, o.carrier, o.origin, o.dest,
			o.validFrom, o.validTo, o.removed).Scan(&id)
	}))
	return id
}

// TestNetRateTablePageIntegration: the page end to end on real Postgres —
// the mode() aggregates, the status rollup, the rowless fallbacks, the
// stale tally and the RLS boundary. POSTGRES_DSN-gated like the rest of
// the suite; the HTTP mount is proven by the external-package rig tests.
func TestNetRateTablePageIntegration(t *testing.T) {
	db := testenv.Open(t)
	org, other := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, org, "rates-a")
	testenv.SeedOrganization(t, other, "rates-b")
	day := func(d int) time.Time { return ratesNow.AddDate(0, 0, d) }

	// Active multi-row batch: dominant carrier Maersk (2 rows vs 1),
	// dominant lane CNSHA→BRSSZ over 2 distinct pairs; the tombstone must
	// not skew the window.
	active := seedBatch(t, db, org, batchSeed{
		filename: "maersk-w44.csv", status: statusBatchActive, createdAt: ratesNow.Add(-48 * time.Hour),
	})
	seedTariff(t, db, org, active, tariffSeed{carrier: "Maersk", origin: "CNSHA", dest: "BRSSZ", validFrom: day(-30), validTo: day(10)})
	seedTariff(t, db, org, active, tariffSeed{carrier: "Maersk", origin: "CNSHA", dest: "BRSSZ", validFrom: day(-10), validTo: day(15)})
	seedTariff(t, db, org, active, tariffSeed{carrier: "MSC", origin: "BRSSZ", dest: "DEHAM", validFrom: day(-10), validTo: day(12)})
	seedTariff(t, db, org, active, tariffSeed{carrier: "MSC", origin: "BRSSZ", dest: "DEHAM", validFrom: day(0), validTo: day(60), removed: true})

	// Expired batch: its last live window ended yesterday — and the stale
	// tally pins a quote line to it.
	expired := seedBatch(t, db, org, batchSeed{
		filename: "cma-old.csv", status: statusBatchActive, createdAt: ratesNow.Add(-24 * time.Hour),
	})
	staleTariffID := seedTariff(t, db, org, expired, tariffSeed{
		carrier: "CMA CGM", origin: "CNSHA", dest: "BRSSZ", validFrom: day(-60), validTo: day(-1)})

	// Pending batch with no parsed rows yet: every derivation falls back.
	seedBatch(t, db, org, batchSeed{source: "RESEND_INBOUND", createdAt: ratesNow.Add(-time.Hour)})

	// The stale quote: RFQ → version → line pinned to the expired row.
	var rfqID, quoteID uuid.UUID
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO app.rfq_requests
				(organization_id, rfq_number, resend_message_id, customer_email, received_at)
			VALUES ($1, 900, $2, 'stale@cust.dev', $3) RETURNING id`,
			org, "resend-"+uuid.NewString(), ratesNow.Add(-72*time.Hour)).Scan(&rfqID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			INSERT INTO app.quotes
				(organization_id, rfq_id, quote_number, total_cost_brl,
				 target_margin, final_price_brl, overall_confidence)
			VALUES ($1, $2, $3, 1000, 0.2, 1200, 0.9) RETURNING id`,
			org, rfqID, "STALE-"+uuid.NewString()[:8]).Scan(&quoteID)
	}))
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.quote_line_items
				(organization_id, quote_id, category, source_type, private_tariff_id,
				 original_currency, original_amount, fx_rate_used, cost_amount_brl,
				 sell_amount_brl, line_confidence)
			VALUES ($1, $2, 'INTL_FREIGHT', 'PRIVATE_TARIFF', $3,
			        'USD', 1800, 5.32, 9576, 11000, 0.9)`, org, quoteID, staleTariffID)
		return err
	}))

	// Cross-tenant noise must never surface.
	seedBatch(t, db, other, batchSeed{filename: "other.csv", status: statusBatchActive, createdAt: ratesNow})
	seedTariff(t, db, other, seedBatch(t, db, other, batchSeed{}),
		tariffSeed{carrier: "Other", origin: "XXXXX", dest: "YYYYY", validFrom: day(-1), validTo: day(30)})

	e := NewEndpoints(db, nil, nil, nil, func() time.Time { return ratesNow })
	var page authapi.NetRateTablePage
	require.NoError(t, db.InTenantReadTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		page, err = e.netRateTablePage(ctx, tx, ratesNow)
		return err
	}))

	require.Len(t, page.Items, 3, "the other org's batch must not leak")
	pending, old, maersk := page.Items[0], page.Items[1], page.Items[2] // created_at DESC

	assert.Equal(t, authapi.RateTableProcessing, pending.Status)
	assert.Equal(t, "", pending.Carrier)
	assert.Equal(t, "resend_inbound-"+ratesNow.Add(-time.Hour).Format(isoDate), pending.FileName)
	assert.Nil(t, pending.ProcessingPercent)

	assert.Equal(t, authapi.RateTableExpired, old.Status)
	assert.Equal(t, "CMA CGM", old.Carrier)
	assert.Equal(t, "CNSHA → BRSSZ", old.Lane)
	assert.Equal(t, "cma-old.csv", old.FileName)
	assert.Equal(t, day(-1).Format(isoDate), old.ValidTo.String())

	assert.Equal(t, authapi.RateTableActive, maersk.Status)
	assert.Equal(t, "Maersk", maersk.Carrier, "mode() picks the dominant carrier, not an arbitrary row")
	assert.Equal(t, "CNSHA → BRSSZ +1", maersk.Lane, "dominant pair plus the second distinct lane")
	assert.Equal(t, "maersk-w44.csv", maersk.FileName)
	assert.Equal(t, day(-30).Format(isoDate), maersk.ValidFrom.String())
	assert.Equal(t, day(15).Format(isoDate), maersk.ValidTo.String(), "the tombstone's +60d window must not extend coverage")
	assert.True(t, maersk.UploadedAt.Equal(ratesNow.Add(-48*time.Hour)))

	assert.Equal(t, 1, page.StaleQuoteCount, "the one pinned-to-expired quote counts")
}
