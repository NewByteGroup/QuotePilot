package webapi

// Proofs for the connectors/repairs overview surface: the fail-closed
// 401s need no database, the row→contract mappers are pure, and the
// Postgres block seeds real Layer C rows (migrator pool — qp_app cannot
// write them) plus Layer B preference rows (tenant tx) to prove the
// enabled-scope join, the counters and the empty state end to end.

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// ovNow is the clock the Postgres overview tests pin; every seeded
// timestamp is relative to it so the 24h/7d windows are deterministic.
var ovNow = time.Now().UTC().Truncate(time.Minute)

// ---------------------------------------------------------------------------
// 401 — the org gate runs before any tx, so a bare Endpoints answers it.
// ---------------------------------------------------------------------------

// TestOverviewsUnauthenticated: no ResolveTenant ran → both handlers
// answer their operation-specific 401 object, never a panic on the
// missing runner.
func TestOverviewsUnauthenticated(t *testing.T) {
	e := &Endpoints{}
	res, err := e.GetConnectorOverview(context.Background(), authapi.GetConnectorOverviewRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.GetConnectorOverview401JSONResponse{}, res)

	res2, err := e.GetRepairOverview(context.Background(), authapi.GetRepairOverviewRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.GetRepairOverview401JSONResponse{}, res2)
}

// ---------------------------------------------------------------------------
// Pure mappers — no database.
// ---------------------------------------------------------------------------

// TestConnectorKindSlug pins the slug-token classification: the registry
// has no kind column, so the naming convention is the only source.
func TestConnectorKindSlug(t *testing.T) {
	cases := map[string]authapi.ConnectorKind{
		"bcb_ptax":         authapi.FxReference,
		"ptax-daily":       authapi.FxReference,
		"carrier_fx_daily": authapi.Fx,
		"armadores-fx":     authapi.Fx,
		"santos_brasil":    authapi.PublicTariff,
		"tcp_paranagua":    authapi.PublicTariff,
		"demo_mirror":      authapi.PublicTariff,
	}
	for slug, want := range cases {
		assert.Equal(t, want, connectorKind(slug), "slug %s", slug)
	}
}

// TestConnectorHealthPercent: score scales to percent; a missing score
// takes the status floor — never an invented middle value.
func TestConnectorHealthPercent(t *testing.T) {
	rep := func(s string) connectorRow {
		d, err := decimal.NewFromString(s)
		require.NoError(t, err)
		return connectorRow{score: decimal.NewNullDecimal(d), status: connectorHealthy}
	}
	assert.Equal(t, 93, connectorHealthPercent(rep("0.93")))
	assert.Equal(t, 100, connectorHealthPercent(rep("1.0")))
	assert.Equal(t, 100, connectorHealthPercent(connectorRow{status: connectorHealthy}),
		"HEALTHY with no score reads full health")
	assert.Equal(t, 0, connectorHealthPercent(connectorRow{status: connectorDegraded}),
		"a degraded connector without a score reads 0, not a fabricated middle")
	assert.Equal(t, 0, connectorHealthPercent(connectorRow{status: connectorHealing}))
}

// TestConnectorCollectedAt: last_scraped_at wins; a never-scraped
// connector falls back to its registration stamp.
func TestConnectorCollectedAt(t *testing.T) {
	scraped := ovNow.Add(-2 * time.Hour)
	created := ovNow.Add(-30 * 24 * time.Hour)
	assert.Equal(t, scraped, connectorCollectedAt(connectorRow{lastScrapedAt: &scraped, createdAt: created}))
	assert.Equal(t, created, connectorCollectedAt(connectorRow{createdAt: created}))
}

