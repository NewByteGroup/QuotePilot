package jobs_test

// Real-Postgres tests for S3b's public-snapshot wiring (spec
// 2026-11-30-extracted-rates-json-v1, issue #100): connector + snapshot
// seeds go through qp_migrator (Layer C is SELECT-only for qp_app, and
// tests own the rows directly — the platform_* write functions are the
// connector pipeline's path, out of this issue's scope). The loader's
// SQL runs inside the tenant tx as qp_app, which is the grant the
// isolation model gives it.
//
// IMPORTANT — unique locations: public_snapshots is platform-global and
// immutable, so seeds can never be cleaned up and accumulate across
// runs. Every test draws a one-off destination LOCODE; rows other tests
// (and other runs of these tests) left behind are then never candidates,
// keeping every assertion deterministic on a shared dev database.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// seedConnector inserts the Layer C registry row (spec: HEALTHY is the
// only status the snapshot loader reads).
func seedConnector(t *testing.T, migrator *pgxpool.Pool, status string) (id uuid.UUID, slug string) {
	t.Helper()
	slug = "snap-test-" + uuid.NewString()[:8]
	require.NoError(t, migrator.QueryRow(context.Background(),
		`INSERT INTO app.connectors (slug, display_name, target_url, status)
		 VALUES ($1, 'Snapshot Test Connector', 'https://snap.test/rates', $2::app.connector_status)
		 RETURNING id`, slug, status).Scan(&id))
	return id, slug
}

// seedSnapshot inserts one immutable public_snapshots row — the contract
// payload plus the scrape timestamp the 30-day freshness filter reads.
// scrapedAt is a literal so tests pin the window against the worker's
// injected clock (pricedNow - 30d), never the test host's wall clock.
func seedSnapshot(t *testing.T, migrator *pgxpool.Pool, connectorID uuid.UUID, ratesJSON, scrapedAt string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, migrator.QueryRow(context.Background(), `
		INSERT INTO app.public_snapshots
			(connector_id, parser_version, extracted_rates_json, scraped_at)
		VALUES ($1, 'v1-test', $2::jsonb, $3::timestamptz)
		RETURNING id`, connectorID, ratesJSON, scrapedAt).Scan(&id))
	return id
}

// uniqueDest draws a fresh BR destination LOCODE ([A-Z]{2}[A-Z0-9]{3}
// from a uuid's hex tail). It exists to isolate tests on the immutable
// shared snapshot table: no other run's seeds declare this location.
func uniqueDest() string {
	return "BR" + strings.ToUpper(uuid.NewString()[:3])
}

// bandDoc renders the v1 envelope over one rate row — the shape the
// strict decoder accepts (spec 2026-11-30).
func bandDoc(location, cifMin, cifMax, weightMin, volumeMin string, periodDays int, amount, currency string) string {
	bound := func(v string) string {
		if v == "" {
			return "null"
		}
		return fmt.Sprintf("%q", v)
	}
	return fmt.Sprintf(`{"schema_version":"1","kind":"terminal_storage_bands","rates":[{`+
		`"location":%q,"cif_min":%q,"cif_max":%q,`+
		`"weight_min_kg":%s,"volume_min_m3":%s,`+
		`"period_days":%d,"amount":%q,"currency":%q}]}`,
		location, cifMin, cifMax, bound(weightMin), bound(volumeMin), periodDays, amount, currency)
}

// fobFields is a complete FOB FCL import extraction to dest: direction
// derives IMPORT (BR destination); FOB opens freight + terminal +
// customs, and the cargo value anchors the CIF base — all BRL; the canonical USD pivot still needs the rig's
// pinned PTAX USD denominator (spec 2026-12-01).
func fobFields(dest string) map[string]string {
	fields := importFields()
	fields["incoterm"] = "FOB"
	fields["dest_locode"] = dest
	fields["cargo_value_amount"] = "150000.00"
	fields["cargo_value_currency"] = "BRL"
	return fields
}

// seedFOBRoute seeds the freight + customs tariffs the FOB matrix needs
// (the OCEAN row's 8000 net makes the BRL components 150000+8000;
// canonical CIF is 31600 USD at pinned PTAX 5, inside the seeded
// band's [20000, 40000) range).
func seedFOBRoute(t *testing.T, db *tenantdb.DB, org uuid.UUID, dest string) {
	t.Helper()
	seedTariff(t, db, org, tariffSeed{
		Modal: "FCL", Origin: "CNSHA", Dest: dest, Equipment: "40HC",
		Category: "OCEAN_FREIGHT", Code: "OCEAN_FREIGHT", Currency: "BRL", Amount: "8000.00",
		ValidFrom: "2026-01-01", ValidUntil: "2026-12-31",
	})
	c := customsTariff("2026-12-31")
	c.Dest = dest
	seedTariff(t, db, org, c)
}