// TestMapConnectorCards: the whole row→card fold — id/name pass through,
// latency has no source (0), detail has no source (nil).
func TestMapConnectorCards(t *testing.T) {
	id := uuid.New()
	scraped := ovNow.Add(-time.Hour)
	d, err := decimal.NewFromString("0.96")
	require.NoError(t, err)
	cards := mapConnectorCards([]connectorRow{{
		id: id, slug: "santos_brasil", displayName: "Santos Brasil",
		status: connectorHealthy, score: decimal.NewNullDecimal(d),
		lastScrapedAt: &scraped, createdAt: ovNow.Add(-10 * 24 * time.Hour),
		repairing: true,
	}})
	require.Len(t, cards, 1)
	c := cards[0]
	assert.Equal(t, id, uuid.UUID(c.ID))
	assert.Equal(t, "Santos Brasil", c.Name)
	assert.Equal(t, authapi.PublicTariff, c.Kind)
	assert.Equal(t, 96, c.HealthPercent)
	assert.Equal(t, 0, c.LatencyMs, "no latency source exists")
	assert.Equal(t, scraped.Unix(), c.CollectedAt.Unix())
	assert.Nil(t, c.Detail, "no detail source exists — never a fabricated string")
	assert.True(t, c.Repairing)

	assert.NotNil(t, mapConnectorCards(nil), "the contract's array stays non-null when empty")
}

// TestConnectorStatsMath: counters derive from the same rows the cards
// show — average as the one-decimal string, degraded = DEGRADED+HEALING,
// kinds summary in the pinned label order.
func TestConnectorStatsMath(t *testing.T) {
	score := func(s string) decimal.NullDecimal {
		d, err := decimal.NewFromString(s)
		require.NoError(t, err)
		return decimal.NewNullDecimal(d)
	}
	rows := []connectorRow{
		{slug: "bcb_ptax", displayName: "PTAX", status: connectorHealthy, score: score("0.99")},
		{slug: "tcp", displayName: "TCP", status: connectorHealing, score: score("0.93")},
		{slug: "carrier_fx", displayName: "FX", status: connectorDegraded, score: score("0.80")},
	}
	s := connectorStats(rows, repairAggregates{opened7d: 3, opened24h: 1, mttrMinutes: 28}, 7)
	assert.Equal(t, 3, s.ActiveSources)
	assert.Equal(t, "90.7", s.AverageHealthPercent, "(99+93+80)/3 rounds to one decimal")
	assert.Equal(t, []string{"TCP", "FX"}, s.DegradedSourceNames,
		"HEALING counts as degraded — it is still unhealthy")
	assert.Equal(t, "câmbio, tarifas públicas, câmbio referência", s.SourceKindsSummary)
	assert.Equal(t, 3, s.Repairs7D)
	assert.Equal(t, 28, s.RepairMeanMinutes)
	assert.Equal(t, 7, s.Snapshots24H)
	assert.Equal(t, 1, s.CollectionFailures24H)

	empty := connectorStats(nil, repairAggregates{}, 0)
	assert.Equal(t, 0, empty.ActiveSources)
	assert.Equal(t, "0.0", empty.AverageHealthPercent)
	assert.Equal(t, []string{}, empty.DegradedSourceNames)
	assert.Equal(t, "", empty.SourceKindsSummary)
}

// TestRepairEvents pins the timeline composition per session state:
// anomaly + session_opened always; tests_passed only on pytest_passed
// true; pull_request_merged only on MERGED with the PR number parsed off
// the URL; reprocessed never (no domain source).
func TestRepairEvents(t *testing.T) {
	created := ovNow.Add(-time.Hour)
	resolved := ovNow.Add(-10 * time.Minute)
	url := "https://devin.test/s/abc"
	prURL := "https://github.com/NewByteGroup/QuotePilot/pull/84"
	score, err := decimal.NewFromString("0.93")
	require.NoError(t, err)

	open := repairSessionRow{
		connectorName: "TCP", status: sessionOpen, number: 221,
		createdAt: created, devinURL: &url, connScore: decimal.NewNullDecimal(score),
	}
	events := repairEvents(open)
	require.Len(t, events, 2)
	assert.Equal(t, authapi.Anomaly, events[0].Kind)
	assert.Equal(t, "score 93% (< 95%)", events[0].Message)
	assert.Equal(t, "anomalia", events[0].Tag)
	assert.Equal(t, authapi.SessionOpened, events[1].Kind)
	assert.Equal(t, "sessão #221", events[1].Tag)
	require.NotNil(t, events[1].SessionURL)
	assert.Equal(t, url, *events[1].SessionURL)

	passed := true
	prReady := repairSessionRow{
		connectorName: "TCP", status: sessionPRReady, number: 221,
		createdAt: created, pytestPassed: &passed, connScore: decimal.NewNullDecimal(score),
	}
	events = repairEvents(prReady)
	require.Len(t, events, 3)
	assert.Equal(t, authapi.TestsPassed, events[2].Kind)
	assert.Equal(t, created.Unix(), events[2].At.Unix(),
		"an open session has no better stamp than its own open — deltas doc")

	merged := repairSessionRow{
		connectorName: "TCP", status: sessionMerged, number: 221,
		createdAt: created, resolvedAt: &resolved, githubPRURL: &prURL,
		pytestPassed: &passed, connScore: decimal.NewNullDecimal(score),
	}
	events = repairEvents(merged)
	require.Len(t, events, 4)
	assert.Equal(t, authapi.PullRequestMerged, events[3].Kind)
	assert.Equal(t, "PR #84", events[3].Tag)
	assert.Equal(t, resolved.Unix(), events[3].At.Unix(),
		"resolved_at is the merge stamp")

	closed := repairSessionRow{
		connectorName: "TCP", status: sessionFailed, number: 221,
		createdAt: created, resolvedAt: &resolved,
	}
	events = repairEvents(closed)
	assert.Len(t, events, 2, "a failed session emits no merge event")
}

// TestAnomalyMessageFallbacks: the pinned snapshot's score wins over the
// connector's live score; no score degrades to the plain fact; a
// malformed check blob appends nothing.
func TestAnomalyMessageFallbacks(t *testing.T) {
	conn, err := decimal.NewFromString("0.99")
	require.NoError(t, err)
	pinned, err := decimal.NewFromString("0.91")
	require.NoError(t, err)
	r := repairSessionRow{
		connScore: decimal.NewNullDecimal(conn),
		failScore: decimal.NewNullDecimal(pinned),
		failChecks: []byte(`[
			{"name":"content_hash","hard":true,"result":"fail","detail":"mismatch"},
			{"name":"kind","hard":true,"result":"pass"}
		]`),
	}
	assert.Equal(t, "score 91% (< 95%) · falhas: content_hash", anomalyMessage(r),
		"the pinned failing snapshot's score is the anomaly's evidence")

	assert.Equal(t, "score 99% (< 95%)", anomalyMessage(repairSessionRow{connScore: decimal.NewNullDecimal(conn)}))
	assert.Equal(t, "conector degradado na coleta", anomalyMessage(repairSessionRow{}))
	assert.Equal(t, "conector degradado na coleta",
		anomalyMessage(repairSessionRow{failChecks: []byte("{not json")}))
}

// TestMapRepairSession: MERGED→resolved, FAILED→escalated, duration from
// the open→resolve span, number verbatim.
func TestMapRepairSession(t *testing.T) {
	created := ovNow.Add(-2 * time.Hour)
	resolved := created.Add(15 * time.Minute)
	score := decimal.NewFromInt(93)
	r := repairSessionRow{
		connectorName: "TCP", status: sessionMerged, number: 7,
		createdAt: created, resolvedAt: &resolved,
		connScore: decimal.NewNullDecimal(score),
	}
	s := mapRepairSession(r)
	assert.Equal(t, 7, s.SessionNumber)
	assert.Equal(t, authapi.Resolved, s.Result)
	assert.Equal(t, 15, s.DurationMinutes)
	assert.Equal(t, resolved.Unix(), s.FinishedAt.Unix())

	r.status = sessionFailed
	assert.Equal(t, authapi.Escalated, mapRepairSession(r).Result)
}