// terminalBandLine returns the TERMINAL_STORAGE_THC line of a line set.
func terminalBandLine(lines []lineRow) *lineRow {
	for i := range lines {
		if lines[i].Category == "TERMINAL_STORAGE_THC" {
			return &lines[i]
		}
	}
	return nil
}

// auditMeta returns the tenant_audit_logs payload for one action on one
// RFQ — "" when the row does not exist.
func auditMeta(t *testing.T, db *tenantdb.DB, org, rfq uuid.UUID, action string) string {
	t.Helper()
	var meta string
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT coalesce(metadata_json::text,'') FROM app.tenant_audit_logs
			 WHERE action = $1 AND entity_id = $2`, action, rfq).Scan(&meta)
	}))
	return meta
}

// TestRfqPriceFOBSnapshotPrices is the issue's end-to-end: a seeded
// healthy snapshot turns the deterministic MISSING_TERMINAL_BAND park
// into a COMPLETE quote whose TERMINAL_STORAGE_THC line carries
// FIRECRAWL_PUBLIC and pins public_snapshot_id (rule 9).
func TestRfqPriceFOBSnapshotPrices(t *testing.T) {
	db := testenv.Open(t)
	migrator := testenv.MigratorPool(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "price-snap")
	rig := newPriceRig(t, db)
	dest := uniqueDest()
	rfq := seedPricedRFQ(t, db, org, extractionDoc(fobFields(dest)), "0.9000")
	seedPriceRule(t, db, org, "ALL", "", "", "0.1800", "")
	seedFOBRoute(t, db, org, dest)
	connID, _ := seedConnector(t, migrator, "HEALTHY")
	snapID := seedSnapshot(t, migrator, connID,
		bandDoc(dest, "20000.00", "40000.00", "", "", 5, "1400.0000", "BRL"),
		"2026-03-09T00:00:00Z")

	require.NoError(t, rig.worker.Work(context.Background(), priceJob(org, uuid.New(), rfq)))

	status, review := rfqState(t, db, org, rfq)
	assert.Equal(t, "READY", status)
	assert.Empty(t, review)

	quotes := loadQuotes(t, db, org, rfq)
	require.Len(t, quotes, 1)
	lines := loadLines(t, db, org, quotes[0].ID)
	require.Len(t, lines, 3, "freight + customs + terminal band")
	band := terminalBandLine(lines)
	require.NotNil(t, band, "the band line must exist")
	assert.Equal(t, "FIRECRAWL_PUBLIC", band.SourceType)
	require.NotNil(t, band.SnapshotID, "the line pins the snapshot row")
	assert.Equal(t, snapID, *band.SnapshotID)
	assert.Equal(t, "BRL", band.Currency)
	assert.Equal(t, "1400.0000", band.Amount)
	assert.Nil(t, band.TariffID, "snapshot lines carry no tariff pin")

	// Provenance: the priced audit records which snapshot_ids fed it.
	meta := auditMeta(t, db, org, rfq, "rfq.priced")
	assert.Contains(t, meta, snapID.String(), "snapshot_ids provenance")
	assert.Equal(t, 0, auditCountFor(t, db, org, rfq, "rfq.snapshot_rejected"))
}

// TestRfqPriceSnapshotScoping proves the loader's candidate filters end
// to end: location scoping with normalization, HEALTHY-only connectors,
// and newest-per-connector selection.
func TestRfqPriceSnapshotScoping(t *testing.T) {
	db := testenv.Open(t)
	migrator := testenv.MigratorPool(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "price-snap-scope")
	rig := newPriceRig(t, db)
	dest := uniqueDest()
	rfq := seedPricedRFQ(t, db, org, extractionDoc(fobFields(dest)), "0.9000")
	seedPriceRule(t, db, org, "ALL", "", "", "0.1800", "")
	seedFOBRoute(t, db, org, dest)

	// Connector A covers a different terminal only — never a candidate.
	connA, _ := seedConnector(t, migrator, "HEALTHY")
	seedSnapshot(t, migrator, connA,
		bandDoc("BRRIO", "0", "999999999", "", "", 5, "1.0000", "BRL"),
		"2026-03-09T00:00:00Z")

	// Connector B has two snapshots declaring the destination; the
	// loader must take the newest (2026-03-09), and its padded lowercase
	// location proves the normalization both the SQL candidacy and the
	// decoder apply.
	connB, _ := seedConnector(t, migrator, "HEALTHY")
	seedSnapshot(t, migrator, connB,
		bandDoc(dest, "20000.00", "40000.00", "", "", 5, "1111.0000", "BRL"),
		"2026-03-01T00:00:00Z")
	newest := seedSnapshot(t, migrator, connB,
		bandDoc(" "+strings.ToLower(dest)+" ", "20000.00", "40000.00", "", "", 5, "1400.0000", "BRL"),
		"2026-03-09T00:00:00Z")

	// Connector C is DEGRADED — its snapshot never leaves the platform
	// even though it is newer than every HEALTHY candidate.
	connC, _ := seedConnector(t, migrator, "DEGRADED")
	seedSnapshot(t, migrator, connC,
		bandDoc(dest, "20000.00", "40000.00", "", "", 5, "1.0000", "BRL"),
		"2026-03-10T00:00:00Z")

	require.NoError(t, rig.worker.Work(context.Background(), priceJob(org, uuid.New(), rfq)))

	status, _ := rfqState(t, db, org, rfq)
	assert.Equal(t, "READY", status)
	quotes := loadQuotes(t, db, org, rfq)
	require.Len(t, quotes, 1)
	snapLine := terminalBandLine(loadLines(t, db, org, quotes[0].ID))
	require.NotNil(t, snapLine)
	require.NotNil(t, snapLine.SnapshotID)
	assert.Equal(t, newest, *snapLine.SnapshotID,
		"newest HEALTHY snapshot covering the destination wins")
	assert.Equal(t, "1400.0000", snapLine.Amount)
	assert.Equal(t, 0, auditCountFor(t, db, org, rfq, "rfq.snapshot_rejected"),
		"no candidate was malformed — nothing to warn")
}

// TestRfqPriceMalformedSnapshotRejected: a snapshot that declares the
// destination but fails strict decode feeds nothing — the RFQ parks
// with the deterministic MISSING_TERMINAL_BAND and the rejection is
// audited (spec decision 2: never a partial-silent feed).
func TestRfqPriceMalformedSnapshotRejected(t *testing.T) {
	db := testenv.Open(t)
	migrator := testenv.MigratorPool(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "price-snap-bad")
	rig := newPriceRig(t, db)
	dest := uniqueDest()
	rfq := seedPricedRFQ(t, db, org, extractionDoc(fobFields(dest)), "0.9000")
	seedPriceRule(t, db, org, "ALL", "", "", "0.1800", "")
	seedFOBRoute(t, db, org, dest)
	connID, _ := seedConnector(t, migrator, "HEALTHY")
	// Passes candidacy (rates array declares the destination) but the
	// negative amount violates the contract — strict decode refuses it.
	snapID := seedSnapshot(t, migrator, connID,
		bandDoc(dest, "20000.00", "40000.00", "", "", 5, "-1400.0000", "BRL"),
		"2026-03-09T00:00:00Z")

	require.NoError(t, rig.worker.Work(context.Background(), priceJob(org, uuid.New(), rfq)))

	status, review := rfqState(t, db, org, rfq)
	assert.Equal(t, "NEEDS_REVIEW", status)
	assert.Equal(t, "PRICING_INCOMPLETE", review)
	assert.Empty(t, loadQuotes(t, db, org, rfq))

	assert.Equal(t, 1, auditCountFor(t, db, org, rfq, "rfq.snapshot_rejected"),
		"the refused snapshot leaves an audit warning")
	meta := auditMeta(t, db, org, rfq, "rfq.snapshot_rejected")
	assert.Contains(t, meta, snapID.String())
	assert.Contains(t, meta, connID.String())
	assert.Contains(t, auditMeta(t, db, org, rfq, "rfq.parked"), "MISSING_TERMINAL_BAND",
		"the engine reason survives verbatim on the park")
}

// TestRfqPriceStaleSnapshotParks: a snapshot older than the 30-day
// freshness window is not a candidate at all — deterministic
// MISSING_TERMINAL_BAND with no rejection audit (nothing was selected
// to refuse).
func TestRfqPriceStaleSnapshotParks(t *testing.T) {
	db := testenv.Open(t)
	migrator := testenv.MigratorPool(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "price-snap-stale")
	rig := newPriceRig(t, db)
	dest := uniqueDest()
	rfq := seedPricedRFQ(t, db, org, extractionDoc(fobFields(dest)), "0.9000")
	seedPriceRule(t, db, org, "ALL", "", "", "0.1800", "")
	seedFOBRoute(t, db, org, dest)
	connID, _ := seedConnector(t, migrator, "HEALTHY")
	// pricedNow - 30d = 2026-02-08T12:00 — 2026-02-01 is outside it.
	seedSnapshot(t, migrator, connID,
		bandDoc(dest, "20000.00", "40000.00", "", "", 5, "1400.0000", "BRL"),
		"2026-02-01T00:00:00Z")

	require.NoError(t, rig.worker.Work(context.Background(), priceJob(org, uuid.New(), rfq)))

	status, review := rfqState(t, db, org, rfq)
	assert.Equal(t, "NEEDS_REVIEW", status)
	assert.Equal(t, "PRICING_INCOMPLETE", review)
	assert.Equal(t, 0, auditCountFor(t, db, org, rfq, "rfq.snapshot_rejected"),
		"a stale snapshot is not a candidate — nothing refused")
}

// TestRfqPriceFOBNoSnapshotStillParks is the regression pin the issue
// fixes the inverse of: no candidate for the destination keeps the
// deterministic MISSING_TERMINAL_BAND park — the loader changed who
// feeds the band, not the reason.
func TestRfqPriceFOBNoSnapshotStillParks(t *testing.T) {
	db := testenv.Open(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "price-snap-none")
	rig := newPriceRig(t, db)
	dest := uniqueDest()
	rfq := seedPricedRFQ(t, db, org, extractionDoc(fobFields(dest)), "0.9000")
	seedPriceRule(t, db, org, "ALL", "", "", "0.1800", "")
	seedFOBRoute(t, db, org, dest)

	require.NoError(t, rig.worker.Work(context.Background(), priceJob(org, uuid.New(), rfq)))

	status, review := rfqState(t, db, org, rfq)
	assert.Equal(t, "NEEDS_REVIEW", status)
	assert.Equal(t, "PRICING_INCOMPLETE", review)
	assert.Contains(t, auditMeta(t, db, org, rfq, "rfq.parked"), "MISSING_TERMINAL_BAND")
}

// TestRfqPriceSnapshotSharedAcrossOrgs: snapshots are platform-global
// (Layer C, no RLS) — both orgs' RFQs price off the same row, each
// pinning public_snapshot_id on its own quote's line. This is the
// intended read: shared reference data, SELECT-only for qp_app.
func TestRfqPriceSnapshotSharedAcrossOrgs(t *testing.T) {
	db := testenv.Open(t)
	migrator := testenv.MigratorPool(t)
	orgA, orgB := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, orgA, "price-snap-a")
	testenv.SeedOrganization(t, orgB, "price-snap-b")
	rig := newPriceRig(t, db)
	dest := uniqueDest()
	connID, _ := seedConnector(t, migrator, "HEALTHY")
	snapID := seedSnapshot(t, migrator, connID,
		bandDoc(dest, "20000.00", "40000.00", "", "", 5, "1400.0000", "BRL"),
		"2026-03-09T00:00:00Z")

	for _, org := range []uuid.UUID{orgA, orgB} {
		seedPriceRule(t, db, org, "ALL", "", "", "0.1800", "")
		seedFOBRoute(t, db, org, dest)
	}
	rfqA := seedPricedRFQ(t, db, orgA, extractionDoc(fobFields(dest)), "0.9000")
	rfqB := seedPricedRFQ(t, db, orgB, extractionDoc(fobFields(dest)), "0.9000")

	require.NoError(t, rig.worker.Work(context.Background(), priceJob(orgA, uuid.New(), rfqA)))
	require.NoError(t, rig.worker.Work(context.Background(), priceJob(orgB, uuid.New(), rfqB)))

	for _, pair := range []struct {
		org uuid.UUID
		rfq uuid.UUID
	}{{orgA, rfqA}, {orgB, rfqB}} {
		quotes := loadQuotes(t, db, pair.org, pair.rfq)
		require.Len(t, quotes, 1)
		l := terminalBandLine(loadLines(t, db, pair.org, quotes[0].ID))
		require.NotNil(t, l)
		require.NotNil(t, l.SnapshotID, "org %s pins the shared snapshot", pair.org)
		assert.Equal(t, snapID, *l.SnapshotID)
	}
}