// TestRepairStatsRate: success is resolved/(resolved+escalated) over the
// window; an empty window reports 0, never a hollow 100.
func TestRepairStatsRate(t *testing.T) {
	s := repairStats(repairAggregates{opened7d: 4, resolved7d: 3, escalated7d: 1, mttrMinutes: 12}, 2)
	assert.Equal(t, 4, s.Repairs7D)
	assert.Equal(t, 75, s.SuccessRatePercent)
	assert.Equal(t, 1, s.Escalated7D)
	assert.Equal(t, 12, s.MttrMinutes)
	assert.Equal(t, 2, s.Queued)

	assert.Equal(t, 0, repairStats(repairAggregates{}, 0).SuccessRatePercent)
	assert.Equal(t, authapi.InProgress, queueState(true))
	assert.Equal(t, authapi.WaitingSlot, queueState(false))
}

// TestPRTag: the PR number parses off the /pull/<n> tail; anything else
// (or no URL) is a bare label.
func TestPRTag(t *testing.T) {
	url := "https://github.com/o/r/pull/9"
	assert.Equal(t, "PR #9", prTag(&url))
	other := "https://gitlab.test/merge/1"
	assert.Equal(t, "PR", prTag(&other))
	assert.Equal(t, "PR", prTag(nil))
}

// ---------------------------------------------------------------------------
// Real-Postgres proofs — skipped under -short / without POSTGRES_DSN.
// Layer C rows are seeded as qp_migrator; preference rows inside the
// org's own tenant tx.
// ---------------------------------------------------------------------------

// ovSeedConnector inserts one registry row as qp_migrator.
func ovSeedConnector(t *testing.T, pool *pgxpool.Pool, slug, name, status string, score *string, scrapedAt *time.Time) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(context.Background(), `
		INSERT INTO app.connectors
			(slug, display_name, target_url, status, confidence_score, last_scraped_at, created_at)
		VALUES ($1, $2, 'https://example.test/' || $1, $3::app.connector_status, $4, $5, $6)
		RETURNING id`,
		slug, name, status, score, scrapedAt, ovNow.Add(-30*24*time.Hour)).Scan(&id))
	return id
}

// ovSeedSnapshot inserts one immutable snapshot as qp_migrator — INSERT
// is the only verb the immutability trigger permits.
func ovSeedSnapshot(t *testing.T, pool *pgxpool.Pool, connID uuid.UUID, score string, checks string, createdAt time.Time) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(context.Background(), `
		INSERT INTO app.public_snapshots
			(connector_id, parser_version, extracted_rates_json, confidence_score,
			 check_results_json, scraped_at, created_at)
		VALUES ($1, 'v1', $2::jsonb, $3, $4::jsonb, $5, $5)
		RETURNING id`,
		connID, `{"schema_version":"v1","kind":"terminal_storage_bands","rates":[]}`,
		score, checks, createdAt).Scan(&id))
	return id
}

// ovSessionSeed is the column set one healing_sessions row carries.
type ovSessionSeed struct {
	status     string
	snapshotID *uuid.UUID
	devinURL   *string
	prURL      *string
	pytest     *bool
	createdAt  time.Time
	resolvedAt *time.Time
}

// ovSeedSession inserts one healing_sessions row as qp_migrator.
func ovSeedSession(t *testing.T, pool *pgxpool.Pool, connID uuid.UUID, o ovSessionSeed) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(context.Background(), `
		INSERT INTO app.healing_sessions
			(connector_id, status, failing_snapshot_id, devin_session_id,
			 devin_session_url, github_pr_url, pytest_passed, created_at, resolved_at)
		VALUES ($1, $2::app.healing_status, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id`,
		connID, o.status, o.snapshotID, "devin-"+uuid.NewString()[:8],
		o.devinURL, o.prURL, o.pytest, o.createdAt, o.resolvedAt).Scan(&id))
	return id
}

// ovDisableAllExcept writes enabled=false preference rows for every
// connector except the kept slugs — inside the org's own tenant tx so
// the RLS WITH CHECK accepts them. The trick makes a shared dev
// registry hermetic: the org's overview then counts only its kept set.
func ovDisableAllExcept(t *testing.T, db *tenantdb.DB, org uuid.UUID, keepSlugs ...string) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.organization_connector_preferences (organization_id, connector_id, enabled)
			SELECT $1, c.id, false FROM app.connectors AS c
			WHERE NOT (c.slug = ANY(coalesce($2::text[], '{}'::text[])))
			ON CONFLICT (organization_id, connector_id) DO UPDATE SET enabled = EXCLUDED.enabled`,
			org, keepSlugs)
		return err
	}))
}

// ovDisable writes one disabled preference for the org's tenant.
func ovDisable(t *testing.T, db *tenantdb.DB, org, connID uuid.UUID) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.organization_connector_preferences (organization_id, connector_id, enabled)
			VALUES ($1, $2, false)
			ON CONFLICT (organization_id, connector_id) DO UPDATE SET enabled = false`,
			org, connID)
		return err
	}))
}

// ovOverview runs connectorOverview inside the org's real read tx.
func ovOverview(t *testing.T, db *tenantdb.DB, org uuid.UUID) authapi.ConnectorOverview {
	t.Helper()
	var page authapi.ConnectorOverview
	require.NoError(t, db.InTenantReadTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		page, err = connectorOverview(ctx, tx, ovNow)
		return err
	}))
	return page
}

// ovRepairs runs repairOverview inside the org's real read tx.
func ovRepairs(t *testing.T, db *tenantdb.DB, org uuid.UUID) authapi.RepairOverview {
	t.Helper()
	var page authapi.RepairOverview
	require.NoError(t, db.InTenantReadTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		page, err = repairOverview(ctx, tx, ovNow)
		return err
	}))
	return page
}

// ovFixture is the seeded topology the integration tests share.
type ovFixture struct {
	org      uuid.UUID
	slugs    []string
	ptax     uuid.UUID
	terminal uuid.UUID
	fx       uuid.UUID
	devinURL string
}

// seedOVFixture builds the org-A topology: three connectors in distinct
// kinds/statuses, snapshots inside and outside the 24h window, and an
// open + a merged + a failed session on the healing connector.
func seedOVFixture(t *testing.T) ovFixture {
	t.Helper()
	pool := testenv.MigratorPool(t)
	f := ovFixture{org: uuid.New()}
	tag := uuid.NewString()[:8]
	testenv.SeedOrganization(t, f.org, "ovw-"+tag)

	fxScore, ptaxScore, badScore := "0.80", "0.99", "0.93"
	scraped := ovNow.Add(-2 * time.Hour)
	f.slugs = []string{"ptax-bcb-" + tag, "terminal-itw-" + tag, "carrier-fx-" + tag}
	f.ptax = ovSeedConnector(t, pool, f.slugs[0], "PTAX Itw", connectorHealthy, &ptaxScore, &scraped)
	f.terminal = ovSeedConnector(t, pool, f.slugs[1], "Terminal Itw", connectorHealing, &badScore, nil)
	f.fx = ovSeedConnector(t, pool, f.slugs[2], "Carrier FX Itw", connectorDegraded, &fxScore, &scraped)

	failing := ovSeedSnapshot(t, pool, f.terminal, "0.93",
		`[{"name":"content_hash","hard":true,"result":"fail","detail":"hash mismatch"}]`,
		ovNow.Add(-30*time.Hour))
	ovSeedSnapshot(t, pool, f.terminal, "0.97", `[]`, ovNow.Add(-2*time.Hour))

	f.devinURL = "https://devin.test/s/" + tag
	prURL := "https://github.com/NewByteGroup/QuotePilot/pull/84"
	passed, failed := true, false
	mergedAt := ovNow.Add(-3*24*time.Hour + 15*time.Minute)
	failedAt := ovNow.Add(-2*24*time.Hour + 40*time.Minute)
	ovSeedSession(t, pool, f.terminal, ovSessionSeed{
		status: sessionMerged, snapshotID: &failing, devinURL: &f.devinURL,
		prURL: &prURL, pytest: &passed,
		createdAt: ovNow.Add(-3 * 24 * time.Hour), resolvedAt: &mergedAt,
	})
	ovSeedSession(t, pool, f.terminal, ovSessionSeed{
		status: sessionFailed, pytest: &failed,
		createdAt: ovNow.Add(-2 * 24 * time.Hour), resolvedAt: &failedAt,
	})
	ovSeedSession(t, pool, f.terminal, ovSessionSeed{
		status: sessionOpen, snapshotID: &failing, devinURL: &f.devinURL,
		createdAt: ovNow.Add(-time.Hour),
	})
	return f
}

// TestConnectorOverviewPostgres: seeded registry rows map into cards and
// counters exactly — the disable-all-others preference makes the shared
// Layer C registry hermetic for this org.
func TestConnectorOverviewPostgres(t *testing.T) {
	db := testenv.Open(t)
	f := seedOVFixture(t)
	ovDisableAllExcept(t, db, f.org, f.slugs...)

	page := ovOverview(t, db, f.org)

	require.Len(t, page.Connectors, 3, "only the kept connectors stay enabled")
	byID := map[uuid.UUID]authapi.Connector{}
	for _, c := range page.Connectors {
		byID[uuid.UUID(c.ID)] = c
	}
	require.Contains(t, byID, f.ptax)
	require.Contains(t, byID, f.terminal)
	require.Contains(t, byID, f.fx)

	assert.Equal(t, authapi.FxReference, byID[f.ptax].Kind)
	assert.Equal(t, authapi.PublicTariff, byID[f.terminal].Kind)
	assert.Equal(t, authapi.Fx, byID[f.fx].Kind)
	assert.Equal(t, 99, byID[f.ptax].HealthPercent)
	assert.Equal(t, 93, byID[f.terminal].HealthPercent)
	assert.True(t, byID[f.terminal].Repairing, "HEALING + open session → repairing")
	assert.False(t, byID[f.ptax].Repairing)
	assert.Equal(t, ovNow.Add(-2*time.Hour).Unix(), byID[f.ptax].CollectedAt.Unix())
	assert.Equal(t, ovNow.Add(-30*24*time.Hour).Unix(), byID[f.terminal].CollectedAt.Unix(),
		"never scraped → the registration timestamp is the documented fallback")

	s := page.Stats
	assert.Equal(t, 3, s.ActiveSources)
	assert.Equal(t, "90.7", s.AverageHealthPercent)
	assert.Equal(t, []string{"Carrier FX Itw", "Terminal Itw"}, s.DegradedSourceNames,
		"slug order: carrier-fx-* sorts before terminal-itw-*")
	assert.Equal(t, "câmbio, tarifas públicas, câmbio referência", s.SourceKindsSummary)
	assert.Equal(t, 3, s.Repairs7D, "all three sessions opened inside the window")
	assert.Equal(t, 1, s.CollectionFailures24H, "only the open session landed in 24h")
	assert.Equal(t, 1, s.Snapshots24H, "the 30h-old snapshot is outside the window")
	assert.Equal(t, 28, s.RepairMeanMinutes, "mean of 15 and 40 minutes rounds to 28")

	require.NotNil(t, page.LiveRepair, "the open session is the live repair")
	assert.Equal(t, "Terminal Itw", page.LiveRepair.ConnectorName)
	require.Len(t, page.LiveRepair.Events, 2, "OPEN + no pytest → anomaly + session_opened only")
	assert.Equal(t, authapi.Anomaly, page.LiveRepair.Events[0].Kind)
	assert.Equal(t, "score 93% (< 95%) · falhas: content_hash", page.LiveRepair.Events[0].Message)
	assert.Equal(t, authapi.SessionOpened, page.LiveRepair.Events[1].Kind)
	require.NotNil(t, page.LiveRepair.Events[1].SessionURL)
	assert.Equal(t, f.devinURL, *page.LiveRepair.Events[1].SessionURL)
	assert.Regexp(t, regexp.MustCompile(`^sessão #\d+$`), page.LiveRepair.Events[1].Tag)
}

// TestRepairOverviewPostgres: the same sessions drive queue, history and
// stats — the two pages share one aggregate read.
func TestRepairOverviewPostgres(t *testing.T) {
	db := testenv.Open(t)
	f := seedOVFixture(t)
	ovDisableAllExcept(t, db, f.org, f.slugs...)

	page := ovRepairs(t, db, f.org)

	require.Len(t, page.Queue, 2)
	assert.Equal(t, "Terminal Itw", page.Queue[0].ConnectorName)
	assert.Equal(t, authapi.InProgress, page.Queue[0].State)
	assert.Equal(t, "Carrier FX Itw", page.Queue[1].ConnectorName)
	assert.Equal(t, authapi.WaitingSlot, page.Queue[1].State,
		"DEGRADED without a session waits for the healing slot")
	assert.Nil(t, page.Queue[0].ScheduledAt)

	require.NotNil(t, page.Current)
	assert.Equal(t, "Terminal Itw", page.Current.ConnectorName)

	require.Len(t, page.History, 2, "only terminal sessions reach history")
	assert.Equal(t, authapi.Escalated, page.History[0].Result,
		"the FAILED session resolved most recently — history is resolved_at DESC")
	assert.Equal(t, 40, page.History[0].DurationMinutes)
	assert.Equal(t, authapi.Resolved, page.History[1].Result)
	assert.Equal(t, 15, page.History[1].DurationMinutes)
	assert.Greater(t, page.History[0].SessionNumber, page.History[1].SessionNumber,
		"creation ordinals: the failed session opened after the merged one")
	assert.Equal(t, "Terminal Itw", page.History[0].ConnectorName)

	s := page.Stats
	assert.Equal(t, 3, s.Repairs7D)
	assert.Equal(t, 1, s.Escalated7D)
	assert.Equal(t, 50, s.SuccessRatePercent, "1 merged of 2 resolved in the window")
	assert.Equal(t, 28, s.MttrMinutes)
	assert.Equal(t, 2, s.Queued)
}

// TestOverviewPrefsIsolation: org B's disabled preference row is invisible
// inside org A's tenant transaction — RLS, not the query, keeps the
// boundary — while B's own view drops the connector.
func TestOverviewPrefsIsolation(t *testing.T) {
	db := testenv.Open(t)
	f := seedOVFixture(t)
	orgB := uuid.New()
	testenv.SeedOrganization(t, orgB, "ovw-b")
	ovDisableAllExcept(t, db, f.org, f.slugs...)
	ovDisable(t, db, orgB, f.ptax)

	pageA := ovOverview(t, db, f.org)
	ids := map[uuid.UUID]bool{}
	for _, c := range pageA.Connectors {
		ids[uuid.UUID(c.ID)] = true
	}
	assert.True(t, ids[f.ptax], "B's preference must not hide the connector for A")

	pageB := ovOverview(t, db, orgB)
	ids = map[uuid.UUID]bool{}
	for _, c := range pageB.Connectors {
		ids[uuid.UUID(c.ID)] = true
	}
	assert.False(t, ids[f.ptax], "B disabled it — B's own view drops the card")
	assert.True(t, ids[f.terminal], "B still sees the sources it never disabled")
}

// TestOverviewsEmptyPostgres: an org that disabled every source gets the
// honest empty page — non-null arrays, zero counters, null timelines.
func TestOverviewsEmptyPostgres(t *testing.T) {
	db := testenv.Open(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "ovw-empty")
	ovDisableAllExcept(t, db, org) // keep nothing

	page := ovOverview(t, db, org)
	assert.Empty(t, page.Connectors)
	assert.NotNil(t, page.Connectors)
	assert.Nil(t, page.LiveRepair)
	assert.Equal(t, authapi.ConnectorStats{
		ActiveSources: 0, SourceKindsSummary: "", AverageHealthPercent: "0.0",
		DegradedSourceNames: []string{}, Repairs7D: 0, RepairMeanMinutes: 0,
		Snapshots24H: 0, CollectionFailures24H: 0,
	}, page.Stats)

	rep := ovRepairs(t, db, org)
	assert.Nil(t, rep.Current)
	assert.Empty(t, rep.Queue)
	assert.Empty(t, rep.History)
	assert.Equal(t, authapi.RepairStats{}, rep.Stats)
}
